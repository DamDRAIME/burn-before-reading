package render

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// templatesDir is server/templates, from server/internal/render.
const templatesDir = "../../templates"

var allTemplates = []string{"classic", "dispatch", "poster", "receipt", "receipt-short", "ticket"}

func newTestRenderer(t *testing.T, opts Options) *Renderer {
	t.Helper()
	if opts.TemplatesDir == "" {
		opts.TemplatesDir = templatesDir
	}
	r, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(r.Close)
	return r
}

func sampleParams(template string, width int) Params {
	return Params{
		MessageID:      uuid.MustParse("3f9a2c1e-1111-4222-8333-444455556666"),
		SequenceNumber: 42,
		Content:        "Hello <script>alert(1)</script> & goodbye\nsecond line",
		Sender:         "Heidi",
		Location:       "Brussels",
		CreatedAt:      time.Date(2026, 11, 14, 13, 2, 0, 0, time.UTC),
		Template:       template,
		Width:          width,
		Dithering:      true,
		Timezone:       "Europe/Brussels",
	}
}

func TestNewLoadsTemplatesAndAssets(t *testing.T) {
	r := newTestRenderer(t, Options{})

	if got := r.Templates(576); !slices.Equal(got, allTemplates) {
		t.Errorf("Templates(576) = %v, want %v", got, allTemplates)
	}
	for _, key := range []string{"base.css", "fonts/Inter.ttf", "fonts/InterTight.ttf", "fonts/IBMPlexMono-Bold.ttf"} {
		if len(r.assets[key].body) == 0 {
			t.Errorf("asset %q not loaded", key)
		}
	}
	if _, ok := r.assets["fonts/OFL-Inter.txt"]; ok {
		t.Error("licence files must not be served")
	}
}

func TestNewErrors(t *testing.T) {
	if _, err := New(Options{TemplatesDir: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Error("missing directory: want an error")
	}
	if _, err := New(Options{TemplatesDir: t.TempDir()}); err == nil {
		t.Error("directory without templates: want an error")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "broken.html"), "{{if}}")
	if _, err := New(Options{TemplatesDir: dir}); err == nil {
		t.Error("broken template: want an error")
	}
}

func TestHTMLEveryTemplate(t *testing.T) {
	r := newTestRenderer(t, Options{})
	for _, name := range allTemplates {
		for _, width := range []int{576, 384} {
			html, err := r.HTML(sampleParams(name, width))
			if err != nil {
				t.Errorf("%s at %d: %v", name, width, err)
				continue
			}
			for _, want := range []string{
				`<base href="http://bbr.render/">`,
				"Hello &lt;script&gt;alert(1)&lt;/script&gt; &amp; goodbye\nsecond line",
				"3F9A2C1E",
				"0042",
				"14/11/2026", // 13:02 UTC is 14:02 in Brussels
				"14:02",
			} {
				if !strings.Contains(html, want) {
					t.Errorf("%s at %d: missing %q", name, width, want)
				}
			}
			if strings.Contains(html, "<script>") {
				t.Errorf("%s at %d: content is not escaped", name, width)
			}
			if strings.Contains(html, "{{") || strings.Contains(html, "{%") {
				t.Errorf("%s at %d: template syntax left in the output", name, width)
			}
		}
	}
}

func TestHTMLTemplateLogic(t *testing.T) {
	r := newTestRenderer(t, Options{})

	// receipt: the date is split into date and time, like a till does.
	html, err := r.HTML(sampleParams("receipt", 576))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"DATE 14/11/2026", "TIME 14:02", "SERVED BY</span><span>HEIDI", "<span>8</span><span>WORDS", "<span>53</span><span>CHARACTERS"} {
		if !strings.Contains(html, want) {
			t.Errorf("receipt: missing %q", want)
		}
	}

	// receipt: a date without a space prints whole.
	r.opts.DateLayout = "2006-01-02"
	if html, err = r.HTML(sampleParams("receipt", 576)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "<span>DATE</span><span>2026-11-14</span>") {
		t.Error("receipt: a date without a space should print in one piece")
	}
	r.opts.DateLayout = DefaultDateLayout

	// poster: the font size follows the length of the content.
	for _, tc := range []struct {
		length int
		size   string
	}{{90, "lg"}, {91, "md"}, {240, "md"}, {241, "sm"}} {
		p := sampleParams("poster", 576)
		p.Content = strings.Repeat("é", tc.length) // runes, not bytes
		html, err := r.HTML(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(html, "content--"+tc.size) {
			t.Errorf("poster with %d characters: want size %s", tc.length, tc.size)
		}
	}

	// ticket: counts above 4 digits get the long style.
	for _, tc := range []struct {
		seq  int64
		long bool
	}{{9999, false}, {10000, true}} {
		p := sampleParams("ticket", 576)
		p.SequenceNumber = tc.seq
		html, err := r.HTML(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(html, `class="count count--long"`); got != tc.long {
			t.Errorf("ticket #%d: count--long = %v, want %v", tc.seq, got, tc.long)
		}
	}
}

func TestHTMLErrors(t *testing.T) {
	r := newTestRenderer(t, Options{})
	for name, tc := range map[string]struct {
		edit func(*Params)
		want error
	}{
		"unknown template":  {func(p *Params) { p.Template = "nope" }, ErrUnknownTemplate},
		"override as name":  {func(p *Params) { p.Template = "384/poster" }, ErrUnknownTemplate},
		"zero width":        {func(p *Params) { p.Width = 0 }, ErrInvalidWidth},
		"too wide":          {func(p *Params) { p.Width = MaxWidth + 1 }, ErrInvalidWidth},
		"unknown time zone": {func(p *Params) { p.Timezone = "Mars/Olympus" }, ErrInvalidTimezone},
	} {
		p := sampleParams("classic", 576)
		tc.edit(&p)
		if _, err := r.HTML(p); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}

	p := sampleParams("classic", 576)
	p.Timezone = ""
	html, err := r.HTML(p)
	if err != nil || !strings.Contains(html, "14/11/2026 13:02") {
		t.Errorf("empty time zone: want UTC, got err %v", err)
	}
}

func TestWidthOverride(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.html"), "shared {{.PaperWidth}}")
	writeFile(t, filepath.Join(dir, "384", "a.html"), "narrow {{.PaperWidth}}")
	writeFile(t, filepath.Join(dir, "384", "b.html"), "only narrow")
	writeFile(t, filepath.Join(dir, "drafts", "c.html"), "not a width folder")
	r := newTestRenderer(t, Options{TemplatesDir: dir})

	if got := r.Templates(576); !slices.Equal(got, []string{"a"}) {
		t.Errorf("Templates(576) = %v", got)
	}
	if got := r.Templates(384); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("Templates(384) = %v", got)
	}
	for width, want := range map[int]string{576: "shared 576", 384: "narrow 384", 500: "shared 500"} {
		p := sampleParams("a", width)
		if got, err := r.HTML(p); err != nil || got != want {
			t.Errorf("a at %d = %q, %v; want %q", width, got, err, want)
		}
	}
	if _, err := r.HTML(sampleParams("b", 576)); !errors.Is(err, ErrUnknownTemplate) {
		t.Errorf("b at 576: err = %v, want ErrUnknownTemplate", err)
	}
}

func TestFuncs(t *testing.T) {
	for in, want := range map[string]int{
		"":                           0,
		"Hello, world!":              2,
		"it's 2 o'clock_x":           5, // it, s, 2, o, clock_x
		"café crème\nnaïve  ---  ok": 4,
	} {
		if got := wordCount(in); got != want {
			t.Errorf("wordCount(%q) = %d, want %d", in, got, want)
		}
	}
	for in, want := range map[string][]string{
		"14/11/2026 14:02":  {"14/11/2026", "14:02"},
		"14 NOV 2026 14:02": {"14 NOV 2026", "14:02"},
		"nospace":           {"nospace"},
		"trailing ":         {"trailing", ""},
	} {
		if got := rsplit(in, " "); !slices.Equal(got, want) {
			t.Errorf("rsplit(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolve(t *testing.T) {
	r := newTestRenderer(t, Options{})
	for url, want := range map[string]string{
		"http://bbr.render/page.html":           pageContentType,
		"http://bbr.render/base.css":            "text/css; charset=utf-8",
		"http://bbr.render/fonts/Inter.ttf":     "font/ttf",
		"http://bbr.render/fonts/../base.css":   "text/css; charset=utf-8",
		"http://bbr.render/fonts/OFL-Inter.txt": "",
		"http://bbr.render/../../go.mod":        "",
		"http://bbr.render/poster.html":         "",
		"http://bbr.render:8080/base.css":       "",
		"https://bbr.render/base.css":           "",
		"http://example.com/base.css":           "",
		"file:///etc/passwd":                    "",
		"data:text/plain,hi":                    "",
	} {
		_, contentType, ok := r.resolve(url, "<p>page</p>")
		if ok != (want != "") || contentType != want {
			t.Errorf("resolve(%q) = %q, %v; want %q", url, contentType, ok, want)
		}
	}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
