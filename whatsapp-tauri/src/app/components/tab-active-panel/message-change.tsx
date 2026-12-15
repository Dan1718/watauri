import { CheckIcon, XIcon } from "@phosphor-icons/react";
import { useEffect, useRef, useState } from "react";
import { changeMessage } from "../../backend";
import type { Message } from "../../context/chats-provider";
import { useCurrentChat } from "../../hooks/use-current-chat";
import { useProfile } from "../../hooks/use-profile";
import ComposerInput from "./composer-input";
import { serializeMentions, type Mention } from "./composer-mentions";

export function canChange(message: Message, kind: "edit" | "revoke", now = Date.now()) {
  const sent = typeof message.timestamp === "number" ? message.timestamp : Date.parse(message.timestamp);
  return message.isSentFromUser && !message.pending && message.sent !== false && message.change !== "revoke" && message.change !== "delete" &&
    (kind === "revoke" ? now - sent <= 48 * 3600000 :
      now - sent <= 15 * 60000 && (!message.mediaType || ["image", "video", "document"].includes(message.mediaType)));
}

type Props = { chat: string; targets: Message[]; editing: boolean; close: () => void; completed: (ids: string[]) => void };

export function MessageChangeDialog({ chat, targets, editing, close, completed }: Props) {
  const message = targets[0];
  const [remaining, setRemaining] = useState(targets);
  const dialog = useRef<HTMLDialogElement>(null);
  const { group } = useCurrentChat();
  const { profile } = useProfile();
  const [value, setValue] = useState(message.message);
  const [mentions, setMentions] = useState<Mention[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    dialog.current?.showModal();
    dialog.current?.querySelector<HTMLElement>("[data-composer]")?.focus();
  }, []);
  const { text, mentionedJids } = serializeMentions(value, mentions);
  const disabled = busy || text === message.message || (!text && !message.mediaType);

  async function submit(kind: "edit" | "delete" | "revoke") {
    if (busy || (kind === "edit" && disabled)) return;
    setBusy(true);
    setError("");
    try {
      // Preserve original mention tokens that were left intact in the editor.
      const ids = [...(message.mentionedJids ?? []), ...mentionedJids];
      const ordered = Array.from(text.matchAll(/@(\d+)/g)).flatMap(([, number]) => {
        const index = ids.findIndex(id => id.split("@")[0] === number);
        return index < 0 ? [] : ids.splice(index, 1);
      });
      for (const target of remaining) {
        await changeMessage(chat, target.id, kind, text, ordered);
        setRemaining(items => items.filter(item => item.id !== target.id));
      }
      completed(targets.map(target => target.id));
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : "Could not change this message");
      setBusy(false);
    }
  }

  const action = "rounded-full px-5 py-2.5 text-sm font-medium text-accent hover:bg-white/5 disabled:opacity-50";
  return <dialog ref={dialog} aria-labelledby="change-title" onCancel={event => {
    if (busy) event.preventDefault();
    else close();
  }} className="m-auto w-[460px] max-w-[92vw] rounded-2xl bg-raised p-6 text-white shadow-xl backdrop:bg-black/70">
    <div className="flex items-center justify-between">
      <h2 id="change-title" className="text-xl font-medium">{editing ? "Edit message" : remaining.length > 1 ? `Delete ${remaining.length} messages?` : "Delete message?"}</h2>
      {editing && <button type="button" disabled={busy} aria-label="Cancel edit" onClick={close}><XIcon size={20} /></button>}
    </div>
    {editing ? <>
      <div className="my-5 ml-auto max-h-40 w-fit max-w-[90%] overflow-auto whitespace-pre-wrap rounded-lg bg-outgoing px-3 py-2 text-sm [overflow-wrap:anywhere]">
        {message.message || message.mediaType}
      </div>
      <form className="flex items-end gap-2" onSubmit={event => { event.preventDefault(); void submit("edit"); }}>
        <ComposerInput members={group?.contacts} self={profile.id} value={value} readOnly={busy}
          onChange={(next, ranges) => { setValue(next); setMentions(ranges); }} />
        <button type="submit" aria-label="Save edit" disabled={disabled}
          className="grid size-10 shrink-0 place-items-center rounded-full bg-accent text-black disabled:opacity-40"><CheckIcon size={22} /></button>
      </form>
    </> : <div className="mt-5 flex flex-col items-end gap-1">
      {remaining.every(item => canChange(item, "revoke")) && <button className={action} disabled={busy} onClick={() => void submit("revoke")}>Delete for everyone</button>}
      <button className={action} disabled={busy} onClick={() => void submit("delete")}>Delete for me</button>
      <button className={action} disabled={busy} onClick={close}>Cancel</button>
    </div>}
    {busy && targets.length > 1 && <p role="status" className="text-sm text-white/70">Deleted {targets.length - remaining.length} of {targets.length}</p>}
    {error && <p role="alert" className="mt-3 text-sm text-red-300">{error}</p>}
  </dialog>;
}
