import { expect, test } from "bun:test";
import type { Chat, Message } from "../../context/chats-provider";
import type { Contact } from "../../context/contacts-provider";
import { canForward, forwardRecipients, toggleID } from "./forwarding";

test("selection toggles without duplicating messages and enforces the picker limit", () => {
  let selected: string[] = [];
  for (let i = 0; i < 21; i++) selected = toggleID(selected, String(i), 20);
  expect(selected).toHaveLength(20);
  expect(selected).not.toContain("20");
  expect(toggleID(toggleID(selected, "1", 20), "20", 20)).toContain("20");
  expect(toggleID(["m"], "m")).toEqual([]);
});

test("pending, unavailable and unsupported messages cannot be forwarded", () => {
  const text = { message: "hi" } as Message;
  expect(canForward(text)).toBe(true);
  expect(canForward({ ...text, change: "revoke" })).toBe(false);
  expect(canForward({ ...text, pending: true })).toBe(false);
  expect(canForward({ ...text, mediaType: "image" })).toBe(false);
  expect(canForward({ ...text, mediaType: "poll", attachmentName: "poll" })).toBe(false);
  expect(canForward({ ...text, mediaType: "sticker", attachmentName: "sticker.webp" })).toBe(true);
});

test("recent chats precede contacts, deduplicating LIDs and excluding restricted groups", () => {
  const contact = { id: "1@lid", phoneJid: "2@s.whatsapp.net", displayName: "Alex" } as Contact;
  const other = { id: "3@s.whatsapp.net", displayName: "Jo" } as Contact;
  const rows = forwardRecipients([
    { id: "1@lid" }, { id: "2@s.whatsapp.net" },
    { id: "4@g.us", group: true, canSend: false },
    { id: "5@g.us", group: true, canSend: true, groupName: "Team" },
    { id: "status@broadcast" },
  ] as Chat[], [other, contact], id => id === contact.id || id === contact.phoneJid ? contact : undefined);
  expect(rows.map(row => row.name)).toEqual(["Alex", "Team", "Jo"]);
});

import { Window } from "happy-dom";
import { act, type ContextType } from "react";
import { createRoot } from "react-dom/client";
import { ChatsContext } from "../../context/chats-provider";
import { ContactsContext } from "../../context/contacts-provider";
import { ForwardDialog } from "./forwarding";

test("picker submits selected recipients once and identifies partial failures", async () => {
  const browser = new Window();
  const requests: unknown[] = [];
  const globals = {
    window: browser, document: browser.document, IS_REACT_ACT_ENVIRONMENT: true,
    fetch: async (_url: string, init: RequestInit) => {
      requests.push(JSON.parse(String(init.body)));
      return Response.json([{ recipient: "1@g.us", failed: ["b"] }]);
    },
  };
  const saved = Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const);
  Object.assign(globalThis, globals);
  const container = document.body.appendChild(document.createElement("div"));
  const root = createRoot(container);
  const chats = { chats: { complete: [{ id: "1@g.us", group: true, groupName: "Team", canSend: true }] } } as ContextType<typeof ChatsContext>;
  const contacts = { contacts: [], getContact: () => undefined } as unknown as ContextType<typeof ContactsContext>;
  try {
    await act(async () => root.render(<ChatsContext.Provider value={chats}>
      <ContactsContext.Provider value={contacts}>
        <ForwardDialog chat="source" ids={["a", "b"]} close={() => {}} done={() => {}} />
      </ContactsContext.Provider>
    </ChatsContext.Provider>));
    const send = container.querySelector("footer button") as HTMLButtonElement;
    expect(send.disabled).toBe(true);
    await act(async () => container.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
    expect(send.disabled).toBe(false);
    await act(async () => send.click());
    expect(requests).toEqual([{ messageIds: ["a", "b"], recipients: ["1@g.us"] }]);
    expect(container.querySelector('[role="alert"]')?.textContent).toContain("Team — 1 of 2 failed");
    expect(container.querySelector("footer button")).toBeNull();
  } finally {
    await act(async () => root.unmount());
    await browser.happyDOM.close();
    for (const [key, descriptor] of saved) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else Reflect.deleteProperty(globalThis, key);
    }
  }
});
