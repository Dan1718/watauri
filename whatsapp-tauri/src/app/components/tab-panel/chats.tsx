import { memo, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { ArchiveBoxIcon, ArrowsClockwiseIcon, ArrowUUpLeftIcon, CheckCircleIcon, ChecksIcon, CheckSquareIcon, DotsThreeVerticalIcon, LockIcon, MagnifyingGlassIcon, NotePencilIcon, PushPinIcon, PushPinSlashIcon, SignOutIcon, StarIcon, UsersThreeIcon, XIcon } from "@phosphor-icons/react";
import { setUnreadReminder } from "@/app/backend";
import { useCurrentChat } from "@/app/context/current-chat-provider";
import { Chat, Filters, useChats, useContacts, useProfile, useRealtime } from "@/app/context/providers";
import { formatTime, getDisplayNameFromJid, hasOpenModalOrMenu, hasOpenOverlay, isCtrlOnly, isImeEvent, isOverlayTarget, isPlainKey, openPopover, resolveContactDisplayName, resolveGroupMention, resolveMentions, resolveMessageIdentity, restoreFocus, useAsyncAction } from "@/app/utils";
import { useMessageSearch } from "../message-search";
import { splitMessageContent, type MessageContentPart } from "../tab-active-panel/message-text";
import { MessageStatusIcon, Profile } from "../ui";

const unreadCountFormatter = new Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 1 });
const CHAT_PAGE_SIZE = 50;
const HEADER_MENU_ITEMS = [
  { label: "New group", Icon: UsersThreeIcon }, { label: "Starred messages", Icon: StarIcon }, { label: "Select chats", Icon: CheckSquareIcon },
  { label: "Mark all as read", Icon: ChecksIcon, dividerAfter: true }, { label: "App lock", Icon: LockIcon }, { label: "Log out", Icon: SignOutIcon, dangerous: true },
];
const duration = (s: number) => (s >= 60 ? `${Math.floor(s / 60)}m ${s % 60}s` : `${s}s`);

export function SyncIndicator() {
  const { historySync: sync } = useRealtime();
  if (!sync) return null;
  const done = sync.syncState === "completed", offline = sync.syncType === "offline";
  const label = done ? "Sync complete" : offline ? "Syncing messages" : "Syncing history", percent = offline || !sync.progress ? undefined : sync.progress;
  const metrics = sync.metrics && (sync.metrics.processed > 0 || sync.metrics.elapsedSeconds > 0) ? sync.metrics : undefined;
  return (
    <div className="mx-2 shrink-0 rounded-xl bg-accent/[0.08] px-3 py-2.5 text-white">
      <div className="flex items-center gap-2 text-sm font-medium" role="status">
        {done ? <CheckCircleIcon aria-hidden weight="fill" className="size-4 text-accent" /> : <ArrowsClockwiseIcon aria-hidden className="size-4 text-accent motion-safe:animate-spin" />}
        {label}{!done && percent !== undefined && <span className="ml-auto tabular-nums">{percent}%</span>}
      </div>
      {metrics && (
        <div className="mt-1 flex flex-wrap gap-x-2 text-xs tabular-nums text-white/70">
          <span>{metrics.processed.toLocaleString()} processed</span>
          {!done && metrics.elapsedSeconds > 0 && metrics.messagesPerSecond > 0 && <span>· {metrics.messagesPerSecond.toFixed(1)} msg/s</span>}
          <span>· {duration(metrics.elapsedSeconds)}</span>
        </div>
      )}
      {!done && (
        <div role="progressbar" aria-label={label} aria-valuenow={percent} className="mt-2 h-1 overflow-hidden rounded-full bg-white/10">
          <div className={`h-full rounded-full bg-accent ${percent === undefined ? "sync-indeterminate w-1/3" : "motion-safe:transition-[width]"}`} style={percent === undefined ? undefined : { width: `${percent}%` }} />
        </div>
      )}
    </div>
  );
}

const ChatRow = memo(function ChatRow({ chat, name, avatar, senderName, previewMessage, isCurrent, isHighlighted, shortcut, blueTickEnabled, setChatPinned, setChatArchived, loadCurrentChat }: {
  chat: Chat; name: string; avatar?: string; senderName?: string; previewMessage: MessageContentPart[]; isCurrent: boolean; isHighlighted: boolean; shortcut?: string;
  blueTickEnabled: boolean; setChatPinned: ReturnType<typeof useChats>["setChatPinned"]; setChatArchived: ReturnType<typeof useChats>["setChatArchived"];
  loadCurrentChat: (chat: { chatId: string; page: number; unreadCount: number }) => void;
}) {
  const menu = useRef<HTMLDivElement>(null), rowRef = useRef<HTMLButtonElement>(null);
  const pin = useAsyncAction("Could not update chat pin.", true), archive = useAsyncAction("Could not sync archive. Check your WhatsApp connection."), reminder = useAsyncAction("Could not save reminder.");
  const reminderLabel = chat.unreadReminder ? "Clear unread reminder" : "Mark as unread";
  useEffect(() => { if (isHighlighted) rowRef.current?.scrollIntoView?.({ block: "nearest" }); }, [isHighlighted]);

  const lastMessage = chat.messages.at(-1), mutedStyle = !lastMessage || chat.read || lastMessage.isSentFromUser;
  const previewContent = previewMessage.map((part, i) =>
    part.type === "mention" ? <span key={i} className="text-[#53bdeb]">@{part.target.name ?? part.fallbackText.slice(1)}</span>
    : part.type === "groupMention" ? <span key={i} className="text-[#53bdeb]">{part.text}</span>
    : part.type === "everyoneMention" ? <span key={i} className="text-[#53bdeb]">{part.text}</span>
    : part.text
  );
  const metaMessage = !lastMessage ? "No messages yet" : lastMessage.isSentFromUser ? <>You: {previewContent}</> : chat.group ? <>{senderName}: {previewContent}</> : previewContent;
  const menuActions = [
    { busy: pin.busy, Icon: chat.pinned ? PushPinSlashIcon : PushPinIcon, label: chat.pinned ? "Unpin chat" : "Pin chat", run: () => pin.run(() => setChatPinned(chat.id, !chat.pinned)) },
    { busy: archive.busy, Icon: chat.archived ? ArrowUUpLeftIcon : ArchiveBoxIcon, label: chat.archived ? "Unarchive chat" : "Archive chat", run: () => archive.run(() => setChatArchived(chat.id, !chat.archived)) },
  ];

  return (
    <div className="group relative" onContextMenu={(e) => { e.preventDefault(); openPopover(menu.current, { x: e.clientX, y: e.clientY }, { margin: 0 }); }}>
      <div ref={menu} popover="auto" role="menu" className="fixed inset-auto m-0 rounded-xl border border-white/10 bg-background p-1 text-white shadow-xl">
        {menuActions.map(({ busy, Icon, label, run }) => <button key={label} type="button" role="menuitem" disabled={busy} className="flex items-center gap-3 rounded-lg px-4 py-2 text-sm hover:bg-selected focus-visible:bg-selected" onClick={() => { menu.current?.hidePopover(); void run(); }}><Icon aria-hidden size={18} />{label}</button>)}
      </div>
      <button ref={rowRef} type="button" aria-keyshortcuts={shortcut} data-highlighted={isHighlighted || undefined} onClick={() => loadCurrentChat({ chatId: chat.id, page: 0, unreadCount: chat.unreadCount })} className={`flex h-[72px] w-full cursor-pointer items-center gap-3 rounded-xl px-3 text-left outline-none ${isCurrent ? "bg-selected hover:bg-selected" : "hover:bg-white/5"} ${isHighlighted ? "shadow-[inset_0_0_0_2px_#21c063]" : ""}`}>
        <Profile size="12" url={chat.group ? chat.groupAvatar : avatar} isGroup={chat.group} />
        <div className="flex min-w-0 flex-1 flex-col justify-center">
          <p className="mb-0.5 w-full truncate text-left text-base leading-6 text-white">{name}</p>
          <div className="flex w-full items-center gap-1">
            {lastMessage && <MessageStatusIcon isSentFromUser={lastMessage.isSentFromUser} read={lastMessage.read} delivered={lastMessage.delivered} sent={lastMessage.sent} pending={lastMessage.pending} blueTickEnabled={blueTickEnabled} />}
            <p className={`overflow-hidden truncate text-ellipsis whitespace-nowrap text-sm leading-5 ${mutedStyle ? "text-secondary" : "font-semibold text-white"}`}>{metaMessage}</p>
          </div>
        </div>
        <div className="flex h-[46px] min-w-7 shrink-0 flex-col items-end">
          <p className={`text-xs leading-5 ${mutedStyle ? "text-secondary" : "font-semibold text-accent"}`}>{chat.pinned && <PushPinIcon aria-label="Pinned chat" className="mr-1 inline text-secondary" size={15} weight="fill" />}{lastMessage ? formatTime(lastMessage.timestamp) : ""}</p>
          {chat.unreadCount > 0 && <span aria-label={`${chat.unreadCount} unread ${chat.unreadCount === 1 ? "message" : "messages"}`} className={`mt-1 grid h-5 min-w-5 place-items-center rounded-full bg-accent text-xs font-semibold leading-4 text-[#081c15] ${chat.unreadCount < 10 ? "px-0" : "px-1.5"}`}>{unreadCountFormatter.format(chat.unreadCount).toLowerCase()}</span>}
        </div>
      </button>
      <button type="button" title={reminderLabel} aria-label={`${reminderLabel} for ${name}`} aria-pressed={Boolean(chat.unreadReminder)}
        className={`absolute bottom-2 grid size-6 place-items-center rounded-full bg-background hover:bg-selected focus:opacity-100 group-hover:opacity-100 ${chat.unreadReminder ? "text-accent" : "pointer-events-none text-secondary opacity-0 group-hover:pointer-events-auto focus:pointer-events-auto"} ${chat.unreadCount ? "right-[52px]" : "right-3"}`}
        onClick={() => void reminder.run(() => setUnreadReminder(chat.id, !chat.unreadReminder))}><span aria-hidden className={`size-3 rounded-full border-2 border-current ${chat.unreadReminder ? "bg-current" : ""}`} /></button>
      {[pin.error, archive.error, reminder.error].filter(Boolean).map((err) => <p key={err} role="alert" className="text-sm text-red-300">{err}</p>)}
    </div>
  );
});

function Chats({ selectedTab, onNewChat, newChatButtonRef }: { selectedTab: string; onNewChat: () => void; newChatButtonRef?: RefObject<HTMLButtonElement | null> }) {
  const { filter, search, setChatPinned, setChatArchived, updateFilter, updateSearch, chats: { complete, filtered, isLoading, error } } = useChats();
  const { getContact } = useContacts(), { loadCurrentChat, chatId } = useCurrentChat(), { profile: { blueTickEnabled } } = useProfile();
  const menuRef = useRef<HTMLDivElement>(null), searchInputRef = useRef<HTMLInputElement>(null);
  const [searchIndex, setSearchIndex] = useState(0), [pagination, setPagination] = useState({ search: "", count: CHAT_PAGE_SIZE });

  const sidebarChats = useMemo(() => filtered.filter((c) => c.archived === (selectedTab === "archived")), [filtered, selectedTab]);
  const getChatName = useMemo(() => (chat: Chat) => {
    const contactId = typeof chat.contactId === "string" ? chat.contactId : undefined, contact = contactId ? getContact(contactId) : undefined;
    return contactId ? resolveContactDisplayName({ name: contact?.name, pushName: contact?.pushName, phoneNumber: contact?.phone, jid: contactId }) : chat.groupName ?? getDisplayNameFromJid(chat.id);
  }, [getContact]);
  const matchingChats = useMemo(() => { const q = search.toLowerCase(); return q ? sidebarChats.filter((c) => getChatName(c).toLowerCase().includes(q)) : sidebarChats; }, [getChatName, search, sidebarChats]);
  const searchActive = Boolean(search);
  const { controls, filtered: messageOnly, filtersOpen, hasResults, hitCount, openHit, resetFilters, renderResults } = useMessageSearch(search);
  const displayedChats = useMemo(() => (messageOnly ? [] : matchingChats), [matchingChats, messageOnly]);
  const chatCount = isLoading || error ? 0 : displayedChats.length;
  const effectiveHitCount = hasResults ? hitCount : 0;
  const totalSearchItems = (searchActive || hasResults) ? chatCount + effectiveHitCount : 0;
  const highlightedIndex = totalSearchItems > 0 ? Math.min(searchIndex, totalSearchItems - 1) : -1;
  const highlightedChatIndex = highlightedIndex >= 0 && highlightedIndex < chatCount ? highlightedIndex : -1;
  const highlightedHitIndex = highlightedIndex >= chatCount ? highlightedIndex - chatCount : -1;
  const results = renderResults(highlightedHitIndex);
  const visibleCount = Math.max(pagination.search === search ? pagination.count : CHAT_PAGE_SIZE, highlightedChatIndex + 1);

  useEffect(() => {
    if (selectedTab !== "chats" && selectedTab !== "archived") return;
    const onKey = (event: KeyboardEvent) => {
      if (event.defaultPrevented || isImeEvent(event) || hasOpenOverlay() || isOverlayTarget(event.target)) return;
      if (!isCtrlOnly(event) || !/^[1-9]$/.test(event.key)) return;
      const chat = displayedChats[Number(event.key) - 1];
      if (!chat || isLoading || error) return;
      event.preventDefault();
      if (!event.repeat) { loadCurrentChat({ chatId: chat.id, page: 0, unreadCount: chat.unreadCount }); document.getElementById("active-chat-panel")?.focus(); }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [displayedChats, error, isLoading, loadCurrentChat, selectedTab]);

  const changeSearch = (value: string) => { updateSearch(value); setSearchIndex(0); };

  return (
    <section tabIndex={-1} className="relative flex h-full w-full flex-col gap-2 px-2 pt-2.5 outline-none"
      onKeyDown={(e) => {
        if (selectedTab !== "chats" && selectedTab !== "archived") return;
        if (e.key !== "Escape" || e.defaultPrevented || isImeEvent(e.nativeEvent) || !isPlainKey(e.nativeEvent) || hasOpenModalOrMenu() || isOverlayTarget(e.target)) return;
        if (search || messageOnly || filtersOpen) {
          e.preventDefault(); e.stopPropagation();
          updateSearch(""); setSearchIndex(0); resetFilters();
          restoreFocus(chatId ? document.getElementById("active-chat-panel") : searchInputRef.current);
        }
      }}>
      <section className="flex items-center justify-between px-3">
        <p className="text-2xl font-bold capitalize tracking-tight text-white">{selectedTab === "chats" ? "WhatsApp" : selectedTab}</p>
        <section className="flex items-center gap-2">
          <button ref={newChatButtonRef} type="button" aria-label="New chat" onClick={onNewChat} className="flex cursor-pointer items-center justify-center rounded-full p-2 hover:bg-[#343535]"><NotePencilIcon aria-hidden="true" className="size-6 text-white" /></button>
          <div className="relative">
            <button type="button" aria-haspopup="menu" aria-label="Open chat menu" className="grid size-10 place-items-center rounded-full text-white hover:bg-selected" onClick={(e) => openPopover(menuRef.current, e.currentTarget, { toggle: true })}><DotsThreeVerticalIcon className="size-6" weight="bold" /></button>
            <div ref={menuRef} popover="auto" role="menu" className="fixed inset-auto m-0 max-h-[calc(100dvh-72px)] overflow-y-auto rounded-xl bg-[#292b2b] p-1.5 text-white shadow-xl">
              {HEADER_MENU_ITEMS.map(({ label, Icon, dangerous, dividerAfter }) => (
                <div key={label}>
                  <button type="button" role="menuitem" className={`flex w-full items-center gap-3 whitespace-nowrap rounded-lg px-3 py-2.5 text-left text-sm hover:bg-white/10 focus-visible:bg-white/10 ${dangerous ? "text-[#ff859b]" : ""}`}><Icon aria-hidden="true" className="size-5 shrink-0" /><span>{label}</span></button>
                  {dividerAfter && <div className="mx-3 mb-2 mt-1 h-px bg-white/10" />}
                </div>
              ))}
            </div>
          </div>
        </section>
      </section>
      <section className="@container flex w-full flex-col gap-1 px-2">
        <div className="relative">
          <MagnifyingGlassIcon aria-hidden="true" className="pointer-events-none absolute left-4 top-1/2 z-10 size-5 -translate-y-1/2 text-secondary" />
          <input ref={searchInputRef} aria-label="Search or start a new chat" className="h-10 w-full rounded-full border-2 border-transparent bg-selected pl-12 pr-10 text-[15px] text-white caret-accent outline-none placeholder-white/60 hover:border-gray-600 focus:border-accent focus:bg-panel"
            placeholder="Search or start a new chat" value={search} onChange={(e) => changeSearch(e.target.value)}
            onKeyDown={(e) => {
              if (isImeEvent(e.nativeEvent) || !isPlainKey(e.nativeEvent) || highlightedIndex < 0) return;
              if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); setSearchIndex(Math.max(0, Math.min(highlightedIndex + (e.key === "ArrowDown" ? 1 : -1), totalSearchItems - 1))); }
              else if (e.key === "Enter") {
                e.preventDefault(); if (e.repeat) return;
                if (highlightedChatIndex >= 0) { const chat = displayedChats[highlightedChatIndex]; loadCurrentChat({ chatId: chat.id, page: 0, unreadCount: chat.unreadCount }); document.getElementById("active-chat-panel")?.focus(); }
                else if (highlightedHitIndex >= 0) openHit(highlightedHitIndex);
              }
            }} />
          {search && <button aria-label="Clear search" type="button" onClick={() => changeSearch("")} className="absolute right-2 top-1/2 flex -translate-y-1/2 cursor-pointer rounded-full p-1 text-white/80"><XIcon className="size-4" weight="bold" /></button>}
        </div>
        <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-white @max-[320px]:gap-1">
          {Object.values(Filters).map((f) => <button key={f} type="button" onClick={() => updateFilter(f)} className={`cursor-pointer rounded-full border px-3 py-1 text-sm font-medium capitalize @max-[320px]:px-2 @max-[320px]:text-[13px] ${f === filter ? "border-transparent bg-[#103529] text-[#d9fdd3] hover:bg-[#15603e]" : "border-white/10 text-secondary hover:bg-white/10"}`}>{f}</button>)}
        </div>
        {controls}
      </section>
      <SyncIndicator />
      <section className="flex min-h-0 w-full flex-1 flex-col overflow-hidden">
        {!messageOnly && (!results || matchingChats.length > 0) && (
          <div className={results ? "flex max-h-[40%] min-h-0 flex-col" : "h-full"}>
            {results && <h3 className="px-3 py-2 text-sm font-medium text-accent">Chats</h3>}
            {isLoading ? <div className="flex h-full w-full items-center justify-center text-white/50">Loading...</div>
              : error ? <div className="flex h-full w-full items-center justify-center px-4 text-center text-sm text-red-300">{error}</div>
              : !matchingChats.length ? <div className="flex h-full items-center justify-center px-4 text-center text-xl text-white">No chats, contacts or messages found</div>
              : <div className="h-full w-full overflow-y-auto" onScroll={(e) => { const { clientHeight, scrollHeight, scrollTop } = e.currentTarget; if (scrollTop + clientHeight >= scrollHeight - 200) setPagination((cur) => ({ search, count: Math.min(Math.max(cur.search === search ? cur.count : CHAT_PAGE_SIZE, visibleCount) + CHAT_PAGE_SIZE, matchingChats.length) })); }}>
                  {matchingChats.slice(0, visibleCount).map((chat, index) => {
                    const contactId = typeof chat.contactId === "string" ? chat.contactId : undefined, participants = chat.participants ?? [], lastMessage = chat.messages.at(-1);
                    const senderName = lastMessage?.isSentFromUser ? "You" : lastMessage && chat.group ? resolveMessageIdentity(lastMessage.contactId, participants, getContact)?.name ?? "Unknown contact" : undefined;
                    const previewMessage = lastMessage ? splitMessageContent(lastMessage.message, resolveMentions(lastMessage.mentionedJids, participants, getContact), (id) => resolveMessageIdentity(id, participants, getContact, true), lastMessage.message, { groupMentions: lastMessage.groupMentions, mentionsEveryone: lastMessage.mentionsEveryone, resolveGroupMention: (groupJid) => resolveGroupMention(groupJid, complete) }) : [];
                    return <ChatRow key={chat.id} chat={chat} name={getChatName(chat)} avatar={contactId ? (getContact(contactId)?.contactAvatar || chat.groupAvatar) : undefined} senderName={senderName} previewMessage={previewMessage} isCurrent={chat.id === chatId} isHighlighted={index === highlightedChatIndex} shortcut={index < 9 ? `Control+${index + 1}` : undefined} blueTickEnabled={blueTickEnabled} setChatPinned={setChatPinned} setChatArchived={setChatArchived} loadCurrentChat={loadCurrentChat} />;
                  })}
                </div>}
          </div>
        )}
        {results}
      </section>
    </section>
  );
}

export default memo(Chats);
