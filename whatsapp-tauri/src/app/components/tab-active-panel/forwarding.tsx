import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowBendUpRightIcon, XIcon } from "@phosphor-icons/react";
import { forwardMessages, type ForwardResult } from "../../backend";
import type { Chat, Message } from "../../context/chats-provider";
import type { Contact } from "../../context/contacts-provider";
import { useChats } from "../../hooks/use-chats";
import { useContacts } from "../../hooks/use-contacts";
import { getDisplayNameFromJid } from "../../utils";
import { contactMatches } from "../../utils/contact-lookup";

const limit = 20;

export function canForward(message: Message) {
  if (message.change === "revoke" || message.change === "delete" || message.pending || message.sent === false) return false;
  return message.mediaType
    ? Boolean(message.attachmentName) && ["image", "video", "audio", "document", "sticker"].includes(message.mediaType)
    : Boolean(message.message.trim());
}

export function toggleID(ids: string[], id: string, max = Infinity) {
  if (ids.includes(id)) return ids.filter(value => value !== id);
  return ids.length < max ? [...ids, id] : ids;
}

type Recipient = { id: string; name: string; contact?: Contact; group: boolean };

export function forwardRecipients(chats: Chat[], contacts: Contact[], getContact: (id: string) => Contact | undefined) {
  const entries: Recipient[] = [];
  const seen = new Set<string>();
  function add(id: string, contact?: Contact, groupName?: string) {
    if (!/@(g\.us|lid|s\.whatsapp\.net)$/.test(id)) return;
    const aliases = [id, contact?.id, contact?.phoneJid, contact?.lidJid];
    if (aliases.some(alias => alias && seen.has(alias))) return;
    for (const alias of aliases) if (alias) seen.add(alias);
    entries.push({ id, contact, group: id.endsWith("@g.us"),
      name: groupName || contact?.displayName || getDisplayNameFromJid(id) });
  }
  for (const chat of chats) {
    if (chat.group) {
      if (chat.canSend) add(chat.id, undefined, chat.groupName);
    } else {
      add(chat.id, getContact(chat.id) ?? (typeof chat.contactId === "string" ? getContact(chat.contactId) : undefined));
    }
  }
  for (const contact of contacts) {
    const identity = getContact(contact.id) ?? contact;
    add(identity.phoneJid || identity.id, identity);
  }
  return entries;
}

export function ForwardDialog({ chat, ids, close, done }: {
  chat: string; ids: string[]; close: () => void; done: (notice: string) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const { chats: { complete } } = useChats();
  const { contacts, getContact } = useContacts();
  const recipients = useMemo(() => forwardRecipients(complete, contacts, getContact), [complete, contacts, getContact]);
  const [query, search] = useState("");
  const [count, show] = useState(50);
  const [selected, select] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [failures, setFailures] = useState<ForwardResult[]>([]);
  const matches = contactMatches(query);
  const visible = recipients.filter(row => row.name.toLowerCase().includes(query.trim().toLowerCase())
    || (row.contact && matches(row.contact)));
  useEffect(() => { dialog.current?.showModal(); }, []);

  async function send() {
    if (busy || !selected.length) return;
    setBusy(true);
    setError("");
    try {
      const results = await forwardMessages(chat, ids, selected);
      const failed = results.filter(result => result.failed.length);
      if (failed.length) setFailures(failed);
      else done(`Forwarded to ${selected.length} ${selected.length === 1 ? "chat" : "chats"}`);
    } catch (e) {
      setError(e instanceof TypeError ? "Delivery could not be confirmed. Check destination chats before retrying."
        : e instanceof Error ? e.message : "Could not forward messages");
    } finally {
      setBusy(false);
    }
  }

  return <dialog ref={dialog} aria-label="Forward messages" aria-modal="true"
    onCancel={event => { event.preventDefault(); if (!busy) close(); }}
    className="m-auto w-[420px] max-w-[92vw] rounded-2xl bg-rail text-white shadow-xl backdrop:bg-black/60">
    <div className="flex max-h-[80vh] flex-col">
      <header className="flex items-center gap-3 p-4">
        <button aria-label="Close forwarding" disabled={busy} onClick={close}><XIcon size={20} /></button>
        <h2 className="font-medium">Forward {ids.length} {ids.length === 1 ? "message" : "messages"}</h2>
      </header>
      {failures.length ? <div className="overflow-auto px-4 pb-4" role="alert">
        <p className="mb-3">Some messages couldn’t be forwarded.</p>
        {failures.map(({ recipient, failed }) => <p key={recipient}>
          {recipients.find(row => row.id === recipient)?.name ?? recipient} — {failed.length} of {ids.length} failed
        </p>)}
        <button className="mt-4 text-accent" onClick={() => done("Forwarding finished with errors")}>Done</button>
      </div> : <>
        <input autoFocus type="search" placeholder="Search chats and contacts" aria-label="Search chats and contacts"
          className="mx-4 mb-2 rounded-lg bg-raised px-3 py-2 text-sm" value={query}
          onChange={event => { search(event.target.value); show(50); }} />
        <div className="h-[45vh] overflow-auto">
          {!visible.length && <p className="p-4 text-secondary">No matching chats or contacts</p>}
          {visible.slice(0, count).map(row => {
            const checked = selected.includes(row.id);
            return <label key={row.id} className="flex cursor-pointer items-center gap-3 px-5 py-3 hover:bg-raised">
              <input type="checkbox" checked={checked} disabled={busy || (!checked && selected.length >= limit)}
                onChange={() => select(ids => toggleID(ids, row.id, limit))} className="size-4 accent-accent" />
              <span className="min-w-0 truncate">{row.name}</span>
              <span className="ml-auto text-xs text-secondary">{row.group ? "Group" : row.contact?.phone}</span>
            </label>;
          })}
          {visible.length > count && <button className="p-4 text-accent" onClick={() => show(count + 50)}>Show more</button>}
        </div>
        {error && <p role="alert" className="px-4 text-sm text-red-300">{error}</p>}
        <footer className="flex items-center justify-between gap-2 p-4">
          <span aria-live="polite" className="text-sm">{selected.length} of {limit} selected</span>
          <button disabled={busy || !selected.length} onClick={() => void send()}
            className="flex items-center gap-2 rounded-full bg-accent px-4 py-2 text-black disabled:opacity-40">
            {busy ? "Forwarding…" : "Forward"} <ArrowBendUpRightIcon size={18} />
          </button>
        </footer>
      </>}
    </div>
  </dialog>;
}
