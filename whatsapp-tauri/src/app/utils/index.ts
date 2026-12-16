import { type Context, useCallback, useContext, useState } from "react";
import dayjs from "dayjs";
import type { BackendUser } from "../backend";
import type { Chat, Contact } from "../context/providers";

export type Identity = { id: string; name?: string; pushName?: string; displayName?: string; phoneNumber?: string; phone?: string; phoneJid?: string; lidJid?: string; isSaved?: boolean };
type Lookup = (jid: string) => Contact | undefined;

export const formatTime = (ts: number | string) => { if (typeof ts !== "string") return dayjs.unix(ts).format("h:mm A"); const d = dayjs(ts); return d.isValid() ? d.format("h:mm A") : ts; };
export const toMs = (ts?: number | string) => (typeof ts === "number" ? ts : Date.parse(ts ?? "") || 0);
export const getDisplayNameFromJid = (jid: string) => jid.split("@")[0] || jid || "Unknown chat";
export const isPhonePlaceholder = (name?: string) => Boolean(name && /^\+?[\d\s∙•*….-]+$/u.test(name));
export const usableName = (name?: string) => (name && name !== "Unknown contact" && !isPhonePlaceholder(name) ? name : undefined);
export const normalizeJid = (jid: string) => jid.replace(/:\d+(?=@)/, "");
export const contactAliasKey = (value: string) => { const n = normalizeJid(value).replace(/^\+/, ""); return /^\d+$/.test(n) ? `${n}@s.whatsapp.net` : n; };

export function deepEqual(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (!a || !b || typeof a !== "object" || typeof b !== "object") return false;
  if (Array.isArray(a) || Array.isArray(b)) return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((v, i) => deepEqual(v, b[i]));
  const aObj = a as Record<string, unknown>, bObj = b as Record<string, unknown>, keys = Object.keys(aObj);
  return keys.length === Object.keys(bObj).length && keys.every((k) => Object.prototype.hasOwnProperty.call(bObj, k) && deepEqual(aObj[k], bObj[k]));
}

export function resolveContactDisplayName({ name, pushName, phoneNumber, jid }: { name?: string; pushName?: string; phoneNumber?: string; jid: string }) {
  if (name && !isPhonePlaceholder(name)) return name;
  if (pushName && !isPhonePlaceholder(pushName)) return pushName;
  const phone = phoneNumber || (/^\d+@s\.whatsapp\.net$/u.test(jid) ? jid.slice(0, jid.indexOf("@")) : undefined);
  return phone ? `+${phone.replace(/^\+/, "")}` : "Unknown contact";
}

export function openPopover(popup: HTMLElement | null, anchor: HTMLElement | { x: number; y: number }, { toggle = false, margin = 8 } = {}) {
  if (!popup) return;
  if (toggle && popup.matches(":popover-open")) return popup.hidePopover();
  popup.showPopover();
  const [left, top] = "x" in anchor
    ? [Math.min(anchor.x, window.innerWidth - popup.offsetWidth - margin), Math.min(anchor.y, window.innerHeight - popup.offsetHeight - margin)]
    : (() => { const b = anchor.getBoundingClientRect(); return [b.left + popup.offsetWidth < window.innerWidth - margin ? b.left : b.right - popup.offsetWidth, Math.min(b.bottom + popup.offsetHeight < window.innerHeight - margin ? b.bottom : b.top - popup.offsetHeight, window.innerHeight - popup.offsetHeight - margin)]; })();
  popup.style.left = `${Math.max(margin, left)}px`;
  popup.style.top = `${Math.max(margin, top)}px`;
  popup.querySelector("button")?.focus({ preventScroll: true });
}

export function useRequiredContext<T>(context: Context<T | undefined>, name: string): T {
  const value = useContext(context);
  if (!value) throw new Error(`${name} must be used within its provider`);
  return value;
}

export function useAsyncAction(fallbackError: string, preserveMessage = false) {
  const [busy, setBusy] = useState(false), [error, setError] = useState("");
  const run = useCallback(async (action: () => Promise<void>) => {
    setBusy(true); setError("");
    try { await action(); }
    catch (err) { setError(preserveMessage ? (err instanceof Error ? err.message : typeof err === "string" ? err : fallbackError) : fallbackError); }
    finally { setBusy(false); }
  }, [fallbackError, preserveMessage]);
  return { busy, error, setError, run };
}

const pickNames = (recs: Contact[]) => { const saved = recs.find((c) => usableName(c.name)), named = recs.find((c) => usableName(c.pushName)); return { saved, named, preferred: saved ?? named ?? recs[0] }; };

export function createContactLookup(contacts: Contact[]) {
  const parents = contacts.map((_, i) => i), aliases = new Map<string, number>(), groups = new Map<number, Contact[]>(), identities = new Map<number, Contact>();
  const root = (i: number): number => (parents[i] === i ? i : (parents[i] = root(parents[i])));
  contacts.forEach((c, i) => {
    for (const a of [c.id, c.phoneJid, c.lidJid, c.phone]) {
      if (!a) continue;
      const key = contactAliasKey(a), prev = aliases.get(key);
      if (prev !== undefined) parents[root(i)] = root(prev);
      aliases.set(key, i);
    }
  });
  contacts.forEach((c, i) => { const k = root(i); groups.set(k, [...(groups.get(k) ?? []), c]); });
  for (const [k, recs] of groups) {
    const { saved, named, preferred } = pickNames(recs), phone = recs.find((c) => c.phone)?.phone, phoneJid = recs.find((c) => c.phoneJid)?.phoneJid;
    identities.set(k, {
      ...preferred, name: saved?.name, pushName: named?.pushName, phone, phoneJid, lidJid: recs.find((c) => c.lidJid)?.lidJid,
      contactAvatar: preferred.contactAvatar || recs.find((c) => c.contactAvatar)?.contactAvatar || "", isSaved: Boolean(saved),
      displayName: resolveContactDisplayName({ name: saved?.name, pushName: named?.pushName, phoneNumber: phone, jid: phoneJid ?? preferred.id }),
    });
  }
  return new Map([...aliases].map(([alias, i]) => [alias, identities.get(root(i))!]));
}

export function findDirectChat(chats: Chat[], jid: string, contact?: Contact) {
  const aliases = new Set([jid, contact?.id, contact?.phoneJid, contact?.lidJid].filter((a): a is string => Boolean(a)).map(normalizeJid));
  return chats.find((c) => !c.group && [c.id, ...(typeof c.contactId === "string" ? [c.contactId] : []), ...(c.participants ?? []).flatMap((p) => [p.id, p.phoneJid, p.lidJid].filter((a): a is string => Boolean(a)))].some((a) => aliases.has(normalizeJid(a))));
}

export function contactMatches(search: string) {
  const q = search.trim().toLowerCase(), digits = /^[+()\d.\s-]+$/.test(q) ? q.replace(/\D/g, "") : "";
  return (c: Contact) => c.displayName.toLowerCase().includes(q) || Boolean(digits && [c.phone, c.phoneJid, c.id].some((v) => v && (!v.includes("@") || v.endsWith("@s.whatsapp.net")) && normalizeJid(v).replace(/\D/g, "").includes(digits)));
}

export const findParticipant = <T extends Identity>(participants: T[], jids: string[]) =>
  participants.find((c) => [c.id, c.phoneJid, c.lidJid].some((a) => a && jids.includes(normalizeJid(a))));

const lookupContacts = (p: Identity | undefined, jids: string[], getContact: Lookup) =>
  (p ? [p.phoneNumber, p.phone, p.phoneJid, p.lidJid, p.id] : jids).filter((a): a is string => Boolean(a)).map(getContact).filter((c): c is Contact => Boolean(c));

function selectNames(p: Identity | undefined, contacts: Contact[]) {
  const { saved, named, preferred } = pickNames(contacts);
  return { contact: preferred, name: saved?.name ?? (p?.isSaved ? usableName(p.name) : undefined), pushName: named?.pushName ?? usableName(p?.pushName) ?? usableName(p?.displayName) };
}

export function resolveMessageIdentity(identifier: string, participants: Identity[], getContact: Lookup, requireKnownIdentity = false) {
  const jids = identifier.includes("@") ? [normalizeJid(identifier)] : [`${identifier.replace(/^\+/, "")}@lid`, `${identifier.replace(/^\+/, "")}@s.whatsapp.net`];
  const p = findParticipant(participants, jids), contacts = lookupContacts(p, jids, getContact);
  if ((requireKnownIdentity && !p && !contacts.length) || (!identifier.includes("@") && !p && new Set(contacts.map((c) => c.phoneJid ?? c.id)).size > 1)) return undefined;
  const { contact, name: savedName, pushName } = selectNames(p, contacts), jid = identifier.includes("@") ? identifier : p?.id ?? contact?.phoneJid ?? contact?.id;
  if (!jid) return undefined;
  const name = resolveContactDisplayName({ name: savedName, pushName, phoneNumber: contact?.phone ?? p?.phoneNumber ?? p?.phone, jid: contact?.phoneJid ?? p?.phoneJid ?? jid });
  return { jid, name: name === "Unknown contact" ? undefined : name };
}

export const resolveMentions = (mentionedJids: string[] | undefined, participants: Identity[], getContact: Lookup) =>
  (mentionedJids ?? [])
    .filter((jid) => !normalizeJid(jid).toLowerCase().endsWith("@g.us"))
    .map((jid) => resolveMessageIdentity(jid, participants, getContact) ?? { jid });

export function resolveGroupMention(groupJid: string, chats: Chat[]) {
  const normalized = normalizeJid(groupJid).toLowerCase();
  if (!normalized.endsWith("@g.us")) return undefined;
  const group = chats.find((c) => normalizeJid(c.id).toLowerCase() === normalized && c.group);
  if (!group) return undefined;
  const fallbackId = getDisplayNameFromJid(group.id);
  const name = group.groupName && group.groupName !== fallbackId ? group.groupName : undefined;
  return { groupJid: group.id, name, isMember: group.isMember !== false };
}

export function resolveChatContact(id: string, p: BackendUser | undefined, getContact: Lookup): Contact & { rank?: number } {
  const { contact, name, pushName } = selectNames(p, lookupContacts(p, [id], getContact)), phone = p?.phoneNumber || contact?.phone, phoneJid = p?.phoneJid || contact?.phoneJid;
  return {
    ...contact, id, name, pushName, phone, phoneJid, lidJid: p?.lidJid || contact?.lidJid, isSaved: Boolean(name), rank: p?.rank,
    displayName: resolveContactDisplayName({ name, pushName, phoneNumber: phone, jid: phoneJid || id }),
    contactAvatar: contact?.contactAvatar || p?.avatar || "", statusMessage: contact?.statusMessage || p?.status || "",
  };
}

export const isImeEvent = (event: { isComposing?: boolean; keyCode?: number; key?: string }) =>
  Boolean(event.isComposing || event.keyCode === 229 || event.key === "Process");

export const isPlainKey = (event: { ctrlKey?: boolean; altKey?: boolean; metaKey?: boolean; shiftKey?: boolean }) =>
  !event.ctrlKey && !event.altKey && !event.metaKey && !event.shiftKey;

export const isCtrlOnly = (event: { ctrlKey?: boolean; altKey?: boolean; metaKey?: boolean; shiftKey?: boolean }) =>
  Boolean(event.ctrlKey && !event.altKey && !event.metaKey && !event.shiftKey);

export const hasOpenOverlay = () =>
  typeof document !== "undefined" && Boolean(document.querySelector('dialog[open], [role="dialog"]:not(dialog), [aria-modal="true"]:not(dialog), [popover]:popover-open, [role="menu"]:not([popover])'));

export const hasOpenModalOrMenu = () =>
  typeof document !== "undefined" && Boolean(document.querySelector('dialog[open], [aria-modal="true"]:not(dialog), [popover]:popover-open, [role="menu"]:not([popover]), [role="dialog"][aria-label="Emoji picker"]'));

export const isOverlayTarget = (target: EventTarget | null) =>
  target instanceof Element && Boolean(target.closest('dialog, [role="dialog"], [aria-modal="true"], [role="menu"], [popover]'));

export const isTextEntryTarget = (target: EventTarget | null) =>
  target instanceof Element && (Boolean(target.closest("input, textarea, select")) || (target instanceof HTMLElement && target.isContentEditable && !target.closest("[data-composer]")));

export function restoreFocus(preferred?: HTMLElement | null, fallbackId = "active-chat-panel") {
  if (preferred?.isConnected) preferred.focus();
  else if (typeof document !== "undefined") document.getElementById(fallbackId)?.focus();
}
