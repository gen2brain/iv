package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	xflac "github.com/faide/goxiph/flac"
	"github.com/gen2brain/aac"
	"github.com/gen2brain/demux/avi"
	"github.com/gen2brain/mp3"
	"github.com/gen2brain/vorbis"
	"github.com/thesyncim/gopus"
)

type audioCodec interface {
	decode(pkt []byte, pts time.Duration) ([]float32, time.Duration, error)
	flush() ([]float32, time.Duration)
	reset()
	format() (rate, channels int)
}

type packetCodec struct {
	rate, ch int
	dec      func(pkt []byte) ([]float32, error)
	clear    func()
}

func (c *packetCodec) decode(pkt []byte, pts time.Duration) ([]float32, time.Duration, error) {
	s, err := c.dec(pkt)

	return s, pts, err
}

func (c *packetCodec) reset() { c.clear() }

func (c *packetCodec) flush() ([]float32, time.Duration) { return nil, 0 }

func (c *packetCodec) format() (int, int) { return c.rate, c.ch }

func newAAC(asc, first []byte) (audioCodec, error) {
	cfg, err := aac.ParseConfig(asc)
	if err != nil {
		return nil, err
	}

	d, err := aac.NewDecoder(cfg)
	if err != nil {
		return nil, err
	}

	if len(first) > 0 {
		_, _ = d.Decode(nil, first)
		d.Reset()
	}

	c := d.Config()

	rate := c.SampleRate
	if c.SBR && c.ExtSampleRate > 0 {
		rate = c.ExtSampleRate
	}

	out := make([]float32, 0, 4096)

	return &packetCodec{
		rate: rate, ch: c.Channels,
		dec: func(pkt []byte) ([]float32, error) {
			var err error
			out, err = d.Decode(out[:0], pkt)

			return out, err
		},
		clear: d.Reset,
	}, nil
}

func newOpus(head []byte) (audioCodec, error) {
	if len(head) < 19 || string(head[:8]) != "OpusHead" {
		return nil, errors.New("bad OpusHead")
	}

	ch := int(head[9])
	if head[18] != 0 || ch < 1 || ch > 2 {
		return nil, fmt.Errorf("opus with %d channels", ch)
	}

	mk := func() (*gopus.Decoder, error) { return gopus.NewDecoder(gopus.DefaultDecoderConfig(48000, ch)) }

	d, err := mk()
	if err != nil {
		return nil, err
	}

	preskip := int(binary.LittleEndian.Uint16(head[10:]))

	return &opusCodec{ch: ch, preskip: preskip, skip: preskip, mk: mk, d: d, buf: make([]float32, 5760*ch)}, nil
}

type opusCodec struct {
	ch      int
	preskip int
	skip    int
	mk      func() (*gopus.Decoder, error)
	d       *gopus.Decoder
	buf     []float32
}

func (c *opusCodec) decode(pkt []byte, pts time.Duration) ([]float32, time.Duration, error) {
	n, err := c.d.Decode(pkt, c.buf)
	if err != nil {
		return nil, pts, err
	}

	s := c.buf[:n*c.ch]

	if c.skip > 0 {
		k := min(c.skip, n)
		c.skip -= k
		s = s[k*c.ch:]
		pts += time.Duration(k) * time.Second / 48000
	}

	return s, pts, nil
}

func (c *opusCodec) reset() {
	if d, err := c.mk(); err == nil {
		c.d = d
	}

	c.skip = c.preskip
}

func (c *opusCodec) flush() ([]float32, time.Duration) { return nil, 0 }

func (c *opusCodec) format() (int, int) { return 48000, c.ch }

func newVorbis(private []byte) (audioCodec, error) {
	h, err := vorbis.SplitHeaders(private)
	if err != nil {
		return nil, err
	}

	d, err := vorbis.NewDecoder(h[0], h[1], h[2])
	if err != nil {
		return nil, err
	}

	info := d.Info()
	if info.Channels > 2 {
		return nil, fmt.Errorf("vorbis with %d channels", info.Channels)
	}

	out := make([]float32, 0, 8192)

	return &packetCodec{
		rate: info.SampleRate, ch: info.Channels,
		dec: func(pkt []byte) ([]float32, error) {
			var err error
			out, err = d.Decode(out[:0], pkt)

			return out, err
		},
		clear: d.Reset,
	}, nil
}

type packetReader struct {
	head []byte
	next func() ([]byte, bool)
	cur  []byte
}

func (r *packetReader) Read(p []byte) (int, error) {
	for len(r.head) == 0 && len(r.cur) == 0 {
		pkt, ok := r.next()
		if !ok {
			return 0, io.EOF
		}

		r.cur = pkt
	}

	if len(r.head) > 0 {
		n := copy(p, r.head)
		r.head = r.head[n:]

		return n, nil
	}

	n := copy(p, r.cur)
	r.cur = r.cur[n:]

	return n, nil
}

type streamCodec struct {
	rate, ch int
	open     func(r io.Reader) (func([]float32) ([]float32, error), int, int, error)
	read     func([]float32) ([]float32, error)
	queue    [][]byte
	head     []byte
	opened   bool
	out      []float32
	at       time.Duration
	timed    bool
}

func (c *streamCodec) format() (int, int) { return c.rate, c.ch }

func (c *streamCodec) reset() { c.opened, c.queue, c.timed = false, nil, false }

func (c *streamCodec) flush() ([]float32, time.Duration) {
	if !c.opened {
		return nil, c.at
	}

	c.out = c.out[:0]
	at := c.at

	for {
		n := len(c.out)

		var err error

		c.out, err = c.read(c.out)
		if err != nil || len(c.out) == n {
			break
		}
	}

	c.at += time.Duration(len(c.out)/c.ch) * time.Second / time.Duration(c.rate)
	c.opened = false

	return c.out, at
}

func (c *streamCodec) decode(pkt []byte, pts time.Duration) ([]float32, time.Duration, error) {
	c.queue = append(c.queue, bytes.Clone(pkt))

	if !c.timed {
		c.at, c.timed = pts, true
	}

	if !c.opened {
		if len(c.queue) < 4 {
			return nil, c.at, nil
		}

		pr := &packetReader{head: c.head, next: func() ([]byte, bool) {
			if len(c.queue) == 0 {
				return nil, false
			}

			p := c.queue[0]
			c.queue = c.queue[1:]

			return p, true
		}}

		read, _, _, err := c.open(pr)
		if err != nil {
			return nil, c.at, err
		}

		c.read, c.opened = read, true
	}

	c.out = c.out[:0]
	at := c.at

	var err error

	for len(c.queue) > 2 && err == nil {
		c.out, err = c.read(c.out)
	}

	c.at += time.Duration(len(c.out)/c.ch) * time.Second / time.Duration(c.rate)

	return c.out, at, err
}

func newMP3(first []byte) (audioCodec, error) {
	h, err := mp3.ParseHeader(first)
	if err != nil {
		return nil, errors.New("no MP3 frame header")
	}

	d := mp3.NewDecoder()
	ch := h.Channels

	var out, frame []float32

	return &packetCodec{
		rate: h.SampleRate, ch: ch,
		dec: func(pkt []byte) ([]float32, error) {
			out = out[:0]

			var last error

			for len(pkt) > 0 {
				var (
					n   int
					err error
				)

				frame, n, err = d.Decode(frame[:0], pkt)
				if n == 0 {
					break
				}

				pkt = pkt[n:]

				if err != nil {
					last = err
					continue
				}

				out = appendChannels(out, frame, d.Header().Channels, ch)
			}

			if len(out) == 0 {
				return nil, last
			}

			return out, nil
		},
		clear: d.Reset,
	}, nil
}

func appendChannels(dst, src []float32, from, to int) []float32 {
	switch {
	case from == to:
		return append(dst, src...)
	case to == 2:
		for _, v := range src {
			dst = append(dst, v, v)
		}
	default:
		for i := 0; i+1 < len(src); i += 2 {
			dst = append(dst, (src[i]+src[i+1])/2)
		}
	}

	return dst
}

func newFLAC(header []byte) (audioCodec, error) {
	d, err := xflac.NewDecoder(&packetReader{head: header, next: func() ([]byte, bool) { return nil, false }})
	if err != nil {
		return nil, err
	}

	info := d.StreamInfo()

	ch := info.Channels
	if ch > 2 {
		return nil, fmt.Errorf("flac with %d channels", ch)
	}

	c := &streamCodec{head: header, rate: info.SampleRate, ch: ch}

	c.open = func(r io.Reader) (func([]float32) ([]float32, error), int, int, error) {
		d, err := xflac.NewDecoder(r)
		if err != nil {
			return nil, 0, 0, err
		}

		return func(out []float32) ([]float32, error) {
			b, err := d.Next()
			if err != nil {
				return out, err
			}

			scale := float32(int64(1) << (b.BitsPerSample - 1))

			for i := range b.Samples[0] {
				for c := range b.Samples {
					out = append(out, float32(b.Samples[c][i])/scale)
				}
			}

			return out, nil
		}, info.SampleRate, ch, nil
	}

	return c, nil
}

func esdsInfo(b []byte) (objectType byte, asc []byte) {
	if len(b) > 4 && b[0] != 0x03 {
		b = b[4:]
	}

	desc := func(b []byte) (tag byte, body, rest []byte) {
		if len(b) < 2 {
			return 0, nil, nil
		}

		tag, b = b[0], b[1:]
		n := 0

		for i := 0; i < 4 && len(b) > 0; i++ {
			v := b[0]
			b = b[1:]
			n = n<<7 | int(v&0x7f)

			if v < 0x80 {
				break
			}
		}

		if n > len(b) {
			n = len(b)
		}

		return tag, b[:n], b[n:]
	}

	tag, es, _ := desc(b)
	if tag != 0x03 || len(es) < 3 {
		return 0, nil
	}

	flags := es[2]
	es = es[3:]

	if flags&0x80 != 0 {
		es = es[min(2, len(es)):]
	}

	if flags&0x40 != 0 && len(es) > 0 {
		es = es[min(1+int(es[0]), len(es)):]
	}

	if flags&0x20 != 0 {
		es = es[min(2, len(es)):]
	}

	tag, dc, _ := desc(es)
	if tag != 0x04 || len(dc) < 13 {
		return 0, nil
	}

	objectType = dc[0]

	if tag, dsi, _ := desc(dc[13:]); tag == 0x05 {
		asc = dsi
	}

	return objectType, asc
}

func dOpsHead(b []byte) []byte {
	if len(b) < 11 {
		return nil
	}

	h := []byte("OpusHead")
	h = append(h, 1, b[1])
	h = binary.LittleEndian.AppendUint16(h, binary.BigEndian.Uint16(b[2:]))
	h = binary.LittleEndian.AppendUint32(h, binary.BigEndian.Uint32(b[4:]))
	h = binary.LittleEndian.AppendUint16(h, binary.BigEndian.Uint16(b[8:]))

	return append(h, b[10])
}

func dfLaHeader(b []byte) []byte {
	if len(b) < 4 {
		return nil
	}

	return append([]byte("fLaC"), b[4:]...)
}

func newPCM(w *avi.WaveFormat) (audioCodec, error) {
	if w.Channels < 1 || w.SampleRate < 1 || w.BitsPerSample != 8 && w.BitsPerSample != 16 {
		return nil, fmt.Errorf("PCM with %d bits not supported", w.BitsPerSample)
	}

	var out []float32

	return &packetCodec{
		rate: w.SampleRate, ch: w.Channels,
		dec: func(pkt []byte) ([]float32, error) {
			out = out[:0]

			if w.BitsPerSample == 8 {
				for _, b := range pkt {
					out = append(out, float32(int(b)-128)/128)
				}

				return out, nil
			}

			for i := 0; i+1 < len(pkt); i += 2 {
				out = append(out, float32(int16(binary.LittleEndian.Uint16(pkt[i:])))/32768)
			}

			return out, nil
		},
		clear: func() {},
	}, nil
}

type mp2Stream struct {
	d       *mp3.Decoder
	rate    int
	ch      int
	pend    []byte
	frame   []float32
	out     []float32
	clock   time.Duration
	started bool
}

func newMP2Stream(first []byte) (audioCodec, error) {
	for i := 0; i+4 <= len(first); i++ {
		if h, err := mp3.ParseHeader(first[i:]); err == nil {
			return &mp2Stream{d: mp3.NewDecoder(), rate: h.SampleRate, ch: h.Channels}, nil
		}
	}

	return nil, errors.New("no MPEG audio frame header")
}

func (c *mp2Stream) decode(pkt []byte, pts time.Duration) ([]float32, time.Duration, error) {
	if !c.started {
		c.clock, c.started = pts, true
	}

	c.pend = append(c.pend, pkt...)
	c.out = c.out[:0]

	for len(c.pend) > 0 {
		frame, n, err := c.d.Decode(c.frame[:0], c.pend)
		c.frame = frame

		if n == 0 {
			break
		}

		c.pend = c.pend[n:]

		if err == nil && len(frame) > 0 {
			c.out = appendChannels(c.out, frame, c.d.Header().Channels, c.ch)
		} else if h := c.d.Header(); h.Samples > 0 && h.SampleRate == c.rate {
			if len(c.out) == 0 {
				c.clock += time.Duration(h.Samples) * time.Second / time.Duration(c.rate)
			} else {
				c.out = append(c.out, make([]float32, h.Samples*c.ch)...)
			}
		}
	}

	c.pend = append(c.pend[:0:0], c.pend...)
	start := c.clock
	c.clock += time.Duration(len(c.out)/c.ch) * time.Second / time.Duration(c.rate)

	return c.out, start, nil
}

func (c *mp2Stream) reset() {
	c.d.Reset()
	c.pend, c.started = c.pend[:0], false
}

func (c *mp2Stream) flush() ([]float32, time.Duration) { return nil, 0 }

func (c *mp2Stream) format() (int, int) { return c.rate, c.ch }
