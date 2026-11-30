//go:build windows && !x11

package iv

import (
	"fmt"
	"image"
	"syscall"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"
)

var (
	_d3d11             = windows.NewLazySystemDLL("d3d11.dll")
	_d3d11CreateDevice = _d3d11.NewProc("D3D11CreateDevice")

	iidIDXGIDevice1        = windows.GUID{Data1: 0x77db970f, Data2: 0x6276, Data3: 0x48ba, Data4: [8]byte{0xba, 0x28, 0x07, 0x01, 0x43, 0xb4, 0x39, 0x2c}}
	iidIDXGIFactory2       = windows.GUID{Data1: 0x50c83a1c, Data2: 0xe072, Data3: 0x4c48, Data4: [8]byte{0x87, 0xb0, 0x36, 0x30, 0xfa, 0x36, 0xa6, 0xd0}}
	iidID3D11Texture2D     = windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89, Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	iidID3D11VideoDevice   = windows.GUID{Data1: 0x10ec4d5b, Data2: 0x975a, Data3: 0x4689, Data4: [8]byte{0xb9, 0xe4, 0xd0, 0xaa, 0xc3, 0x0f, 0xe3, 0x33}}
	iidID3D11VideoContext  = windows.GUID{Data1: 0x61f21c45, Data2: 0x3c0e, Data3: 0x4a74, Data4: [8]byte{0x9c, 0xea, 0x67, 0x10, 0x0d, 0x9a, 0xd5, 0xe4}}
	iidID3D11VideoContext1 = windows.GUID{Data1: 0xa7f026da, Data2: 0xa5f8, Data3: 0x4487, Data4: [8]byte{0xa5, 0x64, 0x15, 0xe3, 0x43, 0x57, 0x65, 0x1e}}
)

const (
	vtQueryInterface = 0
	vtRelease        = 2

	vtDXGIGetParent              = 6
	vtDXGIDeviceGetAdapter       = 7
	vtDXGISetMaxFrameLatency     = 12
	vtFactoryMakeWindowAssoc     = 8
	vtFactoryCreateSwapChainHwnd = 15
	vtSwapPresent                = 8
	vtSwapGetBuffer              = 9
	vtSwapResizeBuffers          = 13

	vtDeviceCreateTexture2D = 5
	vtContextMap            = 14
	vtContextUnmap          = 15
	vtContextCopyResource   = 47
	vtContextClearState     = 110
	vtContextFlush          = 111

	vtVideoCreateProcessor  = 4
	vtVideoCreateInputView  = 8
	vtVideoCreateOutputView = 9
	vtVideoCreateEnumerator = 10
	vtEnumCheckFormat       = 8

	vtVPSetOutputTargetRect     = 13
	vtVPSetOutputBackground     = 14
	vtVPSetOutputColorSpace     = 15
	vtVPSetStreamFrameFormat    = 27
	vtVPSetStreamColorSpace     = 28
	vtVPSetStreamSourceRect     = 30
	vtVPSetStreamDestRect       = 31
	vtVPSetStreamAutoProcessing = 37
	vtVPBlt                     = 53
	vtVPSetOutputColorSpace1    = 70
	vtVPSetStreamColorSpace1    = 74
)

const (
	dxgiFormatB8G8R8A8 = 87
	dxgiFormatNV12     = 103

	d3dDriverTypeHardware = 1
	d3dCreateBGRASupport  = 0x20
	d3dCreateVideoSupport = 0x800
	d3dSDKVersion         = 7

	d3dUsageStaging    = 3
	d3dCPUAccessWrite  = 0x10000
	d3dMapWrite        = 2
	d3dFormatSupportIn = 1

	dxgiUsageRenderTarget = 0x20
	dxgiSwapDiscard       = 0
	dxgiMWANoAltEnter     = 2

	dxgiColorRGBFullP709      = 0
	dxgiColorYCbCrStudioP601  = 6
	dxgiColorYCbCrStudioP709  = 8
	dxgiColorYCbCrStudioP2020 = 10
	dxgiStatusOccluded        = 0x087a0001

	d3dVPMatrix709      = 1 << 2
	d3dVPNominalLimited = 1 << 4
	d3dVPNominalFull    = 2 << 4
)

type comObject struct {
	vtbl *[128]uintptr
}

//go:uintptrescapes
func (c *comObject) call(method int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(c.vtbl[method], append([]uintptr{uintptr(unsafe.Pointer(c))}, args...)...)

	return r
}

func (c *comObject) query(iid *windows.GUID) *comObject {
	var out *comObject
	if failed(c.call(vtQueryInterface, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))) {
		return nil
	}

	return out
}

func release(objs ...**comObject) {
	for _, o := range objs {
		if *o != nil {
			(*o).call(vtRelease)
			*o = nil
		}
	}
}

func failed(hr uintptr) bool {
	return int32(hr) < 0
}

type d3dTexture2DDesc struct {
	width, height, mipLevels, arraySize, format uint32
	sampleCount, sampleQuality                  uint32
	usage, bindFlags, cpuAccessFlags, miscFlags uint32
}

type dxgiSwapChainDesc1 struct {
	width, height, format, stereo uint32
	sampleCount, sampleQuality    uint32
	bufferUsage, bufferCount      uint32
	scaling, swapEffect           uint32
	alphaMode, flags              uint32
}

type d3dVPContentDesc struct {
	inputFrameFormat           uint32
	inputRateNum, inputRateDen uint32
	inputWidth, inputHeight    uint32
	outRateNum, outRateDen     uint32
	outputWidth, outputHeight  uint32
	usage                      uint32
}

type d3dVPInputViewDesc struct {
	fourCC, viewDimension, mipSlice, arraySlice uint32
}

type d3dVPOutputViewDesc struct {
	viewDimension, mipSlice uint32
	_                       [2]uint32
}

type d3dVPStream struct {
	enable, outputIndex, inputFrameOrField uint32
	pastFrames, futureFrames               uint32
	pastSurfaces                           uintptr
	inputSurface                           *comObject
	futureSurfaces                         uintptr
	pastSurfacesRight                      uintptr
	inputSurfaceRight                      uintptr
	futureSurfacesRight                    uintptr
}

type d3dMapped struct {
	data       unsafe.Pointer
	rowPitch   uint32
	depthPitch uint32
}

// d3dVideo shows frames through a D3D11 video processor and a blit-model swap chain, which leaves the window to GDI when released.
type d3dVideo struct {
	device, context, vdev, vctx, vctx1 *comObject
	factory                            *comObject

	swap, outView *comObject
	swapW, swapH  int

	enum, proc         *comObject
	tex, staging       *comObject
	inView             *comObject
	texW, texH         int
	srcW, srcH         int
	contentW, contentH int

	loaded bool
	broken bool
}

// open creates the device and video interfaces, or marks D3D unusable.
func (d *d3dVideo) open() bool {
	if d.broken {
		return false
	}
	if d.device != nil {
		return true
	}

	d.broken = true
	if _d3d11CreateDevice.Find() != nil {
		return false
	}

	var level uint32
	hr, _, _ := _d3d11CreateDevice.Call(0, d3dDriverTypeHardware, 0, d3dCreateBGRASupport|d3dCreateVideoSupport, 0, 0,
		d3dSDKVersion, uintptr(unsafe.Pointer(&d.device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&d.context)))
	if failed(hr) || d.device == nil || d.context == nil {
		d.fail()
		return false
	}

	d.vdev = d.device.query(&iidID3D11VideoDevice)
	d.vctx = d.context.query(&iidID3D11VideoContext)
	d.vctx1 = d.context.query(&iidID3D11VideoContext1)

	dev1 := d.device.query(&iidIDXGIDevice1)
	if dev1 != nil {
		dev1.call(vtDXGISetMaxFrameLatency, 1)

		var adapter *comObject
		if !failed(dev1.call(vtDXGIDeviceGetAdapter, uintptr(unsafe.Pointer(&adapter)))) {
			adapter.call(vtDXGIGetParent, uintptr(unsafe.Pointer(&iidIDXGIFactory2)), uintptr(unsafe.Pointer(&d.factory)))
			release(&adapter)
		}
		release(&dev1)
	}

	if d.vdev == nil || d.vctx == nil || d.factory == nil {
		d.fail()
		return false
	}

	d.broken = false

	return true
}

// fail frees everything and leaves frames to GDI from now on.
func (d *d3dVideo) fail() {
	d.free()
	d.broken = true
}

func (d *d3dVideo) free() {
	d.stop()
	release(&d.inView, &d.tex, &d.staging, &d.proc, &d.enum)
	release(&d.factory, &d.vctx1, &d.vctx, &d.vdev, &d.context, &d.device)
	d.texW, d.texH, d.contentW, d.contentH = 0, 0, 0, 0
}

// stop releases the swap chain so GDI can paint the window again.
func (d *d3dVideo) stop() {
	if d.swap == nil {
		return
	}

	release(&d.outView, &d.swap)
	d.context.call(vtContextClearState)
	d.context.call(vtContextFlush)
	d.swapW, d.swapH = 0, 0
}

func (d *d3dVideo) active() bool {
	return d.swap != nil
}

// usable reports whether f can go through the video processor: 4:2:0 at an even origin, in a matrix it offers.
func (d *d3dVideo) usable(f *Frame) bool {
	if f.YCbCr == nil || f.rgbCoded() || f.Rect.Empty() || f.SubsampleRatio != image.YCbCrSubsampleRatio420 || (f.Rect.Min.X|f.Rect.Min.Y)&1 != 0 {
		return false
	}
	if !d.open() {
		return false
	}

	return f.Matrix != 2020 || d.vctx1 != nil
}

func (d *d3dVideo) ensureSwap(hwnd win.HWND, w, h int) error {
	if d.swap != nil && d.swapW == w && d.swapH == h {
		return nil
	}

	if d.swap != nil {
		release(&d.outView)
		if failed(d.swap.call(vtSwapResizeBuffers, 0, 0, 0, 0, 0)) {
			d.stop()
		}
	}

	if d.swap == nil {
		desc := dxgiSwapChainDesc1{format: dxgiFormatB8G8R8A8, sampleCount: 1, bufferUsage: dxgiUsageRenderTarget, bufferCount: 1, swapEffect: dxgiSwapDiscard}
		if hr := d.factory.call(vtFactoryCreateSwapChainHwnd, uintptr(unsafe.Pointer(d.device)), uintptr(hwnd),
			uintptr(unsafe.Pointer(&desc)), 0, 0, uintptr(unsafe.Pointer(&d.swap))); failed(hr) {
			return fmt.Errorf("cannot create swap chain: 0x%08x", uint32(hr))
		}
		d.factory.call(vtFactoryMakeWindowAssoc, uintptr(hwnd), dxgiMWANoAltEnter)
	}

	d.swapW, d.swapH = w, h

	return nil
}

func (d *d3dVideo) ensureProcessor(sw, sh, w, h int) error {
	if d.proc != nil && d.contentW == w && d.contentH == h && d.srcW == sw && d.srcH == sh {
		return nil
	}

	release(&d.outView, &d.inView, &d.proc, &d.enum)

	desc := d3dVPContentDesc{inputRateNum: 60, inputRateDen: 1, inputWidth: uint32(sw), inputHeight: uint32(sh),
		outRateNum: 60, outRateDen: 1, outputWidth: uint32(w), outputHeight: uint32(h)}
	if hr := d.vdev.call(vtVideoCreateEnumerator, uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&d.enum))); failed(hr) {
		return fmt.Errorf("cannot create video processor enumerator: 0x%08x", uint32(hr))
	}

	var support uint32
	if failed(d.enum.call(vtEnumCheckFormat, dxgiFormatNV12, uintptr(unsafe.Pointer(&support)))) || support&d3dFormatSupportIn == 0 {
		return fmt.Errorf("video processor does not take NV12")
	}

	if hr := d.vdev.call(vtVideoCreateProcessor, uintptr(unsafe.Pointer(d.enum)), 0, uintptr(unsafe.Pointer(&d.proc))); failed(hr) {
		return fmt.Errorf("cannot create video processor: 0x%08x", uint32(hr))
	}

	d.contentW, d.contentH, d.srcW, d.srcH = w, h, sw, sh

	return nil
}

func (d *d3dVideo) ensureTextures(w, h int) error {
	if d.tex == nil || d.texW != w || d.texH != h {
		release(&d.inView, &d.tex, &d.staging)

		desc := d3dTexture2DDesc{width: uint32(w), height: uint32(h), mipLevels: 1, arraySize: 1, format: dxgiFormatNV12, sampleCount: 1}
		if hr := d.device.call(vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&d.tex))); failed(hr) {
			return fmt.Errorf("cannot create texture: 0x%08x", uint32(hr))
		}

		desc.usage, desc.cpuAccessFlags = d3dUsageStaging, d3dCPUAccessWrite
		if hr := d.device.call(vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&d.staging))); failed(hr) {
			return fmt.Errorf("cannot create staging texture: 0x%08x", uint32(hr))
		}

		d.texW, d.texH = w, h
		d.loaded = false
	}

	if d.inView == nil {
		view := d3dVPInputViewDesc{viewDimension: 1}
		if hr := d.vdev.call(vtVideoCreateInputView, uintptr(unsafe.Pointer(d.tex)), uintptr(unsafe.Pointer(d.enum)),
			uintptr(unsafe.Pointer(&view)), uintptr(unsafe.Pointer(&d.inView))); failed(hr) {
			return fmt.Errorf("cannot create input view: 0x%08x", uint32(hr))
		}
	}

	return nil
}

// upload copies f into the NV12 texture through the staging texture.
func (d *d3dVideo) upload(f *Frame, luma []byte) error {
	var m d3dMapped
	if hr := d.context.call(vtContextMap, uintptr(unsafe.Pointer(d.staging)), 0, d3dMapWrite, 0, uintptr(unsafe.Pointer(&m))); failed(hr) {
		return fmt.Errorf("cannot map texture: 0x%08x", uint32(hr))
	}

	pitch := int(m.rowPitch)
	dst := unsafe.Slice((*byte)(m.data), pitch*d.texH*3/2)
	copyNV12(dst, pitch, pitch*d.texH, d.texW, d.texH, f.YCbCr, f.OSD, luma)

	d.context.call(vtContextUnmap, uintptr(unsafe.Pointer(d.staging)), 0)
	d.context.call(vtContextCopyResource, uintptr(unsafe.Pointer(d.tex)), uintptr(unsafe.Pointer(d.staging)))
	d.loaded = true

	return nil
}

func (d *d3dVideo) setColor(f *Frame) {
	if d.vctx1 != nil {
		cs := uintptr(dxgiColorYCbCrStudioP601)
		switch f.Matrix {
		case 709:
			cs = dxgiColorYCbCrStudioP709
		case 2020:
			cs = dxgiColorYCbCrStudioP2020
		}
		if f.FullRange {
			cs++
		}
		d.vctx1.call(vtVPSetStreamColorSpace1, uintptr(unsafe.Pointer(d.proc)), 0, cs)
		d.vctx1.call(vtVPSetOutputColorSpace1, uintptr(unsafe.Pointer(d.proc)), dxgiColorRGBFullP709)

		return
	}

	cs := uint32(d3dVPNominalLimited)
	if f.FullRange {
		cs = d3dVPNominalFull
	}
	if f.Matrix == 709 {
		cs |= d3dVPMatrix709
	}
	d.vctx.call(vtVPSetStreamColorSpace, uintptr(unsafe.Pointer(d.proc)), 0, uintptr(unsafe.Pointer(&cs)))
	out := uint32(0)
	d.vctx.call(vtVPSetOutputColorSpace, uintptr(unsafe.Pointer(d.proc)), uintptr(unsafe.Pointer(&out)))
}

// show converts and scales f into the swap chain, aspect fitted on bg, and reports whether it waited for a vblank.
func (d *d3dVideo) show(hwnd win.HWND, w, h int, f *Frame, bg [4]float32, luma []byte, upload, sync bool) (bool, error) {
	if w <= 0 || h <= 0 {
		return false, nil
	}

	sw, sh := f.Rect.Dx(), f.Rect.Dy()
	if err := d.ensureSwap(hwnd, w, h); err != nil {
		return false, err
	}
	if err := d.ensureProcessor(sw, sh, w, h); err != nil {
		return false, err
	}
	if err := d.ensureTextures((sw+1)&^1, (sh+1)&^1); err != nil {
		return false, err
	}

	if upload || !d.loaded {
		if err := d.upload(f, luma); err != nil {
			return false, err
		}
	}

	if d.outView == nil {
		var buf *comObject
		if hr := d.swap.call(vtSwapGetBuffer, 0, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&buf))); failed(hr) {
			return false, fmt.Errorf("cannot get back buffer: 0x%08x", uint32(hr))
		}
		view := d3dVPOutputViewDesc{viewDimension: 1}
		hr := d.vdev.call(vtVideoCreateOutputView, uintptr(unsafe.Pointer(buf)), uintptr(unsafe.Pointer(d.enum)),
			uintptr(unsafe.Pointer(&view)), uintptr(unsafe.Pointer(&d.outView)))
		release(&buf)
		if failed(hr) {
			return false, fmt.Errorf("cannot create output view: 0x%08x", uint32(hr))
		}
	}

	dw, dh := f.displaySize()
	r := fitImage(w, h, 0, dw, dh)
	proc := uintptr(unsafe.Pointer(d.proc))
	full := win.RECT{Right: int32(w), Bottom: int32(h)}
	src := win.RECT{Right: int32(sw), Bottom: int32(sh)}
	dst := win.RECT{Left: int32(r.Min.X), Top: int32(r.Min.Y), Right: int32(r.Max.X), Bottom: int32(r.Max.Y)}

	d.vctx.call(vtVPSetOutputTargetRect, proc, 1, uintptr(unsafe.Pointer(&full)))
	d.vctx.call(vtVPSetOutputBackground, proc, 0, uintptr(unsafe.Pointer(&bg)))
	d.vctx.call(vtVPSetStreamFrameFormat, proc, 0, 0)
	d.vctx.call(vtVPSetStreamAutoProcessing, proc, 0, 0)
	d.vctx.call(vtVPSetStreamSourceRect, proc, 0, 1, uintptr(unsafe.Pointer(&src)))
	d.vctx.call(vtVPSetStreamDestRect, proc, 0, 1, uintptr(unsafe.Pointer(&dst)))
	d.setColor(f)

	stream := d3dVPStream{enable: 1, inputSurface: d.inView}
	if hr := d.vctx.call(vtVPBlt, proc, uintptr(unsafe.Pointer(d.outView)), 0, 1, uintptr(unsafe.Pointer(&stream))); failed(hr) {
		return false, fmt.Errorf("cannot blit frame: 0x%08x", uint32(hr))
	}

	interval := uintptr(0)
	if sync {
		interval = 1
	}
	hr := d.swap.call(vtSwapPresent, interval, 0)
	if failed(hr) {
		return false, fmt.Errorf("cannot present: 0x%08x", uint32(hr))
	}

	return sync && uint32(hr) != dxgiStatusOccluded, nil
}
