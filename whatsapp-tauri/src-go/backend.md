# Backend API Reference

## Shared development data

`bun run dev:app` from `whatsapp-tauri` runs the development sidecar in `~/.local/share/watauri-dev` (`wa-session.db`, `userdata.db`, `avatars/`, `media-cache/`, `sync-progress.log`). Quit the running app from the tray before launching another worktree's sidecar. To reuse an already-running backend built with `bun run build:backend`, start it in `~/.local/share/watauri-dev` and run `WATAURI_DEV_BACKEND=external bun run dev:app`. The backend binds port `8090` before opening databases.

Base URL: `http://127.0.0.1:8090` (binds `:8090`, permissive CORS `Access-Control-Allow-Origin: *` for local dev). JSON responses of 256+ bytes compress with pooled `gzip` when `Accept-Encoding: gzip` is sent. `GET` JSON routes emit content-hashed `ETag` headers and return `304 Not Modified` on matching `If-None-Match`.

## Logging & Diagnostics

- Standard timestamped logs go to stderr (relayed by Tauri). Aggregate sync progress is also appended to `sync-progress.log`.
- `WATAURI_TRACE=1`: emits structured `[trace]` JSON spans for HTTP requests and WhatsApp events (no message content or SQL args).
- `WATAURI_LOG_SYNC_TIMING=1`: logs per-message and per-history-chunk parse/persist timings.
- `WATAURI_DUMP_HISTORY_SYNC=1`: writes parsed history-sync JSON payloads to `WATAURI_HISTORY_SYNC_DUMP_DIR` (default `history-sync-dumps`; contains private data).
- History chunks enter a bounded FIFO queue (up to 4 chunks / 16 MiB) and commit up to 100 messages per transaction, yielding priority to live incoming and outgoing message writes.

## Health & Auth

| Route | Behavior |
| --- | --- |
| `GET /health` | Returns `{"name":"whatsapp-tauri","status":"ok","mode":"go"\|"whatsmeow"}`. |
| `GET /api/auth/status` | Returns `{status, paired, qr, error}`. `status`: `unauthenticated`, `connecting`, `reconnecting`, `offline`, `connected`, `client_outdated`, `cache_unavailable`, `session_ended`. |
| `POST /api/auth/start` | Starts QR pairing when `unauthenticated` (no-op otherwise); uses a cached WhatsApp Web version for up to 24 hours before fetching a fresh version on startup. 30s initial QR timeout. |
| `POST /api/auth/logout` | Revokes the whatsmeow session and enters `session_ended`. |
| `POST /api/auth/reset` | Disconnects, deletes the stored whatsmeow device record, and enters `session_ended`. |

Account-scoped `/api/*` routes require a verified paired session (`401` otherwise). Paired offline sessions still serve cached reads and local read-marking; sends and media uploads return `503` while disconnected. Cache ownership is bound in `cache_account`; mismatched or unverifiable legacy caches return `cache_unavailable`.

## Chats & Contacts

### `GET /api/chats`
Returns stored chats (excluding `status@broadcast`), ordered by pins (`pinChangedAt DESC`, `jid ASC`) then latest message timestamp descending.
- `?summary=1`: omits group rosters, `groupMetadata`, and `lastMessage.reactions`, truncates plain-text `lastMessage.text` previews to 200 runes, resolves direct-chat `avatar`, and reports `hasPins` for active message pins; `?id=...` (repeatable up to 200): fetches specific chats.
- Direct-chat names resolve in saved-name → usable push-name → phone-number order. Group chats include `groupMetadata`, `isMember` (`false` when deleted, the bound account has a departure record, or a link-only community subgroup stub has no participants or messages yet), and `participants` (with `rank`: `0` member, `1` admin, `2` superadmin, plus phone/LID aliases), and `lastMessage` preserves `mentionedJids`, `groupMentions`, and `mentionsEveryone`.
- Live leaves record `participant_departures` so stale history/snapshots cannot resurrect departed members; live joins clear departures. Reconnect snapshots commit up to 32 members/tx.
- Unread counts derive from the forward-only `(last_read_timestamp, last_read_message_id)` boundary over incoming rows; `unreadReminder` is stored independently.

### `GET /api/contacts` & `GET /api/profile`
- `GET /api/contacts`: returns known contacts with non-redundant phone/LID aliases and local `/api/avatars/{id}` paths. Pass `?id=...` (repeatable up to 200) to fetch only specific contacts and their mapped aliases.
- `GET /api/profile`: returns `{id, pushName, readReceiptsEnabled}` for the authenticated user.

### `GET /api/avatars/{id}`
Serves locally cached preview-size raster avatars by opaque 32-hex asset ID (`X-Content-Type-Options: nosniff`, `ETag`, `Cache-Control: private, max-age=31536000, immutable`, `304 Not Modified` on matching `If-None-Match`). Avatars fetch with `Preview: true`, backfill prioritized by the 50 most recent chats (4 workers) then background (1 worker, 1s delay) while skipping `removed`/`unavailable` entries, and refresh/clear on `*events.Picture`.

## Messages

### `GET /api/chats/:id`
Returns cursor-paginated `MessagePage` (`messages`, `nextCursor`, `latestCursor`, `olderCursor`, `newerCursor`, `hasMore`, `hasOlder`, `hasNewer`, optional `anchorMessageId`), ordered oldest-to-newest.
- Query params: `limit` (1–200, default 100), `before` (older time cursor), `after` (revision delta or `afterTime` cursor), `anchor=oldestUnread` or `anchor=message:<id>` (404 if missing; cannot be combined with `before` or `after`).
- Messages include `quote`, ordered `mentionedJids`, `groupMentions` (`[{groupJid, groupSubject?}]` extracted from `ContextInfo.groupMentions`, unwrapping `GroupMentionedMessage` envelopes), `mentionsEveryone` (boolean derived from bit 0 of `ContextInfo.nonJIDMentions` / `WebMessageInfo.nonJIDMentions` in group chats), `reactions` (array of `{emoji, senderId, timestamp}`), `ownReaction`, `change` (`edit`|`revoke`|`delete` in delta queries), `mediaType`, and `attachmentName`.

### `GET /api/messages/search`
Full-text FTS5 search over local non-deleted messages (excluding `status@broadcast`), sorted newest-first.
- Params: `q` (≤512B; prefixes + quoted phrases), `chatId`, `senderId` (up to 3 aliases, or `me` alone), `mediaType` (`image`|`video`|`audio`|`document`), `after`/`before` (RFC3339 / RFC3339Nano, `after < before`), `limit` (1–100, default 30), `offset` (≥0).

### `POST /api/chats/:id/send`
Sends text (1–4096 bytes when no `mediaId`) or a staged attachment (`mediaId` from `POST /api/media/upload`, optional caption ≤4096 bytes) with optional `clientSendId` (≤128 bytes), `replyToId`, and ordered `mentionedJids` (validated against `@<user>` tokens for groups).
- Returns `200` on WhatsApp acknowledgement and persists asynchronously via the priority outgoing queue (capturing in-flight receipts in memory before commit). Audio cannot have a caption (`400`); missing target/token returns `404`; offline returns `503`.

### Message Actions
- `POST /api/chats/:id/change`: `{"kind":"edit"|"delete"|"revoke","id":"...","text":"...","mentions":[]}`. Enforces ownership, 15m edit (text and `image`/`video`/`document` captions) / 48h revoke windows, and app-state delete-for-me; `pending_changes` reconciles out-of-order events.
- `POST /api/chats/:id/reactions`: `{"id":"...","emoji":"👍"}` (empty string removes; non-empty must be one emoji/symbol grapheme cluster ≤128 bytes). Stored in `reactions` keyed by `(chat_jid, target, reactor)` with timestamp ordering.
- `GET` / `POST /api/chats/:id/pins`: returns up to 3 active pins (preserving `mentionedJids`, `groupMentions`, and `mentionsEveryone`); `POST {"id":"...","seconds":0|86400|604800|2592000}` validates direct/group chat and sender JIDs, checks group permissions, enforces 3-pin limit (`409` on adding a 4th), and syncs natively.
- `POST /api/chats/:id/forward`: `{"messageIds":[...],"recipients":[...]}` (1–20 unique non-AD recipients). Reuses stored media refs (excluding view-once/ephemeral), omits quotes/mentions, returns per-recipient `[{recipient, failed}]`.

## Chat State & Read Receipts
- `POST /api/chats/:id/read`: advances local read boundary through `messageIds` (or latest if omitted), returns `{"unreadCount": N}`. Queues WhatsApp read receipts when enabled unless `sendReceipt: false`.
- `POST /api/read-receipts`: `{"enabled": bool}` (`POST`-only) toggles receipt sending and clears `pending_reads` when disabled.
- `POST /api/chats/:id/reminder`: `{"enabled": bool}` toggles manual unread reminder (`204`).
- `PUT /api/chats/:id/archive`: `{"archived": bool}` syncs archive app-state (clearing pin on archive) and saves locally (`204`).
- `POST /api/chats/:id/pin`: `{"pinned": bool}` syncs whole-chat pin (max 3, `409` on 4th) (`204`).
- `POST /api/chats/:id/mute`: `{"muted": bool}` updates local mute (`204`).
- `GET /api/chats/:id/notification?messageId=...`: returns `{chatName, text, unreadCount}` for unmuted unread incoming messages, or `204` otherwise (used by Tauri desktop notifications).

## Media
- `POST /api/media/upload`: `multipart/form-data` with `file` (non-empty, ≤32 MiB, max 8 concurrent slots, 10m TTL); returns `201 {"id":"..."}`.
- `GET /api/media/metadata?chatId={chatId}&id=...`: loopback-only batch lookup for up to 50 attachment IDs in a chat. Returns a `{[messageId]: {mime, size, thumbnail}}` map from local SQLite with gzip compression, `ETag`, and `304` revalidation.
- `GET /api/media/{messageId}?chatId={chatId}`: loopback-only (desktop or localhost:3000/1420). Add `&preview=metadata` for local SQLite `{mime, size, thumbnail}` without downloading from WhatsApp; otherwise serves from a bounded 128 MiB local `media-cache/` (populated on download and outgoing upload) or downloads from WhatsApp and streams with `Content-Disposition: attachment`, `ETag`, and `304` revalidation.

## Real-time Events (`GET /api/events`)
SSE stream with a 32-event buffer per subscriber, 25s keep-alive heartbeats (`:\n\n`) and optional `?filter=incoming` to receive only incoming `message` events. Events: `auth` (carries `{status, paired, qr, error}` on connection, reconnection and auth transitions), `message`, `receipt` (with `scope: "local_read"` for local read updates), `chat` (with `scope: "meta"|"pins"|"roster"|"unread"`), `contact`, `sync` (`syncType`, `progress`, `syncState`, `metrics`), `resync`.
- Live incoming messages (`"incoming": true`) and `sync` updates publish immediately; other invalidations coalesce during active history syncs and flush every minute and on completion.
- `sync` progress events cover offline catch-up and message-bearing history syncs (`INITIAL_BOOTSTRAP`, `RECENT`, `FULL`, `ON_DEMAND`, or any chunk with conversations); single-shot chunks without percentage progress complete when the chunk finishes, while metadata-only chunks (`INITIAL_STATUS_V3`, `PUSH_NAME`, `NON_BLOCKING_DATA`) coalesce invalidations without publishing sidebar progress.
- Each unfiltered stream starts with the current `auth` snapshot before active sync snapshots. The incoming-only stream skips both. Slow subscribers receive `resync` with `syncState: "reset"`.

## Error Responses
Errors return `{"error":"..."}` JSON (or plain text for `405` / bare `404`): `400` invalid input/cursor, `401` unpaired, `403` forbidden, `404` missing resource, `405` wrong method, `409` pin limit, `413` upload >32 MiB, `500` internal/persistence failure, `502` upstream WhatsApp error, `503` offline/unavailable.
