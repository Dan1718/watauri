import {
  createContext,
  PropsWithChildren,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { BackendChat, BackendMessage, BackendUser, listBackendChats, loadGroupChat, setBackendChatPinned, setBackendChatMuted } from "../backend";
import { getDisplayNameFromJid, normalizeJid } from "../utils";
import { useChatPollingActive } from "../hooks/use-chat-polling-active";
import { useRealtime } from "./realtime-provider";

export enum Filters {
  ALL = "all",
  UNREAD = "unread",
  FAVORITES = "favorites",
  GROUPS = "groups",
}

export type ReactionType = {
  emoji: string;
  count: number;
};

export type Message = {
  quote?: BackendMessage["quote"];
  id: string;
  clientSendId?: string;
  contactId: string;
  message: string;
  timestamp: number | string;
  isSentFromUser: boolean;
  read?: boolean;
  unread?: boolean;
  sent?: boolean;
  delivered?: boolean;
  pending?: boolean;
  ownReaction?: string;
  reactions?: ReactionType[];
  mediaType?: string;
  attachmentName?: string;
  chatJid?: string;
  mentionedJids?: string[];
};

export type Chat = {
  id: string;
  contactId: string | string[];
  groupName?: string;
  groupAvatar?: string;
  participants?: BackendUser[];
  unreadCount: number;
  read: boolean;
  group: boolean;
  favorite: boolean;
  archived: boolean;
  pinned: boolean;
  pinChangedAt?: number;
  muted: boolean;
  unreadReminder?: boolean;
  canSend: boolean;
  messages: Message[];
};

export type Chats = {
  complete: Chat[];
  filtered: Chat[];
  isLoading: boolean;
  error: string | null;
};

export const ChatsContext = createContext<
  | undefined
  | {
      filter: string;
      updateFilter: (filter: string) => void;
      search: string;
      updateSearch: (query: string) => void;
      setChatUnreadCount: (chatId: string, unreadCount: number) => void;
      setChatPinned: (chatId: string, pinned: boolean) => Promise<void>;
      setChatMuted: (chatId: string, muted: boolean) => Promise<void>;
      setChatArchived: (chatId: string, archived: boolean) => void;
      setOpenGroup: (id: string | null) => void;
      chats: Chats;
    }
>(undefined);

function getDirectContactId(chat: BackendChat) {
  return chat.participants?.find((participant) => participant.id !== "me")?.id ?? chat.id;
}

function toMessage(message: BackendMessage, fallbackContactId: string): Message {
  const isFromMe = Boolean(message.isFromMe);
  return {
    id: message.id,
    contactId: isFromMe ? fallbackContactId : normalizeJid(message.senderId),
    message: message.text,
    timestamp: message.timestamp,
    isSentFromUser: isFromMe,
    sent: message.status !== "pending",
    delivered: message.status === "delivered" || message.status === "read",
    read: message.status === "read",
    unread: message.unread,
    pending: message.status === "pending",
    mediaType: message.mediaType,
    attachmentName: message.attachmentName,
    chatJid: message.chatJid,
    mentionedJids: message.mentionedJids ?? [],
  };
}

function sameMessage(a: Message, b: Message) {
  return a.id === b.id && a.contactId === b.contactId && a.message === b.message &&
    a.timestamp === b.timestamp && a.isSentFromUser === b.isSentFromUser &&
    a.read === b.read && a.sent === b.sent && a.delivered === b.delivered &&
    a.pending === b.pending &&
    a.mediaType === b.mediaType && a.attachmentName === b.attachmentName && a.chatJid === b.chatJid &&
    a.mentionedJids?.length === b.mentionedJids?.length &&
    (a.mentionedJids ?? []).every((jid, index) => jid === b.mentionedJids?.[index]);
}

function sameChat(a: Chat, b: Chat) {
  const contactsEqual = typeof a.contactId === "string"
    ? a.contactId === b.contactId
    : Array.isArray(b.contactId) && a.contactId.length === b.contactId.length &&
      a.contactId.every((id, index) => id === b.contactId[index]);
  const participantsEqual = a.participants?.length === b.participants?.length &&
    a.participants?.every((participant, index) => {
      const other = b.participants?.[index];
      return participant.id === other?.id && participant.name === other?.name &&
        participant.pushName === other?.pushName && participant.avatar === other?.avatar && participant.status === other?.status &&
        participant.phoneNumber === other?.phoneNumber && participant.phoneJid === other?.phoneJid &&
        participant.lidJid === other?.lidJid && participant.isSaved === other?.isSaved &&
        participant.rank === other?.rank;
    });
  return a.id === b.id && contactsEqual && participantsEqual && a.groupName === b.groupName &&
    a.groupAvatar === b.groupAvatar && a.unreadCount === b.unreadCount &&
    a.read === b.read && a.group === b.group &&
    a.favorite === b.favorite && a.archived === b.archived &&
    a.pinned === b.pinned && a.pinChangedAt === b.pinChangedAt && a.muted === b.muted && a.unreadReminder === b.unreadReminder && a.canSend === b.canSend &&
    a.messages.length === b.messages.length &&
    a.messages.every((message, index) => sameMessage(message, b.messages[index]));
}

export function mergeChats(previous: Chat[], incoming: Chat[]) {
  const previousById = new Map(previous.map((chat) => [chat.id, chat]));
  const merged = incoming.map((chat) => {
    const existing = previousById.get(chat.id);
    return existing && (existing === chat || sameChat(existing, chat)) ? existing : chat;
  });
  return merged.length === previous.length && merged.every((chat, index) => chat === previous[index])
    ? previous
    : merged;
}

export function mergeChatUpdates(previous: Chat[], updates: Chat[], ids: string[]) {
  if (!ids.length) return mergeChats(previous, updates);
  const changed = new Map(updates.map(chat => [chat.id, chat]));
  const requested = new Set(ids);
  const next = previous.flatMap(chat => {
    const replacement = changed.get(chat.id);
    changed.delete(chat.id);
    return replacement ? [replacement] : requested.has(chat.id) ? [] : [chat];
  });
  next.push(...changed.values());
  const time = (chat: Chat) => {
    const timestamp = chat.messages[0]?.timestamp;
    return typeof timestamp === "number" ? timestamp : Date.parse(timestamp ?? "") || 0;
  };
  return mergeChats(previous, next.sort((a, b) => {
    if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
    if (!a.pinned) return time(b) - time(a);
    return (b.pinChangedAt ?? 0) - (a.pinChangedAt ?? 0) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
  }));
}

function toChat(chat: BackendChat): Chat {
  const directContactId = getDirectContactId(chat);
  const participants = chat.participants ?? [];
  const contactId = chat.isGroup
    ? participants.map((participant) => participant.id)
    : directContactId;

  return {
    id: chat.id,
    contactId,
    groupName: chat.name || (chat.isGroup ? getDisplayNameFromJid(chat.id) : undefined),
    groupAvatar: chat.avatar,
    participants,
    unreadCount: chat.unreadCount,
    read: chat.unreadCount === 0,
    group: chat.isGroup,
    favorite: Boolean(chat.isStarred),
    archived: chat.isArchived,
    pinned: chat.isPinned,
    pinChangedAt: chat.pinChangedAt,
    muted: chat.isMuted,
    unreadReminder: chat.unreadReminder,
    canSend: chat.canSend,
    messages: chat.lastMessage
      ? [toMessage(chat.lastMessage, chat.isGroup ? "me" : directContactId)]
      : [],
  };
}

export default function ChatsProvider({ children }: PropsWithChildren) {
  const [filter, setFilter] = useState<Filters>(Filters.ALL);
  const [search, setSearch] = useState<string>("");
  const [chatState, setChatState] = useState<Omit<Chats, "filtered">>({
    complete: [],
    isLoading: false,
    error: null,
  });
  const pollingActive = useChatPollingActive();
  const realtime = useRealtime();
  const loadedRef = useRef(false);
  const fetchInFlightRef = useRef(false);
  const pending = useRef(new Set<string>());
  const [openGroup, setOpenGroup] = useState<string | null>(null);
  const [detail, setDetail] = useState<Chat | null>(null);

  useEffect(() => {
    if (!openGroup) {
      setDetail(null);
      return;
    }
    let controller: AbortController;
    const refresh = () => {
      controller?.abort();
      controller = new AbortController();
      const { signal } = controller;
      void loadGroupChat(openGroup, signal).then(rows => {
        if (!signal.aborted) setDetail(rows.length ? toChat(rows[0]) : null);
      }).catch(error => {
        if (!signal.aborted) console.error("Failed to load group participants", error);
      });
    };
    refresh();
    const unsubscribe = realtime.subscribe(event => {
      if (event.type === "resync" || event.type === "connected" ||
          (event.type === "chat" && (!event.chatId || event.chatId === openGroup))) refresh();
    });
    return () => { controller.abort(); unsubscribe(); };
  }, [openGroup, realtime.subscribe]);
  const readRevisionRef = useRef(new Map<string, number>());
  const unreadCountsRef = useRef(new Map<string, number>());
  const archivedOverridesRef = useRef(new Map<string, boolean>());

  const updateFilter = useCallback((filter: string) => {
    setFilter(filter as Filters);
  }, []);

  const updateSearch = useCallback((query: string) => {
    setSearch(query);
  }, []);

  const setChatUnreadCount = useCallback((chatId: string, unreadCount: number) => {
    readRevisionRef.current.set(chatId, (readRevisionRef.current.get(chatId) ?? 0) + 1);
    unreadCountsRef.current.set(chatId, unreadCount);
    setChatState((prev) => ({
      ...prev,
      complete: prev.complete.map((chat) => chat.id === chatId
        ? { ...chat, unreadCount, read: unreadCount === 0 }
        : chat),
    }));
  }, []);

  const setChatArchived = useCallback((chatId: string, archived: boolean) => {
    archivedOverridesRef.current.set(chatId, archived);
    setChatState((prev) => ({
      ...prev,
      complete: prev.complete.map((chat) => chat.id === chatId ? { ...chat, archived } : chat),
    }));
  }, []);

  const drainUpdates = useCallback(async function drain() {
    // An unscoped invalidation supersedes any queued individual updates.
    if (fetchInFlightRef.current) return;
    const ids = pending.current.has("") || pending.current.size > 200 ? [] : [...pending.current];
    pending.current.clear();
    fetchInFlightRef.current = true;
    const readRevisions = new Map(readRevisionRef.current);
    if (!loadedRef.current) {
      setChatState((prev) => ({ ...prev, isLoading: true }));
    }
    try {
      const data = (await listBackendChats(ids)).map(toChat).map((chat) => {
        // Ignore counts from a poll started before a successful read batch.
        if (readRevisions.get(chat.id) !== readRevisionRef.current.get(chat.id)) {
          chat = { ...chat, unreadCount: unreadCountsRef.current.get(chat.id) ?? chat.unreadCount };
          chat.read = chat.unreadCount === 0;
        }
        const archived = archivedOverridesRef.current.get(chat.id);
        return archived === undefined ? chat : { ...chat, archived };
      });
      loadedRef.current = true;
      setChatState((prev) => {
        const complete = mergeChatUpdates(prev.complete, data, ids);
        if (complete === prev.complete && !prev.isLoading && prev.error === null) return prev;
        return { complete, isLoading: false, error: null };
      });
    } catch (error) {
      setChatState((prev) => ({
        ...prev,
        isLoading: false,
        error: error instanceof Error ? error.message : "Failed to load chats",
      }));
    } finally {
      fetchInFlightRef.current = false;
      if (pending.current.size) {
        void drain();
      }
    }
  }, []);

  const fetchChats = useCallback((id?: string) => {
    pending.current.add(loadedRef.current ? id ?? "" : "");
    return drainUpdates();
  }, [drainUpdates]);

  const setChatPinned = useCallback(async (chatId: string, pinned: boolean) => {
    await setBackendChatPinned(chatId, pinned);
    await fetchChats(chatId);
  }, [fetchChats]);

  const setChatMuted = useCallback(async (chatId: string, muted: boolean) => {
    await setBackendChatMuted(chatId, muted);
    await fetchChats(chatId);
  }, [fetchChats]);

  useEffect(() => {
    if (pollingActive) void fetchChats();
  }, [fetchChats, pollingActive]);

  useEffect(() => realtime.subscribe((event) => {
    if (["connected", "message", "receipt", "chat", "resync"].includes(event.type)) {
      void fetchChats(event.chatId);
    }
  }), [fetchChats, realtime.subscribe]);

  const complete = useMemo(() => {
    if (!detail || detail.id !== openGroup) return chatState.complete;
    return chatState.complete.map(chat => chat.id === openGroup
      ? { ...chat, participants: detail.participants, contactId: detail.contactId } : chat);
  }, [chatState.complete, detail, openGroup]);
  const filtered = useMemo(() => complete.filter((chat) => {
    if (filter === Filters.UNREAD && chat.read && !chat.unreadReminder) return false;
    if (filter === Filters.FAVORITES && !chat.favorite) return false;
    if (filter === Filters.GROUPS && !chat.group) return false;
    return true;
  }), [filter, complete]);
  const chats = useMemo(() => ({ ...chatState, complete, filtered }), [chatState, complete, filtered]);
  const value = useMemo(
    () => ({ chats, setOpenGroup, filter, search, updateFilter, updateSearch, setChatArchived, setChatPinned, setChatMuted, setChatUnreadCount }),
    [chats, filter, search, updateFilter, updateSearch, setChatArchived, setChatPinned, setChatMuted, setChatUnreadCount]
  );

  return (
    <ChatsContext.Provider
      value={value}
    >
      {children}
    </ChatsContext.Provider>
  );
}
