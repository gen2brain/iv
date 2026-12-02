package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"testing"

	"github.com/gen2brain/vpx/webp"
)

func TestWebPLossyColor(t *testing.T) {
	want := color.RGBA{R: 200, G: 40, B: 60, A: 255}
	src := image.NewRGBA(image.Rect(0, 0, 32, 32))
	draw.Draw(src, src.Bounds(), &image.Uniform{C: want}, image.Point{}, draw.Src)

	var buf bytes.Buffer
	if err := webp.Encode(&buf, src, webp.EncodeOptions{Quality: 100}); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "c.webp")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	img, err := decodeImage("WEBP", bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}

	frames, _, err := decodeAll(info{Name: path, Format: "WEBP"})
	if err != nil || len(frames) == 0 {
		t.Fatalf("decodeAll: %v, %d frames", err, len(frames))
	}

	for name, m := range map[string]image.Image{"decodeImage": img, "decodeAll": frames[0]} {
		r, g, b, _ := m.At(16, 16).RGBA()
		got := [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
		for i, w := range [3]int{int(want.R), int(want.G), int(want.B)} {
			if d := got[i] - w; d < -4 || d > 4 {
				t.Fatalf("%s: color %v, want %v", name, got, want)
			}
		}
	}
}

func TestDecodeTestdata(t *testing.T) {
	names, err := filepath.Glob(filepath.Join("testdata", "pattern*"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no testdata: %v", err)
	}

	quadrants := [4]color.RGBA{{0, 0, 0, 255}, {255, 255, 255, 255}, {200, 30, 30, 255}, {30, 30, 200, 255}}
	luma := func(c color.RGBA) int { return (299*int(c.R) + 587*int(c.G) + 114*int(c.B)) / 1000 }
	near := func(a, b, tol int) bool { return a-b <= tol && b-a <= tol }

	frames := map[string]int{"pattern.apng": 3, "pattern.gif": 3, "pattern-anim.webp": 3}

	for _, name := range names {
		base := filepath.Base(name)

		fi, err := fileInfo(name)
		if err != nil {
			t.Errorf("%s: %v", base, err)
			continue
		}

		d, err := decodeInfo(fi)
		if err != nil {
			t.Errorf("%s: %v", base, err)
			continue
		}

		if want := max(frames[base], 1); len(d.origs) != want {
			t.Errorf("%s: %d frames, want %d", base, len(d.origs), want)
		}

		for k, img := range d.origs {
			b := img.Bounds()
			if w, h := b.Dx(), b.Dy(); w != 64 || h != 48 && !(base == "pattern.icns" && h == 64) {
				t.Errorf("%s: frame %d is %dx%d", base, k, w, h)
				continue
			}

			var got [4]color.RGBA
			for q := range 4 {
				x, y := b.Min.X+b.Dx()/4+q%2*b.Dx()/2, b.Min.Y+b.Dy()/4+q/2*b.Dy()/2
				got[q] = color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			}

			for q := range 4 {
				want, c := quadrants[(q+k)%4], got[q]

				ok := true
				switch filepath.Ext(base) {
				case ".pbm", ".xbm":
					ok = luma(c) > 128 == (luma(want) > 128)
				case ".pgm":
					ok = near(luma(c), luma(want), 24)
				case ".hdr", ".pfm":
					ok = luma(got[0]) < luma(got[1]) && got[2].R > got[2].B && got[3].B > got[3].R
				default:
					ok = near(int(c.R), int(want.R), 24) && near(int(c.G), int(want.G), 24) && near(int(c.B), int(want.B), 24)
				}

				if !ok {
					t.Errorf("%s: frame %d quadrant %d is %v, want %v", base, k, q, c, want)
				}
			}
		}
	}
}
