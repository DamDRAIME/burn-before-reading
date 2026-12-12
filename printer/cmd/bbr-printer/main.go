// bbr-printer prints the messages of a Burn Before Reading printer.
// It runs on a Raspberry Pi connected to a thermal printer over USB.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

func main() {
	configPath := flag.String("config", "config.toml", "path to the config file")
	flag.Parse()
	cfg, err := loadConfig(*configPath)
	if err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			slog.Error("invalid config", "problem", line)
		}
		os.Exit(2)
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})))
	slog.Info("starting", "base_url", cfg.API.BaseURL, "device", cfg.Printer.Device)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	printer := newPrinter(cfg.Printer)
	defer printer.Close()

	api := newAPI(cfg.API)

	newAgent(cfg.Loop, api, printer).Run(ctx) // blocks until Ctrl+C or SIGTERM

	slog.Info("stopped")
}

// notifyWatchdog tells systemd the program isn't stuck (WatchdogSec in bbr-printer.service).
// It does nothing when not run by systemd.
func notifyWatchdog() {
	socket := os.Getenv("NOTIFY_SOCKET") // set by systemd, empty elsewhere
	if socket == "" {
		return
	}
	if c, err := net.Dial("unixgram", socket); err == nil {
		c.Write([]byte("WATCHDOG=1"))
		c.Close()
	}
}
