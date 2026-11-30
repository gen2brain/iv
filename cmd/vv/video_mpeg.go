package main

import (
	"errors"
	"io"
	"os"
	"time"

	"github.com/gen2brain/demux/ps"
	"github.com/gen2brain/mpeg"
)

type mpegSource struct {
	f      *os.File
	m      *mpeg.MPEG
	total  time.Duration
	offset time.Duration
	held   *mpeg.Frame
}

func newMPEGSource(f *os.File, file *ps.File) (source, bool, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, true, err
	}

	m, err := mpeg.New(f)
	if err != nil {
		return nil, true, err
	}

	if m.NumVideoStreams() == 0 {
		return nil, true, errors.New("no MPEG-1 video stream")
	}

	m.SetAudioEnabled(false)

	s := &mpegSource{f: f, m: m}

	if v := file.Video(); v.Len() > 0 {
		s.offset, _ = v.SampleTime(0)
	}

	s.total = m.Duration() + s.offset

	return s, true, nil
}

func (s *mpegSource) duration() time.Duration { return s.total }

func (s *mpegSource) close() { s.f.Close() }

func (s *mpegSource) seek(at time.Duration) error {
	s.held = s.m.SeekFrame(max(0, at-s.offset), true)

	return nil
}

func (s *mpegSource) next() (*picture, time.Duration, error) {
	fr := s.held
	s.held = nil

	if fr == nil {
		fr = s.m.DecodeVideo()
	}

	if fr == nil {
		return nil, 0, io.EOF
	}

	return &picture{
		width: fr.Y.Width, height: fr.Y.Height, cropW: fr.Width, cropH: fr.Height,
		chroma: 1, depth: 8, depthC: 8,
		color: colorInfo{primaries: 5, transfer: 6, matrix: 5},
		y:     fr.Y.Data, cb: fr.Cb.Data, cr: fr.Cr.Data,
		strideY: fr.Y.Width, strideC: fr.Cb.Width, widthC: fr.Cb.Width, heightC: fr.Cb.Height,
	}, s.offset + time.Duration(fr.Time*float64(time.Second)), nil
}
