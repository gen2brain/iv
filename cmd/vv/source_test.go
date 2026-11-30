package main

import (
	"bufio"
	"bytes"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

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
