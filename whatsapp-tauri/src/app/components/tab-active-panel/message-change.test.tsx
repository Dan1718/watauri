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

import { Window } from "happy-dom";
import { act, type ContextType } from "react";
import { createRoot } from "react-dom/client";
import { CurrentChatContext } from "../../context/current-chat-provider";
import { ProfileContext } from "../../context/profile-provider";
import { MessageChangeDialog } from "./message-change";

test("mixed selection offers personal deletion and retries only unfinished messages", async () => {
  const browser = new Window();
  const requests: unknown[] = [];
  const globals = {
    window: browser, document: browser.document, IS_REACT_ACT_ENVIRONMENT: true,
    fetch: async (_url: string, init: RequestInit) => {
      requests.push(JSON.parse(String(init.body)));
      return requests.length === 2 ? Response.json({ error: "Offline" }, { status: 503 }) : Response.json(true);
    },
  };
  const saved = Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const);
  Object.assign(globalThis, globals);
  const container = document.body.appendChild(document.createElement("div"));
  const root = createRoot(container);
  const chat = { group: null } as ContextType<typeof CurrentChatContext>;
  const profile = { profile: { id: "me" } } as ContextType<typeof ProfileContext>;
  const targets = [{ ...own, timestamp: Date.now() }, { ...own, id: "b", isSentFromUser: false }];
  let completed: string[] = [];
  try {
    await act(async () => root.render(<CurrentChatContext.Provider value={chat}>
      <ProfileContext.Provider value={profile}>
        <MessageChangeDialog chat="source" targets={targets} editing={false} close={() => {}} completed={ids => { completed = ids; }} />
      </ProfileContext.Provider>
    </CurrentChatContext.Provider>));
    expect(container.textContent).not.toContain("Delete for everyone");
    const remove = () => Array.from(container.querySelectorAll("button")).find(button => button.textContent === "Delete for me")!.click();
    await act(async () => remove());
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Offline");
    expect(completed).toEqual([]);
    await act(async () => remove());
    expect(requests).toEqual(["a", "b", "b"].map(id => ({ id, kind: "delete" })));
    expect(completed).toEqual(["a", "b"]);
  } finally {
    await act(async () => root.unmount());
    await browser.happyDOM.close();
    for (const [key, descriptor] of saved) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else Reflect.deleteProperty(globalThis, key);
    }
  }
});
