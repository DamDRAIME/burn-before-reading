# Setting up a new printer

From a blank SD card to a printer that prints messages and recovers from power cuts on its own. Do the steps in order: the last one makes the SD card read-only.

You need:
- A Raspberry Pi with Wi-Fi: a **Pi Zero W** (a plain Pi Zero has no Wi-Fi, so it would need a USB network adapter) or a Pi 5.
- An ESC/POS thermal printer, 80 mm, with USB.
- The printer's token: create the printer with `POST /api/v1/admin/printers`, and copy the `token` field of the answer. It is shown only once; if it's lost, `POST /api/v1/admin/printers/{id}/rotate_token` gives a new one.

## 1. Flash the SD card

With Raspberry Pi Imager:
- **Pi Zero / Zero W: Raspberry Pi OS Lite (32-bit).** The program for the Zero is an ARMv6 build.
- **Pi 5: Raspberry Pi OS Lite (64-bit).**

In the Imager's settings, enter **your own** Wi-Fi network, a user name and password, and enable SSH. Boot the Pi at your place and connect with `ssh <user>@<hostname>.local`.

## 2. Wi-Fi

### Add the networks of the place where it will live

The Imager only accepts one network, but the Pi can store many, and connects to whichever saved one is in range. Add each one (it doesn't need to be in range now):

```sh
sudo nmcli connection add type wifi con-name "friend-home" \
  ssid "TheirSSID" \
  wifi-sec.key-mgmt wpa-psk wifi-sec.psk "TheirPassword" \
  connection.autoconnect yes \
  connection.autoconnect-priority 10
```

When several saved networks are in range, the one with the highest `autoconnect-priority` wins. List them with `nmcli connection show`.

> **The Pi Zero W only supports 2.4 GHz Wi-Fi.** Check that the router there broadcasts a 2.4 GHz network (a combined 2.4/5 GHz network under one name usually works).

### Make every network retry forever

By default the Pi gives up on a network after a few failed attempts, for example when the router boots more slowly than the Pi after a power cut. Do this for **every** network, including the one from the Imager (its name is in `nmcli connection show`):

```sh
sudo nmcli connection modify "friend-home" \
  connection.autoconnect-retries 0 \
  wifi.powersave 2
```

`autoconnect-retries 0` means forever. `wifi.powersave 2` turns Wi-Fi power saving off, which otherwise makes the Pi Zero drop off the network after a while.

## 3. The printer

### Rongta RP850A

Under the printer, open the trap to reach the DIP switches. Flip the **second switch from the left** to turn the sounds off.

### Check that the Pi sees it

Plug the printer in and switch it on, then:

```sh
ls -l /dev/usb/lp0                               # should exist, owned by root:lp
printf 'hello\n\n\n\n' | sudo tee /dev/usb/lp0   # should print "hello"
```

If `/dev/usb/lp0` is missing, look at `dmesg | grep usblp`. If it appears, then disappears (`usblp0: removed`), another program is taking the printer: check whether CUPS is installed (`systemctl status cups`) and remove it.

### A printer model not tried before

Each model can answer the status queries differently. [cmd/status-check](cmd/status-check/main.go) walks you through the printer's states (cover open, no paper, off…) and shows its answers. Build it on Windows, in `printer/`, from Git Bash:

```sh
GOOS=linux GOARCH=arm GOARM=6 go build -o cmd/status-check/status-check ./cmd/status-check   # Pi 5: GOARCH=arm64, no GOARM
```

Copy it to the Pi, stop the service if it's already installed (`sudo systemctl stop bbr-printer`: only one program can use the printer at a time), and run `sudo ./status-check`. Compare its answers with the table in [PLAN.md](PLAN.md#status): if they differ, `parseStatus` in `printer.go` needs adapting.

## 4. Install the program

On Windows, in `printer/`, build it (`.\build.ps1` for the Pi Zero, `.\build.ps1 -Pi5` for the Pi 5), and copy it with the service file:

```powershell
scp bbr-printer deploy/bbr-printer.service <user>@<hostname>.local:
```

Create the config from [deploy/config.example.toml](deploy/config.example.toml): only `base_url` and `token` are required. Copy it over too, as `config.toml`.

Then on the Pi:

```sh
sudo install -m 755 bbr-printer /usr/local/bin/
sudo install -m 600 -o root -g root config.toml /etc/bbr-printer.toml   # readable by root only: it holds the token
sudo install -m 644 bbr-printer.service /etc/systemd/system/
rm config.toml
sudo systemctl daemon-reload
sudo systemctl enable --now bbr-printer
```

Check it:

```sh
systemctl status bbr-printer
journalctl -u bbr-printer -f        # the logs, live (Ctrl+C to stop)
```

The logs should show `starting`, with no `step failed`. The website should show the printer online. Send a message: it should print, and its status become `printed`.

The service runs as an unprivileged user in the `lp` group, restarts after a crash, and is restarted by systemd if it stops responding for 5 minutes. A missing network or printer at startup is not an error: it retries until they're there.

## 5. Keep the logs in memory

Logs written to the SD card wear it out, and the next step makes it read-only anyway:

```sh
sudo mkdir -p /etc/systemd/journald.conf.d
printf '[Journal]\nStorage=volatile\nRuntimeMaxUse=16M\n' | sudo tee /etc/systemd/journald.conf.d/bbr.conf
sudo systemctl restart systemd-journald
```

Logs are now lost at each reboot.

## 6. Hardware watchdog

If Linux itself freezes, the Pi's hardware watchdog reboots it. Check whether it's already on:

```sh
systemctl show -p RuntimeWatchdogUSec   # 0 means off
```

If it's off:

```sh
sudo mkdir -p /etc/systemd/system.conf.d
printf '[Manager]\nRuntimeWatchdogSec=15\n' | sudo tee /etc/systemd/system.conf.d/watchdog.conf
```

15 seconds is the Pi's maximum. It takes effect at the next reboot.

## 7. Last: make the SD card read-only

A power cut while something is being written can corrupt the SD card. With the overlay file system, nothing is ever written to it: every change goes to memory instead.

```sh
sudo raspi-config
```

Performance Options → Overlay File System → enable, and also make the boot partition write-protected. Reboot.

> **With the overlay on, every change is lost at reboot**: new Wi-Fi networks, a new token, a new version of the program, OS updates. To change anything:
> 1. `sudo raspi-config` → disable the overlay (and the boot partition's write protection), reboot.
> 2. Make the change.
> 3. Enable the overlay again, reboot.

Then check once more that a message prints, and that the printer comes back online on its own after unplugging the Pi's power.

## Common changes

All of these need the overlay disabled first (see above), then enabled again.

- **Update the program:** build it, copy it, `sudo install -m 755 bbr-printer /usr/local/bin/`, `sudo systemctl restart bbr-printer`.
- **New token** (after `rotate_token`): edit `/etc/bbr-printer.toml` with `sudo nano`, then `sudo systemctl restart bbr-printer`. Until then, the logs show `HTTP 401` errors.
- **Another Wi-Fi network:** step 2, both commands.
