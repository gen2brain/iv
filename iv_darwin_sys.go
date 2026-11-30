//go:build darwin && !x11

package iv

import (
	"math"
	"runtime"
	"sync/atomic"
	"unsafe"
)

//go:linkname syscall6 syscall.syscall6
func syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2, err uintptr)

//go:linkname syscall9 syscall.syscall9
func syscall9(fn, a1, a2, a3, a4, a5, a6, a7, a8, a9 uintptr) (r1, r2, err uintptr)

//go:nosplit
func call(fn uintptr, args ...uintptr) uintptr {
	var a [9]uintptr
	for i, v := range args {
		a[i] = v
	}

	var r uintptr
	if len(args) <= 6 {
		r, _, _ = syscall6(fn, a[0], a[1], a[2], a[3], a[4], a[5])
	} else {
		r, _, _ = syscall9(fn, a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8])
	}

	return r
}

//go:nosplit
func send(obj, sel uintptr, args ...uintptr) uintptr {
	var a [7]uintptr
	for i, v := range args {
		a[i] = v
	}

	var r uintptr
	if len(args) <= 4 {
		r, _, _ = syscall6(fnobjc_msgSend, obj, sel, a[0], a[1], a[2], a[3])
	} else {
		r, _, _ = syscall9(fnobjc_msgSend, obj, sel, a[0], a[1], a[2], a[3], a[4], a[5], a[6])
	}

	return r
}

func keep(v ...any) { runtime.KeepAlive(v) }

func boolean(b bool) uintptr {
	if b {
		return 1
	}

	return 0
}

func pointer(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

const (
	sigBlock   = 1
	sigSetmask = 3
)

func blocked(f func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	all, old := uint32(0xFFFFFFFF), uint32(0)
	call(fnpthread_sigmask, sigBlock, uintptr(unsafe.Pointer(&all)), uintptr(unsafe.Pointer(&old)))

	defer func() { call(fnpthread_sigmask, sigSetmask, uintptr(unsafe.Pointer(&old)), 0) }()

	f()
}

const (
	rtldLazy    = 0x1
	rtldGlobal  = 0x8
	rtldDefault = ^uintptr(1)
)

func cString(s string) []byte {
	return append([]byte(s), 0)
}

func dlopen(path string) uintptr {
	b := cString(path)
	r := call(fndlopen, uintptr(unsafe.Pointer(&b[0])), rtldGlobal|rtldLazy)
	keep(b)

	return r
}

func dlsym(lib uintptr, name string) uintptr {
	b := cString(name)
	r := call(fndlsym, lib, uintptr(unsafe.Pointer(&b[0])))
	keep(b)

	return r
}

func class(name string) uintptr {
	b := cString(name)
	r := call(fnobjc_getClass, uintptr(unsafe.Pointer(&b[0])))
	keep(b)

	return r
}

func sel(name string) uintptr {
	b := cString(name)
	r := call(fnsel_registerName, uintptr(unsafe.Pointer(&b[0])))
	keep(b)

	return r
}

func nsString(s string) uintptr {
	b := cString(s)
	obj := send(clsNSString, selAlloc)
	r := send(obj, selInitWithUTF8, uintptr(unsafe.Pointer(&b[0])))
	keep(b)

	return r
}

const isAMD64 = runtime.GOARCH == "amd64"

var fnobjc_msgSend_stret = func() uintptr {
	if isAMD64 {
		return dlsym(rtldDefault, "objc_msgSend_stret")
	}

	return 0
}()

var fnthunk uintptr

type cframe struct {
	fn    uintptr
	x     [8]uintptr
	d     [8]float64
	n     uintptr
	s     [8]uintptr
	r     [2]uintptr
	f     [4]float64
	mem   [4]float64
	nx    int
	nd    int
	stret bool
}

func cfunc(fn uintptr) cframe {
	return cframe{fn: fn}
}

func msg(obj, sel uintptr) cframe {
	c := cframe{fn: fnobjc_msgSend}
	c.int(obj)
	c.int(sel)

	return c
}

func msgRect(obj, sel uintptr) cframe {
	if !isAMD64 {
		return msg(obj, sel)
	}

	c := cframe{fn: fnobjc_msgSend_stret, nx: 1, stret: true}
	c.int(obj)
	c.int(sel)

	return c
}

func (c *cframe) stack(v uintptr) {
	c.s[c.n] = v
	c.n++
}

func (c *cframe) int(v uintptr) {
	regs := 8
	if isAMD64 {
		regs = 6
	}

	if c.nx < regs {
		c.x[c.nx] = v
		c.nx++

		return
	}

	c.stack(v)
}

func (c *cframe) float(v float64) {
	if c.nd < len(c.d) {
		c.d[c.nd] = v
		c.nd++

		return
	}

	c.stack(uintptr(math.Float64bits(v)))
}

func (c *cframe) point(p NSPoint) {
	c.float(p.X)
	c.float(p.Y)
}

func (c *cframe) size(s NSSize) {
	c.float(s.Width)
	c.float(s.Height)
}

func (c *cframe) rect(r NSRect) {
	if isAMD64 || c.nd+4 > len(c.d) {
		for _, v := range [4]float64{r.Origin.X, r.Origin.Y, r.Size.Width, r.Size.Height} {
			c.stack(uintptr(math.Float64bits(v)))
		}

		return
	}

	c.point(r.Origin)
	c.size(r.Size)
}

//go:nosplit
func (c *cframe) invoke() {
	if c.stret {
		c.x[0] = uintptr(unsafe.Pointer(&c.mem))
	}

	syscall6(fnthunk, uintptr(unsafe.Pointer(c)), 0, 0, 0, 0, 0)
}

func (c *cframe) call() uintptr {
	c.invoke()

	return c.r[0]
}

func (c *cframe) callFloat() float64 {
	c.invoke()

	return c.f[0]
}

func (c *cframe) callPoint() NSPoint {
	c.invoke()

	return NSPoint{c.f[0], c.f[1]}
}

func (c *cframe) callSize() NSSize {
	c.invoke()

	return NSSize{c.f[0], c.f[1]}
}

func (c *cframe) callRect() NSRect {
	c.invoke()

	f := c.f
	if c.stret {
		f = c.mem
	}

	return NSRect{NSPoint{f[0], f[1]}, NSSize{f[2], f[3]}}
}

const (
	stateClose  = 1 << 0
	stateResize = 1 << 1
)

type cocoaState struct {
	vsync   atomic.Uint64
	flags   atomic.Uint32
	waiting atomic.Uint32
	app     uintptr
	post    uintptr
	event   uintptr
	thread  uintptr
}

var (
	fndisplayLink, fnwillClose, fndidResize uintptr

	stateOffset uintptr
	stateIvar   uintptr
)
