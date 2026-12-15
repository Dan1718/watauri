import { EmojiPicker } from "./composer-input";
import { ForwardDialog, canForward, toggleID } from "./forwarding";
import { canChange, MessageChangeDialog } from "./message-change";
import { ArrowBendUpRightIcon, CheckSquareIcon, PencilSimpleIcon, TrashIcon, PlusIcon, SmileyIcon, ArrowBendUpLeftIcon, ArrowRightIcon, CopyIcon, CaretDownIcon } from "@phosphor-icons/react";
import PinIcon from "./pin-icon";
import { createContext, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { sendReaction, changePin, getPins, type Pin, type Quote } from "../../backend";
import type { Message } from "../../context/chats-provider";
import { useRealtime } from "../../context/realtime-provider";
import { useCurrentChat } from "../../hooks/use-current-chat";
import { useContacts } from "../../hooks/use-contacts";
import { useProfile } from "../../hooks/use-profile";
import { normalizeJid } from "../../utils";
import { resolveMessageIdentity } from "../../utils/message-identity";
import { MessageText } from "./message-text";
import { formatText } from "./formatted-text";

const senderColors = [
  "text-pink-400",
  "text-sky-300",
  "text-teal-300",
  "text-amber-300",
  "text-green-300",
];

export function getContactColor(contactId: string) {
  let hash = 0;
  for (const character of contactId) hash = (hash * 31 + character.charCodeAt(0)) >>> 0;
  return senderColors[hash % senderColors.length];
}

type Actions = {
  selection?: string[];
  toggle: (id: string) => void;
  forward: (ids: string[]) => void;
  change: (message: Message, editing: boolean) => void;
  react: (message: Message, emoji: string) => void;
  pickReaction: (message: Message) => void;
  reply: (message: Message) => void;
  clear: () => void;
  quote?: Quote;
  jump: (id: string) => void;
  target?: { id: string };
  pins: Pin[];
  pin: (id: string, seconds: number) => void;
  canSend: boolean;
  notify: (text: string) => void;
};
const ActionContext = createContext<Actions | null>(null);
export const useActions = () => useContext(ActionContext);

export function QuotePreview({ quote }: { quote: Quote }) {
  const { group, messages } = useCurrentChat();
  const { getContact } = useContacts();
  const { profile } = useProfile();
  const own = quote.isFromMe || (profile.id && normalizeJid(quote.senderId) === normalizeJid(profile.id))
    || messages.find(m => m.id === quote.id)?.isSentFromUser;
  const name = own ? "You" : resolveMessageIdentity(quote.senderId, Object.values(group?.contacts ?? {}).filter(c => c !== undefined), getContact)?.name;
  const color = own ? "text-[#48cd94]" : !group ? "text-[#77d7e0]" : getContactColor(normalizeJid(quote.senderId));
  return (
    <span className={`block min-w-0 flex-1 overflow-hidden rounded-[6px] border-l-[4px] border-current bg-black/20 px-2.5 py-1.5 text-[13px] leading-5 ${color}`}>
      <span className="block truncate font-semibold">{name || "Unknown sender"}</span>
      <span className="block truncate text-white/70">
        {quote.mediaType && <span className="mr-1 capitalize">{quote.mediaType}</span>}
        {formatText(quote.text || (quote.mediaType ? "" : "Message unavailable"))}
      </span>
    </span>
  );
}

function PinnedText({ pin }: { pin: Pin }) {
  const { group } = useCurrentChat();
  const { getContact } = useContacts();
  const participants = Object.values(group?.contacts ?? {}).filter(c => c !== undefined);
  return <MessageText
    value={pin.text || (pin.mediaType ? "" : "Message unavailable")}
    mentionTargets={pin.mentionedJids?.map(jid => resolveMessageIdentity(jid, participants, getContact) ?? { jid })}
    resolveLegacyMention={id => resolveMessageIdentity(id, participants, getContact, true)}
  />;
}

export function MessageActions({ chat, canSend, children }: { chat: string; canSend: boolean; children: ReactNode }) {
  const { subscribe } = useRealtime();
  const { messages, loadTarget, searchTarget } = useCurrentChat();
  const [changeTarget, setChangeTarget] = useState<{ targets: Message[]; editing: boolean }>();
  const [reactionTarget, pickReaction] = useState<Message>();
  const picker = useRef<HTMLDialogElement>(null);
  const sending = useRef(new Set<string>());
  useEffect(() => {
    if (reactionTarget) picker.current?.showModal();
  }, [reactionTarget]);

  async function react(message: Message, emoji: string) {
    if (!canSend || sending.current.has(message.id)) return;
    sending.current.add(message.id);
    try {
      await sendReaction(chat, message.id, message.ownReaction === emoji ? "" : emoji);
    } catch (error) {
      notify(error instanceof Error ? error.message : "Could not send reaction");
    } finally {
      sending.current.delete(message.id);
    }
  }

  const [selection, setSelection] = useState<string[]>();
  useEffect(() => {
    setSelection(ids => {
      if (!ids?.length) return ids;
      const available = new Set(messages.filter(canForward).map(m => m.id));
      const next = ids.filter(id => available.has(id));
      return next.length === ids.length ? ids : next.length ? next : undefined;
    });
  }, [messages]);
  const [forwarding, forward] = useState<string[]>();
  const toggle = (id: string) => setSelection(ids => toggleID(ids ?? [], id));
  useEffect(() => {
    if (!selection || forwarding) return;
    function cancel(event: KeyboardEvent) {
      if (event.key !== "Escape" || document.querySelector('dialog[open], [role="menu"]:popover-open')) return;
      event.preventDefault();
      setSelection(undefined);
    }
    document.addEventListener("keydown", cancel, true);
    return () => document.removeEventListener("keydown", cancel, true);
  }, [selection, forwarding]);

  const [quote, setQuote] = useState<Quote>();
  const [target, setTarget] = useState<{id: string}>();
  useEffect(() => {
    if (searchTarget) setTarget(searchTarget);
  }, [searchTarget]);
  const [pins, setPins] = useState<Pin[]>([]);
  const pinMenu = useRef<HTMLDivElement>(null);
  const [index, setIndex] = useState(0);
  const [notice, notify] = useState("");
  const [revision, refresh] = useState(0);
  const busy = useRef(false);
  useEffect(() => {
    if (!notice) return;
    const timer = setTimeout(() => notify(""), 3500);
    return () => clearTimeout(timer);
  }, [notice]);
  useEffect(() => {
    let generation = 0;
    const load = async () => {
      const request = ++generation;
      try {
        const next = await getPins(chat);
        if (generation === request) setPins(next);
      } catch {
        if (generation === request) notify("Could not load pinned messages");
      }
    };
    void load();
    const unsubscribe = subscribe(event => {
      if (event.type === "connected" || event.type === "resync" || event.type === "sync" ||
        (event.type === "chat" && event.chatId === chat)) void load();
    });
    return () => { generation++; unsubscribe(); };
  }, [chat, subscribe, revision]);
  useEffect(() => {
    if (!pins.length) return;
    const delay = Math.min(...pins.map(pin => pin.expires)) - Date.now();
    const timer = setTimeout(() => setPins(current => current.filter(pin => pin.expires > Date.now())), Math.min(delay + 1, 2_147_483_647));
    return () => clearTimeout(timer);
  }, [pins]);
  useEffect(() => {
    if (!quote || selection || forwarding) return;
    document.querySelector<HTMLElement>("[data-composer]")?.focus();
    const cancel = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !event.defaultPrevented && !document.querySelector('[data-composer][aria-expanded="true"]') && !document.querySelector('dialog[open], [role="menu"]:popover-open')) {
        event.preventDefault();
        setQuote(undefined);
      }
    };
    document.addEventListener("keydown", cancel, true);
    return () => document.removeEventListener("keydown", cancel, true);
  }, [quote, selection, forwarding]);
  function reply(m: Message) {
    if (!canSend || m.change === "revoke" || m.pending || m.sent === false) return;
    setQuote({ id: m.id, senderId: m.contactId, text: m.message, mediaType: m.mediaType, isFromMe: m.isSentFromUser });
  }
  function jump(id: string) {
    setTarget({ id });
    if (!messages.some(m => m.id === id)) void loadTarget?.(id);
  }
  async function pin(id: string, seconds: number) {
    if (busy.current) return;
    busy.current = true;
    try {
      await changePin(chat, id, seconds);
      setIndex(0);
      refresh(n => n + 1);
    } catch (error) {
      notify(error instanceof Error ? error.message : "Could not update pins");
    } finally {
      busy.current = false;
    }
  }
  const selectedMessages = selection ? messages.filter(m => selection.includes(m.id) && canForward(m)) : [];
  const current = pins.length ? pins[index % pins.length] : undefined;
  return (
    <ActionContext.Provider value={{ selection, toggle, forward, change: (message, editing) => setChangeTarget({ targets: [message], editing }), react, pickReaction, reply, quote, clear: () => setQuote(undefined), jump, target, pin, pins, canSend, notify }}>
      {current && <div className="z-20 flex h-10 w-full shrink-0 items-center gap-3 bg-rail px-4 text-[13px] text-white shadow-sm">
        <button type="button" aria-label={`Pinned message ${index % pins.length + 1} of ${pins.length}. Go to message`}
          className="flex h-full min-w-0 flex-1 items-center gap-3 text-left" onClick={() => {
            jump(current.id);
            setIndex((index + 1) % pins.length);
          }}>
          <span className="flex h-7 w-[3px] flex-col gap-[2px]">
            {pins.map((pin, i) => <span key={pin.id} className={`flex-1 rounded-full ${i === index % pins.length ? "bg-accent" : "bg-white/30"}`} />)}
          </span>
          <PinIcon size={18} />
          <span className="min-w-0 flex-1 truncate">{current.mediaType && <span className="mr-1 capitalize">{current.mediaType}</span>}
            <PinnedText pin={current} /></span>
        </button>
        {pins.length > 1 && <button aria-label="Next pinned message" className="py-1 text-[11px] text-white/70"
          onClick={() => setIndex((index + 1) % pins.length)}>{index % pins.length + 1}/{pins.length}</button>}
        {canSend && <button aria-label="Pinned message options" className="text-white/65"
          onClick={event => toggleMenu(pinMenu.current!, event.currentTarget)}><CaretDownIcon size={16} /></button>}
        <div ref={pinMenu} popover="auto" role="menu" className={`${popoverStyle} ${panelStyle}`} onClick={() => pinMenu.current?.hidePopover()}>
          <button role="menuitem" onClick={() => jump(current.id)}><ArrowRightIcon size={16} />Go to message</button>
          <button role="menuitem" onClick={() => pin(current.id, 0)}><PinIcon unpin />Unpin</button>
        </div>
      </div>}
      {notice && <div role="status" className="absolute top-16 z-40 rounded-lg bg-[#303537] px-4 py-2 text-sm text-white">{notice}</div>}
      <dialog ref={picker} aria-label="Choose a reaction" onClose={() => pickReaction(undefined)}
        className="m-auto w-[328px] max-w-[92vw] rounded-xl bg-rail backdrop:bg-black/40"
        onClick={event => { if (event.target === event.currentTarget) picker.current?.close(); }}>
        {reactionTarget && <EmojiPicker inline id="reaction-picker" onDismiss={() => picker.current?.close()}
          onSelect={emoji => {
            picker.current?.close();
            void react(reactionTarget, emoji);
          }} />}
      </dialog>
      {changeTarget && <MessageChangeDialog chat={chat} {...changeTarget} close={() => setChangeTarget(undefined)}
        completed={ids => {
          setChangeTarget(undefined);
          if (selection) setSelection(undefined);
          if (quote && ids.includes(quote.id)) setQuote(undefined);
        }} />}
      {children}
      {selection && <div className="z-30 flex w-full items-center gap-4 bg-rail px-5 py-4 text-white">
        <button onClick={() => setSelection(undefined)}>Cancel</button>
        <span aria-live="polite">{selection.length} selected</span>
        <button className="ml-auto flex items-center gap-2 text-accent disabled:opacity-40"
          disabled={!selectedMessages.length} onClick={() => setChangeTarget({ targets: selectedMessages, editing: false })}>
          Delete <TrashIcon size={20} />
        </button>
        <button className="flex items-center gap-2 text-accent disabled:opacity-40"
          disabled={!selection.length} onClick={() => forward(selection)}>
          Forward <ArrowBendUpRightIcon size={20} />
        </button>
      </div>}
      {forwarding && <ForwardDialog chat={chat} ids={forwarding} close={() => forward(undefined)}
        done={notice => { forward(undefined); setSelection(undefined); notify(notice); }} />}
    </ActionContext.Provider>
  );
}

const popoverStyle = "fixed inset-auto m-0 max-h-[calc(100dvh-16px)] max-w-[calc(100vw-16px)] overflow-y-auto border-0 bg-transparent p-0 text-white";
const panelStyle = "w-[232px] max-w-[calc(100vw-16px)] rounded-2xl border border-white/10 bg-rail p-1 text-sm text-white shadow-lg [&>button]:flex [&>button]:w-full [&>button]:items-center [&>button]:gap-3 [&>button]:rounded-lg [&>button]:px-3 [&>button]:py-2 [&>button>svg]:size-4 [&>button:hover]:bg-white/10 [&>button:focus-visible]:bg-white/10";

function toggleMenu(menu: HTMLDivElement, trigger: HTMLButtonElement) {
  if (menu.matches(":popover-open")) return menu.hidePopover();
  const box = trigger.getBoundingClientRect();
  menu.showPopover();
  const left = box.left + menu.offsetWidth < window.innerWidth - 8 ? box.left : box.right - menu.offsetWidth;
  const top = box.bottom + menu.offsetHeight < window.innerHeight - 8 ? box.bottom : box.top - menu.offsetHeight;
  menu.style.left = Math.max(8, left) + "px";
  menu.style.top = Math.max(8, Math.min(top, window.innerHeight - menu.offsetHeight - 8)) + "px";
  menu.querySelector("button")?.focus({ preventScroll: true });
}

function ReactionBar({ message }: { message: Message }) {
  const actions = useActions();
  if (!actions?.canSend) return null;
  return (
    <div className="flex w-[246px] max-w-[calc(100vw-16px)] items-center justify-between rounded-full border border-white/10 bg-rail p-1 text-[19px] [&>button]:grid [&>button]:size-8 [&>button]:place-items-center [&>button]:rounded-full">
      {["👍", "❤️", "😂", "😮", "😢", "🙏"].map(emoji => (
        <button type="button" role="menuitem" key={emoji}
          className={message.ownReaction === emoji ? "bg-selected" : ""}
          onClick={() => actions.react(message, emoji)}>{emoji}</button>
      ))}
      <button type="button" role="menuitem" aria-label="More reactions" onClick={() => actions.pickReaction(message)}>
        <PlusIcon size={18} />
      </button>
    </div>
  );
}

export function Reaction({ message }: { message: Message }) {
  const actions = useActions();
  const menu = useRef<HTMLDivElement>(null);
  if (!actions?.canSend || message.change === "revoke" || message.pending || message.sent === false) return null;
  return (
    <div className="opacity-0 transition-opacity group-hover/message:opacity-100 focus-within:opacity-100">
      <button type="button" aria-label="React" aria-haspopup="menu" className="flex rounded-full text-white/40"
        onClick={event => toggleMenu(menu.current!, event.currentTarget)}><SmileyIcon size={20} /></button>
      <div ref={menu} popover="auto" role="menu" className={popoverStyle} onClick={() => menu.current?.hidePopover()}>
        <ReactionBar message={message} />
      </div>
    </div>
  );
}

export function MessageMenu({ message }: { message: Message }) {
  const actions = useActions();
  const menu = useRef<HTMLDivElement>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  if (!actions || actions.selection || message.pending || message.sent === false) return null;
  const pinned = actions.pins.some(p => p.id === message.id);
  return (
    <div className="absolute right-0 top-0 z-10">
      <button type="button" aria-label="Message actions" aria-haspopup="menu"
        className="pointer-events-none flex h-8 w-11 bg-transparent hover:bg-transparent justify-end rounded-tr-lg pr-1 pt-0.5 text-white/70 opacity-0 transition-opacity group-hover/bubble:pointer-events-auto group-hover/bubble:opacity-100 focus-visible:pointer-events-auto focus-visible:opacity-100"
        onClick={event => toggleMenu(menu.current!, event.currentTarget)}><CaretDownIcon size={16} /></button>
      <div ref={menu} popover="auto" role="menu" className={popoverStyle}
        onClick={() => { if (menu.current?.matches(":popover-open")) menu.current.hidePopover(); }}>
        {message.change !== "revoke" && <ReactionBar message={message} />}
        <div className={`mx-auto ${panelStyle} ${actions.canSend ? "mt-1" : ""}`}>
          {message.change !== "revoke" && <>
          {actions.canSend && <button role="menuitem" onClick={() => actions.reply(message)}><ArrowBendUpLeftIcon size={16} />Reply</button>}
          {message.message && <button role="menuitem" onClick={async () => {
            try { await navigator.clipboard.writeText(message.message); } catch { actions.notify("Could not copy message"); }
          }}><CopyIcon size={16} />Copy</button>}
          {canForward(message) && <>
            <button role="menuitem" onClick={() => actions.forward([message.id])}><ArrowBendUpRightIcon size={16} />Forward</button>
            <button role="menuitem" onClick={() => actions.toggle(message.id)}><CheckSquareIcon size={16} />Select messages</button>
          </>}
          {actions.canSend && <button role="menuitem" onClick={() => actions.pickReaction(message)}><SmileyIcon size={16} />React</button>}
          {actions.canSend && <button role="menuitem" onClick={() => {
            if (pinned) actions.pin(message.id, 0);
            else {
              dialog.current?.querySelector("form")?.reset();
              dialog.current?.showModal();
            }
          }}><PinIcon unpin={pinned} />{pinned ? "Unpin" : "Pin"}</button>}
          {actions.canSend && canChange(message, "edit") && <button role="menuitem" onClick={() => actions.change(message, true)}><PencilSimpleIcon size={16} />Edit</button>}
          </>}
          <button role="menuitem" onClick={() => actions.change(message, false)}><TrashIcon size={16} />Delete</button>
        </div>
      </div>
      <dialog ref={dialog} className="m-auto w-[365px] max-w-[92vw] rounded-2xl bg-raised p-6 text-white shadow-xl backdrop:bg-black/70">
        <form method="dialog" onSubmit={event => {
          if ((event.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "pin")
            actions.pin(message.id, Number(new FormData(event.currentTarget).get("seconds")));
        }}>
          <h2 className="mb-3 text-xl font-medium">Pin message</h2>
          <p className="mb-3 text-sm text-white/65">How long should this message stay pinned for everyone in the chat?</p>
          {[86400, 604800, 2592000].map((duration, i) => <label key={duration} className="flex items-center py-3 text-[15px]">
            <input className="mr-4 size-5 accent-accent" type="radio" name="seconds" defaultChecked={i === 1} value={duration} />
            {["24 hours", "7 days", "30 days"][i]}
          </label>)}
          <div className="mt-6 flex items-center justify-end gap-3 text-sm font-medium"><button className="rounded-full px-4 py-2 text-accent hover:bg-white/5" value="cancel">Cancel</button><button className="rounded-full bg-accent px-5 py-2 text-black" value="pin">Pin</button></div>
        </form>
      </dialog>
    </div>
  );
}
