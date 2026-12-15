/* Local data and blob URLs cannot use the Next.js image optimizer. */
/* eslint-disable @next/next/no-img-element */
import { createContext, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { Channel, invoke, isTauri } from "@tauri-apps/api/core";

import { previewBytes, saveZip, type Item, type Result } from "./browser-media";
import { fetchAttachment, type AttachmentMetadata as Metadata } from "../../backend";
type Batch = { chatId: string; items: Item[]; results: Result[]; running: boolean; error?: string };
const Selection = createContext<{
  items: Item[];
  toggle: (item: Item) => void;
} | null>(null);

export function MediaSelection({ chatId, children, header }: { chatId: string; children: ReactNode; header: (start?: () => void) => ReactNode }) {
  const [items, setItems] = useState<Item[] | null>(null);
  const [batch, setBatch] = useState<Batch | null>(null);
  useEffect(() => setItems(null), [chatId]);

  async function save(id: string, files: Item[]) {
    setBatch({ chatId: id, items: files, results: [], running: true });
    const report = (result: Result) => setBatch(prev => prev?.running && prev.items === files ? { ...prev, results: [...prev.results, result] } : prev);
    try {
      let saved: Result[] | null;
      if (isTauri()) {
        const progress = new Channel<Result>();
        progress.onmessage = report;
        saved = await invoke<Result[] | null>("save_attachments", { chatId: id, items: files, progress });
      } else {
        saved = await saveZip(id, files, report);
      }
      if (saved) setItems(null);
      setBatch(saved ? { chatId: id, items: files, results: saved, running: false } : batch);
    } catch (error) {
      setBatch(prev => prev && { ...prev, running: false, error: String(error) });
    }
  }

  const failed = batch?.items.filter(file => batch.results.some(r => r.id === file.messageId && r.error)) ?? [];
  const selection = !batch?.running && items ? {
    items,
    toggle: (item: Item) => setItems(items.some(i => i.messageId === item.messageId)
      ? items.filter(i => i.messageId !== item.messageId) : [...items, item]),
  } : null;
  return <Selection.Provider value={selection}>
    {header(items || batch?.running ? undefined : () => setItems([]))}
    {(items || batch) && <div className="flex flex-wrap items-center justify-end gap-3 bg-raised px-4 py-1 text-sm text-white">
      {batch && <div className="mr-auto max-h-32 overflow-auto" role="status">
        {batch.error ?? (batch.running ? `Downloading ${batch.results.length} of ${batch.items.length}…`
          : `${batch.results.length - failed.length} ${isTauri() ? "saved" : "in ZIP"} · ${failed.length} failed`)}
        {failed.map(file => <p className="text-red-300" key={file.messageId}>
          {file.filename} — {batch.results.find(r => r.id === file.messageId)?.error}
        </p>)}
        {!batch.running && <>
          {!!failed.length && <button className="ml-3 text-emerald-300" onClick={() => void save(batch.chatId, failed)}>Retry failed</button>}
          <button className="ml-3" onClick={() => setBatch(null)}>Dismiss</button>
        </>}
      </div>}
      {!batch?.running && items && <>
        <span>{items.length} selected</span>
        <button className="text-emerald-300 disabled:opacity-40" disabled={!items.length} onClick={() => void save(chatId, items)}>{isTauri() ? "Download" : "Download ZIP"}</button>
        <button onClick={() => setItems(null)}>Cancel</button>
      </>}
    </div>}
    {children}
  </Selection.Provider>;
}



export function MediaPreview({ chatId, messageId, filename, kind }: Item & { chatId: string; kind: string }) {
  const selection = useContext(Selection);
  const [metadata, setMetadata] = useState<Metadata>();
  const [url, setUrl] = useState<string>();
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const dialog = useRef<HTMLDialogElement>(null);
  const active = useRef(false);
  const oversized = (metadata?.size ?? 0) > 32 * 1024 * 1024;
  useEffect(() => {
    active.current = true;
    const request = isTauri()
      ? invoke<Metadata>("attachment_metadata", { chatId, messageId })
      : fetchAttachment(chatId, messageId, true).then(response => response.json() as Promise<Metadata>);
    request
      .then(data => { if (active.current) setMetadata(data); })
      .catch(() => { if (active.current) setMetadata({ size: 0, mime: "", thumbnail: null }); });
    return () => { active.current = false; };
  }, [chatId, messageId]);
  useEffect(() => () => { if (url) URL.revokeObjectURL(url); }, [url]);

  async function open() {
    setLoading(true);
    setFailed(false);
    try {
      const bytes = isTauri()
        ? await invoke<ArrayBuffer>("preview_attachment", { chatId, messageId })
        : await previewBytes(chatId, messageId);
      if (!active.current) return;
      const type = metadata?.mime.startsWith(kind + "/") ? metadata.mime : "";
      setUrl(URL.createObjectURL(new Blob([bytes], { type })));
      if (kind !== "audio") dialog.current?.showModal();
    } catch {
      setFailed(true);
    } finally {
      setLoading(false);
    }
  }
  function unavailable() {
    dialog.current?.close();
    setUrl(undefined);
    setFailed(true);
  }
  return <>
    {selection && <label className="flex cursor-pointer gap-2 py-1 text-sm">
      <input type="checkbox" checked={selection.items.some(i => i.messageId === messageId)}
        onChange={() => selection.toggle({ messageId, filename })} /> Select {filename}
    </label>}
    {kind === "document" ? <p className="text-xs text-white/70">{metadata?.mime || "Document"}</p>
      : kind === "audio" && url ? <audio controls autoPlay src={url} onError={unavailable} className="max-w-full" />
      : <button type="button" className="relative block overflow-hidden rounded bg-black/20 text-sm text-white"
          disabled={loading || !metadata || oversized} onClick={() => void open()}>
          {metadata?.thumbnail && <img alt="" className="max-h-56 w-64 object-contain"
            src={`data:image/jpeg;base64,${metadata.thumbnail}`} onError={() => setMetadata({ ...metadata, thumbnail: null })} />}
          <span className="block px-3 py-2">{oversized ? "Over 32 MiB · Download to open" : loading ? "Loading…" : kind === "audio" ? "Play audio" : kind === "video" ? "▶ Preview video" : "Preview image"}</span>
        </button>}
    {failed && <p role="alert" className="text-xs text-white/70">Preview unavailable. You can still download the file.</p>}
    <dialog ref={dialog} aria-modal="true" aria-label={filename} onClose={() => setUrl(undefined)}
      className="m-auto rounded-lg bg-[#161717] p-3 text-white backdrop:bg-black/80">
      <button className="mb-2 block" onClick={() => dialog.current?.close()}>Close</button>
      {url && kind === "image" && <img className="max-h-[80vh] max-w-[90vw]" src={url} alt={filename} onError={unavailable} />}
      {url && kind === "video" && <video className="max-h-[80vh] max-w-[90vw]" controls autoPlay src={url} onError={unavailable} />}
    </dialog>
  </>;
}
