package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/gen2brain/demux/avi"
)

type pcmTrack struct{ pkts int }

func (p pcmTrack) Len() int { return p.pkts }

func (p pcmTrack) SampleTime(i int) (time.Duration, bool) {
	return time.Duration(i) * 10 * time.Millisecond, true
}

func (p pcmTrack) SampleData(i int, buf []byte) ([]byte, []byte, error) {
	return make([]byte, 160), nil, nil
}

type clockSink struct {
	rate   int
	frames atomic.Int64
	writes atomic.Int64
}

func (s *clockSink) Write(f []float32) error {
	s.writes.Add(1)
	s.frames.Add(int64(len(f)))
	time.Sleep(time.Duration(len(f)) * time.Second / time.Duration(s.rate))

	return nil
}

func (s *clockSink) Flush() error { return nil }

func (s *clockSink) Delay() time.Duration { return 0 }

func (s *clockSink) Close() error { return nil }

func TestAudioPauseSeek(t *testing.T) {
	codec, err := newPCM(&avi.WaveFormat{Tag: 1, Channels: 1, SampleRate: 8000, BitsPerSample: 16})
	if err != nil {
		t.Fatal(err)
	}

	sink := &clockSink{rate: 8000}
	a := &audioPlayer{track: pcmTrack{300}, codec: codec, rate: 8000, ch: 1, out: sink}
	defer a.close()

	near := func(what string, got, want time.Duration) {
		t.Helper()

		if got < want-60*time.Millisecond || got > want+60*time.Millisecond {
			t.Errorf("%s: %v, want about %v", what, got, want)
		}
	}

	a.start(0, true)
	time.Sleep(200 * time.Millisecond)

	pos, ok := a.position()
	if !ok {
		t.Fatal("no position while playing")
	}
	near("playing", pos, 200*time.Millisecond)

	a.pause(true)
	near("paused at", a.resume, 200*time.Millisecond)

	if _, ok := a.position(); ok {
		t.Error("position while paused")
	}

	w := sink.writes.Load()
	time.Sleep(100 * time.Millisecond)
	if sink.writes.Load() != w {
		t.Error("writes continue while paused")
	}

	resume := a.resume
	a.pause(false)
	time.Sleep(100 * time.Millisecond)

	pos, _ = a.position()
	near("resumed", pos, resume+100*time.Millisecond)

	a.pause(true)
	a.start(2*time.Second, false)

	w = sink.writes.Load()
	time.Sleep(60 * time.Millisecond)
	if sink.writes.Load() != w {
		t.Error("seek while paused starts output")
	}

	a.pause(false)
	time.Sleep(100 * time.Millisecond)

	pos, _ = a.position()
	near("after seek", pos, 2100*time.Millisecond)
}
