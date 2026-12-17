import { createContext, memo, useCallback, useContext, useEffect, useMemo, useRef, useState, type MutableRefObject, type ReactNode, type Ref } from "react";
import { ArrowBendUpLeftIcon, ArrowBendUpRightIcon, ArrowRightIcon, CaretDownIcon, CheckIcon, CheckSquareIcon, CopyIcon, DownloadSimpleIcon, PencilSimpleIcon, PlusIcon, PushPinIcon, PushPinSlashIcon, SmileyIcon, TrashIcon, XIcon } from "@phosphor-icons/react";
import { invoke, isTauri } from "@tauri-apps/api/core";
import { changeMessage, changePin, forwardMessages, getPins, sendReaction, type ForwardResult, type Pin, type Quote } from "../../backend";
import { isUnreadInbound, useCurrentChat } from "../../context/current-chat-provider";
import { ChatsContext, useChats, useContacts, useProfile, useRealtime, type Chat, type Contact, type Message } from "../../context/providers";
import { contactMatches, formatTime, getDisplayNameFromJid, hasOpenModalOrMenu, isImeEvent, isOverlayTarget, isPlainKey, normalizeJid, openPopover, resolveGroupMention, resolveMentions, resolveMessageIdentity, restoreFocus, toMs, useAsyncAction } from "../../utils";
import { MessageStatusIcon, Profile } from "../ui";
import ComposerInput, { EmojiPicker, serializeMentions, type Mention } from "./composer-input";
import { MediaPreview, saveFile } from "./media";
import { formatText, MessageText, type GroupMentionTarget, type MentionTarget } from "./message-text";

const LIMIT = 20;
const pinsCache = new Map<string, Pin[]>();
const SENDER_COLORS = ["text-pink-400", "text-sky-300", "text-teal-300", "text-amber-300", "text-green-300"];
const POPOVER_CLS = "fixed inset-auto m-0 max-h-[calc(100dvh-16px)] max-w-[calc(100vw-16px)] overflow-y-auto border-0 bg-transparent p-0 text-white";
const PANEL_CLS = "w-[232px] max-w-[calc(100vw-16px)] rounded-2xl border border-white/10 bg-rail p-1 text-sm text-white shadow-lg [&>button]:flex [&>button]:w-full [&>button]:items-center [&>button]:gap-3 [&>button]:rounded-lg [&>button]:px-3 [&>button]:py-2 [&>button>svg]:size-4 [&>button:hover]:bg-white/10 [&>button:focus-visible]:bg-white/10";
const DIALOG_CLS = "m-auto max-w-[92vw] rounded-2xl text-white shadow-xl backdrop:bg-black/70";

export const canForward = (m: Message) =>
  m.change !== "revoke" && m.change !== "delete" && !m.pending && m.sent !== false &&
  (m.mediaType ? Boolean(m.attachmentName) && ["image", "video", "audio", "document", "sticker"].includes(m.mediaType) : Boolean(m.message.trim()));

export const toggleID = (ids: string[], id: string, max = Infinity) =>
  ids.includes(id) ? ids.filter((v) => v !== id) : ids.length < max ? [...ids, id] : ids;

export const canChange = (m: Message, kind: "edit" | "revoke", now = Date.now()) => {
  const sent = toMs(m.timestamp);
  return m.isSentFromUser && !m.pending && m.sent !== false && m.change !== "revoke" && m.change !== "delete" &&
    (kind === "revoke" ? now - sent <= 48 * 3600000 : now - sent <= 15 * 60000 && (!m.mediaType || ["image", "video", "document"].includes(m.mediaType)));
};

export function forwardRecipients(chats: Chat[], contacts: Contact[], getContact: (id: string) => Contact | undefined) {
  const entries: { id: string; name: string; contact?: Contact; group: boolean }[] = [], seen = new Set<string>();
  const add = (id: string, contact?: Contact, groupName?: string) => {
    if (!/@(g\.us|lid|s\.whatsapp\.net)$/.test(id)) return;
    const aliases = [id, contact?.id, contact?.phoneJid, contact?.lidJid].filter((a): a is string => Boolean(a));
    if (aliases.some((a) => seen.has(a))) return;
    aliases.forEach((a) => seen.add(a));
    entries.push({ id, contact, group: id.endsWith("@g.us"), name: groupName || contact?.displayName || getDisplayNameFromJid(id) });
  };
  for (const chat of chats) {
    if (chat.group) { if (chat.canSend) add(chat.id, undefined, chat.groupName); }
    else add(chat.id, getContact(chat.id) ?? (typeof chat.contactId === "string" ? getContact(chat.contactId) : undefined));
  }
  for (const contact of contacts) { const id = getContact(contact.id) ?? contact; add(id.phoneJid || id.id, id); }
  return entries;
}

export function getContactColor(contactId: string) {
  let hash = 0;
  for (const ch of contactId) hash = (hash * 31 + ch.charCodeAt(0)) >>> 0;
  return SENDER_COLORS[hash % SENDER_COLORS.length];
}

export function ForwardDialog({ chat, ids, close, done }: { chat: string; ids: string[]; close: () => void; done: (notice: string) => void }) {
  const dialog = useRef<HTMLDialogElement>(null), { chats: { complete } } = useChats(), { contacts, getContact } = useContacts();
  const recipients = useMemo(() => forwardRecipients(complete, contacts, getContact), [complete, contacts, getContact]);
  const [query, search] = useState(""), [count, show] = useState(50), [selected, select] = useState<string[]>([]);
  const [busy, setBusy] = useState(false), [error, setError] = useState(""), [failures, setFailures] = useState<ForwardResult[]>([]);
  const matches = contactMatches(query), visible = recipients.filter((r) => r.name.toLowerCase().includes(query.trim().toLowerCase()) || (r.contact && matches(r.contact)));
  useEffect(() => { dialog.current?.showModal(); }, []);
  async function send() {
    if (busy || !selected.length) return;
    setBusy(true); setError("");
    try {
      const failed = (await forwardMessages(chat, ids, selected)).filter((r) => r.failed.length);
      if (failed.length) setFailures(failed); else done(`Forwarded to ${selected.length} ${selected.length === 1 ? "chat" : "chats"}`);
    } catch (e) { setError(e instanceof TypeError ? "Delivery could not be confirmed. Check destination chats before retrying." : e instanceof Error ? e.message : "Could not forward messages"); }
    finally { setBusy(false); }
  }
  return (
    <dialog ref={dialog} aria-label="Forward messages" aria-modal="true" onCancel={(e) => { e.preventDefault(); if (!busy) close(); }} className={`${DIALOG_CLS} w-[420px] bg-rail backdrop:bg-black/60`}>
      <div className="flex max-h-[80vh] flex-col">
        <header className="flex items-center gap-3 p-4"><button type="button" aria-label="Close forwarding" aria-keyshortcuts="Escape" disabled={busy} onClick={close}><XIcon size={20} /></button><h2 className="font-medium">Forward {ids.length} {ids.length === 1 ? "message" : "messages"}</h2></header>
        {failures.length ? (
          <div className="overflow-auto px-4 pb-4" role="alert">
            <p className="mb-3">Some messages couldn’t be forwarded.</p>
            {failures.map(({ recipient, failed }) => <p key={recipient}>{recipients.find((r) => r.id === recipient)?.name ?? recipient} — {failed.length} of {ids.length} failed</p>)}
            <button type="button" className="mt-4 text-accent" onClick={() => done("Forwarding finished with errors")}>Done</button>
          </div>
        ) : <>
          <input autoFocus type="search" placeholder="Search chats and contacts" aria-label="Search chats and contacts" className="mx-4 mb-2 rounded-lg bg-raised px-3 py-2 text-sm" value={query} onChange={(e) => { search(e.target.value); show(50); }} />
          <div className="h-[45vh] overflow-auto">
            {!visible.length && <p className="p-4 text-secondary">No matching chats or contacts</p>}
            {visible.slice(0, count).map((row) => {
              const checked = selected.includes(row.id);
              return (
                <label key={row.id} className="flex cursor-pointer items-center gap-3 px-5 py-3 hover:bg-raised">
                  <input type="checkbox" checked={checked} disabled={busy || (!checked && selected.length >= LIMIT)} onChange={() => select((cur) => toggleID(cur, row.id, LIMIT))} className="size-4 accent-accent" />
                  <span className="min-w-0 truncate">{row.name}</span><span className="ml-auto text-xs text-secondary">{row.group ? "Group" : row.contact?.phone}</span>
                </label>
              );
            })}
            {visible.length > count && <button type="button" className="p-4 text-accent" onClick={() => show(count + 50)}>Show more</button>}
          </div>
          {error && <p role="alert" className="px-4 text-sm text-red-300">{error}</p>}
          <footer className="flex items-center justify-between gap-2 p-4">
            <span aria-live="polite" className="text-sm">{selected.length} of {LIMIT} selected</span>
            <button type="button" disabled={busy || !selected.length} onClick={() => void send()} className="flex items-center gap-2 rounded-full bg-accent px-4 py-2 text-black disabled:opacity-40">{busy ? "Forwarding…" : "Forward"} <ArrowBendUpRightIcon size={18} /></button>
          </footer>
        </>}
      </div>
    </dialog>
  );
}

export function MessageChangeDialog({ chat, targets, editing, close, completed }: { chat: string; targets: Message[]; editing: boolean; close: () => void; completed: (ids: string[]) => void }) {
  const message = targets[0], dialog = useRef<HTMLDialogElement>(null), { group } = useCurrentChat(), { profile } = useProfile();
  const [remaining, setRemaining] = useState(targets), [value, setValue] = useState(message.message), [mentions, setMentions] = useState<Mention[]>([]);
  const [busy, setBusy] = useState(false), [error, setError] = useState("");
  useEffect(() => { dialog.current?.showModal(); dialog.current?.querySelector<HTMLElement>("[data-composer]")?.focus(); }, []);
  const { text, mentionedJids } = serializeMentions(value, mentions), disabled = busy || text === message.message || (!text && !message.mediaType);
  async function submit(kind: "edit" | "delete" | "revoke") {
    if (busy || (kind === "edit" && disabled)) return;
    setBusy(true); setError("");
    try {
      const ids = [...(message.mentionedJids ?? []), ...mentionedJids];
      const ordered = Array.from(text.matchAll(/@(\d+)/g)).flatMap(([, num]) => { const i = ids.findIndex((id) => id.split("@")[0] === num); return i < 0 ? [] : ids.splice(i, 1); });
      for (const target of remaining) { await changeMessage(chat, target.id, kind, text, ordered); setRemaining((items) => items.filter((item) => item.id !== target.id)); }
      completed(targets.map((t) => t.id));
    } catch (cause) { setError(cause instanceof Error ? cause.message : "Could not change this message"); setBusy(false); }
  }
  const action = "rounded-full px-5 py-2.5 text-sm font-medium text-accent hover:bg-white/5 disabled:opacity-50";
  return (
    <dialog ref={dialog} aria-modal="true" aria-labelledby="change-title" onCancel={(e) => { if (busy) e.preventDefault(); else close(); }} className={`${DIALOG_CLS} w-[460px] bg-raised p-6`}>
      <div className="flex items-center justify-between">
        <h2 id="change-title" className="text-xl font-medium">{editing ? "Edit message" : remaining.length > 1 ? `Delete ${remaining.length} messages?` : "Delete message?"}</h2>
        {editing && <button type="button" disabled={busy} aria-label="Cancel edit" aria-keyshortcuts="Escape" onClick={close}><XIcon size={20} /></button>}
      </div>
      {editing ? <>
        <div className="my-5 ml-auto max-h-40 w-fit max-w-[90%] overflow-auto whitespace-pre-wrap rounded-lg bg-outgoing px-3 py-2 text-sm [overflow-wrap:anywhere]">{message.message || message.mediaType}</div>
        <form className="flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); void submit("edit"); }}>
          <ComposerInput members={group?.contacts} self={profile.id} value={value} readOnly={busy} onChange={(next, ranges) => { setValue(next); setMentions(ranges); }} />
          <button type="submit" aria-label="Save edit" disabled={disabled} className="grid size-10 shrink-0 place-items-center rounded-full bg-accent text-black disabled:opacity-40"><CheckIcon size={22} /></button>
        </form>
      </> : (
        <div className="mt-5 flex flex-col items-end gap-1">
          {remaining.every((item) => canChange(item, "revoke")) && <button type="button" className={action} disabled={busy} onClick={() => void submit("revoke")}>Delete for everyone</button>}
          <button type="button" className={action} disabled={busy} onClick={() => void submit("delete")}>Delete for me</button>
          <button type="button" className={action} disabled={busy} onClick={close}>Cancel</button>
        </div>
      )}
      {busy && targets.length > 1 && <p role="status" className="text-sm text-white/70">Deleted {targets.length - remaining.length} of {targets.length}</p>}
      {error && <p role="alert" className="mt-3 text-sm text-red-300">{error}</p>}
    </dialog>
  );
}

type Actions = {
  selection?: string[]; toggle: (id: string) => void; forward: (ids: string[]) => void; change: (m: Message, editing: boolean) => void;
  react: (m: Message, emoji: string) => void; pickReaction: (m: Message) => void; reply: (m: Message) => void; clear: () => void;
  quote?: Quote; jump: (id: string) => void; target?: { id: string }; pins: Pin[]; pin: (id: string, seconds: number) => void;
  canSend: boolean; notify: (text: string) => void;
};
export const ActionContext = createContext<Actions | null>(null);
export const useActions = () => useContext(ActionContext);

export function PinText({ pin, participants, getContact, completeChats = [] }: { pin: Pin; participants: Contact[]; getContact: (id: string) => Contact | undefined; completeChats?: Chat[] }) {
  return (
    <>
      {pin.mediaType && <span className="mr-1 capitalize">{pin.mediaType}</span>}
      <MessageText value={pin.text || (pin.mediaType ? "" : "Message unavailable")} mentionTargets={resolveMentions(pin.mentionedJids, participants, getContact)} groupMentions={pin.groupMentions} mentionsEveryone={pin.mentionsEveryone} resolveLegacyMention={(id) => resolveMessageIdentity(id, participants, getContact, true)} resolveGroupMention={(groupJid) => resolveGroupMention(groupJid, completeChats)} />
    </>
  );
}

export function QuotePreview({ quote }: { quote: Quote }) {
  const { group, messages } = useCurrentChat(), { getContact } = useContacts(), { profile } = useProfile();
  const own = quote.isFromMe || (profile.id && normalizeJid(quote.senderId) === normalizeJid(profile.id)) || messages.find((m) => m.id === quote.id)?.isSentFromUser;
  const participants = Object.values(group?.contacts ?? {}).filter((c) => c !== undefined);
  const name = own ? "You" : resolveMessageIdentity(quote.senderId, participants, getContact)?.name;
  const color = own ? "text-[#48cd94]" : !group ? "text-[#77d7e0]" : getContactColor(normalizeJid(quote.senderId));
  return (
    <span className={`block min-w-0 flex-1 overflow-hidden rounded-[6px] border-l-[4px] border-current bg-black/20 px-2.5 py-1.5 text-[13px] leading-5 ${color}`}>
      <span className="block truncate font-semibold">{name || "Unknown sender"}</span>
      <span className="block truncate text-white/70">{quote.mediaType && <span className="mr-1 capitalize">{quote.mediaType}</span>}{formatText(quote.text || (quote.mediaType ? "" : "Message unavailable"))}</span>
    </span>
  );
}

export function MessageActions({ chat, canSend, columnClassName, aside, containerRef, escapeRef, children }: {
  chat: string; canSend: boolean; columnClassName?: string; aside?: ReactNode; containerRef?: Ref<HTMLDivElement>; escapeRef?: MutableRefObject<(() => boolean) | null>; children: ReactNode;
}) {
  const { connected, subscribe } = useRealtime(), { group, messages, loadTarget, searchTarget } = useCurrentChat(), { getContact } = useContacts();
  const chatsContext = useContext(ChatsContext);
  const completeChats = chatsContext?.chats.complete ?? [];
  const chatSummary = completeChats.find((c) => c.id === chat);
  const skipInitialPins = chatSummary !== undefined && chatSummary.hasPins === false;
  const connectedRef = useRef(connected); connectedRef.current = connected;
  const [changeTarget, setChangeTarget] = useState<{ targets: Message[]; editing: boolean }>(), [reactionTarget, pickReaction] = useState<Message>();
  const [selection, setSelection] = useState<string[]>(), [forwarding, forward] = useState<string[]>(), [quote, setQuote] = useState<Quote>();
  const [target, setTarget] = useState<{ id: string }>(), [pins, setPins] = useState<Pin[]>([]), [index, setIndex] = useState(0);
  const [notice, notify] = useState(""), [revision, refresh] = useState(0);
  const picker = useRef<HTMLDialogElement>(null), pinMenu = useRef<HTMLDivElement>(null), sending = useRef(new Set<string>()), busy = useRef(false);

  useEffect(() => { if (reactionTarget) picker.current?.showModal(); }, [reactionTarget]);
  useEffect(() => { if (searchTarget) setTarget(searchTarget); }, [searchTarget]);
  useEffect(() => { if (!notice) return; const t = setTimeout(() => notify(""), 3500); return () => clearTimeout(t); }, [notice]);
  useEffect(() => {
    setSelection((ids) => {
      if (!ids?.length) return ids;
      const available = new Set(messages.filter(canForward).map((m) => m.id)), next = ids.filter((id) => available.has(id));
      return next.length === ids.length ? ids : next.length ? next : undefined;
    });
  }, [messages]);
  const dismissAction = useCallback(() => {
    if (forwarding || (!selection && !quote) || hasOpenModalOrMenu()) return false;
    if (selection) { setSelection(undefined); restoreFocus(document.querySelector<HTMLElement>("[data-composer]")); return true; }
    if (quote && !document.querySelector('[data-composer][aria-expanded="true"]')) { setQuote(undefined); document.querySelector<HTMLElement>("[data-composer]")?.focus(); return true; }
    return false;
  }, [forwarding, quote, selection]);
  useEffect(() => {
    if (quote && !selection && !forwarding) document.querySelector<HTMLElement>("[data-composer]")?.focus();
  }, [selection, quote, forwarding]);
  useEffect(() => {
    if (!escapeRef) return;
    escapeRef.current = dismissAction;
    return () => { if (escapeRef.current === dismissAction) escapeRef.current = null; };
  }, [dismissAction, escapeRef]);
  useEffect(() => {
    let gen = 0;
    const load = async (force = false) => {
      if (!force && connectedRef.current && pinsCache.has(chat)) { setPins(pinsCache.get(chat)!); return; }
      const req = ++gen;
      try {
        const next = await getPins(chat);
        if (connectedRef.current) pinsCache.set(chat, next);
        if (gen === req) setPins(next);
      } catch { if (gen === req) notify("Could not load pinned messages"); }
    };
    if (revision > 0 || !skipInitialPins) void load(revision > 0);
    else { pinsCache.delete(chat); setPins([]); }
    const unsub = subscribe((e) => {
      if (e.type === "connected" || e.type === "resync") { pinsCache.clear(); void load(true); }
      else if (e.type === "chat" && e.chatId === chat && (!e.scope || e.scope === "pins")) { pinsCache.delete(chat); void load(true); }
    });
    return () => { gen++; unsub(); };
  }, [chat, subscribe, revision, skipInitialPins]);
  useEffect(() => {
    if (!pins.length) return;
    const timer = setTimeout(() => setPins((cur) => cur.filter((p) => p.expires > Date.now())), Math.min(Math.min(...pins.map((p) => p.expires)) - Date.now() + 1, 2_147_483_647));
    return () => clearTimeout(timer);
  }, [pins]);

  async function react(message: Message, emoji: string) {
    if (!canSend || sending.current.has(message.id)) return;
    sending.current.add(message.id);
    try { await sendReaction(chat, message.id, message.ownReaction === emoji ? "" : emoji); }
    catch (err) { notify(err instanceof Error ? err.message : "Could not send reaction"); }
    finally { sending.current.delete(message.id); }
  }
  async function pin(id: string, seconds: number) {
    if (busy.current) return;
    busy.current = true;
    try { await changePin(chat, id, seconds); setIndex(0); if (!connectedRef.current) refresh((n) => n + 1); }
    catch (err) { notify(err instanceof Error ? err.message : "Could not update pins"); }
    finally { busy.current = false; }
  }

  const reply = (m: Message) => { if (canSend && m.change !== "revoke" && !m.pending && m.sent !== false) setQuote({ id: m.id, senderId: m.contactId, text: m.message, mediaType: m.mediaType, isFromMe: m.isSentFromUser }); };
  const jump = (id: string) => { setTarget({ id }); if (!messages.some((m) => m.id === id)) void loadTarget?.(id); };
  const toggle = (id: string) => setSelection((ids) => toggleID(ids ?? [], id));
  const selectedMessages = selection ? messages.filter((m) => selection.includes(m.id) && canForward(m)) : [];
  const current = pins.length ? pins[index % pins.length] : undefined;
  const participants = Object.values(group?.contacts ?? {}).filter((c) => c !== undefined);

  const column = (
    <div className="contents" onKeyDown={(e) => { if (e.key === "Escape" && !e.defaultPrevented && !isImeEvent(e.nativeEvent) && isPlainKey(e.nativeEvent) && !isOverlayTarget(e.target) && dismissAction()) { e.preventDefault(); e.stopPropagation(); } }}>
      {current && (
        <div className="z-20 flex h-10 w-full shrink-0 items-center gap-3 bg-rail px-4 text-[13px] text-white shadow-sm">
          <button type="button" aria-label={`Pinned message ${index % pins.length + 1} of ${pins.length}. Go to message`}
            className="flex h-full min-w-0 flex-1 items-center gap-3 text-left" onClick={() => { jump(current.id); setIndex((index + 1) % pins.length); }}>
            <span className="flex h-7 w-[3px] flex-col gap-[2px]">{pins.map((p, i) => <span key={p.id} className={`flex-1 rounded-full ${i === index % pins.length ? "bg-accent" : "bg-white/30"}`} />)}</span>
            <PushPinIcon aria-hidden size={18} weight="fill" className="shrink-0 text-[#a8adb0]" />
            <span className="min-w-0 flex-1 truncate"><PinText pin={current} participants={participants} getContact={getContact} completeChats={completeChats} /></span>
          </button>
          {pins.length > 1 && <button type="button" aria-label="Next pinned message" className="py-1 text-[11px] text-white/70" onClick={() => setIndex((index + 1) % pins.length)}>{index % pins.length + 1}/{pins.length}</button>}
          {canSend && <button type="button" aria-label="Pinned message options" className="text-white/65" onClick={(e) => openPopover(pinMenu.current, e.currentTarget, { toggle: true })}><CaretDownIcon size={16} /></button>}
          <div ref={pinMenu} popover="auto" role="menu" className={`${POPOVER_CLS} ${PANEL_CLS}`} onClick={() => pinMenu.current?.hidePopover()}>
            <button type="button" role="menuitem" onClick={() => jump(current.id)}><ArrowRightIcon size={16} />Go to message</button>
            <button type="button" role="menuitem" onClick={() => void pin(current.id, 0)}><PushPinSlashIcon aria-hidden size={16} />Unpin</button>
          </div>
        </div>
      )}
      {notice && <div role="status" className="absolute top-16 z-40 rounded-lg bg-[#303537] px-4 py-2 text-sm text-white">{notice}</div>}
      <dialog ref={picker} aria-modal="true" aria-label="Choose a reaction" onClose={() => pickReaction(undefined)}
        className="m-auto w-[328px] max-w-[92vw] rounded-xl bg-rail backdrop:bg-black/40" onClick={(e) => { if (e.target === e.currentTarget) picker.current?.close(); }}>
        {reactionTarget && <EmojiPicker inline id="reaction-picker" onDismiss={() => picker.current?.close()} onSelect={(emoji) => { picker.current?.close(); void react(reactionTarget, emoji); }} />}
      </dialog>
      {changeTarget && <MessageChangeDialog chat={chat} {...changeTarget} close={() => setChangeTarget(undefined)} completed={(ids) => { setChangeTarget(undefined); if (selection) setSelection(undefined); if (quote && ids.includes(quote.id)) setQuote(undefined); }} />}
      {children}
      {selection && (
        <div className="z-30 flex w-full items-center gap-4 bg-rail px-5 py-4 text-white">
          <button type="button" aria-keyshortcuts="Escape" onClick={() => setSelection(undefined)}>Cancel</button>
          <span aria-live="polite">{selection.length} selected</span>
          <button type="button" className="ml-auto flex items-center gap-2 text-accent disabled:opacity-40" disabled={!selectedMessages.length} onClick={() => setChangeTarget({ targets: selectedMessages, editing: false })}>Delete <TrashIcon size={20} /></button>
          <button type="button" className="flex items-center gap-2 text-accent disabled:opacity-40" disabled={!selection.length} onClick={() => forward(selection)}>Forward <ArrowBendUpRightIcon size={20} /></button>
        </div>
      )}
      {forwarding && <ForwardDialog chat={chat} ids={forwarding} close={() => forward(undefined)} done={(msg) => { forward(undefined); setSelection(undefined); notify(msg); }} />}
    </div>
  );

  return (
    <ActionContext.Provider value={{ selection, toggle, forward, change: (m, editing) => setChangeTarget({ targets: [m], editing }), react, pickReaction, reply, quote, clear: () => setQuote(undefined), jump, target, pin, pins, canSend, notify }}>
      {aside !== undefined || columnClassName !== undefined ? (
        <div ref={containerRef} className="@container relative flex min-h-0 flex-1 overflow-hidden">
          <div className={columnClassName}>{column}</div>
          {aside}
        </div>
      ) : column}
    </ActionContext.Provider>
  );
}

const ReactionBar = ({ message, actions }: { message: Message; actions: Actions }) => actions.canSend ? (
  <div className="flex w-[246px] max-w-[calc(100vw-16px)] items-center justify-between rounded-full border border-white/10 bg-rail p-1 text-[19px] [&>button]:grid [&>button]:size-8 [&>button]:place-items-center [&>button]:rounded-full">
    {["👍", "❤️", "😂", "😮", "😢", "🙏"].map((emoji) => <button key={emoji} type="button" role="menuitem" className={message.ownReaction === emoji ? "bg-selected" : ""} onClick={() => actions.react(message, emoji)}>{emoji}</button>)}
    <button type="button" role="menuitem" aria-label="More reactions" onClick={() => actions.pickReaction(message)}><PlusIcon size={18} /></button>
  </div>
) : null;

function Reaction({ message, actions }: { message: Message; actions: Actions | null }) {
  const menu = useRef<HTMLDivElement>(null);
  if (!actions?.canSend || message.change === "revoke" || message.pending || message.sent === false) return null;
  return (
    <div className="opacity-0 transition-opacity group-hover/message:opacity-100 focus-within:opacity-100">
      <button type="button" aria-label="React" aria-haspopup="menu" className="flex rounded-full text-white/40" onClick={(e) => openPopover(menu.current, e.currentTarget, { toggle: true })}><SmileyIcon size={20} /></button>
      <div ref={menu} popover="auto" role="menu" className={POPOVER_CLS} onClick={() => menu.current?.hidePopover()}><ReactionBar message={message} actions={actions} /></div>
    </div>
  );
}

function MessageMenu({ message, actions }: { message: Message; actions: Actions | null }) {
  const menu = useRef<HTMLDivElement>(null), dialog = useRef<HTMLDialogElement>(null);
  if (!actions || actions.selection || message.pending || message.sent === false) return null;
  const pinned = actions.pins.some((p) => p.id === message.id), active = message.change !== "revoke";
  const items: Array<[boolean, ReactNode, string, () => void]> = [
    [active && actions.canSend, <ArrowBendUpLeftIcon key="i" size={16} />, "Reply", () => actions.reply(message)],
    [active && Boolean(message.message), <CopyIcon key="i" size={16} />, "Copy", () => { void navigator.clipboard.writeText(message.message).catch(() => actions.notify("Could not copy message")); }],
    [active && canForward(message), <ArrowBendUpRightIcon key="i" size={16} />, "Forward", () => actions.forward([message.id])],
    [active && canForward(message), <CheckSquareIcon key="i" size={16} />, "Select messages", () => actions.toggle(message.id)],
    [active && actions.canSend, <SmileyIcon key="i" size={16} />, "React", () => actions.pickReaction(message)],
    [active && actions.canSend, pinned ? <PushPinSlashIcon key="i" size={16} /> : <PushPinIcon key="i" size={16} />, pinned ? "Unpin" : "Pin", () => { if (pinned) actions.pin(message.id, 0); else { dialog.current?.querySelector("form")?.reset(); dialog.current?.showModal(); } }],
    [active && actions.canSend && canChange(message, "edit"), <PencilSimpleIcon key="i" size={16} />, "Edit", () => actions.change(message, true)],
    [true, <TrashIcon key="i" size={16} />, "Delete", () => actions.change(message, false)],
  ];
  return (
    <div className="absolute right-0 top-0 z-10">
      <button type="button" aria-label="Message actions" aria-haspopup="menu" className="pointer-events-none flex h-8 w-11 justify-end rounded-tr-lg bg-transparent pr-1 pt-0.5 text-white/70 opacity-0 transition-opacity hover:bg-transparent group-hover/bubble:pointer-events-auto group-hover/bubble:opacity-100 focus-visible:pointer-events-auto focus-visible:opacity-100" onClick={(e) => openPopover(menu.current, e.currentTarget, { toggle: true })}><CaretDownIcon size={16} /></button>
      <div ref={menu} popover="auto" role="menu" className={POPOVER_CLS} onClick={() => { if (menu.current?.matches(":popover-open")) menu.current.hidePopover(); }}>
        {active && <ReactionBar message={message} actions={actions} />}
        <div className={`mx-auto ${PANEL_CLS} ${actions.canSend ? "mt-1" : ""}`}>{items.filter(([show]) => show).map(([, icon, label, onClick]) => <button key={label} type="button" role="menuitem" onClick={onClick}>{icon}{label}</button>)}</div>
      </div>
      <dialog ref={dialog} aria-modal="true" aria-label="Pin message" className={`${DIALOG_CLS} w-[365px] bg-raised p-6`}>
        <form method="dialog" onSubmit={(e) => { if ((e.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "pin") actions.pin(message.id, Number(new FormData(e.currentTarget).get("seconds"))); }}>
          <h2 className="mb-3 text-xl font-medium">Pin message</h2>
          <p className="mb-3 text-sm text-white/65">How long should this message stay pinned for everyone in the chat?</p>
          {[86400, 604800, 2592000].map((d, i) => <label key={d} className="flex items-center py-3 text-[15px]"><input className="mr-4 size-5 accent-accent" type="radio" name="seconds" defaultChecked={i === 1} value={d} />{["24 hours", "7 days", "30 days"][i]}</label>)}
          <div className="mt-6 flex items-center justify-end gap-3 text-sm font-medium"><button className="rounded-full px-4 py-2 text-accent hover:bg-white/5" value="cancel">Cancel</button><button className="rounded-full bg-accent px-5 py-2 text-black" value="pin">Pin</button></div>
        </form>
      </dialog>
    </div>
  );
}

function AttachmentDownload({ chatJid, id, filename, mediaType }: { chatJid?: string; id: string; filename?: string; mediaType: string }) {
  const download = useAsyncAction("Could not save attachment. Try again.", true);
  if (!filename || !chatJid) return <p className="text-sm text-white/70">{mediaType} attachment unavailable</p>;
  return (
    <div className="mb-1 min-w-0">
      <MediaPreview chatId={chatJid} messageId={id} filename={filename} kind={mediaType} />
      <button type="button" disabled={download.busy} aria-label={`Download ${filename}`} className="flex max-w-full items-center gap-2 rounded px-1 py-1 text-sm text-white hover:bg-white/10 disabled:opacity-70" onClick={() => void download.run(() => isTauri() ? invoke("save_attachment", { chatId: chatJid, messageId: id, filename }) : saveFile(chatJid, { messageId: id, filename }))}>
        <DownloadSimpleIcon aria-hidden size={18} /><span className="truncate" title={filename}>{filename}</span>
      </button>
      {download.busy && <p role="status" className="text-xs text-white/70">Downloading…</p>}
      {download.error && <p role="alert" className="text-xs text-red-300">{download.error}</p>}
    </div>
  );
}

export const MessageRow = memo(function MessageRow({ message, isGroup, senderName, senderAvatar, mentionTargets, resolveLegacyMention, resolveGroupMention, onOpenMention, showSender, blueTickEnabled, compact, isLast }: {
  message: Message; isGroup: boolean; senderName?: string; senderAvatar?: string; mentionTargets?: MentionTarget[];
  resolveLegacyMention?: (id: string) => MentionTarget | undefined; resolveGroupMention?: (groupJid: string) => GroupMentionTarget | undefined;
  onOpenMention: (jid: string) => void; showSender: boolean; blueTickEnabled: boolean; compact: boolean; isLast: boolean;
}) {
  const actions = useActions(), selected = actions?.selection?.includes(message.id), selectable = actions?.selection && canForward(message);
  const bubble = (
    <div data-unread-message-id={isUnreadInbound(message) ? message.id : undefined}
      onDoubleClick={(e) => { if (!(e.target as Element).closest("button,a,[data-message-text]") && !message.pending) actions?.reply(message); }}
      className={`group/bubble ${showSender ? "message-start" : ""} relative min-w-0 rounded-[8px] px-[9px] py-1.5 shadow-sm ${message.isSentFromUser ? "bg-outgoing" : "bg-incoming"}`}>
      <MessageMenu message={message} actions={actions} />
      {isGroup && !message.isSentFromUser && showSender && <p className={`mb-1 truncate text-sm font-medium ${getContactColor(message.contactId)}`}>{senderName}</p>}
      {message.quote && <button type="button" className="-mx-1 mb-1 block w-[calc(100%+8px)] text-left" onClick={() => actions?.jump(message.quote!.id)}><QuotePreview quote={message.quote} /></button>}
      {message.mediaType && <AttachmentDownload key={message.id} chatJid={message.chatJid} id={message.id} filename={message.attachmentName} mediaType={message.mediaType} />}
      <div className="flow-root text-sm leading-5 text-white [overflow-wrap:anywhere]">
        <span data-message-text className={message.change === "revoke" ? "italic text-white/60" : "whitespace-pre-wrap"}>
          <MessageText value={message.message} mentionTargets={mentionTargets} groupMentions={message.groupMentions} mentionsEveryone={message.mentionsEveryone} resolveLegacyMention={resolveLegacyMention} resolveGroupMention={resolveGroupMention} onOpenMention={onOpenMention} />
        </span>
        <span className="float-right ml-2 mt-1 inline-flex items-center gap-1 whitespace-nowrap text-[11px] leading-4 text-white/60">
          {actions?.pins.some((p) => p.id === message.id) && <PushPinIcon aria-label="Pinned" role="img" size={14} weight="fill" className="shrink-0 text-[#a8adb0]" />}
          {message.change === "edit" && <span>Edited</span>}
          <span>{formatTime(message.timestamp)}</span>
          {message.change !== "revoke" && <MessageStatusIcon isSentFromUser={message.isSentFromUser} read={message.read} delivered={message.delivered} sent={message.sent} pending={message.pending} blueTickEnabled={blueTickEnabled} isInMessage />}
        </span>
      </div>
    </div>
  );
  return (
    <div data-message-row={message.id}
      onClick={selectable ? (e) => { if (!(e.target instanceof HTMLInputElement)) actions?.toggle(message.id); } : undefined}
      onDoubleClick={(e) => {
        if (actions?.selection || e.target !== e.currentTarget || !actions?.canSend) return;
        const c = e.currentTarget.firstElementChild?.getBoundingClientRect();
        if (c && (message.isSentFromUser ? e.clientX < c.left : e.clientX > c.right)) actions.reply(message);
      }}
      className={`group/message relative flex w-full flex-col pr-4 ${selected ? "bg-accent/15" : ""} ${selectable ? "cursor-pointer pl-12" : "pl-4"} ${message.isSentFromUser ? "items-end" : "items-start"} ${message.reactions?.length ? "pb-1" : isLast ? "pb-0" : compact ? "pb-0.5" : "pb-3"}`}>
      {selectable && <input type="checkbox" aria-label={`Select message ${message.message || message.mediaType}`} checked={selected} onChange={() => actions?.toggle(message.id)} className="absolute left-4 top-2 size-4 accent-accent" />}
      <div inert={Boolean(actions?.selection)} className={`relative flex min-w-0 items-center gap-2 ${isGroup ? "max-w-[min(100%,calc(60%+5rem))]" : "max-w-[min(92%,calc(70%+3rem))]"} ${message.isSentFromUser ? "justify-end" : "justify-start"}`}>
        {message.isSentFromUser && <Reaction message={message} actions={actions} />}
        {!isGroup || message.isSentFromUser ? bubble : <div className="flex min-w-0 max-w-full items-start gap-2"><div className="size-8 shrink-0">{showSender && <Profile size="8" url={senderAvatar} />}</div>{bubble}</div>}
        {!message.isSentFromUser && <Reaction message={message} actions={actions} />}
      </div>
      {message.reactions?.length ? (
        <ul aria-label="Reactions" className={`relative z-20 -mt-1 flex max-w-full flex-wrap gap-1 px-3 text-xs text-white ${message.isSentFromUser ? "justify-end" : "justify-start"}`}>
          {message.reactions.map(({ emoji, count }) => (
            <li key={emoji} className={`flex items-center gap-1 rounded-full border px-1.5 py-0.5 tabular-nums ${emoji === message.ownReaction ? "border-accent bg-selected" : "border-white/15 bg-panel"}`}>
              {emoji}{count > 1 && <span>{count}</span>}{emoji === message.ownReaction && <span className="sr-only">Includes your reaction</span>}
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
});
