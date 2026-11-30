package main

import (
	"os"
	"strings"
	"time"

	"github.com/gen2brain/mpeg4"
)

type mpeg4Source struct {
	f     *os.File
	v     *mpeg4.Video
	total time.Duration
}

func (s *mpeg4Source) duration() time.Duration { return s.total }

func (s *mpeg4Source) seek(at time.Duration) error { return s.v.Seek(at) }

func (s *mpeg4Source) close() { s.f.Close() }

func (s *mpeg4Source) next() (*picture, time.Duration, error) {
	p, at, err := s.v.Next()
	if err != nil {
		return nil, 0, err
	}

	return mpeg4Picture(p), at, nil
}

func mpeg4Picture(p *mpeg4.Picture) *picture {
	return &picture{
		width: p.StrideY, height: len(p.Y) / p.StrideY, cropW: p.Width, cropH: p.Height,
		chroma: 1, depth: 8, depthC: 8,
		color: colorInfo{primaries: 5, transfer: 6, matrix: 5},
		sarW:  p.SARWidth, sarH: p.SARHeight,
		y: p.Y, cb: p.Cb, cr: p.Cr,
		strideY: p.StrideY, strideC: p.StrideC, widthC: p.StrideC, heightC: len(p.Cb) / p.StrideC,
	}
}

var mpeg4FourCCs = map[string]bool{
	"XVID": true, "DIVX": true, "DX50": true, "FMP4": true, "MP4V": true, "3IV2": true, "DIV1": true,
	"MP4S": true, "M4S2": true, "RMP4": true, "SMP4": true, "UMP4": true, "BLZ0": true, "XVIX": true,
	"DXGM": true, "HDX4": true, "DM4V": true, "DYM4": true, "DIGI": true, "EPHV": true, "EM4A": true,
	"M4CC": true, "SN40": true, "VSPX": true, "ULDX": true, "SEDG": true, "WV1F": true, "WAWV": true,
	"FFDS": true, "FVFW": true, "DCOD": true, "MVXM": true, "PM4V": true, "SM4V": true, "ZMP4": true,
	"DREX": true, "SIPP": true, "GEOX": true, "GEOV": true, "GMP4": true, "QMP4": true, "PLV1": true,
	"GLV4": true, "MNM4": true, "GTM4": true, "M4T3": true, "VIDM": true,
	"H263": true, "X263": true, "T263": true, "L263": true, "M263": true, "U263": true, "VX1K": true,
	"ZYGO": true, "LSVM": true, "VSM4": true, "S263": true,
}

func mpeg4FourCC(cc string) bool { return mpeg4FourCCs[strings.ToUpper(cc)] }

func newMPEG4Source(f *os.File, t mpeg4.Samples, fourcc string, total time.Duration) (source, bool, error) {
	v, err := mpeg4.NewVideo(t, fourcc)
	if err != nil {
		return nil, true, err
	}

	return &mpeg4Source{f: f, v: v, total: total}, true, nil
}
