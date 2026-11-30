package audio

import (
	"context"
	"encoding/binary"
	"math"
	"time"

	"github.com/gen2brain/pulse"
)

var backends = []backend{{"pulse", openPulse}, {"alsa", openALSA}}

type pulseSink struct {
	c   *pulse.Client
	p   *pulse.Playback
	buf []byte
}

func openPulse(rate, ch int, latency time.Duration) (Sink, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	c, err := pulse.Connect(ctx, pulse.Options{Name: "vv"})
	if err != nil {
		return nil, err
	}

	p, err := c.NewPlayback(ctx, pulse.PlaybackOptions{
		Spec:    pulse.SampleSpec{Format: pulse.FormatF32LE, Channels: ch, Rate: rate},
		Name:    "vv",
		Latency: latency,
	})
	if err != nil {
		c.Close()

		return nil, err
	}

	return &pulseSink{c: c, p: p}, nil
}

func (s *pulseSink) Write(f []float32) error {
	s.buf = s.buf[:0]
	for _, v := range f {
		s.buf = binary.LittleEndian.AppendUint32(s.buf, math.Float32bits(v))
	}

	_, err := s.p.Write(s.buf)

	return err
}

func (s *pulseSink) Flush() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	return s.p.Flush(ctx)
}

func (s *pulseSink) Delay() time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	t, err := s.p.Timing(ctx)
	if err != nil {
		return 0
	}

	return t.Latency
}

func (s *pulseSink) Close() error {
	err := s.p.Close()
	s.c.Close()

	return err
}
