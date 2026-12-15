# WaTauri

## Overview 

WaTauri is an experimental, local-first desktop WhatsApp client built with Tauri.

It connects to WhatsApp Web, syncs chats and messages into a local SQLite database, and exposes them through a desktop UI. The project is open source and currently under active development.

## Why this exists 

I have an ick for the official WhatsApp Web experience. 

I'm basically trying to explore a desktop-first experience, with stronger organization, more power user features like, better search, better bulk actions, improved media workflows, and more control in general. 

Obviously, this should do everything that WhatsApp Web currently does (yet to be achieved), but faster and more reliable and then some. 

## Status 

This project is early-stage and experimental. 

Paired sessions can show cached chats before WhatsApp reconnects. The client supports QR pairing, local history, live updates, read receipts, replies, mentions, emoji, reactions and attachments. The client also supports media previews and bulk downloads, with desktop notifications in the Tauri app.

Use the sidebar to search cached messages across chats, or the magnifying glass in a chat header to search just that conversation. Type word prefixes or put an exact phrase in double quotes. Message filters let you narrow results by sender, date or media type, even without a search term. Select a result to jump to the message.

History coverage, contact names and group membership can still be incomplete. See the [feature tracker](./FEATURES.md) for individual features and the [backend reference](./whatsapp-tauri/src-go/backend.md) for API limitations.

## Screenshots

None yet. 

## Tech Stack 

Desktop: Tauri   
Frontend: Next.js, React   
Backend: Go   
Database: SQLite   
Whatsapp Client: whatsmeow   
Package manager: bun   

## Requirements 

- Go   
- Bun  
- Rust and Cargo  
- Tauri CLI dependencies  

## Getting started 

Clone the repo 

```bash
git clone https://github.com/Dan1718/watauri.git
cd watauri/whatsapp-tauri
``` 

Install the dependencies: 
```bash
bun install
```

Run the app in development (frontend hot reload stays enabled; restart the app manually after Rust changes):

```bash
bun run dev:app
``` 

Development worktrees share [local session data](./whatsapp-tauri/src-go/backend.md#shared-development-data). Quit the running app from the tray before starting another sidecar. To reuse a running backend, run `WATAURI_DEV_BACKEND=external bun run dev:app`.

Use `bun run build` to build the frontend. The desktop dev command builds the Go sidecar at startup. Restart it after Go changes.

## Usage 

1. Start the app with `bun run dev:app`.
2. Open the desktop window. 
3. Pair your WhatsApp account using the QR code.
4. Allow time for the initial history sync.

Runtime data is stored locally using SQLite. 

## Project Structure 
``` 
whatsapp-tauri/
  src/app/             Next.js frontend
  public/              Static assets
  src-go/              Go backend and WhatsApp client
  src-tauri/           Tauri desktop shell
  docs/                Project notes and API docs
``` 

## Roadmap 

GitHub milestones track issues for each phase. The [development roadmap](./DEV_ROADMAP.md) covers implementation details.

- [Phase 1 — Client Completion](https://github.com/Dan1718/watauri/milestone/1)
- [Phase 2 — Better Desktop Client](https://github.com/Dan1718/watauri/milestone/2)
- [Phase 3 — Power-User Organization](https://github.com/Dan1718/watauri/milestone/4)
- [Phase 4 — Search and Export](https://github.com/Dan1718/watauri/milestone/3)
- [Phase 5 — Experimental Features](https://github.com/Dan1718/watauri/milestone/5)

## Security 

This app runs a local backend and stores WhatsApp session data locally.
Do not commit:
*.db
*.db-wal
*.db-shm
wa-session.db
userdata.db
The backend should only be exposed locally. Do not run it on a public interface unless you understand the security implications.

## Contributing 

Contributions are welcome. Check the [open issues](https://github.com/Dan1718/watauri/issues) before starting work.

## Disclaimer. 

There is a fair bit of AI generated code and documentation. 
This project is not affiliated with WhatsApp, Meta, or any official WhatsApp product.
It uses WhatsApp Web behavior through whatsmeow. Use at your own risk.
