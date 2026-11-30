package main

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"testing"

	"github.com/anthonynsimon/bild/transform"
	"github.com/gen2brain/jpegn"
)

func pattern(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), uint8((x*7 + y*13) % 256), 255})
		}
	}

	return img
}

func ycbcrImage(t *testing.T, w, h int) *image.YCbCr {
	t.Helper()

	var b bytes.Buffer
	if err := jpegn.Encode(&b, pattern(w, h), &jpegn.EncodeOptions{Quality: 90}); err != nil {
		t.Fatal(err)
	}

	img, err := jpegn.Decode(&b)
	if err != nil {
		t.Fatal(err)
	}

	y, ok := img.(*image.YCbCr)
	if !ok {
		t.Fatalf("decoded %T", img)
	}

	return y
}

func TestResampleMatchesBild(t *testing.T) {
	src := pattern(301, 197)

	for _, f := range []transform.ResampleFilter{transform.NearestNeighbor, transform.Linear, transform.CatmullRom, transform.Lanczos} {
		for _, size := range [][2]int{{100, 66}, {37, 191}, {640, 400}, {301, 197}, {1, 1}} {
			want := transform.Resize(src, size[0], size[1], f)
			if got := resample(src, size[0], size[1], f); !bytes.Equal(got.Pix, want.Pix) {
				t.Errorf("support %v %dx%d differs from bild", f.Support, size[0], size[1])
			}
		}

		sub := src.SubImage(image.Rect(13, 7, 250, 180))
		want := transform.Resize(transform.Crop(src, sub.Bounds()), 90, 120, f)
		if got := resample(sub, 90, 120, f); !bytes.Equal(got.Pix, want.Pix) {
			t.Errorf("support %v sub-image differs from bild", f.Support)
		}
	}
}

func TestResampleYCbCr(t *testing.T) {
	src := ycbcrImage(t, 333, 211)

	for _, img := range []image.Image{src, src.SubImage(image.Rect(5, 3, 300, 200))} {
		rgba := toRGBA(img)

		for _, f := range []transform.ResampleFilter{transform.NearestNeighbor, transform.Linear, transform.Lanczos} {
			for _, size := range [][2]int{{120, 80}, {500, 400}} {
				want := resample(rgba, size[0], size[1], f)
				if got := resample(img, size[0], size[1], f); !bytes.Equal(got.Pix, want.Pix) {
					t.Errorf("%v support %v %dx%d: YCbCr differs from its RGBA", img.Bounds(), f.Support, size[0], size[1])
				}
			}
		}
	}
}

func TestOrientation(t *testing.T) {
	src := pattern(5, 3)

	for _, flipH := range []bool{false, true} {
		for _, flipV := range []bool{false, true} {
			for _, rot := range []int{0, 90, 180, 270} {
				var want image.Image = src
				if flipH {
					want = transform.FlipH(want)
				}
				if flipV {
					want = transform.FlipV(want)
				}
				if rot != 0 {
					want = transform.Rotate(want, float64(rot), &transform.RotationOptions{ResizeBounds: true})
				}

				got := toRGBA(jpegn.Orient(src, orientation(flipH, flipV, rot)))
				if !bytes.Equal(got.Pix, want.(*image.RGBA).Pix) || got.Rect.Size() != want.Bounds().Size() {
					t.Errorf("flipH=%v flipV=%v rotation=%d: orientation %d differs from bild", flipH, flipV, rot, orientation(flipH, flipV, rot))
				}
			}
		}
	}
}

func TestComposeGIF(t *testing.T) {
	red := color.RGBA{255, 0, 0, 255}
	blue := color.RGBA{0, 0, 255, 255}
	green := color.RGBA{0, 255, 0, 255}
	clearPx := color.RGBA{}
	pal := color.Palette{clearPx, red, blue, green}

	frame := func(r image.Rectangle, idx uint8) *image.Paletted {
		p := image.NewPaletted(r, pal)
		for i := range p.Pix {
			p.Pix[i] = idx
		}

		return p
	}

	f0 := frame(image.Rect(1, 1, 5, 4), 1)
	f1 := frame(image.Rect(4, 2, 8, 6), 2)
	f1.SetColorIndex(4, 2, 0)
	f2 := frame(image.Rect(0, 0, 2, 2), 3)
	f3 := frame(image.Rect(6, 5, 8, 6), 3)

	g := &gif.GIF{
		Image:    []*image.Paletted{f0, f1, f2, f3},
		Delay:    []int{0, 1, 5, 20},
		Disposal: []byte{gif.DisposalNone, gif.DisposalBackground, gif.DisposalPrevious, gif.DisposalNone},
		Config:   image.Config{ColorModel: pal, Width: 8, Height: 6},
	}

	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatal(err)
	}

	dec, err := gif.DecodeAll(&buf)
	if err != nil {
		t.Fatal(err)
	}

	frames := composeGIF(dec)
	if len(frames) != 4 {
		t.Fatalf("%d frames", len(frames))
	}

	for i, c := range []struct {
		frame int
		x, y  int
		want  color.RGBA
	}{
		{0, 0, 0, clearPx},
		{0, 1, 1, red},
		{0, 4, 3, red},
		{0, 5, 1, clearPx},
		{1, 4, 2, red},
		{1, 5, 2, blue},
		{1, 7, 5, blue},
		{1, 1, 1, red},
		{2, 0, 0, green},
		{2, 1, 1, green},
		{2, 2, 2, red},
		{2, 5, 2, clearPx},
		{2, 4, 3, clearPx},
		{3, 0, 0, clearPx},
		{3, 1, 1, red},
		{3, 7, 5, green},
		{3, 5, 5, clearPx},
	} {
		if got := frames[c.frame].(*image.RGBA).RGBAAt(c.x, c.y); got != c.want {
			t.Errorf("case %d: frame %d at %d,%d = %v, want %v", i, c.frame, c.x, c.y, got, c.want)
		}
	}

	for i, f := range frames {
		if f.Bounds() != image.Rect(0, 0, 8, 6) {
			t.Errorf("frame %d bounds %v", i, f.Bounds())
		}
	}
}
