//go:build linux

package iv

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/NeowayLabs/drm"
	"github.com/NeowayLabs/drm/ioctl"
	"github.com/NeowayLabs/drm/mode"
	"github.com/holoplot/go-evdev"
	"golang.org/x/sys/unix"

	"github.com/gen2brain/iv/internal/swizzle"
)

type viewDRM struct {
	video video

	dev *os.File

	quit    chan struct{}
	sigDone chan struct{}

	msets    []mset
	modesets []*mode.Modeset

	keyPressHandler      KeyPressHandler
	keyReleaseHandler    KeyReleaseHandler
	buttonPressHandler   ButtonPressHandler
	buttonReleaseHandler ButtonReleaseHandler
	motionHandler        MotionHandler
	scrollHandler        ScrollHandler
	createdHandler       CreatedHandler
	closedHandler        ClosedHandler

	termios  unix.Termios
	terminal bool

	events chan *evdev.InputEvent
	inputs []*evdev.InputDevice
	flips  chan uint32

	refresh time.Duration
	tickAt  time.Time

	mouseX int
	mouseY int

	hasCursor    bool
	cursorHandle uint32
	cursorData   []byte
	cursorStride int
	cursorW      int
	cursorH      int

	bg        color.RGBA
	title     string
	textColor color.RGBA
	last      image.Image

	connected atomic.Bool
}

const (
	drmCursorBO   = 0x01
	drmCursorMove = 0x02
	cursorSize    = 64
)

type drmModeCursor struct {
	flags  uint32
	crtcID uint32
	x      int32
	y      int32
	width  uint32
	height uint32
	handle uint32
}

var ioctlModeCursor = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeCursor{})), drm.IOCTLBase, 0xA3)

type drmModeFBDirty struct {
	fbID     uint32
	flags    uint32
	color    uint32
	numClips uint32
	clipsPtr uint64
}

var ioctlModeFBDirty = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeFBDirty{})), drm.IOCTLBase, 0xB1)

type drmModeCrtcPageFlip struct {
	crtcID   uint32
	fbID     uint32
	flags    uint32
	reserved uint32
	userData uint64
}

var ioctlModePageFlip = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeCrtcPageFlip{})), drm.IOCTLBase, 0xB0)

const (
	drmModePageFlipEvent = 0x01
	drmEventFlipComplete = 0x02
)

func newDRM(opts Options) (*viewDRM, error) {
	v := &viewDRM{}
	var err error

	v.dev, err = drm.OpenCard(opts.Device)
	if err != nil {
		return v, fmt.Errorf("cannot open card: %w", err)
	}

	for i := 1; opts.Device == 0 && i < 16 && !drm.HasDumbBuffer(v.dev); i++ {
		dev, err := drm.OpenCard(i)
		if err != nil {
			break
		}

		v.dev.Close()
		v.dev = dev
	}

	if !drm.HasDumbBuffer(v.dev) {
		return v, fmt.Errorf("drm device does not support dumb buffers")
	}

	v.connected.Store(true)

	v.watchSignals()

	err = v.msInit()
	if err != nil {
		return v, err
	}

	if len(v.msets) == 0 {
		return v, fmt.Errorf("no connected display")
	}

	v.planeInit()

	err = v.kbInit()
	if err != nil {
		return v, fmt.Errorf("cannot set termios: %w", err)
	}

	w, h := v.ScreenSize()
	v.mouseX = w / 2
	v.mouseY = h / 2

	v.cursorInit()

	v.flips = make(chan uint32, 8)
	go v.readFlips()

	v.events = make(chan *evdev.InputEvent)

	devices, err := v.inputDevices()
	if err != nil {
		return v, fmt.Errorf("cannot get input devices: %w", err)
	}

	for _, path := range devices {
		dev, err := evdev.Open(path)
		if err != nil {
			continue
		}

		v.inputs = append(v.inputs, dev)

		go func(d *evdev.InputDevice) {
			for d != nil {
				if !v.connected.Load() {
					return
				}

				e, err := d.ReadOne()
				if err == nil {
					v.events <- e
				}
			}
		}(dev)
	}

	textColor, err := parseHexColor(opts.TextColor)
	if err != nil {
		return v, fmt.Errorf("cannot parse color: %w", err)
	}

	v.textColor = textColor

	bgColor, err := parseHexColor(opts.BackgroundColor)
	if err != nil {
		return v, fmt.Errorf("cannot parse color: %w", err)
	}

	v.bg = bgColor

	if v.createdHandler != nil {
		v.createdHandler()
	}

	return v, nil
}

func (v *viewDRM) Driver() string {
	return "drm"
}

func (v *viewDRM) Display(ctx context.Context, img image.Image, args ...any) error {
	if len(args) > 0 {
		title, ok := args[0].(string)
		if !ok {
			return fmt.Errorf("invalid argument: %v", args[0])
		}

		if title != "" {
			v.title = cleanTitle(title, 0)
		}
	}

	v.show(img)

	return v.run(ctx, nil, nil, nil)
}

// Present draws img on every head not still flipping and waits for the first head's page flip, or ctx is done.
func (v *viewDRM) Present(ctx context.Context, img image.Image) error {
	v.last = img
	for j := range v.msets {
		if j == 0 || !v.msets[j].flipping {
			v.render(&v.msets[j], img)
		}
	}

	pace := &v.msets[0]

	var wake <-chan time.Time
	ticked := true
	if !pace.flipping {
		t := time.NewTimer(v.nextTick())
		defer t.Stop()
		wake = t.C
		ticked = false
	}

	return v.run(ctx, func() bool { return ticked && !pace.flipping }, func() { ticked = true }, wake)
}

// PresentFrame presents a video frame like Present, converting and scaling it as the backend allows.
func (v *viewDRM) PresentFrame(ctx context.Context, f *Frame) error {
	return v.Present(ctx, f)
}

// FramePath names how the last frame was shown, empty when the last image shown was not a frame; heads that differ are listed in turn.
func (v *viewDRM) FramePath() string {
	if _, ok := v.last.(*Frame); !ok {
		return ""
	}

	var paths []string
	for _, ms := range v.msets {
		p := "CPU"
		switch {
		case ms.plane != nil && ms.plane.on && ms.plane.direct:
			p = "DRM plane direct"
		case ms.plane != nil && ms.plane.on:
			p = "DRM plane"
		}
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}

	return strings.Join(paths, ", ")
}

func (v *viewDRM) show(img image.Image) {
	v.last = img
	for j := range v.msets {
		v.render(&v.msets[j], img)
	}
}

func (v *viewDRM) watchSignals() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, unix.SIGINT, unix.SIGTERM, unix.SIGHUP)

	v.quit = make(chan struct{})
	v.sigDone = make(chan struct{})

	go func() {
		select {
		case <-sigs:
			signal.Stop(sigs)
			close(v.quit)
		case <-v.sigDone:
			signal.Stop(sigs)
		}
	}()
}

func (v *viewDRM) run(ctx context.Context, done func() bool, tick func(), wake <-chan time.Time) error {
	for {
		if done != nil && done() {
			return nil
		}

		select {
		case <-ctx.Done():
			return nil
		case <-v.quit:
			if v.closedHandler != nil {
				v.closedHandler()
			}

			return nil
		case <-wake:
			wake = nil
			tick()
		case crtc, ok := <-v.flips:
			v.flipDone(crtc, ok)
		case ev := <-v.events:
			if ctx.Err() != nil {
				return nil
			}

			if ev.Type == evdev.EV_REL {
				if ev.Code == evdev.REL_WHEEL {
					if v.scrollHandler != nil {
						if ev.Value == -1 {
							v.scrollHandler(ScrollDown)
						} else if ev.Value == 1 {
							v.scrollHandler(ScrollUp)
						}
					}
				} else if ev.Code == evdev.REL_X || ev.Code == evdev.REL_Y {
					if ev.Code == evdev.REL_X {
						v.mouseX += int(ev.Value)
					} else if ev.Code == evdev.REL_Y {
						v.mouseY += int(ev.Value)
					}

					sw, sh := v.ScreenSize()
					v.mouseX = min(max(v.mouseX, 0), sw-1)
					v.mouseY = min(max(v.mouseY, 0), sh-1)

					v.cursorMove()

					if v.motionHandler != nil {
						v.motionHandler(v.mouseX, v.mouseY)
					}
				}

				continue
			}

			if slices.Contains([]int{evdev.BTN_LEFT, evdev.BTN_MIDDLE, evdev.BTN_RIGHT}, int(ev.Code)) {
				val, ok := buttonMapDRM[int(ev.Code)]
				if !ok {
					continue
				}

				if ev.Value == 1 {
					if v.buttonPressHandler != nil {
						v.buttonPressHandler(val)
					}
				} else if ev.Value == 0 {
					if v.buttonReleaseHandler != nil {
						v.buttonReleaseHandler(val)
					}
				}
			} else {
				val, ok := keyMapDRM[int(ev.Code)]
				if !ok {
					continue
				}

				if ev.Value == 1 || ev.Value == 2 {
					if v.keyPressHandler != nil {
						v.keyPressHandler(val)
					}
				} else if ev.Value == 0 {
					if v.keyReleaseHandler != nil {
						v.keyReleaseHandler(val)
					}
				}
			}
		}
	}
}

func (v *viewDRM) ToggleFullscreen() error {
	return nil
}

func (v *viewDRM) Fullscreen() bool {
	return false
}

func (v *viewDRM) Maximize() error {
	return nil
}

// cursorInit allocates a hardware cursor on the KMS cursor plane, if the driver provides one.
func (v *viewDRM) cursorInit() {
	cw, err := drm.GetCap(v.dev, drm.CapCursorWidth)
	if err != nil || cw == 0 {
		return
	}
	ch, err := drm.GetCap(v.dev, drm.CapCursorHeight)
	if err != nil || ch == 0 {
		return
	}

	w, h := min(cursorSize, int(cw)), min(cursorSize, int(ch))

	fb, err := mode.CreateFB(v.dev, uint16(w), uint16(h), 32)
	if err != nil {
		return
	}

	offset, err := mode.MapDumb(v.dev, fb.Handle)
	if err != nil {
		_ = mode.DestroyDumb(v.dev, fb.Handle)
		return
	}

	data, err := unix.Mmap(int(v.dev.Fd()), int64(offset), int(fb.Size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = mode.DestroyDumb(v.dev, fb.Handle)
		return
	}

	v.cursorHandle = fb.Handle
	v.cursorData = data
	v.cursorStride = int(fb.Pitch)
	v.cursorW, v.cursorH = w, h
	v.hasCursor = true

	v.drawCursor(CursorDefault)
	for j := range v.msets {
		v.cursorIoctl(v.msets[j].mode.Crtc, drmCursorBO, 0, 0)
	}
	v.cursorMove()
}

func (v *viewDRM) cursorIoctl(crtc uint32, flags uint32, x, y int) {
	c := drmModeCursor{flags: flags, crtcID: crtc, x: int32(x), y: int32(y),
		width: uint32(v.cursorW), height: uint32(v.cursorH), handle: v.cursorHandle}

	_ = ioctl.Do(v.dev.Fd(), uintptr(ioctlModeCursor), uintptr(unsafe.Pointer(&c)))
}

func (v *viewDRM) cursorMove() {
	if !v.hasCursor {
		return
	}

	sw, sh := v.ScreenSize()
	x := min(max(v.mouseX, 0), sw-1)
	y := min(max(v.mouseY, 0), sh-1)

	for j := range v.msets {
		v.cursorIoctl(v.msets[j].mode.Crtc, drmCursorMove, x, y)
	}
}

// drawCursor renders the cursor bitmap into the mapped buffer as ARGB8888 (BGRA byte order).
func (v *viewDRM) drawCursor(c Cursor) {
	for i := range v.cursorData {
		v.cursorData[i] = 0
	}

	art := cursorArrow
	if c == CursorGrabbing {
		art = cursorFleur
	}

	for y, row := range art {
		if y >= v.cursorH {
			break
		}
		for x, ch := range row {
			if x >= v.cursorW {
				break
			}

			var px color.RGBA
			switch ch {
			case 'o':
				px = color.RGBA{A: 0xff}
			case '#':
				px = color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
			default:
				continue
			}

			o := y*v.cursorStride + x*4
			v.cursorData[o+0] = px.R
			v.cursorData[o+1] = px.G
			v.cursorData[o+2] = px.B
			v.cursorData[o+3] = px.A
		}
	}

	_ = swizzle.BGRA(v.cursorData)
}

func (v *viewDRM) SetCursor(c Cursor) error {
	if !v.hasCursor {
		return nil
	}

	v.drawCursor(c)
	for j := range v.msets {
		v.cursorIoctl(v.msets[j].mode.Crtc, drmCursorBO, 0, 0)
	}

	return nil
}

func (v *viewDRM) Raise() error {
	return nil
}

func (v *viewDRM) SetTitle(title string) error {
	v.title = cleanTitle(title, 0)

	// The title is drawn into the framebuffer, so repaint to reflect it immediately.
	if v.last != nil {
		for j := range v.msets {
			v.render(&v.msets[j], v.last)
		}
	}

	return nil
}

// render composes into the modeset's reused back buffer, then presents it stride-aware.
func (v *viewDRM) render(ms *mset, src image.Image) {
	w, h := int(ms.mode.Width), int(ms.mode.Height)

	r := layout(w, h, 0, src)

	if f, ok := src.(*Frame); ok && v.renderPlane(ms, f, r) {
		return
	}
	v.hidePlane(ms)

	if err := loadImage(src); err != nil {
		return
	}

	fillAround(ms.back, w, h, r, v.bgPixel())
	blitImage(ms.back, w, r, src, true, &v.video)

	if v.title != "" {
		c := &wlCanvas{data: ms.back, stride: w * 4, w: w, h: h}
		drawTitleOverlay(c, v.title, v.textColor)
	}

	v.present(ms, w, h)
}

func (v *viewDRM) bgPixel() [4]byte {
	return [4]byte{v.bg.B, v.bg.G, v.bg.R, 0xff}
}

// present copies the back buffer into the hidden framebuffer and page-flips to it, or into the shown one when flipping is unavailable.
func (v *viewDRM) present(ms *mset, w, h int) {
	v.waitFlip(ms)

	if !ms.noFlip {
		next := 1 - ms.front
		copyFB(&ms.fbs[next], ms.back, w, h)

		err := v.pageFlip(ms.mode.Crtc, ms.fbs[next].id)
		if err == nil {
			ms.front = next
			ms.flipping = true

			return
		}

		if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
			ms.noFlip = true
		}
	}

	copyFB(&ms.fbs[ms.front], ms.back, w, h)
	v.dirtyFB(ms)
}

func copyFB(fb *frameBuffer, back []byte, w, h int) {
	stride := int(fb.stride)
	if stride == w*4 {
		copy(fb.data, back)
		return
	}

	for y := 0; y < h; y++ {
		copy(fb.data[y*stride:y*stride+w*4], back[y*w*4:(y+1)*w*4])
	}
}

func (v *viewDRM) pageFlip(crtc, fb uint32) error {
	c := drmModeCrtcPageFlip{crtcID: crtc, fbID: fb, flags: drmModePageFlipEvent, userData: uint64(crtc)}

	return ioctl.Do(v.dev.Fd(), uintptr(ioctlModePageFlip), uintptr(unsafe.Pointer(&c)))
}

// waitFlip blocks until the pending page flip of ms has completed.
func (v *viewDRM) waitFlip(ms *mset) {
	for ms.flipping {
		crtc, ok := <-v.flips
		v.flipDone(crtc, ok)
	}
}

func (v *viewDRM) flipDone(crtc uint32, ok bool) {
	for j := range v.msets {
		if !ok || v.msets[j].mode.Crtc == crtc {
			v.msets[j].flipping = false
		}
		if !ok {
			v.msets[j].noFlip = true
		}
	}
}

// readFlips forwards page-flip completion events from the DRM device.
func (v *viewDRM) readFlips() {
	defer close(v.flips)

	buf := make([]byte, 4096)
	for {
		n, err := v.dev.Read(buf)
		if err != nil {
			return
		}

		for off := 0; off+8 <= n; {
			typ := binary.NativeEndian.Uint32(buf[off:])
			length := int(binary.NativeEndian.Uint32(buf[off+4:]))
			if length < 8 || off+length > n {
				break
			}

			if typ == drmEventFlipComplete && length >= 16 {
				v.flips <- uint32(binary.NativeEndian.Uint64(buf[off+8:]))
			}

			off += length
		}
	}
}

// nextTick returns the time until the next refresh-rate tick.
func (v *viewDRM) nextTick() time.Duration {
	if v.refresh == 0 {
		v.refresh = time.Second / 60
		if m := v.msets[0].mode.Mode; m.Clock != 0 && m.Htotal != 0 && m.Vtotal != 0 {
			v.refresh = time.Duration(int64(m.Htotal) * int64(m.Vtotal) * int64(time.Millisecond) / int64(m.Clock))
		}
	}

	now := time.Now()
	if v.tickAt.Before(now.Add(-v.refresh)) {
		v.tickAt = now
	}
	for !v.tickAt.After(now) {
		v.tickAt = v.tickAt.Add(v.refresh)
	}

	return v.tickAt.Sub(now)
}

// dirtyFB notifies the driver the framebuffer changed so a self-refreshing panel (eDP PSR) re-scans it.
func (v *viewDRM) dirtyFB(ms *mset) {
	c := drmModeFBDirty{fbID: ms.fbs[ms.front].id}
	_ = ioctl.Do(v.dev.Fd(), uintptr(ioctlModeFBDirty), uintptr(unsafe.Pointer(&c)))
}

func (v *viewDRM) SetIcon(image.Image) error {
	return nil
}

func (v *viewDRM) ScreenSize() (int, int) {
	return int(v.msets[0].mode.Width), int(v.msets[0].mode.Height)
}

func (v *viewDRM) WindowSize() (int, int) {
	return v.ScreenSize()
}

func (v *viewDRM) Close() error {
	var e error

	if v.dev == nil {
		return e
	}

	if v.sigDone != nil {
		close(v.sigDone)
		v.sigDone = nil
	}

	for idx, dev := range v.inputs {
		if dev == nil {
			continue
		}

		if err := dev.Close(); err != nil {
			e = errors.Join(e, err)
		}

		v.inputs[idx] = nil
	}

	if v.terminal {
		if err := unix.IoctlSetTermios(int(os.Stdin.Fd()), unix.TCSETSF, &v.termios); err != nil {
			e = errors.Join(e, err)
		}
	}

	if v.hasCursor {
		handle := v.cursorHandle
		v.cursorHandle = 0 // handle 0 disables the cursor plane

		for j := range v.msets {
			v.cursorIoctl(v.msets[j].mode.Crtc, drmCursorBO, 0, 0)
		}

		_ = unix.Munmap(v.cursorData)
		_ = mode.DestroyDumb(v.dev, handle)
		v.hasCursor = false
	}

	if err := v.fbCleanup(); err != nil {
		e = errors.Join(e, err)
	}

	if err := v.dev.Close(); err != nil {
		e = errors.Join(e, err)
	}

	v.dev = nil

	v.connected.Store(false)

	if v.closedHandler != nil {
		v.closedHandler()
	}

	return e
}

func (v *viewDRM) Clear() {
	for j := range v.msets {
		ms := &v.msets[j]
		v.hidePlane(ms)
		fillPixels(ms.back, v.bgPixel())
		v.present(ms, int(ms.mode.Width), int(ms.mode.Height))
	}
}

func (v *viewDRM) SetKeyPressHandler(handler KeyPressHandler) {
	v.keyPressHandler = handler
}

func (v *viewDRM) SetKeyReleaseHandler(handler KeyReleaseHandler) {
	v.keyReleaseHandler = handler
}

func (v *viewDRM) SetButtonPressHandler(handler ButtonPressHandler) {
	v.buttonPressHandler = handler
}

func (v *viewDRM) SetButtonReleaseHandler(handler ButtonReleaseHandler) {
	v.buttonReleaseHandler = handler
}

func (v *viewDRM) SetMotionHandler(handler MotionHandler) {
	v.motionHandler = handler
}

func (v *viewDRM) SetScrollHandler(handler ScrollHandler) {
	v.scrollHandler = handler
}

func (v *viewDRM) SetEnterHandler(handler EnterHandler) {
}

func (v *viewDRM) SetLeaveHandler(handler LeaveHandler) {
}

func (v *viewDRM) SetResizeHandler(handler ResizeHandler) {
}

func (v *viewDRM) SetCreatedHandler(handler CreatedHandler) {
	v.createdHandler = handler
}

func (v *viewDRM) SetClosedHandler(handler ClosedHandler) {
	v.closedHandler = handler
}

func (v *viewDRM) msInit() error {
	res, err := mode.GetResources(v.dev)
	if err != nil {
		return fmt.Errorf("cannot retrieve resources: %w", err)
	}

	for i := 0; i < len(res.Connectors); i++ {
		conn, err := mode.GetConnector(v.dev, res.Connectors[i])
		if err != nil {
			return fmt.Errorf("cannot retrieve connector: %w", err)
		}

		if conn.Connection != mode.Connected || len(conn.Modes) == 0 {
			continue
		}

		crtc, err := v.findCrtc(res, conn)
		if err != nil {
			return err
		}

		if crtc == 0 {
			continue
		}

		modeset := mode.Modeset{}
		modeset.Conn = conn.ID
		modeset.Mode = conn.Modes[0]
		modeset.Width = conn.Modes[0].Hdisplay
		modeset.Height = conn.Modes[0].Vdisplay
		modeset.Crtc = crtc
		v.modesets = append(v.modesets, &modeset)
	}

	v.msets = make([]mset, 0)

	for _, mod := range v.modesets {
		fb, err := v.fbCreate(mod)
		if err != nil {
			_ = v.fbCleanup()

			return fmt.Errorf("cannot create fb: %w", err)
		}

		fb2, err := v.fbCreate(mod)
		noFlip := err != nil

		savedCrtc, err := mode.GetCrtc(v.dev, mod.Crtc)
		if err != nil {
			_ = v.fbCleanup()

			return fmt.Errorf("cannot get crtc: %w", err)
		}

		err = mode.SetCrtc(v.dev, mod.Crtc, fb.id, 0, 0, &mod.Conn, 1, &mod.Mode)
		if err != nil {
			_ = v.fbCleanup()

			return fmt.Errorf("cannot set crtc: %w", err)
		}

		v.msets = append(v.msets, mset{
			mode:      mod,
			fbs:       [2]frameBuffer{fb, fb2},
			noFlip:    noFlip,
			savedCrtc: savedCrtc,
			back:      make([]byte, int(mod.Width)*int(mod.Height)*4),
		})
	}

	return nil
}

func (v *viewDRM) findCrtc(res *mode.Resources, conn *mode.Connector) (uint32, error) {
	taken := func(id uint32) bool {
		for _, m := range v.modesets {
			if m.Crtc == id {
				return true
			}
		}

		return false
	}

	if conn.EncoderID != 0 {
		encoder, err := mode.GetEncoder(v.dev, conn.EncoderID)
		if err != nil {
			return 0, fmt.Errorf("cannot retrieve encoder: %w", err)
		}

		if encoder.CrtcID != 0 && !taken(encoder.CrtcID) {
			return encoder.CrtcID, nil
		}
	}

	for _, id := range conn.Encoders {
		encoder, err := mode.GetEncoder(v.dev, id)
		if err != nil {
			return 0, fmt.Errorf("cannot retrieve encoder: %w", err)
		}

		for j, crtc := range res.Crtcs {
			if encoder.PossibleCrtcs&(1<<uint(j)) != 0 && !taken(crtc) {
				return crtc, nil
			}
		}
	}

	return 0, nil
}

func (v *viewDRM) kbInit() error {
	v.terminal = true
	termios, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), unix.TCGETS)
	if err != nil {
		v.terminal = false
	}

	if v.terminal {
		v.termios = *termios
		termios.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG

		if err := unix.IoctlSetTermios(int(os.Stdin.Fd()), unix.TCSETS, termios); err != nil {
			return err
		}
	}

	return nil
}

func (v *viewDRM) fbCreate(dev *mode.Modeset) (frameBuffer, error) {
	frameBuf := frameBuffer{}

	fb, err := mode.CreateFB(v.dev, dev.Width, dev.Height, 32)
	if err != nil {
		return frameBuf, err
	}

	stride := fb.Pitch
	size := fb.Size
	handle := fb.Handle

	fbID, err := mode.AddFB(v.dev, dev.Width, dev.Height, 24, 32, stride, handle)
	if err != nil {
		return frameBuf, err
	}

	offset, err := mode.MapDumb(v.dev, handle)
	if err != nil {
		return frameBuf, err
	}

	mm, err := unix.Mmap(int(v.dev.Fd()), int64(offset), int(size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return frameBuf, err
	}

	frameBuf.id = fbID
	frameBuf.handle = handle
	frameBuf.data = mm
	frameBuf.fb = fb
	frameBuf.size = size
	frameBuf.stride = stride

	return frameBuf, nil
}

func (v *viewDRM) fbDestroy(ms *mset) error {
	var e error

	v.waitFlip(ms)
	v.hidePlane(ms)
	if ms.plane != nil {
		for i := range ms.plane.fbs {
			v.freeYUV(&ms.plane.fbs[i])
		}
		v.freeImports(ms.plane)
	}

	for _, fb := range ms.fbs {
		if fb.data == nil {
			continue
		}

		if err := unix.Munmap(fb.data); err != nil {
			e = errors.Join(e, fmt.Errorf("cannot munmap fb data: %w", err))
		}

		if err := mode.RmFB(v.dev, fb.id); err != nil {
			e = errors.Join(e, fmt.Errorf("cannot rm fb: %w", err))
		}

		if err := mode.DestroyDumb(v.dev, fb.handle); err != nil {
			e = errors.Join(e, fmt.Errorf("cannot destroy dumb: %w", err))
		}
	}

	if err := mode.SetCrtc(v.dev, ms.savedCrtc.ID, ms.savedCrtc.BufferID, ms.savedCrtc.X, ms.savedCrtc.Y, &ms.mode.Conn, 1, &ms.savedCrtc.Mode); err != nil {
		e = errors.Join(e, fmt.Errorf("cannot set crtc: %w", err))
	}

	return e
}

func (v *viewDRM) fbCleanup() error {
	var e error

	for i := range v.msets {
		if err := v.fbDestroy(&v.msets[i]); err != nil {
			e = errors.Join(e, err)
		}
	}

	return e
}

func (v *viewDRM) inputDevices() ([]string, error) {
	out := make([]string, 0)

	devices, err := evdev.ListDevicePaths()
	if err != nil {
		return out, err
	}

	for _, dev := range devices {
		d, err := evdev.Open(dev.Path)
		if err != nil {
			return out, err
		}

		for _, t := range d.CapableTypes() {
			if t != evdev.EV_REL && t != evdev.EV_KEY {
				continue
			}

			state, err := d.State(t)
			if err == nil {
				for code, _ := range state {
					if code == evdev.BTN_LEFT || code == evdev.KEY_SPACE {
						out = append(out, dev.Path)
						break
					}
				}
			}
		}

		if err := d.Close(); err != nil {
			return out, err
		}
	}

	return out, nil
}

type frameBuffer struct {
	id     uint32
	handle uint32
	data   []byte
	fb     *mode.FB
	size   uint64
	stride uint32
}

type mset struct {
	plane     *drmPlane
	mode      *mode.Modeset
	fbs       [2]frameBuffer
	front     int
	flipping  bool
	noFlip    bool
	savedCrtc *mode.Crtc
	back      []byte
}

var keyMapDRM = map[int]int{
	evdev.KEY_SPACE:      KeySpace,
	evdev.KEY_ESC:        KeyEscape,
	evdev.KEY_ENTER:      KeyEnter,
	evdev.KEY_TAB:        KeyTab,
	evdev.KEY_BACKSPACE:  KeyBackspace,
	evdev.KEY_INSERT:     KeyInsert,
	evdev.KEY_DELETE:     KeyDelete,
	evdev.KEY_RIGHT:      KeyRight,
	evdev.KEY_LEFT:       KeyLeft,
	evdev.KEY_DOWN:       KeyDown,
	evdev.KEY_UP:         KeyUp,
	evdev.KEY_PAGEUP:     KeyPageUp,
	evdev.KEY_PAGEDOWN:   KeyPageDown,
	evdev.KEY_HOME:       KeyHome,
	evdev.KEY_END:        KeyEnd,
	evdev.KEY_CAPSLOCK:   KeyCapsLock,
	evdev.KEY_SCROLLLOCK: KeyScrollLock,
	evdev.KEY_NUMLOCK:    KeyNumLock,
	evdev.KEY_PRINT:      KeyPrintScreen,
	evdev.KEY_PAUSE:      KeyPause,
	evdev.KEY_F1:         KeyF1,
	evdev.KEY_F2:         KeyF2,
	evdev.KEY_F3:         KeyF3,
	evdev.KEY_F4:         KeyF4,
	evdev.KEY_F5:         KeyF5,
	evdev.KEY_F6:         KeyF6,
	evdev.KEY_F7:         KeyF7,
	evdev.KEY_F8:         KeyF8,
	evdev.KEY_F9:         KeyF9,
	evdev.KEY_F10:        KeyF10,
	evdev.KEY_F11:        KeyF11,
	evdev.KEY_F12:        KeyF12,
	evdev.KEY_LEFTSHIFT:  KeyLeftShift,
	evdev.KEY_LEFTCTRL:   KeyLeftControl,
	evdev.KEY_LEFTALT:    KeyLeftAlt,
	evdev.KEY_LEFTMETA:   KeyLeftSuper,
	evdev.KEY_RIGHTSHIFT: KeyRightShift,
	evdev.KEY_RIGHTCTRL:  KeyRightControl,
	evdev.KEY_RIGHTALT:   KeyRightAlt,
	evdev.KEY_RIGHTMETA:  KeyRightSuper,
	evdev.KEY_LEFTBRACE:  KeyLeftBracket,
	evdev.KEY_BACKSLASH:  KeyBackSlash,
	evdev.KEY_RIGHTBRACE: KeyRightBracket,
	evdev.KEY_GRAVE:      KeyGrave,
	evdev.KEY_NUMERIC_0:  KeyKp0,
	evdev.KEY_NUMERIC_1:  KeyKp1,
	evdev.KEY_NUMERIC_2:  KeyKp2,
	evdev.KEY_NUMERIC_3:  KeyKp3,
	evdev.KEY_NUMERIC_4:  KeyKp4,
	evdev.KEY_NUMERIC_5:  KeyKp5,
	evdev.KEY_NUMERIC_6:  KeyKp6,
	evdev.KEY_NUMERIC_7:  KeyKp7,
	evdev.KEY_NUMERIC_8:  KeyKp8,
	evdev.KEY_NUMERIC_9:  KeyKp9,
	evdev.KEY_KPDOT:      KeyKpDecimal,
	evdev.KEY_KPSLASH:    KeyKpDivide,
	evdev.KEY_KPASTERISK: KeyKpMultiply,
	evdev.KEY_KPMINUS:    KeyKpSubtract,
	evdev.KEY_KPPLUS:     KeyKpAdd,
	evdev.KEY_KPENTER:    KeyKpEnter,
	evdev.KEY_APOSTROPHE: KeyApostrophe,
	evdev.KEY_COMMA:      KeyComma,
	evdev.KEY_MINUS:      KeyMinus,
	evdev.KEY_DOT:        KeyPeriod,
	evdev.KEY_SLASH:      KeySlash,
	evdev.KEY_0:          Key0,
	evdev.KEY_1:          Key1,
	evdev.KEY_2:          Key2,
	evdev.KEY_3:          Key3,
	evdev.KEY_4:          Key4,
	evdev.KEY_5:          Key5,
	evdev.KEY_6:          Key6,
	evdev.KEY_7:          Key7,
	evdev.KEY_8:          Key8,
	evdev.KEY_9:          Key9,
	evdev.KEY_SEMICOLON:  KeySemicolon,
	evdev.KEY_EQUAL:      KeyEqual,
	evdev.KEY_A:          KeyA,
	evdev.KEY_B:          KeyB,
	evdev.KEY_C:          KeyC,
	evdev.KEY_D:          KeyD,
	evdev.KEY_E:          KeyE,
	evdev.KEY_F:          KeyF,
	evdev.KEY_G:          KeyG,
	evdev.KEY_H:          KeyH,
	evdev.KEY_I:          KeyI,
	evdev.KEY_J:          KeyJ,
	evdev.KEY_K:          KeyK,
	evdev.KEY_L:          KeyL,
	evdev.KEY_M:          KeyM,
	evdev.KEY_N:          KeyN,
	evdev.KEY_O:          KeyO,
	evdev.KEY_P:          KeyP,
	evdev.KEY_Q:          KeyQ,
	evdev.KEY_R:          KeyR,
	evdev.KEY_S:          KeyS,
	evdev.KEY_T:          KeyT,
	evdev.KEY_U:          KeyU,
	evdev.KEY_V:          KeyV,
	evdev.KEY_W:          KeyW,
	evdev.KEY_X:          KeyX,
	evdev.KEY_Y:          KeyY,
	evdev.KEY_Z:          KeyZ,
}

var buttonMapDRM = map[int]int{
	evdev.BTN_LEFT:   ButtonLeft,
	evdev.BTN_MIDDLE: ButtonMiddle,
	evdev.BTN_RIGHT:  ButtonRight,
}

// Cursor bitmaps: o = black outline, # = white fill, space = transparent.
var cursorArrow = []string{
	"o",
	"oo",
	"o#o",
	"o##o",
	"o###o",
	"o####o",
	"o#####o",
	"o######o",
	"o#######o",
	"o########o",
	"o#####oooo",
	"o##o##o",
	"o#o o##o",
	"oo  o##o",
	"o    o##o",
	"      oo",
}

var cursorFleur = []string{
	"        o",
	"       o#o",
	"      o###o",
	"       o#o",
	"       o#o",
	"       o#o",
	"  o    o#o    o",
	" o#oooo###oooo#o",
	"o###############o",
	" o#oooo###oooo#o",
	"  o    o#o    o",
	"       o#o",
	"       o#o",
	"       o#o",
	"      o###o",
	"       o#o",
	"        o",
}

type drmSetClientCap struct {
	capability uint64
	value      uint64
}

type drmModeGetPlaneRes struct {
	planeIDPtr  uint64
	countPlanes uint32
	_           uint32
}

type drmModeGetPlane struct {
	planeID          uint32
	crtcID           uint32
	fbID             uint32
	possibleCrtcs    uint32
	gammaSize        uint32
	countFormatTypes uint32
	formatTypePtr    uint64
}

type drmModeObjGetProperties struct {
	propsPtr      uint64
	propValuesPtr uint64
	countProps    uint32
	objID         uint32
	objType       uint32
	_             uint32
}

type drmModeGetProperty struct {
	valuesPtr      uint64
	enumBlobPtr    uint64
	propID         uint32
	flags          uint32
	name           [32]byte
	countValues    uint32
	countEnumBlobs uint32
}

type drmModePropertyEnum struct {
	value uint64
	name  [32]byte
}

type drmModeFBCmd2 struct {
	fbID        uint32
	width       uint32
	height      uint32
	pixelFormat uint32
	flags       uint32
	handles     [4]uint32
	pitches     [4]uint32
	offsets     [4]uint32
	_           uint32
	modifier    [4]uint64
}

type drmModeAtomic struct {
	flags         uint32
	countObjs     uint32
	objsPtr       uint64
	countPropsPtr uint64
	propsPtr      uint64
	propValuesPtr uint64
	reserved      uint64
	userData      uint64
}

var (
	ioctlSetClientCap     = ioctl.NewCode(ioctl.Write, uint16(unsafe.Sizeof(drmSetClientCap{})), drm.IOCTLBase, 0x0D)
	ioctlModeGetPlaneRes  = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeGetPlaneRes{})), drm.IOCTLBase, 0xB5)
	ioctlModeGetPlane     = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeGetPlane{})), drm.IOCTLBase, 0xB6)
	ioctlModeAddFB2       = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeFBCmd2{})), drm.IOCTLBase, 0xB8)
	ioctlModeObjGetProps  = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeObjGetProperties{})), drm.IOCTLBase, 0xB9)
	ioctlModeGetProperty  = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeGetProperty{})), drm.IOCTLBase, 0xAA)
	ioctlModeAtomicCommit = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmModeAtomic{})), drm.IOCTLBase, 0xBC)
)

const (
	drmClientCapUniversalPlanes = 2
	drmClientCapAtomic          = 3
	drmModeObjectPlane          = 0xeeeeeeee
	drmModeAtomicNonblock       = 0x0200
	drmPlaneTypeOverlay         = 0
	drmFormatNV12               = 0x3231564e
	drmFormatP010               = 0x30313050
	drmFormatP030               = 0x30333050
	drmModeFBModifiers          = 2
)

type drmGemClose struct {
	handle uint32
	_      uint32
}

var (
	ioctlPrimeFDToHandle = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmPrimeHandle{})), drm.IOCTLBase, 0x2E)
	ioctlGemClose        = ioctl.NewCode(ioctl.Write, uint16(unsafe.Sizeof(drmGemClose{})), drm.IOCTLBase, 0x09)
)

// drmPlane is an overlay plane that scans out NV12 frames, scaled and converted by the display engine.
type drmPlane struct {
	id      uint32
	formats []uint32
	props   map[string]uint32
	enc     map[int]uint64
	rng     [2]uint64
	hasCS   bool

	fbs      [2]yuvFB
	next     int
	on       bool
	rect     image.Rectangle
	title    string
	rejected map[planeKey]bool
	halved   map[planeKey]bool
	noDirect map[planeKey]bool
	noScale  map[planeKey]bool
	direct   bool

	imports    map[*Buffer]*planeImport
	noImport   map[uint32]bool
	shown, old *planeImport
}

// planeImport is a frame's own memory as a framebuffer, held while it is on the plane or until the flip that replaces it.
type planeImport struct {
	fb      uint32
	handles []uint32
	unref   func()
}

func (i *planeImport) drop() {
	if u := i.unref; u != nil {
		i.unref = nil
		u()
	}
}

type planeKey struct {
	size      image.Point
	dst       image.Rectangle
	matrix    int
	fullRange bool
}

type yuvFB struct {
	id, handle uint32
	data       []byte
	pitch      int
	uv         int
	w, h       int
}

func (v *viewDRM) setCap(c uint64) error {
	cc := drmSetClientCap{capability: c, value: 1}

	return ioctl.Do(v.dev.Fd(), uintptr(ioctlSetClientCap), uintptr(unsafe.Pointer(&cc)))
}

// planeInit finds an NV12 overlay plane with atomic properties for every modeset.
func (v *viewDRM) planeInit() {
	if v.setCap(drmClientCapUniversalPlanes) != nil || v.setCap(drmClientCapAtomic) != nil {
		return
	}

	res, err := mode.GetResources(v.dev)
	if err != nil {
		return
	}

	var pr drmModeGetPlaneRes
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeGetPlaneRes), uintptr(unsafe.Pointer(&pr))) != nil || pr.countPlanes == 0 {
		return
	}
	ids := make([]uint32, pr.countPlanes)
	pr.planeIDPtr = uint64(uintptr(unsafe.Pointer(&ids[0])))
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeGetPlaneRes), uintptr(unsafe.Pointer(&pr))) != nil {
		return
	}
	ids = ids[:min(int(pr.countPlanes), len(ids))]

	used := map[uint32]bool{}
	for j := range v.msets {
		ms := &v.msets[j]
		idx := slices.Index(res.Crtcs, ms.mode.Crtc)
		if idx < 0 {
			continue
		}

		for _, id := range ids {
			if used[id] {
				continue
			}
			if p := v.overlayPlane(id, idx); p != nil {
				ms.plane = p
				used[id] = true
				break
			}
		}
	}
}

func (v *viewDRM) overlayPlane(id uint32, crtcIndex int) *drmPlane {
	gp := drmModeGetPlane{planeID: id}
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeGetPlane), uintptr(unsafe.Pointer(&gp))) != nil {
		return nil
	}
	if gp.possibleCrtcs&(1<<crtcIndex) == 0 || gp.countFormatTypes == 0 {
		return nil
	}

	formats := make([]uint32, gp.countFormatTypes)
	gp.formatTypePtr = uint64(uintptr(unsafe.Pointer(&formats[0])))
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeGetPlane), uintptr(unsafe.Pointer(&gp))) != nil {
		return nil
	}
	if !slices.Contains(formats[:min(int(gp.countFormatTypes), len(formats))], drmFormatNV12) {
		return nil
	}

	props, values := v.objectProps(id, drmModeObjectPlane)
	p := &drmPlane{id: id, formats: formats[:min(int(gp.countFormatTypes), len(formats))], noImport: map[uint32]bool{}, props: map[string]uint32{}, enc: map[int]uint64{}, rejected: map[planeKey]bool{}, halved: map[planeKey]bool{}, noDirect: map[planeKey]bool{}, noScale: map[planeKey]bool{}}

	isOverlay := false
	for i, pid := range props {
		name, enums := v.property(pid)
		p.props[name] = pid
		switch name {
		case "type":
			isOverlay = values[i] == drmPlaneTypeOverlay
		case "COLOR_ENCODING":
			for val, n := range enums {
				switch n {
				case "ITU-R BT.601 YCbCr":
					p.enc[601] = val
				case "ITU-R BT.709 YCbCr":
					p.enc[709] = val
				case "ITU-R BT.2020 YCbCr":
					p.enc[2020] = val
				}
			}
		case "COLOR_RANGE":
			p.hasCS = true
			for val, n := range enums {
				switch n {
				case "YCbCr limited range":
					p.rng[0] = val
				case "YCbCr full range":
					p.rng[1] = val
				}
			}
		}
	}

	for _, n := range []string{"FB_ID", "CRTC_ID", "SRC_X", "SRC_Y", "SRC_W", "SRC_H", "CRTC_X", "CRTC_Y", "CRTC_W", "CRTC_H"} {
		if p.props[n] == 0 {
			return nil
		}
	}
	if !isOverlay {
		return nil
	}

	return p
}

func (v *viewDRM) objectProps(id, typ uint32) ([]uint32, []uint64) {
	gp := drmModeObjGetProperties{objID: id, objType: typ}
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeObjGetProps), uintptr(unsafe.Pointer(&gp))) != nil || gp.countProps == 0 {
		return nil, nil
	}

	props := make([]uint32, gp.countProps)
	values := make([]uint64, gp.countProps)
	gp.propsPtr = uint64(uintptr(unsafe.Pointer(&props[0])))
	gp.propValuesPtr = uint64(uintptr(unsafe.Pointer(&values[0])))
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeObjGetProps), uintptr(unsafe.Pointer(&gp))) != nil {
		return nil, nil
	}
	n := min(int(gp.countProps), len(props))

	return props[:n], values[:n]
}

func (v *viewDRM) property(id uint32) (string, map[uint64]string) {
	gp := drmModeGetProperty{propID: id}
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeGetProperty), uintptr(unsafe.Pointer(&gp))) != nil {
		return "", nil
	}

	name := cString(gp.name[:])
	if gp.countEnumBlobs == 0 {
		return name, nil
	}

	enums := make([]drmModePropertyEnum, gp.countEnumBlobs)
	values := make([]uint64, max(gp.countValues, 1))
	gp.enumBlobPtr = uint64(uintptr(unsafe.Pointer(&enums[0])))
	gp.valuesPtr = uint64(uintptr(unsafe.Pointer(&values[0])))
	gp.countValues = uint32(len(values))
	if ioctl.Do(v.dev.Fd(), uintptr(ioctlModeGetProperty), uintptr(unsafe.Pointer(&gp))) != nil {
		return name, nil
	}

	out := map[uint64]string{}
	for _, e := range enums[:min(int(gp.countEnumBlobs), len(enums))] {
		out[e.value] = cString(e.name[:])
	}

	return name, out
}

func cString(b []byte) string {
	if i := slices.Index(b, 0); i >= 0 {
		b = b[:i]
	}

	return string(b)
}

// renderPlane shows a 4:2:0 frame on the overlay plane, with the primary plane holding the background and title.
func (v *viewDRM) renderPlane(ms *mset, f *Frame, r image.Rectangle) bool {
	p := ms.plane
	if p == nil || f.YCbCr == nil || f.rgbCoded() || r.Empty() || f.SubsampleRatio != image.YCbCrSubsampleRatio420 || (f.Rect.Min.X|f.Rect.Min.Y)&1 != 0 {
		return false
	}

	imported := f.Buffer != nil && f.OSD == nil
	direct := imported && slices.Contains(p.formats, f.Buffer.Format) && !p.noImport[f.Buffer.Format]
	scale := imported && f.Scale != nil && !p.noImport[drmFormatNV12]
	if !direct && !scale && f.load() != nil {
		return false
	}

	m := f.Matrix
	if m != 709 && m != 2020 {
		m = 601
	}
	enc, ok := p.enc[m]
	if len(p.enc) == 0 {
		ok = m == 601
	}
	if !ok || f.FullRange && !p.hasCS {
		return false
	}

	key := planeKey{f.Rect.Size(), r, m, f.FullRange}
	if p.rejected[key] {
		return false
	}

	w, h := int(ms.mode.Width), int(ms.mode.Height)
	if !p.on || p.rect != r || p.title != v.title {
		fillPixels(ms.back[:w*h*4], v.bgPixel())
		if v.title != "" {
			c := &wlCanvas{data: ms.back, stride: w * 4, w: w, h: h}
			drawTitleOverlay(c, v.title, v.textColor)
		}
		v.present(ms, w, h)
		p.rect, p.title = r, v.title
	}

	v.waitFlip(ms)

	if direct && !p.noDirect[key] {
		ok, err := v.commitImport(ms, f, r, enc)
		switch {
		case ok:
			ms.flipping = true
			p.on, p.direct = true, true

			return true
		case errors.Is(err, unix.ERANGE):
			p.noDirect[key] = true
		case err != nil:
			p.noImport[f.Buffer.Format] = true
		}
	}

	if scale && (!direct || p.noDirect[key]) && !p.noScale[key] {
		if v.commitScaled(ms, f, r, enc) {
			ms.flipping = true
			p.on, p.direct = true, true

			return true
		}

		p.noScale[key] = true
	}

	if (direct || scale) && f.load() != nil {
		return false
	}

	half := p.halved[key]
	for {
		err := v.commitPlane(ms, f, r, enc, half)
		if err == nil {
			break
		}
		if half || !errors.Is(err, unix.ERANGE) {
			p.rejected[key] = true
			return false
		}
		half = true
		p.halved[key] = true
	}

	ms.flipping = true
	p.on, p.direct = true, false
	p.next = 1 - p.next
	p.flipTo(nil)

	return true
}

// flipTo records what the plane shows from the next flip on: the frame shown before that is free once the flip it replaced has completed.
func (p *drmPlane) flipTo(i *planeImport) {
	if p.old != nil && p.old != p.shown && p.old != i {
		p.old.drop()
	}

	p.old, p.shown = p.shown, i
}

// commitScaled shows f scaled by its caller to the destination size.
func (v *viewDRM) commitScaled(ms *mset, f *Frame, r image.Rectangle, enc uint64) bool {
	w, h := r.Dx()&^1, r.Dy()&^1
	if w == 0 || h == 0 {
		return false
	}

	b, err := f.Scale(w, h)
	if err != nil || b == nil || b.Format != drmFormatNV12 {
		return false
	}

	g := *f
	g.Buffer = b
	g.YCbCr = &image.YCbCr{Rect: image.Rect(0, 0, w, h), SubsampleRatio: f.SubsampleRatio}

	ok, _ := v.commitImport(ms, &g, r, enc)

	return ok
}

// commitImport shows the memory of f on the plane; false with a nil error means the plane did not take this one frame.
func (v *viewDRM) commitImport(ms *mset, f *Frame, r image.Rectangle, enc uint64) (bool, error) {
	p := ms.plane

	i, err := v.importFB(p, f.Buffer)
	if err != nil {
		return false, err
	}

	b := f.Buffer
	props := []uint32{p.props["FB_ID"], p.props["CRTC_ID"],
		p.props["SRC_X"], p.props["SRC_Y"], p.props["SRC_W"], p.props["SRC_H"],
		p.props["CRTC_X"], p.props["CRTC_Y"], p.props["CRTC_W"], p.props["CRTC_H"]}
	values := []uint64{uint64(i.fb), uint64(ms.mode.Crtc),
		uint64(b.X) << 16, uint64(b.Y) << 16, uint64(f.Rect.Dx()) << 16, uint64(f.Rect.Dy()) << 16,
		uint64(int64(r.Min.X)), uint64(int64(r.Min.Y)), uint64(r.Dx()), uint64(r.Dy())}
	if id := p.props["COLOR_ENCODING"]; id != 0 && len(p.enc) > 0 {
		props, values = append(props, id), append(values, enc)
	}
	if id := p.props["COLOR_RANGE"]; id != 0 && p.hasCS {
		rv := p.rng[0]
		if f.FullRange {
			rv = p.rng[1]
		}
		props, values = append(props, id), append(values, rv)
	}

	if err := v.atomicPlane(p.id, props, values, drmModeAtomicNonblock|drmModePageFlipEvent, uint64(ms.mode.Crtc)); err != nil {
		if errors.Is(err, unix.ERANGE) {
			return false, err
		}

		return false, nil
	}

	if i.unref == nil {
		i.unref = func() {}
		if f.Ref != nil && f.Unref != nil {
			f.Ref()
			i.unref = f.Unref
		}
	}

	p.flipTo(i)

	return true, nil
}

// importFB turns the memory of b into a framebuffer, once.
func (v *viewDRM) importFB(p *drmPlane, b *Buffer) (*planeImport, error) {
	if i := p.imports[b]; i != nil {
		return i, nil
	}

	if len(b.Planes) != 2 {
		return nil, errors.New("not two planes")
	}

	cmd := drmModeFBCmd2{width: uint32(b.Width), height: uint32(b.Height), pixelFormat: b.Format, flags: drmModeFBModifiers}
	i := &planeImport{}

	handles := map[int]uint32{}
	for k, pl := range b.Planes {
		h, ok := handles[pl.FD]
		if !ok {
			ph := drmPrimeHandle{fd: int32(pl.FD)}
			if err := ioctl.Do(v.dev.Fd(), uintptr(ioctlPrimeFDToHandle), uintptr(unsafe.Pointer(&ph))); err != nil {
				v.closeHandles(i.handles)
				return nil, err
			}
			h, handles[pl.FD] = ph.handle, ph.handle
			i.handles = append(i.handles, h)
		}

		cmd.handles[k], cmd.pitches[k], cmd.offsets[k], cmd.modifier[k] = h, uint32(pl.Pitch), uint32(pl.Offset), b.Modifier
	}

	if err := ioctl.Do(v.dev.Fd(), uintptr(ioctlModeAddFB2), uintptr(unsafe.Pointer(&cmd))); err != nil {
		v.closeHandles(i.handles)
		return nil, err
	}

	i.fb = cmd.fbID

	if p.imports == nil {
		p.imports = map[*Buffer]*planeImport{}
	}

	if len(p.imports) >= maxImports {
		for k, o := range p.imports {
			if o != p.shown && o != p.old {
				v.freeImport(o)
				delete(p.imports, k)
			}
		}
	}

	p.imports[b] = i

	return i, nil
}

func (v *viewDRM) closeHandles(handles []uint32) {
	for _, h := range handles {
		c := drmGemClose{handle: h}
		_ = ioctl.Do(v.dev.Fd(), uintptr(ioctlGemClose), uintptr(unsafe.Pointer(&c)))
	}
}

func (v *viewDRM) freeImport(i *planeImport) {
	_ = mode.RmFB(v.dev, i.fb)
	v.closeHandles(i.handles)
	i.drop()
}

func (v *viewDRM) freeImports(p *drmPlane) {
	for _, i := range p.imports {
		v.freeImport(i)
	}

	p.imports, p.shown, p.old = nil, nil, nil
}

// commitPlane uploads f, halved in each direction when half is set, and flips the plane to it scaled to r.
func (v *viewDRM) commitPlane(ms *mset, f *Frame, r image.Rectangle, enc uint64, half bool) error {
	p := ms.plane

	srcW, srcH := f.Rect.Dx(), f.Rect.Dy()
	if half {
		srcW, srcH = (srcW+1)/2, (srcH+1)/2
	}

	fb := &p.fbs[p.next]
	sw, sh := (srcW+1)&^1, (srcH+1)&^1
	if fb.data == nil || fb.w != sw || fb.h != sh {
		v.freeYUV(fb)
		if err := v.allocYUV(fb, sw, sh); err != nil {
			return err
		}
	}

	if f.OSD != nil && len(v.video.luma) < 2*f.Rect.Dx() {
		v.video.luma = make([]byte, 2*f.Rect.Dx())
	}
	if half {
		copyNV12Half(fb.data, fb.pitch, fb.uv, sw, sh, f.YCbCr, f.OSD, v.video.luma)
	} else {
		copyNV12(fb.data, fb.pitch, fb.uv, sw, sh, f.YCbCr, f.OSD, v.video.luma)
	}

	props := []uint32{p.props["FB_ID"], p.props["CRTC_ID"],
		p.props["SRC_X"], p.props["SRC_Y"], p.props["SRC_W"], p.props["SRC_H"],
		p.props["CRTC_X"], p.props["CRTC_Y"], p.props["CRTC_W"], p.props["CRTC_H"]}
	values := []uint64{uint64(fb.id), uint64(ms.mode.Crtc),
		0, 0, uint64(srcW) << 16, uint64(srcH) << 16,
		uint64(int64(r.Min.X)), uint64(int64(r.Min.Y)), uint64(r.Dx()), uint64(r.Dy())}
	if id := p.props["COLOR_ENCODING"]; id != 0 && len(p.enc) > 0 {
		props, values = append(props, id), append(values, enc)
	}
	if id := p.props["COLOR_RANGE"]; id != 0 && p.hasCS {
		rv := p.rng[0]
		if f.FullRange {
			rv = p.rng[1]
		}
		props, values = append(props, id), append(values, rv)
	}

	return v.atomicPlane(p.id, props, values, drmModeAtomicNonblock|drmModePageFlipEvent, uint64(ms.mode.Crtc))
}

func (v *viewDRM) hidePlane(ms *mset) {
	p := ms.plane
	if p == nil || !p.on {
		return
	}

	v.waitFlip(ms)
	_ = v.atomicPlane(p.id, []uint32{p.props["FB_ID"], p.props["CRTC_ID"]}, []uint64{0, 0}, 0, 0)
	p.on = false
	p.flipTo(nil)
	p.flipTo(nil)
}

func (v *viewDRM) atomicPlane(id uint32, props []uint32, values []uint64, flags uint32, user uint64) error {
	objs := []uint32{id}
	counts := []uint32{uint32(len(props))}
	a := drmModeAtomic{
		flags:         flags,
		countObjs:     1,
		objsPtr:       uint64(uintptr(unsafe.Pointer(&objs[0]))),
		countPropsPtr: uint64(uintptr(unsafe.Pointer(&counts[0]))),
		propsPtr:      uint64(uintptr(unsafe.Pointer(&props[0]))),
		propValuesPtr: uint64(uintptr(unsafe.Pointer(&values[0]))),
		userData:      user,
	}

	return ioctl.Do(v.dev.Fd(), uintptr(ioctlModeAtomicCommit), uintptr(unsafe.Pointer(&a)))
}

// allocYUV creates a w x h NV12 framebuffer in one dumb buffer, the chroma plane page aligned.
func (v *viewDRM) allocYUV(fb *yuvFB, w, h int) error {
	probe, err := mode.CreateFB(v.dev, uint16(w), uint16(h), 8)
	if err != nil {
		return err
	}
	pitch := int(probe.Pitch)
	_ = mode.DestroyDumb(v.dev, probe.Handle)

	uv := (pitch*h + 4095) &^ 4095
	rows := (uv + pitch*h/2 + pitch - 1) / pitch

	d, err := mode.CreateFB(v.dev, uint16(w), uint16(rows), 8)
	if err != nil {
		return err
	}
	if int(d.Pitch) != pitch {
		_ = mode.DestroyDumb(v.dev, d.Handle)
		return fmt.Errorf("dumb pitch changed: %d != %d", d.Pitch, pitch)
	}

	cmd := drmModeFBCmd2{width: uint32(w), height: uint32(h), pixelFormat: drmFormatNV12}
	cmd.handles[0], cmd.handles[1] = d.Handle, d.Handle
	cmd.pitches[0], cmd.pitches[1] = uint32(pitch), uint32(pitch)
	cmd.offsets[1] = uint32(uv)
	if err := ioctl.Do(v.dev.Fd(), uintptr(ioctlModeAddFB2), uintptr(unsafe.Pointer(&cmd))); err != nil {
		_ = mode.DestroyDumb(v.dev, d.Handle)
		return err
	}

	offset, err := mode.MapDumb(v.dev, d.Handle)
	if err != nil {
		_ = mode.RmFB(v.dev, cmd.fbID)
		_ = mode.DestroyDumb(v.dev, d.Handle)
		return err
	}
	data, err := unix.Mmap(int(v.dev.Fd()), int64(offset), int(d.Size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = mode.RmFB(v.dev, cmd.fbID)
		_ = mode.DestroyDumb(v.dev, d.Handle)
		return err
	}

	*fb = yuvFB{id: cmd.fbID, handle: d.Handle, data: data, pitch: pitch, uv: uv, w: w, h: h}

	return nil
}

func (v *viewDRM) freeYUV(fb *yuvFB) {
	if fb.data == nil {
		return
	}

	_ = unix.Munmap(fb.data)
	_ = mode.RmFB(v.dev, fb.id)
	_ = mode.DestroyDumb(v.dev, fb.handle)
	*fb = yuvFB{}
}
