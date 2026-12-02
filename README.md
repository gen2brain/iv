## iv
[![Build Status](https://github.com/gen2brain/iv/actions/workflows/build.yml/badge.svg)](https://github.com/gen2brain/iv/actions)
[![Go Reference](https://pkg.go.dev/badge/github.com/gen2brain/iv.svg)](https://pkg.go.dev/github.com/gen2brain/iv)

Native windows for images and video in pure Go, without cgo.

Applications: [iv](cmd/iv/README.md), an image viewer, and [vv](cmd/vv/README.md), a video player.

![screenshot](cmd/iv/resources/screenshot.jpg)

### Features

* **Platforms:** Linux (X11, Wayland, DRM), Windows (Win32), macOS (Cocoa), BSDs (X11)
* **No cgo:** builds and cross-compiles with `CGO_ENABLED=0`
* **Images:** `Display` shows an `image.Image` fitted to the window, `Present` shows it at the next vertical blank
* **Video:** `PresentFrame` shows YCbCr frames, converted and scaled in hardware where the platform can: XVideo or XRender (X11), NV12 shm or dmabuf, else wp_viewporter (Wayland), planes (DRM), Direct3D 11 (Windows), AVSampleBufferDisplayLayer (macOS)
* **GPU frames:** `Frame.Buffer` shows a picture already in GPU memory without a copy: dmabuf (Wayland, DRM planes), shared textures (Direct3D 11), CVPixelBuffer (macOS)
* **Input:** key, button, motion, scroll, enter and leave handlers
* **Window:** title, icon, cursors, fullscreen, maximize, resize and close handlers

On wlroots compositors (labwc, sway, ...) set `WLR_RENDERER=vulkan`, the default GLES2 renderer cannot take YCbCr frames.

### Applications

#### [iv](cmd/iv/README.md)

Small and simple image viewer.

* **Formats:** JPEG, GIF, PNG, BMP, WEBP, AVIF, JXL, HEIC, ICO, PCX, TIFF, PNM/PBM/PGM/PPM, SVG, PSD, PSP, MPO, QOI, HDR, PFM, ICNS, XBM, XPM
* **Animation:** GIF, PNG, WEBP, AVIF, JXL, HEIC
* **Auto-rotate:** applies the EXIF orientation (JPEG, PNG, WEBP, AVIF, HEIC)
* **URLs:** HTTP arguments, and image scraping from HTML pages
* **Auto-reload:** when the current image is modified or its directory changes
* **Single instance:** open files in an already-running window
* **Clipboard:** copy the current image, or its path, to the clipboard
* **Self-contained:** no external runtime dependencies, single static binary

#### [vv](cmd/vv/README.md)

Small and simple video player.

* **Video:** H.264, HEVC, AV1, VP9, VP8, MPEG-4 Part 2, H.263, MPEG-1
* **Audio:** AAC, MP3, MP2, Opus, Vorbis, FLAC, PCM
* **Containers:** MP4, 3GP, Matroska, WebM, AVI, FLV, IVF, MPEG program stream, raw H.264 and HEVC
* **Sound:** PulseAudio or ALSA (Linux), OSS (FreeBSD), Core Audio (macOS), WASAPI (Windows)
* **Playback:** frames shown at the vertical blank and paced by the audio clock, seeking, frame step
* **Hardware decoding:** `--hwdec` with V4L2, VA-API, VideoToolbox and Direct3D 11, falling back to software
* **Self-contained:** decoders in pure Go, no external runtime dependencies, single static binary

### Download

Download the latest binaries from the [releases](https://github.com/gen2brain/iv/releases).

### Installation

```
CGO_ENABLED=0 go install github.com/gen2brain/iv/cmd/iv@latest
CGO_ENABLED=0 go install github.com/gen2brain/iv/cmd/vv@latest
```

These commands install `iv` and `vv` in `GOBIN`, you can point `GOBIN` to e.g. `/usr/local/bin` or `~/.local/bin`.
`CGO_ENABLED=0` gives a static binary, cgo is not needed on any platform.
Add `-ldflags "-s -w"` to strip debug symbols.

### Build tags

* `x11` - use X11 in macOS or Windows (e.g., via [XQuartz](https://en.wikipedia.org/wiki/XQuartz) or [Xming](https://en.wikipedia.org/wiki/Xming))

### Library usage
```
runtime.LockOSThread()

view, err := iv.New()
if err != nil {
    panic(err)
}

view.Display(context.Background(), img)
```
