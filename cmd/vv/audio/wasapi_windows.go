package audio

import (
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/gen2brain/wasapi"
)

var backends = []backend{{"wasapi", openWASAPI}}

type wasapiSink struct {
	s       *wasapi.Stream
	rate    int
	ch      int
	written atomic.Int64
}

func openWASAPI(rate, ch int, latency time.Duration) (Sink, error) {
	s, err := wasapi.OpenPlayback("", wasapi.Config{Rate: rate, Channels: ch, Format: wasapi.F32, Buffer: latency})
	if err != nil {
		return nil, err
	}

	return &wasapiSink{s: s, rate: rate, ch: ch}, nil
}

func (s *wasapiSink) Write(f []float32) error {
	if len(f) == 0 {
		return nil
	}

	n, err := s.s.Write(unsafe.Slice((*byte)(unsafe.Pointer(&f[0])), 4*len(f)))
	s.written.Add(int64(n / (4 * s.ch)))

	return err
}

func (s *wasapiSink) Flush() error {
	err := s.s.Stop()
	s.written.Store(0)

	return err
}

func (s *wasapiSink) Delay() time.Duration {
	p, err := s.s.Position()
	if err != nil {
		return 0
	}

	return frames(max(int(s.written.Load()-int64(p)), 0), s.rate)
}

func (s *wasapiSink) Close() error {
	return s.s.Close()
}
