package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/gen2brain/h264/avc"
)

type videoSource struct {
	f     *os.File
	v     *avc.Video
	total time.Duration
}

func (s *videoSource) next() (*picture, time.Duration, error) {
	p, pts, err := s.v.Next()
	if p == nil {
		return nil, pts, err
	}

	return avcPicture(p), pts, err
}

func (s *videoSource) seek(at time.Duration) error { return s.v.Seek(at) }

func (s *videoSource) close() { s.f.Close() }

func (s *videoSource) duration() time.Duration { return s.total }

func avcFourCC(cc string) bool {
	switch strings.ToUpper(cc) {
	case "H264", "X264", "AVC1", "DAVC", "VSSH":
		return true
	}

	return false
}

func avcSource(f *os.File, t avc.Samples, total time.Duration, o options) (source, bool, error) {
	v, err := avc.NewVideo(t)
	if err != nil {
		return nil, true, err
	}

	v.Decoder.Threads = threadsFor(o.threads)
	soft := &videoSource{f: f, v: v, total: total}

	if o.hwdec {
		if s, err := newAccelAVC(t, total, soft, o.direct); err == nil {
			return s, true, nil
		}

		s, err := newHWSource(f, t, total, soft)
		if err == nil {
			return s, true, nil
		}

		if !o.quiet {
			fmt.Fprintf(os.Stderr, "%v, decoding in software\n", err)
		}
	}

	return soft, true, nil
}

type rawSource struct {
	d     avc.Decoder
	f     *os.File
	br    *bufio.Reader
	r     *avc.NALReader
	out   []*avc.Picture
	n     int
	tick  time.Duration
	timed bool
	done  bool
	from  time.Duration
}

func (s *rawSource) seek(at time.Duration) error {
	if _, err := s.f.Seek(0, io.SeekStart); err != nil {
		return err
	}

	for _, p := range s.out {
		p.Release()
	}

	s.d.Reset()
	s.br.Reset(s.f)
	s.r = avc.NewNALReader(s.br)
	s.out, s.n, s.done, s.from = nil, 0, false, at

	return nil
}

func (s *rawSource) next() (*picture, time.Duration, error) {
	for {
		for len(s.out) == 0 {
			if s.done {
				return nil, 0, io.EOF
			}

			nal, err := s.r.Next()
			if err == io.EOF {
				s.out = s.d.Flush()
				s.done = true

				continue
			}

			if err != nil && !errors.Is(err, avc.ErrInvalid) {
				return nil, 0, err
			}

			if err != nil {
				fmt.Fprintf(os.Stderr, "\n%v\n", err)

				continue
			}

			if nal.Type == avc.NALSPS && !s.timed {
				if sps, err := avc.ParseSPS(nal.RBSP); err == nil && sps.FrameDuration() > 0 {
					s.tick, s.timed = sps.FrameDuration(), true
				}
			}

			pics, err := s.d.DecodeNAL(nal)

			if errors.Is(err, avc.ErrUnsupported) {
				return nil, 0, err
			}

			if err != nil {
				fmt.Fprintf(os.Stderr, "\n%v\n", err)
			}

			s.out = pics
		}

		p := s.out[0]
		s.out = s.out[1:]

		pts := time.Duration(s.n) * s.tick
		s.n++

		if pts >= s.from {
			return avcPicture(p), pts, nil
		}

		p.Release()
	}
}

func (s *rawSource) close() { s.f.Close() }

func (s *rawSource) duration() time.Duration { return 0 }
