package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/anthonynsimon/bild/clone"
	"github.com/anthonynsimon/bild/transform"
	"github.com/gen2brain/jpegn"
)

func decode(fileInfo info) (image.Image, error) {
	var err error
	var rc io.ReadCloser
	var img image.Image

	if fileInfo.IsURL {
		b, err := fetchURL(fileInfo.Name)
		if err != nil {
			return nil, err
		}

		rc = io.NopCloser(bytes.NewReader(b))
	} else {
		rc, err = os.Open(fileInfo.Name)
		if err != nil {
			return nil, err
		}
	}

	defer rc.Close()

	img, err = decodeImage(fileInfo.Format, rc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fileInfo.Name, err)
	}

	if y, ok := img.(*image.YCbCr); ok {
		return y, nil
	}

	return clone.AsShallowRGBA(img), nil
}

func resize(img image.Image, width, height int, filter transform.ResampleFilter) *image.RGBA {
	dstW, dstH := width, height

	srcW := img.Bounds().Dx()
	srcH := img.Bounds().Dy()

	if dstW == 0 {
		tmpW := float64(dstH) * float64(srcW) / float64(srcH)
		dstW = int(math.Max(1.0, math.Floor(tmpW+0.5)))
	}
	if dstH == 0 {
		tmpH := float64(dstW) * float64(srcH) / float64(srcW)
		dstH = int(math.Max(1.0, math.Floor(tmpH+0.5)))
	}

	if srcW == dstW && srcH == dstH {
		return toRGBA(img)
	}

	if filter.Support <= 0 && (dstW < srcW || dstH < srcH) {
		filter = transform.Linear
	}

	return resample(img, dstW, dstH, filter)
}

func toRGBA(img image.Image) *image.RGBA {
	if y, ok := img.(*image.YCbCr); ok {
		dst := image.NewRGBA(image.Rect(0, 0, y.Rect.Dx(), y.Rect.Dy()))
		jpegn.DrawYCbCr(dst, y, y.Rect.Min)

		return dst
	}

	return clone.AsShallowRGBA(img)
}

const resampleBand = 16

type rowSource struct {
	rgba *image.RGBA
	ycc  *image.YCbCr
	b    image.Rectangle
	buf  *image.RGBA
}

func newRowSource(img image.Image) *rowSource {
	s := &rowSource{b: img.Bounds()}

	switch m := img.(type) {
	case *image.YCbCr:
		s.ycc = m
		s.buf = image.NewRGBA(image.Rect(0, 0, s.b.Dx(), resampleBand))
	case *image.RGBA:
		s.rgba = m
	default:
		s.rgba = toRGBA(img)
		s.b = s.rgba.Bounds()
	}

	return s
}

func (s *rowSource) rows(y0, n int) ([]byte, int) {
	if s.rgba != nil {
		return s.rgba.Pix[s.rgba.PixOffset(s.b.Min.X, s.b.Min.Y+y0):], s.rgba.Stride
	}

	band := s.buf.SubImage(image.Rect(0, 0, s.b.Dx(), n)).(*image.RGBA)
	jpegn.DrawYCbCr(band, s.ycc, image.Pt(s.b.Min.X, s.b.Min.Y+y0))

	return s.buf.Pix, s.buf.Stride
}

type taps struct {
	start  []int
	n      []int
	weight [][]float64
	sum    []float64
}

func newTaps(src, dst int, filter transform.ResampleFilter) taps {
	delta := float64(src) / float64(dst)
	scale := math.Max(delta, 1)
	radius := math.Ceil(scale * filter.Support)

	t := taps{start: make([]int, dst), n: make([]int, dst), weight: make([][]float64, dst), sum: make([]float64, dst)}

	for i := range dst {
		c := (float64(i)+0.5)*delta - 0.5
		lo, hi := max(int(c-radius+0.5), 0), min(int(c+radius), src-1)

		w := make([]float64, 0, hi-lo+1)
		sum := 0.0
		for k := lo; k <= hi; k++ {
			f := filter.Fn((float64(k) - c) / scale)
			w = append(w, f)
			sum += f
		}

		t.start[i], t.n[i], t.weight[i], t.sum[i] = lo, hi-lo+1, w, sum
	}

	return t
}

func clampRound(v float64) uint8 {
	return uint8(min(max(v+0.5, 0), 255))
}

func resample(img image.Image, dstW, dstH int, filter transform.ResampleFilter) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))

	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()

	if dstW <= 0 || dstH <= 0 || srcW <= 0 || srcH <= 0 {
		return dst
	}

	workers := min(runtime.GOMAXPROCS(0), dstH)
	band := (dstH + workers - 1) / workers

	var wg sync.WaitGroup

	if filter.Support <= 0 {
		dx, dy := float64(srcW)/float64(dstW), float64(srcH)/float64(dstH)

		for y0 := 0; y0 < dstH; y0 += band {
			wg.Go(func() {
				src := newRowSource(img)
				for y := y0; y < min(y0+band, dstH); y++ {
					row, _ := src.rows(int((float64(y)+0.5)*dy), 1)
					o := dst.PixOffset(0, y)
					for x := range dstW {
						copy(dst.Pix[o+x*4:o+x*4+4], row[int((float64(x)+0.5)*dx)*4:])
					}
				}
			})
		}

		wg.Wait()

		return dst
	}

	ht := newTaps(srcW, dstW, filter)
	vt := newTaps(srcH, dstH, filter)

	for y0 := 0; y0 < dstH; y0 += band {
		wg.Go(func() {
			resampleRows(img, dst, ht, vt, y0, min(y0+band, dstH))
		})
	}

	wg.Wait()

	return dst
}

func resampleRows(img image.Image, dst *image.RGBA, ht, vt taps, y0, y1 int) {
	src := newRowSource(img)
	srcH := img.Bounds().Dy()
	dstW := dst.Rect.Dx()

	first, next := vt.start[y0], vt.start[y0]
	var window [][]byte
	var spare [][]byte

	hrow := func(row []byte, out []byte) {
		for x := range dstW {
			var r, g, bl, a float64
			k := ht.start[x] * 4
			for _, f := range ht.weight[x] {
				r += float64(row[k]) * f
				g += float64(row[k+1]) * f
				bl += float64(row[k+2]) * f
				a += float64(row[k+3]) * f
				k += 4
			}

			s := ht.sum[x]
			out[x*4], out[x*4+1], out[x*4+2], out[x*4+3] = clampRound(r/s), clampRound(g/s), clampRound(bl/s), clampRound(a/s)
		}
	}

	for y := y0; y < y1; y++ {
		lo, hi := vt.start[y], vt.start[y]+vt.n[y]

		for first < lo && len(window) > 0 {
			spare = append(spare, window[0])
			window = window[1:]
			first++
		}

		for next < hi {
			n := min(resampleBand, srcH-next)
			pix, stride := src.rows(next, n)

			for i := range n {
				var out []byte
				if len(spare) > 0 {
					out, spare = spare[len(spare)-1], spare[:len(spare)-1]
				} else {
					out = make([]byte, dstW*4)
				}

				hrow(pix[i*stride:], out)
				window = append(window, out)
			}

			next += n
		}

		o := dst.PixOffset(0, y)
		s := vt.sum[y]
		base := lo - first

		for x := range dstW {
			var r, g, bl, a float64
			for k, f := range vt.weight[y] {
				p := window[base+k][x*4:]
				r += float64(p[0]) * f
				g += float64(p[1]) * f
				bl += float64(p[2]) * f
				a += float64(p[3]) * f
			}

			dst.Pix[o+x*4], dst.Pix[o+x*4+1], dst.Pix[o+x*4+2], dst.Pix[o+x*4+3] = clampRound(r/s), clampRound(g/s), clampRound(bl/s), clampRound(a/s)
		}
	}
}

func fit(img image.Image, width, height int, filter transform.ResampleFilter) *image.RGBA {
	maxW, maxH := width, height

	b := img.Bounds()
	srcW := b.Dx()
	srcH := b.Dy()

	if srcW <= maxW && srcH <= maxH {
		return toRGBA(img)
	}

	srcAspectRatio := float64(srcW) / float64(srcH)
	maxAspectRatio := float64(maxW) / float64(maxH)

	var dstW, dstH int
	if srcAspectRatio > maxAspectRatio {
		dstW = maxW
		dstH = int(float64(dstW) / srcAspectRatio)
	} else {
		dstH = maxH
		dstW = int(float64(dstH) * srcAspectRatio)
	}

	return resize(img, dstW, dstH, filter)
}

func isImage(fileName string) bool {
	for _, format := range formats {
		if strings.ToLower(filepath.Ext(fileName)) == format {
			return true
		}
	}

	return false
}

func isAnimation(fileName string) bool {
	for _, animation := range animations {
		if strings.ToLower(filepath.Ext(fileName)) == animation {
			return true
		}
	}

	return false
}

func composeGIF(g *gif.GIF) []image.Image {
	screen := image.Rect(0, 0, g.Config.Width, g.Config.Height)

	canvas := image.NewRGBA(screen)
	frames := make([]image.Image, 0, len(g.Image))

	var saved []byte

	for i, f := range g.Image {
		r := f.Bounds().Intersect(screen)

		disposal := byte(0)
		if i < len(g.Disposal) {
			disposal = g.Disposal[i]
		}

		if disposal == gif.DisposalPrevious {
			saved = saved[:0]
			for y := r.Min.Y; y < r.Max.Y; y++ {
				o := canvas.PixOffset(r.Min.X, y)
				saved = append(saved, canvas.Pix[o:o+r.Dx()*4]...)
			}
		}

		var lut [256][4]byte
		var opaque [256]bool
		for j, c := range f.Palette {
			rgba := color.RGBAModel.Convert(c).(color.RGBA)
			lut[j] = [4]byte{rgba.R, rgba.G, rgba.B, rgba.A}
			opaque[j] = rgba.A != 0
		}

		for y := r.Min.Y; y < r.Max.Y; y++ {
			src := f.Pix[f.PixOffset(r.Min.X, y):][:r.Dx()]
			dst := canvas.Pix[canvas.PixOffset(r.Min.X, y):]

			for x, idx := range src {
				if opaque[idx] {
					copy(dst[x*4:x*4+4], lut[idx][:])
				}
			}
		}

		frame := image.NewRGBA(screen)
		copy(frame.Pix, canvas.Pix)
		frames = append(frames, frame)

		switch disposal {
		case gif.DisposalBackground:
			for y := r.Min.Y; y < r.Max.Y; y++ {
				o := canvas.PixOffset(r.Min.X, y)
				clear(canvas.Pix[o : o+r.Dx()*4])
			}
		case gif.DisposalPrevious:
			for y := r.Min.Y; y < r.Max.Y; y++ {
				o := canvas.PixOffset(r.Min.X, y)
				copy(canvas.Pix[o:o+r.Dx()*4], saved[(y-r.Min.Y)*r.Dx()*4:])
			}
		}
	}

	return frames
}
