# Burn Before Reading
**Burn Before Reading** is a project to physically print messages left by people on a website. Vetted users write short messages on a simple website, and a *receipt thermal printer* at the recipient's home prints them almost instantly. This Go API stores the messages, checks them, turns each one into the image to print, and hands it to the Raspberry Pi that drives the printer.

> Thermal printers do not require ink to print as they directly burn tiny dots on the paper

## How it works
1. A printer's owner hands out a **join link**. Someone opens it, picks a name and is signed in on that device. They can then write to that printer.
2. They write a message on the website.
3. The API [renders](ARCHITECTURE.md#rendering) it into a black-and-white image, with that printer's paper width and receipt template.
4. The API's [automated moderation](ARCHITECTURE.md#moderation) checks it: rules (links, email addresses, shouting…) and a small language model. A message that passes is queued for printing. Anything else waits for an admin, who sees the receipt exactly as it would print and approves or rejects it.
5. The Raspberry Pi next to the printer polls the API, takes the oldest queued message of its printer, prints the image and reports back.

Messages sent by an admin skip moderation. A printer can have quiet hours, during which messages wait.

## Components

| Component | Role |
|---|---|
| **API** (this directory) | Accounts, messages, moderation, rendering, the printers' queue. Serves the website too. |
| **Postgres** | Everything the API stores, including the rendered images. |
| **Renderer** | A headless Chromium the API uses to draw receipts from HTML templates (`templates/`). |
| **Classifier** | Qwen3Guard-Gen 0.6B served by llama.cpp, used by the automated moderation. |
| **Printer client** | Runs on a Raspberry Pi next to each printer: claims messages and prints their image. |
| **Website** | Plain HTML, CSS and JavaScript in [`../web`](../web/README.md): write, follow, history, admin. |

## People and printers
- **Users** write to the printers they are members of. Each person signs in with their own devices; nobody holds a login for someone else.
- **Printer owners** are users who manage one printer: its members, join links and quiet hours.
- **Admins** are users with an admin flag. They moderate, manage every printer and account, and can send messages that skip moderation.
- **Printers** authenticate with their own token and can only see their own messages.

## A message's life

```mermaid
flowchart LR
    submitted -- image ready --> rendered
    rendered -- passes moderation --> pending
    rendered -- flagged --> awaiting_approval
    awaiting_approval -- admin approves --> pending
    awaiting_approval -- admin rejects --> rejected
    submitted -. admin message .-> pending
    pending -- printer claims it --> claimed
    claimed -- printed --> printed
    claimed -- 3 failed attempts --> failed
    failed -. admin requeues .-> pending
```

A print error puts the message back in the queue, up to 3 attempts. The full state diagram is in [ARCHITECTURE.md](ARCHITECTURE.md#message-states).

## Documentation

| File | What's in it |
|---|---|
| [API.md](API.md) | Authentication and tokens, the user lifecycle, the request flow and every route. |
| [ARCHITECTURE.md](ARCHITECTURE.md) | Database schema, message states, how rendering and moderation work. |
| [DEVELOPMENT.md](DEVELOPMENT.md) | The devcontainer, seed data, environment variables, example requests. |
| [../web/README.md](../web/README.md) | The website. |
| [../DEPLOY.md](../DEPLOY.md) | Deployment. |

## Quick start
In the devcontainer (Postgres, the classifier and the renderer are already running):
```shell
psql "$DATABASE_URL" -f migrations/seed.sql   # sample printers, users and messages
go run .                                      # API and website on http://localhost:8080
```
Then open the site and sign in as the seeded admin, Dave, as described in [../web/README.md](../web/README.md#running-it). [DEVELOPMENT.md](DEVELOPMENT.md) has the other seeded accounts and example requests.
