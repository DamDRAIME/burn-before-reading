package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
)

const (
	maxWidth  = 576  // dots: 80 mm paper
	maxHeight = 4000 // dots: about 50 cm of paper
	stripRows = 128  // rows per GS v 0 command: cheap printers have small buffers
)

// encodeImage turns img into ESC/POS raster commands (GS v 0), one per strip of up to
// stripRows rows. Each pixel becomes one bit, 8 per byte with the leftmost pixel in the most
// significant bit; 1 means black, which here is any pixel darker than mid-grey.
func encodeImage(img image.Image) []byte {
	bounds := img.Bounds()
	rowBytes := (bounds.Dx() + 7) / 8 // number of bytes per row, rounded up
	var out []byte
	for top := 0; top < bounds.Dy(); top += stripRows {
		rows := min(stripRows, bounds.Dy()-top)
		out = append(out, 0x1D, 'v', '0', 0,
			byte(rowBytes), byte(rowBytes>>8), // little-endian
			byte(rows), byte(rows>>8))
		for y := top; y < top+rows; y++ {
			line := make([]byte, rowBytes)
			for x := 0; x < bounds.Dx(); x++ {
				gray := color.GrayModel.Convert(img.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.Gray)
				if gray.Y < 128 {
					line[x/8] |= 0x80 >> (x % 8)
				}
			}
			out = append(out, line...)
		}
	}
	return out
}

// decodeImage decodes the PNG sent by the server. It reads the size from the header first and
// refuses an image larger than maxWidth × maxHeight before its pixels take any memory.
func decodeImage(data []byte) (image.Image, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decoding image: %w", err)
	}
	if cfg.Width < 1 || cfg.Height < 1 {
		return nil, fmt.Errorf("decoding image: image has invalid dimensions (%dx%d)", cfg.Width, cfg.Height)
	}
	if cfg.Width > maxWidth || cfg.Height > maxHeight {
		return nil, fmt.Errorf("decoding image: image (%dx%d) exceeds maximum allowed dimensions: %dx%d", cfg.Width, cfg.Height, maxWidth, maxHeight)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decoding image: %w", err)
	}
	return img, nil
}

// encodeJob returns every byte to send for one receipt: a reset (ESC @), the image,
// feedLines line feeds, then a cut (GS V) if cut is true.
func encodeJob(img image.Image, feedLines int, cut bool) []byte {
	out := []byte{0x1B, '@'}
	out = append(out, encodeImage(img)...)
	if feedLines > 0 {
		out = append(out, bytes.Repeat([]byte{'\n'}, feedLines)...)
	}
	if cut {
		out = append(out, 0x1D, 'V', 'B', 0)
	}
	return out
}
