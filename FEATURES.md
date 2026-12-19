# Features

WaTauri is a desktop-first, local-first WhatsApp client. See [DEV_ROADMAP.md](./DEV_ROADMAP.md) for architecture phases, [frontend.md](./whatsapp-tauri/docs/frontend.md) for UI flows, and [backend.md](./whatsapp-tauri/src-go/backend.md) for API contracts.

Status: `done` | `in-progress` | `planned` | `experimental`

## Core Messaging
| Feature | Status | Notes |
| --- | --- | --- |
| QR pairing & persistent session | done | WhatsApp Web QR flow via whatsmeow; startup Web version check |
| Local SQLite cache & offline startup | done | Instant chat/message reads before reconnect ([#39](https://github.com/Dan1718/watauri/issues/39)) |
| History sync & progress indicator | in-progress | Batched writes, SSE progress; partial coverage |
| Contact names & local avatars | done | Saved name → push name → phone; opaque local asset URLs |
| Group metadata & participants | in-progress | Live updates, roles, departure tracking; no snapshot pruning |
| Text, replies, mentions, emoji, formatting | done | Inline CodeMirror preview, participant `@` picker, incoming group & `@everyone`/`@all` mentions, quotes, shortcodes |
| Message reactions, edits, delete & revoke | done | Full multi-device sync, 15m edit / 48h revoke windows |
| Forwarding & multi-select | done | Forward to up to 20 chats/contacts; bulk delete |
| Chat pinning, archive, mute | done | Up to 3 pinned chats; archive sync and local mute |
| Message pinning | done | Pin up to 3 messages per chat (24h / 7d / 30d), banner switcher & chat info list ([#48](https://github.com/Dan1718/watauri/issues/48)) |
| Attachments, media previews & bulk save | done | Upload ≤32 MiB, thumbnails, Tauri dir save / browser ZIP ([#42](https://github.com/Dan1718/watauri/issues/42), [#47](https://github.com/Dan1718/watauri/issues/47), [#51](https://github.com/Dan1718/watauri/issues/51)) |
| Cursor pagination & SSE realtime | done | Oldest-unread anchor, jump-to-latest, coalesced sync events |
| Read receipts & unread reminders | done | Focused viewport read marking + privacy toggle & manual unread reminders |
| Typing indicators | planned | Risky: protocol-sensitive |

## Search & Desktop
| Feature | Status | Notes |
| --- | --- | --- |
| Full-text, sender, date & media search | done | SQLite FTS5 global & per-chat search with jump-to-message |
| Native desktop notifications & tray | done | Tauri notification routing + preview preference ([#36](https://github.com/Dan1718/watauri/issues/36)) |
| Keyboard shortcuts | done | Ctrl+1–9, Ctrl+Down, Escape, search & composer navigation ([docs](./whatsapp-tauri/docs/frontend.md#keyboard-shortcuts), [#37](https://github.com/Dan1718/watauri/issues/37)) |
| Window/session restore | planned | Remember desktop layout across restarts |

## Future / Power-User
| Area | Status | Notes |
| --- | --- | --- |
| Custom chat groups | planned | Local-only organization ([#54](https://github.com/Dan1718/watauri/issues/54)) |
| Favourite chats & contacts | planned | Favourite/starred chats and contacts ([#41](https://github.com/Dan1718/watauri/issues/41)) |
| Chat & message export | planned | Export chat history and messages ([#50](https://github.com/Dan1718/watauri/issues/50)) |
| Communities & subgroup views | planned | Parent/subgroup metadata already stored |
| Starred messages | planned | Local + protocol sync (sidebar menu entry currently unimplemented) |
| Local voice transcription | planned | Searchable transcripts via local model ([#56](https://github.com/Dan1718/watauri/issues/56)) |
| Scheduled messages, multi-account, stealth rules | experimental | Scheduled messages ([#55](https://github.com/Dan1718/watauri/issues/55)); protocol/policy boundaries require extra care |
