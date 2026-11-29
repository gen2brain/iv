//go:build windows && !x11

package iv

import (
	"testing"
	"unsafe"
)

func TestD3DLayouts(t *testing.T) {
	var stream d3dVPStream
	var swap dxgiSwapChainDesc1
	var content d3dVPContentDesc
	var in d3dVPInputViewDesc
	var mapped d3dMapped
	ptr := unsafe.Sizeof(uintptr(0))

	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"D3D11_TEXTURE2D_DESC", unsafe.Sizeof(d3dTexture2DDesc{}), 44},
		{"DXGI_SWAP_CHAIN_DESC1", unsafe.Sizeof(swap), 48},
		{"DXGI_SWAP_CHAIN_DESC1.BufferUsage", unsafe.Offsetof(swap.bufferUsage), 24},
		{"DXGI_SWAP_CHAIN_DESC1.Scaling", unsafe.Offsetof(swap.scaling), 32},
		{"DXGI_SWAP_CHAIN_DESC1.Flags", unsafe.Offsetof(swap.flags), 44},
		{"D3D11_VIDEO_PROCESSOR_CONTENT_DESC", unsafe.Sizeof(content), 40},
		{"D3D11_VIDEO_PROCESSOR_CONTENT_DESC.InputWidth", unsafe.Offsetof(content.inputWidth), 12},
		{"D3D11_VIDEO_PROCESSOR_CONTENT_DESC.Usage", unsafe.Offsetof(content.usage), 36},
		{"D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC", unsafe.Sizeof(in), 16},
		{"D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC.Texture2D", unsafe.Offsetof(in.mipSlice), 8},
		{"D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC", unsafe.Sizeof(d3dVPOutputViewDesc{}), 16},
		{"D3D11_VIDEO_PROCESSOR_STREAM", unsafe.Sizeof(stream), (20+ptr-1)/ptr*ptr + 6*ptr},
		{"D3D11_VIDEO_PROCESSOR_STREAM.ppPastSurfaces", unsafe.Offsetof(stream.pastSurfaces), (20 + ptr - 1) / ptr * ptr},
		{"D3D11_VIDEO_PROCESSOR_STREAM.pInputSurface", unsafe.Offsetof(stream.inputSurface), (20+ptr-1)/ptr*ptr + ptr},
		{"D3D11_VIDEO_PROCESSOR_STREAM.pInputSurfaceRight", unsafe.Offsetof(stream.inputSurfaceRight), (20+ptr-1)/ptr*ptr + 4*ptr},
		{"D3D11_MAPPED_SUBRESOURCE", unsafe.Sizeof(mapped), ptr + 8},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.name, c.got, c.want)
		}
	}
}
