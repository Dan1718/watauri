import { expect, test } from "bun:test";
import type { Message } from "../../context/chats-provider";
import { mergeMessages } from "../../context/current-chat-provider";
import { canChange } from "./message-change";

const own: Message = { id: "a", timestamp: "2026-01-01T00:00:00Z", contactId: "self", isSentFromUser: true, message: "old" };
const now = Date.parse(String(own.timestamp));

test("edit and revoke actions respect ownership, content and time windows", () => {
  expect(canChange(own, "edit", now + 14 * 60000)).toBe(true);
  expect(canChange(own, "edit", now + 16 * 60000)).toBe(false);
  expect(canChange(own, "revoke", now + 47 * 3600000)).toBe(true);
  expect(canChange(own, "revoke", now + 49 * 3600000)).toBe(false);
  expect(canChange({ ...own, mediaType: "video" }, "edit", now)).toBe(true);
  expect(canChange({ ...own, mediaType: "audio" }, "edit", now)).toBe(false);
  for (const item of [{ ...own, pending: true }, { ...own, isSentFromUser: false }, { ...own, change: "revoke" as const }]) {
    expect(canChange(item, "edit", now)).toBe(false);
    expect(canChange(item, "revoke", now)).toBe(false);
  }
});

test("revision updates replace the original bubble and remove personal deletions", () => {
  const other = { ...own, id: "b" };
  const edited = mergeMessages([own, other], [{ ...own, change: "edit", message: "new" }]);
  expect(edited.map(m => m.message)).toEqual(["new", "old"]);
  const revoked = mergeMessages(edited, [{ ...own, change: "revoke", message: "" }]);
  expect(revoked[0].change).toBe("revoke");
  expect(mergeMessages(revoked, [{ ...own, change: "delete" }])).toEqual([other]);
  expect(mergeMessages([], [{ ...own, change: "delete" }], true)).toEqual([]);
});
