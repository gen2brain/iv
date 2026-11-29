//go:build darwin && !x11

package iv

import (
	"fmt"
	"image"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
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
	selInitWithFrame       = objc.RegisterName("initWithFrame:")
	selSetWantsLayer       = objc.RegisterName("setWantsLayer:")
	selSetAutoresizingMask = objc.RegisterName("setAutoresizingMask:")
	selAddSubview          = objc.RegisterName("addSubview:")
	selAddSublayer         = objc.RegisterName("addSublayer:")
	selLayer               = objc.RegisterName("layer")
	selBounds              = objc.RegisterName("bounds")
	selSetFrame            = objc.RegisterName("setFrame:")
	selSetHidden           = objc.RegisterName("setHidden:")
	selSetVideoGravity     = objc.RegisterName("setVideoGravity:")
	selRemoveFromSuperview = objc.RegisterName("removeFromSuperview")
	selFlush               = objc.RegisterName("flush")
	selEnqueueSampleBuffer = objc.RegisterName("enqueueSampleBuffer:")
	selStatus              = objc.RegisterName("status")
	selFlushAndRemoveImage = objc.RegisterName("flushAndRemoveImage")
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

	cvPoolCreate       func(alloc, poolAttrs, bufferAttrs uintptr, pool *uintptr) int32
	cvPoolCreateBuffer func(alloc, pool uintptr, buf *uintptr) int32
	cvPoolRelease      func(pool uintptr)
	cvLockBase         func(buf uintptr, flags uint64) int32
	cvUnlockBase       func(buf uintptr, flags uint64) int32
	cvPlaneBase        func(buf uintptr, plane uint) unsafe.Pointer
	cvPlanePitch       func(buf uintptr, plane uint) uint
	cvPlaneHeight      func(buf uintptr, plane uint) uint
	cvSetAttachment    func(buf, key, value uintptr, mode uint32)

	cmFormatForImage   func(alloc, buf uintptr, desc *uintptr) int32
	cmSampleForImage   func(alloc, buf, desc uintptr, timing *cmSampleTiming, sample *uintptr) int32
	cmSampleAttachment func(sample uintptr, create bool) uintptr

	cfArrayValue      func(arr uintptr, i int) uintptr
	cfDictCreate      func(alloc uintptr, capacity int, keys, values uintptr) uintptr
	cfDictSet         func(dict, key, value uintptr)
	cfNumberCreate    func(alloc uintptr, typ int, value unsafe.Pointer) uintptr
	cfRelease         func(obj uintptr)
	cgColorCreateSRGB func(r, g, b, a float64) uintptr

	kPixelFormatType, kWidth, kHeight, kIOSurfaceProperties   uintptr
	kMatrix, kMatrix601, kMatrix709, kMatrix2020              uintptr
	kDisplayImmediately, kBooleanTrue                         uintptr
	kAspect, kAspectH, kAspectV                               uintptr
	kAperture, kApertureW, kApertureH, kApertureX, kApertureY uintptr
	kDictKeyCallBacks, kDictValueCallBacks                    uintptr
	kGravityResizeAspect                                      uintptr
)

// dataSymbol returns the value of a global pointer variable exported by lib.
func dataSymbol(lib uintptr, name string, out *uintptr) error {
	addr, err := purego.Dlsym(lib, name)
	if err != nil {
		return err
	}
	*out = **(**uintptr)(unsafe.Pointer(&addr))

	return nil
}

func loadAVFoundation() error {
	avOnce.Do(func() {
		open := func(name string) uintptr {
			if avErr != nil {
				return 0
			}
			lib, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_GLOBAL|purego.RTLD_LAZY)
			if err != nil {
				avErr = err
			}
			return lib
		}

		cv, cm, cf, cg := open("CoreVideo"), open("CoreMedia"), open("CoreFoundation"), open("CoreGraphics")
		av := open("AVFoundation")
		if avErr != nil {
			return
		}

		purego.RegisterLibFunc(&cvPoolCreate, cv, "CVPixelBufferPoolCreate")
		purego.RegisterLibFunc(&cvPoolCreateBuffer, cv, "CVPixelBufferPoolCreatePixelBuffer")
		purego.RegisterLibFunc(&cvPoolRelease, cv, "CVPixelBufferPoolRelease")
		purego.RegisterLibFunc(&cvLockBase, cv, "CVPixelBufferLockBaseAddress")
		purego.RegisterLibFunc(&cvUnlockBase, cv, "CVPixelBufferUnlockBaseAddress")
		purego.RegisterLibFunc(&cvPlaneBase, cv, "CVPixelBufferGetBaseAddressOfPlane")
		purego.RegisterLibFunc(&cvPlanePitch, cv, "CVPixelBufferGetBytesPerRowOfPlane")
		purego.RegisterLibFunc(&cvPlaneHeight, cv, "CVPixelBufferGetHeightOfPlane")
		purego.RegisterLibFunc(&cvSetAttachment, cv, "CVBufferSetAttachment")
		purego.RegisterLibFunc(&cmFormatForImage, cm, "CMVideoFormatDescriptionCreateForImageBuffer")
		purego.RegisterLibFunc(&cmSampleForImage, cm, "CMSampleBufferCreateReadyWithImageBuffer")
		purego.RegisterLibFunc(&cmSampleAttachment, cm, "CMSampleBufferGetSampleAttachmentsArray")
		purego.RegisterLibFunc(&cfArrayValue, cf, "CFArrayGetValueAtIndex")
		purego.RegisterLibFunc(&cfDictCreate, cf, "CFDictionaryCreateMutable")
		purego.RegisterLibFunc(&cfDictSet, cf, "CFDictionarySetValue")
		purego.RegisterLibFunc(&cfNumberCreate, cf, "CFNumberCreate")
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterLibFunc(&cgColorCreateSRGB, cg, "CGColorCreateSRGB")

		for _, s := range []struct {
			lib  uintptr
			name string
			out  *uintptr
		}{
			{cv, "kCVPixelBufferPixelFormatTypeKey", &kPixelFormatType},
			{cv, "kCVPixelBufferWidthKey", &kWidth},
			{cv, "kCVPixelBufferHeightKey", &kHeight},
			{cv, "kCVPixelBufferIOSurfacePropertiesKey", &kIOSurfaceProperties},
			{cv, "kCVImageBufferYCbCrMatrixKey", &kMatrix},
			{cv, "kCVImageBufferYCbCrMatrix_ITU_R_601_4", &kMatrix601},
			{cv, "kCVImageBufferYCbCrMatrix_ITU_R_709_2", &kMatrix709},
			{cv, "kCVImageBufferYCbCrMatrix_ITU_R_2020", &kMatrix2020},
			{cv, "kCVImageBufferPixelAspectRatioKey", &kAspect},
			{cv, "kCVImageBufferPixelAspectRatioHorizontalSpacingKey", &kAspectH},
			{cv, "kCVImageBufferPixelAspectRatioVerticalSpacingKey", &kAspectV},
			{cv, "kCVImageBufferCleanApertureKey", &kAperture},
			{cv, "kCVImageBufferCleanApertureWidthKey", &kApertureW},
			{cv, "kCVImageBufferCleanApertureHeightKey", &kApertureH},
			{cv, "kCVImageBufferCleanApertureHorizontalOffsetKey", &kApertureX},
			{cv, "kCVImageBufferCleanApertureVerticalOffsetKey", &kApertureY},
			{cm, "kCMSampleAttachmentKey_DisplayImmediately", &kDisplayImmediately},
			{cf, "kCFBooleanTrue", &kBooleanTrue},
			{av, "AVLayerVideoGravityResizeAspect", &kGravityResizeAspect},
		} {
			if err := dataSymbol(s.lib, s.name, s.out); err != nil {
				avErr = err
				return
			}
		}

		var err error
		if kDictKeyCallBacks, err = purego.Dlsym(cf, "kCFTypeDictionaryKeyCallBacks"); err != nil {
			avErr = err
			return
		}
		if kDictValueCallBacks, err = purego.Dlsym(cf, "kCFTypeDictionaryValueCallBacks"); err != nil {
			avErr = err
		}
	})

	return avErr
}

// avVideo shows frames through an AVSampleBufferDisplayLayer, which converts and scales them on the GPU.
type avVideo struct {
	view, layer objc.ID
	pool        uintptr
	poolW       int
	poolH       int
	poolFormat  uint32
	on          bool
	broken      bool
}

// open adds a hidden layer-backed view over the image view, holding the display layer.
func (a *avVideo) open(parent objc.ID, bg [3]float64) bool {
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

	bounds := objc.Send[NSRect](parent, selBounds)
	a.view = objc.ID(objc.GetClass("NSView")).Send(selAlloc).Send(selInitWithFrame, bounds)
	a.view.Send(selSetWantsLayer, true)
	a.view.Send(selSetAutoresizingMask, uint(nsViewSizable))
	a.view.Send(selSetHidden, true)
	parent.Send(selAddSubview, a.view)

	a.layer = objc.ID(objc.GetClass("AVSampleBufferDisplayLayer")).Send(selAlloc).Send(selInit)
	if a.layer == 0 {
		a.fail()
		return false
	}
	a.layer.Send(selSetVideoGravity, objc.ID(kGravityResizeAspect))
	color := cgColorCreateSRGB(bg[0], bg[1], bg[2], 1)
	a.layer.Send(selSetBackgroundColor, color)
	cfRelease(color)
	a.layer.Send(selSetFrame, objc.Send[NSRect](a.view, selBounds))
	a.layer.Send(selSetAutoresizingMask, uint(nsViewSizable))
	a.view.Send(selLayer).Send(selAddSublayer, a.layer)

	return true
}

func (a *avVideo) usable(f *Frame) bool {
	return f.YCbCr != nil && !f.Rect.Empty() && f.SubsampleRatio == image.YCbCrSubsampleRatio420 && (f.Rect.Min.X|f.Rect.Min.Y)&1 == 0
}

// numberDict returns a new CFDictionary mapping each key to a CFNumber.
func numberDict[T int32 | float64](keys []uintptr, values []T) uintptr {
	typ := cfNumberSInt32Type
	if _, ok := any(values[0]).(float64); ok {
		typ = cfNumberFloat64Type
	}

	d := cfDictCreate(0, 0, kDictKeyCallBacks, kDictValueCallBacks)
	for i, k := range keys {
		n := cfNumberCreate(0, typ, unsafe.Pointer(&values[i]))
		cfDictSet(d, k, n)
		cfRelease(n)
	}

	return d
}

func (a *avVideo) ensurePool(w, h int, format uint32) error {
	if a.pool != 0 && a.poolW == w && a.poolH == h && a.poolFormat == format {
		return nil
	}

	if a.pool != 0 {
		cvPoolRelease(a.pool)
		a.pool = 0
	}

	attrs := numberDict([]uintptr{kPixelFormatType, kWidth, kHeight}, []int32{int32(format), int32(w), int32(h)})
	if attrs == 0 {
		return fmt.Errorf("cannot create pixel buffer attributes")
	}
	defer cfRelease(attrs)

	surface := cfDictCreate(0, 0, kDictKeyCallBacks, kDictValueCallBacks)
	cfDictSet(attrs, kIOSurfaceProperties, surface)
	cfRelease(surface)

	if r := cvPoolCreate(0, 0, attrs, &a.pool); r != 0 || a.pool == 0 {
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
	if r := cvPoolCreateBuffer(0, a.pool, &buf); r != 0 || buf == 0 {
		return fmt.Errorf("cannot create pixel buffer: %d", r)
	}
	defer cfRelease(buf)

	if r := cvLockBase(buf, 0); r != 0 {
		return fmt.Errorf("cannot lock pixel buffer: %d", r)
	}
	ypitch, uvpitch := int(cvPlanePitch(buf, 0)), int(cvPlanePitch(buf, 1))
	dy := unsafe.Slice((*byte)(cvPlaneBase(buf, 0)), ypitch*int(cvPlaneHeight(buf, 0)))
	duv := unsafe.Slice((*byte)(cvPlaneBase(buf, 1)), uvpitch*int(cvPlaneHeight(buf, 1)))
	copyNV12Planes(dy, ypitch, duv, uvpitch, w, h, f.YCbCr, f.OSD, luma)
	cvUnlockBase(buf, 0)

	matrix := kMatrix601
	switch f.Matrix {
	case 709:
		matrix = kMatrix709
	case 2020:
		matrix = kMatrix2020
	}
	cvSetAttachment(buf, kMatrix, matrix, cvAttachmentShouldPropagate)

	sw, sh := f.Rect.Dx(), f.Rect.Dy()
	dw, dh := f.displaySize()
	aspect := numberDict([]uintptr{kAspectH, kAspectV}, []int32{int32(dw * sh), int32(dh * sw)})
	cvSetAttachment(buf, kAspect, aspect, cvAttachmentShouldPropagate)
	cfRelease(aspect)
	aperture := numberDict([]uintptr{kApertureW, kApertureH, kApertureX, kApertureY},
		[]float64{float64(sw), float64(sh), -float64(w-sw) / 2, -float64(h-sh) / 2})
	cvSetAttachment(buf, kAperture, aperture, cvAttachmentShouldPropagate)
	cfRelease(aperture)

	var desc uintptr
	if r := cmFormatForImage(0, buf, &desc); r != 0 || desc == 0 {
		return fmt.Errorf("cannot create format description: %d", r)
	}
	defer cfRelease(desc)

	var timing cmSampleTiming
	var sample uintptr
	if r := cmSampleForImage(0, buf, desc, &timing, &sample); r != 0 || sample == 0 {
		return fmt.Errorf("cannot create sample buffer: %d", r)
	}
	defer cfRelease(sample)

	if arr := cmSampleAttachment(sample, true); arr != 0 {
		cfDictSet(cfArrayValue(arr, 0), kDisplayImmediately, kBooleanTrue)
	}

	if !a.on {
		a.view.Send(selSetHidden, false)
		a.on = true
	}
	if objc.Send[int](a.layer, selStatus) == avRenderingFailed {
		a.layer.Send(selFlush)
	}
	a.layer.Send(selEnqueueSampleBuffer, sample)

	if objc.Send[int](a.layer, selStatus) == avRenderingFailed {
		return fmt.Errorf("display layer failed")
	}

	return nil
}

func (a *avVideo) hide() {
	if !a.on {
		return
	}

	a.layer.Send(selFlushAndRemoveImage)
	a.view.Send(selSetHidden, true)
	a.on = false
}

func (a *avVideo) free() {
	a.hide()
	if a.pool != 0 {
		cvPoolRelease(a.pool)
		a.pool = 0
	}
	if a.layer != 0 {
		a.layer.Send(selRelease)
		a.layer = 0
	}
	if a.view != 0 {
		a.view.Send(selRemoveFromSuperview)
		a.view.Send(selRelease)
		a.view = 0
	}
}

// fail releases the layer path and leaves frames to the image view from now on.
func (a *avVideo) fail() {
	a.free()
	a.broken = true
}
