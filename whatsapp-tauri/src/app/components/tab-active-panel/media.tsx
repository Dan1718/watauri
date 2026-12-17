/* eslint-disable @next/next/no-img-element */
import { createContext, useCallback, useContext, useEffect, useRef, useState, type MutableRefObject, type ReactNode } from "react";
import { Channel, invoke, isTauri } from "@tauri-apps/api/core";
import { fetchAttachment, fetchAttachmentMetadataBatch, type AttachmentMetadata as Metadata } from "../../backend";
import { hasOpenModalOrMenu, isImeEvent, isOverlayTarget, isPlainKey, restoreFocus } from "../../utils";

export type Item = { messageId: string; filename: string };
export type Result = { id: string; error: string | null };
type Batch = { chatId: string; items: Item[]; results: Result[]; running: boolean; error?: string };
const LIMIT = 32 * 1024 * 1024;
const METADATA_CACHE_MAX = 500;
const METADATA_BATCH_LIMIT = 50;
const PREVIEW_CACHE_MAX_ITEMS = 10;
const PREVIEW_CACHE_MAX_BYTES = 16 * 1024 * 1024;
const EMPTY_METADATA: Metadata = { size: 0, mime: "", thumbnail: null };
const Selection = createContext<{ items: Item[]; toggle: (item: Item) => void } | null>(null);

const metadataCache = new Map<string, Metadata>();
const inFlightMetadata = new Map<string, Promise<Metadata>>();
const pendingMetadataBatches = new Map<string, Map<string, Array<(value: Metadata) => void>>>();
const previewCache = new Map<string, Blob>();
let previewCacheBytes = 0;

const mediaKey = (chatId: string, messageId: string) => `${chatId}\0${messageId}`;

function getCachedMetadata(key: string) {
  const cached = metadataCache.get(key);
  if (!cached) return undefined;
  metadataCache.delete(key);
  metadataCache.set(key, cached);
  return cached;
}

function setCachedMetadata(key: string, value: Metadata) {
  metadataCache.delete(key);
  if (metadataCache.size >= METADATA_CACHE_MAX) metadataCache.delete(metadataCache.keys().next().value!);
  metadataCache.set(key, value);
}

function getCachedPreview(key: string) {
  const cached = previewCache.get(key);
  if (!cached) return undefined;
  previewCache.delete(key);
  previewCache.set(key, cached);
  return cached;
}

function setCachedPreview(key: string, blob: Blob) {
  if (blob.size === 0 || blob.size > PREVIEW_CACHE_MAX_BYTES) return;
  const existing = previewCache.get(key);
  if (existing) {
    previewCache.delete(key);
    previewCacheBytes -= existing.size;
  }
  while (previewCache.size >= PREVIEW_CACHE_MAX_ITEMS || previewCacheBytes + blob.size > PREVIEW_CACHE_MAX_BYTES) {
    const oldestKey = previewCache.keys().next().value;
    if (oldestKey === undefined) break;
    const oldest = previewCache.get(oldestKey)!;
    previewCache.delete(oldestKey);
    previewCacheBytes -= oldest.size;
  }
  previewCache.set(key, blob);
  previewCacheBytes += blob.size;
}

export function clearMediaCaches() {
  metadataCache.clear();
  inFlightMetadata.clear();
  pendingMetadataBatches.clear();
  previewCache.clear();
  previewCacheBytes = 0;
}

function flushMetadataBatch(chatId: string) {
  const batch = pendingMetadataBatches.get(chatId);
  if (!batch) return;
  pendingMetadataBatches.delete(chatId);
  const ids = Array.from(batch.keys());
  for (let i = 0; i < ids.length; i += METADATA_BATCH_LIMIT) {
    const chunk = ids.slice(i, i + METADATA_BATCH_LIMIT);
    void fetchAttachmentMetadataBatch(chatId, chunk)
      .then((map) => {
        for (const id of chunk) {
          const meta = map[id] ?? EMPTY_METADATA;
          setCachedMetadata(mediaKey(chatId, id), meta);
          for (const resolve of batch.get(id) ?? []) resolve(meta);
        }
      })
      .catch(() => {
        for (const id of chunk) {
          for (const resolve of batch.get(id) ?? []) resolve(EMPTY_METADATA);
        }
      });
  }
}

export function loadAttachmentMetadata(chatId: string, messageId: string): Promise<Metadata> {
  const key = mediaKey(chatId, messageId);
  const cached = getCachedMetadata(key);
  if (cached) return Promise.resolve(cached);
  const existing = inFlightMetadata.get(key);
  if (existing) return existing;
  const promise = isTauri()
    ? invoke<Metadata>("attachment_metadata", { chatId, messageId })
      .then((data) => { setCachedMetadata(key, data); return data; })
      .catch(() => EMPTY_METADATA)
    : new Promise<Metadata>((resolve) => {
      let batch = pendingMetadataBatches.get(chatId);
      if (!batch) {
        batch = new Map();
        pendingMetadataBatches.set(chatId, batch);
        queueMicrotask(() => flushMetadataBatch(chatId));
      }
      const listeners = batch.get(messageId);
      if (listeners) listeners.push(resolve);
      else batch.set(messageId, [resolve]);
    });
  const tracked = promise.finally(() => { if (inFlightMetadata.get(key) === tracked) inFlightMetadata.delete(key); });
  inFlightMetadata.set(key, tracked);
  return tracked;
}

export async function previewBytes(chatId: string, messageId: string) {
  const key = mediaKey(chatId, messageId);
  const cached = getCachedPreview(key);
  if (cached) return cached;
  const res = await fetchAttachment(chatId, messageId);
  if (!res.body || Number(res.headers.get("Content-Length")) > LIMIT) { await res.body?.cancel(); throw new Error("Preview exceeds 32 MiB"); }
  const reader = res.body.getReader(), chunks: BlobPart[] = [];
  for (let size = 0; ;) {
    const { done, value } = await reader.read();
    if (done) {
      const blob = new Blob(chunks);
      setCachedPreview(key, blob);
      return blob;
    }
    if ((size += value.length) > LIMIT) { await reader.cancel(); throw new Error("Preview exceeds 32 MiB"); }
    chunks.push(value);
  }
}

function download(blob: Blob, filename: string) {
  const link = Object.assign(document.createElement("a"), { href: URL.createObjectURL(blob), download: filename });
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 60_000);
}

export async function saveFile(chatId: string, item: Item) {
  const key = mediaKey(chatId, item.messageId);
  const cached = getCachedPreview(key);
  const blob = cached ?? await (await fetchAttachment(chatId, item.messageId)).blob();
  if (!cached) setCachedPreview(key, blob);
  download(blob, item.filename);
}

export async function saveZip(chatId: string, files: Item[], progress: (result: Result) => void, save = download) {
  const { Zip, ZipPassThrough } = await import("fflate");
  const results: Result[] = [], chunks: BlobPart[] = [], names = new Set<string>();
  const zip = new Zip((error, chunk, final) => { if (error) throw error; chunks.push(new Blob([chunk])); if (final) save(new Blob(chunks, { type: "application/zip" }), "attachments.zip"); });
  for (const { messageId, filename } of files) {
    let bytes: ArrayBuffer;
    const cached = getCachedPreview(mediaKey(chatId, messageId));
    try { bytes = cached ? await cached.arrayBuffer() : await (await fetchAttachment(chatId, messageId)).arrayBuffer(); }
    catch (error) { const r = { id: messageId, error: String(error) }; results.push(r); progress(r); continue; }
    const base = filename.replace(/[\\/:*?"<>|]/g, "_").replace(/^\.+$/, "_") || "attachment";
    let name = base;
    for (let i = 2; names.has(name.toLowerCase()); i++) name = `${i}-${base}`;
    names.add(name.toLowerCase());
    const entry = new ZipPassThrough(name); zip.add(entry); entry.push(new Uint8Array(bytes), true);
    const r = { id: messageId, error: null }; results.push(r); progress(r);
  }
  if (names.size) zip.end(); else zip.terminate();
  return results;
}

export function MediaSelection({ chatId, children, header, escapeRef }: { chatId: string; children: ReactNode; header: (start?: () => void) => ReactNode; escapeRef?: MutableRefObject<(() => boolean) | null> }) {
  const [items, setItems] = useState<Item[] | null>(null), [batch, setBatch] = useState<Batch | null>(null);
  useEffect(() => setItems(null), [chatId]);
  const dismissSelection = useCallback(() => {
    if (!items || batch?.running || hasOpenModalOrMenu()) return false;
    setItems(null);
    restoreFocus(document.querySelector<HTMLElement>("[data-composer]"));
    return true;
  }, [batch?.running, items]);
  useEffect(() => {
    if (!escapeRef) return;
    escapeRef.current = dismissSelection;
    return () => { if (escapeRef.current === dismissSelection) escapeRef.current = null; };
  }, [dismissSelection, escapeRef]);

  async function save(id: string, files: Item[]) {
    setBatch({ chatId: id, items: files, results: [], running: true });
    const report = (result: Result) => setBatch((prev) => (prev?.running && prev.items === files ? { ...prev, results: [...prev.results, result] } : prev));
    try {
      const saved = isTauri()
        ? await (() => { const progress = new Channel<Result>(); progress.onmessage = report; return invoke<Result[] | null>("save_attachments", { chatId: id, items: files, progress }); })()
        : await saveZip(id, files, report);
      if (saved) setItems(null);
      setBatch(saved ? { chatId: id, items: files, results: saved, running: false } : batch);
    } catch (error) { setBatch((prev) => prev && { ...prev, running: false, error: String(error) }); }
  }

  const failed = batch?.items.filter((f) => batch.results.some((r) => r.id === f.messageId && r.error)) ?? [];
  const selection = !batch?.running && items
    ? { items, toggle: (item: Item) => setItems(items.some((i) => i.messageId === item.messageId) ? items.filter((i) => i.messageId !== item.messageId) : [...items, item]) } : null;

  return (
    <Selection.Provider value={selection}>
      <div className="contents" onKeyDown={(e) => { if (e.key === "Escape" && !e.defaultPrevented && !isImeEvent(e.nativeEvent) && isPlainKey(e.nativeEvent) && !isOverlayTarget(e.target) && dismissSelection()) { e.preventDefault(); e.stopPropagation(); } }}>
        {header(items || batch?.running ? undefined : () => setItems([]))}
        {(items || batch) && (
          <div className="flex flex-wrap items-center justify-end gap-3 bg-raised px-4 py-1 text-sm text-white">
            {batch && (
              <div className="mr-auto max-h-32 overflow-auto" role="status">
                {batch.error ?? (batch.running ? `Downloading ${batch.results.length} of ${batch.items.length}…` : `${batch.results.length - failed.length} ${isTauri() ? "saved" : "in ZIP"} · ${failed.length} failed`)}
                {failed.map((f) => <p className="text-red-300" key={f.messageId}>{f.filename} — {batch.results.find((r) => r.id === f.messageId)?.error}</p>)}
                {!batch.running && <>{!!failed.length && <button type="button" className="ml-3 text-emerald-300" onClick={() => void save(batch.chatId, failed)}>Retry failed</button>}<button type="button" className="ml-3" onClick={() => setBatch(null)}>Dismiss</button></>}
              </div>
            )}
            {!batch?.running && items && <><span>{items.length} selected</span><button type="button" className="text-emerald-300 disabled:opacity-40" disabled={!items.length} onClick={() => void save(chatId, items)}>{isTauri() ? "Download" : "Download ZIP"}</button><button type="button" aria-keyshortcuts="Escape" onClick={() => setItems(null)}>Cancel</button></>}
          </div>
        )}
        {children}
      </div>
    </Selection.Provider>
  );
}

export function MediaPreview({ chatId, messageId, filename, kind }: Item & { chatId: string; kind: string }) {
  const selection = useContext(Selection);
  const [metadata, setMetadata] = useState<Metadata | undefined>(() => getCachedMetadata(mediaKey(chatId, messageId)));
  const [url, setUrl] = useState<string>(), [loading, setLoading] = useState(false), [failed, setFailed] = useState(false);
  const dialog = useRef<HTMLDialogElement>(null), active = useRef(false), oversized = (metadata?.size ?? 0) > LIMIT;

  useEffect(() => {
    active.current = true;
    const cached = getCachedMetadata(mediaKey(chatId, messageId));
    if (cached) {
      setMetadata(cached);
    } else {
      setMetadata(undefined);
      void loadAttachmentMetadata(chatId, messageId).then((d) => { if (active.current) setMetadata(d); });
    }
    return () => { active.current = false; };
  }, [chatId, messageId]);
  useEffect(() => () => { if (url) URL.revokeObjectURL(url); }, [url]);

  async function open() {
    setLoading(true); setFailed(false);
    try {
      const bytes = isTauri() ? await invoke<ArrayBuffer>("preview_attachment", { chatId, messageId }) : await previewBytes(chatId, messageId);
      if (!active.current) return;
      setUrl(URL.createObjectURL(new Blob([bytes], { type: metadata?.mime.startsWith(`${kind}/`) ? metadata.mime : "" })));
      if (kind !== "audio") dialog.current?.showModal();
    } catch { setFailed(true); } finally { setLoading(false); }
  }
  const unavailable = () => { dialog.current?.close(); setUrl(undefined); setFailed(true); };

  return (
    <>
      {selection && <label className="flex cursor-pointer gap-2 py-1 text-sm"><input type="checkbox" checked={selection.items.some((i) => i.messageId === messageId)} onChange={() => selection.toggle({ messageId, filename })} />Select {filename}</label>}
      {kind === "document" ? <p className="text-xs text-white/70">{metadata?.mime || "Document"}</p>
        : kind === "audio" && url ? <audio controls autoPlay src={url} onError={unavailable} className="max-w-full" />
        : (
          <button type="button" className="relative block overflow-hidden rounded bg-black/20 text-sm text-white" disabled={loading || !metadata || oversized} onClick={() => void open()}>
            {metadata?.thumbnail && <img alt="" className="max-h-56 w-64 object-contain" src={`data:image/jpeg;base64,${metadata.thumbnail}`} onError={() => setMetadata({ ...metadata, thumbnail: null })} />}
            <span className="block px-3 py-2">{oversized ? "Over 32 MiB · Download to open" : loading ? "Loading…" : kind === "audio" ? "Play audio" : kind === "video" ? "▶ Preview video" : "Preview image"}</span>
          </button>
        )}
      {failed && <p role="alert" className="text-xs text-white/70">Preview unavailable. You can still download the file.</p>}
      <dialog ref={dialog} aria-modal="true" aria-label={filename} onClose={() => setUrl(undefined)} className="m-auto rounded-lg bg-[#161717] p-3 text-white backdrop:bg-black/80">
        <button type="button" aria-keyshortcuts="Escape" className="mb-2 block" onClick={() => dialog.current?.close()}>Close</button>
        {url && kind === "image" && <img className="max-h-[80vh] max-w-[90vw]" src={url} alt={filename} onError={unavailable} />}
        {url && kind === "video" && <video className="max-h-[80vh] max-w-[90vw]" controls autoPlay src={url} onError={unavailable} />}
      </dialog>
    </>
  );
}
