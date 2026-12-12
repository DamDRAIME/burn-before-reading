# Printer

The Go program that runs on a Raspberry Pi next to a thermal receipt printer. It fetches the printer's messages from the [API](../server/README.md) and prints them over USB.

It talks to the server only over HTTPS, as the printer, using that printer's `bbr_printer_…` token, and needs no inbound port. The server renders each message: a claim returns a ready 1-bit PNG, so no message text ever reaches the Pi.

It is one static binary with one dependency (a TOML parser), built on Windows for the Pi. It writes nothing to disk, so it survives power cuts on a read-only SD card. To set up a new printer, see [INSTALL.md](INSTALL.md).

## How it works

A single loop, with no threads. Each round:

1. Asks the printer for its status (cover open, paper out, unreachable…).
2. Sends a heartbeat if one is due (every 10 s) or the problem changed. This keeps the printer shown as online, with its problem, on the website.
3. Sends any report left over from an outage.
4. If the printer can print: claims the oldest message, prints it, and reports the result.

| Step | Call |
|---|---|
| Heartbeat, with the printer's problem or `null` | `POST /api/v1/printer/heartbeat` |
| Claim the oldest message (`204`: queue empty or quiet hours) | `POST /api/v1/printer/messages/oldest/claim` |
| It came out on paper | `PATCH /api/v1/printer/messages/{id}/printed` |
| Any error after the claim | `PATCH /api/v1/printer/messages/{id}/failed {error}` |

After a message it goes again at once; when idle it waits 5 s; after an error it waits 5, 10, 20, 40, then 60 s. The server puts a failed message back in the queue, up to 3 attempts.

### What it recovers from

| Outage | What happens |
|---|---|
| Internet or server down | Retries with backoff. A report it couldn't send is kept and sent later |
| Outage over 2 minutes after a print | The server has put the message back in the queue; the program recognises it and only reports it, without printing it again |
| Printer out of paper, cover open | Nothing is claimed (each claim uses up one of the 3 attempts); the website shows the problem |
| Printer off or unplugged | Reconnects by itself when it's back |
| Pi loses power mid-print | The server takes the claim back and it prints again. Zeros sent before the next job finish the cut-off image as blank paper, so the next receipt isn't swallowed by the printer |
| Program stuck | systemd restarts it (`WatchdogSec`) |

A power cut at the wrong moment can print a message twice, but never loses one. An internet outage never causes duplicates.

## Layout

```
printer/
├── cmd/
│   ├── bbr-printer/          the program (package main)
│   │   ├── main.go           flags, logging, signals, starts the agent
│   │   ├── config.go         reads and checks config.toml
│   │   ├── api.go            HTTP client for /api/v1/printer
│   │   ├── escpos.go         PNG → ESC/POS bytes (pure functions)
│   │   ├── printer.go        the USB printer: print, status, reconnect
│   │   └── agent.go          the loop
│   └── status-check/         shows a printer's answers to status queries
├── deploy/
│   ├── bbr-printer.service   systemd unit
│   └── config.example.toml
├── build.ps1                 cross-compiles for the Pi
├── INSTALL.md                setting up a new printer on a Pi
└── PLAN.md                   the design, and why
```

Every file except `main.go` has its `_test.go`. The printer is reached through `/dev/usb/lp0` (the kernel's `usblp` driver), so no C library is needed.

## Develop

Needs Go (`winget install GoLang.Go`). In `printer/`:

```sh
go test ./...   # all tests, no printer or server needed
go vet ./...
```

The tests use a local HTTP server for the API and `net.Pipe` as a fake printer.

To run it on your machine against a local server, copy [deploy/config.example.toml](deploy/config.example.toml) to `config.toml` (ignored by git), set `base_url` and `token`, then `go run ./cmd/bbr-printer -config config.toml`. Without a printer it reports "printer unreachable" and claims nothing.

## Build

```powershell
.\build.ps1        # Pi Zero, Zero W (ARMv6)
.\build.ps1 -Pi5   # Pi 5 (ARM64)
```

This writes `bbr-printer` in this folder. An ARMv7 build crashes on a Pi Zero with "Illegal instruction": use the right one.

## Configuration

Every option is described in [deploy/config.example.toml](deploy/config.example.toml). Only `api.base_url` and `api.token` are required. The token comes from `POST /api/v1/admin/printers` (or `.../rotate_token`); keep the file readable by root only. An invalid config is refused at startup with every problem listed (exit code 2).
