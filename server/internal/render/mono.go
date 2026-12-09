package render

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"

	xdraw "golang.org/x/image/draw"
)

const (
	// midThreshold (0-255): without dithering, pixels darker than this print black.
	midThreshold = 128
	// narrowThreshold: on scaled-down paper, thin strokes and rules (a 2 px line becomes
	// 1.33 dots) turn grey; a higher threshold keeps them solid.
	narrowThreshold = 170
)

// bayer4 is the 4x4 ordered-dithering matrix; each cell covers 2x2 dots, like the website.
var bayer4 = [4][4]float64{{0, 8, 2, 10}, {12, 4, 14, 6}, {3, 11, 1, 9}, {15, 7, 13, 5}}

// monoPalette is black (index 0) and white (index 1). With two colours, image/png writes a
// 1-bit image.
var monoPalette = color.Palette{color.Gray{Y: 0}, color.Gray{Y: 255}}

// toMonochrome scales the screenshot to width dots if needed, and converts it to pure black and white:
//   - width >= LayoutWidth, dithering on:  ordered dithering, greys and gradients become dots;
//   - width >= LayoutWidth, dithering off: threshold at mid-grey;
//   - narrower paper: generous threshold, whatever dithering says. Scaling turns thin strokes
//     and rules grey: dithered, they'd print as broken dots; thresholded, they stay solid.
func toMonochrome(img image.Image, width int, dithering bool) *image.Paletted {
	img = scaleToWidth(img, width)
	switch {
	case width < LayoutWidth:
		return threshold(img, narrowThreshold)
	case dithering:
		return dither(img)
	default:
		return threshold(img, midThreshold)
	}
}

// scaleToWidth resizes img to width pixels, keeping its aspect ratio. Widths that don't scale to
// a whole number of dots (e.g. 500) come out of the browser one dot off.
func scaleToWidth(img image.Image, width int) image.Image {
	b := img.Bounds()
	if b.Dx() == width {
		return img
	}
	height := max(1, int(float64(b.Dy())*float64(width)/float64(b.Dx())+0.5))
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
	return dst
}

// luma returns the grey level (0-255) of the pixel at x, y, with the same weights as Pillow's
// convert("L") (ITU-R 601-2).
func luma(img image.Image, x, y int) uint8 {
	r, g, b, _ := img.At(x, y).RGBA() // 16 bits per channel
	return uint8((19595*r + 38470*g + 7471*b + 1<<15) >> 24)
}

// threshold converts img to 1-bit without dithering: pixels darker than level become black.
func threshold(img image.Image, level uint8) *image.Paletted {
	b := img.Bounds()
	out := image.NewPaletted(image.Rect(0, 0, b.Dx(), b.Dy()), monoPalette)
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			if luma(img, b.Min.X+x, b.Min.Y+y) >= level {
				out.SetColorIndex(x, y, 1)
			}
		}
	}
	return out
}

// dither converts img to 1-bit with ordered dithering, like the website: black and white stay as
// they are, greys become dots (a 4x4 Bayer matrix, each cell 2x2 dots).
func dither(img image.Image) *image.Paletted {
	b := img.Bounds()
	out := image.NewPaletted(image.Rect(0, 0, b.Dx(), b.Dy()), monoPalette)
	for y := 0; y < b.Dy(); y++ {
		row := bayer4[(y/2)%4]
		for x := 0; x < b.Dx(); x++ {
			t := (row[(x/2)%4] + 0.5) / 16 * 255
			if float64(luma(img, b.Min.X+x, b.Min.Y+y)) > t {
				out.SetColorIndex(x, y, 1)
			}
		}
	}
	return out
}

// encodePNG encodes the 1-bit image, at the best compression: it's stored and sent to the printer.
func encodePNG(img *image.Paletted) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	return buf.Bytes(), nil
}
