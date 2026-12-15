import { afterEach, expect, test } from "bun:test";
import { unzipSync } from "fflate";
import { fetchAttachment, sendBackendAttachment } from "../../backend";
import { previewBytes, saveZip, type Result } from "./browser-media";

const originalFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = originalFetch; });

const png = new Uint8Array(Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=", "base64"));

test("browser upload preserves the file and sends its token, caption and reply", async () => {
  const requests: Request[] = [];
  globalThis.fetch = (async (input, init) => {
    requests.push(new Request(input, init));
    return Response.json({ id: "staged" });
  }) as typeof fetch;
  await sendBackendAttachment("chat", new File([png], "pixel.png"), "caption", "reply");
  const file = (await requests[0].formData()).get("file") as File;
  expect(file.name).toBe("pixel.png");
  expect(new Uint8Array(await file.arrayBuffer())).toEqual(png);
  expect(await requests[1].json()).toEqual({ mediaId: "staged", text: "caption", replyToId: "reply" });
});

test("preview encodes identifiers and enforces the size limit", async () => {
  let url = "";
  globalThis.fetch = (async input => {
    url = String(input);
    return new Response(png, { headers: { "Content-Length": "33554433" } });
  }) as typeof fetch;
  await fetchAttachment("a+b", "a/b", true);
  expect(url).toEndWith("/api/media/a%2Fb?chatId=a%2Bb&preview=metadata");
  await expect(previewBytes("chat", "large")).rejects.toThrow("32 MiB");
});

test("ZIP keeps duplicate files, isolates traversal names and reports retrieval failures", async () => {
  globalThis.fetch = (async input => String(input).includes("/missing?")
    ? Response.json({ error: "expired" }, { status: 502 })
    : new Response(png)) as typeof fetch;
  const progress: Result[] = [];
  const archives: Blob[] = [];
  const results = await saveZip("chat", [
    { messageId: "1", filename: "photo.png" },
    { messageId: "missing", filename: "lost.png" },
    { messageId: "2", filename: "photo.png" },
    { messageId: "3", filename: "../photo.png" },
  ], result => progress.push(result), blob => archives.push(blob));
  expect(progress).toEqual(results);
  expect(results[1].error).toContain("expired");
  expect(archives).toHaveLength(1);
  const entries = unzipSync(new Uint8Array(await archives[0].arrayBuffer()));
  expect(Object.keys(entries)).toEqual(["photo.png", "2-photo.png", ".._photo.png"]);
  for (const entry of Object.values(entries)) expect(entry).toEqual(png);
});
