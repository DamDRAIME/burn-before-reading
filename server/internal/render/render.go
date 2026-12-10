// Package render turns a message into the 1-bit PNG a thermal printer prints.
//
//	message -> HTML, from an html/template in the templates directory
//	        -> screenshot by headless Chromium (a remote browser, e.g. the chromedp/headless-shell
//	           container): laid out at 576 CSS px, drawn at the paper's width in dots
//	        -> 1-bit image, with ordered dithering so greys and gradients print as dots
//
// Chromium never reads a file or the network: the page lives at http://bbr.render/, a host that
// doesn't exist, and every request it makes is paused and answered from memory by this package
// (the HTML, base.css and the fonts). Anything else is refused, so nothing in a message can make
// the browser fetch a URL.
//
// The package knows nothing about messages or printers: the caller fills Params.
package render

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	// LayoutWidth is the width in CSS pixels every template is laid out at (80 mm paper, 576 dots).
	// For narrower paper the screenshot is scaled: 384 dots (58 mm) gives x 2/3, the same ratio
	// as the printers' own fonts (32 characters per line instead of 48), so it simply prints smaller.
	LayoutWidth = 576

	// MaxWidth is the widest paper supported, in dots.
	MaxWidth = LayoutWidth

	// MaxPageHeight caps the height of a page in CSS pixels. Content is limited in length,
	// so only a broken template gets there; better an error than metres of paper.
	MaxPageHeight = 4000

	// DefaultDateLayout prints the date as "14/11/2026 14:02" (Go time layout).
	DefaultDateLayout = "02/01/2006 15:04"

	// DefaultTimeout bounds one render in the browser (navigation, fonts, screenshot).
	DefaultTimeout = 30 * time.Second

	// pageOrigin is the made-up origin the page is served from; see the package doc.
	pageOrigin = "http://bbr.render"
	pagePath   = "/page.html"
)

var (
	ErrUnknownTemplate = errors.New("unknown template")
	ErrInvalidWidth    = errors.New("invalid paper width")
	ErrInvalidTimezone = errors.New("invalid timezone")
	ErrPageTooTall     = errors.New("rendered page is too tall")
	ErrNoBrowser       = errors.New("no browser configured")
)

// Options configures a Renderer.
type Options struct {
	// ChromeURL is the debugging address of a running Chromium, e.g. "ws://renderer:9222".
	// Empty: HTML works, Render returns ErrNoBrowser.
	ChromeURL string

	// TemplatesDir holds the templates (*.html), base.css and fonts/. A template can be
	// overridden for one paper width in a folder named after it, e.g. "384/poster.html".
	TemplatesDir string

	// DateLayout is the Go time layout of the printed date. Default: DefaultDateLayout.
	DateLayout string

	// Timeout bounds one render in the browser. Default: DefaultTimeout.
	Timeout time.Duration
}

// Params is everything a render depends on: the message, and the printer it goes to.
type Params struct {
	MessageID      uuid.UUID
	SequenceNumber int64
	Content        string
	Sender         string
	Location       string // empty when unknown
	CreatedAt      time.Time

	Template  string // template name, without ".html"
	Width     int    // printable width in dots: 576 for 80 mm paper, 384 for 58 mm
	Dithering bool   // print greys as dots; ignored below LayoutWidth (see toMonochrome)
	Timezone  string // IANA name the date is printed in; empty means UTC
}

// Result is a rendered message.
type Result struct {
	Image  []byte // 1-bit PNG
	Width  int    // in dots, always Params.Width
	Height int    // in dots
}

// pageData is what every template receives. A struct rather than a map, so a typo in a
// template is an error when it runs, not a blank on paper.
type pageData struct {
	Base       string // base URL of base.css and fonts/
	PaperWidth int
	Content    string
	Sender     string
	Location   string
	Count      string // sequence number, at least 4 digits: "0042"
	Date       string // in the printer's time zone, upper case
	MessageID  string // first block of the UUID: "3f9a2c1e"
}

// asset is a file the page may load besides itself.
type asset struct {
	contentType string
	body        []byte
}

// Renderer renders messages with the templates of one directory. It is safe for concurrent
// use; renders run one at a time in the browser.
type Renderer struct {
	opts      Options
	templates map[string]*template.Template // "poster" or, for a width override, "384/poster"
	assets    map[string]asset              // "base.css", "fonts/Inter.ttf", …

	mu      sync.Mutex // guards the browser connection and serialises renders
	browser *browserConn
}

// New parses the templates and loads base.css and the fonts. It doesn't connect to the browser:
// that happens at the first Render, so the server starts even while the browser is down.
func New(opts Options) (*Renderer, error) {
	if opts.DateLayout == "" {
		opts.DateLayout = DefaultDateLayout
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	info, err := os.Stat(opts.TemplatesDir)
	if err != nil {
		return nil, fmt.Errorf("templates directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("templates directory: %s is not a directory", opts.TemplatesDir)
	}

	r := &Renderer{
		opts:      opts,
		templates: map[string]*template.Template{},
		assets:    map[string]asset{},
	}
	root := os.DirFS(opts.TemplatesDir)
	err = fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := path.Ext(name)
		switch {
		case ext == ".html":
			return r.addTemplate(root, name)
		case contentTypes[ext] != "":
			body, err := fs.ReadFile(root, name)
			if err != nil {
				return err
			}
			r.assets[name] = asset{contentType: contentTypes[ext], body: body}
		}
		return nil // licences and other files are not served
	})
	if err != nil {
		return nil, fmt.Errorf("load templates from %s: %w", opts.TemplatesDir, err)
	}
	if len(r.templates) == 0 {
		return nil, fmt.Errorf("no template (*.html) in %s", opts.TemplatesDir)
	}
	return r, nil
}

// contentTypes lists the assets served to the page, by extension. Go's mime package doesn't know
// fonts without the system's mime.types, which the distroless image doesn't have.
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".ttf":   "font/ttf",
	".otf":   "font/otf",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".png":   "image/png",
	".svg":   "image/svg+xml",
}

// addTemplate parses one template: "poster.html" at the root, or "384/poster.html" as the
// override of poster for 384-dot paper.
func (r *Renderer) addTemplate(root fs.FS, name string) error {
	dir, file := path.Split(name)
	key := strings.TrimSuffix(file, ".html")
	if dir != "" {
		width, err := strconv.Atoi(strings.TrimSuffix(dir, "/"))
		if err != nil || width <= 0 {
			return nil // not a width folder: ignored
		}
		key = strconv.Itoa(width) + "/" + key
	}
	src, err := fs.ReadFile(root, name)
	if err != nil {
		return err
	}
	t, err := template.New(file).Funcs(funcs).Parse(string(src))
	if err != nil {
		return err
	}
	r.templates[key] = t
	return nil
}

// Templates lists the templates available at a paper width, shared or specific to it, sorted.
func (r *Renderer) Templates(width int) []string {
	names := map[string]bool{}
	prefix := strconv.Itoa(width) + "/"
	for key := range r.templates {
		if !strings.Contains(key, "/") {
			names[key] = true
		} else if name, ok := strings.CutPrefix(key, prefix); ok {
			names[name] = true
		}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// template returns the template for a paper width: its override if there is one, else the shared one.
func (r *Renderer) template(name string, width int) (*template.Template, error) {
	if t, ok := r.templates[strconv.Itoa(width)+"/"+name]; ok {
		return t, nil
	}
	if t, ok := r.templates[name]; ok && !strings.Contains(name, "/") {
		return t, nil
	}
	return nil, fmt.Errorf("%w %q, expected one of: %s", ErrUnknownTemplate, name, strings.Join(r.Templates(width), ", "))
}

// HTML fills the template with the message, as the browser receives it. Handy for debugging
// and previews; it doesn't need the browser.
func (r *Renderer) HTML(p Params) (string, error) {
	if p.Width <= 0 || p.Width > MaxWidth {
		return "", fmt.Errorf("%w: %d dots, expected 1 to %d", ErrInvalidWidth, p.Width, MaxWidth)
	}
	t, err := r.template(p.Template, p.Width)
	if err != nil {
		return "", err
	}
	data, err := r.pageData(p)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("template %s: %w", p.Template, err)
	}
	return buf.String(), nil
}

// pageData builds the variables every template receives.
func (r *Renderer) pageData(p Params) (pageData, error) {
	loc := time.UTC
	if p.Timezone != "" {
		var err error
		if loc, err = time.LoadLocation(p.Timezone); err != nil {
			return pageData{}, fmt.Errorf("%w %q: %w", ErrInvalidTimezone, p.Timezone, err)
		}
	}
	id, _, _ := strings.Cut(p.MessageID.String(), "-") // "3f9a2c1e-…" -> "3f9a2c1e"
	return pageData{
		Base:       pageOrigin + "/",
		PaperWidth: p.Width,
		Content:    p.Content,
		Sender:     p.Sender,
		Location:   p.Location,
		Count:      fmt.Sprintf("%04d", p.SequenceNumber),
		Date:       strings.ToUpper(p.CreatedAt.In(loc).Format(r.opts.DateLayout)),
		MessageID:  id,
	}, nil
}

// Close disconnects from the browser. The Renderer can't render afterwards.
func (r *Renderer) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disconnectLocked()
}

// -- Template functions ----

// funcs are the functions templates can use, named after the Jinja2 filters they replace.
var funcs = template.FuncMap{
	"upper":     strings.ToUpper,
	"wordcount": wordCount,
	"runes":     utf8.RuneCountInString,
	"rsplit":    rsplit,
}

// wordRe matches a word like Python's \w+ (Jinja2's wordcount filter): letters, digits, underscore.
var wordRe = regexp.MustCompile(`[\p{L}\p{N}_]+`)

// wordCount counts the words of s, like Jinja2's wordcount filter.
func wordCount(s string) int {
	return len(wordRe.FindAllStringIndex(s, -1))
}

// rsplit splits s at the last sep, like Python's s.rsplit(sep, 1): one element if sep isn't in s.
func rsplit(s, sep string) []string {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return []string{s}
	}
	return []string{s[:i], s[i+len(sep):]}
}

// assetPath maps a URL path the page requests to an asset key: "/fonts/Inter.ttf" -> "fonts/Inter.ttf".
// It refuses anything that tries to leave the templates directory.
func assetPath(urlPath string) (string, bool) {
	clean := path.Clean("/" + urlPath)
	key := strings.TrimPrefix(clean, "/")
	if key == "" || key == "." || filepath.IsAbs(key) || strings.HasPrefix(key, "..") {
		return "", false
	}
	return key, true
}
