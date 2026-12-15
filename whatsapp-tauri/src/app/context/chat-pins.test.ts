import { expect, test } from "bun:test";
import { mergeChatUpdates, type Chat } from "./chats-provider";

function chat(id: string, pinChangedAt: number, timestamp: number): Chat {
  return {
    id, pinned: pinChangedAt > 0, pinChangedAt, messages: [{ timestamp }],
  } as Chat;
}

test("pin order survives incoming messages and unpin restores message order", () => {
  const original = [chat("a", 20, 1), chat("b", 10, 2), chat("c", 0, 3)];
  const updated = mergeChatUpdates(original, [chat("b", 10, 4), chat("c", 0, 5)], ["b", "c"]);
  expect(updated.map(c => c.id)).toEqual(["a", "b", "c"]);
  const repinned = mergeChatUpdates(updated, [chat("b", 30, 4)], ["b"]);
  expect(repinned.map(c => c.id)).toEqual(["b", "a", "c"]);
  expect(repinned[0].pinChangedAt).toBe(30);
  const unpinned = mergeChatUpdates(repinned, [chat("b", 0, 4)], ["b"]);
  expect(unpinned.map(c => c.id)).toEqual(["a", "c", "b"]);
});
