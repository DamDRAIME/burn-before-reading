package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"net/http"
	"time"
)

// agentAPI is what the agent needs from the server: *API has these methods.
type agentAPI interface {
	Heartbeat(problem string) error
	ClaimNextMessage() (*Message, error)
	MarkMessageAsPrinted(id string) error
	MarkMessageAsFailed(id, reason string) error
}

// agentPrinter is what the agent needs from the printer: *Printer has these methods.
type agentPrinter interface {
	Status() Status
	Print(img image.Image) error
}

// Agent is the program's single loop: it sends heartbeats, claims messages, prints them
// and tells the server how it went.
type Agent struct {
	cfg           LoopConfig
	api           agentAPI
	printer       agentPrinter
	pendingReport *report   // outcome the server doesn't know yet, e.g. after an outage
	lastPrinted   string    // ID of the last message that came out on paper
	lastBeat      time.Time // when the last heartbeat was sent
	lastProblem   string    // the problem sent in the last heartbeat
}

// report is the outcome of one claimed message.
type report struct {
	id      string
	failure string // why it failed; "" means it was printed
}

// newAgent returns an agent that uses api and printer, at the pace set by cfg.
func newAgent(cfg LoopConfig, api agentAPI, printer agentPrinter) *Agent {
	return &Agent{
		cfg:     cfg,
		api:     api,
		printer: printer,
	}
}

// Run repeats step until ctx is cancelled (SIGTERM or Ctrl+C). After work it goes again at
// once; when idle it waits PollInterval; after an error it waits longer each time, up to
// MaxBackoff. It never stops on an error: outages are expected, and it recovers by itself.
func (a *Agent) Run(ctx context.Context) {
	failures := 0
	for ctx.Err() == nil {
		worked, err := a.step()
		notifyWatchdog()
		delay := a.cfg.PollInterval
		switch {
		case err != nil:
			failures++
			delay = a.backoff(failures)
			slog.Error("step failed", "error", err, "retry_in", delay)
		case worked:
			failures, delay = 0, 0
		default:
			failures = 0
		}
		select {
		case <-ctx.Done(): // SIGTERM
		case <-time.After(delay):
		}
	}
}

// step does one round: check the printer, send a heartbeat if one is due or the problem
// changed, send any pending report, then claim, print and report one message.
// worked is true when a message was handled: there may be more, so call again at once.
func (a *Agent) step() (worked bool, err error) {
	status := a.printer.Status()

	if time.Since(a.lastBeat) >= a.cfg.HeartbeatInterval || status.Problem != a.lastProblem {
		if err := a.api.Heartbeat(status.Problem); err != nil {
			return false, fmt.Errorf("heartbeat: %w", err)
		}
		a.lastBeat, a.lastProblem = time.Now(), status.Problem
	}
	if err := a.sendReport(); err != nil {
		return false, err
	}
	if !status.CanPrint {
		// Never claim when the printer can't print. Each claim counts as one of the 3 attempts: without the check,
		// an empty paper roll turns waiting messages into failed ones within seconds.
		return false, nil
	}

	msg, err := a.api.ClaimNextMessage()
	if err != nil || msg == nil {
		return false, err
	}
	if msg.ID != a.lastPrinted {
		if err := a.print(msg); err != nil {
			a.pendingReport = &report{id: msg.ID, failure: err.Error()}
			return false, errors.Join(err, a.sendReport())
		}
		a.lastPrinted = msg.ID
	}
	a.pendingReport = &report{id: msg.ID}
	return true, a.sendReport()
}

// sendReport tells the server the outcome in pendingReport, if any, then clears it.
// When it fails, the report is kept and sent again on the next step, except when the
// server refuses it for good (a 4xx other than 401 and 429, usually 409): the server has
// moved on, so the report is dropped with a warning.
func (a *Agent) sendReport() error {
	if a.pendingReport == nil {
		return nil
	}
	var err error
	if a.pendingReport.failure != "" {
		err = a.api.MarkMessageAsFailed(a.pendingReport.id, a.pendingReport.failure)
	} else {
		err = a.api.MarkMessageAsPrinted(a.pendingReport.id)
	}
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 &&
			apiErr.StatusCode != http.StatusUnauthorized && apiErr.StatusCode != http.StatusTooManyRequests {
			slog.Warn("server refused the report, dropping it", "message_id", a.pendingReport.id, "error", err)
			a.pendingReport = nil
			return nil
		}
		return fmt.Errorf("send report: %w", err)
	}
	a.pendingReport = nil
	return nil
}

// print decodes the message's PNG and prints it. A corrupt image is caught here, before the
// printer is involved, so it doesn't close a working connection.
func (a *Agent) print(msg *Message) error {
	img, err := decodeImage(msg.Image)
	if err != nil {
		return err
	}
	return a.printer.Print(img)
}

// backoff is how long to wait after failures errors in a row: PollInterval, doubled after
// each failure, up to MaxBackoff (5, 10, 20, 40, 60, 60… seconds with the defaults).
func (a *Agent) backoff(failures int) time.Duration {
	doublings := min(max(failures-1, 0), 10) // never negative (a negative shift panics); 10 is plenty, and can't overflow
	return min(a.cfg.MaxBackoff, a.cfg.PollInterval<<doublings)
}
