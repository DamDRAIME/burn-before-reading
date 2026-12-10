# Architecture

How messages are stored, rendered, moderated and printed. For the routes, see [API.md](API.md).

## Database

```mermaid
erDiagram
    users ||--o{ user_sessions : "signs in with"
    users ||--o{ user_printers : "may send to"
    printers ||--o{ user_printers : "accepts from"
    printers ||--o{ messages : "prints"
    users |o--o{ messages : "sends (NULL for admin)"
    printers ||--o{ printer_join_tokens : "can be joined with"
    users |o--o{ printer_join_tokens : "created / used by"
    messages ||--o| message_renders : "is printed as"

    users {
        UUID id PK
        VARCHAR name "1..20 chars, shown as sender_name"
        BOOLEAN is_admin "default false, grants /api/v1/admin"
        BYTEA invite_hash UK "sha256 of the pending invite, NULL once claimed"
        TIMESTAMPTZ invite_expires_at "set together with invite_hash"
        TIMESTAMPTZ created_at
        TIMESTAMPTZ last_updated_at "trigger"
    }
    user_sessions {
        UUID id PK
        UUID user_id FK "ON DELETE CASCADE"
        VARCHAR device_name "1..50 chars"
        BYTEA token_hash UK "sha256 of the bbr_session_ token"
        TIMESTAMPTZ created_at
        TIMESTAMPTZ last_used_at "set on auth, at most every 5 min"
        TIMESTAMPTZ revoked_at "NULL while active"
    }
    user_printers {
        UUID user_id PK, FK "ON DELETE CASCADE"
        UUID printer_id PK, FK "ON DELETE CASCADE"
        VARCHAR role "member (default) or owner"
    }
    printer_join_tokens {
        UUID id PK
        UUID printer_id FK "ON DELETE CASCADE"
        UUID created_by FK "NULL = admin; ON DELETE CASCADE"
        UUID used_by FK "ON DELETE SET NULL"
        BYTEA token_hash UK "sha256 of the bbr_join_ token"
        TIMESTAMPTZ created_at
        TIMESTAMPTZ expires_at
        TIMESTAMPTZ used_at "NULL until used"
        TIMESTAMPTZ revoked_at "NULL unless revoked"
    }
    printers {
        UUID id PK
        VARCHAR model "1..50 chars"
        VARCHAR recipient_name "1..20 chars"
        SMALLINT paper_width "576, 512 or 384 dots; default 576"
        VARCHAR template "receipt template name; default classic"
        BOOLEAN dithering "default false"
        TIME quiet_start "NULL together with quiet_end"
        TIME quiet_end
        TEXT timezone "IANA name, for quiet hours and the printed date; NULL means Europe/Brussels"
        TEXT error "last error reported by heartbeat"
        BYTEA token_hash UK "sha256 of the bbr_printer_ token"
        TIMESTAMPTZ created_at
        TIMESTAMPTZ last_updated_at "trigger, ignores heartbeats"
        TIMESTAMPTZ last_heartbeat_at
    }
    messages {
        UUID id PK
        BIGINT sequence_number UK "identity, used for ordering lists"
        UUID sender_id FK "the user, or the admin who sent it"
        INET sender_ip
        TEXT sender_location "e.g. Lyon, FR; from Cloudflare, printed on the receipt"
        VARCHAR source "web or admin"
        UUID printer_id FK
        TEXT content "1..500 chars"
        VARCHAR status "see Message states"
        JSONB moderation_flags "list of {code, detail}, [] by default"
        VARCHAR moderated_by "auto or admin, NULL until moderated"
        TIMESTAMPTZ created_at
        TIMESTAMPTZ rendered_at "last successful render"
        TIMESTAMPTZ moderated_at
        TIMESTAMPTZ claimed_at
        TIMESTAMPTZ printed_at
        TIMESTAMPTZ last_updated_at "trigger"
        SMALLINT attempts "incremented on each claim"
        TEXT last_error "print error, or render error"
    }
    message_renders {
        UUID message_id PK, FK "ON DELETE CASCADE"
        BYTEA image "1-bit PNG"
        SMALLINT width "dots, the printer's paper_width at render time"
        VARCHAR template "the printer's template at render time"
        TIMESTAMPTZ created_at "replaced on re-render"
    }
```

Images live in their own table so listing messages never loads them. They are kept after printing (for the history), and a re-render replaces the previous one. To keep backups small, leave them out: `pg_dump --exclude-table-data=message_renders`.

Indexes worth knowing about:

- `idx_messages_pending (printer_id, created_at) WHERE status = 'pending'` serves the claim query.
- `idx_messages_awaiting_render (created_at) WHERE status = 'submitted'`, `idx_messages_awaiting_review (created_at) WHERE status = 'rendered'` and `idx_messages_awaiting_approval (created_at) WHERE status = 'reviewed'` serve the render worker, the review worker and the moderation queue.
- `idx_messages_sender (sender_id, sequence_number)` serves a user's message list.
- `uq_user_printers_one_owner_per_printer (printer_id) WHERE role = 'owner'` and `uq_user_printers_one_printer_per_owner (user_id) WHERE role = 'owner'` enforce the [ownership rules](API.md#user-lifecycle).
- `idx_printer_join_tokens_printer (printer_id, created_at DESC)` serves the join token lists.

Membership changes lock the affected `printers` rows (`SELECT … FOR UPDATE`) so the per-printer name check can't race. Transactions always lock printers first, then the user, then links and tokens.

## Message states
```mermaid
stateDiagram-v2
direction LR
[*] --> submitted : sent by a user or an admin
submitted --> rendered : image saved, web message<br/>not moderated yet (rendered_at)
submitted --> pending : image saved, admin message<br/>or already moderated (rendered_at)
submitted --> failed : render can't succeed<br/>(last_error)
submitted --> rejected : sender removed<br/>from the printer (moderated_at)
rendered --> pending : automated review passes,<br/>or moderation disabled<br/>(moderated_at, moderated_by=auto)
rendered --> awaiting_approval : a rule or the classifier<br/>flags it, or the classifier fails<br/>(moderation_flags)
rendered --> rejected : sender removed<br/>from the printer (moderated_at)
awaiting_approval --> pending : admin approves<br/>(moderated_at, moderated_by=admin)
awaiting_approval --> rejected : admin rejects, or sender removed<br/>from the printer (moderated_at)
pending --> rejected : sender removed<br/>from the printer (moderated_at)
pending --> claimed : printer claims oldest job<br/>(claimed_at, attempts+1)
claimed --> printed : success (printed_at)
claimed --> pending : error or claim timed out,<br/>attempts < 3 (last_error)
claimed --> failed : attempts >= 3
failed --> pending : admin requeues,<br/>has an image
failed --> submitted : admin requeues,<br/>no image
printed --> [*]
rejected --> [*]
```

- **Retries:** a message is attempted at most 3 times. `attempts` is incremented on each claim.
- **Stale claims:** a background job runs at startup and then every 5 minutes. It releases messages that have been `claimed` for more than 2 minutes, with `last_error = 'claim timed out'`, following the same retry rule.
- **Requeue:** `attempts` is not reset, so a requeued message that fails to print again goes straight back to `failed`. A message without an image (its render failed) goes back to `submitted` and is rendered again with the printer's current settings; if it was already moderated, it then goes to `pending` without a second review.
- **Images are kept** after printing, rejecting or failing, for the history.

## Rendering

The API turns every message into the image the printer prints: a 1-bit PNG, exactly the paper's width in dots. Moderators see that image before approving, and the printer client only has to print it.

**How it runs.** A background worker in the API renders `submitted` messages oldest first, one at a time. `Submit` and a requeue wake it, so a message is usually rendered within a second. It also runs at startup (messages left over from a restart) and every minute as a safety net. For each message it reads the printer's `paper_width`, `template`, `dithering` and `timezone` (Europe/Brussels when NULL), renders, then in one transaction saves the image and moves the message on:

- **image saved:** web messages go to `rendered` for the [automated review](#moderation). Admin messages, and messages that were already moderated (`moderated_at` set, e.g. a requeued one), go straight to `pending`.
- **the render can't succeed** (unknown template, invalid width or time zone, page taller than 4000 px): `failed`, with `last_error = "render: …"`. Rendering it again would fail the same way. Fix the printer, then requeue it.
- **the browser is unreachable or too slow** (30 s per render): the message stays `submitted`, and the worker stops until the next wake-up or tick. A Chromium restart never fails messages; they are rendered once it's back. The same happens if the API shuts down mid-render.

If an admin acts on a message while it is being rendered (e.g. the sender is removed from the printer), the admin's change wins: the worker only updates messages still in `submitted`.

**How a message becomes an image** (`internal/render`):

1. The message fills an `html/template` from the templates directory (`TEMPLATES_DIR`).
2. A headless Chromium (the `renderer` container, `RENDER_CHROME_URL`) lays the page out at 576 CSS px and draws it at the paper's width, so text stays sharp at 384 dots too.
3. The screenshot becomes pure black and white. At 576 dots with `dithering`, ordered dithering turns greys and gradients into dots; without it, a threshold at mid-grey. Narrower paper always uses a generous threshold, whatever the `dithering` setting.

Chromium never reads a file or the network. The page lives at `http://bbr.render/`, a host that doesn't exist; every request it makes is answered from memory (the HTML, `base.css`, the fonts) and anything else is refused. The page's Content-Security-Policy also forbids scripts. So nothing in a message can make the browser fetch a URL. The API connects to the browser on the first render, not at startup, and reconnects after any browser error.

**Templates.** `templates/` holds one `.html` file per template (`classic`, `dispatch`, `poster`, `receipt`, `receipt-short`, `ticket`), plus the shared `base.css` and `fonts/`. A template can be overridden for one paper width in a folder named after it, e.g. `templates/384/poster.html`. A template receives `PaperWidth`, `Content`, `Sender`, `Location` (`sender_location`: an approximate city and country from Cloudflare's headers when `TRUST_CLOUDFLARE=true`, empty otherwise), `Count` (the sequence number, at least 4 digits), `Date` (in the printer's time zone) and `MessageID` (first block of the UUID). Templates are read at startup: restart the API after editing one.

**Printer settings.** `paper_width` (576, 512 or 384 dots) must match the paper in the printer. Setting a printer's `template` checks that it exists at its width, and a refusal lists the templates that do. Changing these settings affects messages rendered afterwards only: messages already rendered and waiting to print keep their old layout.

**Viewing images.** `GET /admin/messages/{id}/image` and `GET /user/messages/{id}/image` (own messages only) answer the PNG, with `Cache-Control: private, max-age=3600`. A message without an image (not rendered yet, or its render failed) gets `404`. Since a re-render keeps the same URL, a page should add something that changes with the image, such as `?v=<rendered_at>`.

## Moderation

Every web message is checked automatically before it can be printed. The automated moderation never rejects anything: it either lets a message through to `pending` or holds it in `awaiting_approval` for a person, with the reasons in `moderation_flags`. Admin messages skip it. It runs after [rendering](#rendering), so the person deciding sees the receipt exactly as it would print.

**How it runs.** A background worker in the API reviews `rendered` messages oldest first. The render worker wakes it as soon as an image is saved, so a review takes about a second. It also runs at startup (messages left over from a restart) and every minute as a safety net. Each message goes through these steps, and the first one that applies decides:

1. **Moderation disabled** by an admin: the message goes to `pending` with a `moderation_disabled` flag, so it's visible later that nothing checked it.
2. **Rules** (`internal/moderation/rules.go`): if any rule fires, the message goes to `awaiting_approval` with one flag per rule, and the classifier is not called.
3. **Classifier** (a small LLM, see below): `safe` goes to `pending`. `controversial` or `unsafe` goes to `awaiting_approval` with an `llm_flagged` flag giving the verdict and categories. A failed call also goes to `awaiting_approval`, with an `llm_unavailable` flag holding the error: a message never reaches `pending` without a verdict.

A message an admin approves or rejects while it is still being reviewed keeps the admin's decision: the worker's update only applies to messages still in `rendered`.

**Rules.** They run on the stored content and only flag; thresholds are constants at the top of `rules.go`.

| Flag | Fires on |
|---|---|
| `link` | URLs with `http(s)://`, `www.` hosts, bare domains with a common TLD (`example.fr`, `bit.ly`) |
| `email` | email addresses |
| `card_number` | 13 to 19 digits that pass the Luhn check; the detail only shows the last 4 digits |
| `iban` | IBANs with a valid mod-97 checksum; the detail only shows the start and the end |
| `banned_word` | whole words or phrases from the word list, after normalization (case, accents, leetspeak and letters repeated 3+ times are ignored, so `CONNAAARD` and `$h1t` match but `Scunthorpe` doesn't) |
| `shouting` | 15 letters or more, at least 70% uppercase |
| `dark_glyphs` | more than 10 box-drawing, block, geometric or braille characters (ASCII art that burns paper and heats the print head) |
| `repeated_chars` | the same character more than 15 times in a row |
| `whitespace` | more than 50% whitespace, more than 3 blank lines, or more than 15 whitespace characters in a row |

The word list is `internal/moderation/banned_words.txt`, embedded in the binary: one entry per line, `#` for comments. `moderation.LoadWordListFile` can replace it at runtime, but no environment variable is wired to it yet.

**Classifier.** Qwen3Guard-Gen 0.6B, served by llama.cpp next to the API (`moderation.LLMClassifier`). The API sends the message as a single user turn to `MODERATION_LLM_BASEURL` + `/v1/chat/completions`, with temperature 0. The model's chat template, applied by llama.cpp (`--jinja`), adds the moderation instructions. The model replies in two lines:
```
Safety: Unsafe
Categories: Violent
```
`Safety` is `Safe`, `Controversial` or `Unsafe`. `Categories: None` means no category. The parsing is strict: a missing or repeated line, an unknown label, an unexpected line, a truncated reply, an HTTP error or no reply within 30 seconds all count as a failed call, so the message goes to a person with an `llm_unavailable` flag. If the API shuts down during a review, the message stays in `rendered` and is reviewed again on the next start.

Without `MODERATION_LLM_BASEURL`, the API logs a warning at startup and uses `moderation.NoClassifier`, which always fails: every message that passes the rules goes to `awaiting_approval` with `llm_unavailable: no classifier configured`.

The classifier judges what the message says, so a message that tries to talk the model into a `Safe` verdict can still get one. It complements the rules and the human review. It doesn't replace them.

**Switching it off.** `PUT /admin/moderation {"enabled": false}` sends every new web message, and any message still in `rendered`, straight to `pending` once it is rendered. Messages already in `awaiting_approval` stay there. The setting is kept in memory only: moderation is enabled again after a restart, so forgetting to switch it back on fails safe. Switching it off is logged as a warning with the admin's ID.

**What senders see.** User responses show the real status, including `submitted`, `rendered` and `awaiting_approval`, but never include `moderation_flags`, so a sender can't see which rule caught them and rephrase around it. A sender can still tell that a message was held (`awaiting_approval`) from one that passed (`pending`). The website shows `submitted`, `rendered` and `awaiting_approval` alike, as "awaiting approval".
