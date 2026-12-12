package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	defaultTimeout           = 20 * time.Second
	defaultPollInterval      = 5 * time.Second
	defaultHeartbeatInterval = 10 * time.Second
	defaultMaxBackoff        = time.Minute
	defaultDevice            = "/dev/usb/lp0"
	defaultCut               = true
	defaultFeedLines         = 3
	serverOfflineAfter       = 20 * time.Second // how long the server waits for a heartbeat before showing the printer as offline.
)

type Config struct {
	LogLevel slog.Level    `toml:"log_level"`
	API      APIConfig     `toml:"api"`
	Loop     LoopConfig    `toml:"loop"`
	Printer  PrinterConfig `toml:"printer"`
}

type APIConfig struct {
	BaseURL string        `toml:"base_url"`
	Token   string        `toml:"token"`
	Timeout time.Duration `toml:"timeout"`
}

type LoopConfig struct {
	PollInterval      time.Duration `toml:"poll_interval"`
	HeartbeatInterval time.Duration `toml:"heartbeat_interval"`
	MaxBackoff        time.Duration `toml:"max_backoff"`
}

type PrinterConfig struct {
	Device    string `toml:"device"`
	Cut       bool   `toml:"cut"`
	FeedLines int    `toml:"feed_lines"`
}

// loadConfig reads the TOML file at path. Keys missing from the file keep their defaults;
// only api.base_url and api.token are required.
//
// It returns an error if the file can't be read or isn't valid TOML. It also returns an
// error listing every problem it finds in the values, such as an unknown (misspelled)
// key, a bad token or an interval out of range, so they can all be fixed in one go.
func loadConfig(path string) (Config, error) {
	cfg := Config{
		API:     APIConfig{Timeout: defaultTimeout},
		Loop:    LoopConfig{PollInterval: defaultPollInterval, HeartbeatInterval: defaultHeartbeatInterval, MaxBackoff: defaultMaxBackoff},
		Printer: PrinterConfig{Device: defaultDevice, Cut: defaultCut, FeedLines: defaultFeedLines},
	}
	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	cfg.API.BaseURL = strings.TrimSuffix(cfg.API.BaseURL, "/")

	var problems []error
	for _, key := range meta.Undecoded() { // misspelled keys
		problems = append(problems, fmt.Errorf("unknown key %s", key))
	}
	if !strings.HasPrefix(cfg.API.Token, "bbr_printer_") {
		problems = append(problems, errors.New("api.token must start with bbr_printer_"))
	}
	if cfg.Loop.HeartbeatInterval >= serverOfflineAfter {
		problems = append(problems, fmt.Errorf("loop.heartbeat_interval must be under %s, or the website shows the printer as offline", serverOfflineAfter))
	}
	if !strings.HasPrefix(cfg.API.BaseURL, "http://") && !strings.HasPrefix(cfg.API.BaseURL, "https://") {
		problems = append(problems, errors.New("api.base_url must be an HTTP or HTTPS URL"))
	}
	if strings.HasSuffix(cfg.API.BaseURL, "/api/v1") {
		problems = append(problems, errors.New("api.base_url must not end with /api/v1"))
	}
	if cfg.Printer.FeedLines < 0 {
		problems = append(problems, errors.New("printer.feed_lines must be non-negative"))
	}
	if cfg.Loop.MaxBackoff < cfg.Loop.PollInterval {
		problems = append(problems, fmt.Errorf("loop.max_backoff must be at least %s", cfg.Loop.PollInterval))
	}
	if cfg.Loop.PollInterval <= 0 {
		problems = append(problems, errors.New("loop.poll_interval must be positive"))
	}
	if cfg.Loop.HeartbeatInterval <= 0 {
		problems = append(problems, errors.New("loop.heartbeat_interval must be positive"))
	}
	if cfg.API.Timeout <= 0 {
		problems = append(problems, errors.New("api.timeout must be positive"))
	}
	return cfg, errors.Join(problems...) // nil when there are no problems
}
