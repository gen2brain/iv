//go:build darwin && !x11

package iv

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

type NSPoint struct {
	X, Y float64
}

type NSSize struct {
	Width, Height float64
}

type NSRect struct {
	Origin NSPoint
	Size   NSSize
}

const (
	nsApplicationActivationPolicyRegular = 0
	nsWindowStyleMaskTitled              = 1 << 0
	nsWindowStyleMaskClosable            = 1 << 1
	nsWindowStyleMaskMiniaturizable      = 1 << 2
	nsWindowStyleMaskResizable           = 1 << 3
	nsBackingStoreBuffered               = 2

	nsImageScaleNone   = 2
	nsImageScaleFit    = 3
	nsImageAlignCenter = 0
	nsImageCacheNever  = 3

	nsEventMaskAny = ^uintptr(0)

	nsEventTypeLeftMouseDown  = 1
	nsEventTypeLeftMouseUp    = 2
	nsEventTypeRightMouseDown = 3
	nsEventTypeRightMouseUp   = 4
	nsEventTypeMouseMoved     = 5
	nsEventTypeKeyDown        = 10
	nsEventTypeKeyUp          = 11
	nsEventTypeFlagsChanged   = 12
	nsEventTypeScrollWheel    = 22
	nsEventTypeOtherMouseDown = 25
	nsEventTypeOtherMouseUp   = 26

	nsEventTypeApplicationDefined = 15

	nsEventModifierFlagShift   = 1 << 17
	nsEventModifierFlagControl = 1 << 18
	nsEventModifierFlagOption  = 1 << 19
	nsEventModifierFlagCommand = 1 << 20
)

var (
	selSharedApplication     = sel("sharedApplication")
	selSetActivationPolicy   = sel("setActivationPolicy:")
	selActivateIgnoring      = sel("activateIgnoringOtherApps:")
	selFinishLaunching       = sel("finishLaunching")
	selAlloc                 = sel("alloc")
	selInit                  = sel("init")
	selNew                   = sel("new")
	selRetain                = sel("retain")
	selRelease               = sel("release")
	selInitWindow            = sel("initWithContentRect:styleMask:backing:defer:")
	selSetTitle              = sel("setTitle:")
	selMakeKeyAndOrderFront  = sel("makeKeyAndOrderFront:")
	selOrderOut              = sel("orderOut:")
	selCenter                = sel("center")
	selClose                 = sel("close")
	selSetReleasedWhenClosed = sel("setReleasedWhenClosed:")
	selSetBackgroundColor    = sel("setBackgroundColor:")
	selSetContentView        = sel("setContentView:")
	selSetDelegate           = sel("setDelegate:")
	selSetAcceptsMouseMoved  = sel("setAcceptsMouseMovedEvents:")
	selToggleFullScreen      = sel("toggleFullScreen:")
	selZoom                  = sel("zoom:")
	selSet                   = sel("set")
	selArrowCursor           = sel("arrowCursor")
	selPointingHandCursor    = sel("pointingHandCursor")
	selOpenHandCursor        = sel("openHandCursor")
	selClosedHandCursor      = sel("closedHandCursor")
	selIBeamCursor           = sel("IBeamCursor")
	selCrosshairCursor       = sel("crosshairCursor")
	selBackingScaleFactor    = sel("backingScaleFactor")
	selFrame                 = sel("frame")
	selConvertSizeToBacking  = sel("convertSizeToBacking:")
	selNextEvent             = sel("nextEventMatchingMask:untilDate:inMode:dequeue:")
	selSendEvent             = sel("sendEvent:")
	selType                  = sel("type")
	selKeyCode               = sel("keyCode")
	selModifierFlags         = sel("modifierFlags")
	selScrollingDeltaY       = sel("scrollingDeltaY")
	selLocationInWindow      = sel("locationInWindow")
	selInitWithUTF8          = sel("initWithUTF8String:")
	selDateWithInterval      = sel("dateWithTimeIntervalSinceNow:")
	selColorSRGB             = sel("colorWithSRGBRed:green:blue:alpha:")
	selSetImageScaling       = sel("setImageScaling:")
	selSetImageAlignment     = sel("setImageAlignment:")
	selSetImage              = sel("setImage:")
	selSetAppIconImage       = sel("setApplicationIconImage:")
	selSetCacheMode          = sel("setCacheMode:")
	selInitBitmap            = sel("initWithBitmapDataPlanes:pixelsWide:pixelsHigh:bitsPerSample:samplesPerPixel:hasAlpha:isPlanar:colorSpaceName:bytesPerRow:bitsPerPixel:")
	selBitmapData            = sel("bitmapData")
	selAddRepresentation     = sel("addRepresentation:")
	selInitWithSize          = sel("initWithSize:")
	selMainScreen            = sel("mainScreen")
	selWindowWillClose       = sel("windowWillClose:")
	selScreen                = sel("screen")
	selDeviceDescription     = sel("deviceDescription")
	selObjectForKey          = sel("objectForKey:")
	selUnsignedIntValue      = sel("unsignedIntValue")
	selOtherEvent            = sel("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:")
	selPostEvent             = sel("postEvent:atStart:")
	selWindowDidResize       = sel("windowDidResize:")
)

var (
	cocoaOnce sync.Once
	cocoaErr  error

	clsNSObject, clsNSApplication, clsNSWindow, clsNSColor, clsNSImageView, clsNSString uintptr
	clsNSDate, clsNSEvent, clsNSBitmapImageRep, clsNSImage, clsNSCursor, clsNSScreen    uintptr
	clsNSView, delegateClass                                                            uintptr
)

func loadCocoa() error {
	cocoaOnce.Do(func() {
		blocked(func() {
			if dlopen("/System/Library/Frameworks/Cocoa.framework/Cocoa") == 0 {
				cocoaErr = errors.New("cannot load Cocoa")
				return
			}

			for _, c := range []struct {
				out  *uintptr
				name string
			}{
				{&clsNSObject, "NSObject"},
				{&clsNSApplication, "NSApplication"},
				{&clsNSWindow, "NSWindow"},
				{&clsNSColor, "NSColor"},
				{&clsNSImageView, "NSImageView"},
				{&clsNSString, "NSString"},
				{&clsNSDate, "NSDate"},
				{&clsNSEvent, "NSEvent"},
				{&clsNSBitmapImageRep, "NSBitmapImageRep"},
				{&clsNSImage, "NSImage"},
				{&clsNSCursor, "NSCursor"},
				{&clsNSScreen, "NSScreen"},
				{&clsNSView, "NSView"},
			} {
				if *c.out = class(c.name); *c.out == 0 {
					cocoaErr = fmt.Errorf("cannot find class %s", c.name)
					return
				}
			}

			cocoaErr = registerDelegate()
		})
	})

	return cocoaErr
}

func registerDelegate() error {
	name, ivar, ivarType, types := cString("ivWindowDelegate"), cString("state"), cString("^v"), cString("v@:@")
	defer keep(name, ivar, ivarType, types)

	cls := call(fnobjc_allocateClassPair, clsNSObject, uintptr(unsafe.Pointer(&name[0])), 0)
	if cls == 0 {
		return errors.New("cannot create window delegate class")
	}

	if call(fnclass_addIvar, cls, uintptr(unsafe.Pointer(&ivar[0])), unsafe.Sizeof(uintptr(0)), 3, uintptr(unsafe.Pointer(&ivarType[0])))&0xFF == 0 ||
		call(fnclass_addMethod, cls, selWindowWillClose, fnwillClose, uintptr(unsafe.Pointer(&types[0])))&0xFF == 0 ||
		call(fnclass_addMethod, cls, selWindowDidResize, fndidResize, uintptr(unsafe.Pointer(&types[0])))&0xFF == 0 {
		return errors.New("cannot build window delegate class")
	}

	call(fnobjc_registerClassPair, cls)

	stateIvar = call(fnclass_getInstanceVariable, cls, uintptr(unsafe.Pointer(&ivar[0])))
	if stateIvar == 0 {
		return errors.New("cannot find window delegate state")
	}

	stateOffset = call(fnivar_getOffset, stateIvar)
	delegateClass = cls

	return nil
}

var (
	cvOnce        sync.Once
	cvErr         error
	cvCreate      uintptr
	cvSetDisplay  uintptr
	cvSetCallback uintptr
	cvStart       uintptr
	cvStop        uintptr
	cvRelease     uintptr
)

func loadCoreVideo() error {
	cvOnce.Do(func() {
		blocked(func() {
			lib := dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo")
			if lib == 0 {
				cvErr = errors.New("cannot load CoreVideo")
				return
			}

			for _, f := range []struct {
				out  *uintptr
				name string
			}{
				{&cvCreate, "CVDisplayLinkCreateWithActiveCGDisplays"},
				{&cvSetDisplay, "CVDisplayLinkSetCurrentCGDisplay"},
				{&cvSetCallback, "CVDisplayLinkSetOutputCallback"},
				{&cvStart, "CVDisplayLinkStart"},
				{&cvStop, "CVDisplayLinkStop"},
				{&cvRelease, "CVDisplayLinkRelease"},
			} {
				if *f.out = dlsym(lib, f.name); *f.out == 0 {
					cvErr = fmt.Errorf("cannot find %s", f.name)
					return
				}
			}
		})
	})

	return cvErr
}

func wakeEvent() uintptr {
	pool := call(fnobjc_autoreleasePoolPush)
	defer func() { call(fnobjc_autoreleasePoolPop, pool) }()

	c := msg(clsNSEvent, selOtherEvent)
	c.int(nsEventTypeApplicationDefined)
	c.point(NSPoint{})
	c.int(0)
	c.float(0)
	c.int(0)
	c.int(0)
	c.int(0)
	c.int(0)
	c.int(0)

	ev := c.call()
	if ev == 0 {
		return 0
	}

	return send(ev, selRetain)
}

func (v *View) startDisplayLink() (err error) {
	if err := loadCoreVideo(); err != nil {
		return err
	}

	blocked(func() { err = v.displayLink() })

	return err
}

func (v *View) displayLink() error {
	if v.link == 0 {
		if v.state.event == 0 {
			if v.state.event = wakeEvent(); v.state.event == 0 {
				return errors.New("cannot create wake event")
			}
		}

		var link uintptr
		if r := int32(call(cvCreate, uintptr(unsafe.Pointer(&link)))); r != 0 || link == 0 {
			return fmt.Errorf("cannot create display link: %d", r)
		}

		call(cvSetCallback, link, fndisplayLink, uintptr(unsafe.Pointer(v.state)))
		v.link = link
		v.linkDisplay = 0

		if r := int32(call(cvStart, link)); r != 0 {
			v.stopDisplayLink()
			return fmt.Errorf("cannot start display link: %d", r)
		}
	}

	if id := v.screenNumber(); id != 0 && id != v.linkDisplay {
		call(cvSetDisplay, v.link, uintptr(id))
		v.linkDisplay = id
	}

	return nil
}

func (v *View) stopDisplayLink() {
	if v.link == 0 {
		return
	}

	call(cvStop, v.link)
	call(cvRelease, v.link)
	v.link = 0
}

func (v *View) screenNumber() uint32 {
	screen := send(v.window, selScreen)
	if screen == 0 {
		return 0
	}

	key := nsString("NSScreenNumber")
	defer send(key, selRelease)

	num := send(send(screen, selDeviceDescription), selObjectForKey, key)
	if num == 0 {
		return 0
	}

	return uint32(send(num, selUnsignedIntValue))
}

// View type.
type View struct {
	video   video
	scaling int
	av      avVideo
	bg      [3]float64

	app       uintptr
	window    uintptr
	imageView uintptr
	delegate  uintptr

	mode      uintptr
	deviceRGB uintptr

	scale               float64
	winWidth, winHeight int

	running bool
	created bool

	state       *cocoaState
	pinner      runtime.Pinner
	link        uintptr
	linkDisplay uint32
	closed      bool
	closedFired bool
	fullscreen  bool

	keyPressHandler      KeyPressHandler
	keyReleaseHandler    KeyReleaseHandler
	buttonPressHandler   ButtonPressHandler
	buttonReleaseHandler ButtonReleaseHandler
	motionHandler        MotionHandler
	scrollHandler        ScrollHandler
	enterHandler         EnterHandler
	leaveHandler         LeaveHandler
	resizeHandler        ResizeHandler
	createdHandler       CreatedHandler
	closedHandler        ClosedHandler
}

// New returns new View.
func New(args ...any) (*View, error) {
	v := &View{state: &cocoaState{}}
	v.pinner.Pin(v.state)

	var opts Options
	if len(args) > 0 {
		val, ok := args[0].(Options)
		if !ok {
			return v, fmt.Errorf("invalid argument: %v", args[0])
		}

		opts = val
		opts.validate()
	} else {
		opts.defaults()
	}

	col, err := parseHexColor(opts.BackgroundColor)
	if err != nil {
		return v, fmt.Errorf("cannot parse color: %w", err)
	}
	v.bg = [3]float64{float64(col.R) / 255, float64(col.G) / 255, float64(col.B) / 255}

	if err := loadCocoa(); err != nil {
		return v, err
	}

	blocked(func() { v.create(opts) })

	return v, nil
}

func (v *View) create(opts Options) {
	pool := call(fnobjc_autoreleasePoolPush)
	defer func() { call(fnobjc_autoreleasePoolPop, pool) }()

	v.mode = nsString("kCFRunLoopDefaultMode")
	v.deviceRGB = nsString("NSDeviceRGBColorSpace")

	v.app = send(clsNSApplication, selSharedApplication)
	send(v.app, selSetActivationPolicy, nsApplicationActivationPolicyRegular)

	style := nsWindowStyleMaskTitled | nsWindowStyleMaskClosable | nsWindowStyleMaskMiniaturizable | nsWindowStyleMaskResizable

	c := msg(send(clsNSWindow, selAlloc), selInitWindow)
	c.rect(NSRect{Size: NSSize{Width: float64(opts.Width), Height: float64(opts.Height)}})
	c.int(uintptr(style))
	c.int(nsBackingStoreBuffered)
	c.int(0)
	v.window = c.call()
	send(v.window, selSetReleasedWhenClosed, 0)
	send(v.window, selSetAcceptsMouseMoved, 1)

	c = msg(clsNSColor, selColorSRGB)
	c.float(v.bg[0])
	c.float(v.bg[1])
	c.float(v.bg[2])
	c.float(1)
	send(v.window, selSetBackgroundColor, c.call())

	v.imageView = send(send(clsNSImageView, selAlloc), selInit)
	send(v.imageView, selSetImageScaling, nsImageScaleNone)
	v.scaling = nsImageScaleNone
	send(v.imageView, selSetImageAlignment, nsImageAlignCenter)
	send(v.window, selSetContentView, v.imageView)

	v.delegate = send(delegateClass, selNew)
	call(fnobject_setIvar, v.delegate, stateIvar, uintptr(unsafe.Pointer(v.state)))
	send(v.window, selSetDelegate, v.delegate)

	v.setWindowTitle(opts.AppID)
	send(v.window, selCenter)
	send(v.app, selActivateIgnoring, 1)
	send(v.window, selMakeKeyAndOrderFront, 0)
	send(v.app, selFinishLaunching)

	v.updateSize()
}

// Driver returns the name of the display driver.
func (v *View) Driver() string {
	return "cocoa"
}

// Display displays image, optional argument is the title of the window.
func (v *View) Display(ctx context.Context, img image.Image, args ...any) error {
	if len(args) > 0 {
		title, ok := args[0].(string)
		if !ok {
			return fmt.Errorf("invalid argument: %v", args[0])
		}

		if title != "" {
			if err := v.SetTitle(title); err != nil {
				return err
			}
		}
	}

	v.setImage(img)
	v.markCreated()

	return v.run(ctx, nil, time.Time{})
}

// Present displays image and waits until it is on screen at a vertical blank, or ctx is done.
func (v *View) Present(ctx context.Context, img image.Image) error {
	v.setImage(img)
	v.markCreated()

	if v.running {
		return nil
	}

	if err := v.startDisplayLink(); err != nil {
		next := time.Now().Add(time.Second / 60)

		return v.run(ctx, func() bool { return !time.Now().Before(next) }, next)
	}

	seq := v.state.vsync.Load()
	v.state.waiting.Store(1)
	defer v.state.waiting.Store(0)

	return v.run(ctx, func() bool { return v.state.vsync.Load() != seq }, time.Time{})
}

func (v *View) markCreated() {
	if !v.created {
		v.created = true
		if v.createdHandler != nil {
			v.createdHandler()
		}
	}
}

type event struct {
	typ   int
	key   int
	flags uint
	dy    float64
	pos   NSPoint
}

func (v *View) run(ctx context.Context, done func() bool, deadline time.Time) error {
	if v.running {
		return nil
	}

	v.running = true
	defer func() {
		v.running = false
	}()

	for {
		if ctx.Err() != nil || v.closed || (done != nil && done()) {
			return nil
		}

		wait := 0.008
		if !deadline.IsZero() {
			wait = max(min(wait, time.Until(deadline).Seconds()), 0)
		}

		var e event
		blocked(func() { e = v.next(wait) })

		v.handleEvent(e)

		if f := v.state.flags.Swap(0); f != 0 {
			if f&stateResize != 0 {
				v.onResize()
			}
			if f&stateClose != 0 {
				v.onClose()
			}
		}
	}
}

func (v *View) next(wait float64) event {
	pool := call(fnobjc_autoreleasePoolPush)
	defer func() { call(fnobjc_autoreleasePoolPop, pool) }()

	c := msg(clsNSDate, selDateWithInterval)
	c.float(wait)
	date := c.call()

	ev := send(v.app, selNextEvent, nsEventMaskAny, date, v.mode, 1)
	if ev == 0 {
		return event{}
	}

	e := event{typ: int(send(ev, selType))}

	switch e.typ {
	case nsEventTypeApplicationDefined:
		return e
	case nsEventTypeKeyDown, nsEventTypeKeyUp:
		e.key = int(send(ev, selKeyCode)) & 0xffff
		return e
	case nsEventTypeFlagsChanged:
		e.key = int(send(ev, selKeyCode)) & 0xffff
		e.flags = uint(send(ev, selModifierFlags))
		return e
	case nsEventTypeScrollWheel:
		c := msg(ev, selScrollingDeltaY)
		e.dy = c.callFloat()
	case nsEventTypeMouseMoved:
		c := msg(ev, selLocationInWindow)
		e.pos = c.callPoint()
	}

	send(v.app, selSendEvent, ev)

	return e
}

func (v *View) handleEvent(e event) {
	switch e.typ {
	case nsEventTypeKeyDown:
		if v.keyPressHandler != nil {
			v.keyPressHandler(e.key)
		}
	case nsEventTypeKeyUp:
		if v.keyReleaseHandler != nil {
			v.keyReleaseHandler(e.key)
		}
	case nsEventTypeFlagsChanged:
		if flag := modifierFlag(e.key); flag != 0 {
			if e.flags&flag != 0 {
				if v.keyPressHandler != nil {
					v.keyPressHandler(e.key)
				}
			} else if v.keyReleaseHandler != nil {
				v.keyReleaseHandler(e.key)
			}
		}
	case nsEventTypeLeftMouseDown:
		v.button(v.buttonPressHandler, ButtonLeft)
	case nsEventTypeLeftMouseUp:
		v.button(v.buttonReleaseHandler, ButtonLeft)
	case nsEventTypeRightMouseDown:
		v.button(v.buttonPressHandler, ButtonRight)
	case nsEventTypeRightMouseUp:
		v.button(v.buttonReleaseHandler, ButtonRight)
	case nsEventTypeOtherMouseDown:
		v.button(v.buttonPressHandler, ButtonMiddle)
	case nsEventTypeOtherMouseUp:
		v.button(v.buttonReleaseHandler, ButtonMiddle)
	case nsEventTypeScrollWheel:
		if v.scrollHandler != nil {
			if e.dy > 0 {
				v.scrollHandler(ScrollUp)
			} else if e.dy < 0 {
				v.scrollHandler(ScrollDown)
			}
		}
	case nsEventTypeMouseMoved:
		if v.motionHandler != nil {
			v.motionHandler(int(e.pos.X), int(e.pos.Y))
		}
	}
}

func (v *View) button(handler func(int), button int) {
	if handler != nil {
		handler(button)
	}
}

func modifierFlag(keyCode int) uint {
	switch keyCode {
	case KeyLeftShift, KeyRightShift:
		return nsEventModifierFlagShift
	case KeyLeftControl, KeyRightControl:
		return nsEventModifierFlagControl
	case KeyLeftAlt, KeyRightAlt:
		return nsEventModifierFlagOption
	case KeyLeftSuper, KeyRightSuper:
		return nsEventModifierFlagCommand
	}

	return 0
}

// PresentFrame presents a video frame like Present, converting and scaling it as the backend allows.
func (v *View) PresentFrame(ctx context.Context, f *Frame) error {
	return v.Present(ctx, f)
}

// FramePath names how the last frame was shown, empty when the last image shown was not a frame.
func (v *View) FramePath() string {
	if v.av.on && v.av.direct {
		return "AVSampleBufferDisplayLayer direct"
	}
	if v.av.on {
		return "AVSampleBufferDisplayLayer"
	}
	if v.scaling == nsImageScaleFit {
		return "NSImageView"
	}

	return ""
}

func (v *View) setImage(img image.Image) {
	blocked(func() { v.showImage(img) })
}

func (v *View) showImage(img image.Image) {
	pool := call(fnobjc_autoreleasePoolPush)
	defer func() { call(fnobjc_autoreleasePoolPop, pool) }()

	if f, ok := img.(*Frame); ok && f.Buffer != nil && f.Buffer.Image != 0 && f.OSD == nil && f.YCbCr != nil && len(f.YCbCr.Y) == 0 && !f.rgbCoded() && !f.Rect.Empty() && v.av.open(v.imageView, v.bg) {
		if v.av.showBuffer(f) == nil {
			send(v.imageView, selSetImage, 0)
			return
		}
	}

	if err := loadImage(img); err != nil {
		v.av.hide()
		send(v.imageView, selSetImage, 0)
		return
	}

	if f, ok := img.(*Frame); ok && v.av.usable(f) && v.av.open(v.imageView, v.bg) {
		if f.OSD != nil && len(v.video.luma) < f.Rect.Dx() {
			v.video.luma = make([]byte, f.Rect.Dx())
		}
		err := v.av.show(f, v.video.luma)
		if err != nil {
			err = v.av.show(f, v.video.luma)
		}
		if err == nil {
			send(v.imageView, selSetImage, 0)
			return
		}
		v.av.fail()
	}
	v.av.hide()

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()

	rep := v.bitmap(w, h)
	data := send(rep, selBitmapData)
	blitImage(unsafe.Slice((*byte)(pointer(data)), w*h*4), w, image.Rect(0, 0, w, h), img, false, &v.video)

	size := NSSize{Width: float64(w) / v.scale, Height: float64(h) / v.scale}
	scaling := nsImageScaleNone
	if f, ok := img.(*Frame); ok {
		dw, dh := f.displaySize()
		size = NSSize{Width: float64(dw) / v.scale, Height: float64(dh) / v.scale}
		scaling = nsImageScaleFit
	}
	if scaling != v.scaling {
		send(v.imageView, selSetImageScaling, uintptr(scaling))
		v.scaling = scaling
	}

	nsImage := newImage(size)
	send(nsImage, selSetCacheMode, nsImageCacheNever)
	send(nsImage, selAddRepresentation, rep)

	send(v.imageView, selSetImage, nsImage)

	send(nsImage, selRelease)
	send(rep, selRelease)
}

func (v *View) bitmap(w, h int) uintptr {
	c := msg(send(clsNSBitmapImageRep, selAlloc), selInitBitmap)
	c.int(0)
	c.int(uintptr(w))
	c.int(uintptr(h))
	c.int(8)
	c.int(4)
	c.int(1)
	c.int(0)
	c.int(v.deviceRGB)
	c.int(uintptr(w * 4))
	c.int(32)

	return c.call()
}

func newImage(size NSSize) uintptr {
	c := msg(send(clsNSImage, selAlloc), selInitWithSize)
	c.size(size)

	return c.call()
}

func (v *View) setWindowTitle(title string) {
	ns := nsString(cleanTitle(title, 0))
	if ns == 0 {
		return
	}

	send(v.window, selSetTitle, ns)
	send(ns, selRelease)
}

func (v *View) updateSize() {
	c := msg(v.window, selBackingScaleFactor)
	v.scale = c.callFloat()

	c = msgRect(v.imageView, selFrame)
	frame := c.callRect()

	c = msg(v.imageView, selConvertSizeToBacking)
	c.size(frame.Size)
	backing := c.callSize()

	v.winWidth = int(backing.Width)
	v.winHeight = int(backing.Height)
}

func (v *View) onResize() {
	blocked(v.updateSize)

	if v.resizeHandler != nil {
		v.resizeHandler(v.winWidth, v.winHeight)
	}
}

func (v *View) onClose() {
	v.closed = true

	if v.closedHandler != nil && !v.closedFired {
		v.closedFired = true
		v.closedHandler()
	}
}

// ToggleFullscreen toggles window fullscreen.
func (v *View) ToggleFullscreen() error {
	blocked(func() { send(v.window, selToggleFullScreen, 0) })
	v.fullscreen = !v.fullscreen

	return nil
}

// Fullscreen returns current fullscreen state.
func (v *View) Fullscreen() bool {
	return v.fullscreen
}

// Maximize maximizes the window to the available work area.
func (v *View) Maximize() error {
	blocked(func() { send(v.window, selZoom, 0) })

	return nil
}

// SetCursor sets the application cursor via NSCursor.
func (v *View) SetCursor(c Cursor) error {
	var s uintptr
	switch c {
	case CursorPointer:
		s = selPointingHandCursor
	case CursorGrab:
		s = selOpenHandCursor
	case CursorGrabbing:
		s = selClosedHandCursor
	case CursorText:
		s = selIBeamCursor
	case CursorCrosshair:
		s = selCrosshairCursor
	default:
		s = selArrowCursor
	}

	blocked(func() { send(send(clsNSCursor, s), selSet) })

	return nil
}

// SetTitle sets window title.
func (v *View) SetTitle(title string) error {
	blocked(func() { v.setWindowTitle(title) })

	return nil
}

// Raise brings the window to the front.
func (v *View) Raise() error {
	blocked(func() {
		send(v.app, selActivateIgnoring, 1)
		send(v.window, selMakeKeyAndOrderFront, 0)
	})

	return nil
}

// SetIcon sets the application (Dock) icon. macOS has no per-window icon.
func (v *View) SetIcon(img image.Image) error {
	src := imageToRGBA(img)
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()

	blocked(func() {
		pool := call(fnobjc_autoreleasePoolPush)
		defer func() { call(fnobjc_autoreleasePoolPop, pool) }()

		rep := v.bitmap(w, h)
		dst := unsafe.Slice((*byte)(pointer(send(rep, selBitmapData))), w*h*4)
		for y := 0; y < h; y++ {
			so := y * src.Stride
			copy(dst[y*w*4:(y+1)*w*4], src.Pix[so:so+w*4])
		}

		nsImage := newImage(NSSize{Width: float64(w), Height: float64(h)})
		send(nsImage, selAddRepresentation, rep)

		send(v.app, selSetAppIconImage, nsImage)

		send(nsImage, selRelease)
		send(rep, selRelease)
	})

	return nil
}

// ScreenSize returns screen dimensions.
func (v *View) ScreenSize() (int, int) {
	var frame NSRect

	blocked(func() {
		if screen := send(clsNSScreen, selMainScreen); screen != 0 {
			c := msgRect(screen, selFrame)
			frame = c.callRect()
		}
	})

	return int(frame.Size.Width * v.scale), int(frame.Size.Height * v.scale)
}

// WindowSize returns window dimensions.
func (v *View) WindowSize() (int, int) {
	return v.winWidth, v.winHeight
}

// Close closes the window.
func (v *View) Close() error {
	if v.window == 0 {
		return nil
	}

	v.closed = true

	blocked(func() {
		v.stopDisplayLink()
		v.av.free()

		send(v.window, selOrderOut, 0)
		send(v.window, selClose)
		send(v.window, selSetDelegate, 0)

		send(v.delegate, selRelease)
		send(v.window, selRelease)
		send(v.imageView, selRelease)
		send(v.mode, selRelease)
		send(v.deviceRGB, selRelease)

		if v.state.event != 0 {
			send(v.state.event, selRelease)
		}
	})

	v.delegate, v.window, v.imageView, v.mode, v.deviceRGB, v.state.event = 0, 0, 0, 0, 0, 0
	v.state.flags.Store(0)
	v.pinner.Unpin()

	if v.closedHandler != nil && !v.closedFired {
		v.closedFired = true
		v.closedHandler()
	}

	return nil
}

// Clear clears the window contents.
func (v *View) Clear() {
	if v.imageView != 0 {
		blocked(func() { send(v.imageView, selSetImage, 0) })
	}
}

// SetKeyPressHandler sets key press handler.
func (v *View) SetKeyPressHandler(handler KeyPressHandler) {
	v.keyPressHandler = handler
}

// SetKeyReleaseHandler sets key release handler.
func (v *View) SetKeyReleaseHandler(handler KeyReleaseHandler) {
	v.keyReleaseHandler = handler
}

// SetButtonPressHandler sets mouse button press handler.
func (v *View) SetButtonPressHandler(handler ButtonPressHandler) {
	v.buttonPressHandler = handler
}

// SetButtonReleaseHandler sets mouse button release handler.
func (v *View) SetButtonReleaseHandler(handler ButtonReleaseHandler) {
	v.buttonReleaseHandler = handler
}

// SetMotionHandler sets mouse motion handler.
func (v *View) SetMotionHandler(handler MotionHandler) {
	v.motionHandler = handler
}

// SetScrollHandler sets mouse scroll handler.
func (v *View) SetScrollHandler(handler ScrollHandler) {
	v.scrollHandler = handler
}

// SetEnterHandler sets mouse enter handler.
func (v *View) SetEnterHandler(handler EnterHandler) {
	v.enterHandler = handler
}

// SetLeaveHandler sets mouse leave handler.
func (v *View) SetLeaveHandler(handler LeaveHandler) {
	v.leaveHandler = handler
}

// SetResizeHandler sets window resize handler.
func (v *View) SetResizeHandler(handler ResizeHandler) {
	v.resizeHandler = handler
}

// SetCreatedHandler sets window created handler.
func (v *View) SetCreatedHandler(handler CreatedHandler) {
	v.createdHandler = handler
}

// SetClosedHandler sets window closed handler.
func (v *View) SetClosedHandler(handler ClosedHandler) {
	v.closedHandler = handler
}

const (
	KeyA            = 0x00
	KeyS            = 0x01
	KeyD            = 0x02
	KeyF            = 0x03
	KeyH            = 0x04
	KeyG            = 0x05
	KeyZ            = 0x06
	KeyX            = 0x07
	KeyC            = 0x08
	KeyV            = 0x09
	KeyB            = 0x0B
	KeyQ            = 0x0C
	KeyW            = 0x0D
	KeyE            = 0x0E
	KeyR            = 0x0F
	KeyY            = 0x10
	KeyT            = 0x11
	Key1            = 0x12
	Key2            = 0x13
	Key3            = 0x14
	Key4            = 0x15
	Key6            = 0x16
	Key5            = 0x17
	KeyEqual        = 0x18
	Key9            = 0x19
	Key7            = 0x1A
	KeyMinus        = 0x1B
	Key8            = 0x1C
	Key0            = 0x1D
	KeyRightBracket = 0x1E
	KeyO            = 0x1F
	KeyU            = 0x20
	KeyLeftBracket  = 0x21
	KeyI            = 0x22
	KeyP            = 0x23
	KeyEnter        = 0x24
	KeyL            = 0x25
	KeyJ            = 0x26
	KeyApostrophe   = 0x27
	KeyK            = 0x28
	KeySemicolon    = 0x29
	KeyBackSlash    = 0x2A
	KeyComma        = 0x2B
	KeySlash        = 0x2C
	KeyN            = 0x2D
	KeyM            = 0x2E
	KeyPeriod       = 0x2F
	KeyTab          = 0x30
	KeySpace        = 0x31
	KeyGrave        = 0x32
	KeyBackspace    = 0x33
	KeyEscape       = 0x35
	KeyRightSuper   = 0x36
	KeyLeftSuper    = 0x37
	KeyLeftShift    = 0x38
	KeyCapsLock     = 0x39
	KeyLeftAlt      = 0x3A
	KeyLeftControl  = 0x3B
	KeyRightShift   = 0x3C
	KeyRightAlt     = 0x3D
	KeyRightControl = 0x3E
	KeyKpDecimal    = 0x41
	KeyKpMultiply   = 0x43
	KeyKpAdd        = 0x45
	KeyKpDivide     = 0x4B
	KeyKpEnter      = 0x4C
	KeyKpSubtract   = 0x4E
	KeyKp0          = 0x52
	KeyKp1          = 0x53
	KeyKp2          = 0x54
	KeyKp3          = 0x55
	KeyKp4          = 0x56
	KeyKp5          = 0x57
	KeyKp6          = 0x58
	KeyKp7          = 0x59
	KeyKp8          = 0x5B
	KeyKp9          = 0x5C
	KeyF5           = 0x60
	KeyF6           = 0x61
	KeyF7           = 0x62
	KeyF3           = 0x63
	KeyF8           = 0x64
	KeyF9           = 0x65
	KeyF11          = 0x67
	KeyF10          = 0x6D
	KeyF12          = 0x6F
	KeyHome         = 0x73
	KeyPageUp       = 0x74
	KeyDelete       = 0x75
	KeyF4           = 0x76
	KeyEnd          = 0x77
	KeyF2           = 0x78
	KeyPageDown     = 0x79
	KeyF1           = 0x7A
	KeyLeft         = 0x7B
	KeyRight        = 0x7C
	KeyDown         = 0x7D
	KeyUp           = 0x7E

	KeyInsert      = 0xFFF0
	KeyScrollLock  = 0xFFF1
	KeyNumLock     = 0xFFF2
	KeyPrintScreen = 0xFFF3
	KeyPause       = 0xFFF4

	ButtonLeft   = 1
	ButtonMiddle = 2
	ButtonRight  = 3

	ScrollUp   = 4
	ScrollDown = 5
)
