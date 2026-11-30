package audio

import (
	"errors"
	"math"
	"time"

	"github.com/gen2brain/alsa"
)

type alsaSink struct {
	pcm    *alsa.PCM
	rate   int
	ch     int
	format alsa.PcmFormat
	conv   *converter
	i16    []int16
	i32    []int32
}

func alsaDevice() (uint, uint, error) {
	cards, err := alsa.EnumerateCards()
	if err != nil {
		return 0, 0, err
	}

	for _, c := range cards {
		for _, d := range c.Devices {
			if d.IsPlayback {
				return uint(c.ID), uint(d.ID), nil
			}
		}
	}

	return 0, 0, errors.New("no playback device")
}

func openALSA(rate, ch int, latency time.Duration) (Sink, error) {
	card, dev, err := alsaDevice()
	if err != nil {
		return nil, err
	}

	params, err := alsa.PcmParamsGet(card, dev, alsa.PCM_OUT)
	if err != nil {
		return nil, err
	}

	format := alsa.SNDRV_PCM_FORMAT_INVALID
	for _, f := range []alsa.PcmFormat{alsa.SNDRV_PCM_FORMAT_FLOAT_LE, alsa.SNDRV_PCM_FORMAT_S32_LE, alsa.SNDRV_PCM_FORMAT_S24_LE, alsa.SNDRV_PCM_FORMAT_S16_LE} {
		if params.FormatIsSupported(f) {
			format = f

			break
		}
	}

	if format == alsa.SNDRV_PCM_FORMAT_INVALID {
		return nil, errors.New("no supported sample format")
	}

	devCh := ch
	if lo, err := params.Min(alsa.SNDRV_PCM_HW_PARAM_CHANNELS); err == nil && uint32(devCh) < lo {
		devCh = int(lo)
	}
	if hi, err := params.Max(alsa.SNDRV_PCM_HW_PARAM_CHANNELS); err == nil && uint32(devCh) > hi {
		devCh = int(hi)
	}

	period := max(uint32(rate)*uint32(latency/time.Millisecond)/4000, 64)

	pcm, err := alsa.PcmOpen(card, dev, alsa.PCM_OUT, &alsa.Config{
		Channels:    uint32(devCh),
		Rate:        uint32(rate),
		Format:      format,
		PeriodSize:  period,
		PeriodCount: 4,
	})
	if err != nil {
		return nil, err
	}

	cfg := pcm.Config()
	s := &alsaSink{pcm: pcm, rate: int(cfg.Rate), ch: int(cfg.Channels), format: cfg.Format}
	s.conv = newConverter(rate, ch, s.rate, s.ch)

	return s, nil
}

func (s *alsaSink) Write(f []float32) error {
	out := s.conv.process(f)
	if len(out) == 0 {
		return nil
	}

	var err error

	switch s.format {
	case alsa.SNDRV_PCM_FORMAT_FLOAT_LE:
		_, err = s.pcm.Write(out)
	case alsa.SNDRV_PCM_FORMAT_S16_LE:
		s.i16 = s.i16[:0]
		for _, v := range out {
			s.i16 = append(s.i16, int16(math.Round(clamp(v)*32767)))
		}

		_, err = s.pcm.Write(s.i16)
	default:
		scale := 2147483647.0
		if s.format == alsa.SNDRV_PCM_FORMAT_S24_LE {
			scale = 8388607
		}

		s.i32 = s.i32[:0]
		for _, v := range out {
			s.i32 = append(s.i32, int32(math.Round(clamp(v)*scale)))
		}

		_, err = s.pcm.Write(s.i32)
	}

	return err
}

func (s *alsaSink) Flush() error {
	s.conv.reset()

	return s.pcm.Stop()
}

func (s *alsaSink) Delay() time.Duration {
	n, err := s.pcm.Delay()
	if err != nil || n < 0 {
		n = 0
	}

	return frames(n, s.rate) + s.conv.delay()
}

func (s *alsaSink) Close() error {
	return s.pcm.Close()
}
