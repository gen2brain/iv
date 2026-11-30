//go:build darwin && !x11

package iv

import (
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestCocoaLayouts(t *testing.T) {
	var c cframe
	var s cocoaState

	for _, l := range []struct {
		name      string
		got, want uintptr
	}{
		{"cframe.fn", unsafe.Offsetof(c.fn), 0},
		{"cframe.x", unsafe.Offsetof(c.x), 8},
		{"cframe.d", unsafe.Offsetof(c.d), 72},
		{"cframe.n", unsafe.Offsetof(c.n), 136},
		{"cframe.s", unsafe.Offsetof(c.s), 144},
		{"cframe.r", unsafe.Offsetof(c.r), 208},
		{"cframe.f", unsafe.Offsetof(c.f), 224},
		{"cocoaState.vsync", unsafe.Offsetof(s.vsync), 0},
		{"cocoaState.flags", unsafe.Offsetof(s.flags), 8},
		{"cocoaState.waiting", unsafe.Offsetof(s.waiting), 12},
		{"cocoaState.app", unsafe.Offsetof(s.app), 16},
		{"cocoaState.post", unsafe.Offsetof(s.post), 24},
		{"cocoaState.event", unsafe.Offsetof(s.event), 32},
		{"cocoaState.thread", unsafe.Offsetof(s.thread), 40},
	} {
		if l.got != l.want {
			t.Errorf("%s: %d, want %d", l.name, l.got, l.want)
		}
	}
}

func cocoa(t *testing.T) {
	t.Helper()

	if err := loadCocoa(); err != nil {
		t.Fatal(err)
	}
}

func checkShapes(t *testing.T) {
	t.Helper()

	pool := call(fnobjc_autoreleasePoolPush)
	defer func() { call(fnobjc_autoreleasePoolPop, pool) }()

	c := msg(class("NSNumber"), sel("numberWithDouble:"))
	c.float(-1234.5625)
	c = msg(c.call(), sel("doubleValue"))
	if got := c.callFloat(); got != -1234.5625 {
		t.Errorf("doubleValue: %v", got)
	}

	nsValue := class("NSValue")

	c = msg(nsValue, sel("valueWithPoint:"))
	c.point(NSPoint{1.5, -2.25})
	c = msg(c.call(), sel("pointValue"))
	if got := c.callPoint(); got != (NSPoint{1.5, -2.25}) {
		t.Errorf("pointValue: %v", got)
	}

	c = msg(nsValue, sel("valueWithSize:"))
	c.size(NSSize{640.5, 480.25})
	c = msg(c.call(), sel("sizeValue"))
	if got := c.callSize(); got != (NSSize{640.5, 480.25}) {
		t.Errorf("sizeValue: %v", got)
	}

	want := NSRect{NSPoint{10.5, 20.25}, NSSize{300.125, 400.0625}}
	c = msg(nsValue, sel("valueWithRect:"))
	c.rect(want)
	c = msgRect(c.call(), sel("rectValue"))
	if got := c.callRect(); got != want {
		t.Errorf("rectValue: %v", got)
	}

	c = msg(class("NSBezierPath"), sel("bezierPathWithRoundedRect:xRadius:yRadius:"))
	c.rect(want)
	c.float(4)
	c.float(8)
	c = msgRect(c.call(), sel("bounds"))
	if got := c.callRect(); got != want {
		t.Errorf("bounds: %v", got)
	}

	c = msg(clsNSColor, selColorSRGB)
	c.float(0.25)
	c.float(0.5)
	c.float(0.75)
	c.float(1)
	color := c.call()
	for name, v := range map[string]float64{"redComponent": 0.25, "greenComponent": 0.5, "blueComponent": 0.75, "alphaComponent": 1} {
		c = msg(color, sel(name))
		if got := c.callFloat(); got != v {
			t.Errorf("%s: %v, want %v", name, got, v)
		}
	}

	c = msg(clsNSEvent, selOtherEvent)
	c.int(nsEventTypeApplicationDefined)
	c.point(NSPoint{12.5, -3.25})
	c.int(nsEventModifierFlagShift)
	c.float(42.75)
	c.int(0)
	c.int(0)
	c.int(7)
	c.int(1234)
	c.int(5678)
	ev := c.call()
	if ev == 0 {
		t.Error("otherEventWithType returned nil")
		return
	}

	for name, v := range map[string]uintptr{"type": nsEventTypeApplicationDefined, "modifierFlags": nsEventModifierFlagShift, "data1": 1234, "data2": 5678} {
		if got := send(ev, sel(name)); got != v {
			t.Errorf("%s: %d, want %d", name, got, v)
		}
	}
	if got := int16(send(ev, sel("subtype"))); got != 7 {
		t.Errorf("subtype: %d", got)
	}
	c = msg(ev, sel("timestamp"))
	if got := c.callFloat(); got != 42.75 {
		t.Errorf("timestamp: %v", got)
	}
	c = msg(ev, selLocationInWindow)
	if got := c.callPoint(); got != (NSPoint{12.5, -3.25}) {
		t.Errorf("locationInWindow: %v", got)
	}

	space := nsString("NSDeviceRGBColorSpace")
	defer send(space, selRelease)

	v := View{deviceRGB: space}
	rep := v.bitmap(3, 5)
	if rep == 0 {
		t.Error("initWithBitmapDataPlanes returned nil")
		return
	}
	defer send(rep, selRelease)

	for name, v := range map[string]uintptr{"pixelsWide": 3, "pixelsHigh": 5, "bitsPerSample": 8, "samplesPerPixel": 4, "bytesPerRow": 12, "bitsPerPixel": 32} {
		if got := send(rep, sel(name)); got != v {
			t.Errorf("%s: %d, want %d", name, got, v)
		}
	}
	for name, v := range map[string]uintptr{"hasAlpha": 1, "isPlanar": 0} {
		if got := send(rep, sel(name)) & 0xFF; got != v {
			t.Errorf("%s: %d, want %d", name, got, v)
		}
	}
}

func TestMessageShapes(t *testing.T) {
	cocoa(t)
	blocked(func() { checkShapes(t) })
}

//go:noinline
func deep(n int, f func()) {
	var pad [64]byte
	if n > 0 {
		deep(n-1, f)
	} else {
		f()
	}
	runtime.KeepAlive(pad)
}

func TestFreshStacks(t *testing.T) {
	cocoa(t)

	var wg sync.WaitGroup
	for depth := range 96 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			deep(depth, func() {
				blocked(func() { checkShapes(t) })
				if s := nsString("fresh"); s == 0 {
					t.Error("nsString returned nil")
				} else {
					send(s, selRelease)
				}
			})
		}()
		if depth%8 == 0 {
			runtime.GC()
		}
	}
	wg.Wait()
}

func TestDelegateFlags(t *testing.T) {
	cocoa(t)

	s := &cocoaState{}
	var pinner runtime.Pinner
	pinner.Pin(s)
	defer pinner.Unpin()

	d := send(delegateClass, selNew)
	defer send(d, selRelease)
	call(fnobject_setIvar, d, stateIvar, uintptr(unsafe.Pointer(s)))

	send(d, selWindowDidResize, 0)
	if got := s.flags.Load(); got != stateResize {
		t.Errorf("after windowDidResize: %b", got)
	}

	send(d, selWindowWillClose, 0)
	if got := s.flags.Load(); got != stateResize|stateClose {
		t.Errorf("after windowWillClose: %b", got)
	}
}

func TestDisplayLink(t *testing.T) {
	cocoa(t)
	if err := loadCoreVideo(); err != nil {
		t.Fatal(err)
	}

	v := &View{state: &cocoaState{}}
	v.pinner.Pin(v.state)
	defer v.pinner.Unpin()
	v.state.waiting.Store(1)

	var link uintptr
	blocked(func() {
		if r := int32(call(cvCreate, uintptr(unsafe.Pointer(&link)))); r != 0 || link == 0 {
			return
		}
		call(cvSetCallback, link, fndisplayLink, uintptr(unsafe.Pointer(v.state)))
		v.link = link
		call(cvStart, link)
	})
	if v.link == 0 {
		t.Skip("no display")
	}
	start := v.state.vsync.Load()
	deadline := time.Now().Add(2 * time.Second)
	for v.state.vsync.Load()-start < 10 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	v.stopDisplayLink()

	if n := v.state.vsync.Load() - start; n < 10 {
		t.Errorf("%d vsyncs in 2s", n)
	}
	if v.state.thread == 0 {
		t.Error("display link thread did not block signals")
	}
}

func TestSignalStorm(t *testing.T) {
	cocoa(t)
	if err := loadCoreVideo(); err != nil {
		t.Fatal(err)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGUSR1)
	defer signal.Stop(sig)

	v := &View{state: &cocoaState{}}
	v.pinner.Pin(v.state)
	defer v.pinner.Unpin()
	v.state.waiting.Store(1)
	blocked(func() {
		if int32(call(cvCreate, uintptr(unsafe.Pointer(&v.link)))) != 0 {
			v.link = 0
			return
		}
		call(cvSetCallback, v.link, fndisplayLink, uintptr(unsafe.Pointer(v.state)))
		call(cvStart, v.link)
	})
	if v.link == 0 {
		t.Skip("no display")
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case <-sig:
			}
		}
	}()

	sent := 0
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = syscall.Kill(os.Getpid(), syscall.SIGUSR1)
				sent++
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		blocked(func() { checkShapes(t) })
		runtime.GC()
	}

	close(stop)
	wg.Wait()
	v.stopDisplayLink()

	t.Logf("%d signals, %d vsyncs", sent, v.state.vsync.Load())
}
