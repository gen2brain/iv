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

func TestDirectFrame(t *testing.T) {
	freed, loads := 0, 0

	p := &picture{
		width: 32, height: 16, cropX: 2, cropY: 4, cropW: 20, cropH: 10, chroma: 1, depth: 8, depthC: 8,
		color: colorInfo{matrix: 1, fullRange: true}, sarW: 2, sarH: 1, widthC: 16, heightC: 8,
		release: func() { freed++ },
		direct:  &iv.Buffer{X: 2, Y: 4},
	}

	p.load = func(p *picture) error {
		loads++

		p.y, p.cb, p.cr = make([]uint8, 32*16), make([]uint8, 16*8), make([]uint8, 16*8)
		p.strideY, p.strideC = 32, 16
		p.y[4*32+2], p.cb[2*16+1] = 77, 88

		return nil
	}

	d := &directMode{}
	f := directFrame(p, "auto", d)

	if f.Buffer != p.direct || f.Rect != image.Rect(0, 0, 20, 10) || f.Matrix != 709 || !f.FullRange || f.Width != 40 || f.Height != 10 || len(f.Y) != 0 {
		t.Errorf("frame %+v", f)
	}

	f.Ref()
	f.Unref()

	if freed != 0 {
		t.Fatal("freed while held")
	}

	if err := f.Load(); err != nil || loads != 1 || f.Y[0] != 77 || f.Cb[0] != 88 || f.Rect != image.Rect(0, 0, 20, 10) {
		t.Errorf("loaded %d times, %v", loads, err)
	}

	before := d.n.Load()
	f.OSD = image.NewAlpha(image.Rect(0, 0, 4, 4))
	f.YCbCr.Y = nil

	if err := f.Load(); err != nil || d.n.Load() != before {
		t.Errorf("a frame with the OSD counted as refused: %v", err)
	}

	f.OSD = nil

	out := &frames{pool: make(chan *iv.Frame, 4)}
	out.recycle(f)

	if freed != 1 || len(out.pool) != 0 {
		t.Errorf("freed %d times, %d frames pooled", freed, len(out.pool))
	}

	d.n.Store(0)
	d.loaded(drmFormatP010)

	if !d.wantEight() || d.n.Load() != 0 {
		t.Error("first load of P010 did not ask for eight bits")
	}

	d.loaded(drmFormatP010)

	if d.n.Load() != 1 {
		t.Error("second load of P010 not counted")
	}

	d.n.Store(0)

	for range maxLoads {
		if !d.on() {
			t.Error("off too soon")
		}

		d.loaded(0)
	}

	d.n.Store(maxLoads)

	if d.on() || (*directMode)(nil).on() || (*directMode)(nil).wantEight() {
		t.Error("still on")
	}
}
