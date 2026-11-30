package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func audioPCM(t *testing.T, path string, from time.Duration) ([]float32, int, int) {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	st, _ := f.Stat()

	track, codec, err := containerAudio(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}

	if track == nil {
		t.Fatal("no audio track")
	}

	rate, ch := codec.format()

	key := 0
	for i := range track.Len() {
		if at, _ := track.SampleTime(i); at <= from-100*time.Millisecond {
			key = i
		}
	}

	r := &audioReader{track: track, codec: codec, rate: rate, ch: ch, pos: key, from: from}

	var out []float32

	buf := make([]float32, 4096*ch)
	for n := r.read(buf); n > 0; n = r.read(buf) {
		out = append(out, buf[:n]...)
	}

	return out, rate, ch
}

func ffmpegPCM(t *testing.T, path string, ch int) []float32 {
	t.Helper()

	b, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-af", "aresample=first_pts=0", "-f", "f32le", "-ac", fmt.Sprint(ch), "-").Output()
	if err != nil {
		t.Fatal(err)
	}

	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}

	return out
}

func alignSNR(ref, got []float32, ch, n int) (lag int, snr float64) {
	best := math.Inf(-1)

	for l := -64; l <= 64; l++ {
		var sig, noise float64

		for i := range n {
			j := i + l
			if j < 0 || (j+1)*ch > len(got) || (i+1)*ch > len(ref) {
				continue
			}

			for c := range ch {
				r, g := float64(ref[i*ch+c]), float64(got[j*ch+c])
				sig += r * r
				noise += (g - r) * (g - r)
			}
		}

		s := 10 * math.Log10(sig/max(noise, 1e-20))
		if s > best {
			best, lag = s, l
		}
	}

	return lag, best
}

func TestAudioAgainstFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}

	for _, c := range []struct {
		name      string
		snr, seek float64
	}{
		{"audio_aac.mp4", 120, 120},
		{"audio_aac.mkv", 120, 120},
		{"audio_opus.webm", 60, 35},
		{"audio_vorbis.webm", 60, 60},
		{"audio_mp3.mkv", 110, 110},
		{"audio_mp3.mp4", 110, 110},
		{"audio_flac.mkv", 90, 90},
		{"audio_flac.mp4", 90, 90},
		{"mpeg4_short.avi", 110, 60},
		{"audio_pcm.avi", 120, 120},
		{"mpeg1_short.mpg", 70, 70},
		{"audio_aac.flv", 120, 120},
		{"audio_mp3.flv", 110, 110},
		{"audio_flac.flv", 90, 90},
		{"audio_opus.flv", 60, 35},
		{"audio_pcm.flv", 120, 120},
	} {
		path := filepath.Join("testdata", c.name)

		got, rate, ch := audioPCM(t, path, 0)
		ref := ffmpegPCM(t, path, ch)

		tol := rate / 1000

		lag, snr := alignSNR(ref, got, ch, len(ref)/ch-rate/10)
		if snr < c.snr || lag < -tol || lag > tol {
			t.Errorf("%s from 0: lag %d, %.1f dB", c.name, lag, snr)
		}

		from := 1500 * time.Millisecond
		seek, _, _ := audioPCM(t, path, from)
		start := int(from * time.Duration(rate) / time.Second)

		lag, snr = alignSNR(ref[start*ch:], seek, ch, rate)
		if snr < c.seek || lag < -tol || lag > tol {
			t.Errorf("%s from %v: lag %d, %.1f dB", c.name, from, lag, snr)
		}

		t.Logf("%s: %d Hz %d ch, %d samples (ffmpeg %d)", c.name, rate, ch, len(got)/ch, len(ref)/ch)
	}
}
