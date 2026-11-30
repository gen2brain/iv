//go:build linux || freebsd || netbsd || openbsd || dragonfly || x11

package iv

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/render"
	mshm "github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xv"

	"github.com/gen2brain/shm"
)

type viewX11 struct {
	video video

	xc *xgb.Conn
	gc xproto.Gcontext

	window xproto.Window
	screen *xproto.ScreenInfo

	events chan xgb.Event

	shm    xshm
	useShm bool

	bg         color.RGBA
	buf        []byte
	bufW, bufH int

	bgGC xproto.Gcontext

	hasRender bool
	picFormat render.Pictformat
	winPic    render.Picture
	vPix      xproto.Pixmap
	vPic      render.Picture
	vShm      xshm
	vW, vH    int
	vScale    image.Point

	xvTried  bool
	xvPort   xv.Port
	xvID     uint32
	xvAttr   xproto.Atom
	xv709    bool
	xvMatrix int
	xvShm    xshm
	xvImage  *xv.QueryImageAttributesReply
	xvSize   image.Point
	xvMax    image.Point
	xvActive bool

	cursorFont xproto.Font
	cursors    map[Cursor]xproto.Cursor

	keyPressHandler      KeyPressHandler
	keyReleaseHandler    KeyReleaseHandler
	buttonPressHandler   ButtonPressHandler
	buttonReleaseHandler ButtonReleaseHandler
	motionHandler        MotionHandler
	scrollHandler        ScrollHandler
	enterHandler         EnterHandler
	leaveHandler         LeaveHandler
	resizeHandler        ResizeHandler
	createdHandler       CreatedHandler
	closedHandler        ClosedHandler

	winWidth, winHeight       int
	screenWidth, screenHeight int

	fullscreen bool
	running    bool

	last       image.Image
	shmPending int
	path       int

	syncOpcode       byte
	syncBasic        uint32
	syncExt          uint32
	syncValue        int64
	syncPending      int64
	syncPendingExt   bool
	syncConfigure    int64
	syncConfigureExt bool

	atomProtocols    xproto.Atom
	atomSyncRequest  xproto.Atom
	atomFrameDrawn   xproto.Atom
	atomFrameTimings xproto.Atom
	frameDrawn       bool
	frameTimings     bool
	frameWait        int64

	refresh time.Duration
	tickAt  time.Time
	ticked  bool

	connected atomic.Bool
}

func newX11(opts Options) (*viewX11, error) {
	v := &viewX11{}
	v.cursors = map[Cursor]xproto.Cursor{}

	var err error
	xgb.Logger = log.New(io.Discard, "", 0)

	v.xc, err = xgb.NewConn()
	if err != nil {
		return v, fmt.Errorf("cannot create connection: %w", err)
	}

	v.useShm = true
	if err := mshm.Init(v.xc); err != nil {
		v.useShm = false
	}

	v.connected.Store(true)

	v.screen = xproto.Setup(v.xc).DefaultScreen(v.xc)
	v.window, err = xproto.NewWindowId(v.xc)
	if err != nil {
		return v, fmt.Errorf("cannot create window id: %w", err)
	}

	v.winWidth = opts.Width
	v.winHeight = opts.Height

	v.screenWidth = int(v.screen.WidthInPixels)
	v.screenHeight = int(v.screen.HeightInPixels)

	col, err := parseHexColor(opts.BackgroundColor)
	if err != nil {
		return v, fmt.Errorf("cannot parse color: %w", err)
	}
	v.bg = col
	backPixel := uint32(col.A)<<24 + uint32(col.R)<<16 + uint32(col.G)<<8 + uint32(col.B)

	x := int16(int(v.screenWidth)/2 - v.winWidth/2)
	y := int16(int(v.screenHeight)/2 - v.winHeight/2)

	err = xproto.CreateWindowChecked(v.xc, v.screen.RootDepth, v.window, v.screen.Root,
		x, y, uint16(opts.Width), uint16(opts.Height), 0,
		xproto.WindowClassInputOutput, v.screen.RootVisual,
		xproto.CwBackPixel|xproto.CwEventMask,
		[]uint32{
			backPixel,
			xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease |
				xproto.EventMaskPointerMotion | xproto.EventMaskEnterWindow | xproto.EventMaskLeaveWindow |
				xproto.EventMaskExposure | xproto.EventMaskStructureNotify,
		},
	).Check()
	if err != nil {
		return v, fmt.Errorf("cannot create window: %w", err)
	}

	v.gc, err = xproto.NewGcontextId(v.xc)
	if err != nil {
		return v, fmt.Errorf("cannot create gc id: %w", err)
	}

	if err := xproto.CreateGCChecked(v.xc, v.gc, xproto.Drawable(v.window), 0, nil).Check(); err != nil {
		return v, fmt.Errorf("cannot create gc: %w", err)
	}

	err = v.setClass(opts.AppID)
	if err != nil {
		return v, fmt.Errorf("cannot set class: %w", err)
	}

	err = v.setNormalHints()
	if err != nil {
		return v, fmt.Errorf("cannot set normal hints: %w", err)
	}

	err = v.SetTitle(" ")
	if err != nil {
		return v, fmt.Errorf("cannot set title: %w", err)
	}

	v.bgGC, err = xproto.NewGcontextId(v.xc)
	if err != nil {
		return v, fmt.Errorf("cannot create gc id: %w", err)
	}

	if err := xproto.CreateGCChecked(v.xc, v.bgGC, xproto.Drawable(v.window), xproto.GcForeground, []uint32{backPixel}).Check(); err != nil {
		return v, fmt.Errorf("cannot create gc: %w", err)
	}

	v.initFrameSync()
	v.initRender()

	v.events = make(chan xgb.Event)

	go func(conn *xgb.Conn) {
		for {
			if !v.connected.Load() {
				return
			}

			ev, err := conn.WaitForEvent()
			if err == nil && ev == nil {
				event := xproto.DestroyNotifyEvent{Event: xproto.DestroyNotify, Window: v.window}
				v.events <- event

				return
			}

			if err == nil {
				v.events <- ev
			}
		}
	}(v.xc)

	xproto.MapWindow(v.xc, v.window)

	return v, nil
}

func (v *viewX11) Driver() string {
	return "x11"
}

func (v *viewX11) Display(ctx context.Context, img image.Image, args ...any) error {
	if len(args) > 0 {
		title, ok := args[0].(string)
		if !ok {
			return fmt.Errorf("invalid argument: %v", args[0])
		}

		if title != "" {
			err := v.SetTitle(title)
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}

				return fmt.Errorf("cannot set title: %w", err)
			}
		}
	}

	if err := v.prepare(img); err != nil {
		return err
	}

	event := xproto.ExposeEvent{Window: v.window, Width: uint16(v.winWidth), Height: uint16(v.winHeight)}
	xproto.SendEvent(v.xc, false, v.window, xproto.EventMaskExposure, string(event.Bytes()))

	v.last = img

	return v.run(ctx, img, nil, nil)
}

// Present draws img and waits until the compositor has presented it, or the next refresh tick without frame timings, or ctx is done.
func (v *viewX11) Present(ctx context.Context, img image.Image) error {
	if err := v.prepare(img); err != nil {
		return err
	}

	v.last = img
	v.put(img)

	var wake <-chan time.Time
	v.ticked = true
	if v.frameWait == 0 || !v.frameTimings {
		t := time.NewTimer(v.nextTick())
		defer t.Stop()
		wake = t.C
		v.ticked = false
	}

	return v.run(ctx, img, func() bool { return v.ticked && v.frameWait == 0 && v.shmPending == 0 }, wake)
}

// PresentFrame presents a video frame like Present, converting and scaling it as the backend allows.
func (v *viewX11) PresentFrame(ctx context.Context, f *Frame) error {
	return v.Present(ctx, f)
}

// FramePath names how the last frame was shown, empty when the last image shown was not a frame.
func (v *viewX11) FramePath() string {
	if _, ok := v.last.(*Frame); !ok {
		return ""
	}

	switch v.path {
	case pathXv:
		return "XVideo"
	case pathRender:
		return "XRender"
	}

	return "CPU"
}

func (v *viewX11) run(ctx context.Context, img image.Image, done func() bool, wake <-chan time.Time) error {
	if v.running {
		return nil
	}

	v.running = true

	defer func() {
		v.running = false
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
			wake = nil
			v.ticked = true
		case ev := <-v.events:
			if ctx.Err() != nil {
				return nil
			}

			switch e := ev.(type) {
			case xproto.ConfigureNotifyEvent:
				v.refresh = 0
				if v.syncPending != 0 {
					v.syncConfigure, v.syncConfigureExt = v.syncPending, v.syncPendingExt
					v.syncPending = 0
				}

				if int(e.Width) != v.winWidth || int(e.Height) != v.winHeight {
					v.winWidth = int(e.Width)
					v.winHeight = int(e.Height)

					if v.resizeHandler != nil {
						v.resizeHandler(v.winWidth, v.winHeight)
					}
				}

				if v.syncConfigure != 0 && v.last != nil {
					v.repaint()
				}
			case xproto.KeyPressEvent:
				if v.keyPressHandler != nil {
					v.keyPressHandler(int(e.Detail))
				}
			case xproto.KeyReleaseEvent:
				if v.keyReleaseHandler != nil {
					v.keyReleaseHandler(int(e.Detail))
				}
			case xproto.ButtonPressEvent:
				if int(e.Detail) == ScrollUp || int(e.Detail) == ScrollDown {
					if v.scrollHandler != nil {
						v.scrollHandler(int(e.Detail))
					}
				} else {
					if v.buttonPressHandler != nil {
						v.buttonPressHandler(int(e.Detail))
					}
				}
			case xproto.ButtonReleaseEvent:
				if v.buttonReleaseHandler != nil {
					v.buttonReleaseHandler(int(e.Detail))
				}
			case xproto.MotionNotifyEvent:
				if v.motionHandler != nil {
					v.motionHandler(int(e.EventX), int(e.EventY))
				}
			case xproto.EnterNotifyEvent:
				if v.enterHandler != nil {
					v.enterHandler()
				}
			case xproto.LeaveNotifyEvent:
				if v.leaveHandler != nil {
					v.leaveHandler()
				}
			case xproto.MapNotifyEvent:
				if v.createdHandler != nil {
					v.createdHandler()
				}
			case xproto.ExposeEvent:
				if e.Count == 0 {
					v.put(img)
				}
			case xproto.ClientMessageEvent:
				v.clientMessage(e)
			case mshm.CompletionEvent:
				v.shmPending = max(v.shmPending-1, 0)
			case xproto.DestroyNotifyEvent:
				if v.closedHandler != nil {
					v.closedHandler()
				}

				return nil
			}
		}

		if done != nil && done() {
			return nil
		}
	}
}

func (v *viewX11) ToggleFullscreen() error {
	name := "_NET_WM_STATE"
	atomState, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return err
	}

	name = "_NET_WM_STATE_FULLSCREEN"
	atomStateFullscreen, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return err
	}

	data := make([]uint32, 5)
	data[0] = uint32(2) // _NET_WM_STATE_TOGGLE
	data[1] = uint32(atomStateFullscreen.Atom)

	ev := &xproto.ClientMessageEvent{
		Format: 32,
		Window: v.window,
		Type:   atomState.Atom,
		Data:   xproto.ClientMessageDataUnionData32New(data),
	}

	evMask := xproto.EventMaskSubstructureNotify | xproto.EventMaskSubstructureRedirect
	if err := xproto.SendEventChecked(v.xc, false, v.screen.Root, uint32(evMask), string(ev.Bytes())).Check(); err != nil {
		return err
	}

	v.fullscreen = !v.fullscreen

	return nil
}

func (v *viewX11) Fullscreen() bool {
	return v.fullscreen
}

func (v *viewX11) Maximize() error {
	name := "_NET_WM_STATE"
	atomState, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return err
	}

	name = "_NET_WM_STATE_MAXIMIZED_HORZ"
	atomHorz, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return err
	}

	name = "_NET_WM_STATE_MAXIMIZED_VERT"
	atomVert, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return err
	}

	data := make([]uint32, 5)
	data[0] = uint32(1) // _NET_WM_STATE_ADD
	data[1] = uint32(atomHorz.Atom)
	data[2] = uint32(atomVert.Atom)

	ev := &xproto.ClientMessageEvent{
		Format: 32,
		Window: v.window,
		Type:   atomState.Atom,
		Data:   xproto.ClientMessageDataUnionData32New(data),
	}

	evMask := xproto.EventMaskSubstructureNotify | xproto.EventMaskSubstructureRedirect
	return xproto.SendEventChecked(v.xc, false, v.screen.Root, uint32(evMask), string(ev.Bytes())).Check()
}

// x11Glyph maps a cursor to a core "cursor" font glyph (grabbing uses fleur, no closed-hand glyph exists).
func x11Glyph(c Cursor) uint16 {
	switch c {
	case CursorPointer:
		return 60 // hand2
	case CursorGrab:
		return 58 // hand1
	case CursorGrabbing:
		return 52 // fleur
	case CursorText:
		return 152 // xterm
	case CursorCrosshair:
		return 34 // crosshair
	default:
		return 68 // left_ptr
	}
}

func (v *viewX11) cursorFor(c Cursor) (xproto.Cursor, error) {
	if cur, ok := v.cursors[c]; ok {
		return cur, nil
	}

	if v.cursorFont == 0 {
		f, err := xproto.NewFontId(v.xc)
		if err != nil {
			return 0, err
		}
		if err := xproto.OpenFontChecked(v.xc, f, uint16(len("cursor")), "cursor").Check(); err != nil {
			return 0, err
		}
		v.cursorFont = f
	}

	cid, err := xproto.NewCursorId(v.xc)
	if err != nil {
		return 0, err
	}

	g := x11Glyph(c)
	if err := xproto.CreateGlyphCursorChecked(v.xc, cid, v.cursorFont, v.cursorFont,
		g, g+1, 0, 0, 0, 0xffff, 0xffff, 0xffff).Check(); err != nil {
		return 0, err
	}

	v.cursors[c] = cid

	return cid, nil
}

func (v *viewX11) SetCursor(c Cursor) error {
	cid, err := v.cursorFor(c)
	if err != nil {
		return err
	}

	return xproto.ChangeWindowAttributesChecked(v.xc, v.window, xproto.CwCursor, []uint32{uint32(cid)}).Check()
}

func (v *viewX11) Raise() error {
	name := "_NET_ACTIVE_WINDOW"
	atom, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return err
	}

	data := make([]uint32, 5)
	data[0] = uint32(1)

	ev := &xproto.ClientMessageEvent{
		Format: 32,
		Window: v.window,
		Type:   atom.Atom,
		Data:   xproto.ClientMessageDataUnionData32New(data),
	}

	evMask := xproto.EventMaskSubstructureNotify | xproto.EventMaskSubstructureRedirect
	if err := xproto.SendEventChecked(v.xc, false, v.screen.Root, uint32(evMask), string(ev.Bytes())).Check(); err != nil {
		return err
	}

	xproto.ConfigureWindow(v.xc, v.window, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove})

	return nil
}

func (v *viewX11) SetTitle(title string) error {
	title = cleanTitle(title, maxTitleX11)

	netName, err := v.atom("_NET_WM_NAME")
	if err != nil {
		return err
	}

	utf8String, err := v.atom("UTF8_STRING")
	if err != nil {
		return err
	}

	err = xproto.ChangePropertyChecked(v.xc, xproto.PropModeReplace, v.window,
		netName, utf8String, 8, uint32(len(title)), []byte(title)).Check()
	if err != nil {
		return err
	}

	typ, data := xproto.Atom(xproto.AtomString), latin1(title)
	if data == nil {
		if typ, err = v.atom("COMPOUND_TEXT"); err != nil {
			return err
		}

		data = []byte("\x1b%G" + title + "\x1b%@")
	}

	return xproto.ChangePropertyChecked(v.xc, xproto.PropModeReplace, v.window,
		xproto.AtomWmName, typ, 8, uint32(len(data)), data).Check()
}

const maxTitleX11 = 1 << 16

func latin1(s string) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xFF {
			return nil
		}

		b = append(b, byte(r))
	}

	return b
}

const maxIconX11 = 128

func scaleIconDown(src *image.RGBA, max int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= max && h <= max {
		return src
	}

	nw, nh := max, max
	if w >= h {
		nh = max * h / w
	} else {
		nw = max * w / h
	}
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + y*h/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + x*w/nw
			so := sy*src.Stride + sx*4
			do := y*dst.Stride + x*4
			copy(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}

	return dst
}

func (v *viewX11) SetIcon(img image.Image) error {
	src := scaleIconDown(imageToRGBA(img), maxIconX11)
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()

	buf := make([]byte, (2+w*h)*4)
	xgb.Put32(buf[0:], uint32(w))
	xgb.Put32(buf[4:], uint32(h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := y*src.Stride + x*4
			argb := uint32(src.Pix[o+3])<<24 | uint32(src.Pix[o])<<16 | uint32(src.Pix[o+1])<<8 | uint32(src.Pix[o+2])
			xgb.Put32(buf[(2+y*w+x)*4:], argb)
		}
	}

	name := "_NET_WM_ICON"
	atom, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return err
	}

	return xproto.ChangePropertyChecked(v.xc, xproto.PropModeReplace, v.window,
		atom.Atom, xproto.AtomCardinal, 32, uint32(len(buf)/4), buf).Check()
}

func (v *viewX11) ScreenSize() (int, int) {
	return v.screenWidth, v.screenHeight
}

func (v *viewX11) WindowSize() (int, int) {
	return v.winWidth, v.winHeight
}

func (v *viewX11) Close() error {
	var e error

	if v.xc == nil {
		return nil
	}

	if err := v.imageDestroy(); err != nil {
		e = errors.Join(e, err)
	}

	v.freeFrame()
	if v.hasRender {
		render.FreePicture(v.xc, v.winPic)
	}
	if v.xvPort != 0 {
		v.stopXv()
		xv.UngrabPort(v.xc, v.xvPort, xproto.TimeCurrentTime)
		_ = v.xvShm.free(v.xc)
	}
	xproto.FreeGC(v.xc, v.bgGC)

	for _, cid := range v.cursors {
		_ = xproto.FreeCursorChecked(v.xc, cid).Check()
	}
	if v.cursorFont != 0 {
		_ = xproto.CloseFontChecked(v.xc, v.cursorFont).Check()
	}

	err := xproto.FreeGCChecked(v.xc, v.gc).Check()
	if err != nil {
		e = errors.Join(e, err)
	}

	err = xproto.DestroyWindowChecked(v.xc, v.window).Check()
	if err != nil {
		e = errors.Join(e, err)
	}

	v.xc.Close()
	v.xc = nil

	v.connected.Store(false)

	if v.closedHandler != nil {
		v.closedHandler()
	}

	if errors.Is(err, io.EOF) {
		return nil
	}

	return e
}

func (v *viewX11) Clear() {
	if !v.useShm {
		xproto.ClearArea(v.xc, false, v.window, 0, 0, 0, 0)
		return
	}

	if err := v.ensureBuffer(); err != nil {
		return
	}

	fillPixels(v.shm.data, v.bgPixel())
	v.imageShmPut()
}

func (v *viewX11) SetKeyPressHandler(handler KeyPressHandler) {
	v.keyPressHandler = handler
}

func (v *viewX11) SetKeyReleaseHandler(handler KeyReleaseHandler) {
	v.keyReleaseHandler = handler
}

func (v *viewX11) SetButtonPressHandler(handler ButtonPressHandler) {
	v.buttonPressHandler = handler
}

func (v *viewX11) SetButtonReleaseHandler(handler ButtonReleaseHandler) {
	v.buttonReleaseHandler = handler
}

func (v *viewX11) SetMotionHandler(handler MotionHandler) {
	v.motionHandler = handler
}

func (v *viewX11) SetScrollHandler(handler ScrollHandler) {
	v.scrollHandler = handler
}

func (v *viewX11) SetEnterHandler(handler EnterHandler) {
	v.enterHandler = handler
}

func (v *viewX11) SetLeaveHandler(handler LeaveHandler) {
	v.leaveHandler = handler
}

func (v *viewX11) SetResizeHandler(handler ResizeHandler) {
	v.resizeHandler = handler
}

func (v *viewX11) SetCreatedHandler(handler CreatedHandler) {
	v.createdHandler = handler
}

func (v *viewX11) SetClosedHandler(handler ClosedHandler) {
	v.closedHandler = handler
}

func (v *viewX11) ensureBuffer() error {
	if v.shm.data != nil && v.bufW == v.winWidth && v.bufH == v.winHeight {
		return nil
	}

	if err := v.imageDestroy(); err != nil {
		return err
	}

	if err := v.shm.alloc(v.xc, v.winWidth*v.winHeight*4); err != nil {
		return err
	}

	v.bufW = v.winWidth
	v.bufH = v.winHeight

	return nil
}

func (v *viewX11) imageDestroy() error {
	v.bufW = 0
	v.bufH = 0

	return v.shm.free(v.xc)
}

func (v *viewX11) compose(data []byte, img image.Image) {
	r := layout(v.bufW, v.bufH, 0, img)

	fillAround(data, v.bufW, v.bufH, r, v.bgPixel())
	blitImage(data, v.bufW, r, img, true, &v.video)
}

// initRender finds the window's RENDER format for scaling frames on the server.
func (v *viewX11) initRender() {
	if !v.useShm || render.Init(v.xc) != nil {
		return
	}

	ver, err := render.QueryVersion(v.xc, 0, 11).Reply()
	if err != nil || ver.MajorVersion == 0 && ver.MinorVersion < 10 {
		return
	}

	formats, err := render.QueryPictFormats(v.xc).Reply()
	if err != nil {
		return
	}

	var format render.Pictformat
	for _, s := range formats.Screens {
		for _, d := range s.Depths {
			for _, vis := range d.Visuals {
				if vis.Visual == v.screen.RootVisual {
					format = vis.Format
				}
			}
		}
	}
	if format == 0 {
		return
	}

	if v.winPic, err = render.NewPictureId(v.xc); err != nil {
		return
	}
	if render.CreatePictureChecked(v.xc, v.winPic, xproto.Drawable(v.window), format, 0, nil).Check() != nil {
		return
	}

	v.picFormat = format
	v.hasRender = true
}

func (v *viewX11) renderFrame(img image.Image) (*Frame, bool) {
	f, ok := img.(*Frame)

	return f, ok && v.hasRender && f.YCbCr != nil && !f.Rect.Empty()
}

// uploadFrame converts f at its own size into the frame pixmap.
func (v *viewX11) uploadFrame(f *Frame) error {
	sw, sh := f.Rect.Dx(), f.Rect.Dy()
	if v.vShm.data == nil || v.vW != sw || v.vH != sh {
		if err := v.allocFrame(sw, sh); err != nil {
			return err
		}
	}

	blitImage(v.vShm.data, sw, image.Rect(0, 0, sw, sh), f, true, &v.video)

	mshm.PutImage(v.xc, xproto.Drawable(v.vPix), v.gc, uint16(sw), uint16(sh), 0, 0, uint16(sw), uint16(sh), 0, 0,
		v.screen.RootDepth, xproto.ImageFormatZPixmap, 1, v.vShm.seg, 0)
	v.shmPending++

	return nil
}

func (v *viewX11) allocFrame(w, h int) error {
	v.freeFrame()

	if err := v.vShm.alloc(v.xc, w*h*4); err != nil {
		return err
	}

	var err error
	if v.vPix, err = xproto.NewPixmapId(v.xc); err != nil {
		v.freeFrame()
		return err
	}
	xproto.CreatePixmap(v.xc, v.screen.RootDepth, v.vPix, xproto.Drawable(v.window), uint16(w), uint16(h))

	if v.vPic, err = render.NewPictureId(v.xc); err != nil {
		v.freeFrame()
		return err
	}
	render.CreatePicture(v.xc, v.vPic, xproto.Drawable(v.vPix), v.picFormat, render.CpRepeat, []uint32{render.RepeatPad})
	render.SetPictureFilter(v.xc, v.vPic, uint16(len("bilinear")), "bilinear", nil)

	v.vW, v.vH = w, h
	v.vScale = image.Point{}

	return nil
}

func (v *viewX11) freeFrame() {
	if v.vPic != 0 {
		render.FreePicture(v.xc, v.vPic)
		v.vPic = 0
	}
	if v.vPix != 0 {
		xproto.FreePixmap(v.xc, v.vPix)
		v.vPix = 0
	}
	_ = v.vShm.free(v.xc)
	v.vW, v.vH = 0, 0
}

type xshm struct {
	id   int
	seg  mshm.Seg
	data []byte
}

func (s *xshm) alloc(xc *xgb.Conn, size int) error {
	if err := s.free(xc); err != nil {
		return err
	}

	id, err := shm.Get(shm.IPC_PRIVATE, size, shm.IPC_CREAT|0666)
	if err != nil {
		return err
	}

	data, err := shm.At(id, 0, 0)
	if err != nil {
		_ = shm.Rm(id)
		return err
	}

	seg, err := mshm.NewSegId(xc)
	if err != nil {
		_ = shm.Dt(data)
		_ = shm.Rm(id)
		return err
	}
	mshm.Attach(xc, seg, uint32(id), false)

	s.id, s.seg, s.data = id, seg, data

	return nil
}

func (s *xshm) free(xc *xgb.Conn) error {
	if s.data == nil {
		return nil
	}

	mshm.Detach(xc, s.seg)
	err := errors.Join(shm.Dt(s.data), shm.Rm(s.id))
	*s = xshm{}

	return err
}

// fillBars fills the window outside r with the background.
func (v *viewX11) fillBars(r image.Rectangle) {
	var bars []xproto.Rectangle
	for _, b := range barRects(v.winWidth, v.winHeight, r) {
		bars = append(bars, xproto.Rectangle{X: int16(b.Min.X), Y: int16(b.Min.Y), Width: uint16(b.Dx()), Height: uint16(b.Dy())})
	}
	if len(bars) > 0 {
		xproto.PolyFillRectangle(v.xc, xproto.Drawable(v.window), v.bgGC, bars)
	}
}

// putFrame scales the frame pixmap into the window and fills the bars around it.
func (v *viewX11) putFrame(f *Frame) {
	r := layout(v.winWidth, v.winHeight, 0, f)
	v.fillBars(r)

	if r.Empty() {
		return
	}

	if s := r.Size(); s != v.vScale {
		render.SetPictureTransform(v.xc, v.vPic, render.Transform{
			Matrix11: render.Fixed((int64(v.vW)<<16 + int64(s.X)/2) / int64(s.X)),
			Matrix22: render.Fixed((int64(v.vH)<<16 + int64(s.Y)/2) / int64(s.Y)),
			Matrix33: 1 << 16,
		})
		v.vScale = s
	}

	render.Composite(v.xc, render.PictOpSrc, v.vPic, 0, v.winPic, 0, 0, 0, 0,
		int16(r.Min.X), int16(r.Min.Y), uint16(r.Dx()), uint16(r.Dy()))
}

const (
	pathCPU = iota
	pathRender
	pathXv
)

const (
	fourccI420 = 0x30323449
	fourccYV12 = 0x32315659
)

// initXv grabs an Xv port that takes I420 or YV12 images.
func (v *viewX11) initXv() {
	v.xvTried = true
	if !v.useShm || xv.Init(v.xc) != nil {
		return
	}

	adaptors, err := xv.QueryAdaptors(v.xc, v.window).Reply()
	if err != nil {
		return
	}

	for _, a := range adaptors.Info {
		if a.Type&xv.TypeImageMask == 0 || a.Type&xv.TypeInputMask == 0 {
			continue
		}

		formats, err := xv.ListImageFormats(v.xc, a.BaseId).Reply()
		if err != nil {
			continue
		}

		var id uint32
		for _, f := range formats.Format {
			if f.Id == fourccI420 || f.Id == fourccYV12 && id == 0 {
				id = f.Id
			}
		}
		if id == 0 {
			continue
		}

		for p := range xv.Port(a.NumPorts) {
			port := a.BaseId + p
			if r, err := xv.GrabPort(v.xc, port, xproto.TimeCurrentTime).Reply(); err != nil || r.Result != xv.GrabPortStatusSuccess {
				continue
			}

			v.xvPort, v.xvID = port, id
			v.xvMax = v.xvMaxImage()
			v.initXvAttributes()

			return
		}
	}
}

// xvMaxImage returns the largest image the port takes, from its XV_IMAGE encoding.
func (v *viewX11) xvMaxImage() image.Point {
	enc, err := xv.QueryEncodings(v.xc, v.xvPort).Reply()
	if err != nil {
		return image.Point{}
	}

	for _, e := range enc.Info {
		if strings.TrimRight(e.Name, "\x00") == "XV_IMAGE" {
			return image.Pt(int(e.Width), int(e.Height))
		}
	}

	return image.Point{}
}

func (v *viewX11) initXvAttributes() {
	attrs, err := xv.QueryPortAttributes(v.xc, v.xvPort).Reply()
	if err != nil {
		return
	}

	for _, a := range attrs.Attributes {
		name := strings.TrimRight(a.Name, "\x00")
		switch {
		case name == "XV_SYNC_TO_VBLANK" && a.Flags&xv.AttributeFlagSettable != 0:
			if atom, err := v.atom(name); err == nil {
				xv.SetPortAttribute(v.xc, v.xvPort, atom, 1)
			}
		case (name == "XV_ITURBT_709" || name == "XV_COLORSPACE") && a.Flags&xv.AttributeFlagSettable != 0 && a.Max >= 1:
			if atom, err := v.atom(name); err == nil {
				v.xvAttr, v.xv709 = atom, true
			}
		}
	}
}

// xvFrame reports whether Xv can show img: 4:2:0 at an even origin in limited range, in a matrix the port offers.
func (v *viewX11) xvFrame(img image.Image) (*Frame, bool) {
	f, ok := img.(*Frame)
	if !ok || f.YCbCr == nil || f.Rect.Empty() || f.SubsampleRatio != image.YCbCrSubsampleRatio420 || f.FullRange ||
		(f.Rect.Min.X|f.Rect.Min.Y)&1 != 0 {
		return f, false
	}

	if f.Matrix == 2020 || f.rgbCoded() {
		return f, false
	}

	if !v.xvTried {
		v.initXv()
	}

	size := f.Rect.Size()

	return f, v.xvPort != 0 && (f.Matrix != 709 || v.xv709) && size.X <= v.xvMax.X && size.Y <= v.xvMax.Y
}

// uploadXv copies f into the Xv image.
func (v *viewX11) uploadXv(f *Frame) error {
	if size := f.Rect.Size(); v.xvImage == nil || v.xvSize != size {
		a, err := xv.QueryImageAttributes(v.xc, v.xvPort, v.xvID, uint16(size.X), uint16(size.Y)).Reply()
		if err != nil {
			return err
		}
		if len(a.Pitches) < 3 || len(a.Offsets) < 3 {
			return fmt.Errorf("xv image has %d planes", len(a.Pitches))
		}
		if int(a.Width) < size.X || int(a.Height) < size.Y {
			return fmt.Errorf("xv image %dx%d is smaller than %v", a.Width, a.Height, size)
		}
		v.xvImage = nil
		if err := v.xvShm.alloc(v.xc, int(a.DataSize)); err != nil {
			return err
		}
		v.xvImage, v.xvSize = a, size
	}

	if f.OSD != nil && len(v.video.luma) < f.Rect.Dx() {
		v.video.luma = make([]byte, f.Rect.Dx())
	}
	copyXv(v.xvShm.data, v.xvImage, f.YCbCr, f.OSD, v.video.luma, v.xvID == fourccYV12)

	if v.xvAttr != 0 && f.Matrix != v.xvMatrix {
		val := int32(0)
		if f.Matrix == 709 {
			val = 1
		}
		xv.SetPortAttribute(v.xc, v.xvPort, v.xvAttr, val)
		v.xvMatrix = f.Matrix
	}

	v.xvActive = true

	return nil
}

// copyXv writes a 4:2:0 picture at an even origin into a planar Xv image, repeating the last row and column out to its size.
func copyXv(dst []byte, img *xv.QueryImageAttributesReply, src *image.YCbCr, osd *image.Alpha, luma []byte, yv12 bool) {
	pitches, offsets := img.Pitches, img.Offsets
	x0, y0 := src.Rect.Min.X, src.Rect.Min.Y
	w, h := src.Rect.Dx(), src.Rect.Dy()
	iw, ih := max(int(img.Width), w), max(int(img.Height), h)

	for y := range ih {
		sy := y0 + min(y, h-1)
		ys := src.Y[src.YOffset(x0, sy):][:w]
		if osd != nil {
			ys = brighten(luma[:w], ys, osd, x0, sy)
		}
		row := dst[int(offsets[0])+y*int(pitches[0]):][:iw]
		copy(row, ys)
		for x := w; x < iw; x++ {
			row[x] = row[w-1]
		}
	}

	u, vp := 1, 2
	if yv12 {
		u, vp = 2, 1
	}
	cw, sw := (iw+1)/2, (w+1)/2
	put := func(i, cy, c int, plane []byte) {
		row := dst[int(offsets[i])+cy*int(pitches[i]):][:cw]
		copy(row, plane[c:c+sw])
		for x := sw; x < cw; x++ {
			row[x] = row[sw-1]
		}
	}
	for cy := range (ih + 1) / 2 {
		c := src.COffset(x0, y0+min(2*cy, h-1))
		put(u, cy, c, src.Cb)
		put(vp, cy, c, src.Cr)
	}
}

// putXv shows the Xv image scaled into the window and fills the bars around it.
func (v *viewX11) putXv(f *Frame) {
	r := layout(v.winWidth, v.winHeight, 0, f)
	v.fillBars(r)

	if r.Empty() {
		return
	}

	xv.ShmPutImage(v.xc, v.xvPort, xproto.Drawable(v.window), v.gc, v.xvShm.seg, v.xvID, 0,
		0, 0, uint16(v.xvSize.X), uint16(v.xvSize.Y),
		int16(r.Min.X), int16(r.Min.Y), uint16(r.Dx()), uint16(r.Dy()),
		v.xvImage.Width, v.xvImage.Height, 1)
	v.shmPending++
}

func (v *viewX11) stopXv() {
	if v.xvActive {
		xv.StopVideo(v.xc, v.xvPort, xproto.Drawable(v.window))
		v.xvActive = false
	}
}

func (v *viewX11) bgPixel() [4]byte {
	return [4]byte{v.bg.B, v.bg.G, v.bg.R, 0xff}
}

func (v *viewX11) imageShmPut() {
	mshm.PutImage(v.xc, xproto.Drawable(v.window), v.gc,
		uint16(v.bufW), uint16(v.bufH), // TotalWidth, TotalHeight,
		0, 0, // SrcX, SrcY,
		uint16(v.bufW), uint16(v.bufH), // SrcWidth, SrcHeight,
		0, 0, // DstX, DstY,
		v.screen.RootDepth, xproto.ImageFormatZPixmap, 1, v.shm.seg, 0)
	v.shmPending++
}

// prepare composes img into the SHM buffer, or uploads a frame for RENDER to scale.
func (v *viewX11) prepare(img image.Image) error {
	if f, ok := v.xvFrame(img); ok && v.uploadXv(f) == nil {
		v.path = pathXv

		return nil
	}

	v.stopXv()

	if f, ok := v.renderFrame(img); ok {
		if err := v.uploadFrame(f); err != nil {
			return fmt.Errorf("cannot upload frame: %w", err)
		}
		v.path = pathRender

		return nil
	}

	v.path = pathCPU
	if v.useShm {
		if err := v.ensureBuffer(); err != nil {
			return fmt.Errorf("cannot create image: %w", err)
		}
		v.compose(v.shm.data, img)
	}

	return nil
}

func (v *viewX11) put(img image.Image) {
	v.beginFrame()
	f, _ := img.(*Frame)
	switch {
	case v.path == pathXv && f != nil:
		v.putXv(f)
	case v.path == pathRender && f != nil:
		v.putFrame(f)
	case v.useShm:
		v.imageShmPut()
	default:
		v.imagePut(img)
	}
	v.endFrame()
}

func (v *viewX11) repaint() {
	if v.path != pathCPU {
		v.put(v.last)
		return
	}

	if v.useShm {
		if err := v.ensureBuffer(); err != nil {
			return
		}
		v.compose(v.shm.data, v.last)
	}
	v.put(v.last)
}

func (v *viewX11) beginFrame() {
	if v.syncExt == 0 {
		return
	}

	if v.syncConfigure != 0 && v.syncConfigureExt {
		v.syncValue = v.syncConfigure + v.syncConfigure%2
		v.syncConfigure = 0
	}

	if v.syncValue%2 == 0 {
		v.syncValue++
		v.setCounter(v.syncExt, v.syncValue)
	}
}

func (v *viewX11) endFrame() {
	if v.syncExt == 0 {
		return
	}

	if v.syncValue%2 == 1 {
		v.syncValue++
		v.setCounter(v.syncExt, v.syncValue)
		if v.frameDrawn {
			v.frameWait = v.syncValue
		}
	}

	if v.syncConfigure != 0 && !v.syncConfigureExt {
		v.setCounter(v.syncBasic, v.syncConfigure)
		v.syncConfigure = 0
	}
}

func (v *viewX11) clientMessage(e xproto.ClientMessageEvent) {
	d := e.Data.Data32
	switch {
	case e.Type == v.atomFrameDrawn && v.atomFrameDrawn != 0 && !v.frameTimings,
		e.Type == v.atomFrameTimings && v.atomFrameTimings != 0 && v.frameTimings:
		if serial := int64(d[1])<<32 | int64(d[0]); v.frameWait != 0 && serial >= v.frameWait {
			v.frameWait = 0
		}
	case e.Type == v.atomProtocols && v.atomSyncRequest != 0 && xproto.Atom(d[0]) == v.atomSyncRequest:
		v.syncPending = int64(d[3])<<32 | int64(d[2])
		v.syncPendingExt = d[4] != 0
	}
}

// initFrameSync sets up _NET_WM_SYNC_REQUEST counters and detects _NET_WM_FRAME_DRAWN and _NET_WM_FRAME_TIMINGS support.
func (v *viewX11) initFrameSync() {
	ext, err := xproto.QueryExtension(v.xc, 4, "SYNC").Reply()
	if err != nil || !ext.Present {
		return
	}
	v.syncOpcode = ext.MajorOpcode

	buf := make([]byte, 8)
	buf[0], buf[1] = v.syncOpcode, 0
	xgb.Put16(buf[2:], 2)
	buf[4], buf[5] = 3, 1
	cookie := v.xc.NewCookie(true, true)
	v.xc.NewRequest(buf, cookie)
	if _, err := cookie.Reply(); err != nil {
		return
	}

	for _, c := range []*uint32{&v.syncBasic, &v.syncExt} {
		id, err := v.xc.NewId()
		if err != nil {
			return
		}
		buf := v.counterRequest(2, id, 0)
		v.xc.NewRequest(buf, v.xc.NewCookie(false, false))
		*c = id
	}

	counter, err1 := v.atom("_NET_WM_SYNC_REQUEST_COUNTER")
	v.atomProtocols, _ = v.atom("WM_PROTOCOLS")
	v.atomSyncRequest, _ = v.atom("_NET_WM_SYNC_REQUEST")
	v.atomFrameDrawn, _ = v.atom("_NET_WM_FRAME_DRAWN")
	v.atomFrameTimings, _ = v.atom("_NET_WM_FRAME_TIMINGS")
	supported, err2 := v.atom("_NET_SUPPORTED")
	if err1 != nil || err2 != nil || v.atomProtocols == 0 || v.atomSyncRequest == 0 {
		v.syncExt = 0
		return
	}

	counters := make([]byte, 8)
	xgb.Put32(counters, v.syncBasic)
	xgb.Put32(counters[4:], v.syncExt)
	xproto.ChangeProperty(v.xc, xproto.PropModeReplace, v.window, counter, xproto.AtomCardinal, 32, 2, counters)

	protocols := make([]byte, 4)
	xgb.Put32(protocols, uint32(v.atomSyncRequest))
	xproto.ChangeProperty(v.xc, xproto.PropModeAppend, v.window, v.atomProtocols, xproto.AtomAtom, 32, 1, protocols)

	reply, err := xproto.GetProperty(v.xc, false, v.screen.Root, supported, xproto.AtomAtom, 0, 4096).Reply()
	if err == nil && reply.Format == 32 && v.atomFrameDrawn != 0 {
		for i := 0; i+4 <= len(reply.Value); i += 4 {
			switch xproto.Atom(xgb.Get32(reply.Value[i:])) {
			case v.atomFrameDrawn:
				v.frameDrawn = true
			case v.atomFrameTimings:
				v.frameTimings = v.atomFrameTimings != 0
			}
		}
	}
}

func (v *viewX11) counterRequest(minor byte, counter uint32, value int64) []byte {
	buf := make([]byte, 16)
	buf[0], buf[1] = v.syncOpcode, minor
	xgb.Put16(buf[2:], 4)
	xgb.Put32(buf[4:], counter)
	xgb.Put32(buf[8:], uint32(value>>32))
	xgb.Put32(buf[12:], uint32(value))

	return buf
}

func (v *viewX11) setCounter(counter uint32, value int64) {
	v.xc.NewRequest(v.counterRequest(3, counter, value), v.xc.NewCookie(false, false))
}

func (v *viewX11) atom(name string) (xproto.Atom, error) {
	reply, err := xproto.InternAtom(v.xc, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, err
	}

	return reply.Atom, nil
}

// nextTick returns the time until the next refresh-rate tick.
func (v *viewX11) nextTick() time.Duration {
	if v.refresh == 0 {
		v.refresh = v.refreshInterval()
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

// refreshInterval returns the frame period of the monitor under the window center, from RandR.
func (v *viewX11) refreshInterval() time.Duration {
	const fallback = time.Second / 60

	if err := randr.Init(v.xc); err != nil {
		return fallback
	}

	res, err := randr.GetScreenResourcesCurrent(v.xc, v.window).Reply()
	if err != nil {
		return fallback
	}

	pos, err := xproto.TranslateCoordinates(v.xc, v.window, v.screen.Root, 0, 0).Reply()
	if err != nil {
		return fallback
	}
	cx, cy := int(pos.DstX)+v.winWidth/2, int(pos.DstY)+v.winHeight/2

	period := time.Duration(0)
	for _, crtc := range res.Crtcs {
		info, err := randr.GetCrtcInfo(v.xc, crtc, res.ConfigTimestamp).Reply()
		if err != nil || info.Mode == 0 {
			continue
		}

		i := slices.IndexFunc(res.Modes, func(m randr.ModeInfo) bool { return m.Id == uint32(info.Mode) })
		if i < 0 {
			continue
		}

		m := res.Modes[i]
		vtotal := int64(m.Vtotal)
		if m.ModeFlags&randr.ModeFlagDoubleScan != 0 {
			vtotal *= 2
		}
		if m.ModeFlags&randr.ModeFlagInterlace != 0 {
			vtotal /= 2
		}
		if m.DotClock == 0 || m.Htotal == 0 || vtotal == 0 {
			continue
		}

		p := time.Duration(int64(m.Htotal) * vtotal * int64(time.Second) / int64(m.DotClock))
		inside := cx >= int(info.X) && cx < int(info.X)+int(info.Width) && cy >= int(info.Y) && cy < int(info.Y)+int(info.Height)
		if inside || period == 0 {
			period = p
		}
		if inside {
			break
		}
	}

	if period <= 0 {
		return fallback
	}

	return period
}

func (v *viewX11) imagePut(img image.Image) {
	size := v.winWidth * v.winHeight * 4
	if len(v.buf) != size {
		v.buf = make([]byte, size)
	}
	v.bufW = v.winWidth
	v.bufH = v.winHeight

	v.compose(v.buf, img)

	widthPerReq := v.bufW
	rowPerReq := xPutImageReqDataSize / (widthPerReq * 4)
	dataPerReq := rowPerReq * widthPerReq * 4

	start := 0
	end := 0
	dstY := 0

	for end < len(v.buf) {
		end = start + dataPerReq
		if end > len(v.buf) {
			end = len(v.buf)
		}

		data := v.buf[start:end]
		heightPerReq := len(data) / (widthPerReq * 4)

		xproto.PutImage(v.xc, xproto.ImageFormatZPixmap, xproto.Drawable(v.window), v.gc,
			uint16(widthPerReq), uint16(heightPerReq),
			0, int16(dstY),
			0, v.screen.RootDepth, data)

		start = end
		dstY += rowPerReq
	}
}

func (v *viewX11) setClass(class string) error {
	raw := make([]byte, len(class)+len(class)+2)
	copy(raw, class)
	copy(raw[(len(class)+1):], class)

	err := xproto.ChangePropertyChecked(v.xc, xproto.PropModeReplace, v.window,
		xproto.AtomWmClass, xproto.AtomString, 8, uint32(len(raw)), raw).Check()
	if err != nil {
		return err
	}

	return nil
}

func (v *viewX11) setNormalHints() error {
	nh := &normalHints{}
	nh.Flags = sizeHintUSPosition | sizeHintPWinGravity
	nh.WinGravity = xproto.GravityCenter
	nh.X = int(v.screenWidth)/2 - v.winWidth/2
	nh.Y = int(v.screenHeight)/2 - v.winHeight/2

	data := []uint{
		nh.Flags,
		uint(nh.X), uint(nh.Y), nh.Width, nh.Height,
		nh.MinWidth, nh.MinHeight,
		nh.MaxWidth, nh.MaxHeight,
		nh.WidthInc, nh.HeightInc,
		nh.MinAspectNum, nh.MinAspectDen,
		nh.MaxAspectNum, nh.MaxAspectDen,
		nh.BaseWidth, nh.BaseHeight,
		nh.WinGravity,
	}

	buf := make([]byte, len(data)*4)
	for i, d := range data {
		xgb.Put32(buf[(i*4):], uint32(d))
	}

	err := xproto.ChangePropertyChecked(v.xc, xproto.PropModeReplace, v.window,
		xproto.AtomWmNormalHints, xproto.AtomWmSizeHints, 32, uint32(len(buf)/4), buf).Check()
	if err != nil {
		return err
	}

	return nil
}

type normalHints struct {
	Flags                      uint
	X, Y                       int
	Width, Height              uint
	MinWidth, MinHeight        uint
	MaxWidth, MaxHeight        uint
	WidthInc, HeightInc        uint
	MinAspectNum, MinAspectDen uint
	MaxAspectNum, MaxAspectDen uint
	BaseWidth, BaseHeight      uint
	WinGravity                 uint
}

const (
	xPutImageReqSizeMax   = (1 << 16) * 4
	xPutImageReqSizeFixed = 28
	xPutImageReqDataSize  = xPutImageReqSizeMax - xPutImageReqSizeFixed
)

const (
	sizeHintUSPosition  = 1
	sizeHintPWinGravity = 512
)

const (
	KeySpace        = 65
	KeyEscape       = 9
	KeyEnter        = 36
	KeyTab          = 23
	KeyBackspace    = 22
	KeyInsert       = 118
	KeyDelete       = 119
	KeyRight        = 114
	KeyLeft         = 113
	KeyDown         = 116
	KeyUp           = 111
	KeyPageUp       = 112
	KeyPageDown     = 117
	KeyHome         = 110
	KeyEnd          = 115
	KeyCapsLock     = 66
	KeyScrollLock   = 78
	KeyNumLock      = 77
	KeyPrintScreen  = 107
	KeyPause        = 127
	KeyF1           = 67
	KeyF2           = 68
	KeyF3           = 69
	KeyF4           = 70
	KeyF5           = 71
	KeyF6           = 72
	KeyF7           = 73
	KeyF8           = 74
	KeyF9           = 75
	KeyF10          = 76
	KeyF11          = 95
	KeyF12          = 96
	KeyLeftShift    = 50
	KeyLeftControl  = 37
	KeyLeftAlt      = 64
	KeyLeftSuper    = 133
	KeyRightShift   = 62
	KeyRightControl = 105
	KeyRightAlt     = 108
	KeyRightSuper   = 134
	KeyLeftBracket  = 34
	KeyBackSlash    = 51
	KeyRightBracket = 35
	KeyGrave        = 49
	KeyKp0          = 90
	KeyKp1          = 87
	KeyKp2          = 88
	KeyKp3          = 89
	KeyKp4          = 83
	KeyKp5          = 84
	KeyKp6          = 85
	KeyKp7          = 79
	KeyKp8          = 80
	KeyKp9          = 81
	KeyKpDecimal    = 91
	KeyKpDivide     = 106
	KeyKpMultiply   = 63
	KeyKpSubtract   = 82
	KeyKpAdd        = 8
	KeyKpEnter      = 104
	KeyApostrophe   = 48
	KeyComma        = 59
	KeyMinus        = 20
	KeyPeriod       = 60
	KeySlash        = 61
	Key0            = 19
	Key1            = 10
	Key2            = 11
	Key3            = 12
	Key4            = 13
	Key5            = 14
	Key6            = 15
	Key7            = 16
	Key8            = 17
	Key9            = 18
	KeySemicolon    = 47
	KeyEqual        = 21
	KeyA            = 38
	KeyB            = 56
	KeyC            = 54
	KeyD            = 40
	KeyE            = 26
	KeyF            = 41
	KeyG            = 42
	KeyH            = 43
	KeyI            = 31
	KeyJ            = 44
	KeyK            = 45
	KeyL            = 46
	KeyM            = 58
	KeyN            = 57
	KeyO            = 32
	KeyP            = 33
	KeyQ            = 24
	KeyR            = 27
	KeyS            = 39
	KeyT            = 28
	KeyU            = 30
	KeyV            = 55
	KeyW            = 25
	KeyX            = 53
	KeyY            = 29
	KeyZ            = 52

	ButtonLeft   = 1
	ButtonMiddle = 2
	ButtonRight  = 3

	ScrollUp   = 4
	ScrollDown = 5
)
