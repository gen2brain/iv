package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/gen2brain/demux/avi"
	"github.com/gen2brain/demux/flv"
	"github.com/gen2brain/demux/mkv"
	"github.com/gen2brain/demux/mp4"
	"github.com/gen2brain/demux/ps"
)

func leadingBytes(t track, n int) []byte {
	var out []byte

	for i := 0; i < t.Len() && len(out) < n; i++ {
		data, _, err := t.SampleData(i, nil)
		if err != nil {
			break
		}

		out = append(out, data...)
	}

	return out
}

func firstPacket(t track) []byte {
	if t.Len() == 0 {
		return nil
	}

	data, _, err := t.SampleData(0, nil)
	if err != nil {
		return nil
	}

	return data
}

func mp4Audio(file *mp4.File) (track, audioCodec, error) {
	for _, t := range file.Tracks {
		if t.Handler != "soun" || len(t.Entries) == 0 || t.Len() == 0 {
			continue
		}

		e := &t.Entries[0]

		switch {
		case e.Codec == "mp4a" && e.ConfigType == "esds":
			ot, asc := esdsInfo(e.Config)
			switch ot {
			case 0x40, 0x66, 0x67, 0x68:
				c, err := newAAC(asc, firstPacket(t))

				return t, c, err
			case 0x69, 0x6b:
				c, err := newMP3(firstPacket(t))

				return t, c, err
			}
		case e.Codec == ".mp3":
			c, err := newMP3(firstPacket(t))

			return t, c, err
		case e.Codec == "Opus" && e.ConfigType == "dOps":
			c, err := newOpus(dOpsHead(e.Config))

			return t, c, err
		case e.Codec == "fLaC" && e.ConfigType == "dfLa":
			c, err := newFLAC(dfLaHeader(e.Config))

			return t, c, err
		}

		return nil, nil, fmt.Errorf("audio %s not supported", e.Codec)
	}

	return nil, nil, nil
}

func mkvAudio(file *mkv.File) (track, audioCodec, error) {
	for _, t := range file.Tracks {
		if t.Type != 2 || t.Len() == 0 {
			continue
		}

		var (
			c   audioCodec
			err error
		)

		switch t.Codec {
		case "A_AAC":
			c, err = newAAC(t.CodecPrivate, firstPacket(t))
		case "A_OPUS":
			c, err = newOpus(t.CodecPrivate)
		case "A_VORBIS":
			c, err = newVorbis(t.CodecPrivate)
		case "A_MPEG/L3":
			c, err = newMP3(firstPacket(t))
		case "A_FLAC":
			c, err = newFLAC(t.CodecPrivate)
		default:
			return nil, nil, fmt.Errorf("audio %s not supported", t.Codec)
		}

		return t, c, err
	}

	return nil, nil, nil
}

func flvAudio(file *flv.File) (track, audioCodec, error) {
	t := file.Audio()
	if t.Len() == 0 {
		return nil, nil, nil
	}

	var config []byte
	if len(t.Configs) > 0 {
		config = t.Configs[0]
	}

	var (
		c   audioCodec
		err error
	)

	switch {
	case t.CodecID == flv.SoundAAC || t.FourCC == "mp4a":
		c, err = newAAC(config, firstPacket(t))
	case t.CodecID == flv.SoundMP3 || t.CodecID == flv.SoundMP38k || t.FourCC == ".mp3":
		c, err = newMP3(firstPacket(t))
	case t.FourCC == "Opus":
		if len(config) < 12 {
			return nil, nil, errors.New("FLV Opus without an ID header")
		}

		c, err = newOpus(config)
	case t.FourCC == "fLaC":
		if len(config) != 34 {
			return nil, nil, errors.New("FLV FLAC without a stream info block")
		}

		c, err = newFLAC(append([]byte{'f', 'L', 'a', 'C', 0x80, 0, 0, 34}, config...))
	case t.CodecID == flv.SoundPCM || t.CodecID == flv.SoundPCMLE:
		c, err = newPCM(&avi.WaveFormat{Tag: 1, Channels: t.Channels, SampleRate: t.SampleRate, BitsPerSample: t.SampleBits})
	case t.FourCC != "":
		return nil, nil, fmt.Errorf("FLV audio %s not supported", t.FourCC)
	default:
		return nil, nil, fmt.Errorf("FLV audio format %d not supported", t.CodecID)
	}

	return t, c, err
}

func aviAudio(file *avi.File) (track, audioCodec, error) {
	s := file.Audio()
	if s == nil || s.Audio == nil || s.Len() == 0 {
		return nil, nil, nil
	}

	var (
		c   audioCodec
		err error
	)

	switch w := s.Audio; w.Tag {
	case 0x55, 0x50:
		c, err = newMP2Stream(leadingBytes(s, 1<<16))
	case 0x01:
		c, err = newPCM(w)
	case 0xff, 0x706d:
		c, err = newAAC(w.Extra, firstPacket(s))
	default:
		return nil, nil, fmt.Errorf("audio format %#x not supported", w.Tag)
	}

	return s, c, err
}

func psAudio(file *ps.File) (track, audioCodec, error) {
	t := file.Audio()
	if t.Len() == 0 {
		return nil, nil, nil
	}

	first, _, err := t.SampleData(0, nil)
	if err != nil {
		return nil, nil, err
	}

	c, err := newMP2Stream(first)
	if err != nil {
		return nil, nil, err
	}

	return t, c, nil
}

func containerAudio(f *os.File, size int64) (track, audioCodec, error) {
	if file, err := mp4.Open(f, size); err == nil {
		return mp4Audio(file)
	}

	if file, err := flv.Open(f, size); err == nil {
		return flvAudio(file)
	}

	if file, err := mkv.Open(f, size); err == nil {
		return mkvAudio(file)
	}

	if file, err := avi.Open(f, size); err == nil {
		return aviAudio(file)
	}

	if file, err := ps.Open(f, size); err == nil {
		return psAudio(file)
	}

	return nil, nil, nil
}
