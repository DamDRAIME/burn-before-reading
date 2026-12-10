package render

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"math"
	"net/url"
	"sync"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

// pageCSP is sent with the page: it may load its own assets only, and run no script.
const pageCSP = "default-src " + pageOrigin + "; style-src " + pageOrigin + " 'unsafe-inline'; script-src 'none'"

// browserConn is a connection to the remote browser. Each render opens a tab in it.
type browserConn struct {
	ctx     context.Context // chromedp context holding the browser; never has a timeout
	cancel  func()
	version string
}

// Render renders the message as the 1-bit PNG to print.
//
// The image is always pure black and white, so the printer prints it as is:
//   - 576 dots, dithering on:  ordered dithering, greys and gradients become dots;
//   - 576 dots, dithering off: threshold at mid-grey;
//   - narrower paper:          generous threshold, whatever the dithering setting.
//
// Renders run one at a time. After a browser error the connection is dropped and the next
// Render reconnects, so a restart of the browser container heals by itself.
func (r *Renderer) Render(ctx context.Context, p Params) (Result, error) {
	html, err := r.HTML(p)
	if err != nil {
		return Result{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	shot, err := r.screenshotLocked(ctx, html, p.Width)
	if err != nil {
		return Result{}, err
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		return Result{}, fmt.Errorf("decode screenshot: %w", err)
	}
	mono := toMonochrome(img, p.Width, p.Dithering)
	out, err := encodePNG(mono)
	if err != nil {
		return Result{}, err
	}
	return Result{Image: out, Width: mono.Rect.Dx(), Height: mono.Rect.Dy()}, nil
}

// BrowserVersion connects to the browser if needed and returns its product name, e.g.
// "HeadlessChrome/131.0.6778.85". Useful as a startup or health check.
func (r *Renderer) BrowserVersion(ctx context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, err := r.connectLocked(ctx)
	if err != nil {
		return "", err
	}
	return b.version, nil
}

// connectLocked returns the browser connection, connecting first if there is none. r.mu must be held.
func (r *Renderer) connectLocked(ctx context.Context) (*browserConn, error) {
	if r.opts.ChromeURL == "" {
		return nil, ErrNoBrowser
	}
	if r.browser != nil && r.browser.ctx.Err() == nil {
		return r.browser, nil
	}
	r.disconnectLocked()

	// The browser lives as long as the context of the first call: not ctx, which is one render's.
	allocCtx, cancelAlloc := remote.NewAllocator(context.Background(), r.opts.ChromeURL)
	bctx, cancelBrowser := chromedp.NewContext(allocCtx)
	cancel := func() { cancelBrowser(); cancelAlloc() }

	// Connecting has its own timeouts (discovery and dial); stop waiting if ctx ends first.
	stop := context.AfterFunc(ctx, cancel)
	v, err := chromedp.CallBrowser(bctx, browser.GetVersion, cdp.Empty{})
	if !stop() || err != nil {
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("connect to browser: %w", err)
	}
	r.browser = &browserConn{ctx: bctx, cancel: cancel, version: v.Product}
	return r.browser, nil
}

// disconnectLocked drops the browser connection, if any. The remote browser keeps running. r.mu must be held.
func (r *Renderer) disconnectLocked() {
	if r.browser != nil {
		r.browser.cancel()
		r.browser = nil
	}
}

// screenshotLocked renders the page in a new tab and returns its PNG screenshot. r.mu must be held.
func (r *Renderer) screenshotLocked(ctx context.Context, html string, width int) ([]byte, error) {
	b, err := r.connectLocked(ctx)
	if err != nil {
		return nil, err
	}

	tabCtx, closeTab := chromedp.NewContext(b.ctx)
	defer closeTab()
	stop := context.AfterFunc(ctx, closeTab) // the caller gave up, e.g. shutdown
	defer stop()
	runCtx, cancel := context.WithTimeout(tabCtx, r.opts.Timeout)
	defer cancel()

	shot, err := chromedp.Run(runCtx, r.capture(html, width))
	switch {
	case err == nil:
		return shot, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, ErrPageTooTall):
		return nil, err // the page's fault, not the browser's
	case errors.Is(err, context.DeadlineExceeded):
		err = fmt.Errorf("render timed out after %s", r.opts.Timeout)
	}
	// Whatever went wrong, start from a fresh connection next time.
	r.disconnectLocked()
	return nil, fmt.Errorf("browser: %w", err)
}

// capture is the action run in the tab: lay out the page at LayoutWidth, drawn at width dots,
// serve its requests, wait for the fonts, and screenshot the whole page.
func (r *Renderer) capture(html string, width int) chromedp.Action[[]byte] {
	return func(ctx context.Context, t *chromedp.Target) ([]byte, error) {
		// Screenshot pixels per CSS pixel: 1 at 576 dots, 2/3 at 384. Chromium lays the page out
		// once and draws it at the paper's resolution, so text stays sharp.
		if _, err := cdp.Call(ctx, t, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             LayoutWidth,
			Height:            100, // the screenshot takes the full page height
			DeviceScaleFactor: float64(width) / LayoutWidth,
		}); err != nil {
			return nil, fmt.Errorf("set viewport: %w", err)
		}

		// Answer every request of the page from memory. Subscribe before enabling, so none is missed.
		serveCtx, stopServing := context.WithCancel(ctx)
		var serving sync.WaitGroup
		defer func() { stopServing(); serving.Wait() }()
		paused := cdp.Events(serveCtx, t, fetch.RequestPaused)
		serving.Go(func() {
			for ev, err := range paused {
				if err != nil {
					return
				}
				r.answer(serveCtx, t, ev, html)
			}
		})
		if _, err := cdp.Call(ctx, t, fetch.Enable, fetch.EnableParams{
			Patterns: []*fetch.RequestPattern{{URLPattern: "*"}},
		}); err != nil {
			return nil, fmt.Errorf("intercept requests: %w", err)
		}

		if _, err := chromedp.Navigate(pageOrigin+pagePath)(ctx, t); err != nil {
			return nil, fmt.Errorf("load page: %w", err)
		}
		// The load event can come before the fonts are in: wait for them, or text is drawn in a fallback font.
		if _, err := chromedp.Evaluate[string](`document.fonts.ready.then(f => f.status)`, chromedp.EvalAwaitPromise)(ctx, t); err != nil {
			return nil, fmt.Errorf("wait for fonts: %w", err)
		}

		metrics, err := cdp.Call(ctx, t, page.GetLayoutMetrics, cdp.Empty{})
		if err != nil {
			return nil, fmt.Errorf("measure page: %w", err)
		}
		if metrics.CSSContentSize == nil {
			return nil, errors.New("measure page: no content size")
		}
		height := math.Ceil(metrics.CSSContentSize.Height)
		if height > MaxPageHeight {
			return nil, fmt.Errorf("%w: %.0f px, at most %d", ErrPageTooTall, height, MaxPageHeight)
		}
		height = max(height, 1)

		shot, err := cdp.Call(ctx, t, page.CaptureScreenshot, page.CaptureScreenshotParams{
			Format:                page.CaptureScreenshotFormatPng,
			Clip:                  &page.Viewport{Width: LayoutWidth, Height: height, Scale: 1},
			CaptureBeyondViewport: new(true),
		})
		if err != nil {
			return nil, fmt.Errorf("screenshot: %w", err)
		}
		return shot.Data, nil
	}
}

// answer responds to one paused request: the page, one of its assets, or a refusal.
func (r *Renderer) answer(ctx context.Context, t *chromedp.Target, ev fetch.EventRequestPaused, html string) {
	// Errors of the calls below are ignored: the page then misses a file, which shows in the
	// render or times out, and the tab closes with the render anyway.
	if body, contentType, ok := r.resolve(ev.Request.URL, html); ok {
		headers := []*fetch.HeaderEntry{
			{Name: "Content-Type", Value: contentType},
			{Name: "Cache-Control", Value: "no-store"},
		}
		if contentType == pageContentType {
			headers = append(headers, &fetch.HeaderEntry{Name: "Content-Security-Policy", Value: pageCSP})
		}
		_, _ = cdp.Call(ctx, t, fetch.FulfillRequest, fetch.FulfillRequestParams{
			RequestID:       ev.RequestID,
			ResponseCode:    200,
			ResponseHeaders: headers,
			Body:            body,
		})
		return
	}
	_, _ = cdp.Call(ctx, t, fetch.FailRequest, fetch.FailRequestParams{
		RequestID:   ev.RequestID,
		ErrorReason: network.ErrorReasonBlockedByClient,
	})
}

const pageContentType = "text/html; charset=utf-8"

// resolve returns what to answer to a request of the page: the page itself, or one of the
// assets. ok is false for anything else, which is refused.
func (r *Renderer) resolve(rawURL, html string) (body []byte, contentType string, ok bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme+"://"+u.Host != pageOrigin {
		return nil, "", false
	}
	if u.Path == pagePath {
		return []byte(html), pageContentType, true
	}
	key, ok := assetPath(u.Path)
	if !ok {
		return nil, "", false
	}
	a, ok := r.assets[key]
	return a.body, a.contentType, ok
}
