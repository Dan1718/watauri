# Roadmap — WaTauri Desktop Client

## Architecture

Tauri v2 shell (Rust) hosts a Next.js / React 19 + Tailwind frontend communicating over local HTTP + SSE (`:8090`) with a bundled Go sidecar (`src-go/backend`) running [whatsmeow](https://github.com/tulir/whatsmeow) and SQLite (`modernc.org/sqlite` for `userdata.db`, `mattn/go-sqlite3` for `wa-session.db`).

## Phases

| Phase | Scope | Status |
| --- | --- | --- |
| **1. Sidecar wiring** | Go sidecar bundled via `externalBin`, HTTP API client, build scripts | ✅ Done |
| **2. WhatsApp auth** | QR pairing (`POST /api/auth/start`), status polling, logout/reset, cache account binding | ✅ Done |
| **3. Data & sync** | SQLite schema, batched HistorySync, live events, group metadata/participants, local avatars, SSE hub, offline cache startup | ✅ Done (roster pruning open) |
| **4. Messaging parity** | Send text/attachments, replies, mentions, inline formatting, reactions, edits/deletes/revokes, forwarding, message & chat pins, archive, mute, read receipts, desktop notifications | ✅ Done (typing/star open) |
| **5. Power-user features** | FTS5 search & filters (✅), media previews & bulk download (✅); custom groups, voice transcription, organized exports, scheduled sends, multi-account (🔜) | ⚠️ In progress |
| **6. Polish & ship** | Packaging (AppImage/dmg/NSIS), auto-update, e2e tests, accessibility & performance | 🔜 Planned |

## Open Limitations & Notes
- Group snapshots do not prune absent members; departure markers protect observed live leaves and follow mapped LID/phone aliases.
- Future safety net: merge pre-existing duplicate direct chats when `jid_mappings` links an `@lid` and `@s.whatsapp.net` chat.
- Risky protocol features (typing suppression, automation, multi-account) remain isolated behind explicit feature flags.
