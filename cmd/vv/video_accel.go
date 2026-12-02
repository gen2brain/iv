package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/gen2brain/gav1d/av1"
	"github.com/gen2brain/h264/avc"
	"github.com/gen2brain/h265/hevc"
	"github.com/gen2brain/hwdec"
	"github.com/gen2brain/iv"
	"github.com/gen2brain/vpx/vp9"
)

var newSliceDecoder = hwdec.NewSliceDecoder

var d3dDevice func() uintptr

const (
	maxAccelSizes = 8
	accelHolds    = 12
)

type accelerator struct {
	open func(c hwdec.Config) (hwdec.SliceDecoder, error)
	d    hwdec.SliceDecoder
	cfg  hwdec.Config
	all  map[hwdec.Config]hwdec.SliceDecoder
	err  error
}

func (a *accelerator) fail(err error) error {
	if err != nil && a.err == nil && !errors.Is(err, hwdec.ErrCorrupt) {
		a.err = err
	}

	return err
}

func (a *accelerator) NewSurface(s *avc.SPS) (any, error) {
	if s.ChromaFormatIDC != 1 || s.BitDepthY() != 8 || s.BitDepthC() != 8 {
		return nil, a.fail(hwdec.ErrUnsupported)
	}

	return a.surface(hwdec.Config{Codec: hwdec.H264, Width: int(s.PicWidthInMbs()) * 16, Height: int(s.FrameHeightInMbs()) * 16,
		Surfaces: s.MaxDecFrameBuffering() + 1 + accelHolds})
}

func (a *accelerator) surface(c hwdec.Config) (any, error) {
	if d3dDevice != nil {
		c.Device = d3dDevice()
	}

	d := a.all[c]
	if d == nil {
		if len(a.all) == maxAccelSizes {
			return nil, a.fail(fmt.Errorf("%w: too many picture sizes", hwdec.ErrUnsupported))
		}

		var err error
		if d, err = a.open(c); err != nil {
			return nil, a.fail(err)
		}

		a.all[c] = d
	}

	a.d, a.cfg = d, c

	surface, err := d.NewSurface()
	if err != nil {
		return nil, a.fail(err)
	}

	return surface, nil
}

func (a *accelerator) FreeSurface(surface any) {
	if s, ok := surface.(hwdec.Surface); ok {
		s.Release()
	}
}

func accelRefs(list []avc.AccelRef) []hwdec.H264Ref {
	out := make([]hwdec.H264Ref, len(list))

	for i, r := range list {
		s, _ := r.Surface.(hwdec.Surface)
		out[i] = hwdec.H264Ref{Surface: s, FrameIdx: r.FrameIdx, POC: r.POC, Used: r.Used, Long: r.Long, Field: r.Field}
	}

	return out
}

func (a *accelerator) Begin(p *avc.AccelPicture) error {
	s, q := p.SPS, p.PPS

	surface, ok := p.Surface.(hwdec.Surface)
	if !ok {
		return a.fail(hwdec.ErrUnsupported)
	}

	return a.fail(a.d.BeginH264(&hwdec.H264Picture{
		Surface: surface, Refs: accelRefs(p.Refs), SPSData: p.SPSData, PPSData: p.PPSData,
		WidthMbs: int(s.PicWidthInMbs()), HeightMbs: int(s.FrameHeightInMbs()),
		FrameNum: p.FrameNum, POC: p.POC,
		Field: p.Field, Bottom: p.Bottom, Second: p.Second, MBAFF: p.MBAFF, Reference: p.Reference,

		ChromaFormatIDC:       int(s.ChromaFormatIDC),
		BitDepth:              int(s.BitDepthY()),
		BitDepthC:             int(s.BitDepthC()),
		FullRange:             s.Color().FullRange,
		MaxNumRefFrames:       int(s.MaxNumRefFrames),
		GapsInFrameNumAllowed: s.GapsInFrameNumAllowed,
		FrameMbsOnly:          s.FrameMbsOnly,
		MbAdaptiveFrameField:  s.MbAdaptiveFrameField,
		Direct8x8Inference:    s.Direct8x8Inference,
		MinLumaBiPred8x8:      s.LevelIDC >= 31,
		Log2MaxFrameNum:       int(s.Log2MaxFrameNumMinus4) + 4,
		PicOrderCntType:       int(s.PicOrderCntType),
		Log2MaxPicOrderCntLsb: int(s.Log2MaxPicOrderCntLsbMinus4) + 4,
		DeltaPicOrderZero:     s.DeltaPicOrderAlwaysZero,

		CABAC:               q.EntropyCodingMode,
		WeightedPred:        q.WeightedPred,
		WeightedBipredIDC:   int(q.WeightedBipredIDC),
		Transform8x8:        q.Transform8x8Mode,
		ConstrainedIntra:    q.ConstrainedIntraPred,
		BottomFieldPicOrder: q.BottomFieldPicOrderInFramePresent,
		DeblockingControl:   q.DeblockingFilterControlPresent,
		Redundant:           q.RedundantPicCntPresent,
		PicInitQpMinus26:    int(q.PicInitQpMinus26),
		PicInitQsMinus26:    int(q.PicInitQsMinus26),
		ChromaQpOffset:      [2]int{int(q.ChromaQpIndexOffset), int(q.SecondChromaQpIndexOffset)},

		Scaling4x4: p.Scaling4x4, Scaling8x8: p.Scaling8x8,
	}))
}

func (a *accelerator) Slice(s *avc.AccelSlice) error {
	h := s.Header

	q := &hwdec.H264Slice{
		Data: s.Data, HeaderBits: s.HeaderBits,
		FirstMb: int(h.FirstMbInSlice), Type: int(h.SliceType), DirectSpatial: h.DirectSpatialMvPred,
		CabacInitIDC: int(h.CabacInitIDC), QpDelta: int(h.SliceQpDelta),
		DisableDeblocking: int(h.DisableDeblockingFilterIDC),
		AlphaC0OffsetDiv2: int(h.SliceAlphaC0OffsetDiv2), BetaOffsetDiv2: int(h.SliceBetaOffsetDiv2),
		LumaLog2Denom: int(h.LumaLog2WeightDenom), ChromaLog2Denom: int(h.ChromaLog2WeightDenom),
	}

	if h.SliceType != avc.SliceI {
		q.NumRefIdx[0] = int(h.NumRefIdxL0ActiveMinus1) + 1
	}

	if h.SliceType == avc.SliceB {
		q.NumRefIdx[1] = int(h.NumRefIdxL1ActiveMinus1) + 1
	}

	for i, n := range q.NumRefIdx {
		if n == 0 {
			continue
		}

		q.List[i] = accelRefs(s.List[i])

		for _, w := range s.Weights[i] {
			q.Weights[i] = append(q.Weights[i], hwdec.H264Weight(w))
		}
	}

	return a.fail(a.d.SliceH264(q))
}

func (a *accelerator) End() error { return a.fail(a.d.End()) }

func (a *accelerator) reset() error {
	for _, d := range a.all {
		if err := d.Reset(); err != nil {
			return err
		}
	}

	return nil
}

func (a *accelerator) close() {
	for _, d := range a.all {
		d.Close()
	}
}

type accelVideo interface {
	next() (*picture, any, time.Duration, error)
	seek(at time.Duration) error
}

type avcAccel struct{ v *avc.Video }

func (s avcAccel) next() (*picture, any, time.Duration, error) {
	p, pts, err := s.v.Next()
	if p == nil {
		return nil, nil, pts, err
	}

	return avcPicture(p), p.Surface, pts, err
}

func (s avcAccel) seek(at time.Duration) error { return s.v.Seek(at) }

type hevcAccel struct{ v *hevc.Video }

func (s hevcAccel) next() (*picture, any, time.Duration, error) {
	p, pts, err := s.v.Next()
	if p == nil {
		return nil, nil, pts, err
	}

	q := hevcPicture(p)
	q.release = p.Release

	return q, p.Surface, pts, err
}

func (s hevcAccel) seek(at time.Duration) error { return s.v.Seek(at) }

type hevcAccelerator struct{ *accelerator }

func (a hevcAccelerator) NewSurface(f hevc.AccelFormat) (any, error) {
	if f.ChromaFormat < 1 || f.ChromaFormat > 3 || f.SeparatePlanes || f.BitDepth != f.BitDepthC {
		return nil, a.fail(hwdec.ErrUnsupported)
	}

	return a.surface(hwdec.Config{Codec: hwdec.HEVC, Width: f.Width, Height: f.Height, Depth: f.BitDepth, Layout: chromaLayout(f.ChromaFormat), Surfaces: f.MaxDecPicBuffering + 1 + accelHolds})
}

func (a hevcAccelerator) Begin(p *hevc.AccelPicture) error {
	surface, ok := p.Surface.(hwdec.Surface)
	if !ok {
		return a.fail(hwdec.ErrUnsupported)
	}

	q := &hwdec.HEVCPicture{
		Surface: surface, Refs: make([]hwdec.HEVCRef, len(p.Refs)), Params: hwdec.HEVCParams(p.Params),
		VPSData: p.VPSData, SPSData: p.SPSData, PPSData: p.PPSData,
	}

	for i, r := range p.Refs {
		s, _ := r.Surface.(hwdec.Surface)
		q.Refs[i] = hwdec.HEVCRef{Surface: s, POC: r.POC, Long: r.Long, Before: r.Before, After: r.After, LongCurr: r.LongCurr}
	}

	return a.fail(a.d.BeginHEVC(q))
}

func (a hevcAccelerator) Slice(s *hevc.AccelSlice) error {
	return a.fail(a.d.SliceHEVC(&hwdec.HEVCSlice{Data: s.Data, Params: hwdec.HEVCSliceParams(s.Params), List: s.List}))
}

type accelSource struct {
	v       accelVideo
	a       *accelerator
	soft    source
	img     hwdec.Image
	last    time.Duration
	shown   bool
	from    time.Duration
	failed  bool
	closed  bool
	corrupt int
	total   time.Duration
	direct  *directMode
	shared  map[sharedKey]*iv.Buffer
	mu      sync.Mutex
}

type sharedKey struct {
	memory *hwdec.DMABuf
	x, y   int
}

func newAccelerator(c hwdec.Config) (*accelerator, error) {
	if d3dDevice != nil {
		c.Device = d3dDevice()
	}

	d, err := newSliceDecoder(c)
	if err != nil {
		return nil, err
	}

	d.Close()

	return &accelerator{open: newSliceDecoder, all: map[hwdec.Config]hwdec.SliceDecoder{}}, nil
}

func newAccelAVC(t avc.Samples, total time.Duration, soft source, direct *directMode) (*accelSource, error) {
	a, err := newAccelerator(hwdec.Config{Codec: hwdec.H264, Width: 1280, Height: 720})
	if err != nil {
		return nil, err
	}

	v, err := avc.NewVideo(t)
	if err != nil {
		return nil, err
	}

	v.Decoder.Threads, v.Decoder.Accel = 1, a

	return newAccelSource(avcAccel{v}, a, total, soft, direct), nil
}

func newAccelHEVC(t hevc.Samples, total time.Duration, soft source, direct *directMode) (*accelSource, error) {
	a, err := newAccelerator(hwdec.Config{Codec: hwdec.HEVC, Width: 1280, Height: 720})
	if err != nil {
		return nil, err
	}

	v, err := hevc.NewVideo(t)
	if err != nil {
		return nil, err
	}

	v.Decoder.Accel = hevcAccelerator{a}

	return newAccelSource(hevcAccel{v}, a, total, soft, direct), nil
}

func newAccelVP9(f *os.File, t track, total time.Duration, soft source, direct *directMode) (*accelSource, error) {
	a, err := newAccelerator(hwdec.Config{Codec: hwdec.VP9, Width: 1280, Height: 720})
	if err != nil {
		return nil, err
	}

	s := &vp9Source{f: f, track: t, total: total, d: &vp9.Decoder{Threads: 1, Accel: vp9Accelerator{a}}, failed: func() error { return a.err }}
	if err := s.seek(0); err != nil {
		return nil, err
	}

	return newAccelSource(vp9Accel{s}, a, total, soft, direct), nil
}

func newAccelAV1(f *os.File, t track, total time.Duration, soft source, direct *directMode) (*accelSource, error) {
	a, err := newAccelerator(hwdec.Config{Codec: hwdec.AV1, Width: 1280, Height: 720})
	if err != nil {
		return nil, err
	}

	s := &av1Source{f: f, track: t, total: total, d: &av1.Decoder{Threads: 1, FrameThreads: 1, Accel: av1Accelerator{a}}, failed: func() error { return a.err }}
	if err := s.seek(0); err != nil {
		return nil, err
	}

	return newAccelSource(av1Accel{s}, a, total, soft, direct), nil
}

type av1Accelerator struct{ *accelerator }

func (a av1Accelerator) NewSurface(f av1.AccelFormat) (any, error) {
	layout := 0

	switch f.Layout {
	case av1.LayoutI420:
		layout = 420
	case av1.LayoutI422:
		layout = 422
	case av1.LayoutI444:
		layout = 444
	default:
		return nil, a.fail(hwdec.ErrUnsupported)
	}

	return a.surface(hwdec.Config{Codec: hwdec.AV1, Width: f.Width, Height: f.Height, Depth: f.BitDepth, Layout: layout, Surfaces: 2*(8+1) + accelHolds})
}

func (a av1Accelerator) Decode(f *av1.AccelFrame) error {
	q := &hwdec.AV1Picture{Data: f.Data, Params: hwdec.AV1Params(f.Params), Tiles: make([]hwdec.AV1Tile, len(f.Tiles))}
	q.Surface, _ = f.Surface.(hwdec.Surface)
	q.Display, _ = f.Display.(hwdec.Surface)

	for i, r := range f.Refs {
		q.Refs[i], _ = r.(hwdec.Surface)
	}

	for i, t := range f.Tiles {
		q.Tiles[i] = hwdec.AV1Tile(t)
	}

	return a.fail(a.d.DecodeAV1(q))
}

type av1Accel struct{ s *av1Source }

func (a av1Accel) next() (*picture, any, time.Duration, error) {
	p, at, err := a.s.nextPicture()
	if p == nil {
		return nil, nil, at, err
	}

	q := av1Picture(p)
	q.release = p.Release

	return q, p.Surface, at, nil
}

func (a av1Accel) seek(at time.Duration) error { return a.s.seek(at) }

type vp9Accelerator struct{ *accelerator }

func (a vp9Accelerator) NewSurface(f vp9.AccelFormat) (any, error) {
	layout := 0

	switch {
	case f.SubsamplingX == 1 && f.SubsamplingY == 1:
		layout = 420
	case f.SubsamplingX == 1 && f.SubsamplingY == 0:
		layout = 422
	case f.SubsamplingX == 0 && f.SubsamplingY == 0:
		layout = 444
	default:
		return nil, a.fail(hwdec.ErrUnsupported)
	}

	c := hwdec.Config{Codec: hwdec.VP9, Width: f.Width, Height: f.Height, Depth: f.BitDepth, Layout: layout, Surfaces: 8 + 1 + accelHolds}

	if k := a.cfg; a.d != nil && k.Codec == c.Codec && k.Depth == c.Depth && k.Layout == c.Layout && k.Width >= c.Width && k.Height >= c.Height {
		c.Width, c.Height = k.Width, k.Height
	}

	return a.surface(c)
}

func (a vp9Accelerator) Decode(f *vp9.AccelFrame) error {
	q := &hwdec.VP9Picture{Data: f.Data, Params: hwdec.VP9Params(f.Params)}
	q.Surface, _ = f.Surface.(hwdec.Surface)

	for i, r := range f.Refs {
		q.Refs[i], _ = r.(hwdec.Surface)
	}

	return a.fail(a.d.DecodeVP9(q))
}

type vp9Accel struct{ s *vp9Source }

func (a vp9Accel) next() (*picture, any, time.Duration, error) {
	p, at, err := a.s.nextPicture()
	if p == nil {
		return nil, nil, at, err
	}

	q := vp9Picture(p)
	q.release = p.Release

	return q, p.Surface, at, nil
}

func (a vp9Accel) seek(at time.Duration) error { return a.s.seek(at) }

func newAccelSource(v accelVideo, a *accelerator, total time.Duration, soft source, direct *directMode) *accelSource {
	return &accelSource{v: v, a: a, soft: soft, total: total, direct: direct, shared: map[sharedKey]*iv.Buffer{}}
}

func (s *accelSource) receive() (*picture, time.Duration, error) {
	q, memory, pts, err := s.v.next()
	if s.a.err != nil {
		err = s.a.err
	}

	if err != nil {
		if q != nil {
			q.free()
		}

		return nil, 0, err
	}

	surface, ok := memory.(hwdec.Surface)
	if !ok {
		q.free()

		return nil, 0, hwdec.ErrCorrupt
	}

	if s.direct.on() {
		if q.direct, err = s.share(surface, q); err != nil {
			q.free()

			return nil, 0, err
		}

		if q.direct != nil {
			q.load = func(q *picture) error { return mapPicture(q, surface, new(hwdec.Image)) }

			if n, ok := surface.(hwdec.NV12Surface); ok {
				q.scale = func(q *picture, w, h int) (*iv.Buffer, error) {
					m, err := n.Scaled(q.cropX, q.cropY, q.cropW, q.cropH, w, h)
					if err != nil {
						return nil, err
					}

					return s.buffer(m, 0, 0), nil
				}
			}

			return q, pts, nil
		}
	}

	if err := mapPicture(q, surface, &s.img); err != nil {
		q.free()

		return nil, 0, err
	}

	return q, pts, nil
}

func mapPicture(q *picture, surface hwdec.Surface, img *hwdec.Image) error {
	if err := surface.Map(img); err != nil {
		return err
	}

	if img.Width < q.cropX+q.cropW || img.Height < q.cropY+q.cropH || img.Layout != chromaLayout(q.chroma) {
		return hwdec.ErrCorrupt
	}

	q.y, q.cb, q.cr = img.Y, img.Cb, img.Cr
	q.y16, q.cb16, q.cr16 = img.Y16, img.Cb16, img.Cr16
	q.strideY, q.strideC = img.StrideY, img.StrideC

	return nil
}

func chromaLayout(format int) int {
	switch format {
	case 2:
		return 422
	case 3:
		return 444
	}

	return 420
}

// share returns the memory of surface for the display, nil when it cannot be shared.
func (s *accelSource) share(surface hwdec.Surface, q *picture) (*iv.Buffer, error) {
	if t, ok := surface.(interface{ Texture() (uintptr, int) }); ok {
		w, h := surface.Size()
		tex, i := t.Texture()
		if tex == 0 || w < q.cropX+q.cropW || h < q.cropY+q.cropH {
			return nil, hwdec.ErrCorrupt
		}

		format := uint32(drmFormatNV12)
		if q.depth > 8 {
			format = drmFormatP010
		}

		return &iv.Buffer{Format: format, Width: w, Height: h, X: q.cropX, Y: q.cropY, Texture: tex, Index: i}, nil
	}

	if m, ok := surface.(interface{ Image() uintptr }); ok {
		w, h := surface.Size()
		if m.Image() == 0 || w < q.cropX+q.cropW || h < q.cropY+q.cropH {
			return nil, hwdec.ErrCorrupt
		}

		format := uint32(drmFormatNV12)
		if q.depth > 8 {
			format = drmFormatP010
		}

		return &iv.Buffer{Format: format, Width: w, Height: h, X: q.cropX, Y: q.cropY, Image: m.Image()}, nil
	}

	d, ok := surface.(hwdec.DMABufSurface)
	if !ok {
		return nil, nil
	}

	var (
		m   *hwdec.DMABuf
		err error
	)

	if c, ok := d.(hwdec.NV12Surface); ok && s.direct.wantEight() {
		m, err = c.NV12()
	} else {
		m, err = d.DMABuf()
	}

	if errors.Is(err, hwdec.ErrUnsupported) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	if m.Format != drmFormatNV12 && m.Format != drmFormatP010 && m.Format != drmFormatP030 {
		return nil, nil
	}

	if m.Width < q.cropX+q.cropW || m.Height < q.cropY+q.cropH {
		return nil, hwdec.ErrCorrupt
	}

	return s.buffer(m, q.cropX, q.cropY), nil
}

func (s *accelSource) buffer(m *hwdec.DMABuf, x, y int) *iv.Buffer {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := sharedKey{m, x, y}

	b := s.shared[key]
	if b == nil {
		b = &iv.Buffer{Format: m.Format, Modifier: m.Modifier, Width: m.Width, Height: m.Height, X: x, Y: y}

		for _, p := range m.Planes {
			b.Planes = append(b.Planes, iv.BufferPlane(p))
		}

		s.shared[key] = b
	}

	return b
}

const maxCorrupt = 10

func (s *accelSource) next() (*picture, time.Duration, error) {
	if s.failed {
		return s.soft.next()
	}

	p, pts, err := s.receive()
	for errors.Is(err, hwdec.ErrCorrupt) && s.a.err == nil && s.corrupt < maxCorrupt {
		s.corrupt++
		p, pts, err = s.receive()
	}

	if err == nil {
		s.corrupt = 0
		s.last, s.shown = pts, true

		return p, pts, nil
	}

	if errors.Is(err, io.EOF) {
		return nil, 0, io.EOF
	}

	fmt.Fprintf(os.Stderr, "\n%v, decoding in software\n", err)

	s.fail()

	at := s.from
	if s.shown {
		at = s.last + 1
	}

	if err := s.soft.seek(at); err != nil {
		return nil, 0, err
	}

	return s.soft.next()
}

func (s *accelSource) fail() {
	s.failed = true

	s.stop()
}

func (s *accelSource) stop() {
	if s.closed {
		return
	}

	s.closed = true

	_ = s.v.seek(0)
	s.a.close()
}

func (s *accelSource) seek(at time.Duration) error {
	if s.failed {
		return s.soft.seek(at)
	}

	s.from, s.shown = at, false

	if err := s.a.reset(); err != nil {
		s.fail()

		return s.soft.seek(at)
	}

	if err := s.v.seek(at); err != nil {
		s.fail()

		return s.soft.seek(at)
	}

	return nil
}

func (s *accelSource) duration() time.Duration { return s.total }

func (s *accelSource) close() {
	s.stop()
	s.soft.close()
}
