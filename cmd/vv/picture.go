package main

import (
	"fmt"
	"image"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/gen2brain/h264/avc"
	"github.com/gen2brain/iv"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func samples16(b []byte) []uint16 {
	if len(b) < 2 {
		return nil
	}

	return unsafe.Slice((*uint16)(unsafe.Pointer(&b[0])), len(b)/2)
}

type colorInfo struct {
	fullRange                   bool
	primaries, transfer, matrix uint8
}

type picture struct {
	width, height              int
	cropX, cropY, cropW, cropH int
	chroma, depth, depthC      int
	color                      colorInfo
	sarW, sarH                 int
	y, cb, cr                  []uint8
	y16, cb16, cr16            []uint16
	strideY, strideC           int
	widthC, heightC            int
	release                    func()

	direct *iv.Buffer
	load   func(p *picture) error
	scale  func(p *picture, w, h int) (*iv.Buffer, error)
}

// directFrame shows the memory of p without copying it; the picture is freed with the last reference.
func directFrame(p *picture, matrix string, d *directMode) *iv.Frame {
	f := &iv.Frame{
		YCbCr:  &image.YCbCr{Rect: image.Rect(0, 0, p.cropW, p.cropH), SubsampleRatio: image.YCbCrSubsampleRatio420},
		Buffer: p.direct,
		Matrix: frameMatrix(p, matrix), FullRange: p.color.fullRange,
	}

	f.Width, f.Height = displaySize(p)

	var refs atomic.Int32

	refs.Store(1)

	f.Ref = func() { refs.Add(1) }
	f.Unref = func() {
		if refs.Add(-1) == 0 {
			p.free()
		}
	}

	if p.scale != nil {
		f.Scale = func(w, h int) (*iv.Buffer, error) { return p.scale(p, w, h) }
	}

	f.Load = func() error {
		if f.OSD == nil {
			d.loaded(p.direct.Format)
		}

		if err := p.load(p); err != nil {
			return err
		}

		f.YCbCr = toFrame(nil, p, matrix).YCbCr

		return nil
	}

	return f
}

const maxLoads = 10

// directMode says whether pictures go to the display without a copy, which ends when the display keeps loading them.
type directMode struct {
	n     atomic.Int32
	eight atomic.Bool
}

const (
	drmFormatNV12 = 'N' | 'V'<<8 | '1'<<16 | '2'<<24
	drmFormatP010 = 'P' | '0'<<8 | '1'<<16 | '0'<<24
	drmFormatP030 = 'P' | '0'<<8 | '3'<<16 | '0'<<24
)

func (d *directMode) on() bool { return d != nil && d.n.Load() < maxLoads }

// loaded counts a picture the display could not take; the first of more than eight bits asks for eight bits instead.
func (d *directMode) loaded(format uint32) {
	if format == drmFormatP010 && !d.eight.Swap(true) {
		return
	}

	d.n.Add(1)
}

func (d *directMode) wantEight() bool { return d != nil && d.eight.Load() }

func avcPicture(p *avc.Picture) *picture {
	return &picture{
		width: p.Width, height: p.Height,
		cropX: p.CropX, cropY: p.CropY, cropW: p.CropW, cropH: p.CropH,
		chroma: p.ChromaFormat, depth: p.BitDepth, depthC: p.BitDepthC,
		color: colorInfo{fullRange: p.Color.FullRange, primaries: p.Color.Primaries, transfer: p.Color.Transfer, matrix: p.Color.Matrix},
		sarW:  p.SARWidth, sarH: p.SARHeight,
		y: p.Y, cb: p.Cb, cr: p.Cr, y16: p.Y16, cb16: p.Cb16, cr16: p.Cr16,
		strideY: p.StrideY, strideC: p.StrideC, widthC: p.WidthC, heightC: p.HeightC,
		release: p.Release,
	}
}

func (p *picture) free() {
	if p.release != nil {
		p.release()
	}
}

func displaySize(p *picture) (int, int) {
	w, h := p.cropW, p.cropH
	if p.sarW > 0 && p.sarH > 0 && p.sarW != p.sarH {
		w = (w*p.sarW + p.sarH/2) / p.sarH
	}

	return max(w, 1), h
}

func clockText(d time.Duration) string {
	d = max(d, 0).Round(100 * time.Millisecond)

	return fmt.Sprintf("%d:%02d.%d", int(d.Minutes()), int(d.Seconds())%60, int(d.Milliseconds()/100)%10)
}

var (
	osdMu    sync.Mutex
	osdFaces = map[int]font.Face{}
)

func osdFace(size int) font.Face {
	osdMu.Lock()
	defer osdMu.Unlock()

	if f, ok := osdFaces[size]; ok {
		return f
	}

	var face font.Face = basicfont.Face7x13

	if f, err := opentype.Parse(goregular.TTF); err == nil {
		if nf, err := opentype.NewFace(f, &opentype.FaceOptions{Size: float64(size), DPI: 72, Hinting: font.HintingFull}); err == nil {
			face = nf
		}
	}

	osdFaces[size] = face

	return face
}

func osdMask(w, h int, text string) *image.Alpha {
	k := max(1, h/270)
	face := osdFace(13 * k)
	m := face.Metrics()

	pad := 2 * k
	tw := font.MeasureString(face, text).Ceil() + 2*pad
	th := (m.Ascent + m.Descent).Ceil() + 2*pad
	x0, y0 := 8*k, h-th-8*k

	mask := image.NewAlpha(image.Rect(x0, y0, x0+tw, y0+th).Intersect(image.Rect(0, 0, w, h)))

	d := font.Drawer{Dst: mask, Src: image.Opaque, Face: face, Dot: fixed.P(x0+pad, y0+pad+m.Ascent.Ceil())}
	d.DrawString(text)

	return mask
}

func frameMatrix(p *picture, override string) int {
	switch override {
	case "601":
		return 601
	case "709":
		return 709
	case "2020":
		return 2020
	}

	switch p.color.matrix {
	case 0:
		return iv.MatrixGBR
	case 8:
		return iv.MatrixYCgCo
	case 1, 7:
		return 709
	case 4, 5, 6:
		return 601
	case 9, 10:
		return 2020
	}

	if p.cropW > 1024 || p.cropH > 576 {
		return 709
	}

	return 601
}

func downRow(dst []uint8, src []uint16, shift uint) {
	if shift == 0 || shift > 7 {
		for i, v := range src {
			dst[i] = down(v, shift)
		}

		return
	}
	const lanes = 0x0001000100010001
	rnd := uint64(1<<(shift-1)) * lanes
	mask := uint64(0xffff>>shift) * lanes
	i := 0
	for ; i+4 <= len(src); i += 4 {
		s := src[i : i+4 : i+4]
		v := uint64(s[0]) | uint64(s[1])<<16 | uint64(s[2])<<32 | uint64(s[3])<<48
		v = (v + rnd) >> shift & mask
		v -= v >> 8 & lanes
		d := dst[i : i+4 : i+4]
		d[0], d[1], d[2], d[3] = uint8(v), uint8(v>>16), uint8(v>>32), uint8(v>>48)
	}
	for ; i < len(src); i++ {
		dst[i] = down(src[i], shift)
	}
}

func down(v uint16, shift uint) uint8 {
	if shift == 0 {
		return uint8(v)
	}

	return uint8(min((uint32(v)+1<<(shift-1))>>shift, 255))
}

// toFrame copies the cropped picture into f as 8-bit planes, reusing f when its layout matches.
func toFrame(f *iv.Frame, p *picture, matrix string) *iv.Frame {
	w, h := p.cropW, p.cropH

	ratio := image.YCbCrSubsampleRatio420
	sx, sy := 2, 2
	if p.widthC != 0 {
		sx, sy = p.width/p.widthC, p.height/p.heightC
		switch {
		case sx == 1 && sy == 1:
			ratio = image.YCbCrSubsampleRatio444
		case sx == 2 && sy == 1:
			ratio = image.YCbCrSubsampleRatio422
		case sx == 1 && sy == 2:
			ratio = image.YCbCrSubsampleRatio440
		}
	}

	if f == nil || f.YCbCr == nil || f.Rect.Dx() != w || f.Rect.Dy() != h || f.SubsampleRatio != ratio {
		f = &iv.Frame{YCbCr: image.NewYCbCr(image.Rect(0, 0, w, h), ratio)}
	}

	img := f.YCbCr
	shift, shiftC := uint(max(p.depth-8, 0)), uint(max(p.depthC-8, 0))

	for y := range h {
		row := img.Y[y*img.YStride:][:w]
		o := (p.cropY+y)*p.strideY + p.cropX
		if p.y16 != nil {
			downRow(row, p.y16[o:][:w], shift)
		} else {
			copy(row, p.y[o:][:w])
		}
	}

	cw, ch := (w+sx-1)/sx, (h+sy-1)/sy
	for y := range ch {
		cb, cr := img.Cb[y*img.CStride:][:cw], img.Cr[y*img.CStride:][:cw]
		if p.widthC == 0 {
			for x := range cw {
				cb[x], cr[x] = 128, 128
			}

			continue
		}

		o := (p.cropY/sy+y)*p.strideC + p.cropX/sx
		if p.cb16 != nil {
			downRow(cb, p.cb16[o:][:cw], shiftC)
			downRow(cr, p.cr16[o:][:cw], shiftC)
		} else {
			copy(cb, p.cb[o:][:cw])
			copy(cr, p.cr[o:][:cw])
		}
	}

	f.Matrix = frameMatrix(p, matrix)
	f.FullRange = p.color.fullRange
	f.Width, f.Height = displaySize(p)
	f.OSD = nil

	return f
}
