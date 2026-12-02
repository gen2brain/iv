package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gen2brain/vpx/vp9"
)

type vp9Source struct {
	f       *os.File
	track   track
	d       *vp9.Decoder
	threads int
	pos     int
	buf     []byte
	from    time.Duration
	total   time.Duration
	shown   *vp9.Picture
	failed  func() error
}

func (s *vp9Source) duration() time.Duration { return s.total }

func (s *vp9Source) release() {
	if s.shown != nil {
		s.shown.Release()
		s.shown = nil
	}
}

func (s *vp9Source) seek(at time.Duration) error {
	key := 0

	for i := range s.track.Len() {
		if t, k := s.track.SampleTime(i); k && t <= at {
			key = i
		}
	}

	s.release()

	if s.d == nil {
		s.d = &vp9.Decoder{Threads: threadsFor(s.threads)}
	}

	s.d.Flush()
	s.pos, s.from = key, at

	return nil
}

func (s *vp9Source) close() {
	s.release()
	s.d.Flush()
	s.f.Close()
}

func newVP9Source(f *os.File, t track, total time.Duration, o options) (source, bool, error) {
	soft := &vp9Source{f: f, track: t, threads: o.threads, total: total}
	if err := soft.seek(0); err != nil {
		return nil, true, err
	}

	if o.hwdec {
		s, err := newAccelVP9(f, t, total, soft, o.direct)
		if err == nil {
			return s, true, nil
		}

		if !o.quiet {
			fmt.Fprintf(os.Stderr, "%v, decoding in software\n", err)
		}
	}

	return soft, true, nil
}

func (s *vp9Source) next() (*picture, time.Duration, error) {
	s.release()

	p, at, err := s.nextPicture()
	if p == nil {
		return nil, at, err
	}

	s.shown = p

	return vp9Picture(p), at, nil
}

func (s *vp9Source) nextPicture() (*vp9.Picture, time.Duration, error) {
	for s.pos < s.track.Len() {
		data, _, err := s.track.SampleData(s.pos, s.buf)
		if err != nil {
			return nil, 0, err
		}

		s.buf = data
		at, _ := s.track.SampleTime(s.pos)
		s.pos++

		if err := s.d.Send(data); err != nil {
			if s.failed != nil {
				if ferr := s.failed(); ferr != nil {
					return nil, at, ferr
				}
			}

			fmt.Fprintf(os.Stderr, "\n%v\n", err)

			continue
		}

		p, _ := s.d.Receive()
		if p == nil {
			continue
		}

		if at < s.from {
			p.Release()

			continue
		}

		return p, at, nil
	}

	return nil, 0, io.EOF
}

var vp9Colors = [8]colorInfo{
	vp9.ColorSpaceUnknown:  {primaries: 2, transfer: 2, matrix: 2},
	vp9.ColorSpaceBT601:    {primaries: 6, transfer: 6, matrix: 6},
	vp9.ColorSpaceBT709:    {primaries: 1, transfer: 1, matrix: 1},
	vp9.ColorSpaceSMPTE170: {primaries: 6, transfer: 6, matrix: 6},
	vp9.ColorSpaceSMPTE240: {primaries: 7, transfer: 7, matrix: 7},
	vp9.ColorSpaceBT2020:   {primaries: 9, transfer: 14, matrix: 9},
	vp9.ColorSpaceReserved: {primaries: 2, transfer: 2, matrix: 2},
	vp9.ColorSpaceSRGB:     {primaries: 1, transfer: 13, matrix: 0},
}

func vp9Picture(p *vp9.Picture) *picture {
	cw, ch := (p.Width+1)/2, (p.Height+1)/2
	w, h := 2*cw, 2*ch
	format := 1

	switch p.Layout {
	case 422:
		h, ch, format = p.Height, p.Height, 2
	case 440:
		w, cw, format = p.Width, p.Width, 3
	case 444:
		w, h, cw, ch, format = p.Width, p.Height, p.Width, p.Height, 3
	}

	c := vp9Colors[p.ColorSpace&7]
	c.fullRange = p.FullRange

	q := &picture{
		width: w, height: h, cropW: p.Width, cropH: p.Height,
		chroma: format, depth: p.BitDepth, depthC: p.BitDepth, color: c,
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
