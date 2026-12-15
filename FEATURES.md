# Features

WhatsApp Tauri is a desktop-first, power-user WhatsApp client focused on better organization, search, bulk workflows, media handling, and privacy controls.

This file tracks user-facing product features. For implementation details, architecture phases, and developer tasks, see [DEV_ROADMAP.md](./DEV_ROADMAP.md).

See [Chat frontend flows](./whatsapp-tauri/docs/frontend.md) for composer, message menu and media selection behavior.

## Status Legend

- `done`: implemented
- `in-progress`: actively being built
- `planned`: intended but not started
- `experimental`: exploratory or uncertain
- `blocked`: waiting on another feature or technical decision

## Core Client

| Feature | Status | Notes |
| ------- | ------ | ----- |
| WhatsApp QR pairing | done | Pair account using the WhatsApp Web QR flow |
| Persistent session | done | Session survives app restart |
| Local SQLite storage | done | Stores chats and messages locally |
| Chat list | done | Loaded from local database |
| Message history view | done | Opens stored messages for a chat |
| History sync persistence | in-progress | Batched writes store conversations and parseable messages. The client shows sync progress, but history can be incomplete. |
| Contact names | in-progress | Prefer saved names, then usable push names, then phone numbers. Sync coverage varies. |
| Contact and group avatars | done | Picture IDs and images are stored locally; the API returns opaque local asset URLs and refreshes on picture events |
| Group metadata | in-progress | Names, topics and community links update live. Some metadata remains incomplete. |
| Group participants | in-progress | The client shows members and roles. Live changes update local records. History adds missing members, but snapshots do not prune absent members. |
| Communities | planned | Support WhatsApp community parent groups and related announcement/subgroup metadata |
| Community subgroups | planned | Display linked community groups and parent/subgroup relationships when available |
| Send text messages | done | Composer endpoint and whatsmeow send path |
| Group mentions | done | Search group members with `@` in messages, replies and captions |
| Message replies | done | Quote messages and jump to the original |
| Emoji | done | Pick emoji or use shortcodes in the composer. |
| Message reactions | done | Send, receive and sync reactions across devices and message history. Messages group matching emojis by count, show the earliest first on ties and highlight your reaction. Select your emoji again to remove it. |
| Inline formatting | done | Preview WhatsApp formatting in the composer |
| Message pagination | done | Cursor pagination avoids loading entire chats at once |
| Real-time updates | done | Server-Sent Events trigger chat and message refreshes. |
| Read receipts | done | Focused bottom-edge visibility marks inbound messages read locally and queues WhatsApp receipts with a `sendReceipt` privacy toggle |
| Typing indicators | planned | Risky: protocol-sensitive behavior |
| Attachments | done | Send and download supported attachments |

## Desktop Experience

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Desktop notifications | done | Native notifications for incoming messages in the desktop app. |
| Keyboard shortcuts | in-progress | Navigation shortcuts exist. Cross-view consistency still needs verification in [#37](https://github.com/Dan1718/watauri/issues/37). |
| Fast startup from local cache | done | Paired sessions can display cached chats before reconnecting. |
| Window/session restore | planned | Better desktop behavior across restarts |
| Native file picker | done | Attachment selection through Tauri |
| Better offline behavior | in-progress | Cached chats remain available and local reads queue receipts while reconnecting. |

## Organization

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Custom chat groups | planned | User-defined chat groupings |
| Saved filters | planned | Reusable filters for chats and messages |
| Per-group notification priority | planned | Desktop-side notification rules |
| Mute or badge-only modes | planned | Local notification behavior |
| Chat tags or labels | planned | Local organization layer |
| Archive chats | planned | Archive and unarchive chats locally and eventually sync protocol state |
| Pinned chats | planned | Keep important chats at the top of the chat list |
| Pinned messages | in-progress | Pin up to three messages, choose expiry and unpin from the chat. The chat info list remains open in [#48](https://github.com/Dan1718/watauri/issues/48). |
| Favourite chats | planned | Mark important chats for quick access and filtering |
| Favourite contacts | planned | Mark contacts for quick access and filtering |
| Starred messages | planned | Mark important messages and expose starred-message views |

## Search

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Full-text message search | done | Search cached messages across chats or within one chat, then jump to a result |
| Search by sender | done | Choose a contact or your own messages |
| Search by date | done | Inclusive local start and end dates |
| Search by media type | done | Images, videos, audio and documents, including items without captions |
| Search across groups/filters | planned | Search scoped to custom organization |
| Search voice transcripts | planned | Depends on voice note transcription |

## Bulk Actions

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Multi-select messages | planned | Select many messages at once |
| Multi-select media | done | Open Select media from the chat header menu |
| Bulk forward | planned | Risky: can become automation-like |
| Bulk download | done | Download selected chat attachments |
| Bulk export | planned | Risky: privacy and data-handling implications |
| Bulk archive/delete | planned | Depends on local and protocol behavior |

## Media

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Better media previews | done | Preview supported media on demand in the desktop and browser app. |
| Bulk media download | done | Track progress and retry failed downloads |
| Organized media exports | planned | Risky: export workflows need clear boundaries |
| Media retention handling | planned | Needs protocol and storage investigation |
| View-once media UX | experimental | Risky: must avoid violating expected platform behavior |

## Voice Notes

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Local voice transcription | planned | Prefer local model/runtime |
| Searchable transcripts | planned | Store transcript text for search |
| Export transcripts | planned | Include transcript in export workflow |

## Privacy Controls

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Suppress typing indicators | experimental | Risky: protocol-sensitive behavior |
| Suppress read receipts | experimental | Risky: protocol-sensitive behavior |
| Per-chat privacy rules | experimental | Risky: requires careful protocol boundaries |
| Per-group privacy rules | experimental | Risky: requires careful protocol boundaries |

## Automation

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Scheduled messages | experimental | Risky: automated sending may conflict with platform expectations |
| Retry missed scheduled sends | experimental | Risky: needs clear local-only behavior |
| Local automation rules | experimental | Risky: must avoid spam or abuse behavior |

## Multiple Accounts

| Feature | Status | Notes |
| ------- | ------ | ----- |
| Multiple WhatsApp accounts | experimental | Risky: may interact with device/account policies |
| Account switcher | experimental | Depends on multi-account architecture |
| Separate local state per account | experimental | Requires account-scoped local databases |
| Unified inbox | experimental | Depends on multi-account support |

## Risky Features

Some planned features may depend on fragile protocol behavior or conflict with WhatsApp platform expectations. These are marked with `Risky:` in the notes column.

Risky areas include:

- Message automation
- Multiple accounts
- Typing/read receipt suppression
- View-once media handling
- Large-scale export/download workflows
- Any feature that changes or hides protocol-level behavior from WhatsApp

Risky does not always mean impossible, but it means the feature needs extra review, clear boundaries, and careful implementation.

## Issue Tracking

Each feature should eventually map to a GitHub issue.

Suggested labels:

- `feature`
- `frontend`
- `backend`
- `desktop`
- `database`
- `experimental`
- `risky`
- `blocked`
- `good first issue`
- `docs`

Suggested issue title format:

```text
Feature: Send text messages
Feature: Add custom chat groups
Feature: Implement full-text search
Feature: Store group participants
Feature: Bulk download media from a chat
```

Suggested issue body:

```md
## Feature

Short description of the feature.

## User Value

Why this matters.

## Scope

- [ ] Frontend
- [ ] Backend
- [ ] Database
- [ ] Tests
- [ ] Documentation

## Acceptance Criteria

- [ ] User can ...
- [ ] State persists after restart
- [ ] Errors are handled clearly

## Risk

Risky: yes/no

Notes:
```
