package ycbcr

import (
	"bytes"
	"fmt"
	"image/color"
	"math"
	"testing"
)

func matrices() map[string]Matrix {
	out := map[string]Matrix{"std": Std}
	for _, mat := range []int{601, 709, 2020} {
		out[fmt.Sprint(mat, " limited")] = NewMatrix(mat, false)
		out[fmt.Sprint(mat, " full")] = NewMatrix(mat, true)
	}

	return out
}

func reference(m *Matrix, dst, y, cb, cr []byte, half, bgra bool) {
	for i := range y {
		c := i
		if half {
			c = i / 2
		}
		m.put(dst[4*i:], y[i], cb[c], cr[c], bgra)
	}
}

func check(t *testing.T, name string, m *Matrix, conv func(dst, y, cb, cr []byte, bgra bool), half bool) {
	t.Helper()

	y := make([]byte, 256)
	for i := range y {
		y[i] = byte(i)
	}
	cb := make([]byte, 256)
	cr := make([]byte, 256)
	got := make([]byte, 4*256)
	want := make([]byte, 4*256)

	for _, bgra := range []bool{false, true} {
		for b := 0; b < 256; b++ {
			for r := 0; r < 256; r++ {
				for i := range cb {
					cb[i], cr[i] = byte(b), byte(r)
				}
				conv(got, y, cb, cr, bgra)
				reference(m, want, y, cb, cr, half, bgra)
				if !bytes.Equal(got, want) {
					t.Fatalf("%s bgra=%v cb=%d cr=%d: mismatch", name, bgra, b, r)
				}
			}
		}
	}
}

func TestRowExhaustive(t *testing.T) {
	for _, k := range impls {
		if !k.ok {
			t.Logf("%s: not supported by this CPU", k.name)
			continue
		}

		for name, m := range matrices() {
			check(t, k.name+"/"+name, &m, func(dst, y, cb, cr []byte, bgra bool) {
				n := run(k, &m, dst, y, cb, cr, len(y), bgra, false)
				for i := n; i < len(y); i++ {
					m.put(dst[4*i:], y[i], cb[i], cr[i], bgra)
				}
			}, false)
			check(t, k.name+"/"+name+"/half", &m, func(dst, y, cb, cr []byte, bgra bool) {
				n := run(k, &m, dst, y, cb, cr, len(y), bgra, true)
				for i := n; i < len(y); i++ {
					m.put(dst[4*i:], y[i], cb[i/2], cr[i/2], bgra)
				}
			}, true)
		}
	}
}

func TestRowLengths(t *testing.T) {
	for n := 0; n <= 70; n++ {
		y := make([]byte, n)
		cb := make([]byte, n)
		cr := make([]byte, n)
		for i := range y {
			y[i], cb[i], cr[i] = byte(i*37), byte(i*91+5), byte(255-i*53)
		}

		for name, m := range matrices() {
			for _, bgra := range []bool{false, true} {
				got := make([]byte, 4*n)
				want := make([]byte, 4*n)

				m.Row(got, y, cb, cr, bgra)
				reference(&m, want, y, cb, cr, false, bgra)
				if !bytes.Equal(got, want) {
					t.Fatalf("Row %s n=%d bgra=%v: mismatch", name, n, bgra)
				}

				m.Row2(got, y, cb[:(n+1)/2], cr[:(n+1)/2], bgra)
				reference(&m, want, y, cb, cr, true, bgra)
				if !bytes.Equal(got, want) {
					t.Fatalf("Row2 %s n=%d bgra=%v: mismatch", name, n, bgra)
				}
			}
		}
	}
}

func TestStdMatchesColor(t *testing.T) {
	p := make([]byte, 4)
	for i := range 1 << 24 {
		y, cb, cr := byte(i>>16), byte(i>>8), byte(i)
		Std.put(p, y, cb, cr, false)
		r, g, b := color.YCbCrToRGB(y, cb, cr)
		if p[0] != r || p[1] != g || p[2] != b || p[3] != 0xff {
			t.Fatalf("put(%d, %d, %d) = %v, want %d %d %d 255", y, cb, cr, p, r, g, b)
		}
	}
}

func TestMatrixReference(t *testing.T) {
	for _, c := range []struct {
		mat    int
		kr, kb float64
	}{{601, 0.299, 0.114}, {709, 0.2126, 0.0722}, {2020, 0.2627, 0.0593}} {
		for _, full := range []bool{false, true} {
			m := NewMatrix(c.mat, full)
			sy, sc, off := 255.0/219, 255.0/224, 16.0
			if full {
				sy, sc, off = 1, 1, 0
			}
			kg := 1 - c.kr - c.kb
			p := make([]byte, 4)
			for i := 0; i < 1<<24; i += 97 {
				y, cb, cr := float64(i>>16), float64(i>>8&0xff)-128, float64(i&0xff)-128
				yy := sy * (y - off)
				want := []float64{
					yy + sc*2*(1-c.kr)*cr,
					yy - sc*2*(1-c.kb)*c.kb/kg*cb - sc*2*(1-c.kr)*c.kr/kg*cr,
					yy + sc*2*(1-c.kb)*cb,
				}
				m.put(p, byte(i>>16), byte(i>>8), byte(i), false)
				for ch, w := range want {
					if d := float64(p[ch]) - min(max(w, 0), 255); d > 1 || d < -1 {
						t.Fatalf("%d full=%v ycbcr=%06x ch%d = %d, want %.2f", c.mat, full, i, ch, p[ch], w)
					}
				}
			}
		}
	}
}

func BenchmarkRow2(b *testing.B) {
	const w = 1920
	y := make([]byte, w)
	cb := make([]byte, w/2)
	cr := make([]byte, w/2)
	dst := make([]byte, 4*w)
	b.SetBytes(4 * w * 1080)

	for i := 0; i < b.N; i++ {
		for r := 0; r < 1080; r++ {
			Std.Row2(dst, y, cb, cr, true)
		}
	}
}

func BenchmarkDrawEquivalent(b *testing.B) {
	const w = 1920
	y := make([]byte, w)
	cb := make([]byte, w/2)
	cr := make([]byte, w/2)
	dst := make([]byte, 4*w)
	b.SetBytes(4 * w * 1080)

	for i := 0; i < b.N; i++ {
		for r := 0; r < 1080; r++ {
			for x := 0; x < w; x++ {
				Std.put(dst[4*x:], y[x], cb[x/2], cr[x/2], true)
			}
		}
	}
}

func TestRGBCoded(t *testing.T) {
	cl := func(v int32) byte { return byte(min(max(v, 0), 255)) }

	for _, full := range []bool{false, true} {
		sy, sc, off := math.Round(65536*255.0/219), math.Round(65536*255.0/224), int32(16)
		if full {
			sy, sc, off = 65536, 65536, 0
		}

		ky, kc := int32(sy), int32(sc)
		k := 1<<15 - off*ky

		gbr, ycgco := NewMatrix(GBR, full), NewMatrix(YCgCo, full)
		p := make([]byte, 4)

		for i := range 1 << 24 {
			y, cb, cr := int32(i>>16), int32(i>>8&255), int32(i&255)

			gbr.put(p, byte(y), byte(cb), byte(cr), false)
			if want := [3]byte{cl((cr*ky + k) >> 16), cl((y*ky + k) >> 16), cl((cb*ky + k) >> 16)}; [3]byte(p[:3]) != want || p[3] != 0xff {
				t.Fatalf("GBR full=%v (%d,%d,%d): %v, want %v", full, y, cb, cr, p, want)
			}

			ycgco.put(p, byte(y), byte(cb), byte(cr), false)
			yy := y*ky - off*ky
			cg, co := (cb-128)*kc, (cr-128)*kc
			tt := yy - cg
			if want := [3]byte{cl((tt + co + 1<<15) >> 16), cl((yy + cg + 1<<15) >> 16), cl((tt - co + 1<<15) >> 16)}; [3]byte(p[:3]) != want {
				t.Fatalf("YCgCo full=%v (%d,%d,%d): %v, want %v", full, y, cb, cr, p, want)
			}

			if full {
				fy, fg, fo := float64(y), float64(cb-128), float64(cr-128)
				for c, v := range []float64{fy - fg + fo, fy + fg, fy - fg - fo} {
					if math.Abs(float64(p[c])-math.Min(math.Max(v, 0), 255)) > 0.5 {
						t.Fatalf("YCgCo full (%d,%d,%d) channel %d: %d, ideal %.1f", y, cb, cr, c, p[c], v)
					}
				}
			}
		}

		for _, m := range []Matrix{gbr, ycgco} {
			n := 37
			y, cb, cr := make([]byte, n), make([]byte, n), make([]byte, n)
			for i := range y {
				y[i], cb[i], cr[i] = byte(i*37), byte(i*91+5), byte(255-i*53)
			}

			for _, bgra := range []bool{false, true} {
				got, want := make([]byte, 4*n), make([]byte, 4*n)

				m.Row(got, y, cb, cr, bgra)
				reference(&m, want, y, cb, cr, false, bgra)
				if !bytes.Equal(got, want) {
					t.Errorf("Row kind %d full=%v bgra=%v differs from put", m.kind, full, bgra)
				}

				m.Row2(got, y, cb[:(n+1)/2], cr[:(n+1)/2], bgra)
				reference(&m, want, y, cb, cr, true, bgra)
				if !bytes.Equal(got, want) {
					t.Errorf("Row2 kind %d full=%v bgra=%v differs from put", m.kind, full, bgra)
				}
			}
		}
	}
}
