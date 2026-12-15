import { fetchAttachment } from "../../backend";

export type Item = { messageId: string; filename: string };
export type Result = { id: string; error: string | null };

export async function previewBytes(chatId: string, messageId: string) {
  const response = await fetchAttachment(chatId, messageId);
  const limit = 32 * 1024 * 1024;
  if (!response.body || Number(response.headers.get("Content-Length")) > limit) {
    await response.body?.cancel();
    throw new Error("Preview exceeds 32 MiB");
  }
  const reader = response.body.getReader();
  const chunks: BlobPart[] = [];
  let size = 0;
  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.length;
    if (size > limit) {
      await reader.cancel();
      throw new Error("Preview exceeds 32 MiB");
    }
    chunks.push(value);
  }
  return new Blob(chunks);
}

function download(blob: Blob, filename: string) {
  const link = document.createElement("a");
  link.href = URL.createObjectURL(blob);
  link.download = filename;
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 60_000);
}

export async function saveFile(chatId: string, item: Item) {
  const response = await fetchAttachment(chatId, item.messageId);
  download(await response.blob(), item.filename);
}

export async function saveZip(chatId: string, files: Item[], progress: (result: Result) => void, save = download) {
  const { Zip, ZipPassThrough } = await import("fflate");
  const results: Result[] = [];
  const chunks: BlobPart[] = [];
  const names = new Set<string>();
  const zip = new Zip((error, chunk, final) => {
    if (error) throw error;
    chunks.push(new Blob([chunk]));
    if (final) save(new Blob(chunks, { type: "application/zip" }), "attachments.zip");
  });
  for (const { messageId, filename } of files) {
    let bytes: ArrayBuffer;
    try {
      bytes = await (await fetchAttachment(chatId, messageId)).arrayBuffer();
    } catch (error) {
      const failure = { id: messageId, error: String(error) };
      results.push(failure);
      progress(failure);
      continue;
    }
    const base = filename.replace(/[\\/:*?"<>|]/g, "_").replace(/^\.+$/, "_") || "attachment";
    let name = base;
    for (let i = 2; names.has(name.toLowerCase()); i++) name = `${i}-${base}`;
    names.add(name.toLowerCase());
    const entry = new ZipPassThrough(name);
    zip.add(entry);
    entry.push(new Uint8Array(bytes), true);
    const success = { id: messageId, error: null };
    results.push(success);
    progress(success);
  }
  if (names.size) zip.end();
  else zip.terminate();
  return results;
}
