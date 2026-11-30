package audio

import (
	"math"
	"os"
	"slices"
	"testing"
	"time"
)

func tone(freq float64, rate, n, ch int) []float32 {
	s := make([]float32, n*ch)
	for i := range n {
		v := float32(0.8 * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
		for c := range ch {
			s[i*ch+c] = v
		}
	}

	return s
}

func power(s []float32, freq float64, rate, ch, c int) float64 {
	var re, im float64

	n := len(s) / ch
	for i := range n {
		w := 2 * math.Pi * freq * float64(i) / float64(rate)
		re += float64(s[i*ch+c]) * math.Cos(w)
		im += float64(s[i*ch+c]) * math.Sin(w)
	}

	return 2 * math.Hypot(re, im) / float64(n)
}

func TestResampleTone(t *testing.T) {
	for _, c := range []struct {
		in, out int
		freq    float64
	}{
		{44100, 48000, 1000},
		{48000, 44100, 1000},
		{22050, 48000, 5000},
		{96000, 44100, 15000},
		{8000, 48000, 3000},
	} {
		r := newResampler(c.in, c.out, 2)
		out := r.process(nil, tone(c.freq, c.in, c.in, 2))

		want := c.out - int(float64(r.width)*float64(c.out)/float64(c.in))
		if n := len(out) / 2; n < want-2 || n > c.out {
			t.Errorf("%d->%d: %d frames, want about %d", c.in, c.out, n, want)
		}

		mid := out[len(out)/4 : len(out)*3/4]
		mid = mid[:len(mid)/2*2]
		for ch := range 2 {
			if a := power(mid, c.freq, c.out, 2, ch); math.Abs(a-0.8) > 0.01 {
				t.Errorf("%d->%d %g Hz channel %d: amplitude %.4f, want 0.8", c.in, c.out, c.freq, ch, a)
			}
		}
	}
}

func TestResampleStopband(t *testing.T) {
	r := newResampler(96000, 44100, 1)
	out := r.process(nil, tone(30000, 96000, 96000, 1))

	var peak float64
	for _, v := range out[len(out)/4 : len(out)*3/4] {
		peak = max(peak, math.Abs(float64(v)))
	}

	if peak > 0.8e-3 {
		t.Errorf("30 kHz leaks through at %.5f", peak)
	}
}

func TestResampleChunks(t *testing.T) {
	src := tone(440, 44100, 10000, 2)

	whole := newResampler(44100, 48000, 2).process(nil, src)

	r := newResampler(44100, 48000, 2)

	var parts []float32
	for i := 0; i < len(src); {
		n := min(2*(1+i%613), len(src)-i)
		parts = r.process(parts, src[i:i+n])
		i += n

		if r.delay() < 0 {
			t.Fatalf("negative delay %v", r.delay())
		}
	}

	if len(parts) != len(whole) {
		t.Fatalf("chunked %d samples, whole %d", len(parts), len(whole))
	}

	for i := range whole {
		if math.Abs(float64(parts[i]-whole[i])) > 1e-6 {
			t.Fatalf("sample %d: chunked %v, whole %v", i, parts[i], whole[i])
		}
	}

	r.reset()
	if got := r.process(nil, src); !slices.Equal(got, whole) {
		t.Error("reset does not restart the stream")
	}
}

func TestRemix(t *testing.T) {
	for _, c := range []struct {
		in, out int
		src     []float32
		want    []float32
	}{
		{1, 2, []float32{1, 2}, []float32{1, 1, 2, 2}},
		{2, 1, []float32{1, 3, -1, 1}, []float32{2, 0}},
		{1, 4, []float32{1}, []float32{1, 1, 0, 0}},
		{2, 4, []float32{1, 2}, []float32{1, 2, 0, 0}},
		{2, 2, []float32{1, 2}, []float32{1, 2}},
	} {
		if got := remix(nil, c.src, c.in, c.out); !slices.Equal(got, c.want) {
			t.Errorf("%d->%d: %v, want %v", c.in, c.out, got, c.want)
		}
	}
}

func TestDevice(t *testing.T) {
	if os.Getenv("AUDIO_DEVICE_TEST") == "" {
		t.Skip("AUDIO_DEVICE_TEST not set")
	}

	for _, f := range []struct{ rate, ch int }{{48000, 2}, {44100, 2}, {32000, 1}, {22050, 2}} {
		s, name, err := Open(f.rate, f.ch, 60*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}

		src := tone(440, f.rate, 3*f.rate, f.ch)
		chunk := f.rate / 50 * f.ch
		start := time.Now()

		for i := 0; i < len(src); i += chunk {
			if err := s.Write(src[i:min(i+chunk, len(src))]); err != nil {
				t.Fatal(err)
			}
		}

		elapsed, delay := time.Since(start), s.Delay()
		total := elapsed + delay

		t.Logf("%s %d Hz %d ch: wrote 3s in %v, delay %v", name, f.rate, f.ch, elapsed.Round(time.Millisecond), delay.Round(time.Millisecond))

		if total < 2950*time.Millisecond || total > 3150*time.Millisecond {
			t.Errorf("%s %d Hz: write time plus delay %v, want 3s", name, f.rate, total)
		}

		if err := s.Flush(); err != nil {
			t.Error(err)
		}

		if d := s.Delay(); d > 30*time.Millisecond {
			t.Errorf("delay after flush %v", d)
		}

		s.Close()
	}
}
