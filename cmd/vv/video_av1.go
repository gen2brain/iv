package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gen2brain/gav1d/av1"
)

type av1Source struct {
	f       *os.File
	track   track
	d       *av1.Decoder
	threads int
	pos     int
	buf     []byte
	config  []byte
	from    time.Duration
	total   time.Duration
	times   []time.Duration
	base    int
	queued  int
	shown   *av1.Picture
	failed  func() error
}

func newAV1Source(f *os.File, t track, total time.Duration, o options) (source, bool, error) {
	soft := &av1Source{f: f, track: t, threads: o.threads, total: total}
	if err := soft.seek(0); err != nil {
		return nil, true, err
	}

	if o.hwdec {
		s, err := newAccelAV1(f, t, total, soft, o.direct)
		if err == nil {
			return s, true, nil
		}

		if !o.quiet {
			fmt.Fprintf(os.Stderr, "%v, decoding in software\n", err)
		}
	}

	return soft, true, nil
}

func (s *av1Source) duration() time.Duration { return s.total }

func (s *av1Source) depth() int {
	if s.d.FrameThreads > 0 {
		return s.d.FrameThreads
	}

	return 8
}

func (s *av1Source) release() {
	if s.shown != nil {
		s.shown.Release()
		s.shown = nil
	}
}

func (s *av1Source) seek(at time.Duration) error {
	key := 0

	for i := range s.track.Len() {
		if t, k := s.track.SampleTime(i); k && t <= at {
			key = i
		}
	}

	s.release()

	if s.d == nil {
		s.d = &av1.Decoder{Threads: threadsFor(s.threads), FrameThreads: threadsFor(s.threads)}
	}

	s.d.Flush()

	s.pos, s.from, s.queued = key, at, 0
	s.base += len(s.times)
	s.times = s.times[:0]
	s.config = nil

	return nil
}

func (s *av1Source) close() {
	s.release()
	s.d.Flush()
	s.f.Close()
}

func (s *av1Source) send() error {
	data, config, err := s.track.SampleData(s.pos, s.buf)
	if err != nil {
		return err
	}

	s.buf = data

	if len(s.times) == 0 && len(config) > 4 {
		s.config = append(append(s.config[:0], config[4:]...), data...)
		data = s.config
	}

	at, _ := s.track.SampleTime(s.pos)
	s.times = append(s.times, at)
	s.pos++
	s.queued++

	if err := s.d.Send(data); err != nil {
		if s.failed != nil {
			if ferr := s.failed(); ferr != nil {
				return ferr
			}
		}

		fmt.Fprintf(os.Stderr, "\n%v\n", err)
	}

	return nil
}

func (s *av1Source) next() (*picture, time.Duration, error) {
	s.release()

	p, at, err := s.nextPicture()
	if p == nil {
		return nil, at, err
	}

	s.shown = p

	return av1Picture(p), at, nil
}

func (s *av1Source) nextPicture() (*av1.Picture, time.Duration, error) {
	for {
		for s.pos < s.track.Len() && s.queued <= s.depth() {
			if err := s.send(); err != nil {
				return nil, 0, err
			}
		}

		p, err := s.d.Receive()
		if err != nil {
			fmt.Fprintf(os.Stderr, "\n%v\n", err)
		}

		if p == nil {
			if err != nil {
				s.queued--

				continue
			}

			if s.pos < s.track.Len() {
				s.queued = 0

				continue
			}

			return nil, 0, io.EOF
		}

		s.queued--

		i := p.Seq - s.base
		if i < 0 || i >= len(s.times) || s.times[i] < s.from {
			p.Release()

			continue
		}

		return p, s.times[i], nil
	}
}

func av1Picture(p *av1.Picture) *picture {
	cw, ch := (p.Width+1)/2, (p.Height+1)/2
	w, h := 2*cw, 2*ch
	format := 1

	switch p.Layout {
	case av1.LayoutI400:
		cw, ch, format = 0, 0, 0
	case av1.LayoutI422:
		h, ch, format = p.Height, p.Height, 2
	case av1.LayoutI444:
		w, h, cw, ch, format = p.Width, p.Height, p.Width, p.Height, 3
	}

	q := &picture{
		width: w, height: h, cropW: p.Width, cropH: p.Height,
		chroma: format, depth: p.BitDepth, depthC: p.BitDepth,
		color:   colorInfo{primaries: uint8(p.ColorPrimaries), transfer: uint8(p.Transfer), matrix: uint8(p.MatrixCoeffs), fullRange: p.FullRange},
		strideY: p.Stride[0], strideC: p.Stride[1], widthC: cw, heightC: ch,
	}

	if p.BitDepth == 8 {
		q.y, q.cb, q.cr = p.Data[0], p.Data[1], p.Data[2]

		return q
	}

	q.strideY, q.strideC = p.Stride[0]/2, p.Stride[1]/2
	q.y16, q.cb16, q.cr16 = samples16(p.Data[0]), samples16(p.Data[1]), samples16(p.Data[2])

	return q
}
