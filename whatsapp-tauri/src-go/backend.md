# Backend API Reference

## Shared development data

`bun run dev:app` from `whatsapp-tauri` runs the development sidecar in
`~/.local/share/watauri-dev`. The directory holds `wa-session.db`,
`userdata.db`, and `avatars/`. Pair once and then quit from the tray and relaunch the app
from other worktrees to reuse the linked device and cached data. Release builds
keep their existing sidecar working directory.

To import existing development data, stop the source and destination backends
first. If the shared directory has no data yet, copy the session database, user
database, any SQLite WAL files, and the avatar directory from the same worktree's
`whatsapp-tauri/src-tauri` directory. If WhatsApp has revoked the saved session,
pair again in the shared directory.

To keep a backend running while switching desktop frontends, build it with
`bun run build:backend` from the chosen worktree's `whatsapp-tauri` directory.
Then run that worktree's `src-go/backend` binary by absolute path with
`~/.local/share/watauri-dev` as its working directory. Launch the desktop
frontend with `WATAURI_DEV_BACKEND=external bun run dev:app`. Stop the running
backend before switching backend builds. The backend claims port 8090 before
opening its databases, so a second launch on that port exits before starting
another WhatsApp connection.


Base URL: `http://127.0.0.1:8090` for local clients. **Current implementation caveat:** the server actually binds to `:8090` (all interfaces). Middleware sets `Access-Control-Allow-Origin: *`, allows `Content-Type`, and advertises `GET, POST, PUT, OPTIONS`; this permissive configuration is a known security issue. This document distinguishes implemented routes from proposed API contracts.

## Logging

The Go backend writes timestamped logs to stderr; the Tauri host forwards sidecar output to its console. The backend currently uses Go's standard `log` package without configurable levels or separate development/production filtering.

History sync emits one start log per sync type and one completion summary when progress reaches 100%. The summary aggregates chunk count, conversations and messages seen/stored/skipped, push names, JID mappings, and elapsed time. Per-chunk success summaries are omitted. History-sync processing errors continue to be logged as they occur.

History-sync JSON dumps are separate from normal logging and are disabled by default. Setting `WATAURI_DUMP_HISTORY_SYNC=1` writes full parsed sync payloads to `WATAURI_HISTORY_SYNC_DUMP_DIR` (or `history-sync-dumps` by default); those files can contain private message and contact data.

### Opt-in performance tracing

Set `WATAURI_TRACE=1` in the environment before launching the app to enable verbose structured trace records. For a local Tauri run, rebuild the sidecar and start the app from the same shell:

```sh
cd whatsapp-tauri
bun run build:backend
WATAURI_TRACE=1 bun run dev:app
```

Trace records are emitted as one-line JSON with a `[trace]` prefix to backend stderr; the Tauri host relays them to its console with the `[go:err]` prefix. Tracing is disabled by default.

The trace stream includes:

- HTTP request spans and response status/byte counts. Dynamic chat and avatar IDs are replaced with route placeholders in trace route names.
- Chat-list and message-page store/assembly and JSON-encoding spans.
- History-sync chunk, dump, push-name, JID-mapping, conversation, group participant/metadata, message parsing, and message insertion timings and item counts.
- WhatsApp event-handler duration by event type, sync/contact/group sync spans, and text-send timings. The whatsmeow call reports its internal queue, socket send, and response wait separately. The asynchronous persistence span reports time in the outgoing queue and the duration of the write attempt, including store lock wait. Message content and JIDs are not included in trace fields.
- Avatar backfill, attempt, queue wait, per-JID lock wait, WhatsApp picture lookup, download, file write, and metadata persistence timings. Avatar events report contact/group type and byte/count fields, not JIDs or URLs.
- Realtime event publication fan-out and SSE event encoding/write/flush timings, including slow-subscriber resync counts.
- SQLite prepare, query, execution, and row-iteration timings for database calls. SQL statement text is included to identify the operation; bound argument values are omitted.
- One-second aggregates for store read/write mutex acquisitions: counts, cumulative wait, and maximum wait, to show contention without writing a log record while a store lock is held.
- Logging overhead. Each trace event reports the prior trace event's end-to-end emission time and the most recent logger output write time in `previous_trace_emit_ns` and `previous_log_write_ns`. These values are necessarily one event behind because a record cannot include the duration of its own completed write.

History-sync chunks share a trace ID for the lifetime of a sync type. Context-aware HTTP, history-message insertion, message sending, and avatar database operations carry `trace_id` and `span_id` fields for correlation. Other SQLite operations still emit individual timings, but may not share their caller's trace ID when they use legacy non-context database calls. Trace instrumentation adds work and can increase log volume; enable it for diagnosis and turn it off for normal use. The ordinary application logs remain unchanged when tracing is disabled.

---

## Health

### `GET /health`

Returns server status. Used by the title bar badge and frontend connectivity checks.

**Response `200`**
```json
{
  "name": "whatsapp-tauri",
  "status": "ok",
  "mode": "go"
}
```

| Field | Values |
|-------|--------|
| `mode` | `"go"` — sidecar HTTP API |
| `status` | `"ok"` |

**Status**: Implemented (`GET`)

---

## Auth

### `GET /api/auth/status`

Returns local account availability, the WhatsApp connection state, and any available QR code.

**Response `200`**
```json
{
  "status": "reconnecting",
  "paired": true,
  "qr": "",
  "error": ""
}
```

| Field | Values |
|-------|--------|
| `status` | `"unauthenticated"`, `"connecting"` (QR pairing), `"reconnecting"`, `"offline"`, `"connected"`, `"client_outdated"`, `"cache_unavailable"`, `"session_ended"` |
| `paired` | Whether the device has a linked session whose account can use the local cache |
| `qr` | base64 PNG data URL (`data:image/png;base64,...`) or empty string |
| `error` | Explanatory message for an outdated client, unavailable cache, or ended session |

- A verified stored session can browse cached chats and paginated messages as soon as the local API starts. Version lookup, connection, and history sync run in the background. The backend falls back to the built-in client version when lookup fails.
- While paired and offline, the chat and message GET endpoints keep serving SQLite data. Local read marking remains available. Sending returns `503` until WhatsApp connects. Realtime and history updates refresh the same local data when available. History inserts preserve existing message IDs and leave the current preview intact for equal or older timestamps.
- Logout, reset, and revocation remove access to the cache and return `session_ended` for the current process. Restart WaTauri to create a new pairing session. Account-scoped API requests return `401` until a session is verified. The cache records its owning account and can be reopened by that account. A legacy cache with an existing session adopts that session's account on upgrade.
- A populated legacy cache without a saved session has no verifiable owner. A mismatched account or an unverifiable cache returns `cache_unavailable`. Use a separate backend data directory to pair a different account and keep the previous cache on disk.
- Pairing starts only in `unauthenticated`. The initial QR preparation times out after 30 seconds. Once a QR is available, WhatsApp's QR-channel terminal events determine the outcome. Pairing errors clear the QR and allow a retry.
- `client_outdated` clears the QR. Restart the backend to retry version lookup. The frontend polls auth status about every two seconds while open.

**Status**: Implemented (`GET`; method validation is not enforced on this route)

---

### `POST /api/auth/start`

Triggers new QR pairing. If already connected/connecting, should be a no-op (not error).

**Request**: No body.

**Response `200`**
```json
{
  "status": "connecting",
  "qr": "data:image/png;base64,..."
}
```

**Behavior**:
- Must check `wa.status` before calling `Connect()`. If status is already `"connected"` or `"connecting"`, return immediately without action.
- Must wrap `wa.status = "connecting"` in the mutex.
- Connection is started asynchronously while the QR channel is monitored.
- If the initial QR is not received within 30 seconds, or pairing fails/ends without success, clear the QR and restore `"unauthenticated"` so a retry can start.
- A stale pairing attempt cannot overwrite the state of a newer attempt.

**Status**: Implemented (`POST`; pairing is a no-op unless unauthenticated)

---

### `POST /api/auth/logout`

Disconnects the client and asks whatsmeow to revoke the device session. The handler does not explicitly delete the database file.

**Response `200`** — empty body.

**Behavior**:
- Calls whatsmeow `client.Logout()` to revoke the device session.
- Clears the QR code and marks the session ended after a successful logout.

**Status**: Implemented (`POST`)

---

### `POST /api/auth/reset`

Development convenience endpoint. Disconnects and deletes the stored whatsmeow device/session data without sending the normal logout/revoke flow.

**Response `200`**

**Behavior**:
- Calls `Disconnect()`
- Deletes the stored device data through whatsmeow (the handler does not directly remove the database file)
- Marks the session ended and closes access to the cached account. Restart and scan a QR code to pair again.

**Status**: Implemented (`POST`; development reset)

---

## Chats

### `GET /api/chats`

The sidebar uses `GET /api/chats?summary=1` to skip group rosters. Repeat
`id` up to 200 times to fetch only the affected chats, for example
`/api/chats?summary=1&id=123%40g.us`. Unknown IDs return no rows. Opening a
group requests `/api/chats?id=123%40g.us` with participants. Omitting all
parameters preserves the full response. A SQLite read transaction keeps the
list and its contact lookups consistent while WAL writes proceed independently
of the application store mutex.


Returns all chats for the authenticated user from local SQLite storage.

**Response `200`**
```json
[
  {
    "id": "chat-1",
    "participants": [
      { "id": "user-1", "name": "Alice", "avatar": "/api/avatars/0123456789abcdef0123456789abcdef", "status": "online" }
    ],
    "lastMessage": {
      "id": "msg-123",
      "chatJid": "chat-1",
      "senderId": "user-1",
      "text": "Hey!",
      "timestamp": "2026-07-19T12:00:00Z",
      "status": "delivered",
      "isFromMe": false
    },
    "unreadCount": 2,
    "isGroup": false,
    "name": null,
    "avatar": null,
    "isArchived": false,
    "isStarred": false,
    "isCommunity": false
  }
]
```

**Behavior**:
- Reads chat metadata from local SQLite.
- Excludes WhatsApp's special `status@broadcast` chat by its JID. This only affects `GET /api/chats`; the stored row is retained, and ordinary chats are not filtered based on their display name.
- Includes archived chats; the frontend filters them.
- Direct-chat names are resolved from stored contacts when available.
- Null contact fields in placeholder rows are treated as empty when resolving direct-chat names.
- Group participants are returned when stored; otherwise `participants` is `[]`.
- Each group participant includes numeric `rank`: `0` member, `1` admin, `2` superadmin. This field is omitted from direct-chat participants and contact responses. No new endpoint is required.
- Group participant records preserve `name` and `pushName` separately, include `phoneNumber` and phone/LID aliases when mapped, and set `isSaved` when a saved contact name exists under either alias.
- Participants come from joined-group snapshots, explicit history conversation `participant` records, and live group-info join/leave/promote/demote lists. History inserts missing members only: repeated, partial, or participant-free chunks never delete members or overwrite existing ranks. Missing history ranks default to member for newly inserted rows. Message senders and `pastParticipants` are not treated as current membership evidence.
- History participants from each conversation are normalized and persisted together in one SQLite transaction, with a single mapping-table read; departure protection and insert-only rank semantics are retained.
- Participant IDs are non-device phone JIDs where a reliable mapping is available, otherwise valid LIDs are retained. Legacy phone servers are normalized. Learning a mapping merges participant aliases transactionally, preserving the higher rank on collisions; subsequent live/snapshot updates can explicitly demote members. This normalization does not change direct-chat identity.
- Contact enrichment is optional. Empty contact placeholders satisfy storage foreign keys. The frontend displays group participant names in saved-name, usable push-name, phone-number order and uses `Unknown contact` when no phone mapping exists; it does not display an unmapped LID as a contact name.
- Live participant changes publish the existing chat-scoped SSE invalidation after persistence. History chunks use the existing chat/resync invalidations, including mapping-only chunks.
- Live leaves atomically delete active membership and persist a group/participant departure marker in `participant_departures`. History and role-only events cannot restore departed members, including after restarts. An explicit live join clears the marker atomically with its participant upsert.
- Reconnect processes up to 32 group members per transaction. Contacts, identity mappings and membership changes commit together. Exact matches skip writes. A constraint violation rolls the batch back and retries smaller batches to isolate the failed member. Other storage failures stop that group. Reconnect uses the existing bounded avatar backfill after contact sync. Unsolicited joins still request missing avatars on arrival.
- Incoming messages take priority between roster batches and history writes. The message transaction creates a missing chat before inserting the message, so duplicates and unsupported events avoid a preliminary chat update.
- Requested joined-group snapshots capture the durable `participant_revision` before the network request. A snapshot can restore an explicitly listed member only if their departure was already recorded when that request began. Departures processed while the snapshot was in flight remain protected. Unsolicited `JoinedGroup` snapshots lack this boundary and cannot clear departure markers. Snapshots never infer removals from omitted members.
- Departure markers follow reliable LID/phone mappings, including mappings learned later. Startup migration also reconciles participant aliases already stored by older versions. When previously unmapped aliases have contradictory membership evidence, a departure wins conservatively until a known rejoin or eligible snapshot. Markers are not time-expired; they are removed on confirmed restoration or deletion of the group.
- Limitations: history is partial; existing ranks are intentionally not refreshed from history. In-flight snapshot protection covers departures, not all rank updates or out-of-order live events. Unknown identity mappings, missed events, and incomplete snapshots still prevent a guaranteed complete current roster. Departure markers protect observed leaves only; older versions did not retain departures, so those cannot be reconstructed on upgrade.
- Group chats include a nested `groupMetadata` object when group metadata has been received. It includes available description, owner/creation, restrictions, disappearing-message, approval, community relationship, suspension, and deletion fields. The existing top-level `isAnnouncement` and `isSuspended` values remain compatibility aliases.
- Group metadata is populated from joined-group sync, available history-sync conversation fields, and live group-info events. Partial updates modify only supplied values; absent fields preserve stored values.
- A `lastMessage`, when present, is loaded from its stored message row and includes its chat JID, sender, text, timestamp, status, media type when non-empty, and `isFromMe` value. If the chat references a missing message row, `lastMessage` is omitted.
- The sidebar, notification badge, message pages and oldest unread anchor use the same SQLite boundary. Count only stored inbound messages ordered after `(chats.last_read_timestamp, chats.last_read_message_id)` by nanosecond timestamp and binary ID. The boundary only advances. Outgoing delivery status stays separate.
- `initial_unread` is a temporary history hint. The first snapshot skips that many newest incoming messages to locate a read position. Until the position is known, only locally available rows contribute to the badge. Live arrivals extend the hint. Missing snapshot data defaults existing history to read. A local read, linked-device read or live outgoing message establishes a boundary even during import.
- Migration uses the latest recorded inbound read or cleared flag, falling back to the legacy count for older databases. It drops the independent count and flags in the same transaction.
- Real-time invalidations are streamed over `GET /api/events`; the frontend refreshes the chat list on connection and relevant events, without a polling fallback when SSE is disconnected.

**Status**: Implemented (`GET`, SQLite-backed)

Chat `avatar` values are empty when no local picture is available; otherwise they contain a local API path such as `/api/avatars/{opaque-id}`. WhatsApp CDN URLs are never returned. Direct-chat participants use the same local URL contract.

---

### `GET /api/messages/search`

Requires a paired session. Searches the local message cache across chats, excluding
removed messages and `status@broadcast`. For example, `/api/messages/search?q=green+te&mediaType=image`
finds matching image captions. The response is a JSON array of message summaries
with `id`, `chatJid`, `senderId`, `isFromMe`, `text`, `timestamp`, `status` and
optional `mediaType` and `attachmentName`. Open a hit with
`GET /api/chats/:id?anchor=message:<messageId>` to load surrounding messages.

| Parameter | Meaning |
| --- | --- |
| `q` | Up to 512 bytes. SQLite FTS5 matches all word prefixes in the message text or caption. Double quotes group exact token phrases. Operators such as OR are literal words. |
| `chatId` | Restrict to one chat JID. |
| `senderId` | Sender JID. Repeat up to three times for equivalent contact identifiers, or use `me` alone for outgoing messages. |
| `after`, `before` | RFC3339 instants, inclusive lower bound and exclusive upper bound. The UI uses local midnight after the selected end date. |
| `mediaType` | One of `image`, `video`, `audio`, `document`. |
| `limit`, `offset` | Default 30 and 0. Limit must be 1–100 and offset must be nonnegative. |

Filters combine with AND. Omitting text allows sender, date and media searches
to include captionless messages. Chat scope alone, an empty search or punctuation
alone returns `[]`. Results sort by timestamp descending and then message ID
descending. New arrivals can shift offsets between requests. Invalid ranges, media
types or pagination return HTTP 400.

### `GET /api/chats/:id`

Returns a cursor-paginated message page for a specific chat. Messages are ordered oldest-to-newest in the response.

**Response `200`**
```json
{
  "messages": [
    {
    "id": "msg-456",
    "senderId": "me",
    "text": "Sure, see you then!",
    "timestamp": "10:31 AM",
    "status": "read"
    }
  ],
  "nextCursor": "...",
  "latestCursor": "...",
  "hasMore": true,
  "olderCursor": "...",
  "newerCursor": "...",
  "hasOlder": true,
  "hasNewer": false
}
```

Unknown chat IDs currently return an empty message page (`200`), not `404`.

**Query parameters**:
- `limit` — bounded page size.
- `before` — cursor for older messages.
- `after` — revision cursor for polling deltas, or a time cursor for newer messages.
- `anchor=message:<id>` centers a page on a stored message in this chat. A missing target returns HTTP 404. Use the older and newer cursors to continue in either direction.
- `anchor=oldestUnread` — returns a window around the oldest stored unread inbound message and includes its ID in `anchorMessageId`. Follow `newerCursor` while `hasNewer` is true to reach the latest message. `latestCursor` tracks revision deltas independently.

**Behavior**:
- Returns `[]` in `messages` for unknown or empty chats.
- Message responses include `chatJid`, `senderId`, `text`, `timestamp`, `status`, and `isFromMe`; `mediaType` is omitted when empty because it uses `omitempty`.
- Replies include a `quote` snapshot with `id`, `senderId`, `text`, optional `mediaType` and optional `isFromMe`. Live and history ingestion retain the snapshot independently of the original row. Reimporting history can fill missing snapshots on older rows.
- Message responses include `mentionedJids`, an ordered array of the JIDs listed in the message payload's `ContextInfo`. Messages without mention metadata return an empty array. Live messages and parsed history-sync messages use the same extraction and persistence path.
- Parsed history messages are inserted per conversation in one SQLite transaction. Duplicate IDs preserve existing message content, each inserted message receives a distinct revision, FTS triggers still index each inserted message, and the conversation's last-message summary is updated once for the newest imported message.
- Mention JIDs are retained as supplied by WhatsApp, including LIDs. Existing LID/phone-JID mappings remain available in group-participant identity data so callers can match aliases to saved contacts or use the full phone JID as a fallback identifier.
- The `message_state` view derives `unread` for each inbound row. The oldest unread request falls back to the latest page without an anchor when no local unread row exists.

**Status**: Implemented (`GET`; SQLite, pagination, oldest-unread anchor)

---

### `POST /api/chats/:id/change`

Send one action per request. The server checks the stored chat, author and original timestamp before contacting WhatsApp. A successful request returns `true` after acknowledgement and local persistence.

| Request | Behavior |
| --- | --- |
| `{"kind":"edit","id":"msg-1","text":"Updated","mentions":[]}` | Edit your own text or image, video or document caption within 15 minutes. An empty caption removes it. Mention JIDs follow the order of the tokens in the replacement text. |
| `{"kind":"delete","id":"msg-1"}` | Delete for me using the linked-device app state patch. This also works for received and revoked messages. |
| `{"kind":"revoke","id":"msg-1"}` | Request deletion for everyone for your own message within 48 hours. Incoming group admin revocations are supported. |

Bulk deletion uses the same endpoint sequentially. A partially completed selection can retry the remaining messages. Acknowledgement does not guarantee that every recipient has processed a revocation. Offline requests return 503. Invalid actions return 400, expired or unauthorized edits and revocations return 403, and unavailable messages return 404.

Live and history events update the original SQLite row and advance its revision. The optional message field `change` is `edit` for replacements or `revoke` for a deleted-message placeholder. Personal deletion removes the row from timeline pages. Revision queries still emit `change: "delete"` so clients can remove a cached bubble. Deletions clear text, mentions, attachment references and the row's own quote. They exclude the message from unread counts, active pins and forwarding. Previously sent replies retain their independent quoted snapshots.

`pending_changes` holds events received before their target. Insertion applies them in the same transaction. Personal deletion wins over revocation, which wins over an edit. Edit timestamps prevent stale imports from replacing newer content. Changes refresh the chat and message over SSE.

### `POST /api/chats/:id/reactions`

Send `{"id":"message-id","emoji":"👍"}` to add or replace your reaction in a direct or group chat. An empty emoji removes it. The backend resolves the original sender from that chat’s stored message and sends the reaction through WhatsApp. On acknowledgement it applies the same update as a linked-device reaction and returns `true`.

Messages include `reactions`, an array of active reactions ordered by time and sender. Each entry contains `emoji`, `senderId` (the reactor’s JID) and `timestamp` (Unix seconds). The array is empty after the last removal. `ownReaction` remains available while the current account has a reaction, including one sent from another device.

SQLite stores one row per chat, target message and reactor in `reactions`. An empty reactor key represents the bound account. Migration imports legacy `messages.own_reaction` values with timestamp zero because their original times were never saved. Live events, standalone history events and embedded history reactions use sender milliseconds for ordering. A removal keeps an empty emoji so older events cannot restore it. At equal timestamps a removal wins, then emoji text breaks ties. Missing history entries do not imply removal.

Reactions can arrive before the target message. Once it exists, accepted updates advance its revision and publish a `message` SSE refresh with the target ID, subject to normal history coalescing. Reactions never increment unread counts or create timeline messages.

### `GET /api/chats/:id/pins` and `POST /api/chats/:id/pins`

GET returns up to three active pins in descending change order. Each includes the message preview fields, ordered `mentionedJids` from the original message (an empty array when absent), and `expires` in Unix milliseconds. Expired pins disappear from results. Unpin timestamps prevent older history events from restoring removed pins.

POST accepts `{"id":"msg-789","seconds":604800}`. Durations are 86400, 604800 or 2592000 seconds. Use 0 to unpin. Changes apply to everyone. The backend checks membership and admin restrictions in groups, sends a native pin event and saves the change after acknowledgement. A fourth pin returns HTTP 409. A live pin change publishes a chat invalidation and does not create an unread message.

### `POST /api/chats/:id/forward`

Use the source chat ID in the path. Send one or more distinct message IDs and 1–20 distinct recipient JIDs for direct chats, contacts or groups. The request body is limited to 64 KiB.

```json
{"messageIds":["msg-1","msg-2"],"recipients":["123@s.whatsapp.net","456@g.us"]}
```

The backend loads the complete selection from the source chat before sending. Each recipient receives separate messages in ascending chat order (timestamp, then ID). Text, images, video, audio, documents and stickers are supported. Media reuses the stored WhatsApp download reference, caption and filename. Expired media may no longer be downloadable. View-once media, disappearing media and earlier records without a reference cannot be forwarded. Sticker references are available for newly ingested messages.

The outgoing message carries WhatsApp forwarding metadata. Quotes, source identity and mention notifications are omitted. Each acknowledged send uses the usual outgoing persistence and realtime update path.

HTTP 200 reports each recipient’s failed source IDs. An empty list means WhatsApp accepted all sends for that recipient. A failure does not stop subsequent sends. Retrying the full request can duplicate successful sends.

```json
[{"recipient":"123@s.whatsapp.net","failed":[]},{"recipient":"456@g.us","failed":["msg-2"]}]
```

HTTP 400 indicates invalid input or an unavailable source message. HTTP 503 indicates an unavailable account. HTTP 500 indicates a storage error.

### `POST /api/chats/:id/send`

Sends and persists a text message or a single attachment to a chat.

**Request**
```json
{
  "text": "Hello! How are you?",
  "clientSendId": "client-generated-uuid"
}
```

For group mentions, send `mentionedJids` in the same order as the selected mentions in `text`. For example, `{"text":"Hi @123 and @456","mentionedJids":["123@s.whatsapp.net","456@lid"]}`. Each selected member contributes an entry, including repeated mentions. Plain text without metadata sends no mention notifications. The API validates group scope, JID syntax and ordered numeric tokens. The client selects members from the group roster. Text, replies and attachment captions share the same WhatsApp context and stored mention metadata.

Include `replyToId` on text or attachment sends to reply. The backend resolves the original from the same chat and constructs WhatsApp quote metadata. A missing target returns HTTP 404. Formatting markers remain in the text sent to WhatsApp and stored locally. The frontend renders them.

`clientSendId` is an optional client-generated correlation ID. When supplied, the send response and the post-commit `message` invalidation include it so the frontend can reconcile its optimistic message with the WhatsApp message ID.

**Response `200`**
```json
{
  "id": "msg-789",
  "clientSendId": "client-generated-uuid",
  "status": "sent",
  "chatJid": "123@s.whatsapp.net",
  "senderId": "me-or-own-jid",
  "text": "Hello! How are you?",
  "timestamp": "2026-07-19T12:00:00Z",
  "mediaType": "",
  "isFromMe": true
}
```

For an attachment, include the token from `POST /api/media/upload` as `mediaId`. The optional `text` is a caption for images, videos, and documents. Audio attachments have no caption. The response includes `mediaType` and, when retrievable, `attachmentName`.

**Response `400`** — invalid text or an audio attachment with a caption. Text-only sends require non-empty text. A missing, expired, or already claimed upload token returns `404`.

**Response `503`** — WhatsApp client unavailable. Invalid chat IDs return `400` and send failures return `502`.

**Behavior**:
- Holds the outgoing message in memory while whatsmeow sends it. The local `userdata.db` does not gate dispatch.
- Returns the acknowledged message as JSON as soon as WhatsApp responds. The acknowledgment means WhatsApp accepted the message. Delivery and read receipts can follow.
- Queues the acknowledged message for a local SQLite write and chat summary update. Ready outgoing writes take priority over ordinary store writers once the active writer finishes. Receipts that arrive before the commit are captured in memory.
- Publishes the message invalidation after committing. Chat and history reads reflect the row once the write commits. Failed writes retry with the same WhatsApp message ID and never dispatch again.
- If the backend exits before the write commits, the local copy can be missing until a subsequent sync restores it.

**Status**: Implemented (`POST`)

---

### `POST /api/chats/:id/typing`

Sends a typing/presence indicator.

**Request**
```json
{
  "action": "typing" | "recording" | "pause" | "off"
}
```

**Response `204`** — no content.

**Behavior**:
- `"typing"` and `"recording"` start the indicator with a 10s timeout.
- `"pause"` resets the timeout.
- `"off"` immediately stops.
- Calls `wa.client.SendChatPresence()`.

**Status**: Not implemented; proposed contract only.

---

### `POST /api/chats/:id/read`

Advances the read position through the newest matching local message. Omit `messageIds` or pass an empty list to read through the latest stored message. A successful response includes the remaining `unreadCount`.

- The focused desktop chat requires a message’s bottom edge to stay visible for 200 ms. The New divider stays at its original message until the chat closes.
- Every earlier inbound message becomes read. Changed rows receive distinct revisions for paginated refreshes. Linked-device `read-self` events advance the same position without echoing receipts.
- With receipts enabled, the transaction queues newly covered IDs unless the request specifies `sendReceipt: false`. Local reads work offline. The worker batches by chat and sender and retries failed attempts after 30 seconds.
- `POST /api/read-receipts` accepts `{"enabled":false}` to disable receipts and discard queued IDs. Re-enabling only applies to future reads. The desktop supplies its existing preference at startup.
- `POST /api/chats/:id/reminder` accepts `{"enabled":true}` to set an independent `unreadReminder` in the chat list and Unread filter. Clear it with `false`. Neither operation changes the read position or sends receipts.

**Status**: Implemented (`POST`; optional `sendReceipt` and `messageIds` body)

---

### `PUT /api/chats/:id/archive`

Sets archive status. Repeating the current state succeeds without a network request.

**Request**
```json
{
  "archived": true
}
```

**Response `204`**

**Behavior**:
- Sends the WhatsApp archive patch before updating SQLite. Archiving clears the pin. Unarchiving does not restore it. Offline changes return 503 and rejected patches return 502. Neither is queued.
- Linked-device changes update the same state and publish a chat refresh. SQLite stores the latest archive event time so older events and history imports cannot undo a change.
- The Archived tab counts unread chats, including unread reminders. Both Chat Info and the chat context menu leave the current conversation open.
- History seeds the WhatsApp auto-unarchive preference in `archive_settings`. Later settings events take precedence. Until the preference is known, chats stay archived. When enabled, new incoming live messages unarchive the chat. Imported history, duplicate messages and outgoing messages do not.

---

### `PUT /api/chats/:id/star`

Toggles starred status.

**Request**
```json
{
  "starred": true
}
```

**Response `204`**

**Behavior**: Local persistence first, protocol sync when available.

**Status**: Not implemented; proposed contract only.

---

### `GET /api/chats/:id/media`

Returns media messages in a chat.

**Response `200`**
```json
[
  {
    "id": "media-001",
    "type": "image" | "video" | "audio" | "document",
    "caption": null,
    "mimeType": "image/jpeg",
    "fileSize": 245760,
    "timestamp": "2024-06-15T14:30:00Z",
    "senderId": "user-1",
    "mediaUrl": "/api/media/media-001"
  }
]
```

**Status**: Not implemented; proposed contract only.

---

## Contacts

### `GET /api/contacts`

Returns all known contacts.

**Response `200`**
```json
[
  {
    "id": "123@s.whatsapp.net",
    "name": "Alice",
    "pushName": "Ali",
    "phoneNumber": "123",
    "phoneJid": "123@s.whatsapp.net",
    "lidJid": "456@lid",
    "avatar": "/api/avatars/0123456789abcdef0123456789abcdef",
    "status": "online"
  }
]
```

**Behavior**: Populated from whatsmeow contact/history sync events and push-name events. A known phone/LID mapping adds the phone number and both aliases to the response. The frontend resolves display names in this order: saved name, usable push name, phone number; if no phone number is known, it shows `Unknown contact` instead of a JID. Null fields in placeholder rows are returned as empty values.

**Status**: Implemented (`GET`)

---

Contact `avatar` values use the same local URL contract as chat avatars and are empty when no local picture is available.

### `GET /api/avatars/{opaque-id}`

Returns a locally stored contact or group avatar. The random opaque 128-bit identifier is validated and resolved beneath the runtime `avatars` directory; the endpoint does not accept JIDs or filesystem paths. Responses include a detected raster image content type and `X-Content-Type-Options: nosniff`.

**Status**: Implemented (`GET`; local files only)

### `GET /api/contacts/:id`

Returns a single contact.

**Response `200`** — single user object.
**Response `404`**

**Status**: Not implemented; proposed contract only.

---

## Profile

### `GET /api/profile`

Returns the authenticated user's own JID and push name when available.

**Response `200`**
```json
{
  "id": "123@s.whatsapp.net",
  "pushName": "Alex"
}
```

**Status**: Implemented (`GET`)

---

## Media

### `POST /api/media/upload`

Stages one non-empty file up to 32 MiB for sending. The request is `multipart/form-data` with a `file` part. The response is `201` with a single-use `id`.

The send endpoint claims the token and uploads the staged file to WhatsApp using the corresponding media category. The sidecar removes the temporary file after the send attempt. Unclaimed tokens expire after ten minutes. After a failed send, the desktop composer retains the file selection so the user can stage it again.

---

### `GET /api/media/{messageId}?chatId={chatId}`

Retrieves a sent or received attachment from WhatsApp using the message ID and chat ID. All requests require a paired account and a loopback connection. Native requests use host `127.0.0.1:8090` without Origin or Sec-Fetch-Site. Browser requests can use host `localhost:8090` or `127.0.0.1:8090`. The server allows only HTTP origins on localhost or 127.0.0.1 at port 3000 or 1420 and returns that exact origin on both success and account errors. Success returns a binary response with an attachment filename.

Add `&preview=metadata` for a local SQLite lookup without a WhatsApp download. The JSON response contains `mime`, declared byte `size` (zero if unknown), and `thumbnail` (base64 JPEG or null). New image and video references retain embedded thumbnails up to 128 KiB. Older references and sends without thumbnails support on-demand previews. Each client limits full previews to 32 MiB and releases blob URLs when the preview closes or unmounts.

Browsers use a file input for uploads and a blob URL for individual downloads. Bulk downloads fetch files sequentially and package successful files in `attachments.zip` in browser memory. Duplicate names receive a numeric prefix. Failed items can be retried separately.

For bulk saves, Tauri prompts for a directory once and requests each selected message sequentially. The sidecar uses its usual temporary staging file and removes it after serving the request. Tauri writes a temporary file in the chosen directory and commits it without overwriting existing files, adding a numbered suffix on collision. Each result is reported separately. Retry asks for a directory again and processes only failed items.

Live messages, history sync, and outgoing sends retain the WhatsApp download reference in SQLite alongside the message. Message pages expose the filename as `attachmentName` when the reference is present. Earlier records that only stored `mediaType` appear as unavailable. View-once and disappearing media are excluded from downloads. If WhatsApp no longer has a stored file or the transfer fails, the endpoint returns `502` and the desktop client shows the error.

---

## Real-time Events (SSE)

### `POST /api/chats/{chatId}/pin`

Send `{"pinned":true}` or `{"pinned":false}` to change a whole chat's WhatsApp pin. The separate plural `/pins` route manages individual messages. Requests serialize the three-chat limit check and WhatsApp app-state write. Success returns 204, including unchanged requests. A fourth pin returns 409. Offline clients return 503 and rejected sync writes return 502. Neither failure changes local ordering.

Chat summaries include `isPinned` and `pinChangedAt`. Initial lists and incremental updates sort pins first by descending mutation time, then chat ID for ties. Unpinned chats use latest message time. Live and full-sync pin events use millisecond timestamps and publish chat invalidations. Unpin timestamps prevent stale history from restoring old pins. History supplies an initial pin value when available. Previously synced WhatsMeow settings only expose a boolean, so recovered pins share the lowest rank until a timestamped update arrives.

### `POST /api/chats/{chatId}/mute`

Persist the local mute setting for an existing chat. The JSON body is `{"muted":true}` or `{"muted":false}`. A successful update returns HTTP 204 and publishes a chat invalidation. The chat list returns the stored value as `isMuted`. An unknown chat returns HTTP 404.

### `GET /api/chats/{chatId}/notification?messageId={messageId}`

Resolve the exact incoming message identified by a live event. The JSON response contains `chatName`, `text`, and `unreadCount`. The endpoint returns HTTP 204 for muted chats, read or outgoing messages, status broadcasts, and unknown messages. The Tauri process consumes this endpoint directly and keeps its event-stream subscription while the frontend window is closed.

For direct chats, the notification title uses the same contact name resolution as the chat list, including linked phone and LID identities. A saved contact name takes precedence over a WhatsApp push name.

### `GET /api/events`

Server-Sent Events stream. Notifications identify changed data; clients refetch through the existing SQLite-backed endpoints.

**Response**: `text/event-stream`

**Named event types and JSON data**:
```
event: message
data: {"type":"message","chatId":"chat-1","messageIds":["msg-123"],"clientSendId":"client-generated-uuid"}

event: receipt
data: {"type":"receipt","chatId":"chat-1","messageIds":["msg-123"]}

event: chat
data: {"type":"chat","chatId":"chat-1"}

event: contact
data: {"type":"contact","chatId":"user-1"}

event: sync
data: {"type":"sync","progress":75,"syncType":"INITIAL_BOOTSTRAP"}

event: resync
data: {"type":"resync"}
```

**Behavior**:
- A newly stored live incoming message includes `"incoming":true` and is delivered immediately during history sync. Replayed messages do not publish another event.
- Sends a keep-alive comment every 20 seconds; disconnected clients are removed.
- History-sync progress events are sent immediately. A new connection receives the latest progress for each active sync so its progress indicator can recover after reconnecting.
- While one or more history syncs are active, other `message`, `receipt`, `chat`, `contact`, and `resync` invalidations are coalesced into a single global `resync` at most once per minute. When the final active sync completes, any pending invalidation is flushed immediately; subsequent invalidations publish normally.
- The sidebar shows sync status above the chat list. During processing, `sync` events include `metrics` with `processed`, `elapsedSeconds` and `messagesPerSecond` at five-second intervals and on chunk boundaries. History counts accumulate per sync type. The rate covers the most recent sample interval.
- Offline catch-up uses `syncType: "offline"` and `syncState` values `running`, `completed`, `disconnected` or `logged_out`. Its preview is an estimate, so the indicator shows an animated bar without a percentage. Offline catch-up takes display priority over concurrent history imports and does not delay chat invalidations. Imports use WhatsApp progress when available. The last successful completion appears for 2.5 seconds.
- The initial message invalidation emitted for a text send includes `clientSendId` when the request supplied one, allowing the sender to reconcile its optimistic row with the persisted message ID.
- EventSource reconnects automatically. On each connection/reconnection, the frontend refreshes current state through existing APIs.
- Message and receipt events identify the affected chat and message IDs; the active conversation refetches changes using its revision cursor. The sidebar batches affected IDs during an in-flight refresh. Reconnects, unscoped invalidations and resyncs refresh all summaries.
- Chat invalidations may include a chat ID. During history sync, changed data is represented by the coalesced global `resync` invalidation.
- Contact avatar updates/removals emit `contact`, prompting the contact list to refetch `/api/contacts`.
- On overflow the server replaces queued events with a `resync` carrying `syncState: "reset"`, followed by the latest active sync snapshots.
- Invalidation delivery is best-effort and not replayable. Active sync progress is sent to new connections as a current-state snapshot. The frontend refreshes the chat list when SSE connects and on relevant invalidations; it does not poll the full chat list while SSE is unavailable.

**Status**: Implemented.

---

## Search (Phase 5)

### `GET /api/search?q=keyword&type=messages&chatId=optional&limit=50`

Full-text search across messages and chats.

**Parameters**:
| Param | Values |
|-------|--------|
| `q` | search query (required) |
| `type` | `"messages"`, `"chats"`, `"media"`, `"all"` (default `"all"`) |
| `chatId` | scope to a single chat (optional) |
| `limit` | max results (default 50) |
| `offset` | pagination offset (default 0) |

**Response `200`**
```json
{
  "messages": [...],
  "chats": [...],
  "total": 142
}
```

**Behavior**:
- Backend uses SQLite FTS5.
- The current store query returns matching message records only; there is no endpoint or highlight-snippet implementation.

**Status**: Not implemented; proposed contract only.

---

## Custom Groups (Phase 5)

### `POST /api/groups`

Create a local custom chat group (not a WhatsApp group — a UI filter set).

**Request**
```json
{
  "name": "Work",
  "chatIds": ["chat-1", "chat-2"],
  "color": "#4CAF50",
  "icon": "briefcase"
}
```

**Response `201`**
```json
{
  "id": "group-1",
  "name": "Work",
  "chatIds": ["chat-1", "chat-2"]
}
```

**Status**: Not implemented; proposed contract only.

---

### `GET /api/groups`

List all custom groups.

**Response `200`**
```json
[
  { "id": "group-1", "name": "Work", "chatIds": ["chat-1"], "color": "#4CAF50" }
]
```

**Status**: Not implemented; proposed contract only.

---

### `PUT /api/groups/:id`

Update a custom group.

**Request**: Same shape as POST, all fields optional (partial update).

**Response `200`** — updated group object.

**Status**: Not implemented; proposed contract only.

---

### `DELETE /api/groups/:id`

Delete a custom group. Does not affect the actual chats.

**Response `204`**

**Status**: Not implemented; proposed contract only.

---

## Bulk Actions (Phase 5)

### `POST /api/messages/batch`

Perform an action on multiple messages at once.

**Request**
```json
{
  "messageIds": ["msg-1", "msg-2", "msg-3"],
  "action": "delete" | "star" | "export"
}
```

**Response** varies by action:
- `delete`: `204`
- `star`: `204`
- `export`: `201` with `{ "downloadUrl": "/api/export/..." }`

**Status**: Not implemented; proposed contract only.

---

## Implementation Notes

### Current registered routes

Registered routes are `GET /health`, `GET /api/chats`, `GET /api/chats/:id`, `POST /api/chats/:id/send`, `POST /api/chats/:id/forward`, `POST /api/chats/:id/read`, `POST /api/read-receipts`, `POST /api/chats/:id/reminder`, `GET /api/contacts`, `GET /api/profile`, `GET /api/auth/status`, `POST /api/auth/start`, `POST /api/auth/logout`, and `POST /api/auth/reset`. Other endpoint descriptions above are proposed contracts, not live routes.

### Error Responses

Error formats are not yet consistent. Some handlers return JSON error objects, while others use `http.Error` and method errors are plain text. The current JSON error shape has no `code` field:
```json
{
  "error": "human-readable message"
}
```

| HTTP Status | When |
|-------------|------|
| `400` | Bad request (missing/invalid params) |
| `404` | Resource not found |
| `500` | Internal server error |
| `503` | Service unavailable (not connected to WhatsApp) |

These are common statuses, not an exhaustive mapping. For example, invalid cursors return `400`, unknown routes return `404`, and unsupported methods return `405` with a plain-text body.

### Historical phase notes (current status)

#### Local SQLite metadata schema

- `chats` includes avatar identifiers/status/update time and pin/mute fields in addition to existing archive/star/activity state. Contacts also persist avatar identifiers, picture IDs, status, and update time.
- Contact/group sync backfills records without a local asset, including contacts added through history and participant updates. It first processes missing avatars for the 50 most recently active chats and their group members with four workers, then drains the remaining candidates with one worker and a one-second pause between candidates. Backfill retries transient failures and coalesces concurrent refreshes by JID so repeated syncs/events do not duplicate an in-flight lookup or download. Once stored, avatars refresh on picture-change events; existing picture IDs are sent to whatsmeow to avoid unchanged downloads. Removal clears metadata and the local file; transient lookup/download failures preserve the last stored image. Updated files are staged and atomically renamed before the database switches to the new opaque ID.
- `group_metadata` stores group description, owner/creation details, group settings, and parent/subgroup relationships in a one-to-one row linked to `chats.jid`; deleting a chat cascades to this row.
- Group metadata is populated from joined-group sync, available history-sync conversation fields, and live group-info events, and exposed as the nested `groupMetadata` field on group chats.
- Partial history/live updates preserve metadata fields omitted from the incoming payload.

1. **Phase 3** — SQLite schema, event persistence, real chat/message queries, and SSE invalidations are implemented in part. History sync batches SQLite writes. Historical coverage and group roster reconciliation remain partial.

2. **Phase 4** — Text sending, read receipts, attachment upload/on-demand download, and message reaction sync are implemented. Archive sync is implemented. Typing and star are pending.

3. **Phase 5** — FTS5 storage/query code exists, but there is no search HTTP endpoint. Desktop and browser bulk downloads use individual attachment requests. Custom groups and general bulk APIs remain pending.

## Catch-up diagnostics

The backend appends aggregate progress to `sync-progress.log` alongside the
databases and also logs to stderr. In development, follow it with
`tail -f ~/.local/share/watauri-dev/sync-progress.log`. It contains no message
text or chat IDs. Offline catch-up runs from preview to completion. History
reports each chunk separately and includes a cumulative summary when a sync
type reaches 100%. Every five seconds during processing and at completion,
`msg_per_sec` counts processed messages since the previous sample and
`avg_msg_per_sec` averages over the run or chunk. Stored counts new inserts.
Skipped includes duplicates, unsupported messages and failures. Receipts
are excluded from message counts. History updates after each batch and reports
the chunk's supplied progress, queued chunks, parse time and persistence time
(including write waits). These timings exclude download and decoding.


The same log reports group sync progress between groups at five-second intervals
and at completion. Elapsed time includes the network fetch. `unchanged` counts
exact member matches and `failed_members` counts isolated constraint failures.
`write_wait` and `max_write_wait` measure total and maximum roster batch wait
for background admission and the store writer lock. Individual waits of at
least 100 ms use `slow_lock` with `incoming_admission` or `message_store`.

Run `go test -run '^$' -bench '^BenchmarkReconnectRoster$' -benchtime=3x -count=3`
in `whatsapp-tauri/src-go` to time reapplying an unchanged 200-member group
snapshot on a temporary WAL database. This excludes WhatsApp delivery.

Set `WATAURI_LOG_SYNC_TIMING=1` in the Go backend's environment before starting it.
The logs then include offline sync preview and completion counts, message timestamps
and application handler durations, and history chunk durations split into message
parsing, persistence, and other work such as metadata writes. Compare the offline
preview and completion log timestamps to measure that part of a reconnect. The
message timing includes the store call and realtime publication. The history
timing starts after whatsmeow delivers the decoded chunk, so it excludes notification
queue time, download, and decompression. The timestamps on messages show their age,
which can include time the client was offline.

From `whatsapp-tauri/src-go`, run
`go test -run '^$' -bench '^BenchmarkHistoryMessagePersistenceOnDisk$' -benchmem`
to compare one transaction per message with the history batch writer using a
temporary SQLite database in WAL mode. This isolates persistence. It excludes
WhatsApp delivery and concurrent load and uses the history writer's unread policy.

Decoded history chunks enter a FIFO queue so whatsmeow can download the next
chunk while the backend imports the current one. Admission counts the active
chunk and allows up to four chunks and 16 MiB of serialized protobuf size.
A chunk above that budget runs alone. Serialized size estimates memory use and
the download loop can hold an additional chunk while waiting for admission.

The worker commits up to 100 history messages per transaction. Waiting current
message handlers get priority between history writes and publish on commit.
SQLite must finish the active write first, including any group metadata or
participant transaction. Offline replay through ordinary message events still
uses the current message path. The queue budget is automatic.
