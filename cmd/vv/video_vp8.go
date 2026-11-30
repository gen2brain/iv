package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gen2brain/vpx/vp8"
)

type vp8Source struct {
	f       *os.File
	track   track
	v       *vp8.Video
	threads int
	pos     int
	buf     []byte
	from    time.Duration
	total   time.Duration
	times   []time.Duration
	pending []*vp8.Frame
	shown   *vp8.Frame
	flushed bool
}

func (s *vp8Source) duration() time.Duration { return s.total }

func (s *vp8Source) drop() {
	if s.shown != nil {
		s.shown.Release()
		s.shown = nil
	}

	for _, f := range s.pending {
		f.Release()
	}

	s.pending = s.pending[:0]

	if s.v != nil {
		list, _ := s.v.Flush()
		for _, f := range list {
			f.Release()
		}
	}
}

func (s *vp8Source) seek(at time.Duration) error {
	key := 0

	for i := range s.track.Len() {
		if t, k := s.track.SampleTime(i); k && t <= at {
			key = i
		}
	}

	s.drop()

	s.v = &vp8.Video{Threads: threadsFor(s.threads)}
	s.pos, s.from, s.flushed = key, at, false
	s.times = s.times[:0]

	return nil
}

func (s *vp8Source) close() {
	s.drop()
	s.f.Close()
}

func (s *vp8Source) next() (*picture, time.Duration, error) {
	if s.shown != nil {
		s.shown.Release()
		s.shown = nil
	}

	for {
		for len(s.pending) == 0 {
			if s.pos == s.track.Len() {
				if s.flushed {
					return nil, 0, io.EOF
				}

				list, err := s.v.Flush()
				if err != nil {
					fmt.Fprintf(os.Stderr, "\n%v\n", err)
				}

				s.pending = append(s.pending, list...)
				s.flushed = true

				continue
			}

			data, _, err := s.track.SampleData(s.pos, s.buf)
			if err != nil {
				return nil, 0, err
			}

			s.buf = data

			at, _ := s.track.SampleTime(s.pos)
			s.times = append(s.times, at)
			s.pos++

			list, err := s.v.Decode(data)
			if err != nil {
				fmt.Fprintf(os.Stderr, "\n%v\n", err)
			}

			s.pending = append(s.pending, list...)
		}

		f := s.pending[0]
		s.pending = s.pending[1:]

		at := s.times[f.Seq]
		if at < s.from {
			f.Release()

			continue
		}

		s.shown = f

		return vp8Picture(&f.Picture), at, nil
	}
}

func vp8Picture(p *vp8.Picture) *picture {
	cw, ch := (p.Width+1)/2, (p.Height+1)/2

	return &picture{
		width: 2 * cw, height: 2 * ch, cropW: p.Width, cropH: p.Height,
		chroma: 1, depth: 8, depthC: 8,
		color: colorInfo{primaries: 5, transfer: 6, matrix: 5},
		y:     p.Y, cb: p.U, cr: p.V,
		strideY: p.YStride, strideC: p.UVStride, widthC: cw, heightC: ch,
	}
}
