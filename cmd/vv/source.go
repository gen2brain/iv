package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"time"

	"github.com/gen2brain/demux/avi"
	"github.com/gen2brain/demux/flv"
	"github.com/gen2brain/demux/ivf"
	"github.com/gen2brain/demux/mkv"
	"github.com/gen2brain/demux/mp4"
	"github.com/gen2brain/demux/ps"
	"github.com/gen2brain/h264/avc"
	"github.com/gen2brain/h265/hevc"
	"github.com/gen2brain/mpeg4"
)

type source interface {
	next() (*picture, time.Duration, error)
	seek(at time.Duration) error
	duration() time.Duration
	close()
}

type configTrack struct {
	mpeg4.Samples
	config []byte
}

func (t configTrack) SampleData(i int, buf []byte) ([]byte, []byte, error) {
	data, _, err := t.Samples.SampleData(i, buf)

	return data, t.config, err
}

func aviSource(f *os.File, file *avi.File, threads int) (source, bool, error) {
	v := file.Video()
	if v == nil || v.Video == nil || v.Len() == 0 {
		return nil, true, errors.New("no video stream")
	}

	cc := v.Video.Compression
	total := v.Time(int64(v.Start) + int64(v.Len()))

	if avcFourCC(cc) || avcFourCC(v.Handler) {
		return avcSource(f, v, total, threads)
	}

	if !mpeg4FourCC(cc) && !mpeg4FourCC(v.Handler) {
		return nil, true, fmt.Errorf("AVI video %q not supported", cc)
	}

	return newMPEG4Source(f, v, cc, total)
}

func threadsFor(threads int) int {
	if threads > 0 {
		return threads
	}

	return max(1, runtime.GOMAXPROCS(0)-1)
}

func frameThreads(threads int) int {
	if threads > 0 {
		return threads
	}

	return max(2, int(math.Ceil(math.Sqrt(float64(runtime.GOMAXPROCS(0))))))
}

type track interface {
	Len() int
	SampleTime(i int) (time.Duration, bool)
	SampleData(i int, buf []byte) (data, config []byte, err error)
}

func lastTime(s avc.Samples) time.Duration {
	var end time.Duration

	for i := range s.Len() {
		at, _ := s.SampleTime(i)
		end = max(end, at)
	}

	return end
}

func openContainer(f *os.File, size int64, threads int) (source, bool, error) {
	if file, err := mp4.Open(f, size); err == nil {
		for _, t := range file.Tracks {
			if t.Handler != "vide" || t.Len() == 0 || len(t.Entries) == 0 {
				continue
			}

			last := t.Info(t.Len() - 1)
			total := max(lastTime(t), t.Time(last.PTS+int64(last.Duration)))

			switch e := &t.Entries[0]; {
			case (e.Codec == "avc1" || e.Codec == "avc3") && e.ConfigType == "avcC":
				return avcSource(f, t, total, threads)
			case (e.Codec == "hvc1" || e.Codec == "hev1") && e.ConfigType == "hvcC":
				return newHEVCSource(f, t, total, threads)
			case e.Codec == "vp09":
				s := &vp9Source{f: f, track: t, threads: threads, total: total}

				return s, true, s.seek(0)
			case e.Codec == "av01":
				s := &av1Source{f: f, track: t, threads: threads, total: total}

				return s, true, s.seek(0)
			case e.Codec == "mp4v" && e.ConfigType == "esds":
				if ot, dsi := esdsInfo(e.Config); ot == 0x20 {
					return newMPEG4Source(f, configTrack{t, dsi}, "", total)
				}
			case e.Codec == "s263" || e.Codec == "h263":
				return newMPEG4Source(f, t, "", total)
			}
		}

		return nil, true, errors.New("no H.264, HEVC, VP9, AV1 or MPEG-4 video track")
	}

	if file, err := flv.Open(f, size); err == nil {
		return flvSource(f, file, threads)
	} else if flvHeader(f) {
		return nil, true, err
	}

	file, err := mkv.Open(f, size)
	if err != nil {
		if af, err := avi.Open(f, size); err == nil {
			return aviSource(f, af, threads)
		}

		if file, err := ivf.Open(f, size); err == nil {
			t := file.Video()

			switch file.FourCC {
			case "AV01":
				s := &av1Source{f: f, track: t, threads: threads, total: lastTime(t)}

				return s, true, s.seek(0)
			case "VP90":
				s := &vp9Source{f: f, track: t, threads: threads, total: lastTime(t)}

				return s, true, s.seek(0)
			}

			s := &vp8Source{f: f, track: t, threads: threads, total: lastTime(t)}

			return s, true, s.seek(0)
		}

		if file, err := ps.Open(f, size); err == nil {
			return newMPEGSource(f, file)
		}

		return nil, false, nil
	}

	for _, t := range file.Tracks {
		if t.Type != 1 {
			continue
		}

		switch t.Codec {
		case "V_MPEG4/ISO/AVC":
			return avcSource(f, t, max(file.Duration, lastTime(t)), threads)
		case "V_MPEGH/ISO/HEVC":
			return newHEVCSource(f, t, max(file.Duration, lastTime(t)), threads)
		case "V_VP8":
			s := &vp8Source{f: f, track: t, threads: threads, total: max(file.Duration, lastTime(t))}

			return s, true, s.seek(0)
		case "V_VP9":
			s := &vp9Source{f: f, track: t, threads: threads, total: max(file.Duration, lastTime(t))}

			return s, true, s.seek(0)
		case "V_AV1":
			s := &av1Source{f: f, track: t, threads: threads, total: max(file.Duration, lastTime(t))}

			return s, true, s.seek(0)
		case "V_MPEG4/ISO/SP", "V_MPEG4/ISO/ASP", "V_MPEG4/ISO/AP":
			return newMPEG4Source(f, t, "", max(file.Duration, lastTime(t)))
		case "V_MS/VFW/FOURCC":
			if bi, err := avi.ParseBitmapInfo(t.CodecPrivate); err == nil && mpeg4FourCC(bi.Compression) {
				return newMPEG4Source(f, configTrack{t, bi.Extra}, bi.Compression, max(file.Duration, lastTime(t)))
			}
		}
	}

	return nil, true, errors.New("no H.264, HEVC, VP8, VP9, AV1 or MPEG-4 video track")
}

func flvSource(f *os.File, file *flv.File, threads int) (source, bool, error) {
	t := file.Video()
	if t.Len() == 0 {
		return nil, true, errors.New("no video track")
	}

	total := max(file.Duration, lastTime(t))

	switch {
	case t.CodecID == flv.VideoAVC || t.FourCC == "avc1":
		return avcSource(f, t, total, threads)
	case t.CodecID == flv.VideoHEVC || t.FourCC == "hvc1":
		return newHEVCSource(f, t, total, threads)
	case t.FourCC == "vp08":
		s := &vp8Source{f: f, track: t, threads: threads, total: total}

		return s, true, s.seek(0)
	case t.FourCC == "vp09":
		s := &vp9Source{f: f, track: t, threads: threads, total: total}

		return s, true, s.seek(0)
	case t.FourCC == "av01":
		s := &av1Source{f: f, track: t, threads: threads, total: total}

		return s, true, s.seek(0)
	}

	if t.FourCC != "" {
		return nil, true, fmt.Errorf("FLV video %s not supported", t.FourCC)
	}

	return nil, true, fmt.Errorf("FLV video codec %d not supported", t.CodecID)
}

func flvHeader(f *os.File) bool {
	var b [3]byte

	_, err := f.ReadAt(b[:], 0)

	return err == nil && string(b[:]) == "FLV"
}

func open(path string, o options) (source, error) {
	f := os.Stdin

	if path != "-" {
		var err error

		if f, err = os.Open(path); err != nil {
			return nil, err
		}

		if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
			if src, ok, err := openContainer(f, st.Size(), o.threads); ok {
				if err != nil {
					f.Close()

					return nil, err
				}

				return src, nil
			}

			if _, err := f.Seek(0, io.SeekStart); err != nil {
				f.Close()

				return nil, err
			}
		}
	}

	br := bufio.NewReaderSize(f, 1<<16)
	tick := time.Duration(float64(time.Second) / o.fps)

	if rawHEVC(path, br) {
		s := &hevcRawSource{f: f, br: br, r: hevc.NewNALReader(br), tick: tick, timed: o.fpsSet}
		s.d.Threads(threadsFor(o.threads))
		s.d.FrameThreads(frameThreads(o.threads))

		return s, nil
	}

	s := &rawSource{f: f, br: br, r: avc.NewNALReader(br), tick: tick, timed: o.fpsSet}
	s.d.Threads = threadsFor(o.threads)

	return s, nil
}
