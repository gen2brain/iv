package audio

import (
	"time"
	"unsafe"

	"github.com/gen2brain/coreaudio"
)

var backends = []backend{{"coreaudio", openCoreAudio}}

type coreAudioSink struct {
	s *coreaudio.Stream
}

func openCoreAudio(rate, ch int, latency time.Duration) (Sink, error) {
	s, err := coreaudio.OpenPlayback("", coreaudio.Config{Rate: rate, Channels: ch, Format: coreaudio.F32, Buffer: latency})
	if err != nil {
		return nil, err
	}

	return &coreAudioSink{s: s}, nil
}

func (s *coreAudioSink) Write(f []float32) error {
	if len(f) == 0 {
		return nil
	}

	_, err := s.s.Write(unsafe.Slice((*byte)(unsafe.Pointer(&f[0])), 4*len(f)))

	return err
}

func (s *coreAudioSink) Flush() error {
	return s.s.Stop()
}

func (s *coreAudioSink) Delay() time.Duration {
	d, err := s.s.Latency()
	if err != nil {
		return 0
	}

	return d
}

func (s *coreAudioSink) Close() error {
	return s.s.Close()
}
