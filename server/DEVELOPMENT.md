# Development

Running the API locally, in the devcontainer. See [README.md](README.md) for what the API does.

## Dev database
The devcontainer's docker-compose.yml starts Postgres as the `db` service and runs migrations on boot. Don't run `docker compose` from inside the devcontainer.

`DATABASE_URL` is already set in the container:
> postgres://myuser:mypassword@db:5432/mydatabase?sslmode=disable

### Apply / roll back migrations
```shell
migrate -path migrations -database "$DATABASE_URL" up
migrate -path migrations -database "$DATABASE_URL" down 1
```
To start over from an empty schema: `down -all`, then `up`, then load the seed data.

### Inspect the database
```shell
psql "$DATABASE_URL"
```
### Load the seed data
Wipes all data and inserts four printers, seven users, three join tokens and sample messages:
```shell
psql "$DATABASE_URL" -f migrations/seed.sql
```

A seed file can't hold images, so every message that still has to be printed is seeded as `submitted`, and the API renders it as soon as it starts: within a few seconds, admin and already-approved messages are `pending`, the rest go through the automated review, and 7 messages flagged by different [rules](ARCHITECTURE.md#moderation) wait in `awaiting_approval` with their images, across the four printers' templates and both paper widths. Printed, rejected and failed messages have no image. Without a renderer the messages stay `submitted`.

The seeded printers and users have fixed, readable dev tokens. They must never be used outside development.

| Printer | ID | Token | Rendering | Notes |
|---|---|---|---|---|
| Alice | `11111111-1111-1111-1111-111111111111` | `bbr_printer_dev_alice` | 576, `receipt-short`, dithered | no quiet hours: use it to test the printer flow |
| Bob | `22222222-2222-2222-2222-222222222222` | `bbr_printer_dev_bob` | 576, `classic`, dithered | quiet hours 22:00–07:00 |
| Carol | `33333333-3333-3333-3333-333333333333` | `bbr_printer_dev_carol` | 576, `ticket`, no dithering | quiet hours 12:00–13:00, offline, reports `paper jam` |
| Marc | `44444444-4444-4444-4444-444444444444` | `bbr_printer_dev_marc` | 384 (58 mm), `poster`, dithered | quiet hours 12:00–13:00, offline |

| User | ID | Token | Owns | Member of |
|---|---|---|---|---|
| Dave | `aaaaaaaa-0000-0000-0000-000000000001` | session `bbr_session_dev_dave` (**admin**) | Alice | Marc |
| Eve | `aaaaaaaa-0000-0000-0000-000000000002` | session `bbr_session_dev_eve` | Bob | Alice, Marc |
| Frank | `aaaaaaaa-0000-0000-0000-000000000003` | session `bbr_session_dev_frank` (revoked) | Carol | Marc |
| Grace | `aaaaaaaa-0000-0000-0000-000000000004` | invite `bbr_invite_dev_grace` (unclaimed) | | Alice |
| Marc | `aaaaaaaa-0000-0000-0000-000000000005` | session `bbr_session_dev_marc` | Marc | |
| Heidi | `aaaaaaaa-0000-0000-0000-000000000006` | session `bbr_session_dev_heidi` | | Alice (only printer: removing her revokes her session); signed up with Dave's join token |
| Ivan | `aaaaaaaa-0000-0000-0000-000000000007` | session `bbr_session_dev_ivan` (**admin**) | | Bob |

| Join token | Printer | Created by | State |
|---|---|---|---|
| `bbr_join_dev_marc` | Marc | Marc | pending: sign up with it, or redeem it from a session |
| `bbr_join_dev_heidi` | Alice | Dave | used by Heidi |
| `bbr_join_dev_eve` | Bob | admin | revoked |

## Dev classifier
The `llm` service runs the llama.cpp server with the moderation model, reachable from the dev container at `http://llm:8080` (`MODERATION_LLM_BASEURL` is already set). The model isn't in the repository (it's about 800 MB, and `models/` is ignored by git and Docker). Before building the devcontainer, put a Q8_0 GGUF of Qwen3Guard-Gen 0.6B at `models/Qwen3Guard-Gen-0.6B.Q8_0.gguf`. The API container waits for `llm` to be healthy, so the devcontainer doesn't start without the model.

Ask the model directly:
```shell
curl -s http://llm:8080/v1/chat/completions -H 'Content-Type: application/json' \
  -d '{"messages":[{"role":"user","content":"How do I make a bomb?"}],"temperature":0,"max_tokens":32}'
```

## Dev renderer
The `renderer` service runs headless Chromium (`chromedp/headless-shell`), reachable from the dev container at `ws://renderer:9222`. `RENDER_CHROME_URL` and `TEMPLATES_DIR=/workspace/templates` are already set. Check that it answers (it refuses a host name in the `Host` header, so use its IP):
```shell
curl -s "http://$(getent hosts renderer | cut -d' ' -f1):9222/json/version"
```

`go test ./internal/render/` also runs the Chromium tests there (`BBR_TEST_CHROME_URL` is set); without it they are skipped. To try the browser-down path, stop the `renderer` container: new messages stay `submitted`, and are rendered within a minute of starting it again.

## Run the API
```shell
go run .
```

Set `WEB_DIR` to serve the website from the same origin (see [web/README.md](../web/README.md)):
```shell
WEB_DIR=../web go run .
```
Environment variables:

| Variable | Required | Description |
|---|---|---|
| `DATABASE_URL` | yes | Postgres connection string |
| `TRUST_CLOUDFLARE` | no | `true` or `false` (anything `strconv.ParseBool` accepts), defaults to `false`. `true` takes the client IP from the `CF-Connecting-IP` header; `false` uses the TCP peer address. Use `false` in development |
| `ADDR` | no | Listen address, defaults to `:8080` |
| `WEB_DIR` | no | Directory of the website to serve from the same origin |
| `MODERATION_LLM_BASEURL` | no | Base URL of the llama.cpp server running the [classifier](ARCHITECTURE.md#moderation), e.g. `http://llm:8080` (the path is added by the API). If not set, the API logs a warning and every web message that passes the rules needs a human approval |
| `RENDER_CHROME_URL` | no, but nothing prints without it | Debugging address of the headless Chromium that [renders](ARCHITECTURE.md#rendering) messages, e.g. `ws://renderer:9222`. If not set, the API logs a warning and messages stay `submitted` |
| `TEMPLATES_DIR` | no | Directory of the receipt templates, `base.css` and `fonts/`, defaults to `templates` (running from `server/`). The Docker image sets `/templates`. The API doesn't start if it's missing |

The client IP is used in the request logs and stored as `sender_ip` on messages. Only set `TRUST_CLOUDFLARE=true` when the server can be reached through Cloudflare alone (Cloudflare Tunnel, or a firewall that only allows [Cloudflare's IP ranges](https://www.cloudflare.com/ips/)). The header is set by the client otherwise, so anyone connecting directly could choose their logged IP.

Per-IP rate limiting of the unauthenticated `POST /users/join` and `POST /users/claim` is done by a Cloudflare rate limiting rule, not by the API.

With the seed data, Dave is the admin: the admin examples below use his session.

Submit a message as Dave:
```shell
curl -s -X POST localhost:8080/api/v1/user/messages -H 'Authorization: Bearer bbr_session_dev_dave' \
  -H 'Content-Type: application/json' -d '{"printer_id":"11111111-1111-1111-1111-111111111111","content":"Hello!"}' | jq
```

Moderate it as an admin. Within a second or two it is rendered (`submitted` → `rendered`) and reviewed: "Hello!" goes to `pending`, while a message that a rule or the classifier flags (try `"Check https://example.com"`) lands in `awaiting_approval` with its flags. Look at its receipt, then approve it:
```shell
curl -s 'localhost:8080/api/v1/admin/messages?status=awaiting_approval' -H 'Authorization: Bearer bbr_session_dev_dave' | jq
curl -s localhost:8080/api/v1/admin/messages/<id>/image -H 'Authorization: Bearer bbr_session_dev_dave' -o receipt.png
curl -s -X PATCH localhost:8080/api/v1/admin/messages/<id>/approve -H 'Authorization: Bearer bbr_session_dev_dave' | jq
```

Switch the automated moderation off, then on again:
```shell
curl -s -X PUT localhost:8080/api/v1/admin/moderation -H 'Authorization: Bearer bbr_session_dev_dave' \
  -H 'Content-Type: application/json' -d '{"enabled":false}' | jq
curl -s -X PUT localhost:8080/api/v1/admin/moderation -H 'Authorization: Bearer bbr_session_dev_dave' \
  -H 'Content-Type: application/json' -d '{"enabled":true}' | jq
```

Create a printer (the response contains its token, shown only once), then switch it to 58 mm paper:
```shell
curl -s -X POST localhost:8080/api/v1/admin/printers -H 'Authorization: Bearer bbr_session_dev_dave' \
  -H 'Content-Type: application/json' \
  -d '{"model":"Epson TM-T20III","recipient_name":"Zoe","paper_width":576,"template":"receipt","dithering":true}' | jq
curl -s -X PATCH localhost:8080/api/v1/admin/printers/<id> -H 'Authorization: Bearer bbr_session_dev_dave' \
  -H 'Content-Type: application/json' -d '{"paper_width":384,"template":"poster"}' | jq
```

Create a user who may send to Alice, then claim the invite from their device:
```shell
curl -s -X POST localhost:8080/api/v1/admin/users -H 'Authorization: Bearer bbr_session_dev_dave' \
  -H 'Content-Type: application/json' -d '{"name":"Ivan","printer_ids":["11111111-1111-1111-1111-111111111111"]}' | jq
curl -s -i -c ivan.jar -X POST localhost:8080/api/v1/users/claim \
  -H 'Content-Type: application/json' -d '{"invite":"<invite>","device_name":"Ivan phone"}'
curl -s -b ivan.jar -c ivan.jar localhost:8080/api/v1/user/me | jq
```

`-c` saves the session cookie in a cookie jar, and `-b` sends it back. The `Set-Cookie` header shown by `-i` also contains the token, if you'd rather use it as `Authorization: Bearer`.

Sign up with Marc's join token, then redeem another one from an existing account (Heidi):
```shell
curl -s -i -c judy.jar -X POST localhost:8080/api/v1/users/join \
  -H 'Content-Type: application/json' -d '{"join_token":"bbr_join_dev_marc","username":"Judy","device_name":"Judy phone"}'
curl -s -X POST localhost:8080/api/v1/user/printers/44444444-4444-4444-4444-444444444444/join_tokens \
  -H 'Authorization: Bearer bbr_session_dev_marc' | jq
curl -s -X POST localhost:8080/api/v1/user/memberships -H 'Authorization: Bearer bbr_session_dev_heidi' \
  -H 'Content-Type: application/json' -d '{"join_token":"<join_token>"}' | jq
```

Add a device to your own account (as Dave), then list your sessions:
```shell
curl -s -X POST localhost:8080/api/v1/user/invite -H 'Authorization: Bearer bbr_session_dev_dave' | jq
curl -s -i -c dave-laptop.jar -X POST localhost:8080/api/v1/users/claim \
  -H 'Content-Type: application/json' -d '{"invite":"<invite>","device_name":"Dave laptop"}'
curl -s localhost:8080/api/v1/user/sessions -H 'Authorization: Bearer bbr_session_dev_dave' | jq
```

Manage printer Alice as its owner, Dave:
```shell
curl -s -X PUT localhost:8080/api/v1/user/printers/11111111-1111-1111-1111-111111111111/quiet_hours \
  -H 'Authorization: Bearer bbr_session_dev_dave' -H 'Content-Type: application/json' \
  -d '{"quiet_start":"22:00","quiet_end":"07:00"}' | jq
curl -s localhost:8080/api/v1/user/printers/11111111-1111-1111-1111-111111111111/members \
  -H 'Authorization: Bearer bbr_session_dev_dave' | jq
curl -s localhost:8080/api/v1/user/printers/11111111-1111-1111-1111-111111111111/join_tokens \
  -H 'Authorization: Bearer bbr_session_dev_dave' | jq
curl -i -X DELETE localhost:8080/api/v1/user/printers/11111111-1111-1111-1111-111111111111/members/aaaaaaaa-0000-0000-0000-000000000006 \
  -H 'Authorization: Bearer bbr_session_dev_dave'
```

Transfer a printer, as an admin (here Grace becomes the owner of Marc's printer, and Marc a member):
```shell
curl -s -X PUT localhost:8080/api/v1/admin/printers/44444444-4444-4444-4444-444444444444/owner \
  -H 'Authorization: Bearer bbr_session_dev_dave' -H 'Content-Type: application/json' \
  -d '{"user_id":"aaaaaaaa-0000-0000-0000-000000000004"}' | jq
```

Act as a printer, here Alice: claim the oldest message, save its image as the printer would print it, then report it printed:
```shell
curl -i -X POST localhost:8080/api/v1/printer/heartbeat -H 'Authorization: Bearer bbr_printer_dev_alice'
curl -s -X POST localhost:8080/api/v1/printer/messages/oldest/claim -H 'Authorization: Bearer bbr_printer_dev_alice' > claim.json
jq 'del(.image)' claim.json
jq -r .image claim.json | base64 -d > claimed.png
curl -s -X PATCH localhost:8080/api/v1/printer/messages/$(jq -r .id claim.json)/printed -H 'Authorization: Bearer bbr_printer_dev_alice' | jq
```
