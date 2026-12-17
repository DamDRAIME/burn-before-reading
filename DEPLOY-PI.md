# Deploying on a Raspberry Pi at home

This guide runs the whole stack from [DEPLOY.md](DEPLOY.md) on a Raspberry Pi 5 at home. It covers what is specific to the Pi: the hardware, the OS on an SSD, Docker, recovering on its own after a power or internet outage, off-site backups and monitoring. For the Cloudflare Tunnel, `.env`, starting the stack and creating the first admin, it sends you to the matching step of [DEPLOY.md](DEPLOY.md).

The Cloudflare Tunnel connects out from the Pi, so **no port is opened on your router** and your home IP address is never published.

## 1. Hardware

| Item | Notes |
|---|---|
| Raspberry Pi 5, 4 GB | Enough: the classifier uses about 1 GB, everything else less than 0.5 GB. A Pi 4 with 4 GB also works, more slowly. |
| Official 27 W USB-C power supply | With a weaker supply, the Pi 5 limits the power on its USB ports and the SSD can disconnect. |
| Active cooler | Clips onto the Pi 5. Without it, the Pi slows down when the classifier runs. |
| SSD, any size from 32 GB | Everything uses well under 10 GB (OS, images, model, database), so the cheapest decent SSD or one you already have is fine. A USB 3 SSD (e.g. Samsung T7, Crucial X6/X9) or an NVMe drive on an M.2 HAT+. **Don't keep the database on an SD card**: Postgres wears it out, and a power cut can corrupt it. |
| Ethernet cable | More reliable than Wi-Fi for a server. |
| Optional: a small UPS (600 VA or more) with a USB port | Rides out short power cuts. See [step 8](#8-optional-ups). |

## 2. Install the OS on the SSD

The Pi boots from the SSD, so no SD card is needed. If you can't connect the SSD to your computer, or you already installed the OS on an SD card, see [Going through an SD card](#going-through-an-sd-card).

1. Connect the SSD to your computer and open [Raspberry Pi Imager](https://www.raspberrypi.com/software/).
2. Choose **Raspberry Pi 5**, then **Raspberry Pi OS Lite (64-bit)** (no desktop needed), then the SSD as storage.
3. In the OS customisation settings:
   - **Hostname:** e.g. `bbr-rpi5` (reachable as `bbr-rpi5.local` on your network).
   - **User:** e.g. `bbr`.
   - **Time zone:** `America/New_York`.
   - **Services:** enable SSH with **public-key authentication only**, and paste your public key (`ssh-keygen -t ed25519` creates one if you don't have one)
4. Write the image, plug the SSD into a **blue** (USB 3) port of the Pi, remove any SD card, connect Ethernet, then power on.

If the Pi doesn't boot from the SSD, its bootloader is too old. In Imager, write **Misc utility images → Bootloader → USB Boot** (or **NVMe/USB Boot**) to an SD card, boot the Pi from it once until the green LED blinks steadily, then remove the card and try again.

Then, from your computer:

```sh
ssh bbr@bbr-rpi5.local
```

or 

```sh
ssh bbr-rpi
```
if you have the following ssh-config
```
Host bbr-rpi
    HostName bbr-rpi5.local
    User bbr
    IdentityFile ~/.ssh/bbr-rpi-id_ed25519
    IdentitiesOnly yes
```


Check that SSH only accepts keys, by retrying to ssh with:
```sh
ssh -o PubkeyAuthentication=no bbr-rpi
```
It should fail  as you should only be able to authenticate with a public-key.
Or on the Pi;
```sh
sudo sshd -T | grep -i passwordauthentication    # should print: passwordauthentication no
```

### Going through an SD card

Install the OS on an SD card as above, with the card as storage in Imager, and boot the Pi from it. Then clone the card to the SSD from the Pi itself. The clone includes everything already set up: your user, the SSH keys, the hostname, and Docker if it's installed.

1. Power the Pi off, connect the SSD, power on with the SD card still in, and find the SSD's name:

   ```sh
   lsblk -o NAME,SIZE,MODEL,MOUNTPOINTS    # mmcblk0 is the SD card; the SSD is sda (USB) or nvme0n1 (NVMe)
   ```

2. Clone the card with [rpi-clone](https://github.com/geerlingguy/rpi-clone), which also makes the copy boot from its new disk. **This erases the SSD.**

   ```sh
   sudo apt install -y git rsync
   git clone https://github.com/geerlingguy/rpi-clone.git
   sudo cp rpi-clone/rpi-clone rpi-clone/rpi-clone-setup /usr/local/sbin/
   sudo systemctl stop docker.socket docker containerd    # only if Docker is already installed
   sudo rpi-clone nvme0n1                                 # or sda
   ```

   Check the destination disk before answering `yes`. The filesystem label is optional. When it says `Hit enter when ready to unmount`, the copy is done: press Enter.

3. Run `sudo poweroff`, unplug the power, **remove the SD card** (by default, the Pi tries it first), and power on again.

4. Reconnect and check that the system runs from the SSD:

   ```sh
   findmnt /    # SOURCE should be /dev/nvme0n1p2 or /dev/sda2, not /dev/mmcblk0p2
   ```

Keep the SD card for a few days: to go back to it, put it in with the power unplugged.

**If `bbr-rpi5.local` can't be found** after the switch, the Pi may still have booted. Try its IP address, which normally stays the same: boot from the SD card, note the output of `hostname -I`, then remove the card and use that address instead.

**If an NVMe SSD gives I/O errors, shows a size of `0B` or disappears from `lsblk`**, fix that before cloning:

- Remove `pciex1_gen=3` from `/boot/firmware/config.txt` if it's there.
- Turn off NVMe power saving, which some drives don't handle well. `cmdline.txt` must stay on a single line:

  ```sh
  sudo cp /boot/firmware/cmdline.txt /boot/firmware/cmdline.txt.bak
  sudo sed -i '1 s/$/ nvme_core.default_ps_max_latency_us=0 pcie_aspm=off/' /boot/firmware/cmdline.txt
  ```

- Power off, unplug the Pi, and reseat the ribbon cable and the SSD.

Then power on and check that `sudo dmesg | grep -iE 'nvme|I/O error'` shows no errors, timeouts or resets, and check again after the clone. If they continue, replace the cable or the SSD: don't put the database on a drive that disconnects.

## 3. Prepare the system

Update everything, then reboot:

```sh
sudo apt update && sudo apt full-upgrade -y
sudo reboot
```

Check that the system runs from the SSD and that the power supply is good:

```sh
findmnt /                 # SOURCE should be /dev/sda2 (USB) or /dev/nvme0n1p2 (NVMe), not /dev/mmcblk0p2
vcgencmd get_throttled    # throttled=0x0 means no undervoltage or overheating so far
```

Install security updates automatically:

```sh
sudo apt install -y unattended-upgrades
sudo dpkg-reconfigure -plow unattended-upgrades   # answer Yes
```

**Don't forward any port to the Pi on your router.** The tunnel doesn't need it, and SSH is then reachable only from your home network.

## 4. Install Docker

Docker's convenience script supports Raspberry Pi OS (64-bit):

```sh
curl -fsSL https://get.docker.com | sudo sh
sudo usermod -aG docker $USER
sudo systemctl enable docker containerd
```

Log out and back in, so that your user can run `docker` without `sudo`. Then:

```sh
docker compose version
docker run --rm hello-world
```

`systemctl enable` makes Docker start at boot. That's what brings the site back on its own after a power cut.

## 5. Get the code and the model

```sh
sudo apt install -y git
git clone <repository url> burn-before-reading
mkdir -p burn-before-reading/server/models
```

The model isn't in git. Copy it from your computer (this works in PowerShell too):

```sh
scp server/models/Qwen3Guard-Gen-0.6B.Q8_0.gguf pi@bbr.local:burn-before-reading/server/models/
```

## 6. Configure and start the stack

Follow [DEPLOY.md](DEPLOY.md) from **step 2** to **step 8** on the Pi, from the `~/burn-before-reading` directory:

- **Step 2:** create the Cloudflare Tunnel.
- **Step 3:** fill in `.env`. Generate the Postgres password on the Pi with `openssl rand -hex 32`. Keep `LLM_THREADS=2`: the Pi 5 has 4 cores, and this leaves 2 for Postgres and the API. 3 is the maximum.
- **Step 4:** start the stack. The first `--build` compiles the API on the Pi and takes a few minutes. All images have ARM64 builds.
- **Steps 5 to 8:** check, configure Cloudflare, create the first admin, connect the printers.

If you tested the stack on another computer with the same tunnel token, stop it there first (`docker compose -f docker-compose.prod.yml down`). Otherwise both machines serve the tunnel and requests are split between them.

## 7. Recovering after an outage

Nothing needs to be done by hand after a power or internet outage, once the steps above are done:

| What | How it comes back |
|---|---|
| The Pi | A Pi 5 boots by itself when power returns. |
| Docker | Enabled at boot (step 4). |
| The containers | `restart: unless-stopped` in the compose file. |
| The database | Postgres replays its log after a sudden power loss. This is safe on an SSD. |
| The tunnel | `cloudflared` reconnects by itself, also after an internet outage or when your home IP address changes. |
| Messages | Nothing stored is lost. Claims interrupted mid-print are released within about 2 minutes and retried, and messages waiting for moderation are reviewed. |
| Sessions | Unchanged: nobody has to sign in again. |

During the outage, visitors get a Cloudflare error page, and the printers keep retrying.

After a reboot, Docker starts the containers without waiting for each other the way `docker compose up` does. The API exits if Postgres isn't ready yet, and Docker restarts it. **A few restarts of `api` in the first seconds after boot are normal.**

`unless-stopped` also means a container you stopped by hand (`docker compose stop`) stays stopped after a reboot. Start it with `docker compose -f docker-compose.prod.yml up -d`.

**Test it once**, before you rely on it:

```sh
sudo reboot
# wait a minute, reconnect, then:
docker compose -f ~/burn-before-reading/docker-compose.prod.yml ps
```

Every service should be `Up` (and `migrate` `Exited (0)`), and `https://<your domain>/health` should return `OK`. For the real test, unplug the Pi's power for a few seconds and check again.

## 8. Optional: UPS

A UPS keeps the site up through short power cuts. Plug **the Pi, the modem and the router** into it; the Pi alone on battery stays on but can't reach the internet. Together they draw about 20–25 W, so a 600 VA UPS lasts roughly an hour or more.

Without any further setup, the Pi loses power when the battery runs out, which Postgres survives on an SSD. For a clean shutdown instead, connect the UPS's USB cable to the Pi and install Network UPS Tools (NUT):

```sh
sudo apt install -y nut
```

`/etc/nut/nut.conf`:

```
MODE=standalone
```

Add to `/etc/nut/ups.conf`:

```
[ups]
    driver = usbhid-ups
    port = auto
```

Add to `/etc/nut/upsd.users`, with a password of your choice (`openssl rand -hex 16`):

```
[upsmon]
    password = <password>
    upsmon primary
```

Add to `/etc/nut/upsmon.conf`:

```
MONITOR ups@localhost 1 upsmon <password> primary
```

Then:

```sh
sudo systemctl restart nut-server nut-monitor
upsc ups@localhost    # battery.charge, ups.status (OL = on line power, OB = on battery)
```

When the battery runs low, NUT shuts the Pi down and then tells the UPS to cut its outlets. When power returns, the UPS turns its outlets back on, and the Pi boots. Without that last step, a Pi that shut down while the power came back before the battery ran out would stay off.

## 9. Off-site backups

A storm or a flood can destroy the Pi and its SSD together, so keep the backups somewhere else. This sends a compressed `pg_dump` to Cloudflare R2 every night. R2's free tier (10 GB) holds years of dumps of this database.

**In the Cloudflare dashboard:**
1. **R2 → Create bucket**, for example `bbr-backups`.
2. In the bucket's **Settings → Object lifecycle rules**, add a rule that deletes objects after 30 days.
3. **R2 → Manage API tokens → Create API token**, with **Object Read & Write** permission on that bucket only. Note the access key ID, the secret access key and the endpoint (`https://<account id>.r2.cloudflarestorage.com`).

**On the Pi**, install rclone and configure the bucket:

```sh
sudo apt install -y rclone
mkdir -p ~/.config/rclone ~/backups
nano ~/.config/rclone/rclone.conf
```

```
[r2]
type = s3
provider = Cloudflare
access_key_id = <access key id>
secret_access_key = <secret access key>
endpoint = https://<account id>.r2.cloudflarestorage.com
no_check_bucket = true
```

```sh
chmod 600 ~/.config/rclone/rclone.conf
rclone ls r2:bbr-backups    # no error, no output: the bucket is empty
```

Create `~/bbr-backup.sh`:

```bash
#!/usr/bin/env bash
set -euo pipefail

cd ~/burn-before-reading
file=~/backups/bbr-$(date +%F).sql.gz

docker compose -f docker-compose.prod.yml exec -T db \
  sh -c 'pg_dump -U "$POSTGRES_USER" "$POSTGRES_DB"' | gzip > "$file"
rclone copy "$file" r2:bbr-backups/

# Keep two weeks of local copies; R2 keeps 30 days.
find ~/backups -name 'bbr-*.sql.gz' -mtime +14 -delete

# Optional: tell Healthchecks.io the backup ran (see step 10).
# curl -fsS -m 10 --retry 3 https://hc-ping.com/<uuid> > /dev/null
```

```sh
chmod +x ~/bbr-backup.sh
~/bbr-backup.sh && rclone ls r2:bbr-backups    # the first dump is listed
crontab -e
```

Add this line to run it every night at 3:30:

```
30 3 * * * $HOME/bbr-backup.sh >> $HOME/backups/backup.log 2>&1
```

To restore, follow [Backups](DEPLOY.md#backups) in DEPLOY.md, reading the dump with `gunzip -c`:

```sh
gunzip -c bbr-YYYY-MM-DD.sql.gz | docker compose -f docker-compose.prod.yml exec -T db sh -c 'psql -U "$POSTGRES_USER" "$POSTGRES_DB"'
```

**Practise a restore once**, for example on your computer. A backup you've never restored isn't proven to work.

## 10. Monitoring

Two free services tell you when something is wrong, instead of your users:

- **[UptimeRobot](https://uptimerobot.com)** (or similar): an HTTP monitor on `https://<your domain>/health` every 5 minutes, with an email alert. It catches outages, a stopped tunnel and a database that doesn't answer.
- **[Healthchecks.io](https://healthchecks.io)**: create a check with a 1-day period, and uncomment the `curl` line at the end of `bbr-backup.sh` with its URL. You get an email if the backup didn't run or failed.

On the Pi itself:

```sh
vcgencmd measure_temp      # under about 70 °C is fine with the active cooler
vcgencmd get_throttled     # anything other than 0x0: power supply or cooling problem
df -h /                    # free space on the SSD
docker compose -f ~/burn-before-reading/docker-compose.prod.yml logs --since 1h api
```

## 11. Updating

- **The app:** follow [Updating](DEPLOY.md#updating) in DEPLOY.md. Each `--build` or image update leaves the previous version on disk; once in a while, free it with `docker image prune -f && docker builder prune -f`.
- **The OS:** security updates install by themselves (step 3). Every month or two, run `sudo apt update && sudo apt full-upgrade -y`, then `sudo reboot`. The reboot also tests that everything comes back on its own.
- **The Pi's firmware:** included in `full-upgrade`. `sudo rpi-eeprom-update` shows whether the bootloader is current.

## Limits of hosting at home

- **The site is down when your power or internet is.** A UPS covers short power cuts, but nothing cheap covers an internet outage. If the printers aren't in your home and should keep working when it's down, a small VPS is the better choice.
- **One machine, no spare.** If the Pi or the SSD dies, the downtime is however long it takes to get new hardware. With the backups in step 9, rebuilding is this guide again, then a restore.
