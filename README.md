# WaTauri

Experimental, local-first desktop WhatsApp client built with Tauri, Next.js/React, Go (`whatsmeow`), and SQLite.

## Capabilities

- QR device pairing, persistent session, and instant offline startup from local SQLite cache.
- Chats, cursor-paginated history, live SSE updates, read receipts, unread reminders, replies, `@` participant mentions, incoming group mentions and `@everyone`/`@all` tags, inline formatting, emoji, reactions, edits/deletes/revokes, forwarding, chat and message pins, archive, and mute.
- Attachments, on-demand media previews, bulk downloads, FTS5 message search with sender/date/media filters, keyboard shortcuts, and native desktop notifications.

See [FEATURES.md](./FEATURES.md), [DEV_ROADMAP.md](./DEV_ROADMAP.md), [frontend.md](./whatsapp-tauri/docs/frontend.md), and [backend.md](./whatsapp-tauri/src-go/backend.md).

## Getting Started

Requirements: Go (`1.26+`), Bun, Rust/Cargo, and Tauri CLI system dependencies.

```bash
git clone https://github.com/Dan1718/watauri.git
cd watauri/whatsapp-tauri
bun install
bun run dev:app
```

Development worktrees share [local session data](./whatsapp-tauri/src-go/backend.md#shared-development-data). Quit the running app from the tray before launching another sidecar, or reuse a running backend with `WATAURI_DEV_BACKEND=external bun run dev:app`.

Useful checks and build scripts from `whatsapp-tauri`:

- `bun run build` / `bun run build:backend`: build the Next.js frontend or Go sidecar.
- `go -C src-go test ./...`, `bun run test`, `bun run typecheck`: run backend tests, frontend tests, and TypeScript checks.

## Project Structure

```text
whatsapp-tauri/
  src/app/      Next.js frontend
  public/       Static assets
  src-go/       Go sidecar, whatsmeow client, and backend API docs
  src-tauri/    Tauri desktop shell (tray, notifications, file dialogs)
  docs/         Frontend flow docs
```

## Contributing

Contributions are welcome. Check the [open issues](https://github.com/Dan1718/watauri/issues) before starting work.

Use **Rebase and merge** for every pull request. Keep branches current by rebasing onto the latest target branch.

## Security & Disclaimer

Session and message databases (`*.db*`, `wa-session.db`, `userdata.db`) are stored locally and must never be committed. Keep the backend (which listens on `:8090`; `/api/media/{messageId}` is restricted to loopback) bound to local use only.

This project is not affiliated with WhatsApp or Meta; it uses whatsmeow at your own risk. Portions of the code and docs were created with AI assistance.
