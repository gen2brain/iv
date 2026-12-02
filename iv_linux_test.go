//go:build linux

package iv

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NeowayLabs/drm/mode"
	"github.com/gen2brain/wl"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xv"
	"golang.org/x/sys/unix"
)

func TestElideTitle(t *testing.T) {
	short := "a.jpg"
	if got := elideTitle(short, 10000); got != short {
		t.Errorf("short title changed: %q", got)
	}

	long := "/home/user/pictures/some-very-long-filename.jpg"
	full := measureTitle(long)
	for _, mw := range []int{full - 1, full / 2, full / 3} {
		got := elideTitle(long, mw)

		if measureTitle(got) > mw {
			t.Errorf("maxWidth=%d: %q measures %d > max", mw, got, measureTitle(got))
		}
		if !strings.Contains(got, "...") {
			t.Errorf("maxWidth=%d: %q missing ellipsis", mw, got)
		}
		if !strings.HasPrefix(got, "/") || !strings.HasSuffix(got, ".jpg") {
			t.Errorf("maxWidth=%d: %q dropped start/end", mw, got)
		}
	}

	if got := elideTitle(long, 5); got != "" {
		t.Errorf("tiny width should yield empty, got %q", got)
	}
}

func TestScaleIconDown(t *testing.T) {
	small := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if got := scaleIconDown(small, maxIconX11); got != small {
		t.Error("icon within max should be returned as-is")
	}

	big := image.NewRGBA(image.Rect(0, 0, 512, 256))
	got := scaleIconDown(big, maxIconX11)
	if got.Bounds().Dx() != maxIconX11 || got.Bounds().Dy() != maxIconX11/2 {
		t.Errorf("scaled to %dx%d, want %dx%d", got.Bounds().Dx(), got.Bounds().Dy(), maxIconX11, maxIconX11/2)
	}
}

func TestWLCanvas(t *testing.T) {
	data := make([]byte, 2*4)

	bgra := &wlCanvas{data: data, stride: 2 * 4, w: 2, h: 1, useXBGR: false}
	bgra.Set(0, 0, color.RGBA{R: 0x11, G: 0x22, B: 0x33, A: 0xff})
	if data[0] != 0x33 || data[1] != 0x22 || data[2] != 0x11 || data[3] != 0xff {
		t.Errorf("BGRA order wrong: %v", data[:4])
	}

	rgba := &wlCanvas{data: data, stride: 2 * 4, w: 2, h: 1, useXBGR: true}
	rgba.Set(1, 0, color.RGBA{R: 0x11, G: 0x22, B: 0x33, A: 0xff})
	if data[4] != 0x11 || data[5] != 0x22 || data[6] != 0x33 || data[7] != 0xff {
		t.Errorf("RGBA order wrong: %v", data[4:8])
	}

	bgra.Set(-1, 0, color.RGBA{R: 1, G: 2, B: 3, A: 4})
	bgra.Set(5, 5, color.RGBA{R: 1, G: 2, B: 3, A: 4})
}

func TestWaylandKeyRepeatStops(t *testing.T) {
	v := &viewWayland{repeatRate: 25, repeatDelay: 0}
	presses := 0
	v.SetKeyPressHandler(func(int) { presses++ })

	press := func() {
		_ = v.onKey(nil, wl.Keyboard{}, 0, 0, uint32(KeyRight-8), wl.KeyboardKeyStatePressed)
	}

	press()
	if v.repeatKey != KeyRight {
		t.Fatalf("repeatKey = %d after press, want %d", v.repeatKey, KeyRight)
	}

	_ = v.onKeyboardLeave(nil, wl.Keyboard{}, 0, wl.Surface{})
	if v.repeatKey != 0 {
		t.Fatalf("repeatKey = %d after keyboard leave, want 0", v.repeatKey)
	}

	press()
	_ = v.onRepeatInfo(nil, wl.Keyboard{}, 0, 600)
	if v.repeatKey != 0 {
		t.Fatalf("repeatKey = %d after repeat rate 0, want 0", v.repeatKey)
	}

	v.fireRepeat()

	press()
	if v.repeatKey != 0 {
		t.Fatalf("repeatKey = %d after press with repeat disabled, want 0", v.repeatKey)
	}

	if presses != 3 {
		t.Fatalf("presses = %d, want 3", presses)
	}
}

func TestDRMFlipEvents(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	v := &viewDRM{dev: r, flips: make(chan uint32, 8)}
	v.msets = []mset{{mode: &mode.Modeset{Crtc: 41}, flipping: true}, {mode: &mode.Modeset{Crtc: 42}, flipping: true}}
	go v.readFlips()

	event := func(typ uint32, crtc uint64) []byte {
		b := make([]byte, 32)
		binary.NativeEndian.PutUint32(b, typ)
		binary.NativeEndian.PutUint32(b[4:], 32)
		binary.NativeEndian.PutUint64(b[8:], crtc)
		return b
	}

	buf := append(event(0x01, 41), event(drmEventFlipComplete, 42)...)
	if _, err := w.Write(append(buf, event(drmEventFlipComplete, 41)...)); err != nil {
		t.Fatal(err)
	}

	for _, want := range []uint32{42, 41} {
		select {
		case crtc, ok := <-v.flips:
			if !ok || crtc != want {
				t.Fatalf("flip crtc = %d, %v, want %d", crtc, ok, want)
			}
			v.flipDone(crtc, ok)
		case <-time.After(time.Second):
			t.Fatalf("no flip event for crtc %d", want)
		}
	}

	if v.msets[0].flipping || v.msets[1].flipping {
		t.Fatal("still flipping after both flips completed")
	}

	v.msets[0].flipping = true
	w.Close()
	v.waitFlip(&v.msets[0])
	if v.msets[0].flipping || !v.msets[0].noFlip {
		t.Fatalf("after device close: flipping %v noFlip %v, want false true", v.msets[0].flipping, v.msets[0].noFlip)
	}
}

func TestX11FrameSyncMessages(t *testing.T) {
	v := &viewX11{atomProtocols: 10, atomSyncRequest: 11, atomFrameDrawn: 12}
	msg := func(typ xproto.Atom, d ...uint32) xproto.ClientMessageEvent {
		data := make([]uint32, 5)
		copy(data, d)
		return xproto.ClientMessageEvent{Format: 32, Type: typ, Data: xproto.ClientMessageDataUnionData32New(data)}
	}

	v.frameWait = 1<<32 | 6
	v.clientMessage(msg(12, 4, 1))
	if v.frameWait == 0 {
		t.Fatal("frame drawn for an older serial cleared the wait")
	}
	v.clientMessage(msg(12, 6, 1))
	if v.frameWait != 0 {
		t.Fatalf("frameWait = %d after frame drawn for the awaited serial, want 0", v.frameWait)
	}

	v.atomFrameTimings, v.frameTimings = 13, true
	v.frameWait = 7
	v.clientMessage(msg(12, 7, 0))
	if v.frameWait == 0 {
		t.Fatal("frame drawn cleared the wait although frame timings are supported")
	}
	v.clientMessage(msg(13, 7, 0, 0, 16667))
	if v.frameWait != 0 {
		t.Fatalf("frameWait = %d after frame timings for the awaited serial, want 0", v.frameWait)
	}

	v.clientMessage(msg(10, 11, 0, 8, 2, 1))
	if v.syncPending != 2<<32|8 || !v.syncPendingExt {
		t.Fatalf("sync request: pending %d ext %v, want %d true", v.syncPending, v.syncPendingExt, int64(2<<32|8))
	}

	v.syncPending = 0
	v.clientMessage(msg(10, 99, 0, 8, 2, 1))
	if v.syncPending != 0 {
		t.Fatal("WM_PROTOCOLS message for another protocol was taken as a sync request")
	}
}

func TestCopyXv(t *testing.T) {
	full := image.NewYCbCr(image.Rect(0, 0, 21, 15), image.YCbCrSubsampleRatio420)
	for i := range full.Y {
		full.Y[i] = byte(i*7 + 3)
	}
	for i := range full.Cb {
		full.Cb[i], full.Cr[i] = byte(i*13+1), byte(255-i*29)
	}
	osd := image.NewAlpha(image.Rect(4, 3, 9, 6))
	for i := range osd.Pix {
		osd.Pix[i] = byte(40 + i*9)
	}

	for _, r := range []image.Rectangle{full.Rect, image.Rect(2, 2, 20, 14), image.Rect(2, 4, 17, 13), image.Rect(4, 2, 18, 15)} {
		for _, yv12 := range []bool{false, true} {
			for _, o := range []*image.Alpha{nil, osd} {
				src := full.SubImage(r).(*image.YCbCr)
				iw, ih := (r.Dx()+1)&^1, (r.Dy()+1)&^1
				cw, ch := iw/2, ih/2
				pitches := []uint32{uint32(iw + 5), uint32(cw + 3), uint32(cw + 3)}
				offsets := []uint32{7, uint32(7 + int(pitches[0])*ih + 2), uint32(9 + int(pitches[0])*ih + int(pitches[1])*ch + 4)}
				dst := make([]byte, int(offsets[2])+int(pitches[2])*ch)
				img := &xv.QueryImageAttributesReply{Width: uint16(iw), Height: uint16(ih), Pitches: pitches, Offsets: offsets}

				copyXv(dst, img, src, o, make([]byte, r.Dx()), yv12)

				lumaAt := func(px, py int) byte { return dst[int(offsets[0])+py*int(pitches[0])+px] }
				for py := range ih {
					for px := range iw {
						if want := lumaAt(min(px, r.Dx()-1), min(py, r.Dy()-1)); lumaAt(px, py) != want {
							t.Fatalf("%v: padding at %d,%d = %d, want %d", r, px, py, lumaAt(px, py), want)
						}
					}
				}

				u, v := 1, 2
				if yv12 {
					u, v = 2, 1
				}
				for y := r.Min.Y; y < r.Max.Y; y++ {
					for x := r.Min.X; x < r.Max.X; x++ {
						c := src.YCbCrAt(x, y)
						yy := c.Y
						if o != nil {
							yy += byte((int(255-yy)*int(o.AlphaAt(x, y).A) + 127) / 255)
						}
						px, py := x-r.Min.X, y-r.Min.Y
						if got := dst[int(offsets[0])+py*int(pitches[0])+px]; got != yy {
							t.Fatalf("%v yv12=%v: Y at %d,%d = %d, want %d", r, yv12, x, y, got, yy)
						}
						ci := (py/2)*int(pitches[1]) + px/2
						if got := dst[int(offsets[u])+ci]; got != c.Cb {
							t.Fatalf("%v yv12=%v: Cb at %d,%d = %d, want %d", r, yv12, x, y, got, c.Cb)
						}
						if got := dst[int(offsets[v])+ci]; got != c.Cr {
							t.Fatalf("%v yv12=%v: Cr at %d,%d = %d, want %d", r, yv12, x, y, got, c.Cr)
						}
					}
				}
			}
		}
	}
}

func TestFeedbackLinearNV12(t *testing.T) {
	entry := func(format uint32, modifier uint64) []byte {
		b := make([]byte, 16)
		binary.NativeEndian.PutUint32(b, format)
		binary.NativeEndian.PutUint64(b[8:], modifier)
		return b
	}
	table := slices.Concat(entry(0x34325258, 0), entry(drmFormatNV12, 0x0100000000000001), entry(drmFormatNV12, 0), entry(drmFormatP010, 5))
	index := func(i ...uint16) []byte {
		b := make([]byte, 2*len(i))
		for k, v := range i {
			binary.NativeEndian.PutUint16(b[2*k:], v)
		}
		return b
	}

	for _, c := range []struct {
		idx  []byte
		want []yuvLayout
	}{
		{index(0, 1), []yuvLayout{{drmFormatNV12, 0x0100000000000001}}},
		{index(2), []yuvLayout{{drmFormatNV12, 0}}},
		{index(0, 1, 2), []yuvLayout{{drmFormatNV12, 0x0100000000000001}, {drmFormatNV12, 0}}},
		{index(3), []yuvLayout{{drmFormatP010, 5}}},
		{index(7), nil},
		{index(), nil},
	} {
		if got := feedbackYUV(table, c.idx); !slices.Equal(got, c.want) {
			t.Errorf("indices %v: %v, want %v", c.idx, got, c.want)
		}
	}
}

func TestWaylandYUVMode(t *testing.T) {
	frame := func(ratio image.YCbCrSubsampleRatio, r image.Rectangle, matrix int, full bool) *Frame {
		return &Frame{YCbCr: image.NewYCbCr(image.Rect(0, 0, 64, 48), ratio).SubImage(r).(*image.YCbCr), Matrix: matrix, FullRange: full}
	}
	f709 := frame(image.YCbCrSubsampleRatio420, image.Rect(0, 0, 64, 48), 709, false)

	if k := colorKey(f709); k != [2]uint32{2, 2} {
		t.Fatalf("colorKey 709 limited = %v", k)
	}
	if k := colorKey(frame(image.YCbCrSubsampleRatio420, image.Rect(0, 0, 8, 8), 0, true)); k != [2]uint32{4, 1} {
		t.Fatalf("colorKey default full = %v", k)
	}
	if k := colorKey(frame(image.YCbCrSubsampleRatio420, image.Rect(0, 0, 8, 8), 2020, false)); k != [2]uint32{6, 2} {
		t.Fatalf("colorKey 2020 limited = %v", k)
	}

	all := map[[2]uint32]bool{}
	for _, c := range []uint32{2, 4, 6} {
		for _, r := range []uint32{1, 2} {
			all[[2]uint32{c, r}] = true
		}
	}

	for _, c := range []struct {
		name string
		y    wlYUV
		f    *Frame
		want int
	}{
		{"shm", wlYUV{shm: true, hasCRM: true, matrices: all}, f709, yuvShm},
		{"shm before dmabuf", wlYUV{shm: true, linear: true, hasCRM: true, matrices: all}, f709, yuvShm},
		{"dmabuf", wlYUV{linear: true, hasCRM: true, matrices: all}, f709, yuvDmabuf},
		{"dmabuf failed", wlYUV{linear: true, failed: true, hasCRM: true, matrices: all}, f709, yuvNone},
		{"no color representation", wlYUV{shm: true, linear: true}, f709, yuvNone},
		{"matrix not offered", wlYUV{shm: true, hasCRM: true, matrices: map[[2]uint32]bool{{1, 1}: true}}, f709, yuvNone},
		{"4:4:4", wlYUV{shm: true, hasCRM: true, matrices: all}, frame(image.YCbCrSubsampleRatio444, image.Rect(0, 0, 64, 48), 709, false), yuvNone},
		{"odd origin", wlYUV{shm: true, hasCRM: true, matrices: all}, frame(image.YCbCrSubsampleRatio420, image.Rect(1, 0, 64, 48), 709, false), yuvNone},
		{"nothing offered", wlYUV{hasCRM: true, matrices: all}, f709, yuvNone},
	} {
		if got := c.y.mode(c.f); got != c.want {
			t.Errorf("%s: mode %d, want %d", c.name, got, c.want)
		}
	}
}

func TestLatin1(t *testing.T) {
	if got := latin1("café ü"); string(got) != "caf\xe9 \xfc" {
		t.Errorf("latin1 = %q", got)
	}
	if got := latin1("Čačak"); got != nil {
		t.Errorf("latin1 of non-Latin-1 = %q, want nil", got)
	}
}

func TestDrawText(t *testing.T) {
	ink := func(useXBGR bool, s string) ([]byte, int) {
		c := &wlCanvas{data: make([]byte, 80*24*4), stride: 80 * 4, w: 80, h: 24, useXBGR: useXBGR}
		drawText(c, 2, 2, s, color.RGBA{255, 0, 0, 255})

		n := 0
		for i := 0; i < len(c.data); i += 4 {
			if c.data[i]|c.data[i+1]|c.data[i+2] != 0 {
				n++
			}
		}

		return c.data, n
	}

	missing, _ := ink(true, "\U0010FFFD")
	for _, s := range []string{"Ђ", "ж", "č", "Ž", "đ"} {
		data, n := ink(true, s)
		if n < 10 {
			t.Errorf("%q: %d pixels of ink", s, n)
		}
		if bytes.Equal(data, missing) {
			t.Errorf("%q draws the missing-glyph box", s)
		}
	}

	for _, useXBGR := range []bool{true, false} {
		data, _ := ink(useXBGR, "H")
		red, partial := 0, 0
		if !useXBGR {
			red = 2
		}

		for i := 0; i < len(data); i += 4 {
			if data[i+red] == 255 && data[i+(2-red)] != 0 || data[i+1] != 0 {
				t.Fatalf("useXBGR=%v: wrong channel at %d: %v", useXBGR, i/4, data[i:i+4])
			}
			if v := data[i+red]; v > 0 && v < 255 {
				partial++
			}
		}

		if partial == 0 {
			t.Errorf("useXBGR=%v: no anti-aliased pixels", useXBGR)
		}
	}

	if h := titleTextHeight(); h < 12 || h > 18 {
		t.Errorf("title text height %d", h)
	}
}

func TestDRMSignalCloses(t *testing.T) {
	v := &viewDRM{}

	closed := false
	v.closedHandler = func() { closed = true }

	v.watchSignals()
	defer close(v.sigDone)

	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = unix.Kill(os.Getpid(), unix.SIGHUP)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := v.run(ctx, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	if ctx.Err() != nil {
		t.Fatal("run did not return on SIGHUP")
	}
	if !closed {
		t.Error("closed handler not called")
	}
}

func TestImportHolds(t *testing.T) {
	type counted struct {
		b    *importedBuf
		f    *Frame
		refs int
	}

	newFrame := func() *counted {
		c := &counted{b: &importedBuf{ready: true}}
		c.f = &Frame{Ref: func() { c.refs++ }, Unref: func() { c.refs-- }}

		return c
	}

	var y wlYUV

	show := func(c *counted) {
		if y.current != c.b {
			c.b.hold(c.f)
			c.b.busy = true
		}

		y.setCurrent(c.b)
	}

	a, b := newFrame(), newFrame()

	show(a)
	show(a)

	if a.refs != 1 {
		t.Fatalf("shown twice: %d references", a.refs)
	}

	y.released(a.b)

	if a.refs != 1 {
		t.Fatalf("released while current: %d references", a.refs)
	}

	show(b)

	if a.refs != 0 || b.refs != 1 {
		t.Fatalf("replaced after its release: %d and %d references", a.refs, b.refs)
	}

	show(a)

	if a.refs != 1 || b.refs != 1 {
		t.Fatalf("replaced before its release: %d and %d references", a.refs, b.refs)
	}

	y.released(b.b)

	if b.refs != 0 {
		t.Fatalf("released after it was replaced: %d references", b.refs)
	}

	y.setCurrent(nil)

	if a.refs != 1 {
		t.Fatalf("hidden before its release: %d references", a.refs)
	}

	y.released(a.b)
	y.released(a.b)

	if a.refs != 0 {
		t.Fatalf("after all releases: %d references", a.refs)
	}
}

func TestImportable(t *testing.T) {
	y := wlYUV{hasCRM: true, layouts: map[yuvLayout]bool{{drmFormatNV12, 7}: true}, matrices: map[[2]uint32]bool{}}

	frame := func() *Frame {
		return &Frame{Matrix: 709, Buffer: &Buffer{Format: drmFormatNV12, Modifier: 7, Planes: make([]BufferPlane, 2)}}
	}

	y.matrices[colorKey(frame())] = true

	if !y.importable(frame()) {
		t.Error("refused")
	}

	for name, change := range map[string]func(f *Frame){
		"no buffer": func(f *Frame) { f.Buffer = nil },
		"format":    func(f *Frame) { f.Buffer.Format++ },
		"modifier":  func(f *Frame) { f.Buffer.Modifier++ },
		"planes":    func(f *Frame) { f.Buffer.Planes = f.Buffer.Planes[:1] },
		"matrix":    func(f *Frame) { f.Matrix = 601 },
		"range":     func(f *Frame) { f.FullRange = true },
		"coding":    func(f *Frame) { f.Matrix = MatrixGBR },
	} {
		f := frame()
		change(f)

		if y.importable(f) {
			t.Errorf("%s accepted", name)
		}
	}

	y.rejected = map[yuvLayout]bool{{drmFormatNV12, 7}: true}

	if y.importable(frame()) {
		t.Error("accepted after a rejection")
	}
}

func TestOSDOverlay(t *testing.T) {
	pic := image.Rect(0, 0, 1920, 1080)

	for _, c := range []struct{ mask, shown, want image.Rectangle }{
		{image.Rect(32, 1000, 232, 1048), pic, image.Rect(32, 1000, 232, 1048)},
		{image.Rect(32, 1000, 232, 1048), image.Rect(0, 30, 960, 570), image.Rect(16, 530, 116, 554)},
		{image.Rect(1800, 1000, 2100, 1048), pic, image.Rect(1800, 1000, 1920, 1048)},
	} {
		if got := osdRect(c.mask, pic, c.shown); got != c.want {
			t.Errorf("%v in %v: %v, want %v", c.mask, c.shown, got, c.want)
		}
	}

	m := image.NewAlpha(image.Rect(5, 6, 8, 8))
	for i := range m.Pix {
		m.Pix[i] = uint8(10 + i)
	}

	dst := make([]byte, 3*2*4)
	osdPixels(dst, m)

	for i, v := range dst {
		if want := uint8(10 + i/4); v != want {
			t.Fatalf("byte %d is %d, want %d", i, v, want)
		}
	}
}

func TestFrameLoad(t *testing.T) {
	f := &Frame{YCbCr: &image.YCbCr{Rect: image.Rect(0, 0, 4, 2)}}
	if err := f.load(); err != nil {
		t.Fatal(err)
	}

	f.Buffer = &Buffer{}
	if err := f.load(); err == nil {
		t.Error("loaded without a Load")
	}

	n := 0
	f.Load = func() error {
		n++
		*f.YCbCr = *image.NewYCbCr(f.Rect, image.YCbCrSubsampleRatio420)

		return nil
	}

	for range 2 {
		if err := loadImage(f); err != nil {
			t.Fatal(err)
		}
	}

	if n != 1 {
		t.Errorf("loaded %d times", n)
	}
}

func TestPlaneHolds(t *testing.T) {
	refs := map[*planeImport]int{}

	newImport := func() *planeImport {
		i := &planeImport{}
		refs[i] = 1
		i.unref = func() { refs[i]-- }

		return i
	}

	var p drmPlane

	a, b, c := newImport(), newImport(), newImport()

	p.flipTo(a)
	p.flipTo(b)

	if refs[a] != 1 || refs[b] != 1 {
		t.Fatalf("released before the flip that replaced it completed: %v %v", refs[a], refs[b])
	}

	p.flipTo(c)

	if refs[a] != 0 || refs[b] != 1 || refs[c] != 1 {
		t.Fatalf("after the third flip: %v %v %v", refs[a], refs[b], refs[c])
	}

	p.flipTo(c)

	if refs[b] != 0 || refs[c] != 1 {
		t.Fatalf("same frame again: %v %v", refs[b], refs[c])
	}

	p.flipTo(nil)
	p.flipTo(nil)

	if refs[c] != 0 {
		t.Fatalf("after hiding: %v", refs[c])
	}

	p.flipTo(nil)

	if refs[c] != 0 {
		t.Fatalf("released twice: %v", refs[c])
	}
}
