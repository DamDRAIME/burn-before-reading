package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

// whiteImage returns a w×h image with every pixel white.
// A new image.Gray starts all black (0), so it has to be filled.
func whiteImage(w, h int) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	return img
}

// encodePNG returns img as PNG bytes, as the server would send them.
func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encoding PNG: %v", err)
	}
	return buf.Bytes()
}

func TestEncodeImageExactBytes(t *testing.T) {
	img := whiteImage(9, 1)
	img.SetGray(0, 0, color.Gray{Y: 0}) // first pixel of byte 1
	img.SetGray(8, 0, color.Gray{Y: 0}) // first pixel of byte 2

	got := encodeImage(img)
	want := []byte{
		0x1D, 'v', '0', 0, // GS v 0, normal mode
		2, 0, // 2 bytes per row
		1, 0, // 1 row
		0x80, 0x80, // the pixels
	}
	if !bytes.Equal(got, want) {
		t.Errorf("got  % x\nwant % x", got, want)
	}
}

func TestEncodeImageGreyThreshold(t *testing.T) {
	img := whiteImage(8, 1)
	img.SetGray(0, 0, color.Gray{Y: 127}) // darker than mid-grey: black
	img.SetGray(1, 0, color.Gray{Y: 128}) // mid-grey: white

	got := encodeImage(img)
	if pixels := got[8]; pixels != 0x80 {
		t.Errorf("pixels = %08b, want 10000000", pixels)
	}
}

func TestEncodeImageNotAtOrigin(t *testing.T) {
	// An image's bounds don't have to start at (0, 0), e.g. after SubImage.
	full := whiteImage(16, 2)
	full.SetGray(8, 1, color.Gray{Y: 0})
	sub := full.SubImage(image.Rect(8, 1, 16, 2)) // 8×1, its first pixel is the black one

	got := encodeImage(sub)
	want := []byte{0x1D, 'v', '0', 0, 1, 0, 1, 0, 0x80}
	if !bytes.Equal(got, want) {
		t.Errorf("got  % x\nwant % x", got, want)
	}
}

func TestEncodeImageStrips(t *testing.T) {
	img := whiteImage(8, stripRows+2) // 1 byte per row

	got := encodeImage(img)
	if want := 8 + stripRows + 8 + 2; len(got) != want {
		t.Fatalf("length = %d, want %d (two headers, %d rows)", len(got), want, stripRows+2)
	}
	first := got[:8]
	second := got[8+stripRows : 8+stripRows+8]
	if want := []byte{0x1D, 'v', '0', 0, 1, 0, stripRows, 0}; !bytes.Equal(first, want) {
		t.Errorf("first header = % x, want % x", first, want)
	}
	if want := []byte{0x1D, 'v', '0', 0, 1, 0, 2, 0}; !bytes.Equal(second, want) {
		t.Errorf("second header = % x, want % x", second, want)
	}
}

func TestDecodeImage(t *testing.T) {
	img, err := decodeImage(encodePNG(t, whiteImage(maxWidth, 10)))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if b := img.Bounds(); b.Dx() != maxWidth || b.Dy() != 10 {
		t.Errorf("size = %dx%d, want %dx10", b.Dx(), b.Dy(), maxWidth)
	}
}

func TestDecodeImageRefused(t *testing.T) {
	tests := map[string][]byte{
		"too wide":  encodePNG(t, whiteImage(maxWidth+1, 10)),
		"too tall":  encodePNG(t, whiteImage(8, maxHeight+1)),
		"not a PNG": []byte("not a png"),
		"empty":     nil,
		"cut short": encodePNG(t, whiteImage(8, 8))[:40], // valid header, missing pixels
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			img, err := decodeImage(data)
			if err == nil {
				t.Fatalf("no error, got a %v image", img.Bounds().Size())
			}
			if !strings.HasPrefix(err.Error(), "decoding image: ") {
				t.Errorf("error %q doesn't start with \"decoding image: \"", err)
			}
		})
	}
}

func TestEncodeJob(t *testing.T) {
	img := whiteImage(8, 1)
	raster := encodeImage(img)

	tests := []struct {
		name      string
		feedLines int
		cut       bool
		end       []byte // what comes after the image
	}{
		{"feed and cut", 3, true, []byte{'\n', '\n', '\n', 0x1D, 'V', 'B', 0}},
		{"feed, no cut", 3, false, []byte{'\n', '\n', '\n'}},
		{"no feed, cut", 0, true, []byte{0x1D, 'V', 'B', 0}},
		{"nothing", 0, false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := encodeJob(img, tt.feedLines, tt.cut)

			want := []byte{0x1B, '@'} // reset
			want = append(want, raster...)
			want = append(want, tt.end...)
			if !bytes.Equal(got, want) {
				t.Errorf("got  % x\nwant % x", got, want)
			}
		})
	}
}
