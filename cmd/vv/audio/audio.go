package audio

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
)

// Sink plays interleaved float32 samples.
type Sink interface {
	Write(s []float32) error
	Flush() error
	Delay() time.Duration
	Close() error
}

type backend struct {
	name string
	open func(rate, ch int, latency time.Duration) (Sink, error)
}

// ErrNoOutput is returned when no backend could be opened.
var ErrNoOutput = errors.New("audio: no output")

// Open opens the first backend that works for rate and ch, and returns its name.
func Open(rate, ch int, latency time.Duration) (Sink, string, error) {
	if rate < 1 || ch < 1 {
		return nil, "", fmt.Errorf("audio: %d Hz %d channels", rate, ch)
	}

	if len(backends) == 0 {
		return nil, "", ErrNoOutput
	}

	var errs []string

	for _, b := range backends {
		s, err := b.open(rate, ch, latency)
		if err == nil {
			return s, b.name, nil
		}

		errs = append(errs, b.name+": "+err.Error())
	}

	return nil, "", fmt.Errorf("%w (%s)", ErrNoOutput, strings.Join(errs, "; "))
}

func remix(dst, src []float32, in, out int) []float32 {
	dst = dst[:0]

	for i := 0; i+in <= len(src); i += in {
		f := src[i : i+in]

		switch {
		case in == out:
			dst = append(dst, f...)
		case in == 1:
			for c := range out {
				if c < 2 {
					dst = append(dst, f[0])
				} else {
					dst = append(dst, 0)
				}
			}
		case out == 1:
			dst = append(dst, (f[0]+f[1])/2)
		default:
			for c := range out {
				if c < in {
					dst = append(dst, f[c])
				} else {
					dst = append(dst, 0)
				}
			}
		}
	}

	return dst
}

const (
	sincZeros  = 16
	sincPhases = 256
	kaiserBeta = 8.6
)

type resampler struct {
	ch    int
	in    int
	out   int
	step  float64
	width int
	table [][]float32

	hist []float32
	pos  float64
	held atomic.Int64
}

func bessel0(x float64) float64 {
	sum, term := 1.0, 1.0

	for k := 1; k < 64; k++ {
		term *= x * x / (4 * float64(k) * float64(k))
		sum += term

		if term < sum*1e-12 {
			break
		}
	}

	return sum
}

func newResampler(in, out, ch int) *resampler {
	fc := 0.97 * min(1, float64(out)/float64(in))
	width := int(math.Ceil(sincZeros / fc))

	r := &resampler{ch: ch, in: in, out: out, step: float64(in) / float64(out), width: width}
	r.table = make([][]float32, sincPhases+1)

	norm := bessel0(kaiserBeta)

	for p := range r.table {
		frac := float64(p) / sincPhases
		taps := make([]float32, 2*width)

		for j := range taps {
			d := frac + float64(width-1-j)
			x := d / float64(width)

			if x <= -1 || x >= 1 {
				continue
			}

			h := fc
			if d != 0 {
				h = math.Sin(math.Pi*fc*d) / (math.Pi * d)
			}

			taps[j] = float32(h * bessel0(kaiserBeta*math.Sqrt(1-x*x)) / norm)
		}

		r.table[p] = taps
	}

	r.reset()

	return r
}

func (r *resampler) reset() {
	r.hist = append(r.hist[:0], make([]float32, (r.width-1)*r.ch)...)
	r.pos = float64(r.width - 1)
	r.held.Store(0)
}

func (r *resampler) process(dst, src []float32) []float32 {
	r.hist = append(r.hist, src...)
	frames := len(r.hist) / r.ch

	for {
		base := int(r.pos)
		if base+r.width >= frames {
			break
		}

		frac := (r.pos - float64(base)) * sincPhases
		p := int(frac)
		t := float32(frac - float64(p))
		a, b := r.table[p], r.table[p+1]
		first := (base - r.width + 1) * r.ch

		for c := range r.ch {
			var sa, sb float32

			for j := range a {
				x := r.hist[first+j*r.ch+c]
				sa += a[j] * x
				sb += b[j] * x
			}

			dst = append(dst, sa+(sb-sa)*t)
		}

		r.pos += r.step
	}

	drop := max(int(r.pos)-r.width+1, 0)
	r.hist = append(r.hist[:0], r.hist[drop*r.ch:]...)
	r.pos -= float64(drop)
	r.held.Store(int64(float64(len(r.hist)/r.ch) - r.pos))

	return dst
}

func (r *resampler) delay() time.Duration {
	return time.Duration(r.held.Load()) * time.Second / time.Duration(r.in)
}

type converter struct {
	in, out int
	rs      *resampler
	mixed   []float32
	conv    []float32
}

func newConverter(rate, ch, devRate, devCh int) *converter {
	c := &converter{in: ch, out: devCh}
	if rate != devRate {
		c.rs = newResampler(rate, devRate, devCh)
	}

	return c
}

func (c *converter) process(s []float32) []float32 {
	if c.in == c.out && c.rs == nil {
		return s
	}

	c.mixed = remix(c.mixed, s, c.in, c.out)
	if c.rs == nil {
		return c.mixed
	}

	c.conv = c.rs.process(c.conv[:0], c.mixed)

	return c.conv
}

func (c *converter) reset() {
	if c.rs != nil {
		c.rs.reset()
	}
}

func (c *converter) delay() time.Duration {
	if c.rs == nil {
		return 0
	}

	return c.rs.delay()
}

func frames(n, rate int) time.Duration {
	return time.Duration(n) * time.Second / time.Duration(rate)
}

func clamp(v float32) float64 {
	return math.Max(-1, math.Min(1, float64(v)))
}
