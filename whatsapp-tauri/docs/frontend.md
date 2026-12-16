# Chat frontend flows

The [current chat](../src/app/components/tab-active-panel/current-chat.tsx) hosts the chat header, message list and composer. The header menu acts on the chat. The chevron inside a message bubble acts on that message.

## Mention a group member

1. In a group, type `@` at the start of a word. Search the loaded roster by name or phone number. The picker shows avatars and available phone numbers to distinguish people with similar names.
2. Click a member or use ↑ and ↓ followed by Enter or Tab. While a suggestion is active, Enter selects it. Escape closes the suggestions and keeps the draft.
3. The selected name appears in blue. Repeat to mention more people. Editing inside a selected name converts it to plain text. Select the member again to restore the mention.
4. Press Enter to send or Shift+Enter for a new line. Mentions work in text messages, replies and attachment captions that support text. Direct chats do not show the group picker.

### How the draft reaches WhatsApp

- [ComposerInput](../src/app/components/tab-active-panel/composer-input.tsx) receives the current group's contacts and the user's identity. The picker uses the local roster, so a missing participant may need to sync first.
- [Mention tracking](../src/app/components/tab-active-panel/composer-input.tsx) stores each selected member's WhatsApp identifier (JID) and character range in CodeMirror. Edits before a name shift its range. Undo restores the previous mention state. The sender never looks up a recipient by display name.
- On submit, the composer replaces selected labels with numeric tokens and collects JIDs in text order. For example, selecting Maya twice can produce `Hi @123, thanks @123` with `mentionedJids` equal to `["123@lid", "123@lid"]`. Typing a name alone adds no mention metadata.
- [CurrentChatProvider](../src/app/context/current-chat-provider.tsx) includes the IDs on the pending text bubble. [The API client](../src/app/backend.ts) sends them with text or a staged attachment and includes `replyToId` when replying. See the [backend send contract](../src-go/backend.md#post-apichatsidsend).
- [ChatMessage](../src/app/components/tab-active-panel/current-chat.tsx) resolves saved names and participant aliases when rendering the message. Clicking a resolved mention opens that person's chat.

## Select and download media

1. Open **⋮ → Select media** in the [chat header](../src/app/components/tab-active-panel/current-chat.tsx). The conversation normally has no selection toolbar.
2. Check the attachments to save. The toolbar shows the count and enables **Download** once at least one item is selected.
3. Choose **Download** and follow the desktop save prompt, or choose **Cancel** to leave selection mode. Switching chats clears the selection.
4. [MediaSelection](../src/app/components/tab-active-panel/media.tsx) shows progress and results. **Retry failed** resubmits only failed files. **Dismiss** clears the result. A download status can remain visible after selection ends.

## Message actions and navigation

Hover over a bubble or focus its action button with the keyboard. The chevron stays in the upper-right corner with a transparent background. The message remains at full contrast.

- Choose **React** or **+** for the full emoji picker. The smiley and the message menu both offer six quick reactions. Selecting the same emoji again removes your reaction.
- Choose **Reply** or double-click the empty space to the right of an incoming message or left of an outgoing one. Double-clicking message text selects a word. Cancel with the × button or Escape. If suggestions are open, dismiss those first. Switching chats clears the reply.
- **Copy** copies the message text, including formatting markers.
- **Pin** opens the duration picker for 24 hours, 7 days or 30 days. The default is 7 days. Use **Unpin** on a pinned message. The banner and the **Pinned messages** section in [chat info](../src/app/components/tab-active-panel/chat-info-panel.tsx) share the active pin state and resolve mentions from the pin’s ordered mention IDs even when the original message is outside the loaded history. Click the banner or an item in chat info to jump to the original (closing chat info on narrow overlays), or use the banner counter to cycle through pins.
- Click a quote or pinned banner to jump to and highlight its original. If needed, the frontend requests a page around the message ID. A missing original leaves the stored quote readable.

## Inline formatting

The composer styles text as you type and dims recognized delimiters. Sent messages hide those delimiters. Use `*bold*`, `_italic_`, `~strikethrough~`, single backticks for inline code or triple backticks for monospace. Start lines with `- ` or `* ` for bullets, `1. ` for numbered items or `> ` for a block quote. A block quote does not link to another message.

### Jump to latest

The down arrow jumps to the newest message. If the current window has a forward cursor, the client requests the latest page without an anchor or cursor and replaces the window before scrolling. Manual scrolling still follows the forward cursor. The existing focused, visible bottom-of-chat check controls whole-chat read marking.

## Keyboard shortcuts

Shortcuts are active in the `Chats` and `Archived` views, use `Ctrl` across desktop platforms (except CodeMirror formatting, which uses `Mod` — `Cmd` on macOS and `Ctrl` elsewhere), and ignore IME composition (`isComposing`, `keyCode === 229`, or `Process`).

| Context | Shortcut | Action |
| --- | --- | --- |
| Chat list (`Chats` / `Archived`) | `Ctrl+1` – `Ctrl+9` | Open the 1st–9th visible chat row in displayed order (respecting active search/filters; suppressed inside dialogs, menus, and hidden tabs). |
| Active chat composer or message area | `Ctrl+Down` | Jump to the latest message while preserving the composer draft (even with `@` or `:` suggestions open); suppressed in other text inputs, dialogs, menus, and while search or info panels are open. |
| Sidebar search / `Search in chat` / `New chat` | `ArrowUp` / `ArrowDown` | Move the active highlight through matching chats, message results, or contacts in visual order. |
| Sidebar search / `Search in chat` / `New chat` | `Enter` | Open the highlighted chat, message hit, or contact. |
| Composer (`ComposerInput`) | `Enter` / `Shift+Enter` | Send message (or select active `@`/`:` suggestion) / insert a newline. |
| Composer (`ComposerInput`) | `Mod+B`, `Mod+I`, `Mod+Shift+X`, `Mod+Shift+M` | Toggle `*bold*`, `_italic_`, `~strikethrough~`, or ```` ```monospace``` ```` around the selection; `Mod+Z` / `Mod+Shift+Z` undo/redo. |
| Chat list divider | `ArrowLeft` / `ArrowRight`, `Home` / `End` | Resize the sidebar width when the separator is focused. |

### `Escape` dismissal order

Each `Escape` press performs a single action based on the active layer and focused pane, then restores focus to the opener or a visible fallback:

1. **Modals & menus**: Open `<dialog>` modals (`Forward`, `Edit`/`Delete`, `Pin`, `Reaction`, `MediaPreview`), popover menus, and `ChatInfoPanel` dropdown menus.
2. **Composer pickers & suggestions**: Emoji picker (`EmojiPicker`), then `@` mention or `:` emoji shortcode suggestions.
3. **Side panels & sublayers**: Inside `ChatInfoPanel`, dropdown menus → `Groups in common` drawer → `ChatInfoPanel`; inside `Search in chat`, clears a non-empty query first, then closes on the next press.
4. **In-chat modes**: Active message selection → reply quote → media selection toolbar.
5. **`New chat` drawer**: Clears a non-empty contact query first, then closes on the next press.
6. **Sidebar search**: When focus is in the sidebar, clears the search query and message search filters together (while preserving chat-list filter chips such as `Unread` or `Groups`).
7. **Active conversation**: With no inner layer open, closes the active chat without clearing the sidebar search query.
