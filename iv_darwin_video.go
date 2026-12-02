//go:build darwin && !x11

package iv

import (
	"fmt"
	"image"
	"sync"
	"unsafe"
)

const (
	cvPixelFormat420v = 0x34323076
	cvPixelFormat420f = 0x34323066

	cvAttachmentShouldPropagate = 1
	cfNumberSInt32Type          = 3
	cfNumberFloat64Type         = 6

	nsViewSizable = 2 | 16

	avRenderingFailed = 2
)

var (
	selInitWithFrame       = sel("initWithFrame:")
	selSetWantsLayer       = sel("setWantsLayer:")
	selSetAutoresizingMask = sel("setAutoresizingMask:")
	selAddSubview          = sel("addSubview:")
	selAddSublayer         = sel("addSublayer:")
	selLayer               = sel("layer")
	selBounds              = sel("bounds")
	selSetFrame            = sel("setFrame:")
	selSetHidden           = sel("setHidden:")
	selSetVideoGravity     = sel("setVideoGravity:")
	selRemoveFromSuperview = sel("removeFromSuperview")
	selFlush               = sel("flush")
	selEnqueueSampleBuffer = sel("enqueueSampleBuffer:")
	selStatus              = sel("status")
	selFlushAndRemoveImage = sel("flushAndRemoveImage")
)

type cmTime struct {
	value     int64
	timescale int32
	flags     uint32
	epoch     int64
}

type cmSampleTiming struct {
	duration, presentation, decode cmTime
}

var (
	avOnce sync.Once
	avErr  error

	cvPoolCreate, cvPoolCreateBuffer, cvPoolRelease, cvLockBase, cvUnlockBase     uintptr
	cvPlaneBase, cvPlanePitch, cvPlaneHeight, cvSetAttachment                     uintptr
	cvWidth, cvHeight, cvExtended                                                 uintptr
	cmFormatForImage, cmSampleForImage, cmSampleAttachment                        uintptr
	cfArrayValue, cfDictCreate, cfDictSet, cfNumberCreate, cfRelease, cgColorSRGB uintptr
	clsDisplayLayer                                                               uintptr

	kPixelFormatType, kWidth, kHeight, kIOSurfaceProperties   uintptr
	kMatrix, kMatrix601, kMatrix709, kMatrix2020              uintptr
	kDisplayImmediately, kBooleanTrue                         uintptr
	kAspect, kAspectH, kAspectV                               uintptr
	kAperture, kApertureW, kApertureH, kApertureX, kApertureY uintptr
	kDictKeyCallBacks, kDictValueCallBacks                    uintptr
	kGravityResizeAspect                                      uintptr
)

func loadAVFoundation() error {
	avOnce.Do(func() { blocked(loadAV) })

	return avErr
}

func loadAV() {
	libs := map[string]uintptr{}
	for _, name := range []string{"CoreVideo", "CoreMedia", "CoreFoundation", "CoreGraphics", "AVFoundation"} {
		if libs[name] = dlopen("/System/Library/Frameworks/" + name + ".framework/" + name); libs[name] == 0 {
			avErr = fmt.Errorf("cannot load %s", name)
			return
		}
	}

	cv, cm, cf, cg, av := libs["CoreVideo"], libs["CoreMedia"], libs["CoreFoundation"], libs["CoreGraphics"], libs["AVFoundation"]

	for _, s := range []struct {
		lib  uintptr
		name string
		out  *uintptr
		data bool
	}{
		{cv, "CVPixelBufferPoolCreate", &cvPoolCreate, false},
		{cv, "CVPixelBufferPoolCreatePixelBuffer", &cvPoolCreateBuffer, false},
		{cv, "CVPixelBufferPoolRelease", &cvPoolRelease, false},
		{cv, "CVPixelBufferLockBaseAddress", &cvLockBase, false},
		{cv, "CVPixelBufferUnlockBaseAddress", &cvUnlockBase, false},
		{cv, "CVPixelBufferGetBaseAddressOfPlane", &cvPlaneBase, false},
		{cv, "CVPixelBufferGetBytesPerRowOfPlane", &cvPlanePitch, false},
		{cv, "CVPixelBufferGetHeightOfPlane", &cvPlaneHeight, false},
		{cv, "CVPixelBufferGetWidth", &cvWidth, false},
		{cv, "CVPixelBufferGetHeight", &cvHeight, false},
		{cv, "CVPixelBufferGetExtendedPixels", &cvExtended, false},
		{cv, "CVBufferSetAttachment", &cvSetAttachment, false},
		{cm, "CMVideoFormatDescriptionCreateForImageBuffer", &cmFormatForImage, false},
		{cm, "CMSampleBufferCreateReadyWithImageBuffer", &cmSampleForImage, false},
		{cm, "CMSampleBufferGetSampleAttachmentsArray", &cmSampleAttachment, false},
		{cf, "CFArrayGetValueAtIndex", &cfArrayValue, false},
		{cf, "CFDictionaryCreateMutable", &cfDictCreate, false},
		{cf, "CFDictionarySetValue", &cfDictSet, false},
		{cf, "CFNumberCreate", &cfNumberCreate, false},
		{cf, "CFRelease", &cfRelease, false},
		{cg, "CGColorCreateSRGB", &cgColorSRGB, false},
		{cf, "kCFTypeDictionaryKeyCallBacks", &kDictKeyCallBacks, false},
		{cf, "kCFTypeDictionaryValueCallBacks", &kDictValueCallBacks, false},
		{cv, "kCVPixelBufferPixelFormatTypeKey", &kPixelFormatType, true},
		{cv, "kCVPixelBufferWidthKey", &kWidth, true},
		{cv, "kCVPixelBufferHeightKey", &kHeight, true},
		{cv, "kCVPixelBufferIOSurfacePropertiesKey", &kIOSurfaceProperties, true},
		{cv, "kCVImageBufferYCbCrMatrixKey", &kMatrix, true},
		{cv, "kCVImageBufferYCbCrMatrix_ITU_R_601_4", &kMatrix601, true},
		{cv, "kCVImageBufferYCbCrMatrix_ITU_R_709_2", &kMatrix709, true},
		{cv, "kCVImageBufferYCbCrMatrix_ITU_R_2020", &kMatrix2020, true},
		{cv, "kCVImageBufferPixelAspectRatioKey", &kAspect, true},
		{cv, "kCVImageBufferPixelAspectRatioHorizontalSpacingKey", &kAspectH, true},
		{cv, "kCVImageBufferPixelAspectRatioVerticalSpacingKey", &kAspectV, true},
		{cv, "kCVImageBufferCleanApertureKey", &kAperture, true},
		{cv, "kCVImageBufferCleanApertureWidthKey", &kApertureW, true},
		{cv, "kCVImageBufferCleanApertureHeightKey", &kApertureH, true},
		{cv, "kCVImageBufferCleanApertureHorizontalOffsetKey", &kApertureX, true},
		{cv, "kCVImageBufferCleanApertureVerticalOffsetKey", &kApertureY, true},
		{cm, "kCMSampleAttachmentKey_DisplayImmediately", &kDisplayImmediately, true},
		{cf, "kCFBooleanTrue", &kBooleanTrue, true},
		{av, "AVLayerVideoGravityResizeAspect", &kGravityResizeAspect, true},
	} {
		addr := dlsym(s.lib, s.name)
		if addr == 0 {
			avErr = fmt.Errorf("cannot find %s", s.name)
			return
		}

		*s.out = addr
		if s.data {
			*s.out = *(*uintptr)(pointer(addr))
		}
	}

	if clsDisplayLayer = class("AVSampleBufferDisplayLayer"); clsDisplayLayer == 0 {
		avErr = fmt.Errorf("cannot find class AVSampleBufferDisplayLayer")
	}
}

// avVideo shows frames through an AVSampleBufferDisplayLayer, which converts and scales them on the GPU.
type avVideo struct {
	view, layer uintptr
	pool        uintptr
	poolW       int
	poolH       int
	poolFormat  uint32
	on, direct  bool
	broken      bool
}

// open adds a hidden layer-backed view over the image view, holding the display layer.
func (a *avVideo) open(parent uintptr, bg [3]float64) bool {
	if a.broken {
		return false
	}
	if a.layer != 0 {
		return true
	}

	if err := loadAVFoundation(); err != nil {
		a.broken = true
		return false
	}

	c := msgRect(parent, selBounds)
	bounds := c.callRect()

	c = msg(send(clsNSView, selAlloc), selInitWithFrame)
	c.rect(bounds)
	a.view = c.call()
	send(a.view, selSetWantsLayer, 1)
	send(a.view, selSetAutoresizingMask, nsViewSizable)
	send(a.view, selSetHidden, 1)
	send(parent, selAddSubview, a.view)

	a.layer = send(send(clsDisplayLayer, selAlloc), selInit)
	if a.layer == 0 {
		a.fail()
		return false
	}
	send(a.layer, selSetVideoGravity, kGravityResizeAspect)

	c = cfunc(cgColorSRGB)
	c.float(bg[0])
	c.float(bg[1])
	c.float(bg[2])
	c.float(1)
	color := c.call()
	send(a.layer, selSetBackgroundColor, color)
	call(cfRelease, color)

	c = msgRect(a.view, selBounds)
	bounds = c.callRect()
	c = msg(a.layer, selSetFrame)
	c.rect(bounds)
	c.call()

	send(a.layer, selSetAutoresizingMask, nsViewSizable)
	send(send(a.view, selLayer), selAddSublayer, a.layer)

	return true
}

func (a *avVideo) usable(f *Frame) bool {
	return f.YCbCr != nil && !f.rgbCoded() && !f.Rect.Empty() && f.SubsampleRatio == image.YCbCrSubsampleRatio420 && (f.Rect.Min.X|f.Rect.Min.Y)&1 == 0
}

// numberDict returns a new CFDictionary mapping each key to a CFNumber.
func numberDict[T int32 | float64](keys []uintptr, values []T) uintptr {
	typ := uintptr(cfNumberSInt32Type)
	if _, ok := any(values[0]).(float64); ok {
		typ = cfNumberFloat64Type
	}

	d := call(cfDictCreate, 0, 0, kDictKeyCallBacks, kDictValueCallBacks)
	for i, k := range keys {
		n := call(cfNumberCreate, 0, typ, uintptr(unsafe.Pointer(&values[i])))
		call(cfDictSet, d, k, n)
		call(cfRelease, n)
	}
	keep(values)

	return d
}

func (a *avVideo) ensurePool(w, h int, format uint32) error {
	if a.pool != 0 && a.poolW == w && a.poolH == h && a.poolFormat == format {
		return nil
	}

	if a.pool != 0 {
		call(cvPoolRelease, a.pool)
		a.pool = 0
	}

	attrs := numberDict([]uintptr{kPixelFormatType, kWidth, kHeight}, []int32{int32(format), int32(w), int32(h)})
	if attrs == 0 {
		return fmt.Errorf("cannot create pixel buffer attributes")
	}
	defer func() { call(cfRelease, attrs) }()

	surface := call(cfDictCreate, 0, 0, kDictKeyCallBacks, kDictValueCallBacks)
	call(cfDictSet, attrs, kIOSurfaceProperties, surface)
	call(cfRelease, surface)

	if r := int32(call(cvPoolCreate, 0, 0, attrs, uintptr(unsafe.Pointer(&a.pool)))); r != 0 || a.pool == 0 {
		a.pool = 0
		return fmt.Errorf("cannot create pixel buffer pool: %d", r)
	}

	a.poolW, a.poolH, a.poolFormat = w, h, format

	return nil
}

// show copies f into a pixel buffer from the pool and enqueues it for display at the next refresh.
func (a *avVideo) show(f *Frame, luma []byte) error {
	format := uint32(cvPixelFormat420v)
	if f.FullRange {
		format = cvPixelFormat420f
	}

	w, h := (f.Rect.Dx()+1)&^1, (f.Rect.Dy()+1)&^1
	if err := a.ensurePool(w, h, format); err != nil {
		return err
	}

	var buf uintptr
	if r := int32(call(cvPoolCreateBuffer, 0, a.pool, uintptr(unsafe.Pointer(&buf)))); r != 0 || buf == 0 {
		return fmt.Errorf("cannot create pixel buffer: %d", r)
	}
	defer func() { call(cfRelease, buf) }()

	if r := int32(call(cvLockBase, buf, 0)); r != 0 {
		return fmt.Errorf("cannot lock pixel buffer: %d", r)
	}
	ypitch, uvpitch := int(call(cvPlanePitch, buf, 0)), int(call(cvPlanePitch, buf, 1))
	dy := unsafe.Slice((*byte)(pointer(call(cvPlaneBase, buf, 0))), ypitch*int(call(cvPlaneHeight, buf, 0)))
	duv := unsafe.Slice((*byte)(pointer(call(cvPlaneBase, buf, 1))), uvpitch*int(call(cvPlaneHeight, buf, 1)))
	copyNV12Planes(dy, ypitch, duv, uvpitch, w, h, f.YCbCr, f.OSD, luma)
	call(cvUnlockBase, buf, 0)

	a.direct = false

	return a.enqueue(f, buf, w, h, 0, 0)
}

// showBuffer enqueues the pixel buffer of f.Buffer itself.
func (a *avVideo) showBuffer(f *Frame) error {
	b := f.Buffer
	a.direct = true

	var e [4]uintptr
	call(cvExtended, b.Image, uintptr(unsafe.Pointer(&e[0])), uintptr(unsafe.Pointer(&e[1])), uintptr(unsafe.Pointer(&e[2])), uintptr(unsafe.Pointer(&e[3])))

	return a.enqueue(f, b.Image, int(call(cvWidth, b.Image)), int(call(cvHeight, b.Image)), b.X-int(e[0]), b.Y-int(e[2]))
}

func (a *avVideo) enqueue(f *Frame, buf uintptr, w, h, x, y int) error {
	matrix := kMatrix601
	switch f.Matrix {
	case 709:
		matrix = kMatrix709
	case 2020:
		matrix = kMatrix2020
	}
	call(cvSetAttachment, buf, kMatrix, matrix, cvAttachmentShouldPropagate)

	sw, sh := f.Rect.Dx(), f.Rect.Dy()
	dw, dh := f.displaySize()
	aspect := numberDict([]uintptr{kAspectH, kAspectV}, []int32{int32(dw * sh), int32(dh * sw)})
	call(cvSetAttachment, buf, kAspect, aspect, cvAttachmentShouldPropagate)
	call(cfRelease, aspect)
	aperture := numberDict([]uintptr{kApertureW, kApertureH, kApertureX, kApertureY},
		[]float64{float64(sw), float64(sh), float64(2*x+sw-w) / 2, float64(2*y+sh-h) / 2})
	call(cvSetAttachment, buf, kAperture, aperture, cvAttachmentShouldPropagate)
	call(cfRelease, aperture)

	var desc uintptr
	if r := int32(call(cmFormatForImage, 0, buf, uintptr(unsafe.Pointer(&desc)))); r != 0 || desc == 0 {
		return fmt.Errorf("cannot create format description: %d", r)
	}
	defer func() { call(cfRelease, desc) }()

	var timing cmSampleTiming
	var sample uintptr
	if r := int32(call(cmSampleForImage, 0, buf, desc, uintptr(unsafe.Pointer(&timing)), uintptr(unsafe.Pointer(&sample)))); r != 0 || sample == 0 {
		return fmt.Errorf("cannot create sample buffer: %d", r)
	}
	defer func() { call(cfRelease, sample) }()

	if arr := call(cmSampleAttachment, sample, 1); arr != 0 {
		call(cfDictSet, call(cfArrayValue, arr, 0), kDisplayImmediately, kBooleanTrue)
	}

	if !a.on {
		send(a.view, selSetHidden, 0)
		a.on = true
	}
	if int(send(a.layer, selStatus)) == avRenderingFailed {
		send(a.layer, selFlush)
	}
	send(a.layer, selEnqueueSampleBuffer, sample)

	if int(send(a.layer, selStatus)) == avRenderingFailed {
		return fmt.Errorf("display layer failed")
	}

	return nil
}

func (a *avVideo) hide() {
	if !a.on {
		return
	}

	send(a.layer, selFlushAndRemoveImage)
	send(a.view, selSetHidden, 1)
	a.on = false
}

func (a *avVideo) free() {
	a.hide()
	if a.pool != 0 {
		call(cvPoolRelease, a.pool)
		a.pool = 0
	}
	if a.layer != 0 {
		send(a.layer, selRelease)
		a.layer = 0
	}
	if a.view != 0 {
		send(a.view, selRemoveFromSuperview)
		send(a.view, selRelease)
		a.view = 0
	}
}

// fail releases the layer path and leaves frames to the image view from now on.
func (a *avVideo) fail() {
	a.free()
	a.broken = true
}
