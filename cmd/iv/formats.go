package main

import (
	"bytes"
	"image"
	"image/gif"
	//_ "image/jpeg"
	"io"
	"os"
	"time"

	_ "github.com/biessek/golang-ico"
	_ "github.com/donatj/mpo"
	"github.com/gen2brain/folio/svg"
	"github.com/gen2brain/gav1d/avif"
	"github.com/gen2brain/h265/heic"
	_ "github.com/gen2brain/iv/cmd/iv/codec"
	"github.com/gen2brain/jpegn"
	"github.com/gen2brain/jxl"
	"github.com/gen2brain/pngn"
	"github.com/gen2brain/vpx/webp"
	_ "github.com/jbuchbinder/gopnm"
	_ "github.com/jsummers/gobmp"
	"github.com/mdouchement/hdr"
	_ "github.com/mdouchement/hdr/codec/pfm"
	_ "github.com/mdouchement/hdr/codec/rgbe"
	"github.com/mdouchement/hdr/hdrcolor"
	"github.com/mdouchement/hdr/tmo"
	_ "github.com/oov/psd"
	_ "github.com/samuel/go-pcx/pcx"
	_ "github.com/samuel/go-psp/psp"
	_ "github.com/xfmoulet/qoi"
	_ "golang.org/x/image/tiff"
)

var (
	formats = []string{".jpg", ".jpeg", ".png", ".apng", ".gif", ".bmp", ".webp", ".avif", ".avifs", ".jxl", ".heic",
		".ico", ".pcx", ".tif", ".tiff", ".pnm", ".pbm", ".pgm", ".ppm", ".svg", ".psd", ".psp", ".mpo", ".qoi",
		".hdr", ".pfm", ".icns", ".xbm", ".xpm"}

	animations = []string{".gif", ".png", ".apng", ".webp", ".avif", ".avifs", ".jxl", ".heic"}

	formatsMime = []string{"image/jpeg", "image/png", "image/apng", "image/gif", "image/bmp", "image/webp", "image/avif",
		"image/avif-sequence", "image/jxl", "image/heic", "image/vnd.microsoft.icon", "image/x-pcx", "image/tiff",
		"image/x-portable-anymap", "image/x-portable-bitmap", "image/x-portable-graymap", "image/x-portable-pixmap",
		"image/svg+xml", "image/vnd.adobe.photoshop", "application/x-paintshoppro", "image/mpo", "image/x-qoi",
		"image/vnd.radiance", "image/x-pfm", "image/icns", "image/x-xbitmap", "image/x-xpixmap"}

	animationsMime = []string{"image/png", "image/apng", "image/gif", "image/webp", "image/avif", "image/avif-sequence", "image/jxl", "image/heic"}
)

type hdrFloor struct{ hdr.Image }

func (m hdrFloor) HDRAt(x, y int) hdrcolor.Color {
	c := m.Image.HDRAt(x, y)
	if r, g, b, _ := c.HDRRGBA(); r <= 0 && g <= 0 && b <= 0 {
		return hdrcolor.RGB{R: 1e-6, G: 1e-6, B: 1e-6}
	}

	return c
}

var svgMagic = []string{"\xef\xbb\xbf", "<?xml", "<svg", "?<svg", "??<svg", "<!--", "<!DOCTYPE"}

func init() {
	for _, m := range svgMagic {
		image.RegisterFormat("svg", m, svg.Decode, svg.DecodeConfig)
	}
}

// decodeImage decodes a single image, using format-specific options where supported, else image.Decode.
func decodeImage(format string, r io.Reader) (image.Image, error) {
	switch format {
	case "JPEG":
		return jpegn.Decode(r, &jpegn.Options{AutoRotate: true})
	case "WEBP":
		return webp.Decode(r, webp.Options{AutoRotate: true, ToRGBA: true})
	case "AVIF", "AVIFS":
		return avif.Decode(r, avif.Options{AutoRotate: true})
	case "HEIC":
		return heic.Decode(r, heic.Options{AutoRotate: true})
	case "PNG", "APNG":
		return pngn.Decode(r, &pngn.Options{AutoRotate: true})
	default:
		img, _, err := image.Decode(r)
		if err != nil {
			return nil, err
		}

		if hdrImg, ok := img.(hdr.Image); ok {
			img = tmo.NewDefaultReinhard05(hdrFloor{hdrImg}).Perform()
		}

		return img, nil
	}
}

func decodeAll(fileInfo info) ([]image.Image, []time.Duration, error) {
	var err error
	var rc io.ReadCloser

	if fileInfo.IsURL {
		b, err := fetchURL(fileInfo.Name)
		if err != nil {
			return nil, nil, err
		}

		rc = io.NopCloser(bytes.NewReader(b))
	} else {
		rc, err = os.Open(fileInfo.Name)
		if err != nil {
			return nil, nil, err
		}
	}

	defer rc.Close()

	delay := make([]time.Duration, 0)
	images := make([]image.Image, 0)

	switch fileInfo.Format {
	case "GIF":
		ret, err := gif.DecodeAll(rc)
		if err != nil {
			return images, delay, err
		}

		images = composeGIF(ret)

		for _, d := range ret.Delay {
			if d < 2 {
				d = 10
			}

			delay = append(delay, time.Duration(d*10)*time.Millisecond)
		}
	case "APNG", "PNG":
		ret, err := pngn.DecodeAll(rc, &pngn.Options{AutoRotate: true})
		if err != nil {
			return images, delay, err
		}

		images = ret.Image
		for _, d := range ret.Delay {
			delay = append(delay, time.Duration(d*float64(time.Second)))
		}
	case "WEBP":
		ret, err := webp.DecodeAll(rc, webp.Options{AutoRotate: true, ToRGBA: true})
		if err != nil {
			return images, delay, err
		}

		images = ret.Image
		for _, d := range ret.Delay {
			delay = append(delay, time.Duration(d)*time.Millisecond)
		}
	case "AVIF", "AVIFS":
		ret, err := avif.DecodeAll(rc, avif.Options{AutoRotate: true})
		if err != nil {
			return images, delay, err
		}

		images = ret.Image
		for _, d := range ret.Delay {
			delay = append(delay, time.Duration(d*float64(time.Second)))
		}
	case "JXL":
		ret, err := jxl.DecodeAll(rc)
		if err != nil {
			return images, delay, err
		}

		images = ret.Image
		for _, d := range ret.Delay {
			delay = append(delay, time.Duration(d*float64(time.Second)))
		}
	case "HEIC":
		ret, err := heic.DecodeAll(rc, heic.Options{AutoRotate: true})
		if err != nil {
			return images, delay, err
		}

		images = ret.Image
		for _, d := range ret.Delay {
			delay = append(delay, time.Duration(d*float64(time.Second)))
		}
	}

	return images, delay, nil
}
