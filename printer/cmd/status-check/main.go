//go:build linux

// status-check walks through the printer's states and shows its answers to the status queries.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

type flag struct {
	mask byte
	name string
}

type query struct {
	n     byte
	name  string
	flags []flag
}

var queries = []query{
	{1, "printer", []flag{{0x08, "offline"}, {0x20, "waiting for recovery"}, {0x40, "feed button"}}},
	{2, "offline cause", []flag{{0x04, "cover open"}, {0x08, "feeding by button"}, {0x20, "stopped: no paper"}, {0x40, "error"}}},
	{3, "error cause", []flag{{0x04, "mechanical error"}, {0x08, "cutter error"}, {0x20, "unrecoverable error"}, {0x40, "recoverable error"}}},
	{4, "paper", []flag{{0x0C, "paper low"}, {0x60, "paper out"}}},
}

var states = []string{
	"READY: paper in, cover closed",
	"COVER OPEN: open the cover, leave the paper in",
	"COVER OPEN, NO PAPER: take the roll out, leave the cover open",
	"NO PAPER: close the cover without paper",
	"PAPER BACK: put the roll in, close the cover",
	"PRINTER OFF: switch the printer off, wait 5 seconds",
	"PRINTER ON: switch the printer on, wait 10 seconds",
}

func main() {
	device := "/dev/usb/lp0"
	if len(os.Args) > 1 {
		device = os.Args[1]
	}
	in := bufio.NewScanner(os.Stdin)
	for i, state := range states {
		fmt.Printf("\n[%d/%d] %s\n    Press Enter when done (s + Enter to skip): ", i+1, len(states), state)
		if !in.Scan() {
			return
		}
		if strings.TrimSpace(in.Text()) == "s" {
			fmt.Println("    skipped")
			continue
		}
		for round := 1; round <= 2; round++ { // twice, to see whether answers are stable
			fmt.Printf("    -- reading %d\n", round)
			check(device)
			time.Sleep(time.Second)
		}
	}
	fmt.Println("\nDone. Copy everything above.")
}

func check(device string) {
	f, err := os.OpenFile(device, os.O_RDWR, 0)
	if err != nil {
		fmt.Println("    open failed:", err)
		return
	}
	defer f.Close()

	// Discard answers left over from before.
	read(f, 20*time.Millisecond)

	for _, q := range queries {
		fmt.Printf("    %d %-14s ", q.n, q.name)
		f.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := f.Write([]byte{0x10, 0x04, q.n}); err != nil {
			fmt.Println("write failed:", err)
			continue
		}
		answer, err := read(f, time.Second)
		if len(answer) == 0 {
			fmt.Println("no answer:", err)
			continue
		}
		last := answer[len(answer)-1]
		var found []string
		for _, fl := range q.flags {
			if last&fl.mask != 0 {
				found = append(found, fl.name)
			}
		}
		meaning := "nothing to report"
		if len(found) > 0 {
			meaning = strings.Join(found, ", ")
		}
		if last&0x93 != 0x12 {
			meaning = "NOT A VALID STATUS BYTE"
		}
		fmt.Printf("% x (%08b) %s\n", answer, last, meaning)
	}
	fmt.Printf("    usblp port     %s\n", portStatus(f))
}

// read returns the first answer received within the timeout. Some printers send empty
// packets first, which Go reports as io.EOF: those are skipped.
func read(f *os.File, timeout time.Duration) ([]byte, error) {
	end := time.Now().Add(timeout)
	f.SetReadDeadline(end)
	buf := make([]byte, 64)
	for time.Now().Before(end) {
		n, err := f.Read(buf)
		if n > 0 {
			return buf[:n], nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil, os.ErrDeadlineExceeded
}

// portStatus asks the kernel's usblp driver for the USB printer port status (LPGETSTATUS).
func portStatus(f *os.File) string {
	var status int32
	var errno syscall.Errno
	raw, err := f.SyscallConn()
	if err != nil {
		return "failed: " + err.Error()
	}
	err = raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, 0x060b, uintptr(unsafe.Pointer(&status)))
	})
	if err != nil {
		return "failed: " + err.Error()
	}
	if errno != 0 {
		return "failed: " + errno.Error()
	}
	return fmt.Sprintf("%02x paper out=%t selected=%t error=%t", status, status&0x20 != 0, status&0x10 != 0, status&0x08 == 0)
}
