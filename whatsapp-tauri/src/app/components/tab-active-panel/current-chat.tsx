import dynamic from "next/dynamic";
import { FormEvent, memo, type ReactNode, type RefObject, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ArrowDownIcon, CalendarBlankIcon, CameraIcon, CaretDownIcon, ChartBarHorizontalIcon, ClockCounterClockwiseIcon, DotsThreeVerticalIcon, ImagesIcon, InfoIcon, MagnifyingGlassIcon, MicrophoneIcon, PaperclipIcon, PaperPlaneRightIcon, PauseIcon, PlayIcon, PlusCircleIcon, PlusIcon, RecordIcon, TrashIcon, UserIcon, VideoCameraIcon, XIcon } from "@phosphor-icons/react";
import { isTauri } from "@tauri-apps/api/core";
import { open } from "@tauri-apps/plugin-dialog";
import { readFile, stat } from "@tauri-apps/plugin-fs";
import dayjs from "dayjs";
import { Virtuoso, type VirtuosoHandle } from "react-virtuoso";
import { sendBackendAttachment } from "@/app/backend";
import { isUnreadInbound, useCurrentChat, useViewportReadMarking, useViewportScrollerRef } from "@/app/context/current-chat-provider";
import { type CurrentChatData } from "@/app/context/current-chat-provider";
import { type Chat, ChatsContext, type Contact, type Message, TabContext, useChats, useContacts, useProfile } from "@/app/context/providers";
import { findDirectChat, findParticipant, hasOpenModalOrMenu, hasOpenOverlay, isCtrlOnly, isImeEvent, isOverlayTarget, isPlainKey, isTextEntryTarget, normalizeJid, openPopover, resolveContactDisplayName, resolveGroupMention, resolveMentions, resolveMessageIdentity, restoreFocus } from "@/app/utils";
import { Profile } from "../ui";
import ComposerInput, { serializeMentions, type Mention } from "./composer-input";
import { MediaSelection } from "./media";
import { MessageActions, MessageRow, QuotePreview, useActions } from "./message-actions";

const ChatSearch = dynamic(() => import("../message-search").then((m) => m.ChatSearch), { ssr: false });
const ChatInfoPanel = dynamic(() => import("./chat-info-panel"), { ssr: false });

const INITIAL_ITEM_INDEX = 1_000_000;
const EMPTY_CHATS: Chat[] = [];
const messageDay = (ts: Message["timestamp"]) => (typeof ts === "number" ? dayjs.unix(ts) : dayjs(ts));
const isSameDay = (a: Message["timestamp"], b: Message["timestamp"]) => messageDay(a).format("YYYY-MM-DD") === messageDay(b).format("YYYY-MM-DD");

export function isJumpToLatestShortcut(event: KeyboardEvent) {
  if (event.defaultPrevented || isImeEvent(event) || event.repeat || !isCtrlOnly(event) || event.key !== "ArrowDown") return false;
  if (hasOpenOverlay() || isOverlayTarget(event.target) || isTextEntryTarget(event.target)) return false;
  if (document.querySelector('aside[aria-label="Search in chat"], aside[aria-label="Contact info"], aside[aria-label="Group info"]')) return false;
  return true;
}

export function ContactHeader({ infoOpen, onToggleInfo, onSelectMedia, onSearch, searching, searchBtnRef, infoBtnRef }: { onSearch?: () => void; searching?: boolean; onSelectMedia?: () => void; infoOpen: boolean; onToggleInfo: () => void; searchBtnRef?: RefObject<HTMLButtonElement | null>; infoBtnRef?: RefObject<HTMLButtonElement | null> }) {
  const menu = useRef<HTMLDivElement>(null), { contact, group } = useCurrentChat();
  const members = group ? Object.entries(group.contacts).map(([jid, m]) => m?.displayName ?? resolveContactDisplayName({ jid })).join(", ") : "";
  return (
    <div className="z-50 flex w-full shrink-0 items-center justify-between gap-4 bg-panel px-4 py-2.5">
      <div className="flex min-w-0 items-center gap-4">
        <Profile size="10" url={group ? group.avatar : contact?.contactAvatar} isGroup={Boolean(group)} />
        <div className="min-w-0"><p className="truncate text-base font-medium text-white">{group ? group.name : contact?.displayName}</p>{members && <p className="truncate text-[13px] text-secondary">{members}</p>}</div>
      </div>
      <section className="flex shrink-0 items-center justify-end gap-2">
        <button type="button" aria-label="Video call" className="flex cursor-pointer items-center gap-1 rounded-full p-2 text-white hover:bg-[#343535]"><VideoCameraIcon className="size-5" weight="bold" /><CaretDownIcon className="size-5" weight="bold" /></button>
        {onSearch && <button ref={searchBtnRef} type="button" aria-label="Search in chat" aria-expanded={searching} onClick={onSearch} className="rounded-full p-2 text-white hover:bg-white/10 aria-expanded:text-accent"><MagnifyingGlassIcon className="size-5" weight="bold" /></button>}
        <button ref={infoBtnRef} type="button" onClick={onToggleInfo} aria-pressed={infoOpen} aria-label={`${infoOpen ? "Close" : "Open"} ${group ? "group" : "contact"} info`}
          className={`flex cursor-pointer rounded-full p-2 transition-colors focus-visible:outline-2 focus-visible:outline-emerald-400 ${infoOpen ? "text-emerald-400" : "text-white hover:text-white/70"}`}><InfoIcon className="size-5" weight="bold" /></button>
        {onSelectMedia && <>
          <button type="button" aria-label="Chat options" aria-haspopup="menu" className="rounded-full p-2 text-white hover:bg-white/10" onClick={(e) => openPopover(menu.current, e.currentTarget, { toggle: true })}><DotsThreeVerticalIcon size={22} weight="bold" /></button>
          <div ref={menu} popover="auto" role="menu" className="fixed inset-auto m-0 rounded-xl bg-[#292b2b] p-1.5 text-sm text-white shadow-xl">
            <button type="button" role="menuitem" className="flex w-44 items-center gap-3 rounded-lg px-3 py-2.5 hover:bg-white/10 focus-visible:bg-white/10" onClick={() => { menu.current?.hidePopover(); onSelectMedia(); }}><ImagesIcon size={20} />Select media</button>
          </div>
        </>}
      </section>
    </div>
  );
}
function DatePill({ timestamp, floating = false }: { timestamp: Message["timestamp"]; floating?: boolean }) {
  const date = messageDay(timestamp), days = dayjs().startOf("day").diff(date.startOf("day"), "day");
  const label = days === 0 ? "Today" : days === 1 ? "Yesterday" : days > 1 && days < 7 ? date.format("dddd") : date.format("ddd, MMM D");
  return <div className={floating ? undefined : "flex w-full justify-center px-4 py-3"}><p className="rounded-lg bg-raised px-3 py-1.5 text-xs font-medium text-secondary shadow-sm">{label}</p></div>;
}

export const MessageList = memo(function MessageList({ blueTickEnabled = true, scrollToBottomRequest = 0, onOpenMention = () => {} }: { blueTickEnabled?: boolean; scrollToBottomRequest?: number; onOpenMention?: (jid: string) => void }) {
  const { getContact } = useContacts();
  const chatsContext = useContext(ChatsContext);
  const completeChats = chatsContext?.chats.complete ?? EMPTY_CHATS;
  const { chatId: activeChatId, messages, group, isLoading, error, hasMoreMessages, hasNewerMessages, loadNewerMessages, loadOlderMessages, loadLatestMessages, unreadCount, unreadAnchorMessageId, markVisibleMessagesRead } = useCurrentChat();
  const chatId = activeChatId!, contacts = group?.contacts, isGroup = Boolean(group);
  const mentionIdentities = useMemo(() => Object.values(contacts ?? {}).filter((c) => c !== undefined), [contacts]);
  const resolveLegacyMention = useCallback((id: string) => resolveMessageIdentity(id, mentionIdentities, getContact, true), [mentionIdentities, getContact]);
  const resolveGroup = useCallback((groupJid: string) => resolveGroupMention(groupJid, completeChats), [completeChats]);
  const openingUnread = useRef(unreadCount).current;
  const [openingPositioned, setOpeningPositioned] = useState(false), [jumpingToLatest, setJumpingToLatest] = useState(false);
  const [isAtBottom, setIsAtBottom] = useState(true), [isScrolling, setIsScrolling] = useState(false);
  const [visibleTimestamp, setVisibleTimestamp] = useState<Message["timestamp"] | null>(null);
  const [followingLatest, setFollowingLatest] = useState(openingUnread === 0), [dividerId, setDividerId] = useState<string | null>(null);
  const scrollerRef = useRef<HTMLElement | null>(null), virtuosoRef = useRef<VirtuosoHandle>(null);
  const previousMessages = useRef(messages), committedFirstItemIndex = useRef(INITIAL_ITEM_INDEX), lastJump = useRef<{ id: string }>(undefined);

  const setScroller = useViewportReadMarking(chatId, markVisibleMessagesRead, !isLoading && (openingUnread === 0 || openingPositioned));
  const handleScrollerRef = useViewportScrollerRef(setScroller, scrollerRef);
  const messageIndexes = useMemo(() => new Map(messages.map((m, i) => [m.id, i])), [messages]);
  const target = useActions()?.target, targetIndex = target && messageIndexes.get(target.id);
  const markerId = dividerId ?? unreadAnchorMessageId ?? messages.find(isUnreadInbound)?.id;
  const unreadMarkerIndex = markerId ? messageIndexes.get(markerId) ?? -1 : -1;
  const oldestUnreadIndex = unreadAnchorMessageId ? messageIndexes.get(unreadAnchorMessageId) ?? unreadMarkerIndex : unreadMarkerIndex;

  let firstItemIndex = committedFirstItemIndex.current;
  if (previousMessages.current !== messages && previousMessages.current[0]) {
    const shift = messages.findIndex((m) => m.id === previousMessages.current[0].id);
    if (shift > 0) firstItemIndex -= shift;
  }

  useEffect(() => { if (!isLoading && !dividerId && markerId) setDividerId(markerId); }, [dividerId, isLoading, markerId]);
  useLayoutEffect(() => { previousMessages.current = messages; committedFirstItemIndex.current = firstItemIndex; }, [firstItemIndex, messages]);
  useLayoutEffect(() => { if (scrollToBottomRequest) virtuosoRef.current?.scrollToIndex({ index: "LAST", align: "end", behavior: "smooth" }); }, [scrollToBottomRequest]);
  useLayoutEffect(() => {
    if (!target || lastJump.current === target || targetIndex === undefined) return;
    setFollowingLatest(false); virtuosoRef.current?.scrollToIndex({ index: targetIndex, align: "center" });
    const scroller = scrollerRef.current; if (!scroller) return;
    const highlight = () => {
      const item = scroller.querySelector<HTMLElement>(`[data-message-row="${CSS.escape(target.id)}"]`); if (!item) return;
      lastJump.current = target; observer.disconnect();
      item.animate([{ backgroundColor: "rgba(255,255,255,.16)" }, { backgroundColor: "transparent" }], { duration: 1500, easing: "ease-out" });
    };
    const observer = new MutationObserver(highlight); observer.observe(scroller, { childList: true, subtree: true }); highlight();
    return () => observer.disconnect();
  }, [target, targetIndex]);
  useLayoutEffect(() => {
    if (!jumpingToLatest || isLoading) return;
    if (error || !messages.length) return setJumpingToLatest(false);
    if (hasNewerMessages) return;
    const frame = requestAnimationFrame(() => { virtuosoRef.current?.scrollToIndex({ index: "LAST", align: "end", behavior: "auto" }); setJumpingToLatest(false); });
    return () => cancelAnimationFrame(frame);
  }, [jumpingToLatest, isLoading, error, hasNewerMessages, messages.length]);
  const selectedTab = useContext(TabContext)?.selectedTab, isChatTabActive = !selectedTab || selectedTab === "chats" || selectedTab === "archived";
  const jumpToLatest = useCallback(() => {
    if (jumpingToLatest || isLoading || (!messages.length && !hasNewerMessages)) return;
    setJumpingToLatest(true); if (hasNewerMessages) void loadLatestMessages();
  }, [hasNewerMessages, isLoading, jumpingToLatest, loadLatestMessages, messages.length]);
  useEffect(() => {
    if (!isChatTabActive) return;
    const onKey = (e: KeyboardEvent) => { if (isJumpToLatestShortcut(e)) { e.preventDefault(); jumpToLatest(); } };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [isChatTabActive, jumpToLatest]);
  useLayoutEffect(() => {
    if (openingPositioned || openingUnread === 0 || !messages.length || isLoading) return;
    if (oldestUnreadIndex >= 0) virtuosoRef.current?.scrollToIndex({ index: oldestUnreadIndex, align: "center" });
    let frame = 0;
    const settle = () => {
      const scroller = scrollerRef.current, marker = oldestUnreadIndex === unreadMarkerIndex ? scroller?.querySelector<HTMLElement>("[data-unread-marker='true']") : null;
      if (oldestUnreadIndex >= 0 && oldestUnreadIndex === unreadMarkerIndex && !marker) { frame = requestAnimationFrame(settle); return; }
      if (scroller && marker) { const vp = scroller.getBoundingClientRect(), rect = marker.getBoundingClientRect(); scroller.scrollTop += rect.top + rect.height / 2 - (vp.top + scroller.clientHeight / 2); }
      frame = requestAnimationFrame(() => setOpeningPositioned(true));
    };
    frame = requestAnimationFrame(settle);
    return () => cancelAnimationFrame(frame);
  }, [isLoading, messages.length, oldestUnreadIndex, openingPositioned, openingUnread, unreadMarkerIndex]);
  useEffect(() => {
    if (!isAtBottom || isLoading || (openingUnread > 0 && !openingPositioned)) return;
    const frame = requestAnimationFrame(() => {
      const s = scrollerRef.current;
      if (!s || !s.clientHeight || s.scrollHeight - s.scrollTop - s.clientHeight > 4 || !s.querySelector(`[data-index="${messages.length - 1}"]`)) return;
      if (hasNewerMessages) { setFollowingLatest(false); void loadNewerMessages?.(); } else setFollowingLatest(true);
    });
    return () => cancelAnimationFrame(frame);
  }, [hasNewerMessages, isAtBottom, isLoading, loadNewerMessages, messages.length, openingPositioned, openingUnread]);

  return (
    <div className="relative min-h-0 w-full flex-1">
      {error && <div className="absolute inset-x-0 top-2 z-30 text-center text-sm text-red-300">{error}</div>}
      {isLoading && !messages.length && <div className="absolute inset-0 z-30 flex items-center justify-center text-white">Loading...</div>}
      <div aria-hidden="true" className={`pointer-events-none absolute left-1/2 top-3 z-20 -translate-x-1/2 transition-opacity duration-200 ${isScrolling && visibleTimestamp !== null ? "opacity-100" : "opacity-0 delay-1000"}`}>
        {visibleTimestamp !== null && <DatePill timestamp={visibleTimestamp} floating />}
      </div>
      <Virtuoso scrollerRef={handleScrollerRef} ref={virtuosoRef} key={chatId} className="h-full w-full" data={messages} firstItemIndex={firstItemIndex}
        initialTopMostItemIndex={oldestUnreadIndex >= 0 ? { index: oldestUnreadIndex, align: "center" } : Math.max(0, messages.length - 1)}
        alignToBottom followOutput={followingLatest && !hasNewerMessages ? "auto" : false} atBottomStateChange={setIsAtBottom} increaseViewportBy={{ top: 0, bottom: 200 }}
        computeItemKey={(_i, m) => m.id} isScrolling={setIsScrolling}
        rangeChanged={({ startIndex }) => { const m = messages[startIndex - firstItemIndex]; if (m) setVisibleTimestamp(m.timestamp); }}
        startReached={() => { if (hasMoreMessages && !isLoading) void loadOlderMessages(); }}
        itemContent={(_i, message) => {
          const index = messageIndexes.get(message.id)!, prev = messages[index - 1], next = messages[index + 1];
          const startsNewDay = !prev || !isSameDay(prev.timestamp, message.timestamp), endsDay = !next || !isSameDay(message.timestamp, next.timestamp);
          const startsGroup = startsNewDay || prev.isSentFromUser !== message.isSentFromUser || prev.contactId !== message.contactId;
          const compact = next?.isSentFromUser === message.isSentFromUser && next?.contactId === message.contactId && !endsDay;
          const senderId = normalizeJid(message.contactId), contact = contacts?.[senderId] ?? findParticipant(mentionIdentities, [senderId]);
          const mentionTargets = message.mentionedJids ? resolveMentions(message.mentionedJids, mentionIdentities, getContact) : undefined;
          return (
            <>
              {startsNewDay && <DatePill timestamp={message.timestamp} />}
              {index === unreadMarkerIndex && <div data-unread-marker="true" className="flex w-full items-center gap-2 px-4 py-3 text-[11px] font-medium text-[#00a884]"><span className="h-px flex-1 bg-[#00a884]/50" /><span>New</span><span className="h-px flex-1 bg-[#00a884]/50" /></div>}
              <MessageRow message={message} isGroup={isGroup} senderName={contact?.displayName ?? resolveContactDisplayName({ jid: message.contactId })}
                senderAvatar={contact?.contactAvatar} mentionTargets={mentionTargets} resolveLegacyMention={resolveLegacyMention} resolveGroupMention={resolveGroup}
                onOpenMention={onOpenMention} showSender={startsGroup} compact={compact} isLast={index === messages.length - 1} blueTickEnabled={blueTickEnabled} />
            </>
          );
        }} />
      {!isAtBottom && (
        <button type="button" disabled={jumpingToLatest || isLoading} aria-keyshortcuts="Control+ArrowDown"
          aria-label={unreadCount ? `Jump to ${unreadCount} new ${unreadCount === 1 ? "message" : "messages"}` : "Jump to latest message"}
          className="absolute bottom-3 left-1/2 z-20 flex -translate-x-1/2 items-center gap-2 rounded-full border border-white/10 bg-[#111b21]/95 px-2 py-1.5 text-xs font-medium text-[#00a884] shadow-lg backdrop-blur-sm transition hover:bg-[#202c33] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[#00a884]"
          onClick={jumpToLatest}>
          {unreadCount > 0 && <><span className="rounded-full bg-accent px-1.5 py-0.5 text-[10px] font-semibold text-[#0b141a]">{unreadCount}</span><span>New {unreadCount === 1 ? "Message" : "Messages"}</span></>}
          <ArrowDownIcon aria-hidden="true" size={16} weight="bold" />
        </button>
      )}
    </div>
  );
});

const SUB_T = "transform 250ms ease-out, opacity 150ms ease-out";

function ComposerSubDrawer({ left, bridgeLeft, drawerOpen, ready, label, icon, disabled, onClick, items }: {
  left: number; bridgeLeft: number; drawerOpen: boolean; ready: boolean; label: string; icon: ReactNode; disabled?: boolean; onClick?: () => void;
  items: { label: string; icon: ReactNode; disabled?: boolean; onClick?: () => void }[];
}) {
  const [open, setOpen] = useState(false);
  useEffect(() => { if (!drawerOpen) setOpen(false); }, [drawerOpen]);
  const show = () => { if (ready) setOpen(true); }, pe = open ? "pointer-events-auto" : "pointer-events-none";
  return (
    <div className={`absolute z-20 size-6 motion-reduce:transition-none ${drawerOpen ? "opacity-100" : "opacity-0"} ${ready ? "" : "pointer-events-none"}`}
      style={{ left, top: "50%", transform: `translate(${drawerOpen ? 0 : -42}px, -50%)`, transition: SUB_T }}
      onMouseEnter={show} onMouseLeave={() => setOpen(false)} onFocus={show} onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget)) setOpen(false); }}>
      <span aria-hidden="true" className={`absolute ${pe}`} style={{ top: -90, left: -10, width: 44, height: 82, borderRadius: 999, backgroundColor: "#242626", opacity: open ? 1 : 0, transform: `scaleY(${open ? 1 : 0})`, transformOrigin: "bottom", transition: "transform 150ms ease-out, opacity 75ms ease-out" }} />
      <span aria-hidden="true" className={`absolute ${pe}`} style={{ top: -8, left: -10, width: 44, height: 12 }} />
      <span aria-hidden="true" className={`absolute ${ready ? "pointer-events-auto" : "pointer-events-none"}`} style={{ top: -18, left: bridgeLeft, width: 22, height: 24, borderRadius: 999 }} />
      <button type="button" aria-label={label} aria-expanded={open} tabIndex={ready ? 0 : -1} disabled={disabled} onClick={onClick} className="absolute z-20 grid size-6 cursor-pointer place-items-center bg-transparent" style={{ backgroundColor: "transparent" }}>{icon}</button>
      {items.map((item, i) => (
        <button key={item.label} type="button" aria-label={item.label} disabled={item.disabled} onClick={item.onClick} tabIndex={drawerOpen ? 0 : -1} className={`absolute z-10 grid h-6 cursor-pointer place-items-center bg-transparent ${pe}`}
          style={{ top: i === 0 ? -77 : -45, left: -10, width: 44, backgroundColor: "transparent", opacity: open ? 1 : 0, transform: `translateY(${open ? 0 : 8}px)`, transition: SUB_T }}>{item.icon}</button>
      ))}
    </div>
  );
}

function Composer({ chatId, sendMessage, canUseWhatsApp, onSent }: { chatId: string; sendMessage: (text: string, quote?: Message["quote"], mentionedJids?: string[]) => boolean; canUseWhatsApp: boolean; onSent: () => void }) {
  const actions = useActions(), { group } = useCurrentChat(), { profile } = useProfile();
  const [messageText, setMessageText] = useState(""), [mentions, setMentions] = useState<Mention[]>([]);
  const [recordingState, setRecordingState] = useState<"idle" | "recording" | "paused">("idle"), [recordingSeconds, setRecordingSeconds] = useState(0);
  const [isPlaying, setIsPlaying] = useState(false), [viewOnce, setViewOnce] = useState(false);
  const [isDrawerOpen, setIsDrawerOpen] = useState(false), [isDrawerReady, setIsDrawerReady] = useState(false);
  const [attachment, setAttachment] = useState<File | { path: string; name: string } | null>(null);
  const [transferState, setTransferState] = useState<"idle" | "selecting" | "sending">("idle"), [transferError, setTransferError] = useState<string | null>(null);
  const transferLock = useRef(false), fileInput = useRef<HTMLInputElement>(null);

  const runTransfer = async (state: "selecting" | "sending", fallback: string, fn: () => Promise<void>) => {
    if (transferLock.current) return;
    transferLock.current = true; setTransferError(null); setTransferState(state);
    try { await fn(); } catch (err) { setTransferError(err instanceof Error ? err.message : fallback); }
    finally { transferLock.current = false; setTransferState("idle"); }
  };
  const selectAttachment = (photosOnly = false) => void runTransfer("selecting", "Could not open the file picker. Try again.", async () => {
    if (!isTauri()) { fileInput.current!.accept = photosOnly ? "image/*" : ""; fileInput.current!.click(); return; }
    const selected = await open(photosOnly ? { filters: [{ name: "Images", extensions: ["jpg", "jpeg", "png", "webp", "gif", "heic", "avif"] }] } : {});
    if (selected !== null) { setAttachment({ path: selected, name: selected.split(/[\\/]/).pop() ?? selected }); setIsDrawerOpen(false); }
  });

  useEffect(() => { if (recordingState !== "recording") return; const t = window.setInterval(() => setRecordingSeconds((s) => s + 1), 1000); return () => window.clearInterval(t); }, [recordingState]);
  useEffect(() => { setIsDrawerReady(false); if (!isDrawerOpen) return; const t = window.setTimeout(() => setIsDrawerReady(true), 250); return () => window.clearTimeout(t); }, [isDrawerOpen]);

  const isRecording = recordingState !== "idle", paused = recordingState === "paused", canSubmit = messageText.length > 0 || attachment !== null;
  const clearDraft = () => { actions?.clear(); setAttachment(null); setMentions([]); setMessageText(""); onSent(); };
  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const { text, mentionedJids } = serializeMentions(messageText, mentions);
    if (!canUseWhatsApp || transferLock.current || isRecording) return;
    if (attachment) {
      await runTransfer("sending", "Could not read or send the file. Try again.", async () => {
        const info = "path" in attachment ? await stat(attachment.path) : attachment;
        if (("isFile" in info && !info.isFile) || info.size === 0 || info.size > 32 * 1024 * 1024) throw new Error("Choose a non-empty file up to 32 MiB.");
        const file = "path" in attachment ? new File([await readFile(attachment.path)], attachment.name) : attachment;
        await sendBackendAttachment(chatId, file, text, actions?.quote?.id, mentionedJids);
        clearDraft();
      });
    } else if (text && sendMessage(text, actions?.quote, mentionedJids)) clearDraft();
  };
  const recBtn = "grid size-9 shrink-0 place-items-center rounded-full bg-transparent";

  return (
    <form className="z-30 mx-3 my-2 flex w-[calc(100%-1.5rem)] flex-wrap items-end gap-y-1 rounded-[28px] bg-raised p-1.5 shadow-sm" onSubmit={handleSubmit}>
      <input hidden type="file" ref={fileInput} onChange={(e) => { const file = e.currentTarget.files?.[0]; e.currentTarget.value = ""; if (file) { setAttachment(file); setIsDrawerOpen(false); } }} />
      {actions?.quote && <div className="flex w-full items-center gap-3 px-2 pt-1"><QuotePreview quote={actions.quote} /><button type="button" aria-label="Cancel reply" aria-keyshortcuts="Escape" className="grid size-9 shrink-0 place-items-center rounded-full text-white/70 hover:bg-white/10" onClick={actions.clear}><XIcon size={18} /></button></div>}
      {attachment && <div className="flex w-full items-center gap-3 text-sm text-white"><span className="min-w-0 truncate" title={attachment.name}>{attachment.name}</span><button type="button" disabled={transferState !== "idle"} className="shrink-0 text-white/70" onClick={() => { setAttachment(null); setTransferError(null); }}>Remove</button>{transferState === "sending" && <span role="status">Sending…</span>}</div>}
      {transferError && <p role="alert" className="w-full text-sm text-red-300">{transferError}</p>}
      {!isRecording && (
        <div className="relative h-11 shrink-0 motion-reduce:transition-none" style={{ width: isDrawerOpen ? 140 : 44, zIndex: 1, transition: "width 250ms ease-out" }}>
          <button type="button" aria-label={isDrawerOpen ? "Close attachments" : "Open attachments"} aria-expanded={isDrawerOpen}
            className="absolute left-0 top-0 grid size-11 cursor-pointer place-items-center overflow-hidden rounded-full bg-raised text-white hover:bg-selected" style={{ zIndex: 1 }} onClick={() => setIsDrawerOpen((o) => !o)}>
            <PlusIcon size={24} className="transition-transform motion-reduce:transition-none" style={{ transform: `rotate(${isDrawerOpen ? 45 : 0}deg)` }} />
          </button>
          <ComposerSubDrawer left={52} bridgeLeft={-17} drawerOpen={isDrawerOpen} ready={isDrawerReady} label="Attach file"
            icon={<PaperclipIcon aria-hidden className="text-secondary" size={24} />} disabled={transferState !== "idle"} onClick={() => selectAttachment()}
            items={[{ label: "Attach contact", icon: <UserIcon aria-hidden className="text-secondary" size={18} /> }, { label: "Attach photo", icon: <CameraIcon aria-hidden className="text-secondary" size={18} />, disabled: transferState !== "idle", onClick: () => selectAttachment(true) }]} />
          <ComposerSubDrawer left={84} bridgeLeft={-15} drawerOpen={isDrawerOpen} ready={isDrawerReady} label="Add media"
            icon={<PlusCircleIcon aria-hidden className="text-secondary" size={24} />}
            items={[{ label: "Create poll", icon: <ChartBarHorizontalIcon aria-hidden className="text-secondary" size={20} /> }, { label: "Add event", icon: <CalendarBlankIcon aria-hidden className="text-secondary" size={18} /> }]} />
          <button type="button" aria-label="Send later" tabIndex={isDrawerOpen ? 0 : -1}
            className={`absolute grid size-6 cursor-pointer place-items-center motion-reduce:transition-none ${isDrawerOpen ? "opacity-100" : "pointer-events-none opacity-0"}`}
            style={{ left: 116, top: "50%", backgroundColor: "transparent", transform: `translate(${isDrawerOpen ? 0 : -42}px, -50%)`, transition: SUB_T }}><ClockCounterClockwiseIcon aria-hidden className="text-secondary" size={22} /></button>
        </div>
      )}
      {isRecording ? (
        <div className={`voice-recording-pill flex h-11 min-w-0 flex-1 items-center gap-2 rounded-full border-2 bg-[#202223] px-2 text-white sm:gap-3 ${paused ? "is-paused" : "is-recording"}`}>
          {paused ? <button type="button" aria-label={isPlaying ? "Pause playback" : "Play recording"} className="grid size-8 shrink-0 place-items-center rounded-full bg-transparent" onClick={() => setIsPlaying((p) => !p)}>{isPlaying ? <PauseIcon aria-hidden size={22} /> : <PlayIcon aria-hidden size={22} />}</button>
            : <span className="grid size-8 shrink-0 place-items-center" aria-hidden="true"><span className="size-2.5 rounded-full bg-[#ff7f96]" /></span>}
          {paused ? <div className="flex min-w-10 flex-1 items-center gap-1.5" aria-hidden="true"><span className="size-3 shrink-0 rounded-full bg-[#00a884]" /><span className={`voice-playback-track h-0.5 flex-1 overflow-hidden rounded-full bg-white/15 ${isPlaying ? "is-playing" : ""}`} /></div>
            : <span className="voice-wave min-w-10 flex-1" aria-hidden="true" />}
          <span className="shrink-0 text-base tabular-nums">{`${Math.floor(recordingSeconds / 60)}:${String(recordingSeconds % 60).padStart(2, "0")}`}</span>
          <button type="button" aria-label={paused ? "Resume recording" : "Pause recording"} className={`${recBtn} text-[#ff7f96]`} onClick={() => { setRecordingState(paused ? "recording" : "paused"); setIsPlaying(false); }}>{paused ? <RecordIcon aria-hidden size={22} /> : <PauseIcon aria-hidden size={22} />}</button>
          <button type="button" aria-label={viewOnce ? "Disable view once" : "Enable view once"} aria-pressed={viewOnce} className={recBtn} onClick={() => setViewOnce((v) => !v)}><span aria-hidden="true" className="size-8 bg-contain bg-center bg-no-repeat" style={{ backgroundImage: `url('${viewOnce ? "/view-once-on-nobg.svg" : "/view-once-off-nobg.svg"}')` }} /></button>
          <button type="button" aria-label="Discard recording" className={`voice-discard-button ${recBtn} overflow-hidden`} onClick={() => { setRecordingState("idle"); setRecordingSeconds(0); setIsPlaying(false); setViewOnce(false); }}><TrashIcon aria-hidden size={22} /></button>
        </div>
      ) : <ComposerInput value={messageText} members={group?.contacts} self={profile.id} onChange={(text, ranges) => { setMessageText(text); setMentions(ranges); }} readOnly={transferState === "sending"} />}
      <button type={canSubmit ? "submit" : "button"} disabled={!canUseWhatsApp || transferState !== "idle"}
        aria-label={isRecording ? "Send voice message" : canSubmit ? "Send message" : "Record voice message"}
        className={`relative my-0.5 grid size-10 shrink-0 place-items-center overflow-hidden rounded-full transition-colors duration-200 ${isRecording || canSubmit ? "bg-accent text-[#0b141a]" : "bg-raised text-white hover:bg-selected"}`}
        onClick={!isRecording && !canSubmit ? () => { setRecordingSeconds(0); setRecordingState("recording"); } : undefined}>
        {canSubmit || isRecording ? <PaperPlaneRightIcon size={21} /> : <MicrophoneIcon size={23} />}
      </button>
    </form>
  );
}

export function resolveMentionNavigation(
  jid: string,
  complete: Chat[],
  groupContacts: Record<string, Contact | undefined> | undefined,
  getContact: (jid: string) => Contact | undefined,
): Partial<CurrentChatData> | null {
  const normalized = normalizeJid(jid);
  if (normalized.endsWith("@g.us")) {
    const targetGroup = complete.find((c) => normalizeJid(c.id).toLowerCase() === normalized.toLowerCase() && c.group && c.isMember !== false);
    return targetGroup ? { chatId: targetGroup.id, page: 0, unreadCount: targetGroup.unreadCount } : null;
  }
  const members = Object.values(groupContacts ?? {}).filter((c) => c !== undefined);
  const mentioned = findParticipant(members, [normalized]) ?? getContact(jid);
  const directChat = findDirectChat(complete, jid, mentioned), targetJid = mentioned?.phoneJid || jid;
  return {
    chatId: directChat?.id ?? targetJid, page: 0, unreadCount: directChat?.unreadCount ?? 0, group: null,
    contact: mentioned ?? { id: targetJid, displayName: resolveContactDisplayName({ jid: targetJid }), contactAvatar: "", statusMessage: "" },
  };
}

const ComposerSlot = ({ children }: { children: ReactNode }) => <div className={useActions()?.selection ? "hidden" : "contents"}>{children}</div>;

export default function CurrentChat() {
  const [scrollToBottomRequest, setScrollToBottomRequest] = useState(0), [searchOpen, setSearchOpen] = useState(false), [infoOpen, setInfoOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);
  const chat = useCurrentChat(), { chats: { complete } } = useChats(), { profile: { blueTickEnabled, id: userId } } = useProfile(), { getContact } = useContacts();
  const selectedTab = useContext(TabContext)?.selectedTab, isChatTabActive = !selectedTab || selectedTab === "chats" || selectedTab === "archived";
  const searchBtnRef = useRef<HTMLButtonElement>(null), infoBtnRef = useRef<HTMLButtonElement>(null);
  const infoEscapeRef = useRef<(() => boolean) | null>(null), searchEscapeRef = useRef<(() => boolean) | null>(null);
  const messageEscapeRef = useRef<(() => boolean) | null>(null), mediaEscapeRef = useRef<(() => boolean) | null>(null);

  const openMentionedChat = useCallback((jid: string) => {
    const next = resolveMentionNavigation(jid, complete, chat.group?.contacts, getContact);
    if (next) chat.loadCurrentChat(next);
  }, [complete, chat, getContact]);

  const closeSearch = useCallback(() => { setSearchOpen(false); restoreFocus(searchBtnRef.current); }, []);
  const closeInfo = useCallback(() => { setInfoOpen(false); restoreFocus(infoBtnRef.current); }, []);
  const handlePaneEscape = useCallback(() => {
    if (hasOpenModalOrMenu()) return false;
    if (infoOpen && infoEscapeRef.current?.()) return true;
    if (searchOpen && searchEscapeRef.current?.()) return true;
    if (infoOpen) { closeInfo(); return true; }
    if (searchOpen) { closeSearch(); return true; }
    if (messageEscapeRef.current?.()) return true;
    if (mediaEscapeRef.current?.()) return true;
    chat.loadCurrentChat({ chatId: null });
    document.getElementById("active-chat-panel")?.focus();
    return true;
  }, [chat, closeInfo, closeSearch, infoOpen, searchOpen]);

  useEffect(() => {
    if (!isChatTabActive || !chat.chatId) return;
    const onEscape = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented || isImeEvent(e) || !isPlainKey(e) || isOverlayTarget(e.target)) return;
      const panel = document.getElementById("active-chat-panel");
      if (e.target instanceof Element && e.target !== document.body && e.target !== document.documentElement && e.target !== panel && !panel?.contains(e.target)) return;
      if (handlePaneEscape()) e.preventDefault();
    };
    document.addEventListener("keydown", onEscape);
    return () => document.removeEventListener("keydown", onEscape);
  }, [chat.chatId, handlePaneEscape, isChatTabActive]);

  return !chat.chatId ? (
    <section className="flex h-full w-full flex-col items-center justify-center gap-4 bg-rail px-6 text-center text-white">
      <svg aria-hidden="true" className="mb-3 w-40 text-secondary" viewBox="0 0 160 106" fill="none" stroke="currentColor" strokeWidth="3" strokeLinejoin="round"><rect x="22" y="8" width="116" height="80" rx="6" /><path d="M9 88h142l-6 8H15z" /><path className="text-accent" d="M61 65l3-10a19 19 0 1 1 7 8zM72 46l6 6 11-12" strokeLinecap="round" /></svg>
      <h1 className="text-[32px] font-light">WaTauri</h1><p className="text-sm text-secondary">Select a chat to start messaging</p>
    </section>
  ) : (() => {
    const cannotSend = complete.some((c) => c.id === chat.chatId && c.group && !c.canSend);
    return (
      <section className="flex h-full min-h-0 w-full flex-col overflow-hidden"
        onKeyDown={(e) => { if (isChatTabActive && e.key === "Escape" && !e.defaultPrevented && !isImeEvent(e.nativeEvent) && isPlainKey(e.nativeEvent) && !isOverlayTarget(e.target) && handlePaneEscape()) { e.preventDefault(); e.stopPropagation(); } }}>
        <MediaSelection chatId={chat.chatId} escapeRef={mediaEscapeRef} header={(start) => <ContactHeader onSelectMedia={start} infoOpen={infoOpen} searching={searchOpen} searchBtnRef={searchBtnRef} infoBtnRef={infoBtnRef} onSearch={() => { setInfoOpen(false); setSearchOpen((o) => !o); }} onToggleInfo={() => { setSearchOpen(false); setInfoOpen((o) => !o); }} />}>
          <MessageActions key={chat.chatId} chat={chat.chatId} canSend={!cannotSend && chat.canUseWhatsApp} containerRef={containerRef} escapeRef={messageEscapeRef}
            columnClassName={`relative flex min-h-0 min-w-0 flex-1 flex-col items-center justify-end bg-panel bg-[url('/background.webp')] bg-repeat bg-[length:594px_auto] ${infoOpen || searchOpen ? "@max-[700px]:invisible" : ""}`}
            aside={<>
              {searchOpen && <ChatSearch key={chat.chatId} chatId={chat.chatId} close={closeSearch} escapeRef={searchEscapeRef} />}
              {infoOpen && <ChatInfoPanel key={chat.chatId} chatId={chat.chatId} contact={chat.contact} group={chat.group} messages={chat.messages} userId={userId} onClose={closeInfo} escapeRef={infoEscapeRef} onNavigate={() => { if ((containerRef.current?.clientWidth || window.innerWidth) < 700) setInfoOpen(false); }} />}
            </>}>
            <MessageList key={`messages:${chat.chatId}`} blueTickEnabled={blueTickEnabled} onOpenMention={openMentionedChat} scrollToBottomRequest={scrollToBottomRequest} />
            <ComposerSlot>{cannotSend ? <div className="z-30 w-full px-4 pb-2 pt-2"><p className="rounded-full bg-raised px-4 py-3 text-center text-sm text-white/55" role="status">You don&apos;t have permission to send a message</p></div> : <Composer key={`composer:${chat.chatId}`} chatId={chat.chatId} sendMessage={chat.sendMessage} canUseWhatsApp={chat.canUseWhatsApp} onSent={() => setScrollToBottomRequest((r) => r + 1)} />}</ComposerSlot>
          </MessageActions>
        </MediaSelection>
      </section>
    );
  })();
}
