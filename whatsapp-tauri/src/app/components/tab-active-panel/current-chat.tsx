import { ChatSearch } from "../message-search";
import { findDirectChat } from "@/app/utils/contact-lookup";
import { serializeMentions, type Mention } from "./composer-mentions";
import { canForward } from "./forwarding";
import { MessageActions, QuotePreview, useActions } from "./message-actions";
import { isTauri } from "@tauri-apps/api/core";
import { open } from "@tauri-apps/plugin-dialog";
import { readFile, stat } from "@tauri-apps/plugin-fs";
import { sendBackendAttachment } from "@/app/backend";
import { FormEvent, memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  ArrowDownIcon, CalendarBlankIcon, CameraIcon, MicrophoneIcon, PaperclipIcon,
  PaperPlaneRightIcon, PauseIcon, PlayIcon, PlusCircleIcon, PlusIcon, RecordIcon,
  TrashIcon, UserIcon, XIcon,
} from "@phosphor-icons/react";
import dayjs from "dayjs";
import { Virtuoso, type VirtuosoHandle } from "react-virtuoso";
import { Message } from "@/app/context/chats-provider";
import { CurrentChatContacts } from "@/app/context/current-chat-provider";
import { useViewportReadMarking, useViewportScrollerRef } from "@/app/hooks/use-viewport-read-marking";
import { useCurrentChat } from "@/app/hooks/use-current-chat";
import { useChats } from "@/app/hooks/use-chats";
import { useProfile } from "@/app/hooks/use-profile";
import { useContacts } from "@/app/hooks/use-contacts";
import { isUnreadInbound } from "@/app/read-marking/read-batches";
import { resolveMessageIdentity } from "@/app/utils/message-identity";
import { normalizeJid, resolveContactDisplayName } from "@/app/utils";
import { Reaction } from "./message-actions";
import ChatInfoPanel from "./chat-info-panel";
import ComposerInput from "./composer-input";
import { MediaSelection } from "./media";
import ContactHeader from "./contact-header";
import ChatMessage from "./chat-message";
import type { MentionTarget } from "./message-text";
import MessageReactions from "./message-reactions";

const INITIAL_ITEM_INDEX = 1_000_000;

export function isJumpToLatestShortcut(event: KeyboardEvent) {
  if (event.defaultPrevented || event.isComposing || event.repeat) return false;
  if (!event.ctrlKey || event.altKey || event.metaKey || event.shiftKey || event.key !== "ArrowDown") return false;
  if (document.querySelector('dialog[open], [role="menu"]:popover-open')) return false;
  if (event.target instanceof Element && event.target.closest('[role="menu"], [role="dialog"], [aria-modal="true"]')) return false;
  return true;
}

function messageDay(timestamp: Message["timestamp"]) {
  return typeof timestamp === "number" ? dayjs.unix(timestamp) : dayjs(timestamp);
}

function isSameMessageDay(a: Message["timestamp"], b: Message["timestamp"]) {
  return messageDay(a).format("YYYY-MM-DD") === messageDay(b).format("YYYY-MM-DD");
}

function formatMessageDay(timestamp: Message["timestamp"]) {
  const date = messageDay(timestamp);
  const daysAgo = dayjs().startOf("day").diff(date.startOf("day"), "day");

  if (daysAgo === 0) return "Today";
  if (daysAgo === 1) return "Yesterday";
  if (daysAgo > 1 && daysAgo < 7) return date.format("dddd");
  return date.format("ddd, MMM D");
}

function DatePill({ timestamp, floating = false }: {
  timestamp: Message["timestamp"];
  floating?: boolean;
}) {
  return (
    <div className={floating ? undefined : "flex w-full justify-center px-4 py-3"}>
      <p className="rounded-lg bg-raised px-3 py-1.5 text-xs font-medium text-secondary shadow-sm">
        {formatMessageDay(timestamp)}
      </p>
    </div>
  );
}

type MessageRowProps = {
  message: Message;
  isGroup: boolean;
  senderName?: string;
  senderAvatar?: string;
  mentionTargets?: MentionTarget[];
  resolveLegacyMention: (identifier: string) => MentionTarget | undefined;
  onOpenMention: (jid: string) => void;
  showSender: boolean;
  compact: boolean;
  isLast: boolean;
  blueTickEnabled: boolean;
};

const MessageRow = memo(function MessageRow({
  message,
  isGroup,
  senderName,
  senderAvatar,
  mentionTargets,
  resolveLegacyMention,
  onOpenMention,
  showSender,
  compact,
  isLast,
  blueTickEnabled,
}: MessageRowProps) {
  const actions = useActions();
  const selected = actions?.selection?.includes(message.id);
  const selectable = actions?.selection && canForward(message);


  return (
    <div
      data-message-row={message.id}
      onClick={selectable ? event => {
        if (!(event.target instanceof HTMLInputElement)) actions?.toggle(message.id);
      } : undefined}
      onDoubleClick={event => {
        if (actions?.selection || event.target !== event.currentTarget || !actions?.canSend) return;
        const content = event.currentTarget.firstElementChild?.getBoundingClientRect();
        if (!content) return;
        if (message.isSentFromUser ? event.clientX < content.left : event.clientX > content.right) {
          actions.reply(message);
        }
      }}
      className={`group/message relative flex w-full flex-col ${selected ? "bg-accent/15" : ""} ${selectable ? "cursor-pointer pl-12" : "pl-4"} ${
        message.isSentFromUser ? "items-end" : "items-start"
      } pr-4 ${message.reactions?.length ? "pb-1" : isLast ? "pb-0" : compact ? "pb-0.5" : "pb-3"}`}
    >
      {selectable && <input type="checkbox" aria-label={`Select message ${message.message || message.mediaType}`}
        checked={selected} onChange={() => actions?.toggle(message.id)}
        className="absolute left-4 top-2 size-4 accent-accent" />}
      <div inert={Boolean(actions?.selection)}
        className={`relative flex min-w-0 items-center gap-2 ${
          isGroup ? "max-w-[min(100%,calc(60%+5rem))]" : "max-w-[min(92%,calc(70%+3rem))]"
        } ${message.isSentFromUser ? "justify-end" : "justify-start"}`}
      >
        {message.isSentFromUser ? (
          <Reaction message={message} />
        ) : null}
        <ChatMessage
          message={message}
          isGroup={isGroup}
          senderName={senderName}
          senderAvatar={senderAvatar}
          mentionTargets={mentionTargets}
          resolveLegacyMention={resolveLegacyMention}
          onOpenMention={onOpenMention}
          showSender={showSender}
          blueTickEnabled={blueTickEnabled}
        />
        {!message.isSentFromUser ? (
          <Reaction message={message} />
        ) : null}
      </div>
      {message.reactions?.length ? (
        <MessageReactions
          reactions={message.reactions}
          ownReaction={message.ownReaction}
          isSentFromUser={message.isSentFromUser}
        />
      ) : null}
    </div>
  );
});

export const MessageList = memo(function MessageList({
  chatId,
  messages,
  contacts,
  isGroup,
  blueTickEnabled,
  isLoading,
  error,
  hasMoreMessages,
  hasNewerMessages,
  loadNewerMessages,
  loadOlderMessages,
  unreadCount,
  unreadAnchorMessageId,
  scrollToBottomRequest,
  markVisibleMessagesRead,
  onOpenMention,
}: {
  chatId: string;
  messages: Message[];
  contacts?: CurrentChatContacts;
  isGroup: boolean;
  blueTickEnabled: boolean;
  isLoading: boolean;
  error: string | null;
  hasMoreMessages: boolean;
  hasNewerMessages?: boolean;
  loadNewerMessages?: () => Promise<void>;
  loadOlderMessages: () => Promise<void>;
  unreadCount: number;
  unreadAnchorMessageId: string | null;
  scrollToBottomRequest: number;
  markVisibleMessagesRead: (chatId: string, ids: string[]) => void;
  onOpenMention: (jid: string) => void;
}) {
  const { getContact } = useContacts();
  const mentionIdentities = useMemo(() => Object.values(contacts ?? {}).filter((contact) => contact !== undefined), [contacts]);
  const resolveLegacyMention = useCallback((identifier: string) =>
    resolveMessageIdentity(identifier, mentionIdentities, getContact, true), [mentionIdentities, getContact]);
  const { loadLatestMessages } = useCurrentChat();
  const [jumpingToLatest, setJumpingToLatest] = useState(false);
  const openingUnreadCount = useRef(unreadCount).current;
  const [openingPositioned, setOpeningPositioned] = useState(false);
  const setScroller = useViewportReadMarking(
    chatId, markVisibleMessagesRead, !isLoading && (openingUnreadCount === 0 || openingPositioned),
  );
  const scrollerRef = useRef<HTMLElement | null>(null);
  const handleScrollerRef = useViewportScrollerRef(setScroller, scrollerRef);
  const [isAtBottom, setIsAtBottom] = useState(true);
  const [isScrolling, setIsScrolling] = useState(false);
  const [visibleTimestamp, setVisibleTimestamp] = useState<Message["timestamp"] | null>(null);
  const messageIndexes = useMemo(
    () => new Map(messages.map((message, index) => [message.id, index])),
    [messages]
  );
  const target = useActions()?.target;
  const lastJump = useRef<typeof target>(undefined);
  const targetIndex = target && messageIndexes.get(target.id);
  const previousMessages = useRef(messages);
  const [followingLatest, setFollowingLatest] = useState(openingUnreadCount === 0);
  const committedFirstItemIndex = useRef(INITIAL_ITEM_INDEX);
  const virtuosoRef = useRef<VirtuosoHandle>(null);
  let firstItemIndex = committedFirstItemIndex.current;
  const [dividerId, setDividerId] = useState<string | null>(null);
  const markerId = dividerId ?? unreadAnchorMessageId ?? messages.find(isUnreadInbound)?.id;
  useEffect(() => {
    if (!isLoading && !dividerId && markerId) setDividerId(markerId);
  }, [dividerId, isLoading, markerId]);
  const unreadMarkerIndex = markerId ? messageIndexes.get(markerId) ?? -1 : -1;
  const oldestUnreadIndex = unreadAnchorMessageId
    ? messageIndexes.get(unreadAnchorMessageId) ?? unreadMarkerIndex
    : unreadMarkerIndex;

  if (previousMessages.current !== messages && previousMessages.current[0]) {
    const previousFirstIndex = messages.findIndex(
      (message) => message.id === previousMessages.current[0].id
    );
    if (previousFirstIndex > 0) firstItemIndex -= previousFirstIndex;
  }

  useLayoutEffect(() => {
    previousMessages.current = messages;
    committedFirstItemIndex.current = firstItemIndex;
  }, [firstItemIndex, messages]);

  useLayoutEffect(() => {
    if (!target || lastJump.current === target || targetIndex === undefined) return;
    setFollowingLatest(false);
    virtuosoRef.current?.scrollToIndex({ index: targetIndex, align: "center" });
    const scroller = scrollerRef.current;
    if (!scroller) return;
    const highlight = () => {
      const item = scroller.querySelector<HTMLElement>(`[data-message-row="${CSS.escape(target.id)}"]`);
      if (!item) return;
      lastJump.current = target;
      observer.disconnect();
      item.animate([{ backgroundColor: "rgba(255,255,255,.16)" }, { backgroundColor: "transparent" }], { duration: 1500, easing: "ease-out" });
    };
    const observer = new MutationObserver(highlight);
    observer.observe(scroller, { childList: true, subtree: true });
    highlight();
    return () => observer.disconnect();
  }, [target, targetIndex]);

  useLayoutEffect(() => {
    if (!jumpingToLatest || isLoading) return;
    if (error || !messages.length) {
      setJumpingToLatest(false);
      return;
    }
    if (hasNewerMessages) return;
    // Wait for Virtuoso to commit the replacement window before targeting LAST.
    const frame = requestAnimationFrame(() => {
      virtuosoRef.current?.scrollToIndex({ index: "LAST", align: "end", behavior: "auto" });
      setJumpingToLatest(false);
    });
    return () => cancelAnimationFrame(frame);
  }, [jumpingToLatest, isLoading, error, hasNewerMessages, messages.length]);

  useLayoutEffect(() => {
    if (scrollToBottomRequest) {
      virtuosoRef.current?.scrollToIndex({ index: "LAST", align: "end", behavior: "smooth" });
    }
  }, [scrollToBottomRequest]);

  const jumpToLatest = useCallback(() => {
    if (jumpingToLatest || isLoading || (!messages.length && !hasNewerMessages)) return;
    setJumpingToLatest(true);
    if (hasNewerMessages) void loadLatestMessages();
  }, [hasNewerMessages, isLoading, jumpingToLatest, loadLatestMessages, messages.length]);

  useEffect(() => {
    const handleShortcut = (event: KeyboardEvent) => {
      if (!isJumpToLatestShortcut(event)) return;
      event.preventDefault();
      jumpToLatest();
    };
    document.addEventListener("keydown", handleShortcut);
    return () => document.removeEventListener("keydown", handleShortcut);
  }, [jumpToLatest]);

  useLayoutEffect(() => {
    if (openingPositioned || openingUnreadCount === 0 || messages.length === 0 || isLoading) return;
    if (oldestUnreadIndex >= 0) {
      virtuosoRef.current?.scrollToIndex({ index: oldestUnreadIndex, align: "center" });
    }
    // Virtuoso can report the bottom while measuring its initial rows.
    // Wait for the actual anchor to mount before enabling read callbacks.
    let frame = 0;
    const settle = () => {
      const scroller = scrollerRef.current;
      const marker = oldestUnreadIndex === unreadMarkerIndex
        ? scroller?.querySelector<HTMLElement>("[data-unread-marker='true']")
        : null;
      if (oldestUnreadIndex >= 0 && oldestUnreadIndex === unreadMarkerIndex && !marker) {
        frame = requestAnimationFrame(settle);
        return;
      }
      if (scroller && marker) {
        const viewport = scroller.getBoundingClientRect();
        const rect = marker.getBoundingClientRect();
        scroller.scrollTop += rect.top + rect.height / 2 - (viewport.top + scroller.clientHeight / 2);
      }
      frame = requestAnimationFrame(() => setOpeningPositioned(true));
    };
    frame = requestAnimationFrame(settle);
    return () => cancelAnimationFrame(frame);
  }, [isLoading, messages.length, oldestUnreadIndex, openingPositioned, openingUnreadCount, unreadMarkerIndex]);

  useEffect(() => {
    if (!isAtBottom || isLoading || (openingUnreadCount > 0 && !openingPositioned)) return;
    const frame = requestAnimationFrame(() => {
      const scroller = scrollerRef.current;
      if (!scroller || !scroller.clientHeight || scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight > 4) return;
      if (!scroller.querySelector(`[data-index="${messages.length - 1}"]`)) return;
      if (hasNewerMessages) {
        setFollowingLatest(false);
        void loadNewerMessages?.();
      } else {
        setFollowingLatest(true);
      }
    });
    return () => cancelAnimationFrame(frame);
  }, [hasNewerMessages, isAtBottom, isLoading, loadNewerMessages,
    messages.length, openingPositioned, openingUnreadCount]);


  return (
    <div className="relative min-h-0 w-full flex-1">
      {error ? (
        <div className="absolute inset-x-0 top-2 z-30 text-center text-sm text-red-300">
          {error}
        </div>
      ) : null}
      {isLoading && messages.length === 0 ? (
        <div className="absolute inset-0 z-30 flex items-center justify-center text-white">
          Loading...
        </div>
      ) : null}
      <div
        aria-hidden="true"
        className={`pointer-events-none absolute left-1/2 top-3 z-20 -translate-x-1/2 transition-opacity duration-200 ${
          isScrolling && visibleTimestamp !== null ? "opacity-100" : "opacity-0 delay-1000"
        }`}
      >
        {visibleTimestamp !== null ? <DatePill timestamp={visibleTimestamp} floating /> : null}
      </div>
      <Virtuoso
        scrollerRef={handleScrollerRef}
        ref={virtuosoRef}
        key={chatId}
        className="h-full w-full"
        data={messages}
        firstItemIndex={firstItemIndex}
        initialTopMostItemIndex={oldestUnreadIndex >= 0
          ? { index: oldestUnreadIndex, align: "center" }
          : Math.max(0, messages.length - 1)}
        alignToBottom
        followOutput={followingLatest && !hasNewerMessages ? "auto" : false}
        atBottomStateChange={setIsAtBottom}
        increaseViewportBy={{ top: 0, bottom: 200 }}
        computeItemKey={(_index, message) => message.id}
        isScrolling={setIsScrolling}
        rangeChanged={({ startIndex }) => {
          const message = messages[startIndex - firstItemIndex];
          if (message) setVisibleTimestamp(message.timestamp);
        }}
        startReached={() => {
          if (hasMoreMessages && !isLoading) void loadOlderMessages();
        }}
        itemContent={(_index, message) => {
          const index = messageIndexes.get(message.id)!;
          const previous = messages[index - 1];
          const next = messages[index + 1];
          const startsNewDay = !previous || !isSameMessageDay(previous.timestamp, message.timestamp);
          const endsDay = !next || !isSameMessageDay(message.timestamp, next.timestamp);
          const startsGroup = startsNewDay || previous.isSentFromUser !== message.isSentFromUser ||
            previous.contactId !== message.contactId;
          const compact = next?.isSentFromUser === message.isSentFromUser &&
            next?.contactId === message.contactId && !endsDay;
          const senderId = normalizeJid(message.contactId);
          const contact = contacts?.[senderId] ?? Object.values(contacts ?? {}).find((candidate) =>
            candidate && [candidate.id, candidate.phoneJid, candidate.lidJid]
              .some((alias) => alias && normalizeJid(alias) === senderId)
          );
          const mentionTargets = message.mentionedJids?.map((jid) =>
            resolveMessageIdentity(jid, mentionIdentities, getContact) ?? { jid });
          const isOldestUnread = index === unreadMarkerIndex;

          return (
            <>
              {startsNewDay ? <DatePill timestamp={message.timestamp} /> : null}
              {isOldestUnread ? (
                <div data-unread-marker="true" className="flex w-full items-center gap-2 px-4 py-3 text-[11px] font-medium text-[#00a884]">
                  <span className="h-px flex-1 bg-[#00a884]/50" />
                  <span>New</span>
                  <span className="h-px flex-1 bg-[#00a884]/50" />
                </div>
              ) : null}
              <MessageRow
                message={message}
                isGroup={isGroup}
                senderName={contact?.displayName ?? resolveContactDisplayName({ jid: message.contactId })}
                senderAvatar={contact?.contactAvatar}
                mentionTargets={mentionTargets}
                resolveLegacyMention={resolveLegacyMention}
                onOpenMention={onOpenMention}
                showSender={startsGroup}
                compact={compact}
                isLast={index === messages.length - 1}
                blueTickEnabled={blueTickEnabled}
              />
            </>
          );
        }}
      />
      {!isAtBottom ? (
        <button
          type="button"
          disabled={jumpingToLatest || isLoading}
          aria-keyshortcuts="Control+ArrowDown"
          aria-label={unreadCount ? `Jump to ${unreadCount} new ${unreadCount === 1 ? "message" : "messages"}` : "Jump to latest message"}
          className="absolute bottom-3 left-1/2 z-20 flex -translate-x-1/2 items-center gap-2 rounded-full border border-white/10 bg-[#111b21]/95 px-2 py-1.5 text-xs font-medium text-[#00a884] shadow-lg backdrop-blur-sm transition hover:bg-[#202c33] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[#00a884]"
          onClick={jumpToLatest}
        >
          {unreadCount > 0 && <>
            <span className="rounded-full bg-accent px-1.5 py-0.5 text-[10px] font-semibold text-[#0b141a]">
              {unreadCount}
            </span>
            <span>New {unreadCount === 1 ? "Message" : "Messages"}</span>
          </>}
          <ArrowDownIcon aria-hidden="true" size={16} weight="bold" />
        </button>
      ) : null}
    </div>
  );
});

function ComposerSlot({ children }: { children: React.ReactNode }) {
  const actions = useActions();
  return <div className={actions?.selection ? "hidden" : "contents"}>{children}</div>;
}

function Composer({
  chatId,
  sendMessage,
  canUseWhatsApp,
  onSent,
}: {
  chatId: string;
  sendMessage: (text: string, quote?: Message["quote"], mentionedJids?: string[]) => boolean;
  canUseWhatsApp: boolean;
  onSent: () => void;
}) {
  const actions = useActions();
  const { group } = useCurrentChat();
  const { profile } = useProfile();
  const [messageText, setMessageText] = useState("");
  const [mentions, setMentions] = useState<Mention[]>([]);
  const [recordingState, setRecordingState] = useState<"idle" | "recording" | "paused">("idle");
  const [recordingSeconds, setRecordingSeconds] = useState(0);
  const [isPlaying, setIsPlaying] = useState(false);
  const [viewOnce, setViewOnce] = useState(false);
  const [isDrawerOpen, setIsDrawerOpen] = useState(false);
  const [isDrawerReady, setIsDrawerReady] = useState(false);
  const [isAttachmentDrawerOpen, setIsAttachmentDrawerOpen] = useState(false);
  const [isMediaDrawerOpen, setIsMediaDrawerOpen] = useState(false);
  const [attachment, setAttachment] = useState<File | { path: string; name: string } | null>(null);
  const [transferState, setTransferState] = useState<"idle" | "selecting" | "sending">("idle");
  const [transferError, setTransferError] = useState<string | null>(null);
  const transferLock = useRef(false);

  const fileInput = useRef<HTMLInputElement>(null);
  const selectAttachment = async (photosOnly = false) => {
    if (transferLock.current) return;
    transferLock.current = true;
    setTransferError(null);
    setTransferState("selecting");
    try {
      if (!isTauri()) {
        const input = fileInput.current!;
        input.accept = photosOnly ? "image/*" : "";
        input.click();
        return;
      }
      const selected = await open(photosOnly ? {
        filters: [{ name: "Images", extensions: ["jpg", "jpeg", "png", "webp", "gif", "heic", "avif"] }],
      } : {});
      if (selected !== null) {
        setAttachment({ path: selected, name: selected.split(/[\\/]/).pop() ?? selected });
        setIsDrawerOpen(false);
      }
    } catch {
      setTransferError("Could not open the file picker. Try again.");
    } finally {
      transferLock.current = false;
      setTransferState("idle");
    }
  };

  useEffect(() => {
    if (recordingState !== "recording") return;
    const timer = window.setInterval(() => setRecordingSeconds((seconds) => seconds + 1), 1000);
    return () => window.clearInterval(timer);
  }, [recordingState]);

  useEffect(() => {
    setIsAttachmentDrawerOpen(false);
    setIsMediaDrawerOpen(false);
    setIsDrawerReady(false);
    if (!isDrawerOpen) return;
    const timer = window.setTimeout(() => setIsDrawerReady(true), 250);
    return () => window.clearTimeout(timer);
  }, [isDrawerOpen]);

  const discardRecording = () => {
    setRecordingState("idle");
    setRecordingSeconds(0);
    setIsPlaying(false);
    setViewOnce(false);
  };

  const formattedTime = `${Math.floor(recordingSeconds / 60)}:${String(recordingSeconds % 60).padStart(2, "0")}`;
  const canSubmit = messageText.length > 0 || attachment !== null;
  const isRecording = recordingState !== "idle";

  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const { text, mentionedJids } = serializeMentions(messageText, mentions);
    if (!canUseWhatsApp || transferLock.current || isRecording) return;
    if (attachment) {
      transferLock.current = true;
      setTransferState("sending");
      setTransferError(null);
      try {
        const maxSize = 32 * 1024 * 1024;
        const info = "path" in attachment ? await stat(attachment.path) : attachment;
        if (("isFile" in info && !info.isFile) || info.size === 0 || info.size > maxSize) {
          throw new Error("Choose a non-empty file up to 32 MiB.");
        }
        const file = "path" in attachment ? new File([await readFile(attachment.path)], attachment.name) : attachment;
        await sendBackendAttachment(chatId, file, text, actions?.quote?.id, mentionedJids);
        actions?.clear();
        setAttachment(null);
        setMentions([]);
        setMessageText("");
        onSent();
      } catch (error) {
        setTransferError(error instanceof Error ? error.message : "Could not read or send the file. Try again.");
      } finally {
        transferLock.current = false;
        setTransferState("idle");
      }
      return;
    }
    if (!text) return;
    if (sendMessage(text, actions?.quote, mentionedJids)) {
      actions?.clear();
      setMentions([]);
      setMessageText("");
      onSent();
    }
  };

  const paused = recordingState === "paused";

  return (
    <form className="z-30 mx-3 my-2 flex w-[calc(100%-1.5rem)] flex-wrap items-end gap-y-1 rounded-[28px] bg-raised p-1.5 shadow-sm" onSubmit={handleSubmit}>
      <input hidden type="file" ref={fileInput} onChange={event => {
        const file = event.currentTarget.files?.[0];
        event.currentTarget.value = "";
        if (file) {
          setAttachment(file);
          setIsDrawerOpen(false);
        }
      }} />
      {actions?.quote && <div className="flex w-full items-center gap-3 px-2 pt-1">
        <QuotePreview quote={actions.quote} />
        <button type="button" aria-label="Cancel reply" className="grid size-9 shrink-0 place-items-center rounded-full text-white/70 hover:bg-white/10" onClick={actions.clear}><XIcon size={18} /></button>
      </div>}
      {attachment ? (
        <div className="flex items-center w-full gap-3 text-sm text-white">
          <span className="min-w-0 truncate" title={attachment.name}>{attachment.name}</span>
          <button type="button" disabled={transferState !== "idle"} className="shrink-0 text-white/70" onClick={() => {
            setAttachment(null);
            setTransferError(null);
          }}>Remove</button>
          {transferState === "sending" ? <span role="status">Sending…</span> : null}
        </div>
      ) : null}
      {transferError ? <p role="alert" className="w-full text-sm text-red-300">{transferError}</p> : null}
      {!isRecording ? (
        <div
          className="relative h-11 shrink-0 motion-reduce:transition-none"
          style={{ width: isDrawerOpen ? 140 : 44, zIndex: 1, transition: "width 250ms ease-out" }}
        >
          <button
            type="button"
            aria-label={isDrawerOpen ? "Close attachments" : "Open attachments"}
            aria-expanded={isDrawerOpen}
            className="composer-action-button absolute left-0 top-0 grid size-11 cursor-pointer place-items-center overflow-hidden rounded-full bg-raised text-white"
            style={{ zIndex: 1 }}
            onClick={() => setIsDrawerOpen((open) => !open)}
          >
            <PlusIcon size={24} className="transition-transform motion-reduce:transition-none" style={{ transform: `rotate(${isDrawerOpen ? 45 : 0}deg)` }} />
          </button>
          <div
            className={`absolute z-20 size-6 motion-reduce:transition-none ${isDrawerOpen ? "opacity-100" : "opacity-0"} ${isDrawerReady ? "" : "pointer-events-none"}`}
            style={{ left: 52, top: "50%", transform: `translate(${isDrawerOpen ? 0 : -42}px, -50%)`, transition: "transform 250ms ease-out, opacity 150ms ease-out" }}
            onMouseEnter={() => {
              if (isDrawerReady) setIsAttachmentDrawerOpen(true);
            }}
            onMouseLeave={() => setIsAttachmentDrawerOpen(false)}
            onFocus={() => {
              if (isDrawerReady) setIsAttachmentDrawerOpen(true);
            }}
            onBlur={(event) => {
              if (!event.currentTarget.contains(event.relatedTarget)) setIsAttachmentDrawerOpen(false);
            }}
          >
            <span
              aria-hidden="true"
              className={`absolute ${isAttachmentDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -90, left: -10, width: 44, height: 82, borderRadius: 999, backgroundColor: "#242626", opacity: isAttachmentDrawerOpen ? 1 : 0, transform: `scaleY(${isAttachmentDrawerOpen ? 1 : 0})`, transformOrigin: "bottom", transition: "transform 150ms ease-out, opacity 75ms ease-out" }}
            />
            <span
              aria-hidden="true"
              className={`absolute ${isAttachmentDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -8, left: -10, width: 44, height: 12 }}
            />
            <span
              aria-hidden="true"
              className={`absolute ${isDrawerReady ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -18, left: -17, width: 22, height: 24, borderRadius: 999 }}
            />
            <button type="button" aria-label="Attach file" aria-expanded={isAttachmentDrawerOpen} tabIndex={isDrawerReady ? 0 : -1} className="absolute z-20 grid size-6 cursor-pointer place-items-center bg-transparent" style={{ backgroundColor: "transparent" }} disabled={transferState !== "idle"} onClick={() => void selectAttachment()}>
              <PaperclipIcon aria-hidden className="text-secondary" size={24} />
            </button>
            <button
              type="button"
              aria-label="Attach contact"
              tabIndex={isDrawerOpen ? 0 : -1}
              className={`absolute z-10 grid h-6 cursor-pointer place-items-center bg-transparent ${isAttachmentDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -77, left: -10, width: 44, backgroundColor: "transparent", opacity: isAttachmentDrawerOpen ? 1 : 0, transform: `translateY(${isAttachmentDrawerOpen ? 0 : 8}px)`, transition: "transform 250ms ease-out, opacity 150ms ease-out" }}
            >
              <UserIcon aria-hidden className="text-secondary" size={18} />
            </button>
            <button
              type="button"
              aria-label="Attach photo"
              disabled={transferState !== "idle"}
              onClick={() => void selectAttachment(true)}
              tabIndex={isDrawerOpen ? 0 : -1}
              className={`absolute z-10 grid h-6 cursor-pointer place-items-center bg-transparent ${isAttachmentDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -45, left: -10, width: 44, backgroundColor: "transparent", opacity: isAttachmentDrawerOpen ? 1 : 0, transform: `translateY(${isAttachmentDrawerOpen ? 0 : 8}px)`, transition: "transform 250ms ease-out, opacity 150ms ease-out" }}
            >
              <CameraIcon aria-hidden className="text-secondary" size={18} />
            </button>
          </div>
          <div
            className={`absolute z-20 size-6 motion-reduce:transition-none ${isDrawerOpen ? "opacity-100" : "opacity-0"} ${isDrawerReady ? "" : "pointer-events-none"}`}
            style={{ left: 84, top: "50%", transform: `translate(${isDrawerOpen ? 0 : -42}px, -50%)`, transition: "transform 250ms ease-out, opacity 150ms ease-out" }}
            onMouseEnter={() => {
              if (isDrawerReady) setIsMediaDrawerOpen(true);
            }}
            onMouseLeave={() => setIsMediaDrawerOpen(false)}
            onFocus={() => {
              if (isDrawerReady) setIsMediaDrawerOpen(true);
            }}
            onBlur={(event) => {
              if (!event.currentTarget.contains(event.relatedTarget)) setIsMediaDrawerOpen(false);
            }}
          >
            <span
              aria-hidden="true"
              className={`absolute ${isMediaDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -90, left: -10, width: 44, height: 82, borderRadius: 999, backgroundColor: "#242626", opacity: isMediaDrawerOpen ? 1 : 0, transform: `scaleY(${isMediaDrawerOpen ? 1 : 0})`, transformOrigin: "bottom", transition: "transform 150ms ease-out, opacity 75ms ease-out" }}
            />
            <span
              aria-hidden="true"
              className={`absolute ${isMediaDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -8, left: -10, width: 44, height: 12 }}
            />
            <span
              aria-hidden="true"
              className={`absolute ${isDrawerReady ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -18, left: -15, width: 22, height: 24, borderRadius: 999 }}
            />
            <button type="button" aria-label="Add media" aria-expanded={isMediaDrawerOpen} tabIndex={isDrawerReady ? 0 : -1} className="absolute z-20 grid size-6 cursor-pointer place-items-center bg-transparent" style={{ backgroundColor: "transparent" }}>
              <PlusCircleIcon aria-hidden className="text-secondary" size={24} />
            </button>
            <button
              type="button"
              aria-label="Create poll"
              tabIndex={isDrawerOpen ? 0 : -1}
              className={`absolute z-10 grid h-6 cursor-pointer place-items-center bg-transparent ${isMediaDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -77, left: -10, width: 44, backgroundColor: "transparent", opacity: isMediaDrawerOpen ? 1 : 0, transform: `translateY(${isMediaDrawerOpen ? 0 : 8}px)`, transition: "transform 250ms ease-out, opacity 150ms ease-out" }}
            >
              <svg aria-hidden="true" width="24" height="24" viewBox="0 0 960 960" fill="#8a8a92">
                <rect x="160" y="640" width="320" height="160" rx="80" />
                <rect x="160" y="400" width="640" height="160" rx="80" />
                <rect x="160" y="160" width="440" height="160" rx="80" />
              </svg>
            </button>
            <button
              type="button"
              aria-label="Add event"
              tabIndex={isDrawerOpen ? 0 : -1}
              className={`absolute z-10 grid h-6 cursor-pointer place-items-center bg-transparent ${isMediaDrawerOpen ? "pointer-events-auto" : "pointer-events-none"}`}
              style={{ top: -45, left: -10, width: 44, backgroundColor: "transparent", opacity: isMediaDrawerOpen ? 1 : 0, transform: `translateY(${isMediaDrawerOpen ? 0 : 8}px)`, transition: "transform 250ms ease-out, opacity 150ms ease-out" }}
            >
              <CalendarBlankIcon aria-hidden className="text-secondary" size={18} />
            </button>
          </div>
          <button
            type="button"
            aria-label="Send later"
            tabIndex={isDrawerOpen ? 0 : -1}
            className={`absolute grid size-6 cursor-pointer place-items-center motion-reduce:transition-none ${isDrawerOpen ? "opacity-100" : "pointer-events-none opacity-0"}`}
            style={{ left: 116, top: "50%", backgroundColor: "transparent", transform: `translate(${isDrawerOpen ? 0 : -42}px, -50%)`, transition: "transform 250ms ease-out, opacity 150ms ease-out" }}
          >
            <svg aria-hidden="true" width="24" height="24" viewBox="0 -960 960 960" fill="#8a8a92">
              <path transform="translate(960 0) scale(-1 1)" d="M480-120q-138 0-240.5-91.5T122-440h82q14 104 92.5 172T480-200q117 0 198.5-81.5T760-480q0-117-81.5-198.5T480-760q-69 0-129 32t-101 88h110v80H120v-240h80v94q51-64 124.5-99T480-840q75 0 140.5 28.5t114 77q48.5 48.5 77 114T840-480q0 75-28.5 140.5t-77 114q-48.5 48.5-114 77T480-120Zm112-192L440-464v-216h80v184l128 128-56 56Z" />
            </svg>
          </button>
        </div>
      ) : null}
      {isRecording ? (
        <div className={`voice-recording-pill flex h-11 min-w-0 flex-1 items-center gap-2 rounded-full border-2 bg-[#202223] px-2 text-white sm:gap-3 ${paused ? "is-paused" : "is-recording"}`}>
          {paused ? (
            <button type="button" aria-label={isPlaying ? "Pause playback" : "Play recording"} className="grid size-8 shrink-0 place-items-center rounded-full bg-transparent" onClick={() => setIsPlaying((playing) => !playing)}>
              {isPlaying ? <PauseIcon aria-hidden size={22} /> : <PlayIcon aria-hidden size={22} />}
            </button>
          ) : (
            <span className="grid size-8 shrink-0 place-items-center" aria-hidden="true">
              <span className="size-2.5 rounded-full bg-[#ff7f96]" />
            </span>
          )}
          {paused ? (
            <div className="flex min-w-10 flex-1 items-center gap-1.5" aria-hidden="true">
              <span className="size-3 shrink-0 rounded-full bg-[#00a884]" />
              <span className={`voice-playback-track h-0.5 flex-1 overflow-hidden rounded-full bg-white/15 ${isPlaying ? "is-playing" : ""}`} />
            </div>
          ) : (
            <span className="voice-wave min-w-10 flex-1" aria-hidden="true" />
          )}
          <span className="shrink-0 text-base tabular-nums">{formattedTime}</span>

          <button
            type="button"
            aria-label={paused ? "Resume recording" : "Pause recording"}
            className="grid size-9 shrink-0 place-items-center rounded-full bg-transparent text-[#ff7f96]"
            onClick={() => {
              setRecordingState(paused ? "recording" : "paused");
              setIsPlaying(false);
            }}
          >
            {paused ? <RecordIcon aria-hidden size={22} /> : <PauseIcon aria-hidden size={22} />}
          </button>
          <button
            type="button"
            aria-label={viewOnce ? "Disable view once" : "Enable view once"}
            aria-pressed={viewOnce}
            className="grid size-9 shrink-0 place-items-center rounded-full bg-transparent"
            onClick={() => setViewOnce((enabled) => !enabled)}
          >
            <span
              aria-hidden="true"
              className="size-8 bg-contain bg-center bg-no-repeat"
              style={{ backgroundImage: `url('${viewOnce ? "/view-once-on-nobg.svg" : "/view-once-off-nobg.svg"}')` }}
            />
          </button>
          <button type="button" aria-label="Discard recording" className="voice-discard-button grid size-9 shrink-0 place-items-center overflow-hidden rounded-full bg-transparent" onClick={discardRecording}>
            <TrashIcon aria-hidden size={22} />
          </button>
        </div>
      ) : (
        <ComposerInput value={messageText} members={group?.contacts} self={profile.id}
          onChange={(text, ranges) => { setMessageText(text); setMentions(ranges); }} readOnly={transferState === "sending"} />
      )}
      <button
        type={canSubmit ? "submit" : "button"}
        disabled={!canUseWhatsApp || transferState !== "idle"}
        aria-label={isRecording ? "Send voice message" : canSubmit ? "Send message" : "Record voice message"}
        className={`composer-action-button relative my-0.5 grid size-10 shrink-0 place-items-center overflow-hidden rounded-full transition-colors duration-200 ${isRecording || canSubmit ? "is-send" : "bg-raised text-white"}`}
        onClick={!isRecording && !canSubmit ? () => {
          setRecordingSeconds(0);
          setRecordingState("recording");
        } : undefined}
      >
        {canSubmit || isRecording ? <PaperPlaneRightIcon size={21} /> : <MicrophoneIcon size={23} />}
      </button>
    </form>
  );
}

export default function CurrentChat() {
  const [scrollToBottomRequest, setScrollToBottomRequest] = useState(0);
  const [searchOpen, setSearchOpen] = useState(false);
  const [infoOpen, setInfoOpen] = useState(false);
  const {
    chatId,
    contact,
    group,
    messages,
    isLoading,
    error,
    hasMoreMessages,
    hasNewerMessages,
    loadNewerMessages,
    unreadCount,
    unreadAnchorMessageId,
    loadCurrentChat,
    sendMessage,
    canUseWhatsApp,
    loadOlderMessages,
    markVisibleMessagesRead,
  } = useCurrentChat();
  const { chats: { complete } } = useChats();
  const { profile: { blueTickEnabled, id: userId } } = useProfile();
  const { getContact } = useContacts();
  const openMentionedChat = useCallback((jid: string) => {
    const normalizedJid = normalizeJid(jid);
    const mentionedContact = Object.values(group?.contacts ?? {}).find((candidate) =>
      candidate && [candidate.id, candidate.phoneJid, candidate.lidJid]
        .some((alias) => alias && normalizeJid(alias) === normalizedJid)
    ) ?? getContact(jid);
    const directChat = findDirectChat(complete, jid, mentionedContact);
    const targetJid = mentionedContact?.phoneJid || jid;
    const targetContact = mentionedContact ?? {
      id: targetJid,
      displayName: resolveContactDisplayName({ jid: targetJid }),
      contactAvatar: "",
      statusMessage: "",
    };
    loadCurrentChat({
      chatId: directChat?.id ?? targetJid,
      page: 0,
      unreadCount: directChat?.unreadCount ?? 0,
      contact: targetContact,
      group: null,
    });
  }, [complete, group?.contacts, getContact, loadCurrentChat]);

  useEffect(() => {
    if (!chatId) return;
    const closeChatOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || document.querySelector('[role="menu"]:popover-open')) return;
      if (event.target instanceof Element && event.target.closest('[role="menu"], [role="dialog"], [aria-modal="true"]')) return;
      if (searchOpen || infoOpen) {
        setSearchOpen(false);
        event.preventDefault();
        setInfoOpen(false);
        return;
      }
      loadCurrentChat({ chatId: null });
    };
    document.addEventListener("keydown", closeChatOnEscape);
    return () => document.removeEventListener("keydown", closeChatOnEscape);
  }, [chatId, searchOpen, infoOpen, loadCurrentChat]);
  if (!chatId) {
    return (
      <section className="flex h-full w-full flex-col items-center justify-center gap-4 bg-rail px-6 text-center text-white">
        <svg aria-hidden="true" className="mb-3 w-40 text-secondary" viewBox="0 0 160 106" fill="none" stroke="currentColor" strokeWidth="3" strokeLinejoin="round">
          <rect x="22" y="8" width="116" height="80" rx="6" />
          <path d="M9 88h142l-6 8H15z" />
          <path className="text-accent" d="M61 65l3-10a19 19 0 1 1 7 8zM72 46l6 6 11-12" strokeLinecap="round" />
        </svg>
        <h1 className="text-[32px] font-light">WaTauri</h1>
        <p className="text-sm text-secondary">Select a chat to start messaging</p>
      </section>
    );
  }
  const cannotSend = complete.some((chat) => chat.id === chatId && chat.group && !chat.canSend);

  return (
    <section className="flex h-full min-h-0 w-full flex-col overflow-hidden">
      <MediaSelection chatId={chatId} header={start => <ContactHeader
        onSelectMedia={start}
        infoOpen={infoOpen}
        searching={searchOpen}
        onSearch={() => { setInfoOpen(false); setSearchOpen(open => !open); }}
        onToggleInfo={() => { setSearchOpen(false); setInfoOpen(open => !open); }}
      />}>
      <div className="@container relative flex min-h-0 flex-1 overflow-hidden">
        <div className={`relative flex min-h-0 min-w-0 flex-1 flex-col items-center justify-end bg-panel bg-[url('/background.webp')] bg-repeat bg-[length:594px_auto] ${infoOpen || searchOpen ? "@max-[700px]:invisible" : ""}`}>
          <MessageActions key={chatId} chat={chatId} canSend={!cannotSend && canUseWhatsApp}>
            <MessageList
              key={`messages:${chatId}`}
              chatId={chatId}
              messages={messages}
              contacts={group?.contacts}
              isGroup={Boolean(group)}
              blueTickEnabled={blueTickEnabled}
              isLoading={isLoading}
              error={error}
              hasMoreMessages={hasMoreMessages}
              hasNewerMessages={hasNewerMessages}
              loadNewerMessages={loadNewerMessages}
              loadOlderMessages={loadOlderMessages}
              markVisibleMessagesRead={markVisibleMessagesRead}
              onOpenMention={openMentionedChat}
              unreadCount={unreadCount}
              unreadAnchorMessageId={unreadAnchorMessageId}
              scrollToBottomRequest={scrollToBottomRequest}
            />
            <ComposerSlot>
            {cannotSend ? (
              <div className="z-30 w-full px-4 pb-2 pt-2">
                <p className="rounded-full bg-raised px-4 py-3 text-center text-sm text-white/55" role="status">You don&apos;t have permission to send a message</p>
              </div>
            ) : (
              <Composer
                key={`composer:${chatId}`}
                chatId={chatId}
                sendMessage={sendMessage}
                canUseWhatsApp={canUseWhatsApp}
                onSent={() => setScrollToBottomRequest((request) => request + 1)}
              />
            )}
            </ComposerSlot>
          </MessageActions>
        </div>
        {searchOpen && <ChatSearch key={chatId} chatId={chatId} close={() => setSearchOpen(false)} />}
        {infoOpen ? (
          <ChatInfoPanel
            key={chatId}
            chatId={chatId}
            contact={contact}
            group={group}
            messages={messages}
            userId={userId}
          />
        ) : null}
      </div>
      </MediaSelection>
    </section>
  );
}
