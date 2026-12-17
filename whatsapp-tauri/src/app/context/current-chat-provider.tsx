import { createContext, PropsWithChildren, useCallback, useEffect, useMemo, useRef, useState, type MutableRefObject } from "react";
import { listBackendMessages, markBackendChatRead, sendBackendMessage } from "../backend";
import { deepEqual, getDisplayNameFromJid, resolveChatContact, toMs, useRequiredContext } from "../utils";
import { Chat, Contact, Message, toMessage, useChatPollingActive, useChats, useContacts, useProfile, useRealtime } from "./providers";

export type ViewportRect = Pick<DOMRectReadOnly, "top" | "bottom" | "left" | "right">;
export const isUnreadInbound = (m: Message) => !m.isSentFromUser && !m.read && (m.unread ?? true);
export const canReadConversation = (active: boolean, visibility: string, focused: boolean) => active && visibility === "visible" && focused;
export const intersectsViewport = (row: ViewportRect, vp: ViewportRect, width: number, height: number) =>
  row.bottom <= Math.min(vp.bottom, height) && row.bottom > Math.max(row.top, vp.top, 0) && Math.min(row.right, vp.right, width) > Math.max(row.left, vp.left, 0);

export function visibleUnreadIds(scroller: HTMLElement, width: number, height: number) {
  const vp = scroller.getBoundingClientRect();
  return Array.from(scroller.querySelectorAll<HTMLElement>("[data-unread-message-id]"))
    .filter((row) => intersectsViewport(row.getBoundingClientRect(), vp, width, height)).map((row) => row.dataset.unreadMessageId!).filter(Boolean);
}

export function useViewportReadMarking(chatId: string, markVisibleMessagesRead: (chatId: string, ids: string[]) => void, enabled = true) {
  const [scroller, setScroller] = useState<HTMLElement | null>(null), active = useChatPollingActive() && enabled;
  useEffect(() => {
    if (!scroller || !active) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const since = new Map<string, number>(), reset = () => { since.clear(); clearTimeout(timer); };
    const schedule = () => {
      clearTimeout(timer);
      if (!canReadConversation(active, document.visibilityState, document.hasFocus())) return reset();
      const now = performance.now(), visible = new Set(visibleUnreadIds(scroller, window.innerWidth, window.innerHeight)), ready: string[] = [];
      for (const id of since.keys()) if (!visible.has(id)) since.delete(id);
      let delay = Infinity;
      for (const id of visible) {
        const start = since.get(id) ?? now; since.set(id, start);
        const remaining = 200 - (now - start);
        if (remaining <= 0) ready.push(id); else delay = Math.min(delay, remaining);
      }
      if (delay < Infinity) timer = setTimeout(schedule, Math.ceil(delay));
      if (ready.length) markVisibleMessagesRead(chatId, ready);
    };
    const observer = new MutationObserver(schedule), resize = new ResizeObserver(schedule);
    observer.observe(scroller, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-unread-message-id", "style"] });
    resize.observe(scroller);
    const listeners: [EventTarget, string, EventListener, AddEventListenerOptions?][] = [
      [scroller, "scroll", schedule, { passive: true }], [window, "focus", schedule], [window, "blur", reset], [window, "resize", schedule], [document, "visibilitychange", schedule],
    ];
    for (const [t, ev, fn, opts] of listeners) t.addEventListener(ev, fn, opts);
    const retry = setInterval(() => { schedule(); if (!since.size && canReadConversation(active, document.visibilityState, document.hasFocus())) markVisibleMessagesRead(chatId, []); }, 1000);
    schedule();
    return () => { clearTimeout(timer); clearInterval(retry); observer.disconnect(); resize.disconnect(); for (const [t, ev, fn] of listeners) t.removeEventListener(ev, fn); };
  }, [active, chatId, markVisibleMessagesRead, scroller]);
  return useCallback((el: HTMLElement | Window | null) => setScroller(el instanceof HTMLElement ? el : null), []);
}

export const useViewportScrollerRef = (setScroller: (el: HTMLElement | Window | null) => void, scrollerRef: MutableRefObject<HTMLElement | null>) =>
  useCallback((el: HTMLElement | Window | null) => { scrollerRef.current = el instanceof HTMLElement ? el : null; setScroller(el); }, [scrollerRef, setScroller]);

const mutateSet = (map: Map<string, Set<string>>, chatId: string, ids: string[], add: boolean) => {
  if (!ids.length) return;
  const set = map.get(chatId) ?? (add ? new Set<string>() : undefined);
  if (!set) return;
  ids.forEach((id) => (add ? set.add(id) : set.delete(id)));
  if (set.size) map.set(chatId, set); else map.delete(chatId);
};

export class ReadBatches {
  private confirmed = new Map<string, Set<string>>();
  private optimistic = new Map<string, Set<string>>();
  private retry = new Map<string, Set<string>>();
  private retryAll = new Set<string>();
  private inFlight = new Set<string>();
  private pendingAll = new Map<string, () => Promise<void>>();

  reconcile(chatId: string, messages: Message[]): Message[] {
    const ids = new Set([...(this.confirmed.get(chatId) ?? []), ...(this.optimistic.get(chatId) ?? [])]);
    if (!ids.size) return messages;
    let changed = false;
    const next = messages.map((m) => (m.isSentFromUser || m.read || !ids.has(m.id) ? m : ((changed = true), { ...m, read: true, unread: false })));
    return changed ? next : messages;
  }
  beginOptimistic(chatId: string, ids: string[]) { mutateSet(this.optimistic, chatId, ids, true); }

  private async dispatch(
    chatId: string, ids: string[], optimisticallyMark: (ids: string[]) => void,
    send: () => Promise<{ unreadCount: number }>, commit: (ids: string[], unreadCount: number) => void, onSuccess: () => void, onFailure: () => void,
  ) {
    optimisticallyMark(ids); this.inFlight.add(chatId);
    try { const { unreadCount } = await send(); mutateSet(this.confirmed, chatId, ids, true); mutateSet(this.optimistic, chatId, ids, false); onSuccess(); commit(ids, unreadCount); }
    catch (error) { onFailure(); throw error; }
    finally { this.inFlight.delete(chatId); const pending = this.pendingAll.get(chatId); if (pending) { this.pendingAll.delete(chatId); queueMicrotask(() => void pending().catch(() => {})); } }
  }

  async mark(
    chatId: string, messages: Message[], visibleIds: string[], isActive: () => boolean,
    send: (ids: string[]) => Promise<{ unreadCount: number }>, commit: (ids: string[], unreadCount: number) => void,
    optimisticallyMark: (ids: string[]) => void = () => {}, canRetryAll: () => boolean = isActive,
  ) {
    if (!isActive() || this.inFlight.has(chatId)) return;
    if (this.retryAll.has(chatId) && canRetryAll()) return this.markAll(chatId, messages, () => isActive() && canRetryAll(), () => send([]), commit, optimisticallyMark);
    const visible = new Set(visibleIds); let boundary = -1;
    messages.forEach((m, i) => { if (visible.has(m.id) && isUnreadInbound(m)) boundary = i; });
    const confirmed = this.confirmed.get(chatId), retryIds = this.retry.get(chatId) ?? new Set<string>();
    const ids = [...new Set([...messages.slice(0, boundary + 1).filter((m) => isUnreadInbound(m) && !confirmed?.has(m.id)).map(({ id }) => id), ...retryIds])];
    if (!ids.length) return;
    const targets = new Set(retryIds);
    if (boundary >= 0) targets.add(messages[boundary].id);
    await this.dispatch(chatId, ids, optimisticallyMark, () => send([...targets]), commit,
      () => mutateSet(this.retry, chatId, ids, false), () => { mutateSet(this.retry, chatId, ids, true); mutateSet(this.optimistic, chatId, ids, false); });
  }

  async markAll(
    chatId: string, messages: Message[], isActive: () => boolean, send: () => Promise<{ unreadCount: number }>,
    commit: (ids: string[], unreadCount: number) => void, optimisticallyMark: (ids: string[]) => void = () => {},
  ) {
    if (!isActive()) return;
    if (this.inFlight.has(chatId)) { this.pendingAll.set(chatId, () => this.markAll(chatId, messages, isActive, send, commit, optimisticallyMark)); return; }
    const optimistic = this.optimistic.get(chatId);
    const ids = messages.filter((m) => isUnreadInbound(m) || optimistic?.has(m.id)).map(({ id }) => id);
    await this.dispatch(chatId, ids, optimisticallyMark, send, commit, () => { this.retryAll.delete(chatId); this.retry.delete(chatId); }, () => { this.retryAll.add(chatId); });
  }
}

export type CurrentChatContacts = { [contactId: string]: (Contact & { rank?: number }) | undefined };
export type CurrentChatContactsGroup = { name: string; avatar: string; contacts: CurrentChatContacts };
export type CurrentChatData = {
  searchTarget?: { id: string }; chatId: string | null; contact: Contact | null; messages: Message[]; group: CurrentChatContactsGroup | null;
  page: number; unreadCount: number; isLoading: boolean; error: string | null; hasMoreMessages: boolean; hasNewerMessages?: boolean; unreadAnchorMessageId: string | null;
};
export type CurrentChat = CurrentChatData & {
  loadCurrentChat: (chat: Partial<CurrentChatData>) => void; sendMessage: (text: string, quote?: Message["quote"], mentionedJids?: string[]) => boolean;
  canUseWhatsApp: boolean; loadTarget?: (id: string) => Promise<void>; loadOlderMessages: () => Promise<void>; loadLatestMessages: () => Promise<void>;
  loadNewerMessages?: () => Promise<void>; markVisibleMessagesRead: (chatId: string, ids: string[]) => void; markEntireChatRead: (chatId: string) => void;
};
export const CurrentChatContext = createContext<undefined | CurrentChat>(undefined);
export const useCurrentChat = () => useRequiredContext(CurrentChatContext, "useCurrentChat");

type CachedMessages = { messages: Message[]; nextCursor: string | null; latestCursor: string | null; newerCursor: string | null; hasMore: boolean; initialized: boolean; dirty?: boolean; unreadAnchorMessageId: string | null };
const compareMessages = (a: Message, b: Message) => toMs(a.timestamp) - toMs(b.timestamp) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);

export function mergeMessages(previous: Message[], incoming: Message[], prepend = false) {
  if (!incoming.length) return previous;
  const previousById = new Map(previous.map((m) => [m.id, m])), previousIds = new Set(previousById.keys()), incomingById = new Map(incoming.map((m) => [m.id, m]));
  incomingById.forEach((m, id) => {
    if (m.change === "delete") { previousById.delete(id); incomingById.delete(id); return; }
    const existing = previousById.get(id); previousById.set(id, existing && deepEqual(existing, m) ? existing : m);
  });
  const merged = prepend
    ? [...[...incomingById.values()].filter((m) => !previousIds.has(m.id)).sort(compareMessages), ...[...previousById.values()].filter((m) => previousIds.has(m.id))]
    : [...previousById.values()].sort(compareMessages);
  return merged.length === previous.length && merged.every((m, i) => m === previous[i]) ? previous : merged;
}

export default function CurrentChatProvider({ children, canUseWhatsApp = true }: PropsWithChildren<{ canUseWhatsApp?: boolean }>) {
  const [currentChat, setCurrentChat] = useState<CurrentChatData>({ chatId: null, contact: null, messages: [], group: null, page: 0, unreadCount: 0, isLoading: false, error: null, hasMoreMessages: false, unreadAnchorMessageId: null });
  const { chats: { complete }, setChatUnreadCount, setOpenGroup } = useChats(), { contacts, getContact } = useContacts(), { profile: { readReceiptsEnabled } } = useProfile();
  const pollingActive = useChatPollingActive(), { connected, subscribe } = useRealtime(), [readBatches] = useState(() => new ReadBatches());

  const activeChatIdRef = useRef<string | null>(null), selectionVersionRef = useRef(0), mountedRef = useRef(true);
  const readSettingsRef = useRef({ pollingActive, readReceiptsEnabled }); readSettingsRef.current = { pollingActive, readReceiptsEnabled };
  const connectedRef = useRef(connected); connectedRef.current = connected;
  const ackedSendsRef = useRef(new Set<string>());
  const cacheRef = useRef(new Map<string, CachedMessages>()), requestRef = useRef<{ chatId: string; controller: AbortController; done: Promise<void> } | null>(null);
  const olderRequestRef = useRef<{ chatId: string; promise: Promise<void> } | null>(null);
  const chatsRef = useRef(complete), currentChatRef = useRef(currentChat), lastSearch = useRef<CurrentChatData["searchTarget"]>(undefined);
  chatsRef.current = complete; currentChatRef.current = currentChat;

  useEffect(() => { mountedRef.current = true; return () => { mountedRef.current = false; }; }, []);
  const selectedGroup = complete.find((c) => c.id === currentChat.chatId && c.group)?.id;
  useEffect(() => { setOpenGroup(selectedGroup ?? null); return () => setOpenGroup(null); }, [selectedGroup, setOpenGroup]);

  const patchChat = useCallback((chatId: string, updateMessages: (m: Message[]) => Message[], stateExtra?: Partial<CurrentChatData>, createCache = false) => {
    const cached = cacheRef.current.get(chatId);
    if (cached) cacheRef.current.set(chatId, { ...cached, messages: updateMessages(cached.messages) });
    else if (createCache) cacheRef.current.set(chatId, { messages: updateMessages([]), nextCursor: null, latestCursor: null, newerCursor: null, hasMore: false, initialized: false, unreadAnchorMessageId: null });
    setCurrentChat((prev) => (prev.chatId === chatId ? { ...prev, messages: updateMessages(prev.messages), ...stateExtra } : prev));
  }, []);

  const requestPage = useCallback(async (chatId: string, direction: "initial" | "latest" | "newer" | "older" | "forward", target?: string) => {
    const selection = selectionVersionRef.current;
    while (requestRef.current) { if (direction === "newer" || direction === "forward") return; await requestRef.current.done; }
    if (direction === "latest" && selection !== selectionVersionRef.current) return;
    const replaceWindow = direction === "initial" || direction === "latest", cached = cacheRef.current.get(chatId);
    if ((direction === "older" && (!cached?.hasMore || !cached.nextCursor)) || (direction === "forward" && !cached?.newerCursor)) return;

    const controller = new AbortController(); let finishRequest!: () => void;
    requestRef.current = { chatId, controller, done: new Promise<void>((r) => { finishRequest = r; }) };
    if (replaceWindow) setCurrentChat((prev) => (prev.chatId === chatId ? { ...prev, isLoading: true, error: null } : prev));
    try {
      const page = await listBackendMessages(chatId, {
        limit: 100, signal: controller.signal,
        anchor: target ? `message:${target}` : direction === "initial" && currentChatRef.current.chatId === chatId && currentChatRef.current.unreadCount > 0 ? "oldestUnread" : undefined,
        before: direction === "older" ? cached?.nextCursor ?? undefined : undefined,
        after: direction === "forward" ? cached?.newerCursor ?? undefined : direction === "newer" ? cached?.latestCursor ?? undefined : undefined,
      });
      if (controller.signal.aborted) return;
      const chat = chatsRef.current.find((item: Chat) => item.id === chatId), fallbackContactId = typeof chat?.contactId === "string" ? chat.contactId : chatId;
      const current = cacheRef.current.get(chatId), incoming = readBatches.reconcile(chatId, page.messages.map((m) => toMessage(m, fallbackContactId)));
      const lastTimeline = current?.newerCursor ? current.messages.filter((m) => !m.pending).at(-1) : undefined;
      const visiblePage = direction === "newer" && lastTimeline ? incoming.filter((m) => compareMessages(m, lastTimeline) <= 0) : incoming;
      const candidate: CachedMessages = replaceWindow || !current
        ? { messages: mergeMessages(current?.messages.filter((m) => m.pending) ?? [], incoming), nextCursor: page.nextCursor, latestCursor: page.latestCursor, newerCursor: page.newerCursor ?? null, hasMore: page.hasMore, initialized: true, dirty: false, unreadAnchorMessageId: target ? null : page.anchorMessageId ?? null }
        : direction === "older" ? { ...current, messages: mergeMessages(current.messages, incoming, true), nextCursor: page.nextCursor, hasMore: page.hasMore }
        : { ...current, messages: mergeMessages(current.messages, visiblePage), dirty: direction === "newer" ? false : current.dirty, latestCursor: direction === "newer" ? page.latestCursor ?? current.latestCursor : current.latestCursor, newerCursor: direction === "forward" ? page.newerCursor ?? null : current.newerCursor };
      const next = current && deepEqual(current, candidate) ? current : candidate;
      cacheRef.current.set(chatId, next);
      setCurrentChat((prev) => {
        if (prev.chatId !== chatId) return prev;
        const hasNewerMessages = Boolean(next.newerCursor);
        if (prev.messages === next.messages && prev.hasMoreMessages === next.hasMore && prev.hasNewerMessages === hasNewerMessages && prev.unreadAnchorMessageId === next.unreadAnchorMessageId && !prev.isLoading && prev.error === null) return prev;
        return { ...prev, messages: next.messages, hasMoreMessages: next.hasMore, hasNewerMessages, unreadAnchorMessageId: next.unreadAnchorMessageId, isLoading: false, error: null };
      });
    } catch (error) {
      if (!controller.signal.aborted) setCurrentChat((prev) => (prev.chatId === chatId ? { ...prev, isLoading: false, error: target ? "Original message unavailable" : error instanceof Error ? error.message : "Failed to load messages" } : prev));
    } finally { if (requestRef.current?.controller === controller) requestRef.current = null; finishRequest(); }
  }, [readBatches]);

  const refreshCurrentChat = useCallback(async (chatId: string, reopen = false, force = false) => {
    if (requestRef.current) await requestRef.current.done;
    if (currentChatRef.current.chatId !== chatId) return;
    const cached = cacheRef.current.get(chatId);
    if (!force && !reopen && connectedRef.current && cached?.initialized && !cached.dirty && !currentChatRef.current.isLoading) return;
    await requestPage(chatId, cached?.initialized && !reopen && !currentChatRef.current.isLoading ? "newer" : "initial");
  }, [requestPage]);

  const { chatId: activeChatId, searchTarget } = currentChat;
  useEffect(() => {
    if (!activeChatId || !pollingActive) return;
    if (searchTarget && searchTarget !== lastSearch.current) {
      lastSearch.current = searchTarget; const cur = currentChatRef.current;
      if (cur.isLoading || !cur.messages.some((m) => m.id === searchTarget.id)) void requestPage(activeChatId, "initial", searchTarget.id);
    } else void refreshCurrentChat(activeChatId);
  }, [activeChatId, searchTarget, pollingActive, refreshCurrentChat, requestPage]);

  useEffect(() => {
    if (!activeChatId || !pollingActive || connected) return;
    const interval = setInterval(() => void requestPage(activeChatId, "newer"), 3000);
    return () => { clearInterval(interval); if (requestRef.current?.chatId === activeChatId) requestRef.current.controller.abort(); };
  }, [activeChatId, pollingActive, connected, requestPage]);

  useEffect(() => subscribe((e) => {
    if (e.type === "connected" || e.type === "resync") {
      cacheRef.current.forEach((entry, id) => { cacheRef.current.set(id, { ...entry, dirty: true }); });
    } else if ((e.type === "message" || (e.type === "receipt" && e.scope !== "local_read")) && e.chatId) {
      if (e.type === "message" && e.clientSendId && ackedSendsRef.current.delete(e.clientSendId)) return;
      const entry = cacheRef.current.get(e.chatId);
      if (entry) cacheRef.current.set(e.chatId, { ...entry, dirty: true });
    }
    const chatId = currentChatRef.current.chatId; if (!chatId) return;
    if (e.type === "message" && e.chatId === chatId && e.clientSendId && e.messageIds?.[0]) {
      patchChat(chatId, (msgs) => { const opt = msgs.find((m) => m.clientSendId === e.clientSendId); return opt ? mergeMessages(msgs.filter((m) => m.clientSendId !== e.clientSendId && m.id !== e.messageIds![0]), [{ ...opt, id: e.messageIds![0] }]) : msgs; });
    }
    if (e.type === "receipt" && e.scope === "local_read") return;
    if (e.type === "connected" || e.type === "resync" || ((e.type === "message" || e.type === "receipt") && e.chatId === chatId)) void refreshCurrentChat(chatId, e.type === "resync", true);
  }), [patchChat, refreshCurrentChat, subscribe]);

  useEffect(() => {
    const chat = complete.find((c) => c.id === activeChatId); if (!chat) return;
    const contact = typeof chat.contactId === "string" ? resolveChatContact(chat.contactId, chat.participants?.find((u) => u.id === chat.contactId), getContact) : null;
    const byId = contact ? undefined : new Map(chat.participants?.map((u) => [u.id, u]));
    const group = contact ? null : { name: chat.groupName ?? getDisplayNameFromJid(chat.id), avatar: chat.groupAvatar ?? "", contacts: Object.fromEntries((chat.contactId as string[]).map((id) => [id, resolveChatContact(id, byId!.get(id), getContact)])) };
    setCurrentChat((prev) => prev.chatId !== chat.id || (prev.unreadCount === chat.unreadCount && deepEqual(prev.contact, contact) && deepEqual(prev.group, group)) ? prev : { ...prev, unreadCount: chat.unreadCount, contact, group });
  }, [complete, contacts, activeChatId, getContact]);

  const loadCurrentChat = useCallback((chat: Partial<CurrentChatData>) => {
    if (chat.chatId !== undefined && chat.chatId !== activeChatIdRef.current) { activeChatIdRef.current = chat.chatId; selectionVersionRef.current += 1; }
    setCurrentChat((prev) => {
      const isNew = chat.chatId !== undefined && chat.chatId !== prev.chatId, cached = isNew && chat.chatId ? cacheRef.current.get(chat.chatId) : undefined;
      return { ...prev, ...(isNew ? { searchTarget: undefined, contact: null, group: null, messages: cached?.messages ?? [], hasMoreMessages: cached?.hasMore ?? false, hasNewerMessages: Boolean(cached?.newerCursor), isLoading: !cached?.initialized || (chat.unreadCount ?? 0) > 0, unreadAnchorMessageId: null, error: null } : {}), ...chat };
    });
  }, []);

  const canMarkEntireChatRead = useCallback((chatId: string) => { const cur = currentChatRef.current, cached = cacheRef.current.get(chatId); return cur.chatId === chatId && !cur.isLoading && !cur.error && cached?.initialized === true && cached.newerCursor === null; }, []);
  const isChatReadable = useCallback((chatId: string) => mountedRef.current && activeChatIdRef.current === chatId && currentChatRef.current.chatId === chatId && canReadConversation(readSettingsRef.current.pollingActive, document.visibilityState, document.hasFocus()), []);
  const commitRead = useCallback((chatId: string, unreadCount: number) => { if (!mountedRef.current) return; setChatUnreadCount(chatId, unreadCount); patchChat(chatId, (m) => readBatches.reconcile(chatId, m), { unreadCount, error: null }); }, [patchChat, readBatches, setChatUnreadCount]);
  const applyOptimisticRead = useCallback((chatId: string, ids: string[], unreadCount: number) => { if (!mountedRef.current) return; readBatches.beginOptimistic(chatId, ids); setChatUnreadCount(chatId, unreadCount); patchChat(chatId, (m) => readBatches.reconcile(chatId, m), { unreadCount }); }, [patchChat, readBatches, setChatUnreadCount]);

  const markVisibleMessagesRead = useCallback((chatId: string, ids: string[]) => {
    void readBatches.mark(chatId, currentChatRef.current.messages, ids, () => isChatReadable(chatId),
      (messageIds) => markBackendChatRead(chatId, readSettingsRef.current.readReceiptsEnabled, messageIds), (_ids, unreadCount) => commitRead(chatId, unreadCount),
      (messageIds) => { const covered = new Set(messageIds); applyOptimisticRead(chatId, messageIds, Math.max(0, currentChatRef.current.unreadCount - currentChatRef.current.messages.filter((m) => covered.has(m.id) && isUnreadInbound(m)).length)); },
      () => canMarkEntireChatRead(chatId)).catch(() => {});
  }, [applyOptimisticRead, canMarkEntireChatRead, commitRead, isChatReadable, readBatches]);

  const markEntireChatRead = useCallback((chatId: string) => {
    void readBatches.markAll(chatId, currentChatRef.current.messages, () => canMarkEntireChatRead(chatId) && isChatReadable(chatId),
      () => markBackendChatRead(chatId, readSettingsRef.current.readReceiptsEnabled, []), (_ids, unreadCount) => commitRead(chatId, unreadCount), (messageIds) => applyOptimisticRead(chatId, messageIds, 0)).catch(() => {});
  }, [applyOptimisticRead, canMarkEntireChatRead, commitRead, isChatReadable, readBatches]);

  const loadTarget = useCallback(async (id: string) => { if (currentChatRef.current.chatId) await requestPage(currentChatRef.current.chatId, "initial", id); }, [requestPage]);
  const loadOlderMessages = useCallback(async () => {
    const chatId = currentChatRef.current.chatId; if (!chatId) return;
    if (olderRequestRef.current?.chatId === chatId) return olderRequestRef.current.promise;
    const promise = requestPage(chatId, "older").finally(() => { if (olderRequestRef.current?.promise === promise) olderRequestRef.current = null; });
    olderRequestRef.current = { chatId, promise }; await promise;
  }, [requestPage]);
  const loadLatestMessages = useCallback(async () => { const id = currentChatRef.current.chatId; if (id && cacheRef.current.get(id)?.newerCursor) await requestPage(id, "latest"); }, [requestPage]);
  const loadNewerMessages = useCallback(async () => { const id = currentChatRef.current.chatId; if (!id) return; while (requestRef.current) await requestRef.current.done; if (currentChatRef.current.chatId === id) await requestPage(id, "forward"); }, [requestPage]);

  const sendMessage = useCallback((text: string, quote?: Message["quote"], mentionedJids?: string[]) => {
    const trimmed = text.trim(), chatId = currentChatRef.current.chatId;
    if (!canUseWhatsApp || !chatId || !trimmed) return false;
    const chat = chatsRef.current.find((c) => c.id === chatId), fallbackContactId = typeof chat?.contactId === "string" ? chat.contactId : chatId;
    const clientSendId = crypto.randomUUID(), optimisticId = `pending-${clientSendId}`;
    patchChat(chatId, (msgs) => mergeMessages(msgs, [{ id: optimisticId, quote, mentionedJids, clientSendId, contactId: fallbackContactId, message: trimmed, timestamp: new Date().toISOString(), isSentFromUser: true, sent: false, delivered: false, read: false, pending: true }]), { error: null }, true);
    void sendBackendMessage(chatId, trimmed, clientSendId, quote?.id, mentionedJids).then((sent) => {
      ackedSendsRef.current.add(clientSendId);
      const m = toMessage(sent, fallbackContactId);
      patchChat(chatId, (msgs) => mergeMessages(msgs.filter((x) => x.id !== optimisticId && x.clientSendId !== clientSendId && x.id !== m.id), [m]), { error: null });
    }).catch((err) => {
      patchChat(chatId, (msgs) => msgs.map((x) => (x.id === optimisticId || x.clientSendId === clientSendId ? { ...x, pending: false } : x)), { error: err instanceof Error ? err.message : "Failed to send message" });
    });
    return true;
  }, [canUseWhatsApp, patchChat]);

  return <CurrentChatContext.Provider value={useMemo(() => ({ ...currentChat, canUseWhatsApp, loadCurrentChat, sendMessage, loadTarget, loadOlderMessages, loadLatestMessages, loadNewerMessages, markVisibleMessagesRead, markEntireChatRead }), [currentChat, canUseWhatsApp, loadCurrentChat, sendMessage, loadTarget, loadOlderMessages, loadLatestMessages, loadNewerMessages, markVisibleMessagesRead, markEntireChatRead])}>{children}</CurrentChatContext.Provider>;
}
