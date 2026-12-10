package render

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// These tests need a running Chromium, e.g.:
//
//	docker run --rm -p 9222:9222 chromedp/headless-shell
//	BBR_TEST_CHROME_URL=ws://127.0.0.1:9222 go test ./internal/render/
//
// Set BBR_TEST_RENDER_OUT to a directory to keep the PNGs and look at them.
func chromeURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("BBR_TEST_CHROME_URL")
	if u == "" {
		t.Skip("BBR_TEST_CHROME_URL is not set")
	}
	return u
}

func TestRenderNoBrowser(t *testing.T) {
	r := newTestRenderer(t, Options{})
	if _, err := r.Render(t.Context(), sampleParams("classic", 576)); !errors.Is(err, ErrNoBrowser) {
		t.Errorf("err = %v, want ErrNoBrowser", err)
	}
}

func TestRenderEveryTemplate(t *testing.T) {
	r := newTestRenderer(t, Options{ChromeURL: chromeURL(t)})
	out := os.Getenv("BBR_TEST_RENDER_OUT")

	version, err := r.BrowserVersion(t.Context())
	if err != nil {
		t.Fatalf("BrowserVersion: %v", err)
	}
	t.Logf("browser: %s", version)

	for _, name := range allTemplates {
		for _, width := range []int{576, 384} {
			start := time.Now()
			res, err := r.Render(t.Context(), sampleParams(name, width))
			if err != nil {
				t.Errorf("%s at %d: %v", name, width, err)
				continue
			}
			t.Logf("%s at %d: %dx%d, %d bytes, %s", name, width, res.Width, res.Height, len(res.Image), time.Since(start).Round(time.Millisecond))

			img, err := png.Decode(bytes.NewReader(res.Image))
			if err != nil {
				t.Errorf("%s at %d: %v", name, width, err)
				continue
			}
			if b := img.Bounds(); b.Dx() != width || b.Dy() != res.Height || res.Width != width {
				t.Errorf("%s at %d: image is %v, result says %dx%d", name, width, b.Size(), res.Width, res.Height)
			}
			if res.Height < 200 {
				t.Errorf("%s at %d: only %d dots tall, the page probably didn't load", name, width, res.Height)
			}
			if out != "" {
				file := filepath.Join(out, name+"-"+strconv.Itoa(width)+".png")
				if err := os.WriteFile(file, res.Image, 0o644); err != nil {
					t.Error(err)
				}
			}
		}
	}
}

func TestRenderLoadsFonts(t *testing.T) {
	r := newTestRenderer(t, Options{ChromeURL: chromeURL(t)})

	// A page that measures its text in the bundled font and in a fallback: the widths differ only
	// if the font loaded. The measure shows as the width of a black bar.
	dir := t.TempDir()
	css, err := os.ReadFile(filepath.Join(templatesDir, "base.css"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "base.css"), string(css))
	font, err := os.ReadFile(filepath.Join(templatesDir, "fonts", "IBMPlexMono-Regular.ttf"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "fonts", "IBMPlexMono-Regular.ttf"), string(font))
	writeFile(t, filepath.Join(dir, "page.html"), `<!doctype html><html><head><base href="{{.Base}}"><link rel="stylesheet" href="base.css"></head>
<body style="padding:0"><span style="display:inline-block;background:#000;color:#000;font-size:40px;white-space:pre">iiiiiiiiii</span></body></html>`)
	writeFile(t, filepath.Join(dir, "fallback.html"), `<!doctype html><html><head></head>
<body style="margin:0;width:576px"><span style="display:inline-block;background:#000;color:#000;font-family:serif;font-size:40px;white-space:pre">iiiiiiiiii</span></body></html>`)
	r2 := newTestRenderer(t, Options{ChromeURL: r.opts.ChromeURL, TemplatesDir: dir})

	barWidth := func(template string) int {
		p := sampleParams(template, 576)
		p.Dithering = false
		res, err := r2.Render(t.Context(), p)
		if err != nil {
			t.Fatalf("%s: %v", template, err)
		}
		img, _ := png.Decode(bytes.NewReader(res.Image))
		n := 0
		for x := 0; x < img.Bounds().Dx(); x++ {
			if r, _, _, _ := img.At(x, 10).RGBA(); r == 0 {
				n++
			}
		}
		return n
	}
	// Ten monospaced "i" at 40 px in Plex Mono are 10 x 0.6 em = 240 px; a proportional serif "i" is far narrower.
	if mono, serif := barWidth("page"), barWidth("fallback"); mono < 230 || mono > 250 || serif >= mono {
		t.Errorf("bar is %d px in Plex Mono and %d px in serif: the font didn't load", mono, serif)
	}
}

func TestRenderPageIsSandboxed(t *testing.T) {
	r := newTestRenderer(t, Options{ChromeURL: chromeURL(t)})

	// Images from another origin and an unknown path are refused, and the script must not run.
	// Either way the render must finish instead of waiting on a request.
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "page.html"), `<!doctype html><html><head><base href="{{.Base}}"></head>
<body style="margin:0;width:576px;background:#fff">
<img src="https://example.com/x.png" style="display:block;width:100px;height:100px;border:0">
<img src="fonts/missing.png" style="display:block;width:100px;height:100px;border:0">
<script>document.body.style.background = "#000"</script>
<div style="height:10px"></div></body></html>`)
	r2 := newTestRenderer(t, Options{ChromeURL: r.opts.ChromeURL, TemplatesDir: dir})

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	p := sampleParams("page", 576)
	p.Dithering = false
	res, err := r2.Render(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(res.Image))
	// The script must not have run: the far right of the page stays white.
	if r, _, _, _ := img.At(570, 205).RGBA(); r == 0 {
		t.Error("the page's script ran")
	}
}

func TestRenderReconnects(t *testing.T) {
	r := newTestRenderer(t, Options{ChromeURL: chromeURL(t)})
	if _, err := r.Render(t.Context(), sampleParams("classic", 576)); err != nil {
		t.Fatal(err)
	}
	// Drop the connection as a browser error would; the next render connects again.
	r.mu.Lock()
	r.browser.cancel()
	r.mu.Unlock()
	if _, err := r.Render(t.Context(), sampleParams("classic", 576)); err != nil {
		t.Fatalf("after losing the connection: %v", err)
	}
}

func TestRenderCancelled(t *testing.T) {
	r := newTestRenderer(t, Options{ChromeURL: chromeURL(t)})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Render(ctx, sampleParams("classic", 576)); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
