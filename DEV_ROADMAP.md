# Roadmap — WaTauri Desktop Client

## Architecture

Tauri v2 shell (Rust) hosts a Next.js 15 / React 19 + Tailwind CSS v4 frontend communicating over local HTTP + SSE (`:8090`) with a bundled Go 1.26 sidecar (`src-go/backend`) running [whatsmeow](https://github.com/tulir/whatsmeow) and SQLite (`modernc.org/sqlite` for `userdata.db`, `mattn/go-sqlite3` for `wa-session.db`).

## Implementation Phases

These six implementation phases track architectural and product capability areas on `main` independently from the GitHub issue milestones below.

| Phase | Scope | Status |
| --- | --- | --- |
| **1. Sidecar wiring** | Go sidecar bundled via `externalBin`, HTTP API client, build scripts | ✅ Done |
| **2. WhatsApp auth** | QR pairing (`POST /api/auth/start`), startup WA Web version lookup, SSE auth snapshots with polling fallback, logout/reset, `cache_account` binding | ✅ Done |
| **3. Data & sync** | SQLite schema, batched HistorySync, live events, group metadata/participants, local avatars, SSE hub, offline cache startup | ✅ Done (roster pruning open) |
| **4. Messaging parity** | Send text/attachments, replies, participant/group/`@everyone`/`@all` mentions, inline formatting, reactions, edits/deletes/revokes, forwarding, message & chat pins (banner + chat info), archive, mute, read receipts, desktop notifications | ✅ Done (typing/star open) |
| **5. Power-user features** | FTS5 search & filters (✅), media previews & bulk download (✅), keyboard shortcuts & Escape layering (✅); open backlog: favourite chats/contacts ([#41](https://github.com/Dan1718/watauri/issues/41)), chat/message export ([#50](https://github.com/Dan1718/watauri/issues/50)), custom chat groups ([#54](https://github.com/Dan1718/watauri/issues/54)), voice transcription ([#56](https://github.com/Dan1718/watauri/issues/56)), scheduled messages ([#55](https://github.com/Dan1718/watauri/issues/55)) | ⚠️ In progress |
| **6. Polish & ship** | Packaging (AppImage/dmg/NSIS), auto-update, e2e tests, accessibility & performance | 🔜 Planned |

## GitHub Milestones & Open Backlog

GitHub milestones group issues by product goal. The numbered implementation phases above track engineering work separately. See each milestone for live progress.

| Milestone | Tracked work |
| --- | --- |
| [#1 Client Completion](https://github.com/Dan1718/watauri/milestone/1) | All assigned issues completed |
| [#2 Phase 2: Better Desktop Client](https://github.com/Dan1718/watauri/milestone/2) | All assigned issues completed |
| [#4 Phase 3: Power-User Organization](https://github.com/Dan1718/watauri/milestone/4) | [#41 Favourite chats and contacts](https://github.com/Dan1718/watauri/issues/41), [#54 Custom chat groups](https://github.com/Dan1718/watauri/issues/54) |
| [#3 Phase 4: Search and Export](https://github.com/Dan1718/watauri/milestone/3) | [#50 Chat and message export](https://github.com/Dan1718/watauri/issues/50), [#56 Voice note transcription](https://github.com/Dan1718/watauri/issues/56) |
| [#5 Phase 5: Experimental Features](https://github.com/Dan1718/watauri/milestone/5) | [#55 Scheduled messages](https://github.com/Dan1718/watauri/issues/55) |

## Open Limitations & Notes
- Group snapshots do not prune absent members; departure markers protect observed live leaves and follow mapped LID/phone aliases.
- Future safety net: merge pre-existing duplicate direct chats when `jid_mappings` links an `@lid` and `@s.whatsapp.net` chat.
- Composer `@` autocomplete lists group participants only; incoming/stored group mentions (`@<group>@g.us`) and `@everyone`/`@all` tags render in messages, chat previews, and pins without composer insertion support.
- Risky protocol features (typing suppression, automation, multi-account) remain isolated behind explicit feature flags.
- Several shell UI controls remain visual placeholders without backend wiring yet (including the `Status`/`Channels`/`Communities`/`AI`/`Profile` tabs, sidebar header menu items, chat header `Video call`, `ChatInfoPanel` `Edit`/`Add a description`/`Add members`/`Disappearing messages`/`Remind me`/`Search`/`Exit group`/`Block contact`/`Delete`, and composer `Attach contact`/`Create poll`/`Add event`/`Send later`/voice recording controls).
