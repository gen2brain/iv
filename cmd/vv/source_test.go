package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gen2brain/demux/mp4"
	"github.com/gen2brain/h264/avc"
	"github.com/gen2brain/hwdec"
	"github.com/gen2brain/iv"
)

func TestDecodeSeeks(t *testing.T) {
	for _, name := range []string{
		filepath.Join("testdata", "seek_open.mp4"),
		filepath.Join("testdata", "seek_open.mkv"),
		filepath.Join("testdata", "closed.flv"),
		filepath.Join("testdata", "mbaff_mixed_p.264"),
	} {
		for _, loop := range []bool{false, true} {
			out := &frames{ch: make(chan frame), pool: make(chan *iv.Frame, 4)}
			seeks := make(chan seekRequest, 1)
			quit := make(chan struct{})

			go decode(name, options{threads: 2, fps: 10, fpsSet: true, matrix: "auto"}, loop, out, seeks, quit, &stats{})

			read := func() frame {
				select {
				case f, ok := <-out.ch:
					if !ok {
						t.Fatalf("%s: decoder stopped: %v", name, out.err)
					}

					return f
				case <-time.After(10 * time.Second):
					t.Fatalf("%s: no frame", name)
				}

				return frame{}
			}

			first := read()
			if first.gen != 0 || first.img == nil {
				t.Fatalf("%s: first frame %+v", name, first)
			}

			for gen, at := range []time.Duration{900 * time.Millisecond, 100 * time.Millisecond, 0, time.Hour, 400 * time.Millisecond} {
				seeks <- seekRequest{at: at, gen: gen + 1}

				var f frame
				for f = read(); f.gen != gen+1; f = read() {
				}

				if at == time.Hour && !loop {
					if f.img != nil {
						t.Fatalf("%s: seek past the end gave a frame at %v", name, f.at)
					}

					continue
				}

				if f.img == nil {
					if at < time.Hour {
						t.Fatalf("%s loop %v: seek to %v gave the end", name, loop, at)
					}

					continue
				}

				if at < time.Hour && (f.at < at || f.at > at+100*time.Millisecond) {
					t.Fatalf("%s loop %v: seek to %v landed at %v", name, loop, at, f.at)
				}
			}

			close(quit)

			for range out.ch {
			}
		}
	}
}

func planeBytes(p *picture) []byte {
	var out []byte

	put := func(p8 []uint8, p16 []uint16, stride, x0, y0, w, h int) {
		for y := y0; y < y0+h; y++ {
			if p16 == nil {
				out = append(out, p8[y*stride+x0:][:w]...)

				continue
			}

			for _, v := range p16[y*stride+x0:][:w] {
				out = append(out, byte(v), byte(v>>8))
			}
		}
	}

	put(p.y, p.y16, p.strideY, p.cropX, p.cropY, p.cropW, p.cropH)

	if p.widthC != 0 {
		sx, sy := p.width/p.widthC, p.height/p.heightC
		x0, y0 := p.cropX/sx, p.cropY/sy
		w, h := (p.cropW+sx-1)/sx, (p.cropH+sy-1)/sy

		put(p.cb, p.cb16, p.strideC, x0, y0, w, h)
		put(p.cr, p.cr16, p.strideC, x0, y0, w, h)
	}

	return out
}

func psnr(a, b []byte) float64 {
	var se float64
	for i := range a {
		d := float64(a[i]) - float64(b[i])
		se += d * d
	}
	if se == 0 {
		return 99
	}

	return 10 * math.Log10(255*255*float64(len(a))/se)
}

func TestPlanesAgainstFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}

	for _, c := range []struct {
		name, format string
		psnr         float64
	}{
		{"mpeg4_short.avi", "yuv420p", 0},
		{"mpeg4_short.mp4", "yuv420p", 0},
		{"mpeg4_short.mkv", "yuv420p", 0},
		{"h263_short.3gp", "yuv420p", 45},
		{"mpeg1_short.mpg", "yuv420p", 45},
		{"av1_short.webm", "yuv420p", 0},
		{"av1_short.ivf", "yuv420p", 0},
		{"av1_10.mkv", "yuv420p10le", 0},
		{"av1_10.ivf", "yuv420p10le", 0},
		{"av1_short.mp4", "yuv420p", 0},
		{"hevc_short.mp4", "yuv420p", 0},
		{"hevc_short.mkv", "yuv420p", 0},
		{"hevc_10.mp4", "yuv420p10le", 0},
		{"hevc_10.mkv", "yuv420p10le", 0},
		{"hevc_short.h265", "yuv420p", 0},
		{"avc_short.flv", "yuv420p", 0},
		{"hevc_short.flv", "yuv420p", 0},
		{"av1_short.flv", "yuv420p", 0},
		{"vp9_short.flv", "yuv420p", 0},
		{"vp8_short.webm", "yuv420p", 0},
		{"vp8_short.ivf", "yuv420p", 0},
	} {
		path := filepath.Join("testdata", c.name)

		want, err := exec.Command("ffmpeg", "-v", "error", "-flags", "+bitexact", "-i", path, "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", c.format, "-").Output()
		if err != nil {
			t.Fatal(err)
		}

		src, err := open(path, options{threads: 2, matrix: "auto"})
		if err != nil {
			t.Fatal(err)
		}

		var got []byte
		var frame int
		var last time.Duration
		var times []time.Duration

		for {
			pic, at, err := src.next()
			if err == io.EOF {
				break
			}

			if err != nil {
				t.Fatal(err)
			}

			if frame > 0 && at <= last {
				t.Errorf("%s: frame %d at %v after %v", c.name, frame, at, last)
			}

			last = at
			frame++
			times = append(times, at)
			got = append(got, planeBytes(pic)...)
		}

		if c.psnr > 0 && len(got) == len(want) {
			if db := psnr(got, want); db < c.psnr {
				t.Fatalf("%s: %.1f dB from ffmpeg's, want %.0f", c.name, db, c.psnr)
			}
		} else if len(got) == 0 || !bytes.Equal(got, want) {
			t.Fatalf("%s: %d bytes differ from ffmpeg's %d", c.name, len(got), len(want))
		}

		size := len(want) / frame

		target := min(3*time.Second, times[len(times)/2])
		if err := src.seek(target); err != nil {
			t.Fatal(err)
		}

		pic, at, err := src.next()
		if err != nil {
			t.Fatal(err)
		}

		i := slices.Index(times, at)
		if i < 0 || at < target || c.psnr == 0 && !bytes.Equal(planeBytes(pic), want[i*size:][:size]) || c.psnr > 0 && psnr(planeBytes(pic), want[i*size:][:size]) < c.psnr {
			t.Errorf("%s: seek to %v gave %v", c.name, target, at)
		}

		src.close()
	}
}

func TestRawHEVCSniff(t *testing.T) {
	for _, c := range []struct {
		path string
		hevc bool
	}{
		{"testdata/hevc_short.h265", true},
		{"testdata/b_pyramid.264", false},
	} {
		f, err := os.Open(c.path)
		if err != nil {
			t.Fatal(err)
		}

		if got := rawHEVC("-", bufio.NewReader(f)); got != c.hevc {
			t.Errorf("%s: sniffed HEVC %v", c.path, got)
		}

		f.Close()
	}
}

func TestHardwareAgainstSoftware(t *testing.T) {
	if os.Getenv("HWDEC_TEST") == "" {
		t.Skip("set HWDEC_TEST")
	}

	files, err := filepath.Glob(filepath.Join("testdata", "*"))
	if err != nil {
		t.Fatal(err)
	}

	if dir := os.Getenv("HWDEC_CLIPS"); dir != "" {
		more, err := filepath.Glob(filepath.Join(dir, "*.*"))
		if err != nil {
			t.Fatal(err)
		}

		files = append(files, more...)
	}

	n := 0

	for _, name := range files {
		soft, err := open(name, options{threads: 2, fps: 25, quiet: true})
		if err != nil {
			continue
		}

		hard, err := open(name, options{threads: 2, fps: 25, quiet: true, hwdec: true})
		if err != nil {
			t.Fatal(err)
		}

		if fellBack(hard) != nil {
			n++

			compareSources(t, name, soft, hard)
		}

		soft.close()
		hard.close()
	}

	t.Logf("%d clips in hardware", n)

	if n == 0 {
		t.Error("no clip was decoded in hardware")
	}
}

func fellBack(s source) *bool {
	switch s := s.(type) {
	case *hwSource:
		return &s.failed
	case *accelSource:
		return &s.failed
	}

	return nil
}

func compareSources(t *testing.T, name string, soft, hard source) {
	t.Helper()

	total := soft.duration()

	started := false

	for _, at := range []time.Duration{0, total / 2, total / 4, 0, total - total/8} {
		if at > 0 || started {
			if err := soft.seek(at); err != nil {
				t.Fatal(err)
			}

			if err := hard.seek(at); err != nil {
				t.Fatal(err)
			}
		}

		started = true

		for i := 0; ; i++ {
			p, pt, perr := soft.next()
			q, qt, qerr := hard.next()

			if *fellBack(hard) {
				t.Errorf("%s from %v: fell back at picture %d", name, at, i)

				return
			}

			if perr != nil || qerr != nil {
				if !errors.Is(perr, io.EOF) || !errors.Is(qerr, io.EOF) {
					t.Errorf("%s from %v: picture %d: software %v, hardware %v", name, at, i, perr, qerr)
				}

				break
			}

			a, b := toFrame(nil, p, "auto"), toFrame(nil, q, "auto")
			p.free()
			q.free()

			if pt != qt {
				t.Errorf("%s from %v: picture %d at %v, software %v", name, at, i, qt, pt)

				return
			}

			if a.Rect != b.Rect || a.Matrix != b.Matrix || a.FullRange != b.FullRange || a.Width != b.Width || a.Height != b.Height ||
				!bytes.Equal(a.Y, b.Y) || !bytes.Equal(a.Cb, b.Cb) || !bytes.Equal(a.Cr, b.Cr) {
				t.Errorf("%s from %v: picture %d differs", name, at, i)

				return
			}
		}
	}
}

type fakeHW struct {
	src    source
	left   int
	sent   int
	taken  int
	closed bool
}

type fakeSurface struct{ img hwdec.Image }

func (s *fakeSurface) Size() (int, int) { return s.img.Width, s.img.Height }

func (s *fakeSurface) Map(dst *hwdec.Image) error {
	*dst = s.img

	return nil
}

func (s *fakeSurface) Release() {}

func (f *fakeHW) Send([]byte, time.Duration) error {
	if f.sent-f.taken >= 20 {
		return hwdec.ErrAgain
	}

	f.sent++

	return nil
}

func (f *fakeHW) Receive() (hwdec.Surface, time.Duration, error) {
	if f.left == 0 {
		return nil, 0, hwdec.ErrDevice
	}

	f.left--
	f.taken++

	p, pts, err := f.src.next()
	if err != nil {
		return nil, 0, err
	}
	defer p.free()

	m := hwdec.Image{
		Width: p.width, Height: p.height, Depth: 8, Layout: 420, StrideY: p.strideY, StrideC: p.strideC,
		Y: bytes.Clone(p.y), Cb: bytes.Clone(p.cb), Cr: bytes.Clone(p.cr),
	}

	return &fakeSurface{img: m}, pts, nil
}

func (f *fakeHW) Flush() error { return nil }

func (f *fakeHW) Reset() error { return nil }

func (f *fakeHW) Close() error {
	f.closed = true

	return nil
}

func TestHardwareFallback(t *testing.T) {
	name := filepath.Join("testdata", "seek_open.mp4")

	load := func() *videoSource {
		s, err := open(name, options{threads: 1, quiet: true})
		if err != nil {
			t.Fatal(err)
		}

		return s.(*videoSource)
	}

	type shown struct {
		pts time.Duration
		y   []byte
	}

	all := func(s source) []shown {
		var out []shown

		for {
			p, pts, err := s.next()
			if errors.Is(err, io.EOF) {
				return out
			}

			if err != nil {
				t.Fatal(err)
			}

			out = append(out, shown{pts, toFrame(nil, p, "auto").Y})
			p.free()
		}
	}

	ref := load()
	want := all(ref)
	ref.close()

	for left := range len(want) + 1 {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}

		st, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}

		file, err := mp4.Open(f, st.Size())
		if err != nil {
			t.Fatal(err)
		}

		var track avc.Samples

		for _, tr := range file.Tracks {
			if tr.Handler == "vide" {
				track = tr
			}
		}

		fake := &fakeHW{src: load(), left: left}
		s := &hwSource{f: f, t: track, soft: load(), d: fake}

		if err := s.seek(0); err != nil {
			t.Fatal(err)
		}

		got := all(s)

		if len(got) != len(want) {
			t.Fatalf("failing after %d: %d pictures, want %d", left, len(got), len(want))
		}

		for i := range got {
			if got[i].pts != want[i].pts || !bytes.Equal(got[i].y, want[i].y) {
				t.Fatalf("failing after %d: picture %d at %v, want %v", left, i, got[i].pts, want[i].pts)
			}
		}

		if !fake.closed {
			t.Fatalf("failing after %d: decoder left open", left)
		}

		fake.src.close()
		s.close()
		f.Close()
	}
}

type fakeSlices struct {
	src    source
	left   int
	once   bool
	hit    bool
	bad    int
	live   int
	closed bool
}

type fakeSliceSurface struct {
	f        *fakeSlices
	released bool
}

func (s *fakeSliceSurface) Size() (int, int) { return 0, 0 }

func (s *fakeSliceSurface) Map(dst *hwdec.Image) error {
	if err := s.f.step(); err != nil {
		return err
	}

	if s.f.bad--; s.f.bad == 0 {
		_, _, _ = s.f.src.next()

		return hwdec.ErrCorrupt
	}

	p, _, err := s.f.src.next()
	if err != nil {
		return err
	}
	defer p.free()

	*dst = hwdec.Image{
		Width: p.width, Height: p.height, Depth: 8, Layout: 420, StrideY: p.strideY, StrideC: p.strideC,
		Y: bytes.Clone(p.y), Cb: bytes.Clone(p.cb), Cr: bytes.Clone(p.cr),
	}

	return nil
}

func (s *fakeSliceSurface) Release() {
	if !s.released {
		s.released = true
		s.f.live--
	}
}

func (f *fakeSlices) step() error {
	if f.left == 0 || f.left < 0 && !f.once {
		f.left--
		f.hit = true

		return hwdec.ErrDevice
	}

	f.left--

	return nil
}

func (f *fakeSlices) NewSurface() (hwdec.Surface, error) {
	if err := f.step(); err != nil {
		return nil, err
	}

	f.live++

	return &fakeSliceSurface{f: f}, nil
}

func (f *fakeSlices) BeginH264(*hwdec.H264Picture) error { return f.step() }

func (f *fakeSlices) SliceH264(*hwdec.H264Slice) error { return f.step() }

func (f *fakeSlices) BeginHEVC(*hwdec.HEVCPicture) error { return f.step() }

func (f *fakeSlices) SliceHEVC(*hwdec.HEVCSlice) error { return f.step() }

func (f *fakeSlices) End() error { return f.step() }

func (f *fakeSlices) Reset() error { return nil }

func (f *fakeSlices) DecodeVP9(*hwdec.VP9Picture) error { return hwdec.ErrUnsupported }

func (f *fakeSlices) DecodeAV1(*hwdec.AV1Picture) error { return hwdec.ErrUnsupported }

func (f *fakeSlices) Close() error {
	f.closed = true

	return nil
}

func TestAcceleratorFallback(t *testing.T) {
	for _, name := range []string{"seek_open.mp4", "hevc_short.mp4"} {
		t.Run(name, func(t *testing.T) { acceleratorFallback(t, filepath.Join("testdata", name)) })
	}
}

func acceleratorFallback(t *testing.T, name string) {

	saved := newSliceDecoder

	t.Cleanup(func() { newSliceDecoder = saved })

	load := func(hw bool) source {
		s, err := open(name, options{threads: 1, quiet: true, hwdec: hw})
		if err != nil {
			t.Fatal(err)
		}

		return s
	}

	type shown struct {
		pts time.Duration
		y   []byte
	}

	all := func(s source) (out []shown) {
		for {
			p, pts, err := s.next()
			if errors.Is(err, io.EOF) {
				return out
			}

			if err != nil {
				t.Fatal(err)
			}

			out = append(out, shown{pts, toFrame(nil, p, "auto").Y})
			p.free()
		}
	}

	newSliceDecoder = func(hwdec.Config) (hwdec.SliceDecoder, error) { return nil, hwdec.ErrUnsupported }

	ref := load(false)
	want := all(ref)
	ref.close()

	count := &fakeSlices{left: -1, once: true}

	newSliceDecoder = func(hwdec.Config) (hwdec.SliceDecoder, error) { return count, nil }

	count.src = load(false)
	all(load(true))
	count.src.close()

	calls := -1 - count.left

	for n := 0; ; n++ {
		left := n / 2
		if left > 40 && left < calls-40 && left%7 != 0 {
			continue
		}

		fake := &fakeSlices{left: left, once: n%2 == 1}

		newSliceDecoder = func(hwdec.Config) (hwdec.SliceDecoder, error) { return fake, nil }

		fake.src = load(false)

		s, ok := load(true).(*accelSource)
		if !ok {
			t.Fatal("not accelerated")
		}

		got := all(s)

		if len(got) != len(want) {
			t.Fatalf("failing after %d: %d pictures, want %d", left, len(got), len(want))
		}

		for i := range got {
			if got[i].pts != want[i].pts || !bytes.Equal(got[i].y, want[i].y) {
				t.Fatalf("failing after %d: picture %d at %v, want %v", left, i, got[i].pts, want[i].pts)
			}
		}

		failed := s.failed
		s.close()
		fake.src.close()

		if !fake.closed || fake.live != 0 {
			t.Fatalf("failing after %d: closed %v, %d surfaces live", left, fake.closed, fake.live)
		}

		if failed != fake.hit {
			t.Fatalf("failing after %d, once %v: hardware failed %v, fell back %v", left, fake.once, fake.hit, failed)
		}

		if !failed {
			if left < len(want) {
				t.Fatalf("no failure with %d calls", left)
			}

			return
		}
	}
}

func TestAcceleratorCorrupt(t *testing.T) {
	saved := newSliceDecoder

	t.Cleanup(func() { newSliceDecoder = saved })

	name := filepath.Join("testdata", "seek_open.mp4")

	for _, bad := range []int{1, 3, maxCorrupt + 5} {
		fake := &fakeSlices{left: -1, once: true, bad: bad}

		newSliceDecoder = func(hwdec.Config) (hwdec.SliceDecoder, error) { return fake, nil }

		src, err := open(name, options{threads: 1, quiet: true})
		if err != nil {
			t.Fatal(err)
		}

		fake.src = src

		s, err := open(name, options{threads: 1, quiet: true, hwdec: true})
		if err != nil {
			t.Fatal(err)
		}

		h, ok := s.(*accelSource)
		if !ok {
			t.Fatal("not accelerated")
		}

		n := 0

		for {
			p, _, err := h.next()
			if errors.Is(err, io.EOF) {
				break
			}

			if err != nil {
				t.Fatal(err)
			}

			p.free()
			n++
		}

		if h.failed {
			t.Errorf("corrupt picture %d: fell back to software", bad)
		}

		if n == 0 {
			t.Errorf("corrupt picture %d: no pictures", bad)
		}

		s.close()
		src.close()
	}
}
