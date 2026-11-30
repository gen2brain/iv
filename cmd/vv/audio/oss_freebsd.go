package audio

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/gen2brain/oss"
)

var backends = []backend{{"oss", openOSS}}

type ossSink struct {
	a    *oss.Audio
	rate int
	ch   int
	conv *converter
	buf  []byte
}

func openOSS(rate, ch int, latency time.Duration) (Sink, error) {
	a, err := oss.OpenAudio()
	if err != nil {
		return nil, err
	}

	s := &ossSink{a: a}

	if err := s.setup(rate, ch, latency); err != nil {
		a.Close()

		return nil, err
	}

	s.conv = newConverter(rate, ch, s.rate, s.ch)

	return s, nil
}

func (s *ossSink) setup(rate, ch int, latency time.Duration) error {
	frag := 4
	for 1<<(frag+1) <= rate*ch*2*int(latency/time.Millisecond)/4000 {
		frag++
	}

	if err := s.a.SetBufferSize(4, frag); err != nil {
		return err
	}

	if _, err := s.a.Format(oss.AfmtS16Le); err != nil {
		return err
	}

	var err error

	if s.ch, err = s.a.Channels(ch); err != nil {
		return err
	}

	s.rate, err = s.a.Samplerate(rate)

	return err
}

func (s *ossSink) Write(f []float32) error {
	out := s.conv.process(f)

	s.buf = s.buf[:0]
	for _, v := range out {
		s.buf = binary.LittleEndian.AppendUint16(s.buf, uint16(int16(math.Round(clamp(v)*32767))))
	}

	for b := s.buf; len(b) > 0; {
		n, err := s.a.Write(b)
		if err != nil {
			return err
		}

		b = b[n:]
	}

	return nil
}

func (s *ossSink) Flush() error {
	s.conv.reset()

	return s.a.Reset()
}

func (s *ossSink) Delay() time.Duration {
	n, err := s.a.Delay()
	if err != nil || n < 0 {
		n = 0
	}

	return frames(n/(2*s.ch), s.rate) + s.conv.delay()
}

func (s *ossSink) Close() error {
	return s.a.Close()
}
