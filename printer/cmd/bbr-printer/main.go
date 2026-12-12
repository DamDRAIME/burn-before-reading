// bbr-printer prints the messages of a Burn Before Reading printer.
// It runs on a Raspberry Pi connected to a thermal printer over USB.
package main

import (
	"fmt"
	"net"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "bbr-printer: not implemented yet, see PLAN.md")
	os.Exit(1)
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
