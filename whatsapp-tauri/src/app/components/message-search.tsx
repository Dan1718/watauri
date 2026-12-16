import { useCallback, useEffect, useRef, useState, type MutableRefObject } from "react";
import { FunnelIcon, XIcon } from "@phosphor-icons/react";
import { searchMessages, type SearchHit } from "../backend";
import { useCurrentChat } from "../context/current-chat-provider";
import { useChats, useContacts } from "../context/providers";
import { getDisplayNameFromJid, hasOpenModalOrMenu, isImeEvent, isOverlayTarget, isPlainKey } from "../utils";

const EMPTY = { sender: "", mediaType: "", from: "", through: "" };
const FIELD = "min-w-0 w-full rounded-lg bg-selected p-2 text-sm text-white [color-scheme:dark] focus:outline-accent";

export function messageQuery(text: string, filters: typeof EMPTY, ids: string[], chatId?: string) {
  const q = new URLSearchParams();
  if (text.trim()) q.set("q", text.trim());
  if (filters.mediaType) q.set("mediaType", filters.mediaType);
  for (const id of new Set(ids)) q.append("senderId", id);
  if (filters.from) q.set("after", new Date(`${filters.from}T00:00:00`).toISOString());
  if (filters.through) { const end = new Date(`${filters.through}T00:00:00`); end.setDate(end.getDate() + 1); q.set("before", end.toISOString()); }
  if (q.size && chatId) q.set("chatId", chatId);
  return q.toString();
}

export function useMessageSearch(text: string, chatId?: string, onSelect?: () => void) {
  const { contacts, getContact } = useContacts(), [filters, setFilters] = useState(EMPTY), [open, setOpen] = useState(false);
  const [hitCount, setHitCount] = useState(0), selectHitRef = useRef<((index: number) => void) | null>(null);
  const sender = filters.sender && filters.sender !== "me" ? getContact(filters.sender) : undefined;
  const ids = [filters.sender, sender?.phoneJid, sender?.lidJid].filter((id): id is string => Boolean(id));
  const query = messageQuery(text, filters, ids, chatId), invalid = filters.from && filters.through && filters.from > filters.through;
  const labels = { sender: filters.sender === "me" ? "You" : sender?.displayName ?? filters.sender, mediaType: filters.mediaType, from: `From ${filters.from}`, through: `Through ${filters.through}` };
  const active = (Object.keys(EMPTY) as (keyof typeof EMPTY)[]).filter((k) => filters[k]);
  const update = (key: keyof typeof EMPTY, value: string) => setFilters((prev) => ({ ...prev, [key]: value }));
  const resetFilters = useCallback(() => { setFilters(EMPTY); setOpen(false); }, []);
  const hasResults = Boolean(!invalid && query);
  const openHit = useCallback((index: number) => { selectHitRef.current?.(index); }, []);

  const controls = (
    <>
      <div className="flex flex-wrap items-center gap-1 text-sm text-secondary">
        <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="flex items-center gap-1 rounded-full border border-white/10 px-3 py-1 hover:bg-selected"><FunnelIcon />Message filters</button>
        {active.map((key) => <button key={key} type="button" aria-label={`Remove ${labels[key]}`} onClick={() => update(key, "")} className="flex max-w-full items-center gap-1 rounded-full bg-[#103529] px-3 py-1 text-[#d9fdd3]"><span className="truncate">{labels[key]}</span><XIcon /></button>)}
      </div>
      {open && (
        <div className="grid grid-cols-2 gap-2 py-2 text-xs text-secondary">
          <label>Sender<select className={FIELD} value={filters.sender} onChange={(e) => update("sender", e.target.value)}><option value="">Anyone</option><option value="me">You</option>{contacts.map((c) => <option key={c.id} value={c.id}>{c.displayName}</option>)}</select></label>
          <label>Media<select className={FIELD} value={filters.mediaType} onChange={(e) => update("mediaType", e.target.value)}><option value="">All types</option>{["Image", "Video", "Audio", "Document"].map((t) => <option key={t} value={t.toLowerCase()}>{t}</option>)}</select></label>
          <label>From<input className={FIELD} type="date" max={filters.through || undefined} value={filters.from} onChange={(e) => update("from", e.target.value)} /></label>
          <label>Through<input className={FIELD} type="date" min={filters.from || undefined} value={filters.through} onChange={(e) => update("through", e.target.value)} /></label>
        </div>
      )}
    </>
  );
  const renderResults = (highlightedHit = -1) => invalid ? <p role="alert">Choose an end date on or after the start date.</p>
    : query ? <Results key={query} query={query} scoped={Boolean(chatId)} onSelect={onSelect} highlightedIndex={highlightedHit} onHitsChange={setHitCount} selectHitRef={selectHitRef} /> : null;
  return { controls, filtered: active.length > 0, filtersOpen: open, hasResults, hitCount: hasResults ? hitCount : 0, openHit, resetFilters, renderResults };
}

function SearchHitRow({ hit, scoped, sender, name, showPrefix, isHighlighted, onSelect }: {
  hit: SearchHit; scoped: boolean; sender: string; name: string; showPrefix: boolean; isHighlighted: boolean; onSelect: () => void;
}) {
  const rowRef = useRef<HTMLButtonElement>(null);
  useEffect(() => { if (isHighlighted) rowRef.current?.scrollIntoView?.({ block: "nearest" }); }, [isHighlighted]);
  return (
    <button ref={rowRef} type="button" data-highlighted={isHighlighted || undefined}
      className={`block w-full rounded-lg px-3 py-3 text-left hover:bg-selected focus-visible:bg-selected ${isHighlighted ? "bg-selected shadow-[inset_0_0_0_2px_#21c063]" : ""}`}
      onClick={onSelect}>
      <span className="flex items-center justify-between gap-2"><span className="truncate font-medium text-white">{scoped ? sender : name}</span><time className="shrink-0 text-xs">{new Date(hit.timestamp).toLocaleDateString()}</time></span>
      <span className="line-clamp-2 break-words">{showPrefix ? `${sender}: ` : ""}{hit.text || hit.attachmentName || hit.mediaType}</span>
    </button>
  );
}

function Results({ query, scoped, onSelect, highlightedIndex = -1, onHitsChange, selectHitRef }: {
  query: string; scoped: boolean; onSelect?: () => void; highlightedIndex?: number; onHitsChange?: (count: number) => void; selectHitRef?: MutableRefObject<((index: number) => void) | null>;
}) {
  const [hits, setHits] = useState<SearchHit[]>([]), [offset, setOffset] = useState(0), [state, setState] = useState<"loading" | "more" | "done" | "error">("loading"), [retry, setRetry] = useState(0);
  const { chats: { complete } } = useChats(), { getContact } = useContacts(), { loadCurrentChat } = useCurrentChat();
  const selectHit = useCallback((hit: SearchHit) => {
    const chat = complete.find((c) => c.id === hit.chatJid);
    loadCurrentChat({ chatId: hit.chatJid, page: 0, unreadCount: chat?.unreadCount ?? 0, searchTarget: { id: hit.id } });
    onSelect?.();
    document.getElementById("active-chat-panel")?.focus();
  }, [complete, loadCurrentChat, onSelect]);

  useEffect(() => { onHitsChange?.(hits.length); }, [hits.length, onHitsChange]);
  useEffect(() => () => onHitsChange?.(0), [onHitsChange]);
  useEffect(() => {
    if (!selectHitRef) return;
    selectHitRef.current = (index) => { const hit = hits[index]; if (hit) selectHit(hit); };
    return () => { selectHitRef.current = null; };
  }, [hits, selectHit, selectHitRef]);

  useEffect(() => {
    const controller = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const page = await searchMessages(query, offset, controller.signal);
        if (controller.signal.aborted) return;
        setHits((prev) => { const seen = new Set(prev.map((h) => h.id)); return [...prev, ...page.filter((h) => !seen.has(h.id))]; });
        setState(page.length === 30 ? "more" : "done");
      } catch { if (!controller.signal.aborted) setState("error"); }
    }, offset ? 0 : 250);
    return () => { clearTimeout(timer); controller.abort(); };
  }, [query, offset, retry]);

  return (
    <section aria-label="Message results" className="min-h-0 flex-1 overflow-y-auto text-sm text-secondary">
      <h3 className="sticky top-0 bg-panel px-3 py-2 font-medium text-accent">Messages</h3>
      {hits.map((hit, index) => {
        const chat = complete.find((c) => c.id === hit.chatJid);
        const sender = hit.isFromMe ? "You" : getContact(hit.senderId)?.displayName ?? getDisplayNameFromJid(hit.senderId);
        const name = chat?.groupName || getContact(hit.chatJid)?.displayName || getDisplayNameFromJid(hit.chatJid);
        return <SearchHitRow key={hit.id} hit={hit} scoped={scoped} sender={sender} name={name} showPrefix={!scoped && Boolean(chat?.group || hit.isFromMe)} isHighlighted={index === highlightedIndex} onSelect={() => selectHit(hit)} />;
      })}
      {state === "loading" && <p role="status" className="p-3">Searching…</p>}
      {state === "done" && !hits.length && <p role="status" className="p-3">No matching messages</p>}
      {(state === "more" || state === "error") && <button type="button" className="w-full p-3 text-accent hover:bg-selected" onClick={() => { setState("loading"); if (state === "error") setRetry((n) => n + 1); else setOffset((o) => o + 30); }}>{state === "error" ? "Search failed. Retry" : "Load more messages"}</button>}
    </section>
  );
}

export function ChatSearch({ chatId, close, escapeRef }: { chatId: string; close: () => void; escapeRef?: MutableRefObject<(() => boolean) | null> }) {
  const [text, setText] = useState(""), [searchIndex, setSearchIndex] = useState(0), inputRef = useRef<HTMLInputElement>(null);
  const { controls, hasResults, hitCount, openHit, renderResults } = useMessageSearch(text, chatId, close);
  const highlightedHit = hasResults && hitCount > 0 ? Math.min(searchIndex, hitCount - 1) : -1;
  const dismiss = useCallback(() => {
    if (hasOpenModalOrMenu()) return false;
    if (text) { setText(""); setSearchIndex(0); inputRef.current?.focus(); return true; }
    close();
    return true;
  }, [close, text]);
  useEffect(() => {
    if (!escapeRef) return;
    escapeRef.current = dismiss;
    return () => { if (escapeRef.current === dismiss) escapeRef.current = null; };
  }, [dismiss, escapeRef]);

  return (
    <aside tabIndex={-1} aria-label="Search in chat"
      onKeyDown={(e) => { if (e.key === "Escape" && !e.defaultPrevented && !isImeEvent(e.nativeEvent) && isPlainKey(e.nativeEvent) && !isOverlayTarget(e.target) && dismiss()) { e.preventDefault(); e.stopPropagation(); } }}
      className="relative flex w-[min(366px,40%)] min-w-72 shrink-0 flex-col gap-3 overflow-y-auto border-l border-white/10 bg-panel p-3 text-white outline-none @max-[700px]:absolute @max-[700px]:inset-0 @max-[700px]:w-full [&_button]:cursor-pointer">
      <div className="flex items-center gap-3"><button type="button" aria-label="Close search" aria-keyshortcuts="Escape" className="p-2" onClick={close}><XIcon size={20} /></button>Search in chat</div>
      <input ref={inputRef} autoFocus className={FIELD} aria-label="Search messages" placeholder="Search messages" value={text}
        onChange={(e) => { setText(e.target.value); setSearchIndex(0); }}
        onKeyDown={(e) => {
          if (isImeEvent(e.nativeEvent) || !isPlainKey(e.nativeEvent) || !hitCount) return;
          if (e.key === "ArrowDown" || e.key === "ArrowUp") {
            e.preventDefault();
            const cur = highlightedHit < 0 ? 0 : highlightedHit;
            setSearchIndex(Math.max(0, Math.min(cur + (e.key === "ArrowDown" ? 1 : -1), hitCount - 1)));
          } else if (e.key === "Enter" && highlightedHit >= 0) {
            e.preventDefault();
            if (!e.repeat) openHit(highlightedHit);
          }
        }} />
      {controls}{renderResults(highlightedHit)}
    </aside>
  );
}
