// Package ycbcr converts YCbCr rows to RGBA or BGRA.
package ycbcr

import "math"

// Matrix holds the 16.16 fixed-point coefficients of a YCbCr to RGB conversion.
type Matrix struct {
	y, rv, gu, gv, bu, k int32

	kind int
}

// GBR and YCgCo are the matrix codes of RGB-coded samples, beside 601, 709 and 2020.
const (
	GBR   = -1
	YCgCo = -2
)

// Std is BT.601 full range, bit-exact with color.YCbCrToRGB.
var Std = Matrix{y: 0x10101, rv: 91881, gu: -22554, gv: -46802, bu: 116130}

// NewMatrix returns the conversion for a BT.601, 709 or 2020 matrix in limited or full range.
func NewMatrix(matrix int, full bool) Matrix {
	if matrix == GBR || matrix == YCgCo {
		return newRGBCoded(matrix, full)
	}

	kr, kb := 0.299, 0.114
	switch matrix {
	case 709:
		kr, kb = 0.2126, 0.0722
	case 2020:
		kr, kb = 0.2627, 0.0593
	}

	sy, sc, off := 255.0/219, 255.0/224, 16.0
	if full {
		sy, sc, off = 1, 1, 0
	}

	kg := 1 - kr - kb
	fix := func(v float64) int32 { return int32(math.Round(v * 65536)) }

	m := Matrix{
		y:  fix(sy),
		rv: fix(sc * 2 * (1 - kr)),
		gu: fix(-sc * 2 * (1 - kb) * kb / kg),
		gv: fix(-sc * 2 * (1 - kr) * kr / kg),
		bu: fix(sc * 2 * (1 - kb)),
	}
	m.k = 1<<15 - int32(off)*m.y

	return m
}

// GBR reports whether m maps the Y, Cb and Cr planes to G, B and R.
func (m *Matrix) GBR() bool { return m.kind == GBR }

func newRGBCoded(kind int, full bool) Matrix {
	sy, sc, off := 255.0/219, 255.0/224, 16.0
	if full {
		sy, sc, off = 1, 1, 0
	}

	fix := func(v float64) int32 { return int32(math.Round(v * 65536)) }

	m := Matrix{y: fix(sy), rv: fix(sc), kind: kind}
	m.k = 1<<15 - int32(off)*m.y

	return m
}

type kernel func(dst, y, cb, cr *byte, n int, m *Matrix) int

type impl struct {
	name                     string
	ok                       bool
	rgba, bgra, rgba2, bgra2 kernel
}

var active = pick()

func pick() *impl {
	for i := range impls {
		if impls[i].ok {
			return &impls[i]
		}
	}

	return nil
}

func run(k impl, m *Matrix, dst, y, cb, cr []byte, n int, bgra, half bool) int {
	f := k.rgba
	switch {
	case half && bgra:
		f = k.bgra2
	case half:
		f = k.rgba2
	case bgra:
		f = k.bgra
	}

	return f(&dst[0], &y[0], &cb[0], &cr[0], n, m)
}

// Row converts a row with full chroma.
func (m *Matrix) Row(dst, y, cb, cr []byte, bgra bool) {
	n := len(y)
	if n == 0 {
		return
	}
	_, _, _ = dst[4*n-1], cb[n-1], cr[n-1]

	i := 0
	if active != nil && m.kind == 0 {
		i = run(*active, m, dst, y, cb, cr, n, bgra, false)
	}
	for ; i < n; i++ {
		m.put(dst[4*i:4*i+4], y[i], cb[i], cr[i], bgra)
	}
}

// Row2 converts a row with horizontally halved chroma.
func (m *Matrix) Row2(dst, y, cb, cr []byte, bgra bool) {
	n := len(y)
	if n == 0 {
		return
	}
	_, _, _ = dst[4*n-1], cb[(n-1)/2], cr[(n-1)/2]

	i := 0
	if active != nil && m.kind == 0 {
		i = run(*active, m, dst, y, cb, cr, n, bgra, true)
	}
	for ; i < n; i++ {
		m.put(dst[4*i:4*i+4], y[i], cb[i/2], cr[i/2], bgra)
	}
}

func clamp(v int32) byte {
	return byte(min(max(v>>16, 0), 255))
}

func (m *Matrix) put(p []byte, y, cb, cr byte, bgra bool) {
	yy := int32(y)*m.y + m.k
	u, v := int32(cb)-128, int32(cr)-128

	var r, g, b byte
	switch m.kind {
	case GBR:
		r, g, b = clamp(int32(cr)*m.y+m.k), clamp(yy), clamp(int32(cb)*m.y+m.k)
	case YCgCo:
		cg, co := u*m.rv, v*m.rv
		r, g, b = clamp(yy-cg+co), clamp(yy+cg), clamp(yy-cg-co)
	default:
		r, g, b = clamp(yy+m.rv*v), clamp(yy+m.gu*u+m.gv*v), clamp(yy+m.bu*u)
	}

	if bgra {
		r, b = b, r
	}
	p[0], p[1], p[2], p[3] = r, g, b, 0xff
}
