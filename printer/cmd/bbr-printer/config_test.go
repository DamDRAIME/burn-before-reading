package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testURL         = "https://www.example.com"
	testConfigToken = "bbr_printer_secret"
)

// writeConfig writes content to a config file in a temporary folder, deleted after the test,
// and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing config: %v", err)
	}
	return path
}

// configFile returns a config with the given [api] base_url and token. extra is added after
// them: more [api] keys, then other sections.
func configFile(baseURL, token, extra string) string {
	return fmt.Sprintf("[api]\nbase_url = %q\ntoken = %q\n%s\n", baseURL, token, extra)
}

func TestLoadConfigMinimal(t *testing.T) {
	cfg, err := loadConfig(writeConfig(t, configFile(testURL, testConfigToken, "")))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := Config{
		LogLevel: slog.LevelInfo,
		API:      APIConfig{BaseURL: testURL, Token: testConfigToken, Timeout: defaultTimeout},
		Loop: LoopConfig{
			PollInterval:      defaultPollInterval,
			HeartbeatInterval: defaultHeartbeatInterval,
			MaxBackoff:        defaultMaxBackoff,
		},
		Printer: PrinterConfig{Device: defaultDevice, Cut: defaultCut, FeedLines: defaultFeedLines},
	}
	if cfg != want {
		t.Errorf("config = %+v\nwant     %+v", cfg, want)
	}
}

func TestLoadConfigEveryKey(t *testing.T) {
	content := `log_level = "DEBUG"

[api]
base_url = "http://localhost:8080"
token = "bbr_printer_secret"
timeout = "5s"

[loop]
poll_interval = "2s"
heartbeat_interval = "15s"
max_backoff = "2m"

[printer]
device = "/dev/usb/lp1"
cut = false
feed_lines = 0
`
	cfg, err := loadConfig(writeConfig(t, content))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := Config{
		LogLevel: slog.LevelDebug,
		API:      APIConfig{BaseURL: "http://localhost:8080", Token: testConfigToken, Timeout: 5 * time.Second},
		Loop:     LoopConfig{PollInterval: 2 * time.Second, HeartbeatInterval: 15 * time.Second, MaxBackoff: 2 * time.Minute},
		Printer:  PrinterConfig{Device: "/dev/usb/lp1", Cut: false, FeedLines: 0},
	}
	if cfg != want {
		t.Errorf("config = %+v\nwant     %+v", cfg, want)
	}
}

func TestLoadConfigExample(t *testing.T) {
	// The example shipped in deploy/ must load as it is, with the defaults it claims to show.
	cfg, err := loadConfig(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Loop.HeartbeatInterval != defaultHeartbeatInterval || cfg.API.Timeout != defaultTimeout ||
		cfg.Printer.FeedLines != defaultFeedLines {
		t.Errorf("the example's values differ from the defaults: %+v", cfg)
	}
}

func TestLoadConfigTrailingSlash(t *testing.T) {
	cfg, err := loadConfig(writeConfig(t, configFile(testURL+"/", testConfigToken, "")))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.API.BaseURL != testURL {
		t.Errorf("base_url = %q, want %q", cfg.API.BaseURL, testURL)
	}
}

func TestLoadConfigProblems(t *testing.T) {
	tests := map[string]struct {
		content string
		want    string // part of the error
	}{
		"misspelled key":         {configFile(testURL, testConfigToken, "[loop]\npoll_intervall = \"5s\""), "unknown key loop.poll_intervall"},
		"bad token":              {configFile(testURL, "secret", ""), "api.token must start with bbr_printer_"},
		"missing token":          {"[api]\nbase_url = \"https://www.example.com\"\n", "api.token must start with bbr_printer_"},
		"missing base_url":       {"[api]\ntoken = \"bbr_printer_secret\"\n", "api.base_url must be an HTTP or HTTPS URL"},
		"not HTTP":               {configFile("ftp://www.example.com", testConfigToken, ""), "api.base_url must be an HTTP or HTTPS URL"},
		"ends with /api/v1":      {configFile(testURL+"/api/v1", testConfigToken, ""), "must not end with /api/v1"},
		"ends with /api/v1/":     {configFile(testURL+"/api/v1/", testConfigToken, ""), "must not end with /api/v1"},
		"zero timeout":           {configFile(testURL, testConfigToken, "timeout = \"0s\""), "api.timeout must be positive"},
		"heartbeat too slow":     {configFile(testURL, testConfigToken, "[loop]\nheartbeat_interval = \"20s\""), "loop.heartbeat_interval must be under 20s"},
		"zero heartbeat":         {configFile(testURL, testConfigToken, "[loop]\nheartbeat_interval = \"0s\""), "loop.heartbeat_interval must be positive"},
		"zero poll interval":     {configFile(testURL, testConfigToken, "[loop]\npoll_interval = \"0s\""), "loop.poll_interval must be positive"},
		"backoff under the poll": {configFile(testURL, testConfigToken, "[loop]\npoll_interval = \"30s\"\nmax_backoff = \"10s\""), "loop.max_backoff must be at least 30s"},
		"negative feed lines":    {configFile(testURL, testConfigToken, "[printer]\nfeed_lines = -1"), "printer.feed_lines must be non-negative"},
		"unknown log level":      {"log_level = \"LOUD\"\n" + configFile(testURL, testConfigToken, ""), "LOUD"},
		"not a duration":         {configFile(testURL, testConfigToken, "timeout = \"soon\""), "soon"},
		"not TOML":               {"this is not toml", "config.toml"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig(writeConfig(t, tt.content))
			if err == nil {
				t.Fatalf("no error, want one containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadConfigReportsEveryProblem(t *testing.T) {
	_, err := loadConfig(writeConfig(t, configFile("www.example.com", "secret", "[printer]\nfeed_lines = -1")))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"api.token", "api.base_url", "printer.feed_lines"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to mention %s", err, want)
		}
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	_, err := loadConfig(filepath.Join(t.TempDir(), "missing.toml"))
	if err == nil {
		t.Fatal("no error for a missing file")
	}
	if !strings.Contains(err.Error(), "missing.toml") {
		t.Errorf("error = %q, want it to name the file", err)
	}
}
