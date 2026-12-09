package render

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"
)

// uniform returns a w x h image of one grey level.
func uniform(w, h int, level uint8) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = level
	}
	return img
}

// whiteCount counts the white dots of a 1-bit image.
func whiteCount(img *image.Paletted) int {
	n := 0
	for _, i := range img.Pix {
		n += int(i)
	}
	return n
}

func TestThreshold(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 4, 1))
	copy(img.Pix, []uint8{0, 127, 128, 255})
	out := threshold(img, midThreshold)
	if want := []uint8{0, 0, 1, 1}; !bytes.Equal(out.Pix, want) {
		t.Errorf("threshold(128) = %v, want %v", out.Pix, want)
	}
	out = threshold(img, narrowThreshold)
	if want := []uint8{0, 0, 0, 1}; !bytes.Equal(out.Pix, want) {
		t.Errorf("threshold(170) = %v, want %v", out.Pix, want)
	}
}

func TestThresholdUsesLuma(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 1))
	img.Set(0, 0, color.RGBA{R: 255, A: 255}) // red: luma 76, black
	img.Set(1, 0, color.RGBA{G: 255, A: 255}) // green: luma 150, white
	img.Set(2, 0, color.RGBA{B: 255, A: 255}) // blue: luma 29, black
	if got, want := threshold(img, midThreshold).Pix, []uint8{0, 1, 0}; !bytes.Equal(got, want) {
		t.Errorf("threshold of red, green, blue = %v, want %v", got, want)
	}
}

func TestDither(t *testing.T) {
	// Black and white stay as they are.
	if n := whiteCount(dither(uniform(16, 16, 0))); n != 0 {
		t.Errorf("black: %d white dots, want 0", n)
	}
	if n := whiteCount(dither(uniform(16, 16, 255))); n != 256 {
		t.Errorf("white: %d white dots, want 256", n)
	}
	// Mid-grey is half the dots of each 8x8 tile.
	if n := whiteCount(dither(uniform(16, 16, 128))); n != 128 {
		t.Errorf("mid-grey: %d white dots, want 128", n)
	}
	// Cells are 2x2 dots: the first row of the matrix (0, 8, 2, 10) at level 70 (thresholds
	// 8, 135, 40, 167 for those cells) gives white, black, white, black, each 2 dots wide.
	out := dither(uniform(8, 2, 70))
	want := []uint8{1, 1, 0, 0, 1, 1, 0, 0}
	if got := out.Pix[:8]; !bytes.Equal(got, want) {
		t.Errorf("row 0 = %v, want %v", got, want)
	}
	if got := out.Pix[8:16]; !bytes.Equal(got, want) {
		t.Errorf("row 1 = %v, want the same as row 0 %v", got, want)
	}
}

func TestToMonochrome(t *testing.T) {
	grey := uniform(LayoutWidth, 30, 160)

	// 576 dots, dithering: grey becomes dots.
	out := toMonochrome(grey, 576, true)
	if n := whiteCount(out); n == 0 || n == 576*30 {
		t.Errorf("576 dithered: %d white dots, want a mix", n)
	}
	// 576 dots, no dithering: 160 is above mid-grey, all white.
	if n := whiteCount(toMonochrome(grey, 576, false)); n != 576*30 {
		t.Errorf("576 threshold: %d white dots, want all", n)
	}
	// 384 dots: scaled by 2/3, and 160 is under the narrow threshold whatever dithering says.
	out = toMonochrome(grey, 384, true)
	if b := out.Bounds(); b.Dx() != 384 || b.Dy() != 20 {
		t.Errorf("384: size %v, want 384x20", b.Size())
	}
	if n := whiteCount(out); n != 0 {
		t.Errorf("384: %d white dots, want 0", n)
	}
}

func TestEncodePNGIsOneBit(t *testing.T) {
	data, err := encodePNG(dither(uniform(40, 10, 128)))
	if err != nil {
		t.Fatal(err)
	}
	// IHDR: 8-byte signature, 4-byte length, "IHDR", width, height, then the bit depth.
	if string(data[12:16]) != "IHDR" {
		t.Fatalf("no IHDR chunk")
	}
	if w, h, depth := binary.BigEndian.Uint32(data[16:20]), binary.BigEndian.Uint32(data[20:24]), data[24]; w != 40 || h != 10 || depth != 1 {
		t.Errorf("png is %dx%d at %d bits, want 40x10 at 1 bit", w, h, depth)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if r, _, _, _ := img.At(0, 0).RGBA(); r != 0 && r != 0xffff {
		t.Errorf("pixel is neither black nor white: %v", img.At(0, 0))
	}
}
