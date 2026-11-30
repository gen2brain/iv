package main

import (
	"bytes"
	"image"
	"path/filepath"
	"testing"
	"time"

	"github.com/gen2brain/iv"
)

func TestOSDMask(t *testing.T) {
	if got := clockText(83*time.Second + 470*time.Millisecond); got != "1:23.5" {
		t.Errorf("clock text %q, want 1:23.5", got)
	}

	for _, size := range []image.Point{{4, 4}, {640, 360}, {1920, 1080}} {
		m := osdMask(size.X, size.Y, "0:12.3 / 0:40.0  paused")
		if !m.Rect.In(image.Rect(0, 0, size.X, size.Y)) {
			t.Fatalf("%v: mask %v outside the picture", size, m.Rect)
		}

		set := 0
		for _, a := range m.Pix {
			if a == 0xff {
				set++
			}
		}

		if size.Y >= 360 && (set == 0 || m.Rect.Max.Y > size.Y-8) {
			t.Errorf("%v: mask %v has %d text pixels", size, m.Rect, set)
		}
	}
}

func TestToFrame(t *testing.T) {
	for _, name := range []string{
		filepath.Join("testdata", "mbaff_mixed_p.264"),
		filepath.Join("testdata", "seek_open.mp4"),
	} {
		src, err := open(name, options{threads: 1, fps: 25, fpsSet: true, matrix: "auto"})
		if err != nil {
			t.Fatal(err)
		}

		var f *iv.Frame
		for range 3 {
			p, _, err := src.next()
			if err != nil {
				t.Fatal(err)
			}

			f = toFrame(f, p, "709")
			if f.Matrix != 709 || f.Rect != image.Rect(0, 0, p.cropW, p.cropH) {
				t.Fatalf("%s: frame %v matrix %d", name, f.Rect, f.Matrix)
			}

			sx, sy := p.width/p.widthC, p.height/p.heightC
			for y := range p.cropH {
				for x := range p.cropW {
					c := f.YCbCrAt(x, y)
					ci := (p.cropY+y)/sy*p.strideC + (p.cropX+x)/sx
					if c.Y != p.y[(p.cropY+y)*p.strideY+p.cropX+x] || c.Cb != p.cb[ci] || c.Cr != p.cr[ci] {
						t.Fatalf("%s: sample %d,%d differs", name, x, y)
					}
				}
			}

			p.free()
		}

		src.close()
	}
}

func TestDownRow(t *testing.T) {
	for shift := uint(0); shift <= 8; shift++ {
		src := make([]uint16, 1031)
		for i := range src {
			src[i] = uint16((i * 7919) % (1 << (8 + shift)))
		}
		src[0], src[1] = uint16(1<<(8+shift)-1), 0
		got := make([]uint8, len(src))
		downRow(got, src, shift)
		for i, v := range src {
			if got[i] != down(v, shift) {
				t.Fatalf("shift %d: %d -> %d, want %d", shift, v, got[i], down(v, shift))
			}
		}
	}
}

func TestToFrameRGBCoded(t *testing.T) {
	for _, c := range []struct {
		code     uint8
		override string
		want     int
	}{
		{0, "auto", iv.MatrixGBR},
		{8, "auto", iv.MatrixYCgCo},
		{0, "709", 709},
		{1, "auto", 709},
	} {
		p := &picture{
			width: 4, height: 2, cropW: 4, cropH: 2, chroma: 3, depth: 8, depthC: 8,
			color: colorInfo{matrix: c.code, fullRange: true},
			y:     []byte{1, 2, 3, 4, 5, 6, 7, 8}, cb: []byte{11, 12, 13, 14, 15, 16, 17, 18}, cr: []byte{21, 22, 23, 24, 25, 26, 27, 28},
			strideY: 4, strideC: 4, widthC: 4, heightC: 2,
		}

		f := toFrame(nil, p, c.override)
		if f.Matrix != c.want || !f.FullRange || f.SubsampleRatio != image.YCbCrSubsampleRatio444 {
			t.Errorf("code %d %s: matrix %d full %v ratio %v", c.code, c.override, f.Matrix, f.FullRange, f.SubsampleRatio)
		}

		if !bytes.Equal(f.Y, p.y) || !bytes.Equal(f.Cb, p.cb) || !bytes.Equal(f.Cr, p.cr) {
			t.Errorf("code %d: planes not copied as they are", c.code)
		}
	}
}
