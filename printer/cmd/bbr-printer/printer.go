package main

import (
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"os"
	"time"
)

// Problems reported to the server in heartbeats, and shown on the website.
const (
	problemUnreachable = "printer unreachable"
	problemCoverOpen   = "cover open"
	problemPaperOut    = "paper out"
	problemError       = "printer error (cutter jam or overheating)"
	problemOffline     = "printer offline"
	problemPaperLow    = "paper low"
)

const (
	defaultChunkTimeout  = 10 * time.Second
	defaultJobTimeout    = 60 * time.Second // the server takes a claim back after 2 minutes
	defaultAnswerTimeout = 1 * time.Second
)

// conn is what we need from a printer. *os.File already has these methods (and net.Pipe, for tests).
type conn interface {
	io.ReadWriteCloser
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

// Printer is one USB printer, reconnected on first use after any error.
// It is not safe for concurrent use: the agent's single loop is its only user.
type Printer struct {
	cfg   PrinterConfig        // the [printer] section: device, feed lines, cut
	open  func() (conn, error) // opens the device; tests replace it with a fake
	conn  conn                 // nil when not connected
	dirty bool                 // the last job may have been cut short; starts true

	chunkTimeout  time.Duration // longest wait for the printer to take one chunk
	jobTimeout    time.Duration // longest time for a whole job
	answerTimeout time.Duration // longest wait for the answer to a status query

	lastError string // why the printer was last unreachable, so it's logged once, not every heartbeat
}

// Status is the printer's state, for the heartbeat.
type Status struct {
	Problem  string // "" when fine or unknown
	CanPrint bool
}

// openConnection opens the printer's device file, e.g. /dev/usb/lp0.
func openConnection(device string) (conn, error) {
	f, err := os.OpenFile(device, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	// Fails if this file can't time out: better now than a print that hangs forever.
	if err := f.SetDeadline(time.Time{}); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", device, err)
	}
	return f, nil
}

// newPrinter returns the printer at cfg.Device. It is only opened on first use.
func newPrinter(cfg PrinterConfig) *Printer {
	return &Printer{
		cfg:           cfg,
		open:          func() (conn, error) { return openConnection(cfg.Device) },
		dirty:         true,
		chunkTimeout:  defaultChunkTimeout,
		jobTimeout:    defaultJobTimeout,
		answerTimeout: defaultAnswerTimeout,
	}
}

// Print prints img as one receipt, fed and cut as configured, and returns once the printer
// has received all of it. On any error the connection is closed, and the next call reconnects.
func (p *Printer) Print(img image.Image) error {
	job := encodeJob(img, p.cfg.FeedLines, p.cfg.Cut)
	if err := p.print(job); err != nil {
		p.disconnect()
		return fmt.Errorf("printing: %w", err)
	}
	return nil
}

// print sends job, the bytes made by encodeJob. Print disconnects when it fails.
func (p *Printer) print(job []byte) error {
	if err := p.connect(); err != nil {
		return err
	}
	deadline := time.Now().Add(p.jobTimeout)
	if p.dirty {
		// If the printer is still waiting for the rest of a cut-off image, these complete it
		// as white paper; otherwise it ignores them.
		job = append(make([]byte, stripRows*maxWidth/8), job...)
	}
	if err := p.write(job, deadline); err != nil {
		return err
	}
	// On USB, "written" doesn't mean "sent", and closing the file would cancel the last chunk.
	// The driver accepts this query only once the job has gone out, so its success proves it.
	if err := p.write([]byte{0x10, 0x04, 1}, deadline); err != nil {
		return err
	}
	p.drain() // its answer is not needed
	p.dirty = false
	return nil
}

// Status asks the printer how it is. A printer that doesn't answer status queries,
// as many don't, is reported as fine: only one that can't be reached is not.
func (p *Printer) Status() Status {
	s, err := p.status()
	if err != nil {
		p.disconnect()
		if err.Error() != p.lastError {
			slog.Warn("printer unreachable", "error", err)
			p.lastError = err.Error()
		}
		return Status{Problem: problemUnreachable}
	}
	if p.lastError != "" {
		slog.Info("printer reachable again")
		p.lastError = ""
	}
	return s
}

func (p *Printer) status() (Status, error) {
	if err := p.connect(); err != nil {
		return Status{}, err
	}
	p.drain()
	online, ok, err := p.query(1)
	if err != nil {
		return Status{}, err
	}
	if !ok { // a printer that doesn't answer the first query won't answer the others
		return Status{CanPrint: true}, nil
	}
	// An unanswered query gives 0: no bits set, nothing to report.
	cause, _, err := p.query(2)
	if err != nil {
		return Status{}, err
	}
	paper, _, err := p.query(4)
	if err != nil {
		return Status{}, err
	}
	return parseStatus(online, cause, paper), nil
}

// parseStatus turns the answers to DLE EOT 1 (printer), 2 (offline cause) and 4 (paper)
// into a Status. The order matters: with its cover open, a printer also reports "paper out".
func parseStatus(online, cause, paper byte) Status {
	s := Status{CanPrint: online&0x08 == 0} // not offline
	switch {
	case cause&0x04 != 0:
		s.Problem = problemCoverOpen
	case paper&0x60 != 0, cause&0x20 != 0:
		s.Problem = problemPaperOut
	case cause&0x40 != 0:
		s.Problem = problemError
	case online&0x08 != 0:
		s.Problem = problemOffline
	case paper&0x0C != 0:
		s.Problem = problemPaperLow
	}
	return s
}

// Close closes the connection, if any. For shutdown.
func (p *Printer) Close() {
	p.disconnect()
}

// connect opens the printer, unless it is already open.
func (p *Printer) connect() error {
	if p.conn != nil {
		return nil
	}
	c, err := p.open()
	if err != nil {
		return err
	}
	p.conn = c
	return nil
}

// disconnect closes the connection, if any. A job may have been cut short, so the next one
// starts by sending zeros.
func (p *Printer) disconnect() {
	if p.conn != nil {
		p.conn.Close()
		p.conn = nil
	}
	p.dirty = true
}

// write sends data in small chunks. Each gets chunkTimeout, but never past deadline,
// so a printer that stops taking data (out of paper) can't block forever.
func (p *Printer) write(data []byte, deadline time.Time) error {
	for len(data) > 0 {
		n := min(len(data), 4096)

		chunkEnd := time.Now().Add(p.chunkTimeout)
		if deadline.Before(chunkEnd) {
			chunkEnd = deadline
		}

		if err := p.conn.SetWriteDeadline(chunkEnd); err != nil {
			return err
		}
		if _, err := p.conn.Write(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

// query sends one real-time status query (DLE EOT n) and returns the answer.
// ok is false when the printer didn't answer, or answered something that isn't a status byte:
// that is not an error. An error means the printer can't be reached.
func (p *Printer) query(n byte) (answer byte, ok bool, err error) {
	if err := p.write([]byte{0x10, 0x04, n}, time.Now().Add(p.chunkTimeout)); err != nil {
		return 0, false, err
	}
	data, err := p.read(p.answerTimeout)
	if err != nil || len(data) == 0 {
		return 0, false, err
	}
	b := data[len(data)-1]
	if b&0x93 != 0x12 { // bits 1 and 4 set, 0 and 7 clear: the format of every status byte
		return 0, false, nil
	}
	return b, true, nil
}

// drain discards answers left over from earlier queries.
func (p *Printer) drain() {
	for range 10 { // a limit, in case the printer never stops sending
		if data, err := p.read(10 * time.Millisecond); err != nil || len(data) == 0 {
			return
		}
	}
}

// read returns the first data received within timeout, or nothing if none came.
// Some printers send empty packets, which Go reports as io.EOF: those are skipped.
func (p *Printer) read(timeout time.Duration) ([]byte, error) {
	end := time.Now().Add(timeout)
	if err := p.conn.SetReadDeadline(end); err != nil {
		return nil, err
	}
	buf := make([]byte, 64)
	for {
		n, err := p.conn.Read(buf)
		if n > 0 {
			return buf[:n], nil
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if time.Now().After(end) {
			return nil, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}
