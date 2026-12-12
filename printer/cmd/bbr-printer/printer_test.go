package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"testing"
	"time"
)

// The printer config the tests use.
var testPrinterConfig = PrinterConfig{FeedLines: 3, Cut: true}

// testImage is what the tests print, and testJob the bytes the Printer must send for it.
// testJob contains no status query (10 04), so the fake printer doesn't mistake it for one.
var (
	testImage = whiteImage(8, 1)
	testJob   = encodeJob(testImage, testPrinterConfig.FeedLines, testPrinterConfig.Cut)
)

var statusQuery1 = []byte{0x10, 0x04, 1}

// fakePrinter is the printer's end of a net.Pipe. It records everything it receives, and
// answers status queries from answers: a query missing from answers gets no answer.
type fakePrinter struct {
	conn     net.Conn
	answers  map[byte]byte
	received []byte
	done     chan struct{} // closed when the fake stops, after the other end is closed
}

// startFakePrinter starts a fake printer and returns it, with the end to give the Printer.
func startFakePrinter(answers map[byte]byte) (*fakePrinter, conn) {
	printerSide, ourSide := net.Pipe()
	f := &fakePrinter{conn: printerSide, answers: answers, done: make(chan struct{})}
	go f.run()
	return f, ourSide
}

func (f *fakePrinter) run() {
	defer close(f.done)
	defer f.conn.Close()
	buf := make([]byte, 4096)
	scanned := 0 // received[:scanned] has been checked for status queries
	for {
		n, err := f.conn.Read(buf)
		f.received = append(f.received, buf[:n]...)
		for ; scanned+2 < len(f.received); scanned++ {
			if f.received[scanned] == 0x10 && f.received[scanned+1] == 0x04 {
				if answer, ok := f.answers[f.received[scanned+2]]; ok {
					// In a goroutine: the pipe has no buffer, so this waits until the Printer reads,
					// and the fake must keep reading meanwhile. Closing the pipe ends the wait.
					go f.conn.Write([]byte{answer})
				}
				scanned += 2
			}
		}
		if err != nil { // the Printer closed its end
			return
		}
	}
}

// receivedAll waits until the fake has stopped, after p.Close(), and returns all it received.
func (f *fakePrinter) receivedAll(t *testing.T) []byte {
	t.Helper()
	select {
	case <-f.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the fake printer didn't stop: was the Printer closed?")
	}
	return f.received
}

// newTestPrinter returns a Printer that opens its connection with open, with short timeouts.
func newTestPrinter(open func() (conn, error)) *Printer {
	return &Printer{
		cfg:           testPrinterConfig,
		open:          open,
		dirty:         true,
		chunkTimeout:  100 * time.Millisecond,
		jobTimeout:    time.Second,
		answerTimeout: 50 * time.Millisecond,
	}
}

// openOnce returns an open function that gives c.
func openOnce(c conn) func() (conn, error) {
	return func() (conn, error) { return c, nil }
}

// zeros is what a Printer sends before a job when the previous one may have been cut short.
func zeros() []byte {
	return make([]byte, stripRows*maxWidth/8)
}

// concat joins byte slices.
func concat(parts ...[]byte) []byte {
	return bytes.Join(parts, nil)
}

// checkBytes fails the test if got isn't want. The data is too long to print in full.
func checkBytes(t *testing.T, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Errorf("received %d bytes, want %d\nlast bytes: % x\nwant:       % x",
			len(got), len(want), got[max(0, len(got)-16):], want[max(0, len(want)-16):])
	}
}

func TestPrintSendsZerosOnlyFirst(t *testing.T) {
	fake, c := startFakePrinter(map[byte]byte{1: 0x16})
	p := newTestPrinter(openOnce(c))

	for i := range 2 {
		if err := p.Print(testImage); err != nil {
			t.Fatalf("print %d: %v", i+1, err)
		}
	}
	p.Close()

	checkBytes(t, fake.receivedAll(t), concat(zeros(), testJob, statusQuery1, testJob, statusQuery1))
}

func TestPrintPrinterStopsReading(t *testing.T) {
	printerSide, ourSide := net.Pipe() // nothing ever reads printerSide
	t.Cleanup(func() { printerSide.Close() })
	p := newTestPrinter(openOnce(ourSide))

	start := time.Now()
	err := p.Print(testImage)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("error = %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %v, the chunk timeout is %v", elapsed, p.chunkTimeout)
	}
	if p.conn != nil || !p.dirty {
		t.Errorf("after a failed job: conn = %v, dirty = %t; want nil, true", p.conn, p.dirty)
	}
}

func TestPrintJobTimeout(t *testing.T) {
	// A printer that keeps taking data, but too slowly: every chunk is in time, the job isn't.
	printerSide, ourSide := net.Pipe()
	t.Cleanup(func() { printerSide.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := printerSide.Read(buf); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	p := newTestPrinter(openOnce(ourSide))
	p.jobTimeout = 200 * time.Millisecond

	start := time.Now()
	err := p.Print(whiteImage(maxWidth, maxHeight)) // about 290 KB, 70 chunks: 3.5 s at this speed
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("error = %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("took %v, the job timeout is %v", elapsed, p.jobTimeout)
	}
}

func TestPrintReconnectsAfterError(t *testing.T) {
	first, firstConn := startFakePrinter(map[byte]byte{1: 0x16})
	second, secondConn := startFakePrinter(map[byte]byte{1: 0x16})
	conns := []conn{firstConn, secondConn}
	opens := 0
	p := newTestPrinter(func() (conn, error) {
		c := conns[opens]
		opens++
		return c, nil
	})

	if err := p.Print(testImage); err != nil {
		t.Fatalf("first print: %v", err)
	}
	first.conn.Close() // the printer is unplugged
	if err := p.Print(testImage); err == nil {
		t.Fatal("print to an unplugged printer: no error")
	}
	if err := p.Print(testImage); err != nil { // plugged back in
		t.Fatalf("print after reconnecting: %v", err)
	}
	p.Close()

	if opens != 2 {
		t.Errorf("opened %d times, want 2", opens)
	}
	// The failed job may have been cut short, so the next one starts with zeros again.
	checkBytes(t, second.receivedAll(t), concat(zeros(), testJob, statusQuery1))
}

func TestStatus(t *testing.T) {
	tests := map[string]struct {
		answers map[byte]byte
		want    Status
	}{
		"ready":                {map[byte]byte{1: 0x16, 2: 0x12, 4: 0x12}, Status{"", true}},
		"cover open":           {map[byte]byte{1: 0x1e, 2: 0x36, 4: 0x72}, Status{problemCoverOpen, false}},
		"paper out":            {map[byte]byte{1: 0x1e, 2: 0x32, 4: 0x7e}, Status{problemPaperOut, false}},
		"never answers":        {nil, Status{"", true}},
		"answers with garbage": {map[byte]byte{1: 0xff}, Status{"", true}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, c := startFakePrinter(tt.answers)
			p := newTestPrinter(openOnce(c))
			defer p.Close()

			if got := p.Status(); got != tt.want {
				t.Errorf("status = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestStatusAfterPrint(t *testing.T) {
	// Print leaves the answer to its own query behind: Status must not read it as its answer.
	// Here that leftover (1e) would make the cause query read 1e (not cover open) instead of 36.
	_, c := startFakePrinter(map[byte]byte{1: 0x1e, 2: 0x36, 4: 0x72})
	p := newTestPrinter(openOnce(c))
	defer p.Close()

	if err := p.Print(testImage); err != nil {
		t.Fatalf("print: %v", err)
	}
	if got, want := p.Status(), (Status{problemCoverOpen, false}); got != want {
		t.Errorf("status = %+v, want %+v", got, want)
	}
}

func TestStatusUnreachable(t *testing.T) {
	plugged := false
	_, c := startFakePrinter(map[byte]byte{1: 0x16, 2: 0x12, 4: 0x12})
	p := newTestPrinter(func() (conn, error) {
		if !plugged {
			return nil, os.ErrNotExist
		}
		return c, nil
	})
	defer p.Close()

	if got, want := p.Status(), (Status{problemUnreachable, false}); got != want {
		t.Errorf("unplugged: status = %+v, want %+v", got, want)
	}
	plugged = true
	if got, want := p.Status(), (Status{"", true}); got != want {
		t.Errorf("plugged back in: status = %+v, want %+v", got, want)
	}
	if p.lastError != "" {
		t.Errorf("lastError = %q after reconnecting, want \"\"", p.lastError)
	}
}

func TestParseStatus(t *testing.T) {
	tests := map[string]struct {
		online, cause, paper byte
		want                 Status
	}{
		// Measured on the real printer (PLAN.md, step 3).
		"ready":                  {0x16, 0x12, 0x12, Status{"", true}},
		"cover open, paper in":   {0x1e, 0x36, 0x72, Status{problemCoverOpen, false}},
		"cover open, no paper":   {0x1e, 0x36, 0x7e, Status{problemCoverOpen, false}},
		"cover closed, no paper": {0x1e, 0x32, 0x7e, Status{problemPaperOut, false}},
		// Not measured: from the ESC/POS documentation.
		"paper low":             {0x16, 0x12, 0x1e, Status{problemPaperLow, true}},
		"cutter error":          {0x1e, 0x52, 0x12, Status{problemError, false}},
		"offline, no cause":     {0x1e, 0x12, 0x12, Status{problemOffline, false}},
		"no paper (cause only)": {0x1e, 0x32, 0x12, Status{problemPaperOut, false}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := parseStatus(tt.online, tt.cause, tt.paper); got != tt.want {
				t.Errorf("parseStatus(%02x, %02x, %02x) = %+v, want %+v",
					tt.online, tt.cause, tt.paper, got, tt.want)
			}
		})
	}
}
