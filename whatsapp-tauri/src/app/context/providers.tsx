"use client";

import { createContext, PropsWithChildren, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { API_BASE, BackendChat, BackendMessage, BackendUser, GroupMention, getBackendProfile, listBackendChats, listBackendContacts, loadGroupChat, saveReceiptPreference, setBackendChatArchived, setBackendChatMuted, setBackendChatPinned } from "../backend";
import { contactAliasKey, contactMatches, createContactLookup, deepEqual, getDisplayNameFromJid, normalizeJid, resolveContactDisplayName, toMs, useRequiredContext } from "../utils";

const TOP_TABS = ["chats", "status", "channels", "communities"];
export const TabContext = createContext<undefined | { selectedTab: string; selectTab: (tab: string) => void; topTabs: string[] }>(undefined);
export const useTab = () => useRequiredContext(TabContext, "useTab");

export function useChatPollingActive() {
  const { selectedTab } = useTab();
  const [visible, setVisible] = useState(() => typeof document === "undefined" || document.visibilityState === "visible");
  useEffect(() => {
    const update = () => setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", update);
    return () => document.removeEventListener("visibilitychange", update);
  }, []);
  return selectedTab === "chats" && visible;
}

export function TabProvider({ children }: PropsWithChildren) {
  const [selectedTab, setSelectedTab] = useState("chats");
  return <TabContext.Provider value={useMemo(() => ({ selectedTab, selectTab: setSelectedTab, topTabs: TOP_TABS }), [selectedTab])}>{children}</TabContext.Provider>;
}

export type Profile = { id: string; name: string; blueTickEnabled: boolean; readReceiptsEnabled: boolean; avatarUrl: string };
export const ProfileContext = createContext<undefined | { profile: Profile; isLoading: boolean; savingReceipts?: boolean; receiptError?: string; setReadReceiptsEnabled: (enabled: boolean) => void }>(undefined);
export const useProfile = () => useRequiredContext(ProfileContext, "useProfile");
const READ_RECEIPTS_KEY = "read-receipts-enabled";
const FALLBACK_PROFILE: Profile = { id: "me", name: "Me", blueTickEnabled: true, readReceiptsEnabled: true, avatarUrl: "" };

export function ProfileProvider({ children }: PropsWithChildren) {
  const [profile, setProfile] = useState(FALLBACK_PROFILE), [isLoading, setIsLoading] = useState(true);
  const [savingReceipts, setSavingReceipts] = useState(true), [receiptError, setReceiptError] = useState("");
  const setReadReceiptsEnabled = useCallback(async (enabled: boolean) => {
    setSavingReceipts(true); setReceiptError("");
    try { await saveReceiptPreference(enabled); localStorage.setItem(READ_RECEIPTS_KEY, String(enabled)); setProfile((c) => ({ ...c, readReceiptsEnabled: enabled })); }
    catch { setReceiptError("Could not save read receipt settings. Please try again."); }
    finally { setSavingReceipts(false); }
  }, []);
  useEffect(() => {
    const enabled = localStorage.getItem(READ_RECEIPTS_KEY) !== "false";
    setProfile((c) => ({ ...c, readReceiptsEnabled: enabled }));
    const controller = new AbortController();
    getBackendProfile(controller.signal)
      .then(({ id, pushName, readReceiptsEnabled }) => {
        if (controller.signal.aborted) return;
        setProfile((c) => ({ ...c, id: id || FALLBACK_PROFILE.id, name: pushName || FALLBACK_PROFILE.name }));
        setIsLoading(false);
        if (readReceiptsEnabled === enabled) setSavingReceipts(false);
        else void setReadReceiptsEnabled(enabled);
      })
      .catch(() => {
        if (!controller.signal.aborted) {
          setIsLoading(false);
          void setReadReceiptsEnabled(enabled);
        }
      });
    return () => controller.abort();
  }, [setReadReceiptsEnabled]);
  return <ProfileContext.Provider value={useMemo(() => ({ profile, isLoading, savingReceipts, receiptError, setReadReceiptsEnabled }), [profile, isLoading, savingReceipts, receiptError, setReadReceiptsEnabled])}>{children}</ProfileContext.Provider>;
}

export type RealtimeNotification = {
  type: "message" | "receipt" | "chat" | "contact" | "sync" | "resync" | "connected" | "auth";
  scope?: string;
  chatId?: string; messageIds?: string[]; clientSendId?: string; progress?: number; syncType?: string;
  syncState?: "running" | "completed" | "disconnected" | "logged_out" | "reset";
  metrics?: { processed: number; elapsedSeconds: number; messagesPerSecond: number };
  auth?: { status: string; qr: string; paired: boolean; error: string };
};
export const RealtimeContext = createContext<{ connected: boolean; historySync: RealtimeNotification | null; subscribe: (l: (e: RealtimeNotification) => void) => () => void } | undefined>(undefined);
export const useRealtime = () => useRequiredContext(RealtimeContext, "useRealtime");
const EVENT_TYPES: RealtimeNotification["type"][] = ["message", "receipt", "chat", "contact", "sync", "resync", "auth"];

function selectActiveSync(active: Map<string, RealtimeNotification>): RealtimeNotification | undefined {
  const offline = active.get("offline");
  if (offline) return offline;
  let fallback: RealtimeNotification | undefined, best: RealtimeNotification | undefined;
  for (const ev of active.values()) {
    fallback = ev;
    if ((ev.progress ?? 0) > 0 || (ev.metrics?.processed ?? 0) > 0) best = ev;
  }
  return best ?? fallback;
}

export function RealtimeProvider({ children, onAuthChange, onConnectionChange }: PropsWithChildren<{
  onAuthChange?: (auth: { status: string; qr: string; paired: boolean; error: string }) => void;
  onConnectionChange?: (connected: boolean) => void;
}>) {
  const [connected, setConnected] = useState(false), [historySync, setHistorySync] = useState<RealtimeNotification | null>(null);
  const listenersRef = useRef(new Set<(event: RealtimeNotification) => void>());
  const callbacksRef = useRef({ onAuthChange, onConnectionChange });
  callbacksRef.current = { onAuthChange, onConnectionChange };
  const subscribe = useCallback((l: (e: RealtimeNotification) => void) => { listenersRef.current.add(l); return () => { listenersRef.current.delete(l); }; }, []);
  useEffect(() => {
    if (typeof EventSource === "undefined") return;
    const source = new EventSource(`${API_BASE}/api/events`), active = new Map<string, RealtimeNotification>();
    let completion: ReturnType<typeof setTimeout> | undefined, hadConnected = false;
    const reset = () => { clearTimeout(completion); active.clear(); setHistorySync(null); };
    const notify = (event: RealtimeNotification) => {
      if (event.type === "auth" && event.auth) callbacksRef.current.onAuthChange?.(event.auth);
      if (event.syncState === "reset") reset();
      if (event.type === "sync" && event.syncType) {
        clearTimeout(completion);
        const done = event.syncState === "completed" || (event.progress ?? 0) >= 100;
        if (done || event.syncState === "disconnected" || event.syncState === "logged_out") active.delete(event.syncType);
        else { active.delete(event.syncType); active.set(event.syncType, event); }
        const cur = selectActiveSync(active);
        if (cur) setHistorySync(cur);
        else if (done) { setHistorySync({ ...event, syncState: "completed" }); completion = setTimeout(() => setHistorySync(null), 2500); }
        else setHistorySync(null);
      }
      for (const l of listenersRef.current) l(event);
    };
    source.onopen = () => {
      setConnected(true);
      callbacksRef.current.onConnectionChange?.(true);
      if (hadConnected) notify({ type: "connected" });
      hadConnected = true;
    };
    source.onerror = () => { reset(); setConnected(false); callbacksRef.current.onConnectionChange?.(false); };
    const handlers = EVENT_TYPES.map((type) => { const fn = (m: Event) => { try { notify({ ...(JSON.parse((m as MessageEvent<string>).data) as RealtimeNotification), type }); } catch {} }; source.addEventListener(type, fn); return [type, fn] as const; });
    return () => { clearTimeout(completion); source.close(); callbacksRef.current.onConnectionChange?.(false); for (const [t, fn] of handlers) source.removeEventListener(t, fn); };
  }, []);
  return <RealtimeContext.Provider value={useMemo(() => ({ connected, historySync, subscribe }), [connected, historySync, subscribe])}>{children}</RealtimeContext.Provider>;
}

export type Contact = { id: string; displayName: string; name?: string; pushName?: string; contactAvatar: string; statusMessage: string; phone?: string; phoneJid?: string; lidJid?: string; isSaved?: boolean; typing?: boolean };
export type ContactsContextType = { contacts: Contact[]; dictionary: [string, Contact[]][]; isLoading: boolean; error: string | null; search: string; filterContacts: (search: string) => void; getContact: (id: string) => Contact | undefined };
export const ContactsContext = createContext<ContactsContextType | undefined>(undefined);
export const useContacts = () => useRequiredContext(ContactsContext, "useContacts");

function toContact(u: BackendUser): Contact {
  const phone = u.phoneNumber || (u.id.endsWith("@s.whatsapp.net") ? getDisplayNameFromJid(u.id) : undefined);
  return { id: u.id, displayName: resolveContactDisplayName({ name: u.name, pushName: u.pushName, phoneNumber: phone, jid: u.id }), name: u.name, pushName: u.pushName, contactAvatar: u.avatar ?? "", statusMessage: u.status ?? "", phone, phoneJid: u.phoneJid, lidJid: u.lidJid, isSaved: u.isSaved ?? Boolean(u.name) };
}

export function ContactsProvider({ children }: PropsWithChildren) {
  const { subscribe } = useRealtime(), [contacts, setContacts] = useState<Contact[]>([]), [isLoading, setIsLoading] = useState(false), [error, setError] = useState<string | null>(null), [search, setSearch] = useState("");
  useEffect(() => {
    let active = true, flushTimer: ReturnType<typeof setTimeout> | undefined;
    const pendingIds = new Set<string>();
    const load = async (ids: string[] = []) => {
      if (!ids.length) setIsLoading(true);
      try {
        const data = (await listBackendContacts(ids)).map(toContact);
        if (!active) return;
        if (!ids.length) setContacts(data);
        else if (data.length) {
          setContacts((prev) => {
            const byId = new Map(prev.map((c) => [c.id, c]));
            let changed = false;
            for (const c of data) {
              const existing = byId.get(c.id);
              if (!existing || !deepEqual(existing, c)) { byId.set(c.id, c); changed = true; }
            }
            return changed ? Array.from(byId.values()) : prev;
          });
        }
        setError(null);
      }
      catch (err) { if (active && !ids.length) setError(err instanceof Error ? err.message : "Failed to load contacts"); }
      finally { if (active && !ids.length) setIsLoading(false); }
    };
    const schedule = (id?: string) => {
      pendingIds.add(id ?? "");
      clearTimeout(flushTimer);
      flushTimer = setTimeout(() => {
        const ids = pendingIds.has("") || pendingIds.size > 200 ? [] : [...pendingIds];
        pendingIds.clear();
        void load(ids);
      }, 150);
    };
    void load();
    const unsub = subscribe((e) => { if (e.type === "contact") schedule(e.chatId); });
    return () => { active = false; clearTimeout(flushTimer); unsub(); };
  }, [subscribe]);
  const contactMap = useMemo(() => createContactLookup(contacts), [contacts]);
  const dictionary = useMemo(() => {
    const map = new Map<string, Contact[]>();
    for (const c of contacts.filter(contactMatches(search)).sort((a, b) => a.displayName.localeCompare(b.displayName))) {
      const k = c.displayName.charAt(0).toUpperCase() || "#";
      map.set(k, [...(map.get(k) ?? []), c]);
    }
    return Array.from(map);
  }, [contacts, search]);
  const getContact = useCallback((id: string) => contactMap.get(contactAliasKey(id)), [contactMap]);
  return <ContactsContext.Provider value={useMemo(() => ({ contacts, dictionary, isLoading, error, search, filterContacts: setSearch, getContact }), [contacts, dictionary, isLoading, error, search, getContact])}>{children}</ContactsContext.Provider>;
}

export enum Filters { ALL = "all", UNREAD = "unread", FAVORITES = "favorites", GROUPS = "groups" }
export type ReactionType = { emoji: string; count: number };
export type Message = {
  change?: BackendMessage["change"]; quote?: BackendMessage["quote"]; id: string; clientSendId?: string; contactId: string; message: string;
  timestamp: number | string; isSentFromUser: boolean; read?: boolean; unread?: boolean; sent?: boolean; delivered?: boolean; pending?: boolean;
  ownReaction?: string; reactions?: ReactionType[]; mediaType?: string; attachmentName?: string; chatJid?: string;
  mentionedJids?: string[]; groupMentions?: GroupMention[]; mentionsEveryone?: boolean;
};
export type Chat = {
  id: string; contactId: string | string[]; groupName?: string; groupAvatar?: string; participants?: BackendUser[]; unreadCount: number; read: boolean;
  group: boolean; isMember?: boolean; favorite: boolean; archived: boolean; pinned: boolean; hasPins?: boolean; pinChangedAt?: number; muted: boolean; unreadReminder?: boolean; canSend: boolean; messages: Message[];
};
export type Chats = { complete: Chat[]; filtered: Chat[]; isLoading: boolean; error: string | null };
export const ChatsContext = createContext<undefined | {
  filter: string; updateFilter: (filter: string) => void; search: string; updateSearch: (query: string) => void;
  setChatUnreadCount: (chatId: string, unreadCount: number) => void; setChatPinned: (chatId: string, pinned: boolean) => Promise<void>;
  setChatMuted: (chatId: string, muted: boolean) => Promise<void>; setChatArchived: (chatId: string, archived: boolean) => Promise<void>;
  setOpenGroup: (id: string | null) => void; chats: Chats;
}>(undefined);
export const useChats = () => useRequiredContext(ChatsContext, "useChats");

function groupReactions({ reactions, ownReaction }: BackendMessage) {
  if (!reactions) return ownReaction ? [{ emoji: ownReaction, count: 1 }] : undefined;
  if (!reactions.length) return undefined;
  const counts = new Map<string, number>();
  for (const { emoji } of reactions) counts.set(emoji, (counts.get(emoji) ?? 0) + 1);
  return Array.from(counts, ([emoji, count]) => ({ emoji, count })).sort((a, b) => b.count - a.count);
}

export function toMessage(m: BackendMessage, fallbackContactId: string): Message {
  const isFromMe = Boolean(m.isFromMe), revoked = m.change === "revoke";
  return {
    id: m.id, clientSendId: m.clientSendId, contactId: isFromMe ? fallbackContactId : normalizeJid(m.senderId), change: m.change,
    message: revoked ? (isFromMe ? "You deleted this message" : "This message was deleted") : m.text, timestamp: m.timestamp,
    isSentFromUser: isFromMe, sent: m.status !== "pending", delivered: m.status === "delivered" || m.status === "read",
    read: isFromMe || m.unread === undefined ? m.status === "read" : !m.unread, unread: m.unread, pending: m.status === "pending",
    mediaType: m.mediaType, attachmentName: m.attachmentName, chatJid: m.chatJid, quote: m.quote, mentionedJids: m.mentionedJids ?? [],
    groupMentions: revoked ? undefined : m.groupMentions, mentionsEveryone: revoked ? undefined : m.mentionsEveryone,
    ownReaction: revoked ? undefined : m.ownReaction, reactions: revoked ? undefined : groupReactions(m),
  };
}

export function mergeChats(previous: Chat[], incoming: Chat[]) {
  const prevById = new Map(previous.map((c) => [c.id, c]));
  const merged = incoming.map((c) => { const existing = prevById.get(c.id); return existing && (existing === c || deepEqual(existing, c)) ? existing : c; });
  return merged.length === previous.length && merged.every((c, i) => c === previous[i]) ? previous : merged;
}

export function mergeChatUpdates(previous: Chat[], updates: Chat[], ids: string[]) {
  if (!ids.length) return mergeChats(previous, updates);
  const changed = new Map(updates.map((c) => [c.id, c])), requested = new Set(ids);
  const next = previous.flatMap((c) => { const r = changed.get(c.id); changed.delete(c.id); return r ? [r] : requested.has(c.id) ? [] : [c]; });
  next.push(...changed.values());
  return mergeChats(previous, next.sort((a, b) => a.pinned !== b.pinned ? (a.pinned ? -1 : 1)
    : !a.pinned ? toMs(b.messages[0]?.timestamp) - toMs(a.messages[0]?.timestamp)
    : (b.pinChangedAt ?? 0) - (a.pinChangedAt ?? 0) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)));
}

function toChat(chat: BackendChat): Chat {
  const isGroup = Boolean(chat.isGroup), unreadCount = chat.unreadCount ?? 0;
  const directId = chat.participants?.find((p) => p.id !== "me")?.id ?? chat.id, participants = chat.participants ?? [];
  return {
    id: chat.id, contactId: isGroup ? participants.map((p) => p.id) : directId,
    groupName: chat.name || (isGroup ? getDisplayNameFromJid(chat.id) : undefined), groupAvatar: chat.avatar,
    participants, unreadCount, read: unreadCount === 0, group: isGroup,
    isMember: isGroup ? (chat.isMember ?? !chat.groupMetadata?.isDeleted) : undefined,
    favorite: Boolean(chat.isStarred), archived: Boolean(chat.isArchived), pinned: Boolean(chat.isPinned), hasPins: Boolean(chat.hasPins), pinChangedAt: chat.pinChangedAt,
    muted: Boolean(chat.isMuted), unreadReminder: chat.unreadReminder, canSend: chat.canSend ?? true,
    messages: chat.lastMessage ? [toMessage(chat.lastMessage, isGroup ? "me" : directId)] : [],
  };
}

export function ChatsProvider({ children }: PropsWithChildren) {
  const [filter, setFilter] = useState<string>(Filters.ALL), [search, setSearch] = useState("");
  const [chatState, setChatState] = useState<Omit<Chats, "filtered">>({ complete: [], isLoading: false, error: null });
  const [openGroup, setOpenGroup] = useState<string | null>(null), [detail, setDetail] = useState<Chat | null>(null);
  const pollingActive = useChatPollingActive(), { connected, subscribe } = useRealtime();
  const connectedRef = useRef(connected); connectedRef.current = connected;
  const loadedRef = useRef(false), fetchInFlightRef = useRef(false), pending = useRef(new Set<string>());
  const readRevisionRef = useRef(new Map<string, number>()), unreadCountsRef = useRef(new Map<string, number>());
  const groupCacheRef = useRef(new Map<string, Chat>());
  const recentLocalReadRef = useRef(new Map<string, number>()), recentLocalMetaRef = useRef(new Map<string, number>());

  useEffect(() => subscribe((e) => {
    if (e.type === "resync" || e.type === "connected" || (e.type === "chat" && !e.chatId)) groupCacheRef.current.clear();
    else if (e.type === "chat" && e.chatId && (!e.scope || e.scope === "roster")) groupCacheRef.current.delete(e.chatId);
  }), [subscribe]);

  useEffect(() => {
    if (!openGroup) return setDetail(null);
    let controller: AbortController | undefined;
    const refresh = (force = false) => {
      if (!force) {
        const cached = groupCacheRef.current.get(openGroup);
        if (cached) {
          groupCacheRef.current.delete(openGroup);
          groupCacheRef.current.set(openGroup, cached);
          setDetail(cached);
          return;
        }
      }
      controller?.abort(); controller = new AbortController(); const { signal } = controller;
      void loadGroupChat(openGroup, signal).then((rows) => {
        if (signal.aborted) return;
        const next = rows.length ? toChat(rows[0]) : null;
        if (next) {
          groupCacheRef.current.delete(openGroup);
          if (groupCacheRef.current.size >= 20) groupCacheRef.current.delete(groupCacheRef.current.keys().next().value!);
          groupCacheRef.current.set(openGroup, next);
        }
        setDetail(next);
      }).catch((err) => { if (!signal.aborted) console.error("Failed to load group participants", err); });
    };
    refresh();
    const unsub = subscribe((e) => {
      if (e.type === "resync" || e.type === "connected" || (e.type === "chat" && (!e.chatId || (e.chatId === openGroup && (!e.scope || e.scope === "roster"))))) refresh(true);
    });
    return () => { controller?.abort(); unsub(); };
  }, [openGroup, subscribe]);

  const setChatUnreadCount = useCallback((chatId: string, unreadCount: number) => {
    readRevisionRef.current.set(chatId, (readRevisionRef.current.get(chatId) ?? 0) + 1); unreadCountsRef.current.set(chatId, unreadCount);
    recentLocalReadRef.current.set(chatId, Date.now());
    setChatState((prev) => ({ ...prev, complete: prev.complete.map((c) => (c.id === chatId ? { ...c, unreadCount, read: unreadCount === 0 } : c)) }));
  }, []);

  const drainUpdates = useCallback(async function drain() {
    if (fetchInFlightRef.current) return;
    const ids = pending.current.has("") || pending.current.size > 200 ? [] : [...pending.current];
    pending.current.clear(); fetchInFlightRef.current = true;
    const readRevisions = new Map(readRevisionRef.current);
    if (!loadedRef.current) setChatState((prev) => ({ ...prev, isLoading: true }));
    try {
      const data = (await listBackendChats(ids)).map(toChat).map((chat) => {
        if (readRevisions.get(chat.id) === readRevisionRef.current.get(chat.id)) return chat;
        const unreadCount = unreadCountsRef.current.get(chat.id) ?? chat.unreadCount;
        return { ...chat, unreadCount, read: unreadCount === 0 };
      });
      loadedRef.current = true;
      setChatState((prev) => { const complete = mergeChatUpdates(prev.complete, data, ids); return complete === prev.complete && !prev.isLoading && prev.error === null ? prev : { complete, isLoading: false, error: null }; });
    } catch (error) { setChatState((prev) => ({ ...prev, isLoading: false, error: error instanceof Error ? error.message : "Failed to load chats" })); }
    finally { fetchInFlightRef.current = false; if (pending.current.size) void drain(); }
  }, []);

  const fetchChats = useCallback((id?: string) => { pending.current.add(loadedRef.current ? id ?? "" : ""); return drainUpdates(); }, [drainUpdates]);
  const flags = useMemo(() => {
    const patchLocal = (chatId: string, patch: Partial<Chat>) => {
      recentLocalMetaRef.current.set(chatId, Date.now());
      setChatState((prev) => ({ ...prev, complete: prev.complete.map((c) => (c.id === chatId ? { ...c, ...patch } : c)) }));
    };
    return {
      setChatArchived: async (chatId: string, archived: boolean) => {
        if (connectedRef.current) recentLocalMetaRef.current.set(chatId, Date.now());
        try {
          await setBackendChatArchived(chatId, archived);
          if (connectedRef.current) patchLocal(chatId, archived ? { archived, pinned: false } : { archived });
          else await fetchChats(chatId);
        } catch (err) { recentLocalMetaRef.current.delete(chatId); throw err; }
      },
      setChatPinned: async (chatId: string, pinned: boolean) => {
        await setBackendChatPinned(chatId, pinned);
        if (!connectedRef.current) await fetchChats(chatId);
      },
      setChatMuted: async (chatId: string, muted: boolean) => {
        if (connectedRef.current) recentLocalMetaRef.current.set(chatId, Date.now());
        try {
          await setBackendChatMuted(chatId, muted);
          if (connectedRef.current) patchLocal(chatId, { muted });
          else await fetchChats(chatId);
        } catch (err) { recentLocalMetaRef.current.delete(chatId); throw err; }
      },
    };
  }, [fetchChats]);

  useEffect(() => { if (pollingActive && (!loadedRef.current || !connectedRef.current)) void fetchChats(); }, [fetchChats, pollingActive]);
  useEffect(() => subscribe((e) => {
    if (!["connected", "message", "receipt", "chat", "resync"].includes(e.type)) return;
    if (e.type === "receipt" && e.scope === "local_read") return;
    if (e.type === "chat" && e.chatId && e.scope === "unread" && Date.now() - (recentLocalReadRef.current.get(e.chatId) ?? 0) < 2000) return;
    if (e.type === "chat" && e.chatId && e.scope === "meta" && Date.now() - (recentLocalMetaRef.current.get(e.chatId) ?? 0) < 2000) return;
    void fetchChats(e.chatId);
  }), [fetchChats, subscribe]);

  const complete = useMemo(() => !detail || detail.id !== openGroup ? chatState.complete : chatState.complete.map((c) => (c.id === openGroup ? { ...c, participants: detail.participants, contactId: detail.contactId } : c)), [chatState.complete, detail, openGroup]);
  const filtered = useMemo(() => complete.filter((c) => (filter !== Filters.UNREAD || !c.read || Boolean(c.unreadReminder)) && (filter !== Filters.FAVORITES || c.favorite) && (filter !== Filters.GROUPS || c.group)), [filter, complete]);
  const chats = useMemo(() => ({ ...chatState, complete, filtered }), [chatState, complete, filtered]);
  return <ChatsContext.Provider value={useMemo(() => ({ chats, setOpenGroup, filter, search, updateFilter: setFilter, updateSearch: setSearch, ...flags, setChatUnreadCount }), [chats, filter, search, flags, setChatUnreadCount])}>{children}</ChatsContext.Provider>;
}
