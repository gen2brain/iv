// Package iv shows images and video frames in native windows, without cgo.
//
// The window is X11, Wayland or the DRM console on Linux, picked from the session
// (IV_DRIVER=x11, wayland or drm overrides it), X11 on the BSDs, Win32 on Windows and
// Cocoa on macOS; the x11 build tag selects X11 on Windows and macOS.
//
// [View.Display] shows an image fitted to the window, [View.Present] shows it at the next
// vertical blank, and [View.PresentFrame] shows a YCbCr [Frame] (BT.601, BT.709, BT.2020,
// GBR or YCgCo, limited or full range), converted and scaled in hardware where the platform
// can; [View.FramePath] names the path taken.
//
// Call [New] and the display methods from the main goroutine, after runtime.LockOSThread.
package iv

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gen2brain/iv/internal/swizzle"
	"github.com/gen2brain/iv/internal/ycbcr"
)

// Cursor is a window cursor shape. Backends map each to the closest native cursor.
type Cursor int

const (
	// CursorDefault is the arrow cursor.
	CursorDefault Cursor = iota
	// CursorPointer is the pointing hand, used for links.
	CursorPointer
	// CursorGrab is the open hand.
	CursorGrab
	// CursorGrabbing is the closed hand, shown while dragging.
	CursorGrabbing
	// CursorText is the text I-beam.
	CursorText
	// CursorCrosshair is the crosshair.
	CursorCrosshair
)

// Viewer interface.
type Viewer interface {
	Driver() string
	Display(ctx context.Context, img image.Image, args ...any) error
	Present(ctx context.Context, img image.Image) error
	PresentFrame(ctx context.Context, f *Frame) error
	FramePath() string
	ToggleFullscreen() error
	Fullscreen() bool
	Maximize() error
	Raise() error
	SetTitle(string) error
	SetIcon(image.Image) error
	SetCursor(Cursor) error
	ScreenSize() (int, int)
	WindowSize() (int, int)
	Close() error
	Clear()

	SetKeyPressHandler(handler KeyPressHandler)
	SetKeyReleaseHandler(handler KeyReleaseHandler)
	SetButtonPressHandler(handler ButtonPressHandler)
	SetButtonReleaseHandler(handler ButtonReleaseHandler)
	SetMotionHandler(handler MotionHandler)
	SetScrollHandler(handler ScrollHandler)
	SetEnterHandler(handler EnterHandler)
	SetLeaveHandler(handler LeaveHandler)
	SetResizeHandler(handler ResizeHandler)
	SetCreatedHandler(handler CreatedHandler)
	SetClosedHandler(handler ClosedHandler)
}

// Matrix values for RGB-coded samples: G, B and R in the Y, Cb and Cr planes, or YCgCo.
const (
	MatrixGBR   = ycbcr.GBR
	MatrixYCgCo = ycbcr.YCgCo
)

// Frame is a YCbCr video frame and how to show it; it must stay unchanged until the next frame or image.
type Frame struct {
	*image.YCbCr

	// Matrix is 601, 709, 2020, MatrixGBR or MatrixYCgCo.
	Matrix int
	// FullRange is set for full range samples.
	FullRange bool
	// Width and Height are the display size for the aspect ratio, zero for the picture size.
	Width, Height int
	// OSD brightens luma under its alpha, in picture coordinates.
	OSD *image.Alpha

	// Buffer holds the picture instead of the planes when it is set, Rect is the size to show.
	Buffer *Buffer
	// Load fills in the planes for a backend that cannot show Buffer.
	Load func() error
	// Scale returns the picture as an NV12 Buffer of the given size, for a backend that cannot scale Buffer itself.
	Scale func(width, height int) (*Buffer, error)
	// Ref and Unref keep Buffer from being reused, they are called while the display needs it.
	Ref, Unref func()
}

// BufferPlane is one plane of a Buffer.
type BufferPlane struct {
	FD            int
	Offset, Pitch int
}

// Buffer is a picture in GPU memory, dma-buf planes on Linux or a CVPixelBuffer on macOS; a Buffer is the same memory each time it is used.
type Buffer struct {
	// Format is the DRM format code and Modifier the layout of the memory.
	Format   uint32
	Modifier uint64

	Width, Height int
	Planes        []BufferPlane

	// X and Y are the offset of the picture to show.
	X, Y int

	// Image is the CVPixelBufferRef on macOS.
	Image uintptr
	// Texture is the ID3D11Texture2D array on Windows and Index the slice that holds the picture.
	Texture uintptr
	Index   int
}

func (f *Frame) load() error {
	if f.Buffer == nil || len(f.YCbCr.Y) > 0 {
		return nil
	}

	if f.Load == nil {
		return errors.New("cannot load frame")
	}

	return f.Load()
}

func loadImage(img image.Image) error {
	if f, ok := img.(*Frame); ok && f.YCbCr != nil {
		return f.load()
	}

	return nil
}

func (f *Frame) rgbCoded() bool {
	return f.Matrix == MatrixGBR || f.Matrix == MatrixYCgCo
}

func (f *Frame) displaySize() (int, int) {
	if f.Width > 0 && f.Height > 0 {
		return f.Width, f.Height
	}

	return f.Rect.Dx(), f.Rect.Dy()
}

// KeyPressHandler function.
type KeyPressHandler func(key int)

// KeyReleaseHandler function.
type KeyReleaseHandler func(key int)

// ButtonPressHandler function.
type ButtonPressHandler func(button int)

// ButtonReleaseHandler function.
type ButtonReleaseHandler func(button int)

// MotionHandler function.
type MotionHandler func(x, y int)

// ScrollHandler function.
type ScrollHandler func(direction int)

// EnterHandler function.
type EnterHandler func()

// LeaveHandler function.
type LeaveHandler func()

// ResizeHandler function.
type ResizeHandler func(width, height int)

// CreatedHandler function.
type CreatedHandler func()

// ClosedHandler function.
type ClosedHandler func()

// Options type.
type Options struct {
	// AppID e.g. class name
	AppID string
	// Window width
	Width int
	// Window height
	Height int
	// DRM device index
	Device int
	// Text color (HEX)
	TextColor string
	// Window background color (HEX)
	BackgroundColor string
}

func (o *Options) defaults() {
	o.AppID = "iv"
	o.Width = 1024
	o.Height = 768
	o.TextColor = "#FFFFFF"
	o.BackgroundColor = "#000000"
}

func (o *Options) validate() {
	if o.AppID == "" {
		o.AppID = "iv"
	}

	if o.Width == 0 || o.Height == 0 {
		o.Width = 1024
		o.Height = 768
	}

	if o.TextColor == "" {
		o.TextColor = "#FFFFFF"
	}

	if o.BackgroundColor == "" {
		o.BackgroundColor = "#000000"
	}
}

var (
	// ErrUnsupported is returned when operating system is not supported.
	ErrUnsupported = fmt.Errorf("unsupported os: %s", runtime.GOOS)
)

func imageToRGBA(src image.Image) *image.RGBA {
	if dst, ok := src.(*image.RGBA); ok {
		b := dst.Bounds()
		if b.Min.X == 0 && b.Min.Y == 0 && dst.Stride == b.Dx()*4 {
			return dst
		}
	}

	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)

	return dst
}

// placeImage centers an iw x ih image in the area from row top to h of a w-wide buffer, clipped to it.
func placeImage(w, h, top, iw, ih int) image.Rectangle {
	dx := max((w-iw)/2, 0)
	dy := max(top+(h-top-ih)/2, top)

	return image.Rect(dx, dy, min(dx+iw, w), min(dy+ih, h))
}

// fitImage fits a dw x dh display size in the area from row top to h of a w-wide buffer, keeping the aspect ratio.
func fitImage(w, h, top, dw, dh int) image.Rectangle {
	ah := h - top
	if w <= 0 || ah <= 0 || dw <= 0 || dh <= 0 {
		return image.Rectangle{}
	}

	fw, fh := w, max((w*dh+dw/2)/dw, 1)
	if fh > ah {
		fw, fh = max((ah*dw+dh/2)/dh, 1), ah
	}

	dx, dy := (w-fw)/2, top+(ah-fh)/2

	return image.Rect(dx, dy, dx+fw, dy+fh)
}

// layout returns where img goes in the area from row top to h of a w-wide buffer.
func layout(w, h, top int, img image.Image) image.Rectangle {
	if f, ok := img.(*Frame); ok {
		dw, dh := f.displaySize()

		return fitImage(w, h, top, dw, dh)
	}

	b := img.Bounds()

	return placeImage(w, h, top, b.Dx(), b.Dy())
}

// blitImage copies src into r of a w-wide buffer, scaling a Frame to r with vs.
func blitImage(dst []byte, w int, r image.Rectangle, src image.Image, bgra bool, vs *video) {
	switch s := src.(type) {
	case *Frame:
		if vs == nil {
			vs = &video{}
		}
		vs.blit(dst, w, r, s, bgra)
	case *image.RGBA:
		blitRGBA(dst, w, r, s, bgra)
	case *image.YCbCr:
		blitYCbCr(dst, w, r, s, &ycbcr.Std, nil, nil, bgra)
	default:
		blitRGBA(dst, w, r, imageToRGBA(src), bgra)
	}
}

func blitRGBA(dst []byte, w int, r image.Rectangle, src *image.RGBA, bgra bool) {
	n := r.Dx() * 4
	for y := 0; y < r.Dy(); y++ {
		so := src.PixOffset(src.Rect.Min.X, src.Rect.Min.Y+y)
		do := (r.Min.Y+y)*w*4 + r.Min.X*4
		if bgra {
			_ = swizzle.CopyBGRA(dst[do:do+n], src.Pix[so:so+n])
		} else {
			copy(dst[do:do+n], src.Pix[so:so+n])
		}
	}
}

func blitYCbCr(dst []byte, w int, r image.Rectangle, src *image.YCbCr, m *ycbcr.Matrix, osd *image.Alpha, luma []byte, bgra bool) {
	n := r.Dx()
	x0 := src.Rect.Min.X
	for y := 0; y < r.Dy(); y++ {
		sy := src.Rect.Min.Y + y
		do := (r.Min.Y+y)*w*4 + r.Min.X*4
		row := dst[do : do+n*4]
		yi := src.YOffset(x0, sy)
		ys := src.Y[yi : yi+n]
		if osd != nil && !m.GBR() {
			ys = brighten(luma[:n], ys, osd, x0, sy)
		}

		switch src.SubsampleRatio {
		case image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio440:
			ci := src.COffset(x0, sy)
			m.Row(row, ys, src.Cb[ci:ci+n], src.Cr[ci:ci+n], bgra)
		case image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420:
			i := 0
			if x0&1 != 0 && n > 0 {
				ci := src.COffset(x0, sy)
				m.Row(row[:4], ys[:1], src.Cb[ci:ci+1], src.Cr[ci:ci+1], bgra)
				i = 1
			}
			if k := n - i; k > 0 {
				ci := src.COffset(x0+i, sy)
				c := (k + 1) / 2
				m.Row2(row[4*i:], ys[i:], src.Cb[ci:ci+c], src.Cr[ci:ci+c], bgra)
			}
		default:
			for i := 0; i < n; i++ {
				ci := src.COffset(x0+i, sy)
				m.Row(row[4*i:4*i+4], ys[i:i+1], src.Cb[ci:ci+1], src.Cr[ci:ci+1], bgra)
			}
		}

		if osd != nil && m.GBR() {
			lift(row, osd, x0, sy)
		}
	}
}

// lift raises the RGB pixels of row, from x0 on line sy, towards white under osd.
func lift(row []byte, osd *image.Alpha, x0, sy int) {
	if sy < osd.Rect.Min.Y || sy >= osd.Rect.Max.Y {
		return
	}

	lo, hi := max(osd.Rect.Min.X, x0), min(osd.Rect.Max.X, x0+len(row)/4)
	if lo >= hi {
		return
	}

	a := osd.Pix[osd.PixOffset(lo, sy):][:hi-lo]
	for i, k := range a {
		if k != 0 {
			p := row[(lo-x0+i)*4:][:3]
			for c := range p {
				p[c] += byte((int(255-p[c])*int(k) + 127) / 255)
			}
		}
	}
}

// brighten returns the luma row of n samples from x0 on line sy, lifted towards white under osd.
func brighten(dst, ys []byte, osd *image.Alpha, x0, sy int) []byte {
	if sy < osd.Rect.Min.Y || sy >= osd.Rect.Max.Y {
		return ys
	}

	lo, hi := max(osd.Rect.Min.X, x0), min(osd.Rect.Max.X, x0+len(ys))
	if lo >= hi {
		return ys
	}

	copy(dst, ys)
	a := osd.Pix[osd.PixOffset(lo, sy):][:hi-lo]
	for i, k := range a {
		if k != 0 {
			p := &dst[lo-x0+i]
			*p += byte((int(255-*p)*int(k) + 127) / 255)
		}
	}

	return dst
}

// video converts and scales frames for one view.
type video struct {
	key  [2]int
	m    ycbcr.Matrix
	luma []byte
	src  []byte
	sc   scaler
}

func (vs *video) matrix(f *Frame) *ycbcr.Matrix {
	full := 0
	if f.FullRange {
		full = 1
	}

	if k := [2]int{f.Matrix, full + 1}; vs.key != k {
		vs.key, vs.m = k, ycbcr.NewMatrix(f.Matrix, f.FullRange)
	}

	return &vs.m
}

// blit converts f and scales it into r of a w-wide buffer.
func (vs *video) blit(dst []byte, w int, r image.Rectangle, f *Frame, bgra bool) {
	if f.YCbCr == nil || r.Empty() {
		return
	}

	sw, sh := f.Rect.Dx(), f.Rect.Dy()
	if sw <= 0 || sh <= 0 {
		return
	}

	m := vs.matrix(f)
	if f.OSD != nil && len(vs.luma) < sw {
		vs.luma = make([]byte, sw)
	}

	if r.Dx() == sw && r.Dy() == sh {
		blitYCbCr(dst, w, r, f.YCbCr, m, f.OSD, vs.luma, bgra)

		return
	}

	if len(vs.src) < sw*sh*4 {
		vs.src = make([]byte, sw*sh*4)
	}

	blitYCbCr(vs.src, sw, image.Rect(0, 0, sw, sh), f.YCbCr, m, f.OSD, vs.luma, bgra)

	vs.sc.scale(
		&image.RGBA{Pix: dst[r.Min.Y*w*4+r.Min.X*4:], Stride: w * 4, Rect: image.Rect(0, 0, r.Dx(), r.Dy())},
		&image.RGBA{Pix: vs.src, Stride: sw * 4, Rect: image.Rect(0, 0, sw, sh)},
	)
}

type axis struct {
	src, dst int
	n        int
	start    []int
	weights  []uint64
}

func newAxis(dst, src int) axis {
	scale := float64(src) / float64(dst)
	support := max(1, scale)
	n := min(int(math.Ceil(2*support))+1, src)

	a := axis{src: src, dst: dst, n: n, start: make([]int, dst), weights: make([]uint64, dst*n)}
	fw := make([]float64, n)

	for i := range dst {
		center := (float64(i)+0.5)*scale - 0.5
		first := int(math.Floor(center-support)) + 1
		start := min(max(first, 0), src-n)

		clear(fw)

		var sum float64

		for j := first; j <= int(math.Floor(center+support)); j++ {
			v := max(0, 1-math.Abs(float64(j)-center)/support)
			fw[min(max(j, 0), src-1)-start] += v
			sum += v
		}

		w := a.weights[i*n : (i+1)*n]

		var total uint64

		peak := 0

		for k := range n {
			w[k] = uint64(math.Round(fw[k] / sum * 256))
			total += w[k]

			if w[k] > w[peak] {
				peak = k
			}
		}

		w[peak] += 256 - total
		a.start[i] = start
	}

	return a
}

// scaler resizes 32-bit images with a separable triangle filter widened when shrinking.
type scaler struct {
	h, v axis
	tmp  []uint64
	bufs [][]uint64
}

func spread(p uint32) uint64 {
	x := uint64(p)

	return (x | x<<24) & 0x00ff00ff00ff00ff
}

func pack(acc uint64) uint32 {
	v := (acc + 0x0080008000800080) >> 8 & 0x00ff00ff00ff00ff

	return uint32(v | v>>24)
}

func (s *scaler) scale(dst, src *image.RGBA) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	sw, sh := src.Rect.Dx(), src.Rect.Dy()

	if s.h.dst != w || s.h.src != sw {
		s.h = newAxis(w, sw)
	}

	if s.v.dst != h || s.v.src != sh {
		s.v = newAxis(h, sh)
	}

	if len(s.tmp) < w*sh {
		s.tmp = make([]uint64, w*sh)
	}

	n, starts, weights, tmp := s.h.n, s.h.start[:w], s.h.weights, s.tmp

	parts := min(runtime.GOMAXPROCS(0), 8)
	if len(s.bufs) < parts || len(s.bufs[0]) < max(sw, w) {
		s.bufs = make([][]uint64, parts)
		for i := range s.bufs {
			s.bufs[i] = make([]uint64, max(sw, w))
		}
	}

	parallel(sh, parts, func(part, y0, y1 int) {
		row := s.bufs[part][:sw]

		for y := y0; y < y1; y++ {
			srow := src.Pix[y*src.Stride:][:sw*4]
			for x := range row {
				row[x] = spread(binary.LittleEndian.Uint32(srow[4*x:]))
			}

			trow := tmp[y*w:][:w]

			for x, st := range starts {
				ws := weights[x*n:][:n]
				px := row[st:][:n]

				var acc uint64

				for k, wt := range ws {
					acc += px[k] * wt
				}

				trow[x] = (acc + 0x0080008000800080) >> 8 & 0x00ff00ff00ff00ff
			}
		}
	})

	vn, vstarts, vweights := s.v.n, s.v.start, s.v.weights

	parallel(h, parts, func(part, y0, y1 int) {
		acc := s.bufs[part][:w]

		for y := y0; y < y1; y++ {
			ws := vweights[y*vn:][:vn]
			first := vstarts[y]
			drow := dst.Pix[y*dst.Stride:][:w*4]

			clear(acc)

			for k, m := range ws {
				if m == 0 {
					continue
				}

				trow := tmp[(first+k)*w:][:w]

				for x, v := range trow {
					acc[x] += v * m
				}
			}

			for x, v := range acc {
				binary.LittleEndian.PutUint32(drow[4*x:], pack(v))
			}
		}
	})
}

func parallel(n, parts int, f func(part, lo, hi int)) {
	parts = min(parts, max(n/16, 1))

	var wg sync.WaitGroup

	for p := range parts {
		lo, hi := n*p/parts, n*(p+1)/parts

		wg.Go(func() { f(p, lo, hi) })
	}

	wg.Wait()
}

// fillPixels fills a 32-bit buffer with px.
func fillPixels(data []byte, px [4]byte) {
	if len(data) == 0 {
		return
	}

	copy(data, px[:])
	for f := 4; f < len(data); f *= 2 {
		copy(data[f:], data[:f])
	}
}

// copyNV12 writes a 4:2:0 picture at an even origin into a w x h NV12 buffer, repeating the last row and column out to its size.
func copyNV12(dst []byte, pitch, uv, w, h int, src *image.YCbCr, osd *image.Alpha, luma []byte) {
	copyNV12Planes(dst, pitch, dst[uv:], pitch, w, h, src, osd, luma)
}

// copyNV12Planes is copyNV12 for luma and chroma planes with their own pitches.
func copyNV12Planes(dy []byte, ypitch int, duv []byte, uvpitch int, w, h int, src *image.YCbCr, osd *image.Alpha, luma []byte) {
	x0, y0 := src.Rect.Min.X, src.Rect.Min.Y
	sw, sh := src.Rect.Dx(), src.Rect.Dy()

	for y := range h {
		sy := y0 + min(y, sh-1)
		ys := src.Y[src.YOffset(x0, sy):][:sw]
		if osd != nil {
			ys = brighten(luma[:sw], ys, osd, x0, sy)
		}
		row := dy[y*ypitch:][:w]
		copy(row, ys)
		for x := sw; x < w; x++ {
			row[x] = row[sw-1]
		}
	}

	cw := w / 2
	for cy := range h / 2 {
		c := src.COffset(x0, y0+min(2*cy, sh-1))
		cb, cr := src.Cb[c:c+cw], src.Cr[c:c+cw]
		row := duv[cy*uvpitch:][:w]
		for x := range cw {
			row[2*x], row[2*x+1] = cb[x], cr[x]
		}
	}
}

// copyNV12Half writes a 4:2:0 picture at an even origin into a w x h NV12 buffer at half its size, averaging 2x2 blocks.
func copyNV12Half(dst []byte, pitch, uv, w, h int, src *image.YCbCr, osd *image.Alpha, luma []byte) {
	x0, y0 := src.Rect.Min.X, src.Rect.Min.Y
	sw, sh := src.Rect.Dx(), src.Rect.Dy()

	line := func(y, buf int) []byte {
		sy := y0 + min(y, sh-1)
		ys := src.Y[src.YOffset(x0, sy):][:sw]
		if osd != nil {
			ys = brighten(luma[buf*sw:][:sw], ys, osd, x0, sy)
		}

		return ys
	}

	for y := range h {
		a, b := line(2*y, 0), line(2*y+1, 1)
		row := dst[y*pitch:][:w]
		for x := range w {
			i, j := min(2*x, sw-1), min(2*x+1, sw-1)
			row[x] = byte((int(a[i]) + int(a[j]) + int(b[i]) + int(b[j]) + 2) >> 2)
		}
	}

	cw := (sw + 1) / 2
	for cy := range h / 2 {
		c0 := src.COffset(x0, y0+min(4*cy, sh-1))
		c1 := src.COffset(x0, y0+min(4*cy+2, sh-1))
		row := dst[uv+cy*pitch:][:w]
		for x := range w / 2 {
			i, j := min(2*x, cw-1), min(2*x+1, cw-1)
			row[2*x] = byte((int(src.Cb[c0+i]) + int(src.Cb[c0+j]) + int(src.Cb[c1+i]) + int(src.Cb[c1+j]) + 2) >> 2)
			row[2*x+1] = byte((int(src.Cr[c0+i]) + int(src.Cr[c0+j]) + int(src.Cr[c1+i]) + int(src.Cr[c1+j]) + 2) >> 2)
		}
	}
}

// barRects returns the parts of a w x h area outside r.
func barRects(w, h int, r image.Rectangle) []image.Rectangle {
	if r.Empty() {
		return []image.Rectangle{image.Rect(0, 0, w, h)}
	}

	var out []image.Rectangle
	for _, b := range []image.Rectangle{
		image.Rect(0, 0, w, r.Min.Y),
		image.Rect(0, r.Max.Y, w, h),
		image.Rect(0, r.Min.Y, r.Min.X, r.Max.Y),
		image.Rect(r.Max.X, r.Min.Y, w, r.Max.Y),
	} {
		if !b.Empty() {
			out = append(out, b)
		}
	}

	return out
}

// fillAround fills a w x h 32-bit buffer with px everywhere outside r.
func fillAround(data []byte, w, h int, r image.Rectangle, px [4]byte) {
	stride := w * 4
	if r.Empty() {
		fillPixels(data[:h*stride], px)
		return
	}

	fillPixels(data[:r.Min.Y*stride], px)
	fillPixels(data[r.Max.Y*stride:h*stride], px)

	left, right := r.Min.X*4, r.Max.X*4
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := data[y*stride : (y+1)*stride]
		fillPixels(row[:left], px)
		fillPixels(row[right:], px)
	}
}

func parseHexColor(s string) (c color.RGBA, err error) {
	c.A = 0xff
	_, err = fmt.Sscanf(s, "#%02x%02x%02x", &c.R, &c.G, &c.B)

	return
}

func cleanTitle(title string, limit int) string {
	title = strings.ReplaceAll(strings.ToValidUTF8(title, "\uFFFD"), "\x00", "")
	if limit <= 0 || len(title) <= limit {
		return title
	}

	n := limit
	for n > 0 && !utf8.RuneStart(title[n]) {
		n--
	}

	return title[:n]
}
