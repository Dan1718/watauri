export const API_BASE = "http://localhost:8090";

export type BackendUser = { id: string; name?: string; pushName?: string; avatar?: string; status?: string; phoneNumber?: string; phoneJid?: string; lidJid?: string; isSaved?: boolean; rank?: number };
export type BackendProfile = { id: string; pushName: string; readReceiptsEnabled?: boolean };
export type GroupMention = { groupJid: string; groupSubject?: string };
export type Quote = { id: string; senderId: string; text: string; mediaType?: string; isFromMe?: boolean };
export type Pin = Quote & { expires: number; mentionedJids?: string[]; groupMentions?: GroupMention[]; mentionsEveryone?: boolean };
export type BackendMessage = {
  change?: "edit" | "delete" | "revoke"; ownReaction?: string; reactions?: { emoji: string; senderId: string; timestamp: number }[];
  quote?: Quote; id: string; clientSendId?: string; senderId: string; text: string; timestamp: string;
  status: "pending" | "received" | "sent" | "delivered" | "read"; mediaType?: string; attachmentName?: string;
  chatJid?: string; isFromMe?: boolean; unread?: boolean; mentionedJids?: string[]; groupMentions?: GroupMention[]; mentionsEveryone?: boolean;
};
export type MessagePage = { messages: BackendMessage[]; anchorMessageId?: string; nextCursor: string | null; latestCursor: string | null; newerCursor?: string | null; hasMore: boolean };
export type MessagePageOptions = { before?: string; after?: string; anchor?: "oldestUnread" | `message:${string}`; limit?: number; signal?: AbortSignal };
export type BackendChat = {
  id: string; participants?: BackendUser[] | null; lastMessage?: BackendMessage; unreadCount?: number; isGroup?: boolean; isMember?: boolean; name?: string;
  avatar?: string; isArchived?: boolean; canSend?: boolean; isPinned?: boolean; hasPins?: boolean; pinChangedAt?: number; isMuted?: boolean; unreadReminder?: boolean; isStarred?: boolean;
  groupMetadata?: { isDeleted?: boolean };
};
export type AttachmentMetadata = { size: number; mime: string; thumbnail: string | null };
export type ForwardResult = { recipient: string; failed: string[] };
export type SearchHit = BackendMessage & { chatJid: string };

const chatUrl = (chatId: string, suffix = "") => `/api/chats/${encodeURIComponent(chatId)}${suffix}`;
const jsonInit = (body: unknown, method = "POST"): RequestInit => ({ method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });

const ETAG_CACHE_MAX = 64;
const etagCache = new Map<string, { etag: string; data: unknown }>();
export function clearRequestCache() { etagCache.clear(); }

export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const isGet = !init?.method || init.method.toUpperCase() === "GET";
  const cached = isGet ? etagCache.get(path) : undefined;
  let reqInit = init;
  if (cached) {
    const headers = new Headers(init?.headers);
    if (!headers.has("If-None-Match")) headers.set("If-None-Match", cached.etag);
    reqInit = { ...init, headers };
  }
  const res = await fetch(`${API_BASE}${path}`, reqInit);
  if (res.status === 304 && cached) {
    etagCache.delete(path);
    etagCache.set(path, cached);
    return cached.data as T;
  }
  if (!res.ok) throw new Error(`${path} failed: ${res.status}`);
  if (res.status === 204) return undefined as T;
  const data = (await res.json()) as T;
  const etag = isGet ? res.headers?.get("ETag") : null;
  if (etag) {
    etagCache.delete(path);
    if (etagCache.size >= ETAG_CACHE_MAX) etagCache.delete(etagCache.keys().next().value!);
    etagCache.set(path, { etag, data });
  }
  return data;
}
async function serviceRequest<T>(path: string, init: RequestInit, service = "attachment"): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, init).catch(() => { throw new Error(`Could not reach the ${service} service`); });
  const result = await res.json();
  if (!res.ok) throw new Error(result.error ?? (service === "message" ? "Could not change message" : "Attachment transfer failed"));
  return result;
}

export const getPins = (chat: string) => request<Pin[]>(chatUrl(chat, "/pins"));
export const changePin = (chat: string, id: string, seconds: number) => serviceRequest<boolean>(chatUrl(chat, "/pins"), jsonInit({ id, seconds }));
export const sendReaction = (chat: string, id: string, emoji: string) => serviceRequest<boolean>(chatUrl(chat, "/reactions"), jsonInit({ id, emoji }));
export const changeMessage = (chat: string, id: string, kind: "edit" | "delete" | "revoke", text: string, mentions: string[]) =>
  serviceRequest<boolean>(chatUrl(chat, "/change"), jsonInit(kind === "edit" ? { id, kind, text, mentions } : { id, kind }), "message");
export const listBackendChats = (ids: string[] = [], signal?: AbortSignal) => {
  const params = new URLSearchParams({ summary: "1" }); ids.forEach((id) => params.append("id", id));
  return request<BackendChat[]>(`/api/chats?${params}`, { signal });
};
export const loadGroupChat = (id: string, signal: AbortSignal) => request<BackendChat[]>(`/api/chats?id=${encodeURIComponent(id)}`, { signal });
export const setBackendChatArchived = (chatId: string, archived: boolean) => request<void>(chatUrl(chatId, "/archive"), jsonInit({ archived }, "PUT"));
export const setBackendChatMuted = (chatId: string, muted: boolean) => request<void>(chatUrl(chatId, "/mute"), jsonInit({ muted }));
export const setUnreadReminder = (chatId: string, enabled: boolean) => request<void>(chatUrl(chatId, "/reminder"), jsonInit({ enabled }));
export const saveReceiptPreference = (enabled: boolean) => request<void>("/api/read-receipts", jsonInit({ enabled }));
export const getBackendProfile = (signal?: AbortSignal) => request<BackendProfile>("/api/profile", { signal });
export const listBackendContacts = (ids: string[] = []) => {
  if (!ids.length) return request<BackendUser[]>("/api/contacts");
  const params = new URLSearchParams(); ids.forEach((id) => params.append("id", id));
  return request<BackendUser[]>(`/api/contacts?${params}`);
};
export const sendBackendMessage = (chatId: string, text: string, clientSendId: string, replyToId?: string, mentionedJids?: string[]) =>
  request<BackendMessage>(`/api/chats/${chatId}/send`, jsonInit({ text, clientSendId, replyToId, mentionedJids }));
export const markBackendChatRead = (chatId: string, sendReceipt: boolean, messageIds: string[]) =>
  request<{ unreadCount: number }>(`/api/chats/${chatId}/read`, jsonInit(messageIds.length ? { sendReceipt, messageIds } : { sendReceipt }));
export const searchMessages = (query: string, offset: number, signal: AbortSignal) => request<SearchHit[]>(`/api/messages/search?${query}&limit=30&offset=${offset}`, { signal });
export async function setBackendChatPinned(chatId: string, pinned: boolean) {
  const res = await fetch(`${API_BASE}${chatUrl(chatId, "/pin")}`, jsonInit({ pinned }));
  if (res.status === 409) throw new Error("Unpin a chat first. You can pin up to three chats.");
  if (!res.ok) throw new Error("Could not sync chat pin. Check your WhatsApp connection.");
}
export async function listBackendMessages(chatId: string, { before, after, anchor, limit, signal }: MessagePageOptions = {}): Promise<MessagePage> {
  const q = new URLSearchParams(Object.entries({ before, after, anchor, limit: limit !== undefined ? String(limit) : undefined }).filter((e): e is [string, string] => Boolean(e[1])));
  const page = await request<MessagePage>(`/api/chats/${chatId}${q.size ? `?${q}` : ""}`, { signal });
  return {
    ...page,
    nextCursor: page.nextCursor ?? null,
    latestCursor: page.latestCursor ?? null,
    newerCursor: page.newerCursor ?? null,
    hasMore: Boolean(page.hasMore),
    messages: page.messages.map((m) => (m.chatJid ? m : { ...m, chatJid: chatId })),
  };
}
export async function sendBackendAttachment(chatId: string, file: File, caption: string, replyToId?: string, mentionedJids?: string[]) {
  const body = new FormData(); body.set("file", file);
  const { id } = await serviceRequest<{ id: string }>("/api/media/upload", { method: "POST", body });
  return serviceRequest<BackendMessage>(chatUrl(chatId, "/send"), jsonInit({ mediaId: id, text: caption, replyToId, mentionedJids }));
}
export async function fetchAttachment(chatId: string, messageId: string, metadata = false) {
  const res = await fetch(`${API_BASE}/api/media/${encodeURIComponent(messageId)}?${new URLSearchParams({ chatId, ...(metadata ? { preview: "metadata" } : {}) })}`);
  if (!res.ok) { const d = await res.json().catch(() => null); throw new Error(d?.error || `Attachment request failed (${res.status})`); }
  return res;
}
export function fetchAttachmentMetadataBatch(chatId: string, messageIds: string[]) {
  const params = new URLSearchParams({ chatId });
  for (const id of [...messageIds].sort()) params.append("id", id);
  return request<Record<string, AttachmentMetadata>>(`/api/media/metadata?${params}`);
}
export async function forwardMessages(chat: string, messageIds: string[], recipients: string[]) {
  const res = await fetch(`${API_BASE}${chatUrl(chat, "/forward")}`, jsonInit({ messageIds, recipients }));
  const result = await res.json();
  if (!res.ok) throw new Error(result.error ?? "Could not forward messages");
  return result as ForwardResult[];
}
