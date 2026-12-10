# API

How clients authenticate, how accounts and printers are linked, and every route. For what the API does with a message, see [ARCHITECTURE.md](ARCHITECTURE.md).

## Roles and authentication

Every protected route expects an `Authorization: Bearer <token>` header. User and admin routes also accept the [session cookie](#session-cookie), which is what the website uses. The token type decides which route group can be called:

| Role | Route prefix | Token | Where it comes from |
|---|---|---|---|
| Admin | `/api/v1/admin` | `bbr_session_…` of a user with `is_admin = true` | a regular user session; the flag is set in the database (see [Admins](#admins)) |
| Printer | `/api/v1/printer` | `bbr_printer_…` | `POST /admin/printers` or `POST /admin/printers/{id}/rotate_token` |
| User | `/api/v1/user` | `bbr_session_…` | `POST /users/join` with a `bbr_join_…` join token, or `POST /users/claim` with a `bbr_invite_…` invite |
| Printer owner | `/api/v1/user/printers/{id}/…` | `bbr_session_…` of the user who owns printer `{id}` | an admin makes the user the owner of that printer |
| Public | `/api/v1/users/join`, `/api/v1/users/claim`, `/health` | none | |

- Printer, session, invite and join tokens are random (about 130 bits) and only ever stored as `sha256(token)`. Someone who gets a copy of the database can't use it to call the API.
- Every response that contains a plain token, invite or join token is sent with `Cache-Control: no-store`, and it is the only time that value is shown.
- A missing or invalid token gets `401`. A valid session of a non-admin user on `/api/v1/admin` gets `403`. A `500` from the auth middleware means the server couldn't check the token (for example, the database is down): retry later rather than treating the token as revoked.

### Session cookie
`POST /users/claim` and `POST /users/join` don't return the session token in the body. They answer `204` and set it as a cookie, so the browser keeps it across restarts and page scripts never see it:

```
Set-Cookie: __Host-bbr_session=bbr_session_…; Path=/; Max-Age=34560000; HttpOnly; Secure; SameSite=Lax
```

| Attribute | Why |
|---|---|
| `Max-Age` (400 days, the most browsers allow) | The cookie survives a browser restart. |
| `HttpOnly` | Page JavaScript can't read the token, so an XSS bug can't steal it. |
| `Secure` | Only sent over HTTPS. Browsers and curl treat `localhost` as secure, so local dev works over HTTP. |
| `SameSite=Lax` | Not sent on cross-site `POST`s, which blocks CSRF. Still sent when someone follows a link to the site. |
| `__Host-` prefix | The browser rejects the cookie unless it is `Secure`, has `Path=/` and no `Domain`, so a subdomain can't set or overwrite it. |

- On user and admin routes, `Authorization: Bearer` is checked first and the cookie is the fallback. A request that has both uses the header.
- When a request is authenticated by the cookie, the response sets the cookie again, so its 400 days restart from the last visit. Sessions never expire on the server, so the cookie is the only thing that can run out.
- When the cookie's session is unknown or revoked, the `401` also clears the cookie (`Max-Age=0`). A `500` leaves it alone, and so does a `401` for a bearer token.
- Revoking the current session (`DELETE /user/sessions/{id}`) clears the cookie as well.
- The cookie only works if the website and the API share one origin, with `/api/v1/` routed to the API (see `WEB_DIR` and [DEPLOY.md](../DEPLOY.md)).
- Each browser profile is its own session: a private window, another browser or cleared site data needs a new invite.

### Tokens

| Token | Prefix | Issued by | Grants | Lifetime | Used at |
|---|---|---|---|---|---|
| Printer | `bbr_printer_` | admin (create printer, `rotate_token`) | act as that printer | until rotated | `Authorization` on `/api/v1/printer/*` |
| Session | `bbr_session_` | the server, when an invite is claimed or a join token is used to sign up | act as that user; also the whole admin API if the user is an admin | until revoked (the cookie: 400 days after the last visit) | the `__Host-bbr_session` cookie, or `Authorization`, on `/api/v1/user/*` (and `/api/v1/admin/*` for admins) |
| Invite | `bbr_invite_` | admin (new account, or recovery) or the user themselves (device invite) | **one** new session on **that** account | admin: 2 days, device invite: 15 minutes; single use | `POST /users/claim` |
| Join | `bbr_join_` | the printer's owner, or the admin | **membership of one printer** for the account that uses it (an existing one, or a new one created at that moment). Never a login to an existing account. | 2 days, single use, revocable | `POST /users/join` (no session) or `POST /user/memberships` (with a session) |

An account has at most one pending invite: issuing a new one replaces it.

### Admins
An admin is a regular user with `users.is_admin = true`. There is no shared admin secret: each admin signs in with their own session, so admin access is revoked per device or per person like any other session (`DELETE /user/sessions/{id}`, or `DELETE /admin/users/{id}/sessions`). The flag is read on every request, so promoting or demoting takes effect on the next request.

There is no API route to grant the flag yet. Set it directly in the database:
```sql
UPDATE users SET is_admin = true WHERE id = '<user id>';
```

An admin still follows the [user lifecycle](#user-lifecycle). In particular, **an admin left with no printer loses all their sessions**, and a recovery invite can't be issued to a user with no printer. Keep every admin linked to at least one printer.

### Printer tokens
- **Issued once:** `POST /api/v1/admin/printers` returns the new printer with a `token` field. Copy it into the Pi's configuration.
- **Rotation:** `POST /api/v1/admin/printers/{id}/rotate_token` returns a new token. The old one stops working immediately. Use it when a token is lost (for example after reflashing the Pi's SD card) or may have leaked. The printer keeps its ID and message history.
- The printer's identity comes **from the token**, so printer routes don't take a printer ID.
- A printer can only claim and update **its own** messages. Another printer's message gets `404`, the same as an unknown ID, so its existence isn't revealed.

### User lifecycle

**Principle: every person creates their own credential.** Owners never create accounts or hold a login for someone else. They hand out join tokens, which grant membership of their printer to whoever uses them, under that person's own name. Only two things can create a session on an existing account: the user themselves (device invite) and the admin (recovery invite).

Each link between a user and a printer has a **role**, `member` or `owner`. Both may send to the printer. **Names are unique per printer** (ignoring case), not globally, so nothing printed is ambiguous, and nobody can probe which names exist elsewhere. A clash gets `409`.

| Action | Admin | Owner (own printer) | User (self) |
|---|---|---|---|
| Bring in a new person | `POST /admin/users` (invite), or a join token | a join token | — |
| Add an existing user to a printer | `PUT /admin/users/{id}/printers`, or a join token | a join token | redeem it: `POST /user/memberships` |
| Manage join tokens | `/admin/printers/{id}/join_tokens` | `/user/printers/{id}/join_tokens` | — |
| New device | recovery: `POST /admin/users/{id}/invite` | — | `POST /user/invite` |
| Sessions | `/admin/users/{id}/sessions` | — | `/user/sessions` |
| Remove from a printer | `PUT /admin/users/{id}/printers` | `DELETE /user/printers/{id}/members/{userID}` | leave: `DELETE /user/memberships/{printerID}` |
| Ownership | `PUT` / `DELETE /admin/printers/{id}/owner` | — | — |

1. **Getting an account.**
   - *With a join token (normal path):* the person's device sends `POST /users/join {join_token, username, device_name}`. In one transaction, the API checks the name is free on that printer, creates the account as a member of the printer, uses up the token and sets the [session cookie](#session-cookie) (`204`). An unusable token gets `401`. A taken name gets `409`, and the token remains usable.
   - *Created by the admin:* `POST /admin/users {username, printer_ids}` returns a `bbr_invite_…` invite, valid 2 days, which the person claims with `POST /users/claim {invite, device_name}`; that also sets the session cookie (`204`). An unknown, expired or already used invite gets `401`.
2. **More devices.** `POST /user/invite` returns an invite for the caller's own account, valid **15 minutes** (meant to be shown as a QR code). Another device claims it with `POST /users/claim`. Existing sessions are kept. The account comes only from the session, never from the request.
3. **Sessions.** A user has one session per device. `GET /user/sessions` lists them, with `current: true` on the one making the request. `DELETE /user/sessions/{id}` revokes one (`404` for someone else's session); revoking the current one logs out and clears the session cookie. The admin can list and revoke them too. Each session's `last_used_at` is updated when it authenticates a request, at most once every 5 minutes.
4. **Joining another printer.** A signed-in user sends `POST /user/memberships {join_token}`. The account becomes a member of the token's printer, and the response is the updated `/me`. A token that can't be used gets `400` (not `401`: the session is fine). Being already on that printer, or a name clash there, gets `409`. In both cases the token remains usable. Whoever uses a token joins **as themselves**; the owner sees who it was (`used_by`) in the token list and can remove them.
5. **Sending.** A user may only send to the printers they are linked to. Any other printer gets `404 printer not found`, so its existence isn't revealed. `GET /user/printers` lists the allowed ones.
6. **Leaving or being removed.** The owner removes a member, the admin drops the printer with `PUT /admin/users/{id}/printers`, or the user leaves with `DELETE /user/memberships/{printerID}`. An owner can't leave their own printer (`409`); the admin removes or transfers ownership. On every path:
   - the user's queued messages to that printer (`submitted`, `rendered`, `awaiting_approval` and `pending`) are rejected, so nothing they sent is printed afterwards;
   - if the user has no printer left, all their sessions are revoked and their pending invite stops working. The account and its message history are kept. If they join again with a token and no session, a new account is created.
7. **Ownership (admin only).** There is one owner per printer and one owned printer per user, enforced by two partial unique indexes; an owner can still be a member of other printers.
   - `PUT /admin/printers/{id}/owner {user_id}` does it in one transaction: it demotes the current owner to member, then promotes or adds the new owner. The new owner already owning another printer gets `409`.
   - `DELETE /admin/printers/{id}/owner` demotes the owner to member, or with `?keep_as_member=false` removes their link (with the effects of step 6).
   - A join token created by an owner only works while that user still owns the printer. Losing ownership revokes their pending tokens.
   - Owner routes are checked per printer: on a printer you don't own you get `403`. Losing ownership takes effect on the next request.
8. **Recovery.** If a user has lost every device, `POST /admin/users/{id}/invite` sets a new 2-day invite and **revokes all their sessions** (a lost phone may be in someone else's hands). Send `{"revoke_sessions": false}` to keep them. A user with no printer gets `409`.

Not covered yet: deleting or renaming accounts.

## Request flow

```mermaid
sequenceDiagram
autonumber
actor U as Web user
actor A as Admin
participant API as bbr API<br/>(handler → service → store)
participant DB as Postgres
participant R as Renderer<br/>(headless Chromium)
participant P as Printer agent
Note over U,P: 0. Onboarding
alt join token (from the printer's owner or the admin)
U->>API: POST /api/v1/users/join {join_token, username, device_name}
API->>DB: find usable token, lock its printer<br/>name free on that printer? (409)
API->>DB: INSERT users, mark token used,<br/>INSERT user_printers (member), INSERT user_sessions
API-->>U: 204, Set-Cookie: __Host-bbr_session
else account created by the admin
A->>API: POST /api/v1/admin/users {username, printer_ids}
API->>DB: INSERT users (invite_hash, invite_expires_at)<br/>INSERT user_printers
API-->>A: 201 {user, invite}
U->>API: POST /api/v1/users/claim {invite, device_name}
API->>DB: clear invite_hash WHERE not expired<br/>INSERT user_sessions
API-->>U: 204, Set-Cookie: __Host-bbr_session
end
opt already has an account: join another printer
U->>API: POST /api/v1/user/memberships {join_token}
API->>DB: lock printer, check name and membership,<br/>mark token used, INSERT user_printers (member)
API-->>U: 200 {me}
end
Note over U,P: 1. Submission
U->>API: POST /api/v1/user/messages {printer_id, content}
API->>DB: check user_printers (unknown pair → 404)
API->>API: sanitize and validate content (1..500)<br/>source=web, capture sender_ip
API->>DB: INSERT sender_id, status=submitted
API-->>U: 201 {message}
A->>API: POST /api/v1/admin/messages {printer_id, content}
API->>DB: INSERT sender_id=admin, source=admin, status=submitted
API-->>A: 201
API->>API: wake the render worker
Note over U,P: 2. Rendering (background worker)
loop until no submitted message is left
API->>DB: SELECT oldest submitted, and its printer
API->>R: render (template, paper_width, dithering, timezone)
alt image
R-->>API: PNG
API->>DB: one transaction: UPSERT message_renders,<br/>UPDATE status=rendered (pending for admin or<br/>already moderated messages), rendered_at<br/>WHERE status=submitted
API->>API: wake the review worker
else bad template, width, time zone, or page too tall
API->>DB: UPDATE status=failed, last_error WHERE status=submitted
else browser unreachable or too slow
API->>API: stop, the message stays submitted<br/>(retried at the next wake-up or tick)
end
end
Note over U,P: 3. Automated review (background worker)
loop until no rendered message is left
API->>DB: SELECT oldest rendered
API->>API: moderation disabled? rules? classifier?
API->>DB: UPDATE status=pending (moderated_by=auto, moderated_at)<br/>or status=awaiting_approval, append moderation_flags<br/>WHERE status=rendered
end
Note over U,P: 4. Manual moderation
A->>API: GET /api/v1/admin/messages?status=awaiting_approval
API-->>A: 200 [messages]
A->>API: GET /api/v1/admin/messages/{id}/image
API-->>A: 200 image/png
alt approve
A->>API: PATCH /api/v1/admin/messages/{id}/approve
API->>DB: UPDATE status=pending, moderated_at=now(), moderated_by=admin<br/>WHERE status=awaiting_approval
else reject
A->>API: PATCH /api/v1/admin/messages/{id}/reject
API->>DB: UPDATE status=rejected, moderated_at=now(), moderated_by=admin<br/>WHERE status=awaiting_approval
end
API-->>A: 200 (409 if status already changed)
Note over U,P: 5. Printing
Note over API,P: The printer ID comes from the token (never from the URL).
loop every few seconds
P->>API: POST /api/v1/printer/heartbeat {error?}
API->>DB: UPDATE printers SET last_heartbeat_at=now(), error
end
P->>API: POST /api/v1/printer/messages/oldest/claim
alt quiet hours
API-->>P: 204 No Content (not recorded as a heartbeat)
else
API->>DB: SELECT oldest pending of this printer that has an image<br/>FOR UPDATE SKIP LOCKED<br/>UPDATE status=claimed, claimed_at, attempts+1<br/>(also counts as a heartbeat), return the image
alt queue empty
API-->>P: 204 No Content
else job claimed
API-->>P: 200 {message, image (base64 PNG)}
P->>P: print the image
alt print ok
P->>API: PATCH /api/v1/printer/messages/{id}/printed
API->>DB: UPDATE status=printed, printed_at<br/>WHERE status=claimed AND printer_id=caller
else print error
P->>API: PATCH /api/v1/printer/messages/{id}/failed {error}
API->>DB: UPDATE last_error,<br/>status = attempts < 3 ? pending : failed<br/>WHERE status=claimed AND printer_id=caller
end
end
end
Note over U,P: 6. Status check
U->>API: GET /api/v1/user/messages/{id}
API-->>U: 200 {message} (404 if not the caller's)
```

## Reference

All request and response bodies are JSON. Errors always have the shape `{"error": "…"}`. Unknown fields in a request body are rejected with `400`.

### Status codes

| Code | Meaning |
|---|---|
| `200` / `201` | Success / resource created |
| `204` | Success with no body (heartbeat, session revocation, empty claim queue or quiet hours) |
| `400` | Invalid body, path ID, query parameter or field value, including an unknown printer ID inside a request body, or a join token that can't be used when redeemed with a session |
| `401` | Missing or invalid token, an invalid invite, or a join token that can't be used to sign up |
| `403` | Valid user token, but the caller doesn't own the printer in the URL ([owner routes](#owner-routes)) |
| `404` | The resource in the URL doesn't exist or isn't visible to the caller (another printer's message, another user's message or session, a printer the user may not send to, a user who isn't a member of the owner's printer, a used or unknown join token) |
| `409` | The message's current status doesn't allow this transition, an ownership rule would be broken (printer already owned, user already owns a printer, owner leaving their printer), the name is already used on that printer, the user is already on that printer, or an invite is requested for a user with no printer |
| `500` | Unexpected server error |

### List query parameters

These apply to `GET /admin/messages`, `GET /admin/printers`, `GET /admin/users`, `GET /user/messages` and the join token lists. An invalid value gets `400`; it is never silently ignored or replaced.

| Parameter | Values | Default |
|---|---|---|
| `limit` | integer, 1 to 10 | `10` |
| `offset` | integer, ≥ 0 | `0` |
| `status` *(messages only)* | one or more statuses, comma-separated or repeated: `?status=pending,failed` or `?status=pending&status=failed` | all statuses |
| `order` *(messages only)* | `asc` or `desc` (case-insensitive), by `sequence_number` | `desc` |

Printers, users and join tokens are listed newest first.

### Message content
- Leading and trailing whitespace is trimmed; the result must be 1 to 500 characters.
- Control and invisible formatting characters are stripped, to prevent ESC/POS command injection. Newlines are kept: `\r\n` and `\r` become `\n`, and lines after the 10th newline are joined with spaces.
- Error strings sent by printers (`heartbeat`, `failed`) are stripped of control characters other than newline and tab.

### Public routes

| Method | Route | Body | Response |
|---|---|---|---|
| `GET` | `/health` | | `200 OK` if the database answers, otherwise `500` |
| `POST` | `/api/v1/users/claim` | `{"invite", "device_name"}` | `204`, sets the [session cookie](#session-cookie) |
| `POST` | `/api/v1/users/join` | `{"join_token", "username", "device_name"}` | `204`, sets the session cookie: a new account, member of the token's printer |

### Admin routes
All prefixed with `/api/v1/admin`, with the session token of an [admin](#admins). Other users get `403`.

**Messages**

| Method | Route | Body | Response |
|---|---|---|---|
| `GET` | `/messages` | | `200 [message]` with [list parameters](#list-query-parameters) |
| `POST` | `/messages` | `{"printer_id", "content"}` | `201 message`, status `submitted`; `pending` once rendered, without moderation |
| `GET` | `/messages/{id}` | | `200 message` |
| `GET` | `/messages/{id}/image` | | `200` `image/png`: the [rendered](ARCHITECTURE.md#rendering) receipt; `404` if it has none |
| `PATCH` | `/messages/{id}/approve` | | `200 message` (`awaiting_approval` → `pending`) |
| `PATCH` | `/messages/{id}/reject` | | `200 message` (`awaiting_approval` → `rejected`) |
| `PATCH` | `/messages/{id}/requeue` | | `200 message` (`failed` → `pending` if it has an image, `failed` → `submitted` to render it again otherwise) |
| `GET` | `/moderation` | | `200 {"enabled"}` |
| `PUT` | `/moderation` | `{"enabled"}` (required) | `200 {"enabled"}`: switches the [automated moderation](ARCHITECTURE.md#moderation) on or off |

Every message response (admin and user) includes `rendered_at`, the time of the last successful render (`null` until then). Admin message responses also include `sender_ip`, `sender_location`, `attempts`, `last_error` (a print error, or a render error starting with `render:`), `moderation_flags` and `moderated_by`, which user responses leave out (printer responses have `sender_location` only). Every response includes `source` (`web`, or `admin` for a message an admin sent through `POST /admin/messages`), so an admin sees in their own history which messages skipped moderation.

**Printers**

| Method | Route | Body | Response |
|---|---|---|---|
| `GET` | `/printers` | | `200 [printer]` |
| `POST` | `/printers` | `{"model", "recipient_name", "paper_width", "template", "dithering"?, "quiet_start"?, "quiet_end"?, "timezone"?}` | `201 printer` with `token` |
| `GET` | `/printers/{id}` | | `200 printer` |
| `PATCH` | `/printers/{id}` | `{"model"?, "recipient_name"?, "paper_width"?, "template"?, "dithering"?}` | `200 printer` |
| `GET` | `/printers/{id}/stats` | | `200 {messages_claimed, messages_printed, messages_failed, print_attempts, last_claimed_at, last_printed_at}` |
| `PUT` | `/printers/{id}/quiet_hours` | `{"quiet_start", "quiet_end", "timezone"?}` | `200 printer` |
| `DELETE` | `/printers/{id}/quiet_hours` | | `200 printer` (keeps `timezone`, used for the printed date) |
| `POST` | `/printers/{id}/rotate_token` | | `200 {"token"}` |
| `PUT` | `/printers/{id}/owner` | `{"user_id"}` | `200 user`: the new owner; the previous owner becomes a member |
| `DELETE` | `/printers/{id}/owner` | query `keep_as_member` (default `true`) | `204`; demotes the owner to member, or removes their link; `404` if there is no owner |
| `POST` | `/printers/{id}/join_tokens` | | `201 join token` with `join_token`, `created_by: null` |
| `GET` | `/printers/{id}/join_tokens` | | `200 [join token]` with [list parameters](#list-query-parameters) |
| `DELETE` | `/printers/{id}/join_tokens/{tokenID}` | | `204`; `404` if unknown or already used |

Quiet hours are `"HH:MM"` strings and may cross midnight (`"22:00"` to `"07:00"`). They need both ends, and the ends must differ. `timezone` is an IANA name, used for quiet hours and for the date printed on receipts. Setting quiet hours without one sets Europe/Brussels. It stays `null` on a printer created without quiet hours, and then means Europe/Brussels too. A printer is `online` when its last heartbeat is less than 20 seconds old.

`paper_width` is the printable width in dots: `576` (80 mm paper), `512` or `384` (58 mm). `template` must exist at that width (see [Templates](ARCHITECTURE.md#rendering)); otherwise the request gets `400` with the list of templates that do: `template not available for the given paper width: expected one of classic, dispatch, …`. `dithering` defaults to `false`. Changing them only affects messages rendered afterwards. Printer responses, including `GET /user/printers`, include all three.

**Users**

| Method | Route | Body | Response |
|---|---|---|---|
| `POST` | `/users` | `{"username", "printer_ids"?}` | `201 user` with `invite` |
| `GET` | `/users` | | `200 [user]` |
| `GET` | `/users/{id}` | | `200 user` |
| `PUT` | `/users/{id}/printers` | `{"printer_accesses": [{"printer_id", "role"}]}` (required; replaces all links; `[]` removes all access) | `200 user` |
| `POST` | `/users/{id}/invite` | optional `{"revoke_sessions"}` (default `true`) | `200 {"invite", "expires_at"}`; account recovery: revokes all sessions unless `{"revoke_sessions": false}` |
| `GET` | `/users/{id}/sessions` | | `200 [session]`, newest first |
| `DELETE` | `/users/{id}/sessions` | | `204`, revokes every active session |
| `DELETE` | `/users/{id}/sessions/{sessionID}` | | `204` (repeating it is harmless) |

An unknown user or printer in the URL gets `404`. An unknown printer in `printer_ids` or `printer_accesses` gets `400`, and nothing is changed. In `printer_accesses`, `role` must be `member` or `owner`, and listing the same printer twice with different roles gets `400`. A name already used on one of the printers gets `409`. Users created with `POST /users` are always members. Use `PUT /printers/{id}/owner`, or `printer_accesses`, to make someone an owner. A user who is left with no printer loses their sessions and invite (see [User lifecycle](#user-lifecycle)).

A join token looks like `{id, printer_id, created_by, status, used_by: {id, name} | null, created_at, expires_at, used_at, revoked_at}`. `status` is `pending`, `used`, `revoked` or `expired`. The plain `join_token` is only in the create response.

### Printer routes
All prefixed with `/api/v1/printer`, with the printer's token.

| Method | Route | Body | Response |
|---|---|---|---|
| `POST` | `/heartbeat` | optional `{"error"}`; omitting it clears the printer's error | `204` |
| `POST` | `/messages/oldest/claim` | | `200 message` with `image`, or `204` if the queue is empty or during quiet hours |
| `PATCH` | `/messages/{id}/printed` | | `200 message` (`claimed` → `printed`) |
| `PATCH` | `/messages/{id}/failed` | `{"error"}` | `200 message` (`claimed` → back to `pending`, or `failed` after 3 attempts) |

The claim response is `{id, sequence_number, sender_name, sender_location, source, printer_id, content, created_at, image}`. `image` is the [rendered](ARCHITECTURE.md#rendering) receipt, a 1-bit PNG exactly `paper_width` dots wide, base64-encoded: print it as is. The other fields are for logs; the printer doesn't need them to print. Only messages that have an image are claimed. The `printed` and `failed` responses have the same fields, without `image`.

Printer error strings are never rejected. Control characters other than newline and tab are removed, surrounding whitespace is trimmed, and anything over 250 characters is cut and ends with `…`. A heartbeat `error` that is empty after this cleanup clears the printer's error.

### User routes
All prefixed with `/api/v1/user`, with the user's session token.

| Method | Route | Body | Response |
|---|---|---|---|
| `GET` | `/me` | | `200 {id, name, is_admin, printer_accesses: [{printer_id, role}]}` |
| `GET` | `/printers` | | `200 [printer]`, the printers this user may send to |
| `GET` | `/messages` | | `200 [message]`, only the caller's, with [list parameters](#list-query-parameters) |
| `POST` | `/messages` | `{"printer_id", "content"}` | `201 message`, status `submitted` (see [what senders see](ARCHITECTURE.md#moderation)) |
| `GET` | `/messages/{id}` | | `200 message`, `404` if it isn't the caller's |
| `GET` | `/messages/{id}/image` | | `200` `image/png`, the [rendered](ARCHITECTURE.md#rendering) receipt; `404` if it isn't the caller's or has no image |
| `POST` | `/invite` | | `200 {"invite", "expires_at"}`: a 15-minute invite for the caller's own account, to claim on another device |
| `GET` | `/sessions` | | `200 [session]` with `current`, newest first |
| `DELETE` | `/sessions/{sessionID}` | | `204`; `404` if it isn't the caller's; revoking the current session logs out and clears the session cookie |
| `POST` | `/memberships` | `{"join_token"}` | `200 me`: the caller is now a member of the token's printer |
| `DELETE` | `/memberships/{printerID}` | | `204`: leave a printer; `409` for the owner; `404` if not a member |

### Owner routes
All prefixed with `/api/v1/user/printers/{id}`, with the session token of the user who owns printer `{id}`. Anyone else gets `403`.

| Method | Route | Body | Response |
|---|---|---|---|
| `PUT` | `/quiet_hours` | `{"quiet_start", "quiet_end", "timezone"?}` | `200 printer` (same rules as the admin route) |
| `DELETE` | `/quiet_hours` | | `200 printer` (keeps `timezone`) |
| `GET` | `/members` | | `200 [{id, name, role}]`, newest first, without the owner |
| `DELETE` | `/members/{userID}` | | `204`; `404` if that user isn't a member of this printer |
| `POST` | `/join_tokens` | | `201 join token` with `join_token`; works only while the caller owns the printer |
| `GET` | `/join_tokens` | | `200 [join token]` with [list parameters](#list-query-parameters), including who used each one |
| `DELETE` | `/join_tokens/{tokenID}` | | `204`; `404` if unknown, from another printer, or already used |

Owners get the user-facing printer response, without `error` and `last_heartbeat_at`. Owners can't create accounts: people join with a join token, under the name they choose.
