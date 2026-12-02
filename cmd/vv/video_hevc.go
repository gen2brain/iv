package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gen2brain/h265/hevc"
)

type hevcSource struct {
	f     *os.File
	v     *hevc.Video
	total time.Duration
	shown *hevc.Picture
}

func (s *hevcSource) duration() time.Duration { return s.total }

func (s *hevcSource) release() {
	if s.shown != nil {
		s.shown.Release()
		s.shown = nil
	}
}

func (s *hevcSource) next() (*picture, time.Duration, error) {
	s.release()

	p, at, err := s.v.Next()
	if err != nil {
		return nil, 0, err
	}

	s.shown = p

	return hevcPicture(p), at, nil
}

func (s *hevcSource) seek(at time.Duration) error {
	s.release()

	return s.v.Seek(at)
}

func (s *hevcSource) close() {
	s.release()
	s.f.Close()
}

func hevcPicture(p *hevc.Picture) *picture {
	return &picture{
		width: p.Width, height: p.Height,
		cropX: p.CropX, cropY: p.CropY, cropW: p.CropW, cropH: p.CropH,
		chroma: p.ChromaFormat, depth: p.BitDepth, depthC: p.BitDepthC,
		color: colorInfo{
			primaries: uint8(p.ColorPrimaries), transfer: uint8(p.ColorTransfer),
			matrix: uint8(p.ColorMatrix), fullRange: p.FullRange,
		},
		y: p.Y, cb: p.Cb, cr: p.Cr, y16: p.Y16, cb16: p.Cb16, cr16: p.Cr16,
		strideY: p.StrideY, strideC: p.StrideC, widthC: p.WidthC, heightC: p.HeightC,
		sarW: p.SARWidth, sarH: p.SARHeight,
	}
}

func newHEVCSource(f *os.File, t hevc.Samples, total time.Duration, o options) (source, bool, error) {
	v, err := hevc.NewVideo(t)
	if err != nil {
		return nil, true, err
	}

	v.Decoder.Threads(threadsFor(o.threads))
	v.Decoder.FrameThreads(frameThreads(o.threads))

	soft := &hevcSource{f: f, v: v, total: total}

	if o.hwdec {
		s, err := newAccelHEVC(t, total, soft, o.direct)
		if err == nil {
			return s, true, nil
		}

		if !o.quiet {
			fmt.Fprintf(os.Stderr, "%v, decoding in software\n", err)
		}
	}

	return soft, true, nil
}

func rawHEVC(path string, br *bufio.Reader) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".h265", ".hevc", ".265":
		return true
	case ".h264", ".264", ".avc", ".jsv":
		return false
	}

	b, _ := br.Peek(256)

	for i := 0; i+4 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			t := b[i+3] >> 1 & 0x3f

			return b[i+3]&0x81 == 0 && b[i+4] == 1 && (t >= 32 && t <= 35 || t == 39)
		}
	}

	return false
}

type hevcRawSource struct {
	d     hevc.Decoder
	f     *os.File
	br    *bufio.Reader
	r     *hevc.NALReader
	out   []*hevc.Picture
	shown *hevc.Picture
	n     int
	tick  time.Duration
	timed bool
	done  bool
	from  time.Duration
}

func (s *hevcRawSource) release() {
	if s.shown != nil {
		s.shown.Release()
		s.shown = nil
	}
}

func (s *hevcRawSource) seek(at time.Duration) error {
	if _, err := s.f.Seek(0, io.SeekStart); err != nil {
		return err
	}

	s.release()

	for _, p := range s.out {
		p.Release()
	}

	s.d.Reset()
	s.br.Reset(s.f)
	s.r = hevc.NewNALReader(s.br)
	s.out, s.n, s.done, s.from = nil, 0, false, at

	return nil
}

func (s *hevcRawSource) next() (*picture, time.Duration, error) {
	s.release()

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

			if err != nil && !errors.Is(err, hevc.ErrInvalid) {
				return nil, 0, err
			}

			if err != nil {
				fmt.Fprintf(os.Stderr, "\n%v\n", err)

				continue
			}

			pics, err := s.d.DecodeNAL(nal)

			if errors.Is(err, hevc.ErrUnsupported) {
				return nil, 0, err
			}

			if err != nil {
				fmt.Fprintf(os.Stderr, "\n%v\n", err)
			}

			s.out = pics
		}

		p := s.out[0]
		s.out = s.out[1:]

		if !s.timed && p.FrameDuration > 0 {
			s.tick, s.timed = p.FrameDuration, true
		}

		pts := time.Duration(s.n) * s.tick
		s.n++

		if pts >= s.from {
			s.shown = p

			return hevcPicture(p), pts, nil
		}

		p.Release()
	}
}

func (s *hevcRawSource) close() {
	s.release()
	s.f.Close()
}

func (s *hevcRawSource) duration() time.Duration { return 0 }
