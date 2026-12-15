import { useEffect, useState } from "react";
import { FunnelIcon, XIcon } from "@phosphor-icons/react";
import { searchMessages, type SearchHit } from "../backend";
import { useChats } from "../hooks/use-chats";
import { useContacts } from "../hooks/use-contacts";
import { useCurrentChat } from "../hooks/use-current-chat";
import { getDisplayNameFromJid } from "../utils";

const empty = { sender: "", mediaType: "", from: "", through: "" };
const field = "min-w-0 w-full rounded-lg bg-selected p-2 text-sm text-white [color-scheme:dark] focus:outline-accent";

export function messageQuery(text: string, filters: typeof empty, ids: string[], chatId?: string) {
  const query = new URLSearchParams();
  if (text.trim()) query.set("q", text.trim());
  if (filters.mediaType) query.set("mediaType", filters.mediaType);
  for (const id of new Set(ids)) query.append("senderId", id);
  if (filters.from) query.set("after", new Date(filters.from + "T00:00:00").toISOString());
  if (filters.through) {
    const end = new Date(filters.through + "T00:00:00");
    end.setDate(end.getDate() + 1);
    query.set("before", end.toISOString());
  }
  if (query.size && chatId) query.set("chatId", chatId);
  return query.toString();
}

export function useMessageSearch(text: string, chatId?: string, onSelect?: () => void) {
  const { contacts, getContact } = useContacts();
  const [filters, setFilters] = useState(empty);
  const [open, setOpen] = useState(false);
  const sender = filters.sender && filters.sender !== "me" ? getContact(filters.sender) : undefined;
  const ids = [filters.sender, sender?.phoneJid, sender?.lidJid].filter((id): id is string => Boolean(id));
  const query = messageQuery(text, filters, ids, chatId);
  const invalid = filters.from && filters.through && filters.from > filters.through;
  const labels = {
    sender: filters.sender === "me" ? "You" : sender?.displayName ?? filters.sender,
    mediaType: filters.mediaType,
    from: "From " + filters.from,
    through: "Through " + filters.through,
  };
  const active = (Object.keys(empty) as (keyof typeof empty)[]).filter(key => filters[key]);
  const update = (key: keyof typeof empty, value: string) => setFilters(prev => ({ ...prev, [key]: value }));
  const controls = (
    <>
      <div className="flex flex-wrap items-center gap-1 text-sm text-secondary">
        <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}
          className="flex items-center gap-1 rounded-full border border-white/10 px-3 py-1 hover:bg-selected">
          <FunnelIcon />Message filters
        </button>
        {active.map(key => <button key={key} type="button" aria-label={`Remove ${labels[key]}`}
          className="flex max-w-full items-center gap-1 rounded-full bg-[#103529] px-3 py-1 text-[#d9fdd3]"
          onClick={() => update(key, "")}><span className="truncate">{labels[key]}</span><XIcon /></button>)}
      </div>
      {open && <div className="grid grid-cols-2 gap-2 py-2 text-xs text-secondary">
        <label>Sender<select className={field} value={filters.sender} onChange={e => update("sender", e.target.value)}>
          <option value="">Anyone</option><option value="me">You</option>
          {contacts.map(c => <option key={c.id} value={c.id}>{c.displayName}</option>)}
        </select></label>
        <label>Media<select className={field} value={filters.mediaType} onChange={e => update("mediaType", e.target.value)}>
          <option value="">All types</option>
          {["Image", "Video", "Audio", "Document"].map(type => <option key={type} value={type.toLowerCase()}>{type}</option>)}
        </select></label>
        <label>From<input className={field} type="date" max={filters.through || undefined} value={filters.from} onChange={e => update("from", e.target.value)} /></label>
        <label>Through<input className={field} type="date" min={filters.from || undefined} value={filters.through} onChange={e => update("through", e.target.value)} /></label>
      </div>}
    </>
  );
  return {
    controls, filtered: active.length > 0,
    results: invalid ? <p role="alert">Choose an end date on or after the start date.</p> :
      query ? <Results key={query} query={query} scoped={!!chatId} onSelect={onSelect} /> : null,
  };
}

function Results({ query, scoped, onSelect }: { query: string; scoped: boolean; onSelect?: () => void }) {
  const [hits, setHits] = useState<SearchHit[]>([]);
  const [offset, setOffset] = useState(0);
  const [state, setState] = useState<"loading" | "more" | "done" | "error">("loading");
  const [retry, setRetry] = useState(0);
  const { chats: { complete } } = useChats();
  const { getContact } = useContacts();
  const { loadCurrentChat } = useCurrentChat();
  useEffect(() => {
    const controller = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const page = await searchMessages(query, offset, controller.signal);
        if (controller.signal.aborted) return;
        setHits(prev => {
          const seen = new Set(prev.map(hit => hit.id));
          return [...prev, ...page.filter(hit => !seen.has(hit.id))];
        });
        setState(page.length === 30 ? "more" : "done");
      } catch {
        if (!controller.signal.aborted) setState("error");
      }
    }, offset ? 0 : 250);
    return () => { clearTimeout(timer); controller.abort(); };
  }, [query, offset, retry]);

  return <section aria-label="Message results" className="min-h-0 flex-1 overflow-y-auto text-sm text-secondary">
    <h3 className="sticky top-0 bg-panel px-3 py-2 font-medium text-accent">Messages</h3>
    {hits.map(hit => {
      const chat = complete.find(c => c.id === hit.chatJid);
      const sender = hit.isFromMe ? "You" : getContact(hit.senderId)?.displayName ?? getDisplayNameFromJid(hit.senderId);
      const name = chat?.groupName || getContact(hit.chatJid)?.displayName || getDisplayNameFromJid(hit.chatJid);
      return <button key={hit.id} type="button" className="block w-full rounded-lg px-3 py-3 text-left hover:bg-selected focus-visible:bg-selected"
        onClick={() => {
          loadCurrentChat({ chatId: hit.chatJid, page: 0, unreadCount: chat?.unreadCount ?? 0, searchTarget: { id: hit.id } });
          onSelect?.();
        }}>
        <span className="flex items-center justify-between gap-2">
          <span className="truncate font-medium text-white">{scoped ? sender : name}</span>
          <time className="shrink-0 text-xs">{new Date(hit.timestamp).toLocaleDateString()}</time>
        </span>
        <span className="line-clamp-2 break-words">{!scoped && (chat?.group || hit.isFromMe) ? sender + ": " : ""}{hit.text || hit.attachmentName || hit.mediaType}</span>
      </button>;
    })}
    {state === "loading" && <p role="status" className="p-3">Searching…</p>}
    {state === "done" && !hits.length && <p role="status" className="p-3">No matching messages</p>}
    {(state === "more" || state === "error") && <button className="w-full p-3 text-accent hover:bg-selected" onClick={() => {
      setState("loading");
      if (state === "error") setRetry(n => n + 1);
      else setOffset(previous => previous + 30);
    }}>{state === "error" ? "Search failed. Retry" : "Load more messages"}</button>}
  </section>;
}

export function ChatSearch({ chatId, close }: { chatId: string; close: () => void }) {
  const [text, setText] = useState("");
  const { controls, results } = useMessageSearch(text, chatId, close);
  return <aside aria-label="Search in chat" className="relative flex w-[min(366px,40%)] min-w-72 shrink-0 flex-col gap-3 overflow-y-auto border-l border-white/10 bg-panel p-3 text-white @max-[700px]:absolute @max-[700px]:inset-0 @max-[700px]:w-full [&_button]:cursor-pointer">
    <div className="flex items-center gap-3"><button aria-label="Close search" className="p-2" onClick={close}><XIcon size={20} /></button>Search in chat</div>
    <input autoFocus className={field} aria-label="Search messages" placeholder="Search messages" value={text} onChange={e => setText(e.target.value)} />
    {controls}
    {results}
  </aside>;
}
