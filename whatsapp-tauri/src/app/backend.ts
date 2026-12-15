const API_BASE = "http://localhost:8090";

export type BackendUser = {
  id: string;
  name?: string;
  pushName?: string;
  avatar?: string;
  status?: string;
  phoneNumber?: string;
  phoneJid?: string;
  lidJid?: string;
  isSaved?: boolean;
  rank?: number;
};

export type BackendProfile = {
  id: string;
  pushName: string;
};

export type Quote = { id: string; senderId: string; text: string; mediaType?: string; isFromMe?: boolean };
export type Pin = Quote & { expires: number; mentionedJids?: string[] };

export const getPins = (chat: string) => request<Pin[]>(`/api/chats/${encodeURIComponent(chat)}/pins`);
export const changePin = (chat: string, id: string, seconds: number) =>
  attachmentRequest<boolean>(`/api/chats/${encodeURIComponent(chat)}/pins`, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ id, seconds }),
  });

export const sendReaction = (chat: string, id: string, emoji: string) =>
  attachmentRequest<boolean>(`/api/chats/${encodeURIComponent(chat)}/reactions`, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ id, emoji }),
  });

export const changeMessage = (chat: string, id: string, kind: "edit" | "delete" | "revoke", text: string, mentions: string[]) =>
  attachmentRequest<boolean>(`/api/chats/${encodeURIComponent(chat)}/change`, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify(kind === "edit" ? { id, kind, text, mentions } : { id, kind }),
  }, "message");

export type BackendMessage = {
  change?: "edit" | "delete" | "revoke";
  ownReaction?: string;
  reactions?: { emoji: string; senderId: string; timestamp: number }[];
  quote?: Quote;
  id: string;
  clientSendId?: string;
  senderId: string;
  text: string;
  timestamp: string;
  status: "pending" | "received" | "sent" | "delivered" | "read";
  mediaType?: string;
  attachmentName?: string;
  chatJid?: string;
  isFromMe?: boolean;
  unread?: boolean;
  mentionedJids?: string[];
};

export type MessagePage = {
  messages: BackendMessage[];
  anchorMessageId?: string;
  nextCursor: string | null;
  latestCursor: string | null;
  newerCursor?: string | null;
  hasMore: boolean;
};

export type MessagePageOptions = {
  before?: string;
  after?: string;
  anchor?: "oldestUnread" | `message:${string}`;
  limit?: number;
  signal?: AbortSignal;
};

export type BackendGroupMetadata = {
  description?: string;
  ownerJid?: string;
  createdAt?: string;
  isLocked: boolean;
  isAnnouncement: boolean;
  isEphemeral: boolean;
  disappearingTimer?: number;
  isJoinApprovalRequired: boolean;
  parentGroupJid?: string;
  linkedParentJid?: string;
  isDefaultSubgroup: boolean;
  isSuspended: boolean;
  isDeleted: boolean;
};

export type BackendChat = {
  id: string;
  participants?: BackendUser[] | null;
  lastMessage?: BackendMessage;
  unreadCount: number;
  isGroup: boolean;
  name?: string;
  avatar?: string;
  isArchived: boolean;
  canSend: boolean;
  isPinned: boolean;
  pinChangedAt?: number;
  isMuted: boolean;
  unreadReminder?: boolean;
  isStarred?: boolean;
  isCommunity?: boolean;
  groupMetadata?: BackendGroupMetadata;
  isAnnouncement: boolean;
  isSuspended: boolean;
};

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(`${API_BASE}${path}`, init);
  if (!response.ok) throw new Error(`${path} failed: ${response.status}`);
  if (response.status === 204) return undefined as T;
  return response.json();
}

export function listBackendChats(ids: string[] = [], signal?: AbortSignal) {
  const params = new URLSearchParams({ summary: "1" });
  for (const id of ids) params.append("id", id);
  return request<BackendChat[]>(`/api/chats?${params}`, { signal });
}

export const loadGroupChat = (id: string, signal: AbortSignal) =>
  request<BackendChat[]>(`/api/chats?id=${encodeURIComponent(id)}`, { signal });

export const setBackendChatArchived = (chatId: string, archived: boolean) =>
  request<void>(`/api/chats/${encodeURIComponent(chatId)}/archive`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ archived }),
  });

export async function setBackendChatPinned(chatId: string, pinned: boolean) {
  const response = await fetch(`${API_BASE}/api/chats/${encodeURIComponent(chatId)}/pin`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ pinned }),
  });
  if (response.status === 409) throw new Error("Unpin a chat first. You can pin up to three chats.");
  if (!response.ok) throw new Error("Could not sync chat pin. Check your WhatsApp connection.");
}

export const setBackendChatMuted = (chatId: string, muted: boolean) =>
  request<void>(`/api/chats/${encodeURIComponent(chatId)}/mute`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ muted }),
  });

export const setUnreadReminder = (chatId: string, enabled: boolean) =>
  request<void>(`/api/chats/${encodeURIComponent(chatId)}/reminder`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ enabled }),
  });

export const saveReceiptPreference = (enabled: boolean) =>
  request<void>("/api/read-receipts", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ enabled }),
  });

export const getBackendProfile = (signal?: AbortSignal) =>
  request<BackendProfile>("/api/profile", { signal });

export const listBackendMessages = (
  chatId: string,
  { before, after, anchor, limit, signal }: MessagePageOptions = {}
) => {
  const query = new URLSearchParams();
  if (before) query.set("before", before);
  if (after) query.set("after", after);
  if (anchor) query.set("anchor", anchor);
  if (limit !== undefined) query.set("limit", String(limit));
  const suffix = query.size ? `?${query}` : "";
  return request<MessagePage>(`/api/chats/${chatId}${suffix}`, { signal });
};

export const listBackendContacts = () => request<BackendUser[]>("/api/contacts");

export const sendBackendMessage = (chatId: string, text: string, clientSendId: string, replyToId?: string, mentionedJids?: string[]) =>
  request<BackendMessage>(`/api/chats/${chatId}/send`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ text, clientSendId, replyToId, mentionedJids }),
  });

async function attachmentRequest<T>(path: string, init: RequestInit, service = "attachment"): Promise<T> {
  const response = await fetch(`${API_BASE}${path}`, init).catch(() => {
    throw new Error(`Could not reach the ${service} service`);
  });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error ?? (service === "message" ? "Could not change message" : "Attachment transfer failed"));
  return result;
}

export async function sendBackendAttachment(chatId: string, file: File, caption: string, replyToId?: string, mentionedJids?: string[]) {
  const body = new FormData();
  body.set("file", file);
  const { id } = await attachmentRequest<{ id: string }>("/api/media/upload", { method: "POST", body });
  return attachmentRequest<BackendMessage>(`/api/chats/${encodeURIComponent(chatId)}/send`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ mediaId: id, text: caption, replyToId, mentionedJids }),
  });
}

export const markBackendChatRead = (chatId: string, sendReceipt: boolean, messageIds: string[]) => {
  return request<{ unreadCount: number }>(`/api/chats/${chatId}/read`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(messageIds.length ? { sendReceipt, messageIds } : { sendReceipt }),
  });
};

export type AttachmentMetadata = { size: number; mime: string; thumbnail: string | null };

export async function fetchAttachment(chatId: string, messageId: string, metadata = false) {
  const query = new URLSearchParams({ chatId });
  if (metadata) query.set("preview", "metadata");
  const response = await fetch(`${API_BASE}/api/media/${encodeURIComponent(messageId)}?${query}`);
  if (!response.ok) {
    const details = await response.json().catch(() => null);
    throw new Error(details?.error || `Attachment request failed (${response.status})`);
  }
  return response;
}

export type ForwardResult = { recipient: string; failed: string[] };

export async function forwardMessages(chat: string, messageIds: string[], recipients: string[]) {
  const response = await fetch(`${API_BASE}/api/chats/${encodeURIComponent(chat)}/forward`, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ messageIds, recipients }),
  });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error ?? "Could not forward messages");
  return result as ForwardResult[];
}

export type SearchHit = BackendMessage & { chatJid: string };

export function searchMessages(query: string, offset: number, signal: AbortSignal) {
  return request<SearchHit[]>(`/api/messages/search?${query}&limit=30&offset=${offset}`, { signal });
}
