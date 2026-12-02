package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/gen2brain/h264/avc"
	"github.com/gen2brain/hwdec"
)

type hwPicture struct {
	pts time.Duration
	sps *avc.SPS
}

type hwSource struct {
	f     *os.File
	t     avc.Samples
	d     hwdec.FrameDecoder
	soft  *videoSource
	total time.Duration

	pos     int
	length  int
	config  []byte
	sets    []byte
	sps     *avc.SPS
	buf     []byte
	unit    []byte
	held    bool
	flushed bool
	sent    []hwPicture
	last    time.Duration
	shown   bool
	from    time.Duration
	img     hwdec.Image
	failed  bool
}

func hwSupported(s *avc.SPS) bool {
	return s != nil && s.ChromaFormatIDC == 1 && s.BitDepthLumaMinus8 == 0 && s.BitDepthChromaMinus8 == 0 && s.FrameMbsOnly
}

func newHWSource(f *os.File, t avc.Samples, total time.Duration, soft *videoSource) (*hwSource, error) {
	s := &hwSource{f: f, t: t, soft: soft, total: total}

	if err := s.load(0); err != nil {
		return nil, err
	}

	s.held = false
	s.pos = 0

	if !hwSupported(s.sps) {
		return nil, hwdec.ErrUnsupported
	}

	d, err := hwdec.NewFrameDecoder(hwdec.Config{Codec: hwdec.H264, Width: int(s.sps.PicWidthInMbs()) * 16, Height: int(s.sps.FrameHeightInMbs()) * 16})
	if err != nil {
		return nil, err
	}

	s.d = d

	return s, s.seek(0)
}

var startCode = []byte{0, 0, 0, 1}

func (s *hwSource) load(i int) error {
	data, config, err := s.t.SampleData(i, s.buf)
	if err != nil {
		return err
	}

	s.buf = data
	s.unit = s.unit[:0]

	_, key := s.t.SampleTime(i)

	if s.config == nil || !bytes.Equal(config, s.config) {
		s.config = append([]byte{}, config...)
		s.sets, s.length = s.sets[:0], 0

		if c, err := avc.ParseConfig(config); err == nil {
			for _, set := range slices.Concat(c.SPS, c.PPS) {
				s.sets = append(append(s.sets, startCode...), set...)
				s.parameters(set)
			}

			s.length = c.LengthSize
		} else {
			s.sets = append(s.sets, config...)

			for _, nal := range avc.SplitAnnexB(config) {
				s.setSPS(nal)
			}
		}

		key = true
	}

	if key {
		s.unit = append(s.unit, s.sets...)
	}

	if s.length == 0 {
		for _, nal := range avc.SplitAnnexB(data) {
			s.setSPS(nal)
		}

		s.unit = append(s.unit, data...)
		s.held = true

		return nil
	}

	for b := data; len(b) > 0; {
		if len(b) < s.length {
			return errors.New("sample ends inside a NAL unit length")
		}

		var size [8]byte

		copy(size[8-s.length:], b[:s.length])
		b = b[s.length:]

		n := binary.BigEndian.Uint64(size[:])
		if n > uint64(len(b)) {
			return errors.New("NAL unit is larger than its sample")
		}

		s.parameters(b[:n])
		s.unit = append(append(s.unit, startCode...), b[:n]...)
		b = b[n:]
	}

	s.held = true

	return nil
}

func (s *hwSource) parameters(b []byte) {
	if len(b) == 0 || avc.NALType(b[0]&0x1f) != avc.NALSPS {
		return
	}

	if nal, ok := avc.ParseNAL(b); ok {
		s.setSPS(nal)
	}
}

func (s *hwSource) setSPS(nal avc.NALUnit) {
	if nal.Type != avc.NALSPS {
		return
	}

	if sps, err := avc.ParseSPS(nal.RBSP); err == nil {
		s.sps = sps
	}
}

func (s *hwSource) feed() error {
	for !s.flushed {
		if !s.held {
			if s.pos == s.t.Len() {
				s.flushed = true

				return s.d.Flush()
			}

			if err := s.load(s.pos); err != nil {
				return err
			}

			s.pos++

			if len(s.buf) == 0 {
				s.held = false

				continue
			}

			if !hwSupported(s.sps) {
				return hwdec.ErrUnsupported
			}
		}

		at, _ := s.t.SampleTime(s.pos - 1)

		err := s.d.Send(s.unit, at)
		if errors.Is(err, hwdec.ErrAgain) {
			return nil
		}

		if err != nil {
			return err
		}

		s.sent = append(s.sent, hwPicture{pts: at, sps: s.sps})
		s.held = false
	}

	return nil
}

func (s *hwSource) taken(pts time.Duration) *avc.SPS {
	i := slices.IndexFunc(s.sent, func(p hwPicture) bool { return p.pts == pts })
	if i < 0 {
		return s.sps
	}

	sps := s.sent[i].sps
	s.sent = slices.DeleteFunc(s.sent, func(p hwPicture) bool { return p.pts <= pts })

	return sps
}

func (s *hwSource) receive() (*picture, time.Duration, error) {
	for {
		if err := s.feed(); err != nil {
			return nil, 0, err
		}

		surface, pts, err := s.d.Receive()
		if errors.Is(err, hwdec.ErrAgain) {
			continue
		}

		if err != nil {
			return nil, 0, err
		}

		sps := s.taken(pts)

		if pts < s.from {
			surface.Release()

			continue
		}

		err = surface.Map(&s.img)
		surface.Release()

		if err != nil {
			return nil, 0, err
		}

		p, err := hwFrame(&s.img, sps)

		return p, pts, err
	}
}

func hwFrame(m *hwdec.Image, sps *avc.SPS) (*picture, error) {
	p := &picture{
		width: m.Width, height: m.Height, cropW: sps.Width(), cropH: sps.Height(),
		chroma: 1, depth: 8, depthC: 8,
		color: colorInfo{
			fullRange: sps.Color().FullRange, primaries: sps.Color().Primaries,
			transfer: sps.Color().Transfer, matrix: sps.Color().Matrix,
		},
		y: m.Y, cb: m.Cb, cr: m.Cr, strideY: m.StrideY, strideC: m.StrideC,
		widthC: (m.Width + 1) / 2, heightC: (m.Height + 1) / 2,
	}

	p.sarW, p.sarH = sps.SAR()

	if m.Width != p.cropW || m.Height != p.cropH {
		p.cropX, p.cropY = int(sps.CropLeft)*2, int(sps.CropTop)*2
	}

	if p.cropX+p.cropW > m.Width || p.cropY+p.cropH > m.Height {
		return nil, hwdec.ErrCorrupt
	}

	return p, nil
}

func (s *hwSource) next() (*picture, time.Duration, error) {
	if s.failed {
		return s.soft.next()
	}

	p, pts, err := s.receive()
	if err == nil {
		s.last, s.shown = pts, true

		return p, pts, nil
	}

	if errors.Is(err, io.EOF) {
		return nil, 0, io.EOF
	}

	fmt.Fprintf(os.Stderr, "\n%v, decoding in software\n", err)

	return s.fallBack()
}

func (s *hwSource) fallBack() (*picture, time.Duration, error) {
	s.failed = true
	s.d.Close()

	at := s.from
	if s.shown {
		at = s.last + 1
	}

	if err := s.soft.seek(at); err != nil {
		return nil, 0, err
	}

	return s.soft.next()
}

func (s *hwSource) seek(at time.Duration) error {
	if s.failed {
		return s.soft.seek(at)
	}

	key, first := -1, -1

	for i := range s.t.Len() {
		t, k := s.t.SampleTime(i)
		if !k {
			continue
		}

		if first < 0 {
			first = i
		}

		if t <= at {
			key = i
		}
	}

	if key < 0 {
		key = max(first, 0)
	}

	s.pos, s.held, s.flushed, s.shown, s.from, s.config = key, false, false, false, at, nil
	s.sent = s.sent[:0]

	if err := s.d.Reset(); err != nil {
		s.failed = true
		s.d.Close()

		return s.soft.seek(at)
	}

	return nil
}

func (s *hwSource) duration() time.Duration { return s.total }

func (s *hwSource) close() {
	s.d.Close()
	s.soft.close()
}
