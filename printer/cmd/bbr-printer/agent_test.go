package main

import (
	"context"
	"errors"
	"image"
	"net/http"
	"strings"
	"testing"
	"time"
)

var testLoopConfig = LoopConfig{
	PollInterval:      5 * time.Second,
	HeartbeatInterval: 10 * time.Second,
	MaxBackoff:        time.Minute,
}

// fakeAPI records the agent's calls and answers as each test sets it up.
type fakeAPI struct {
	queue        []*Message // returned by ClaimNextMessage one by one, then nil (empty queue)
	heartbeatErr error      // returned by every Heartbeat
	claimErr     error      // returned by every ClaimNextMessage
	reportErrs   []error    // returned by the report calls one by one, then nil

	heartbeats []string // problem sent by each Heartbeat
	claims     int
	printed    []string // ID sent by each MarkMessageAsPrinted, refused or not
	failed     []report // ID and reason sent by each MarkMessageAsFailed, refused or not
}

func (f *fakeAPI) Heartbeat(problem string) error {
	f.heartbeats = append(f.heartbeats, problem)
	return f.heartbeatErr
}

func (f *fakeAPI) ClaimNextMessage() (*Message, error) {
	f.claims++
	if f.claimErr != nil || len(f.queue) == 0 {
		return nil, f.claimErr
	}
	msg := f.queue[0]
	f.queue = f.queue[1:]
	return msg, nil
}

func (f *fakeAPI) MarkMessageAsPrinted(id string) error {
	f.printed = append(f.printed, id)
	return f.nextReportErr()
}

func (f *fakeAPI) MarkMessageAsFailed(id, reason string) error {
	f.failed = append(f.failed, report{id: id, failure: reason})
	return f.nextReportErr()
}

func (f *fakeAPI) nextReportErr() error {
	if len(f.reportErrs) == 0 {
		return nil
	}
	err := f.reportErrs[0]
	f.reportErrs = f.reportErrs[1:]
	return err
}

// fakeAgentPrinter is a printer whose status and print result each test sets.
type fakeAgentPrinter struct {
	status   Status
	printErr error
	prints   int // how many images were printed
}

func (f *fakeAgentPrinter) Status() Status { return f.status }

func (f *fakeAgentPrinter) Print(img image.Image) error {
	f.prints++
	return f.printErr
}

// newTestAgent returns an agent with a fake API serving queue, and a ready fake printer.
func newTestAgent(queue ...*Message) (*Agent, *fakeAPI, *fakeAgentPrinter) {
	api := &fakeAPI{queue: queue}
	printer := &fakeAgentPrinter{status: Status{CanPrint: true}}
	return newAgent(testLoopConfig, api, printer), api, printer
}

// testMessage returns a message with id and a valid PNG.
func testMessage(t *testing.T, id string) *Message {
	t.Helper()
	return &Message{ID: id, Image: encodePNG(t, whiteImage(8, 1))}
}

// checkStep fails the test if step's results aren't the expected ones.
func checkStep(t *testing.T, a *Agent, wantWorked, wantErr bool) {
	t.Helper()
	worked, err := a.step()
	if worked != wantWorked || (err != nil) != wantErr {
		t.Fatalf("step() = %t, %v; want worked %t, error %t", worked, err, wantWorked, wantErr)
	}
}

func TestStepPrintsAndReports(t *testing.T) {
	a, api, printer := newTestAgent(testMessage(t, "m1"))

	checkStep(t, a, true, false)

	if printer.prints != 1 {
		t.Errorf("printed %d times, want 1", printer.prints)
	}
	if len(api.printed) != 1 || api.printed[0] != "m1" {
		t.Errorf("reported printed: %v, want [m1]", api.printed)
	}
	if len(api.heartbeats) != 1 || api.heartbeats[0] != "" {
		t.Errorf("heartbeats: %q, want one with no problem", api.heartbeats)
	}
}

func TestStepEmptyQueue(t *testing.T) {
	a, api, printer := newTestAgent()

	checkStep(t, a, false, false)

	if api.claims != 1 || printer.prints != 0 {
		t.Errorf("claims = %d, prints = %d; want 1, 0", api.claims, printer.prints)
	}
}

func TestStepPrinterCantPrint(t *testing.T) {
	a, api, printer := newTestAgent(testMessage(t, "m1"))
	printer.status = Status{Problem: problemPaperOut, CanPrint: false}

	checkStep(t, a, false, false)

	if api.claims != 0 {
		t.Errorf("claimed %d times with no paper, want 0: each claim uses up one of the 3 attempts", api.claims)
	}
	if len(api.heartbeats) != 1 || api.heartbeats[0] != problemPaperOut {
		t.Errorf("heartbeats: %q, want one with %q", api.heartbeats, problemPaperOut)
	}
}

func TestStepPaperLowStillPrints(t *testing.T) {
	a, _, printer := newTestAgent(testMessage(t, "m1"))
	printer.status = Status{Problem: problemPaperLow, CanPrint: true}

	checkStep(t, a, true, false)

	if printer.prints != 1 {
		t.Errorf("printed %d times, want 1", printer.prints)
	}
}

func TestStepHeartbeats(t *testing.T) {
	a, api, printer := newTestAgent()

	checkStep(t, a, false, false) // first step: always
	checkStep(t, a, false, false) // not due yet, nothing changed: none
	printer.status = Status{Problem: problemCoverOpen, CanPrint: false}
	checkStep(t, a, false, false) // problem changed: at once
	a.lastBeat = time.Now().Add(-testLoopConfig.HeartbeatInterval)
	checkStep(t, a, false, false) // due again

	want := []string{"", problemCoverOpen, problemCoverOpen}
	if strings.Join(api.heartbeats, "|") != strings.Join(want, "|") {
		t.Errorf("heartbeats: %q, want %q", api.heartbeats, want)
	}
}

func TestStepHeartbeatFails(t *testing.T) {
	a, api, _ := newTestAgent(testMessage(t, "m1"))
	api.heartbeatErr = errors.New("connection refused")

	checkStep(t, a, false, true)

	if api.claims != 0 {
		t.Errorf("claimed %d times while the server is down, want 0", api.claims)
	}
}

func TestStepClaimFails(t *testing.T) {
	a, api, printer := newTestAgent()
	api.claimErr = &APIError{StatusCode: http.StatusBadGateway, Message: "502 Bad Gateway"}

	checkStep(t, a, false, true)

	if printer.prints != 0 {
		t.Errorf("printed %d times, want 0", printer.prints)
	}
}

func TestStepReportLostThenClaimedAgain(t *testing.T) {
	// The report of a printed message is lost in an outage. Meanwhile the server takes the claim
	// back, so the pending report is refused (409), and the same message is claimed again.
	// It's already on paper: it must be reported, not printed a second time.
	a, api, printer := newTestAgent(testMessage(t, "m1"), testMessage(t, "m1"))
	api.reportErrs = []error{
		errors.New("connection refused"),                         // first report: outage
		&APIError{StatusCode: http.StatusConflict, Message: "x"}, // sent again: refused
	}

	checkStep(t, a, true, true) // prints, the report fails and is kept
	if a.pendingReport == nil {
		t.Fatal("the report was dropped after a network error, want it kept")
	}
	checkStep(t, a, true, false) // the pending report is dropped, m1 is claimed again and reported

	if printer.prints != 1 {
		t.Errorf("printed %d times, want 1", printer.prints)
	}
	if want := "m1|m1|m1"; strings.Join(api.printed, "|") != want {
		t.Errorf("reported printed: %v, want 3 reports for m1 (lost, refused, accepted)", api.printed)
	}
	if a.pendingReport != nil {
		t.Errorf("pending report = %+v, want none", a.pendingReport)
	}
}

func TestStepReportRefused(t *testing.T) {
	// 409: the server has moved on. The report is dropped, and the agent carries on.
	a, api, _ := newTestAgent(testMessage(t, "m1"))
	api.reportErrs = []error{&APIError{StatusCode: http.StatusConflict, Message: "message is not claimed"}}

	checkStep(t, a, true, false)

	if a.pendingReport != nil {
		t.Errorf("pending report = %+v, want none", a.pendingReport)
	}
}

func TestStepReportKept(t *testing.T) {
	// 401, 429 and 5xx may succeed later (token fixed, rate limit over, server back): the report is kept.
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			a, api, _ := newTestAgent(testMessage(t, "m1"))
			api.reportErrs = []error{&APIError{StatusCode: status, Message: "x"}}

			checkStep(t, a, true, true)

			if a.pendingReport == nil || a.pendingReport.id != "m1" {
				t.Errorf("pending report = %+v, want the one for m1", a.pendingReport)
			}
		})
	}
}

func TestStepPrintFails(t *testing.T) {
	a, api, printer := newTestAgent(testMessage(t, "m1"))
	printer.printErr = errors.New("printing: write /dev/usb/lp0: i/o timeout")

	checkStep(t, a, false, true) // an error, so Run backs off before the next attempt

	if len(api.failed) != 1 || api.failed[0].id != "m1" || !strings.Contains(api.failed[0].failure, "i/o timeout") {
		t.Errorf("reported failed: %+v, want m1 with the printer's error", api.failed)
	}
	if len(api.printed) != 0 {
		t.Errorf("reported printed: %v, want none", api.printed)
	}
	if a.lastPrinted != "" {
		t.Errorf("lastPrinted = %q, want \"\": the message didn't come out", a.lastPrinted)
	}
}

func TestStepCorruptImage(t *testing.T) {
	a, api, printer := newTestAgent(&Message{ID: "m1", Image: []byte("not a png")})

	checkStep(t, a, false, true)

	if printer.prints != 0 {
		t.Errorf("printed %d times, want 0", printer.prints)
	}
	if len(api.failed) != 1 || !strings.HasPrefix(api.failed[0].failure, "decoding image") {
		t.Errorf("reported failed: %+v, want m1 with a decoding error", api.failed)
	}
}

func TestBackoff(t *testing.T) {
	a, _, _ := newTestAgent()
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{0, 5 * time.Second}, // not used by Run, but must not panic
		{1, 5 * time.Second},
		{2, 10 * time.Second},
		{3, 20 * time.Second},
		{4, 40 * time.Second},
		{5, time.Minute},
		{6, time.Minute},
		{1000, time.Minute},
	}
	for _, tt := range tests {
		if got := a.backoff(tt.failures); got != tt.want {
			t.Errorf("backoff(%d) = %v, want %v", tt.failures, got, tt.want)
		}
	}
}

func TestBackoffLongIntervals(t *testing.T) {
	// The largest shift (10) must not overflow, even with long intervals.
	a := newAgent(LoopConfig{PollInterval: time.Hour, MaxBackoff: 24 * time.Hour}, nil, nil)
	if got := a.backoff(1000); got != 24*time.Hour {
		t.Errorf("backoff(1000) = %v, want 24h", got)
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	a, api, _ := newTestAgent()
	a.cfg.PollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		a.Run(ctx)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond) // a few rounds
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run didn't return after the context was cancelled")
	}
	if api.claims == 0 {
		t.Error("Run never claimed")
	}
}
