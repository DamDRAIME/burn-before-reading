# Printer

The Python program that runs on a Raspberry Pi next to a thermal receipt printer. It fetches the printer's messages from the [API](../server/README.md) and prints them over ESC/POS.

It only talks to the server over HTTP, as the printer, using that printer's `bbr_printer_…` token. It needs no inbound port.

## How it works

Two loops run side by side:

- **Heartbeat:** at regular interval, `POST /api/v1/printer/heartbeat`, with the printer's current error if it has one (paper out, cover open, unreachable). This keeps the printer shown as online on the website.
- **Polling / Printing:** claims the oldest pending message, then prints it and reports back:

| Step | Call |
|---|---|
| Claim the oldest pending message (`204`: queue empty or quiet hours, retry later) | `POST /api/v1/printer/messages/oldest/claim` |
| Clean and lay out the text | `PATCH /api/v1/printer/messages/{id}/processed` |
| Print it | `PATCH /api/v1/printer/messages/{id}/printed` |
| Any error after the claim | `PATCH /api/v1/printer/messages/{id}/failed {error}` |

One message is handled at a time. The server puts a failed message back in the queue, up to 3 attempts.

Control characters are stripped again before printing, even though the server already removes them, so that no message can send ESC/POS commands to the printer.

## Layout

```
printer/
├── config.example.toml     # copy to config.toml
├── INSTALL.md              # setting up a new printer on a Pi
└── src/bbr_printer/
    ├── main.py             # entry point: loads the config, starts both loops
    ├── config.py
    ├── api.py              # HTTP client for /api/v1/printer
    ├── heartbeat.py        # heartbeat loop
    ├── poller.py           # claim → process → print → report loop
    ├── sanitize.py         # strips control characters
    ├── render.py           # message → receipt layout
    └── devices.py          # the printer (USB, network or serial): print, status, reconnect
```

## Configuration

```sh
cp config.example.toml config.toml
```

Every option is described in [config.example.toml](config.example.toml). The token goes in its own file (`token_file`, `chmod 600`) or in the `BBR_PRINTER_TOKEN` environment variable, never in `config.toml`. To find your USB printer's IDs, see [INSTALL.md](INSTALL.md).
