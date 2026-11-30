package main

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/gen2brain/iv/cmd/vv/audio"
)

func openAudio(path string, loop bool) (*audioPlayer, *os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}

	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()

		return nil, nil, err
	}

	track, codec, err := containerAudio(f, st.Size())
	if err != nil {
		f.Close()

		return nil, nil, err
	}

	if track == nil {
		f.Close()

		return nil, nil, nil
	}

	a, err := newAudio(track, codec, loop)
	if err != nil {
		f.Close()

		return nil, nil, err
	}

	return a, f, nil
}

const audioBuffer = 60 * time.Millisecond

type audioReader struct {
	track   track
	codec   audioCodec
	rate    int
	ch      int
	loop    bool
	pos     int
	from    time.Duration
	offset  time.Duration
	end     time.Duration
	buf     []byte
	pend    []float32
	tail    bool
	started bool

	delivered atomic.Int64
	base      time.Duration
	done      atomic.Bool
}

func (r *audioReader) fill() bool {
	for len(r.pend) == 0 {
		if r.pos >= r.track.Len() {
			if !r.tail {
				r.tail = true

				if s, start := r.codec.flush(); len(s) > 0 {
					r.push(s, start)

					continue
				}
			}

			if !r.loop || r.end <= 0 {
				return false
			}

			r.offset += r.end
			r.pos, r.tail = 0, false
			r.codec.reset()

			continue
		}

		data, _, err := r.track.SampleData(r.pos, r.buf)
		if err != nil {
			return false
		}

		r.buf = data

		pts, _ := r.track.SampleTime(r.pos)
		r.pos++

		s, start, err := r.codec.decode(data, pts)
		if err != nil && len(s) == 0 {
			continue
		}

		r.push(s, start)
	}

	return true
}

func (r *audioReader) push(s []float32, start time.Duration) {
	frames := len(s) / r.ch
	if frames == 0 {
		return
	}

	r.end = max(r.end, start+time.Duration(frames)*time.Second/time.Duration(r.rate))
	r.pend = r.pend[:0]

	t := r.offset + start
	if !r.started && t > r.from {
		gap := int((t - r.from) * time.Duration(r.rate) / time.Second)
		r.pend = append(r.pend, make([]float32, gap*r.ch)...)
	}

	r.started = true

	if t < r.from {
		skip := int((r.from - t) * time.Duration(r.rate) / time.Second)
		if skip >= frames {
			return
		}

		s = s[skip*r.ch:]
	}

	r.pend = append(r.pend, s...)
}

func (r *audioReader) read(p []float32) int {
	n := 0

	for n+r.ch <= len(p) {
		if len(r.pend) == 0 && !r.fill() {
			break
		}

		k := min(len(r.pend), (len(p)-n)/r.ch*r.ch)
		n += copy(p[n:], r.pend[:k])
		r.pend = r.pend[k:]
	}

	return n
}

type audioPlayer struct {
	track  track
	codec  audioCodec
	rate   int
	ch     int
	loop   bool
	out    audio.Sink
	driver string
	reader *audioReader
	resume time.Duration
	stop   chan struct{}
	done   chan struct{}
	err    atomic.Pointer[error]
}

func newAudio(track track, codec audioCodec, loop bool) (*audioPlayer, error) {
	rate, ch := codec.format()
	if rate <= 0 || ch < 1 || ch > 2 {
		return nil, fmt.Errorf("audio %d Hz %d channels", rate, ch)
	}

	out, driver, err := audio.Open(rate, ch, audioBuffer)
	if err != nil {
		return nil, err
	}

	return &audioPlayer{track: track, codec: codec, rate: rate, ch: ch, loop: loop, out: out, driver: driver}, nil
}

func (a *audioPlayer) halt() {
	if a.stop == nil {
		return
	}

	close(a.stop)
	<-a.done
	a.stop, a.done = nil, nil

	if err := a.out.Flush(); err != nil {
		a.fail(err)
	}
}

func (a *audioPlayer) fail(err error) {
	if a.err.CompareAndSwap(nil, &err) {
		fmt.Fprintf(os.Stderr, "sound: %v\n", err)
	}
}

func (a *audioPlayer) run(r *audioReader, stop, done chan struct{}) {
	defer close(done)

	buf := make([]float32, a.rate/50*a.ch)

	for {
		select {
		case <-stop:
			return
		default:
		}

		n := r.read(buf)
		if n == 0 {
			r.done.Store(true)

			return
		}

		if err := a.out.Write(buf[:n]); err != nil {
			a.fail(err)
			r.done.Store(true)

			return
		}

		r.delivered.Add(int64(n / a.ch))
	}
}

func (a *audioPlayer) start(at time.Duration, play bool) {
	a.halt()

	key := 0
	for i := range a.track.Len() {
		if t, _ := a.track.SampleTime(i); t <= at-100*time.Millisecond {
			key = i
		} else {
			break
		}
	}

	a.codec.reset()
	a.reader = &audioReader{track: a.track, codec: a.codec, rate: a.rate, ch: a.ch, loop: a.loop, pos: key, from: at, base: at}
	a.resume = at

	if play {
		a.stop, a.done = make(chan struct{}), make(chan struct{})
		go a.run(a.reader, a.stop, a.done)
	}
}

func (a *audioPlayer) pause(p bool) {
	if a.reader == nil {
		return
	}

	if !p {
		if a.stop == nil {
			a.start(a.resume, true)
		}

		return
	}

	if a.stop == nil {
		return
	}

	t, ok := a.position()
	if !ok {
		t = a.reader.base + time.Duration(a.reader.delivered.Load())*time.Second/time.Duration(a.rate)
	}

	a.halt()
	a.resume = t
}

func (a *audioPlayer) position() (time.Duration, bool) {
	r := a.reader
	if r == nil || a.stop == nil || r.done.Load() {
		return 0, false
	}

	frames := r.delivered.Load()
	if frames <= 0 {
		return 0, false
	}

	t := r.base + time.Duration(frames)*time.Second/time.Duration(a.rate) - a.out.Delay()

	return t, true
}

func (a *audioPlayer) end() (time.Duration, bool) {
	r := a.reader
	if r == nil || !r.done.Load() {
		return 0, false
	}

	return r.base + time.Duration(r.delivered.Load())*time.Second/time.Duration(a.rate), true
}

func (a *audioPlayer) close() {
	a.halt()
	a.out.Close()
}
