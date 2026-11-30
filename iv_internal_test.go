package iv

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/gen2brain/iv/internal/ycbcr"
)

func TestParseHexColor(t *testing.T) {
	cases := []struct {
		in   string
		want color.RGBA
		err  bool
	}{
		{in: "#FFFFFF", want: color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}},
		{in: "#000000", want: color.RGBA{A: 0xff}},
		{in: "#4A90D9", want: color.RGBA{R: 0x4a, G: 0x90, B: 0xd9, A: 0xff}},
		{"zzz", color.RGBA{}, true},
	}

	for _, c := range cases {
		got, err := parseHexColor(c.in)
		if c.err {
			if err == nil {
				t.Errorf("%s: expected error", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %v, want %v", c.in, got, c.want)
		}
	}
}

func TestImageToRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	if got := imageToRGBA(src); got != src {
		t.Error("contiguous origin RGBA should be returned as-is")
	}

	gray := image.NewGray(image.Rect(0, 0, 2, 2))
	if got := imageToRGBA(gray); got.Bounds() != image.Rect(0, 0, 2, 2) {
		t.Errorf("non-RGBA conversion bounds %v, want 0,0,2,2", got.Bounds())
	}
}

func TestImageToRGBASubImage(t *testing.T) {
	parent := image.NewRGBA(image.Rect(0, 0, 10, 10))
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			parent.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 7, A: 0xff})
		}
	}

	sub := parent.SubImage(image.Rect(3, 4, 7, 9)).(*image.RGBA)
	got := imageToRGBA(sub)

	if got.Bounds() != image.Rect(0, 0, 4, 5) {
		t.Fatalf("bounds %v, want 0,0,4,5", got.Bounds())
	}
	if got.Stride != 4*4 {
		t.Errorf("stride %d, want 16 (contiguous)", got.Stride)
	}

	r, g, b, _ := got.At(0, 0).RGBA()
	if uint8(r>>8) != 3 || uint8(g>>8) != 4 || uint8(b>>8) != 7 {
		t.Errorf("pixel (0,0) = %d,%d,%d, want 3,4,7 (parent 3,4)", r>>8, g>>8, b>>8)
	}
}

func TestPlaceImage(t *testing.T) {
	cases := []struct {
		w, h, top, iw, ih int
		want              image.Rectangle
	}{
		{100, 80, 0, 40, 20, image.Rect(30, 30, 70, 50)},
		{100, 80, 0, 100, 80, image.Rect(0, 0, 100, 80)},
		{100, 80, 0, 300, 200, image.Rect(0, 0, 100, 80)},
		{100, 80, 20, 40, 20, image.Rect(30, 40, 70, 60)},
		{100, 80, 20, 40, 100, image.Rect(30, 20, 70, 80)},
		{101, 81, 0, 40, 20, image.Rect(30, 30, 70, 50)},
	}

	for _, c := range cases {
		if got := placeImage(c.w, c.h, c.top, c.iw, c.ih); got != c.want {
			t.Errorf("placeImage(%d,%d,%d,%d,%d) = %v, want %v", c.w, c.h, c.top, c.iw, c.ih, got, c.want)
		}
	}
}

func TestComposeFrame(t *testing.T) {
	bg := [4]byte{1, 2, 3, 0xff}

	for _, c := range []struct{ w, h, top, iw, ih int }{
		{64, 48, 0, 20, 10},
		{64, 48, 0, 64, 48},
		{64, 48, 0, 100, 100},
		{64, 48, 12, 30, 30},
		{63, 47, 0, 1, 1},
		{64, 48, 0, 0, 0},
	} {
		for _, bgra := range []bool{false, true} {
			src := image.NewRGBA(image.Rect(0, 0, c.iw, c.ih))
			for i := range src.Pix {
				src.Pix[i] = byte(i*13 + i/4)
			}

			data := make([]byte, c.w*c.h*4)
			for i := range data {
				data[i] = 0x55
			}

			r := placeImage(c.w, c.h, c.top, c.iw, c.ih)
			fillAround(data, c.w, c.h, r, bg)
			blitImage(data, c.w, r, src, bgra, nil)

			for y := 0; y < c.h; y++ {
				for x := 0; x < c.w; x++ {
					got := [4]byte(data[(y*c.w+x)*4:])
					want := bg
					if image.Pt(x, y).In(r) {
						s := src.Pix[(y-r.Min.Y)*src.Stride+(x-r.Min.X)*4:]
						want = [4]byte{s[0], s[1], s[2], s[3]}
						if bgra {
							want[0], want[2] = want[2], want[0]
						}
					}
					if got != want {
						t.Fatalf("%+v bgra=%v: pixel %d,%d = %v, want %v", c, bgra, x, y, got, want)
					}
				}
			}
		}
	}
}

func TestBlitImageSources(t *testing.T) {
	ratios := []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
	}

	var srcs []image.Image
	for _, ratio := range ratios {
		full := image.NewYCbCr(image.Rect(0, 0, 37, 21), ratio)
		for i := range full.Y {
			full.Y[i] = byte(i*7 + 3)
		}
		for i := range full.Cb {
			full.Cb[i], full.Cr[i] = byte(i*13+1), byte(255-i*29)
		}
		srcs = append(srcs, full, full.SubImage(image.Rect(3, 5, 34, 20)), full.SubImage(image.Rect(4, 2, 36, 17)))
	}

	rgba := image.NewRGBA(image.Rect(0, 0, 30, 20))
	for i := range rgba.Pix {
		rgba.Pix[i] = byte(i*11 + 7)
	}
	srcs = append(srcs, rgba, rgba.SubImage(image.Rect(5, 3, 27, 19)))

	nrgba := image.NewNRGBA(image.Rect(0, 0, 9, 7))
	for i := range nrgba.Pix {
		nrgba.Pix[i] = byte(i*5 + 1)
	}
	srcs = append(srcs, nrgba)

	const w, h = 48, 30
	for i, src := range srcs {
		ref := imageToRGBA(src)
		b := src.Bounds()
		for _, bgra := range []bool{false, true} {
			r := placeImage(w, h, 3, b.Dx(), b.Dy())
			dst := make([]byte, w*h*4)
			blitImage(dst, w, r, src, bgra, nil)

			for y := 0; y < r.Dy(); y++ {
				for x := 0; x < r.Dx(); x++ {
					want := [4]byte(ref.Pix[ref.PixOffset(x, y):])
					if bgra {
						want[0], want[2] = want[2], want[0]
					}
					o := ((r.Min.Y+y)*w + r.Min.X + x) * 4
					if got := [4]byte(dst[o:]); got != want {
						t.Fatalf("source %d (%T %v) bgra=%v: pixel %d,%d = %v, want %v", i, src, b, bgra, x, y, got, want)
					}
				}
			}
		}
	}
}

func TestFitImage(t *testing.T) {
	cases := []struct {
		w, h, top, dw, dh int
		want              image.Rectangle
	}{
		{100, 80, 0, 100, 80, image.Rect(0, 0, 100, 80)},
		{100, 80, 0, 50, 40, image.Rect(0, 0, 100, 80)},
		{100, 80, 0, 16, 9, image.Rect(0, 12, 100, 68)},
		{100, 80, 0, 4, 8, image.Rect(30, 0, 70, 80)},
		{100, 80, 20, 16, 9, image.Rect(0, 22, 100, 78)},
		{101, 81, 0, 1, 1, image.Rect(10, 0, 91, 81)},
		{100, 80, 0, 1000, 1, image.Rect(0, 39, 100, 40)},
		{100, 80, 0, 3, 2, image.Rect(0, 6, 100, 73)},
		{80, 100, 0, 2, 3, image.Rect(6, 0, 73, 100)},
		{100, 80, 0, 0, 0, image.Rectangle{}},
		{100, 10, 20, 4, 3, image.Rectangle{}},
	}

	for _, c := range cases {
		if got := fitImage(c.w, c.h, c.top, c.dw, c.dh); got != c.want {
			t.Errorf("fitImage(%d,%d,%d,%d,%d) = %v, want %v", c.w, c.h, c.top, c.dw, c.dh, got, c.want)
		}
	}
}

func testFrame(ratio image.YCbCrSubsampleRatio) *image.YCbCr {
	full := image.NewYCbCr(image.Rect(0, 0, 37, 21), ratio)
	for i := range full.Y {
		full.Y[i] = byte(i*7 + 3)
	}
	for i := range full.Cb {
		full.Cb[i], full.Cr[i] = byte(i*13+1), byte(255-i*29)
	}

	return full.SubImage(image.Rect(3, 5, 34, 20)).(*image.YCbCr)
}

func TestFrameNative(t *testing.T) {
	osd := image.NewAlpha(image.Rect(0, 8, 40, 12))
	for i := range osd.Pix {
		osd.Pix[i] = byte(i * 37)
	}

	var vs video
	for _, ratio := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411,
	} {
		for _, mat := range []int{601, 709, 2020, MatrixGBR, MatrixYCgCo} {
			for _, full := range []bool{false, true} {
				for _, o := range []*image.Alpha{nil, osd} {
					src := testFrame(ratio)
					f := &Frame{YCbCr: src, Matrix: mat, FullRange: full, OSD: o}
					m := ycbcr.NewMatrix(mat, full)
					b := src.Bounds()

					const w, h = 40, 30
					r := layout(w, h, 0, f)
					if r.Dx() != b.Dx() || r.Dy() != b.Dy() {
						r = placeImage(w, h, 0, b.Dx(), b.Dy())
					}
					dst := make([]byte, w*h*4)
					blitImage(dst, w, r, f, true, &vs)

					for y := b.Min.Y; y < b.Max.Y; y++ {
						for x := b.Min.X; x < b.Max.X; x++ {
							c := src.YCbCrAt(x, y)
							yy := c.Y
							a := 0
							if o != nil {
								a = int(o.AlphaAt(x, y).A)
							}
							if mat != MatrixGBR {
								yy += byte((int(255-yy)*a + 127) / 255)
							}
							want := make([]byte, 4)
							m.Row(want, []byte{yy}, []byte{c.Cb}, []byte{c.Cr}, true)
							if mat == MatrixGBR {
								for i := range 3 {
									want[i] += byte((int(255-want[i])*a + 127) / 255)
								}
							}
							off := ((r.Min.Y+y-b.Min.Y)*w + r.Min.X + x - b.Min.X) * 4
							if got := dst[off : off+4]; string(got) != string(want) {
								t.Fatalf("%v %d full=%v osd=%v: pixel %d,%d = %v, want %v", ratio, mat, full, o != nil, x, y, got, want)
							}
						}
					}
				}
			}
		}
	}
}

func TestFrameScaled(t *testing.T) {
	src := testFrame(image.YCbCrSubsampleRatio420)
	b := src.Bounds()
	m := ycbcr.NewMatrix(709, false)

	ref := make([]byte, b.Dx()*b.Dy()*4)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := src.YCbCrAt(x, y)
			o := ((y-b.Min.Y)*b.Dx() + x - b.Min.X) * 4
			m.Row(ref[o:o+4], []byte{c.Y}, []byte{c.Cb}, []byte{c.Cr}, false)
		}
	}

	weights := func(dst, src int) [][]float64 {
		scale := float64(src) / float64(dst)
		support := max(1, scale)
		out := make([][]float64, dst)
		for i := range out {
			out[i] = make([]float64, src)
			center := (float64(i)+0.5)*scale - 0.5
			var sum float64
			for j := int(math.Floor(center-support)) + 1; j <= int(math.Floor(center+support)); j++ {
				v := max(0, 1-math.Abs(float64(j)-center)/support)
				out[i][min(max(j, 0), src-1)] += v
				sum += v
			}
			for j := range out[i] {
				out[i][j] /= sum
			}
		}

		return out
	}

	for _, c := range []struct{ w, h, top, dw, dh int }{
		{80, 60, 0, 0, 0},
		{17, 40, 0, 0, 0},
		{64, 48, 6, 0, 0},
		{50, 50, 0, 62, 15},
		{200, 120, 0, 0, 0},
		{31, 60, 0, 31, 30},
		{90, 40, 0, 62, 0},
	} {
		f := &Frame{YCbCr: src, Matrix: 709, Width: c.dw, Height: c.dh}
		r := layout(c.w, c.h, c.top, f)
		dw, dh := f.displaySize()
		if r != fitImage(c.w, c.h, c.top, dw, dh) || r.Empty() {
			t.Fatalf("%+v: layout = %v", c, r)
		}

		dst := make([]byte, c.w*c.h*4)
		var vs video
		blitImage(dst, c.w, r, f, false, &vs)

		hw, vw := weights(r.Dx(), b.Dx()), weights(r.Dy(), b.Dy())
		for y := range r.Dy() {
			for x := range r.Dx() {
				for ch := range 4 {
					var acc float64
					for sy, wy := range vw[y] {
						for sx, wx := range hw[x] {
							acc += wy * wx * float64(ref[(sy*b.Dx()+sx)*4+ch])
						}
					}
					got := dst[((r.Min.Y+y)*c.w+r.Min.X+x)*4+ch]
					if d := math.Abs(float64(got) - acc); d > 2 {
						t.Fatalf("%+v: pixel %d,%d ch%d = %d, want %.1f", c, x, y, ch, got, acc)
					}
				}
			}
		}
	}
}

func TestBarRects(t *testing.T) {
	for _, c := range []struct {
		w, h int
		r    image.Rectangle
	}{
		{40, 30, image.Rect(5, 7, 30, 20)},
		{40, 30, image.Rect(0, 0, 40, 30)},
		{40, 30, image.Rect(0, 5, 40, 25)},
		{40, 30, image.Rect(10, 0, 30, 30)},
		{40, 30, image.Rectangle{}},
	} {
		covered := make([]int, c.w*c.h)
		for _, b := range barRects(c.w, c.h, c.r) {
			if b.Empty() {
				t.Fatalf("%v: empty bar %v", c.r, b)
			}
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					covered[y*c.w+x]++
				}
			}
		}
		for y := range c.h {
			for x := range c.w {
				want := 1
				if image.Pt(x, y).In(c.r) {
					want = 0
				}
				if covered[y*c.w+x] != want {
					t.Fatalf("%v: pixel %d,%d covered %d times, want %d", c.r, x, y, covered[y*c.w+x], want)
				}
			}
		}
	}
}

func TestCopyNV12(t *testing.T) {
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
		for _, o := range []*image.Alpha{nil, osd} {
			src := full.SubImage(r).(*image.YCbCr)
			w, h := (r.Dx()+1)&^1, (r.Dy()+1)&^1
			pitch := w + 6
			uv := pitch*h + 10
			dst := make([]byte, uv+pitch*h/2)

			var buf []byte
			if o != nil {
				buf = make([]byte, r.Dx())
			}
			copyNV12(dst, pitch, uv, w, h, src, o, buf)

			for py := range h {
				for px := range w {
					x, y := r.Min.X+min(px, r.Dx()-1), r.Min.Y+min(py, r.Dy()-1)
					c := src.YCbCrAt(x, y)
					yy := c.Y
					if o != nil {
						yy += byte((int(255-yy)*int(o.AlphaAt(x, y).A) + 127) / 255)
					}
					if got := dst[py*pitch+px]; got != yy {
						t.Fatalf("%v: Y at %d,%d = %d, want %d", r, px, py, got, yy)
					}
					ci := uv + (py/2)*pitch + px/2*2
					if dst[ci] != c.Cb || dst[ci+1] != c.Cr {
						t.Fatalf("%v: CbCr at %d,%d = %d %d, want %d %d", r, px, py, dst[ci], dst[ci+1], c.Cb, c.Cr)
					}
				}
			}
		}
	}
}

func TestCopyNV12Half(t *testing.T) {
	full := image.NewYCbCr(image.Rect(0, 0, 27, 19), image.YCbCrSubsampleRatio420)
	for i := range full.Y {
		full.Y[i] = byte(i*7 + 3)
	}
	for i := range full.Cb {
		full.Cb[i], full.Cr[i] = byte(i*13+1), byte(255-i*29)
	}
	osd := image.NewAlpha(image.Rect(4, 3, 11, 8))
	for i := range osd.Pix {
		osd.Pix[i] = byte(40 + i*9)
	}

	luma := func(src *image.YCbCr, o *image.Alpha, x, y int) int {
		x, y = min(x, src.Rect.Max.X-1), min(y, src.Rect.Max.Y-1)
		v := src.YCbCrAt(x, y).Y
		if o != nil {
			v += byte((int(255-v)*int(o.AlphaAt(x, y).A) + 127) / 255)
		}

		return int(v)
	}

	for _, r := range []image.Rectangle{full.Rect, image.Rect(2, 2, 26, 18), image.Rect(2, 4, 21, 15), image.Rect(4, 2, 25, 19)} {
		for _, o := range []*image.Alpha{nil, osd} {
			src := full.SubImage(r).(*image.YCbCr)
			w, h := ((r.Dx()+1)/2+1)&^1, ((r.Dy()+1)/2+1)&^1
			pitch := w + 6
			uv := pitch*h + 10
			dst := make([]byte, uv+pitch*h/2)

			var buf []byte
			if o != nil {
				buf = make([]byte, 2*r.Dx())
			}
			copyNV12Half(dst, pitch, uv, w, h, src, o, buf)

			for py := range h {
				for px := range w {
					x, y := r.Min.X+min(2*px, r.Dx()-1), r.Min.Y+min(2*py, r.Dy()-1)
					x1, y1 := r.Min.X+min(2*px+1, r.Dx()-1), r.Min.Y+min(2*py+1, r.Dy()-1)
					want := (luma(src, o, x, y) + luma(src, o, x1, y) + luma(src, o, x, y1) + luma(src, o, x1, y1) + 2) >> 2
					if got := int(dst[py*pitch+px]); got != want {
						t.Fatalf("%v osd=%v: Y at %d,%d = %d, want %d", r, o != nil, px, py, got, want)
					}
				}
			}

			cw := (r.Dx() + 1) / 2
			for cy := range h / 2 {
				for cx := range w / 2 {
					var cb, cr int
					for _, d := range [][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
						xx := r.Min.X + 2*min(2*cx+d[0], cw-1)
						yy := r.Min.Y + min(4*cy+2*d[1], r.Dy()-1)
						c := src.YCbCrAt(xx, yy)
						cb, cr = cb+int(c.Cb), cr+int(c.Cr)
					}
					ci := uv + cy*pitch + 2*cx
					if int(dst[ci]) != (cb+2)>>2 || int(dst[ci+1]) != (cr+2)>>2 {
						t.Fatalf("%v: CbCr at %d,%d = %d %d, want %d %d", r, cx, cy, dst[ci], dst[ci+1], (cb+2)>>2, (cr+2)>>2)
					}
				}
			}
		}
	}
}

func TestCleanTitle(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		want  string
	}{
		{"Čačak – Ђурђевдан.jpg", 0, "Čačak – Ђурђевдан.jpg"},
		{"bad\xff\xfename", 0, "bad\uFFFDname"},
		{"a\x00b", 0, "ab"},
		{"žžž", 3, "ž"},
		{"žžž", 4, "žž"},
		{"日本", 5, "日"},
		{"abc", 10, "abc"},
	} {
		if got := cleanTitle(c.in, c.limit); got != c.want {
			t.Errorf("cleanTitle(%q, %d) = %q, want %q", c.in, c.limit, got, c.want)
		}
	}
}

func TestFrameRGBCoded(t *testing.T) {
	var vs video

	src := image.NewYCbCr(image.Rect(0, 0, 2, 1), image.YCbCrSubsampleRatio444)
	src.Y[0], src.Cb[0], src.Cr[0] = 10, 20, 30
	src.Y[1], src.Cb[1], src.Cr[1] = 100, 128+20, 128-10

	for _, c := range []struct {
		matrix int
		want   [2][3]byte
	}{
		{MatrixGBR, [2][3]byte{{30, 10, 20}, {118, 100, 148}}},
		{MatrixYCgCo, [2][3]byte{{20, 0, 216}, {70, 120, 90}}},
	} {
		f := &Frame{YCbCr: src, Matrix: c.matrix, FullRange: true}
		dst := make([]byte, 2*4)
		blitImage(dst, 2, image.Rect(0, 0, 2, 1), f, false, &vs)

		for i, w := range c.want {
			if got := [3]byte(dst[i*4 : i*4+3]); got != w {
				t.Errorf("matrix %d pixel %d: %v, want %v", c.matrix, i, got, w)
			}
		}

		if f.rgbCoded() != true {
			t.Errorf("matrix %d not reported as RGB-coded", c.matrix)
		}
	}

	if (&Frame{Matrix: 709}).rgbCoded() {
		t.Error("709 reported as RGB-coded")
	}
}
