//go:build linux

package iv

import (
	"encoding/binary"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/NeowayLabs/drm"
	"github.com/NeowayLabs/drm/ioctl"
	"github.com/NeowayLabs/drm/mode"
	"github.com/gen2brain/wl"
	"github.com/gen2brain/wl-protocols/wp"
	"github.com/gen2brain/wl-protocols/zwp"
	"golang.org/x/sys/unix"
)

const (
	yuvNone = iota
	yuvShm
	yuvDmabuf
	yuvImport
)

const (
	wlShmNV12 = wl.ShmFormat(drmFormatNV12)

	dmaBufSyncWrite = 2
	dmaBufSyncEnd   = 4
	udmabufCloexec  = 1
)

type drmPrimeHandle struct {
	handle, flags uint32
	fd            int32
}

type udmabufCreate struct {
	memfd, flags uint32
	offset, size uint64
}

var (
	ioctlPrimeHandleToFD = ioctl.NewCode(ioctl.Write|ioctl.Read, uint16(unsafe.Sizeof(drmPrimeHandle{})), drm.IOCTLBase, 0x2D)
	ioctlUdmabufCreate   = ioctl.NewCode(ioctl.Write, uint16(unsafe.Sizeof(udmabufCreate{})), 'u', 0x42)
	ioctlDmaBufSync      = ioctl.NewCode(ioctl.Write, 8, 'b', 0)
)

// wlYUV holds the compositor's NV12 shm, linear NV12 dmabuf and color-representation support.
type wlYUV struct {
	shm      bool
	dmabuf   zwp.LinuxDmabufV1
	linear   bool
	layouts  map[yuvLayout]bool
	mainDev  uint64
	crm      wp.ColorRepresentationManagerV1
	hasCRM   bool
	matrices map[[2]uint32]bool

	cr    wp.ColorRepresentationSurfaceV1
	hasCR bool
	crKey [2]uint32

	pool   dmaPool
	failed bool

	imports  map[*Buffer]*importedBuf
	current  *importedBuf
	proven   map[yuvLayout]bool
	rejected map[yuvLayout]bool
	trying   bool
}

// yuvLayout is a DRM format and its modifier.
type yuvLayout struct {
	format   uint32
	modifier uint64
}

func (b *Buffer) layout() yuvLayout { return yuvLayout{b.Format, b.Modifier} }

// importedBuf is a frame's own memory known to the compositor, held while it is current or the compositor uses it.
type importedBuf struct {
	wl    wl.Buffer
	ready bool
	busy  bool
	unref func()
}

const maxImports = 80

func (b *importedBuf) hold(f *Frame) {
	if b.unref != nil {
		return
	}

	b.unref = func() {}
	if f.Ref != nil && f.Unref != nil {
		f.Ref()
		b.unref = f.Unref
	}
}

func (b *importedBuf) drop() {
	if u := b.unref; u != nil {
		b.unref = nil
		u()
	}
}

func (y *wlYUV) setCurrent(b *importedBuf) {
	old := y.current
	y.current = b

	if old != nil && old != b && !old.busy {
		old.drop()
	}
}

func (y *wlYUV) released(b *importedBuf) {
	b.busy = false

	if y.current != b {
		b.drop()
	}
}

// importable reports whether the compositor takes the memory of f as it is.
func (y *wlYUV) importable(f *Frame) bool {
	b := f.Buffer

	return b != nil && !y.rejected[b.layout()] && y.hasCRM && !f.rgbCoded() && len(b.Planes) == 2 &&
		y.layouts[b.layout()] && y.matrices[colorKey(f)]
}

// imported returns the compositor's buffer for the memory of f, nil while it is not known to be accepted.
func (y *wlYUV) imported(f *Frame) *importedBuf {
	if b := y.imports[f.Buffer]; b != nil {
		if b.ready {
			return b
		}

		return nil
	}

	if y.trying {
		return nil
	}

	y.evict()

	if y.imports == nil {
		y.imports = map[*Buffer]*importedBuf{}
	}

	if y.proven == nil {
		y.proven, y.rejected = map[yuvLayout]bool{}, map[yuvLayout]bool{}
	}

	b := &importedBuf{}
	buf := f.Buffer
	y.imports[buf] = b

	params := y.dmabuf.CreateParams()
	for i, p := range buf.Planes {
		params.Add(p.FD, uint32(i), uint32(p.Offset), uint32(p.Pitch), uint32(buf.Modifier>>32), uint32(buf.Modifier))
	}

	listen := func() {
		b.ready = true
		b.wl.SetListener(wl.BufferListener{
			Release: func(_ any, _ wl.Buffer) error {
				y.released(b)
				return nil
			},
		}, nil)
	}

	if y.proven[buf.layout()] {
		b.wl = params.CreateImmed(int32(buf.Width), int32(buf.Height), buf.Format, 0)
		params.Destroy()
		listen()

		return b
	}

	y.trying = true

	params.SetListener(zwp.LinuxBufferParamsV1Listener{
		Created: func(_ any, _ zwp.LinuxBufferParamsV1, w wl.Buffer) error {
			params.Destroy()
			y.trying = false
			y.proven[buf.layout()] = true
			if y.imports[buf] != b {
				w.Destroy()
				return nil
			}
			b.wl = w
			listen()
			return nil
		},
		Failed: func(_ any, _ zwp.LinuxBufferParamsV1) error {
			params.Destroy()
			y.trying = false
			y.rejected[buf.layout()] = true
			return nil
		},
	}, nil)
	params.Create(int32(buf.Width), int32(buf.Height), buf.Format, 0)

	return nil
}

func (y *wlYUV) evict() {
	if len(y.imports) < maxImports {
		return
	}

	for k, b := range y.imports {
		if b.ready && !b.busy && b != y.current {
			b.wl.Destroy()
			delete(y.imports, k)
		}
	}
}

func (y *wlYUV) closeImports() {
	for _, b := range y.imports {
		if b.ready {
			b.wl.Destroy()
		}

		b.drop()
	}

	y.imports, y.current = nil, nil
}

type dmaBuf struct {
	wl     wl.Buffer
	data   []byte
	fd     int
	pitch  int
	busy   bool
	stale  bool
	handle uint32
	memfd  int
}

type dmaPool struct {
	bufs    []*dmaBuf
	w, h    int
	pending int
	card    *os.File
}

// bindDmabuf reads the default feedback of the dmabuf global for linear NV12 and the main device.
func (y *wlYUV) bindDmabuf(d *wl.Display, reg wl.Registry, name, version uint32) {
	if version < 4 {
		return
	}

	y.dmabuf = zwp.LinuxDmabufV1(reg.Bind(name, &zwp.LinuxDmabufV1Interface, 4))

	y.layouts = map[yuvLayout]bool{}

	var table []byte
	fb := y.dmabuf.GetDefaultFeedback()
	fb.SetListener(zwp.LinuxDmabufFeedbackV1Listener{
		FormatTable: func(_ any, _ zwp.LinuxDmabufFeedbackV1, fd int, size uint32) error {
			table, _ = unix.Mmap(fd, 0, int(size), unix.PROT_READ, unix.MAP_PRIVATE)
			_ = unix.Close(fd)
			return nil
		},
		MainDevice: func(_ any, _ zwp.LinuxDmabufFeedbackV1, dev []byte) error {
			if len(dev) >= 8 {
				y.mainDev = binary.NativeEndian.Uint64(dev)
			}
			return nil
		},
		TrancheFormats: func(_ any, _ zwp.LinuxDmabufFeedbackV1, idx []byte) error {
			for _, l := range feedbackYUV(table, idx) {
				y.layouts[l] = true
			}
			y.linear = y.layouts[yuvLayout{drmFormatNV12, 0}]
			return nil
		},
		TrancheTargetDevice: func(_ any, _ zwp.LinuxDmabufFeedbackV1, _ []byte) error { return nil },
		TrancheFlags:        func(_ any, _ zwp.LinuxDmabufFeedbackV1, _ zwp.LinuxDmabufFeedbackV1TrancheFlags) error { return nil },
		TrancheDone:         func(_ any, _ zwp.LinuxDmabufFeedbackV1) error { return nil },
		Done:                func(_ any, _ zwp.LinuxDmabufFeedbackV1) error { return nil },
	}, nil)
	_ = d.Roundtrip()
	fb.Destroy()

	if table != nil {
		_ = unix.Munmap(table)
	}
}

// feedbackYUV returns the layouts of NV12, P010 and P030 a tranche's indices into the format table name.
func feedbackYUV(table, idx []byte) []yuvLayout {
	var out []yuvLayout

	for i := 0; i+2 <= len(idx); i += 2 {
		j := int(binary.NativeEndian.Uint16(idx[i:])) * 16
		if j+16 > len(table) {
			continue
		}

		if f := binary.NativeEndian.Uint32(table[j:]); f == drmFormatNV12 || f == drmFormatP010 || f == drmFormatP030 {
			out = append(out, yuvLayout{f, binary.NativeEndian.Uint64(table[j+8:])})
		}
	}

	return out
}

func (y *wlYUV) bindColorRepresentation(reg wl.Registry, name uint32) {
	y.crm = wp.ColorRepresentationManagerV1(reg.Bind(name, &wp.ColorRepresentationManagerV1Interface, 1))
	y.hasCRM = true
	y.matrices = map[[2]uint32]bool{}
	y.crm.SetListener(wp.ColorRepresentationManagerV1Listener{
		SupportedCoefficientsAndRanges: func(_ any, _ wp.ColorRepresentationManagerV1, c wp.ColorRepresentationSurfaceV1Coefficients, r wp.ColorRepresentationSurfaceV1Range) error {
			y.matrices[[2]uint32{uint32(c), uint32(r)}] = true
			return nil
		},
		SupportedAlphaMode: func(_ any, _ wp.ColorRepresentationManagerV1, _ wp.ColorRepresentationSurfaceV1AlphaMode) error {
			return nil
		},
		Done: func(_ any, _ wp.ColorRepresentationManagerV1) error { return nil },
	}, nil)
}

// colorKey returns the color-representation coefficients and range of f.
func colorKey(f *Frame) [2]uint32 {
	c := wp.ColorRepresentationSurfaceV1CoefficientsBt601
	switch f.Matrix {
	case 709:
		c = wp.ColorRepresentationSurfaceV1CoefficientsBt709
	case 2020:
		c = wp.ColorRepresentationSurfaceV1CoefficientsBt2020
	}

	r := wp.ColorRepresentationSurfaceV1RangeLimited
	if f.FullRange {
		r = wp.ColorRepresentationSurfaceV1RangeFull
	}

	return [2]uint32{uint32(c), uint32(r)}
}

// mode picks how f reaches the compositor: NV12 shm, NV12 dmabuf, or neither.
func (y *wlYUV) mode(f *Frame) int {
	if !y.hasCRM || f.rgbCoded() || f.SubsampleRatio != image.YCbCrSubsampleRatio420 || (f.Rect.Min.X|f.Rect.Min.Y)&1 != 0 || !y.matrices[colorKey(f)] {
		return yuvNone
	}

	switch {
	case y.shm:
		return yuvShm
	case y.linear && !y.failed:
		return yuvDmabuf
	}

	return yuvNone
}

// tag sets the color representation of s for f, creating the object on first use.
func (y *wlYUV) tag(s wl.Surface, f *Frame) {
	if !y.hasCR {
		y.cr = y.crm.GetSurface(s)
		y.hasCR = true
		y.crKey = [2]uint32{}
	}

	if k := colorKey(f); k != y.crKey {
		y.cr.SetCoefficientsAndRange(wp.ColorRepresentationSurfaceV1Coefficients(k[0]), wp.ColorRepresentationSurfaceV1Range(k[1]))
		y.crKey = k
	}
}

func (y *wlYUV) close() {
	y.untag()
	y.closeImports()
	y.pool.close()
	if y.dmabuf != (zwp.LinuxDmabufV1{}) {
		y.dmabuf.Destroy()
	}
	if y.hasCRM {
		y.crm.Destroy()
		y.hasCRM = false
	}
}

func (y *wlYUV) untag() {
	if y.hasCR {
		y.cr.Destroy()
		y.hasCR = false
	}
}

// cardFor opens the primary node of the DRM device dev, which dumb buffers need.
func cardFor(dev uint64) (*os.File, error) {
	want, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/char/%d:%d/device", unix.Major(dev), unix.Minor(dev)))
	if err != nil {
		return nil, err
	}

	cards, _ := filepath.Glob("/sys/class/drm/card[0-9]*")
	for _, c := range cards {
		if got, err := filepath.EvalSymlinks(c + "/device"); err != nil || got != want {
			continue
		}
		if f, err := os.OpenFile("/dev/dri/"+filepath.Base(c), os.O_RDWR|unix.O_CLOEXEC, 0); err == nil {
			return f, nil
		}
	}

	return nil, fmt.Errorf("no card node for device %d:%d", unix.Major(dev), unix.Minor(dev))
}

// allocUdmabuf backs an NV12 buffer with a sealed memfd turned into a dmabuf.
func allocUdmabuf(b *dmaBuf, size int) error {
	u, err := os.OpenFile("/dev/udmabuf", os.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer u.Close()

	size = (size + 4095) &^ 4095
	memfd, err := unix.MemfdCreate("iv-nv12", unix.MFD_ALLOW_SEALING|unix.MFD_CLOEXEC)
	if err != nil {
		return err
	}
	if err := unix.Ftruncate(memfd, int64(size)); err != nil {
		_ = unix.Close(memfd)
		return err
	}
	if _, err := unix.FcntlInt(uintptr(memfd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK); err != nil {
		_ = unix.Close(memfd)
		return err
	}

	req := udmabufCreate{memfd: uint32(memfd), flags: udmabufCloexec, size: uint64(size)}
	fd, _, errno := unix.Syscall(unix.SYS_IOCTL, u.Fd(), uintptr(ioctlUdmabufCreate), uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		_ = unix.Close(memfd)
		return errno
	}

	data, err := unix.Mmap(memfd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = unix.Close(int(fd))
		_ = unix.Close(memfd)
		return err
	}

	b.fd, b.memfd, b.data = int(fd), memfd, data

	return nil
}

// allocDumb backs an NV12 buffer with a dumb buffer on card, exported as a dmabuf.
func allocDumb(b *dmaBuf, card *os.File, w, h int) error {
	fb, err := mode.CreateFB(card, uint16(w), uint16(h*3/2), 8)
	if err != nil {
		return err
	}

	ph := drmPrimeHandle{handle: fb.Handle, flags: unix.O_CLOEXEC | unix.O_RDWR}
	if err := ioctl.Do(card.Fd(), uintptr(ioctlPrimeHandleToFD), uintptr(unsafe.Pointer(&ph))); err != nil {
		_ = mode.DestroyDumb(card, fb.Handle)
		return err
	}

	offset, err := mode.MapDumb(card, fb.Handle)
	if err != nil {
		_ = unix.Close(int(ph.fd))
		_ = mode.DestroyDumb(card, fb.Handle)
		return err
	}
	data, err := unix.Mmap(int(card.Fd()), int64(offset), int(fb.Size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = unix.Close(int(ph.fd))
		_ = mode.DestroyDumb(card, fb.Handle)
		return err
	}

	b.fd, b.handle, b.memfd, b.data, b.pitch = int(ph.fd), fb.Handle, -1, data, int(fb.Pitch)

	return nil
}

// ensure starts allocating nbuf linear NV12 dmabufs of w x h and reports whether the compositor has accepted them all.
func (y *wlYUV) ensure(w, h int) (bool, error) {
	p := &y.pool
	if p.bufs != nil && p.w == w && p.h == h {
		return p.pending == 0, nil
	}

	p.destroy()
	p.w, p.h = w, h

	for range nbuf {
		b := &dmaBuf{pitch: (w + 63) &^ 63, memfd: -1}

		if err := allocUdmabuf(b, b.pitch*h*3/2); err != nil {
			if p.card == nil {
				if p.card, err = cardFor(y.mainDev); err != nil {
					p.destroy()
					return false, err
				}
			}
			if err = allocDumb(b, p.card, w, h); err != nil {
				p.destroy()
				return false, err
			}
		}

		params := y.dmabuf.CreateParams()
		params.Add(b.fd, 0, 0, uint32(b.pitch), 0, 0)
		params.Add(b.fd, 1, uint32(b.pitch*h), uint32(b.pitch), 0, 0)
		params.SetListener(zwp.LinuxBufferParamsV1Listener{
			Created: func(_ any, _ zwp.LinuxBufferParamsV1, buf wl.Buffer) error {
				params.Destroy()
				if b.stale {
					buf.Destroy()
					return nil
				}
				b.wl = buf
				b.wl.SetListener(wl.BufferListener{
					Release: func(_ any, _ wl.Buffer) error {
						b.busy = false
						return nil
					},
				}, nil)
				p.pending--
				return nil
			},
			Failed: func(_ any, _ zwp.LinuxBufferParamsV1) error {
				params.Destroy()
				if !b.stale {
					y.failed = true
				}
				return nil
			},
		}, nil)
		params.Create(int32(w), int32(h), drmFormatNV12, 0)

		p.bufs = append(p.bufs, b)
		p.pending++
	}

	return false, nil
}

func (p *dmaPool) acquire() *dmaBuf {
	for _, b := range p.bufs {
		if !b.busy && b.wl != (wl.Buffer{}) {
			return b
		}
	}

	return nil
}

func (p *dmaPool) destroy() {
	for _, b := range p.bufs {
		b.stale = true
		if b.wl != (wl.Buffer{}) {
			b.wl.Destroy()
		}
		if b.data != nil {
			_ = unix.Munmap(b.data)
		}
		if b.fd > 0 {
			_ = unix.Close(b.fd)
		}
		if b.memfd >= 0 {
			_ = unix.Close(b.memfd)
		}
		if b.handle != 0 && p.card != nil {
			_ = mode.DestroyDumb(p.card, b.handle)
		}
	}
	p.bufs = nil
	p.w, p.h, p.pending = 0, 0, 0
}

func (p *dmaPool) close() {
	p.destroy()
	if p.card != nil {
		_ = p.card.Close()
		p.card = nil
	}
}

// write copies f into b between dma-buf sync calls.
func (b *dmaBuf) write(f *Frame, w, h int, luma []byte) {
	flags := uint64(dmaBufSyncWrite)
	_ = ioctl.Do(uintptr(b.fd), uintptr(ioctlDmaBufSync), uintptr(unsafe.Pointer(&flags)))
	copyNV12(b.data, b.pitch, b.pitch*h, w, h, f.YCbCr, f.OSD, luma)
	flags |= dmaBufSyncEnd
	_ = ioctl.Do(uintptr(b.fd), uintptr(ioctlDmaBufSync), uintptr(unsafe.Pointer(&flags)))
}
