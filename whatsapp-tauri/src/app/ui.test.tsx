import { expect, mock, test } from "bun:test";
import { undo } from "@codemirror/commands";
import { EditorView } from "@codemirror/view";
import { emit } from "@tauri-apps/api/event";
import { mockIPC, mockWindows } from "@tauri-apps/api/mocks";
import { Window } from "happy-dom";
import { act, useState, type ContextType } from "react";
import { createRoot, type Root } from "react-dom/client";
import { NotificationChatRouter } from "./components/authenticated-shell";
import ChatInfoPanel from "./components/tab-active-panel/chat-info-panel";
import ComposerInput, { toggleStyle } from "./components/tab-active-panel/composer-input";
import { isJumpToLatestShortcut, MessageList } from "./components/tab-active-panel/current-chat";
import { MediaSelection } from "./components/tab-active-panel/media";
import { ActionContext, ForwardDialog, MessageActions, MessageChangeDialog, MessageRow } from "./components/tab-active-panel/message-actions";
import Chats, { SyncIndicator } from "./components/tab-panel/chats";
import { CurrentChatContext, type CurrentChat } from "./context/current-chat-provider";
import { ChatsContext, ContactsContext, ProfileContext, RealtimeProvider, TabContext, type Chat, type Message } from "./context/providers";

async function withDom(extra: Record<string, unknown>, run: (root: Root, host: HTMLElement, dom: Window) => Promise<void>) {
  const dom = new Window({ url: "http://localhost" });
  const env: Record<string, unknown> = {
    window: dom, document: dom.document, localStorage: dom.localStorage, Element: dom.Element, HTMLElement: dom.HTMLElement, Node: dom.Node, Window: dom.Window,
    MutationObserver: dom.MutationObserver, ResizeObserver: dom.ResizeObserver, IntersectionObserver: dom.IntersectionObserver,
    requestAnimationFrame: (cb: FrameRequestCallback) => setTimeout(() => cb(Date.now()), 0), cancelAnimationFrame: (id: number) => clearTimeout(id),
    IS_REACT_ACT_ENVIRONMENT: true, ...extra,
  };
  const saved = Object.keys(env).map((k) => [k, Object.getOwnPropertyDescriptor(globalThis, k)] as const);
  Object.assign(globalThis, env);
  const host = document.body.appendChild(document.createElement("div")), root = createRoot(host);
  try { await run(root, host, dom); } finally {
    await act(async () => root.unmount()); await dom.happyDOM.close();
    for (const [k, d] of saved) if (d) Object.defineProperty(globalThis, k, d); else Reflect.deleteProperty(globalThis, k);
  }
}

const makeCurrentChat = (overrides: Partial<CurrentChat> = {}): CurrentChat => ({
  chatId: "chat-1", contact: null, group: null, page: 0, unreadCount: 0, isLoading: false, error: null, hasMoreMessages: false, hasNewerMessages: true, unreadAnchorMessageId: null, canUseWhatsApp: true,
  messages: [{ id: "m1", contactId: "alice", message: "Hello", timestamp: "2026-01-01T00:00:00Z", isSentFromUser: false, sent: true, delivered: true, read: false }],
  loadCurrentChat: () => {}, sendMessage: () => true, loadTarget: async () => {}, loadOlderMessages: async () => {}, loadLatestMessages: async () => {}, loadNewerMessages: async () => {}, markVisibleMessagesRead: () => {}, markEntireChatRead: () => {},
  ...overrides,
});

test("opens a notification chat queued before the frontend started and handles later clicks", async () => {
  await withDom({ isTauri: true }, async (root) => {
    let pending: { chatId: string; unreadCount: number } | null = { chatId: "first@g.us", unreadCount: 3 };
    mockWindows("main");
    mockIPC((cmd) => {
      if (cmd === "notification_preferences") return { enabled: true, previews: true };
      if (cmd === "take_notification_chat") { const chat = pending; pending = null; return chat; }
      throw new Error(`Unexpected Tauri command ${cmd}`);
    }, { shouldMockEvents: true });
    const loadCurrentChat = mock<CurrentChat["loadCurrentChat"]>(() => {}), selectTab = mock(() => {});
    await act(async () => root.render(
      <TabContext.Provider value={{ selectedTab: "settings", selectTab, topTabs: [] }}>
        <CurrentChatContext.Provider value={makeCurrentChat({ chatId: "project@g.us", messages: [], loadCurrentChat, sendMessage: () => false })}><NotificationChatRouter /></CurrentChatContext.Provider>
      </TabContext.Provider>,
    ));
    expect(selectTab).toHaveBeenCalledWith("chats"); expect(loadCurrentChat).toHaveBeenCalledWith({ chatId: "first@g.us", page: 0, unreadCount: 3 });
    pending = { chatId: "second@g.us", unreadCount: 1 };
    await act(async () => { await emit("notification-chat-ready"); });
    expect(loadCurrentChat).toHaveBeenLastCalledWith({ chatId: "second@g.us", page: 0, unreadCount: 1 });
    await act(async () => { await emit("notification-chat-ready"); });
    expect(loadCurrentChat).toHaveBeenCalledTimes(2);
  });
});

test("catch-up, concurrent history, completion and interruption in the sidebar", async () => {
  const events = new EventTarget();
  await withDom({ EventSource: class { addEventListener = events.addEventListener.bind(events); removeEventListener = events.removeEventListener.bind(events); close() {} } }, async (root, host) => {
    const push = (data: object) => act(async () => { events.dispatchEvent(new MessageEvent("sync", { data: JSON.stringify(data) })); });
    await act(async () => root.render(<RealtimeProvider><SyncIndicator /></RealtimeProvider>));
    expect(host.textContent).toBe("");
    await push({ syncType: "offline", syncState: "running", metrics: { processed: 87, messagesPerSecond: 17.4, elapsedSeconds: 65 } });
    expect(host.textContent).toContain("87 processed"); expect(host.textContent).toContain("17.4 msg/s"); expect(host.textContent).toContain("1m 5s");
    expect(host.querySelector('[role="progressbar"]')?.hasAttribute("aria-valuenow")).toBe(false);
    await push({ syncType: "RECENT", progress: 42 }); expect(host.textContent).toContain("Syncing messages");
    await push({ syncType: "offline", syncState: "completed" }); expect(host.textContent).toContain("42%");
    await push({ syncType: "RECENT", progress: 100 }); expect(host.textContent).toBe("Sync complete");
    await push({ syncType: "offline", syncState: "running" }); await push({ syncType: "offline", syncState: "disconnected" });
    expect(host.textContent).toBe("");
  });
});

test("the composer edits inline, inserts a line break, and clears undo history after send", async () => {
  await withDom({}, async (root, host, dom) => {
    let sent = "", ids: string[] = [];
    function Harness() {
      const [value, setValue] = useState("");
      return <form onSubmit={(e) => { e.preventDefault(); sent = value; setValue(""); }}><ComposerInput value={value} members={{ "123@lid": { id: "123@lid", displayName: "Maya", contactAvatar: "", statusMessage: "" } }} onChange={(text, ms) => { setValue(text); ids = ms.map((m) => m.jid); }} /></form>;
    }
    await act(async () => root.render(<Harness />));
    const field = host.querySelector<HTMLElement>("[data-composer]")!, view = EditorView.findFromDOM(field)!;
    const enter = (shiftKey: boolean) => act(async () => { field.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", shiftKey, bubbles: true, cancelable: true }) as unknown as KeyboardEvent); });
    await act(async () => view.dispatch({ changes: { from: 0, insert: "*Hi*" }, selection: { anchor: 4 } }));
    expect(field.querySelector(".font-bold")?.textContent).toBe("Hi"); expect(field.textContent).toBe("*Hi*");
    await act(async () => { view.dispatch({ selection: { anchor: 1, head: 3 } }); toggleStyle("*")(view); });
    expect(field.textContent).toBe("Hi");
    await act(async () => { toggleStyle("*")(view); view.dispatch({ selection: { anchor: 4 } }); });
    await enter(true); expect(view.state.doc.toString()).toBe("*Hi*\n");
    await enter(false); expect(sent).toBe("*Hi*\n"); expect(view.state.doc.length).toBe(0); expect(undo(view)).toBe(false);
    await act(async () => { view.focus(); view.dispatch({ changes: { from: 0, insert: "@ma" }, selection: { anchor: 3 } }); });
    expect(host.querySelector('[role="option"]')?.textContent).toContain("Maya");
    await enter(false); expect(view.state.doc.toString()).toBe("@Maya "); expect(ids).toEqual(["123@lid"]); expect(sent).toBe("*Hi*\n");
    await act(async () => { undo(view); }); expect(ids).toEqual([]);
  });
});

test("media toolbar only appears after selection starts and closes on cancel", async () => {
  await withDom({}, async (root, host) => {
    await act(async () => root.render(<MediaSelection chatId="a" header={(start) => <button onClick={start}>Start</button>}><span>Chat</span></MediaSelection>));
    expect(host.textContent).toBe("StartChat");
    await act(async () => host.querySelector("button")!.click()); expect(host.textContent).toContain("0 selected");
    await act(async () => Array.from(host.querySelectorAll("button")).find((b) => b.textContent === "Cancel")!.click());
    expect(host.textContent).toBe("StartChat");
  });
});

test("picker submits selected recipients once and identifies partial failures", async () => {
  const requests: unknown[] = [];
  await withDom({ fetch: async (_u: string, init: RequestInit) => { requests.push(JSON.parse(String(init.body))); return Response.json([{ recipient: "1@g.us", failed: ["b"] }]); } }, async (root, host) => {
    const chats = { chats: { complete: [{ id: "1@g.us", group: true, groupName: "Team", canSend: true }] } } as ContextType<typeof ChatsContext>;
    const contacts = { contacts: [], getContact: () => undefined } as unknown as ContextType<typeof ContactsContext>;
    await act(async () => root.render(<ChatsContext.Provider value={chats}><ContactsContext.Provider value={contacts}><ForwardDialog chat="source" ids={["a", "b"]} close={() => {}} done={() => {}} /></ContactsContext.Provider></ChatsContext.Provider>));
    const send = host.querySelector("footer button") as HTMLButtonElement;
    expect(send.disabled).toBe(true);
    await act(async () => host.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click()); expect(send.disabled).toBe(false);
    await act(async () => send.click());
    expect(requests).toEqual([{ messageIds: ["a", "b"], recipients: ["1@g.us"] }]);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Team — 1 of 2 failed");
    expect(host.querySelector("footer button")).toBeNull();
  });
});

test("mixed selection offers personal deletion and retries only unfinished messages", async () => {
  const requests: unknown[] = [], own: Message = { id: "a", timestamp: Date.now(), contactId: "self", isSentFromUser: true, message: "old" };
  let completed: string[] = [];
  await withDom({ fetch: async (_u: string, init: RequestInit) => { requests.push(JSON.parse(String(init.body))); return requests.length === 2 ? Response.json({ error: "Offline" }, { status: 503 }) : Response.json(true); } }, async (root, host) => {
    await act(async () => root.render(
      <CurrentChatContext.Provider value={{ group: null } as ContextType<typeof CurrentChatContext>}>
        <ProfileContext.Provider value={{ profile: { id: "me" } } as ContextType<typeof ProfileContext>}>
          <MessageChangeDialog chat="source" targets={[own, { ...own, id: "b", isSentFromUser: false }]} editing={false} close={() => {}} completed={(ids) => { completed = ids; }} />
        </ProfileContext.Provider>
      </CurrentChatContext.Provider>,
    ));
    expect(host.textContent).not.toContain("Delete for everyone");
    const remove = () => Array.from(host.querySelectorAll("button")).find((b) => b.textContent === "Delete for me")!.click();
    await act(async () => remove()); expect(host.querySelector('[role="alert"]')?.textContent).toBe("Offline"); expect(completed).toEqual([]);
    await act(async () => remove()); expect(requests).toEqual(["a", "b", "b"].map((id) => ({ id, kind: "delete" }))); expect(completed).toEqual(["a", "b"]);
  });
});

test("isJumpToLatestShortcut accepts Ctrl+ArrowDown and rejects modifiers, repeats, and open dialogs", async () => {
  await withDom({}, async (_root, host, dom) => {
    const key = (init: Record<string, boolean | undefined>) => new dom.KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true, ...init });
    const fire = (el: Element, init: Record<string, boolean | undefined>) => { const ev = key(init); el.dispatchEvent(ev as unknown as Event); return isJumpToLatestShortcut(ev as unknown as KeyboardEvent); };
    expect(fire(host, { ctrlKey: true })).toBe(true);
    for (const init of [{}, { ctrlKey: true, shiftKey: true }, { ctrlKey: true, altKey: true }, { ctrlKey: true, metaKey: true }, { ctrlKey: true, repeat: true }, { ctrlKey: true, isComposing: true }]) {
      expect(isJumpToLatestShortcut(key(init) as unknown as KeyboardEvent)).toBe(false);
    }
    const cancelled = key({ ctrlKey: true }); cancelled.preventDefault(); expect(isJumpToLatestShortcut(cancelled as unknown as KeyboardEvent)).toBe(false);
    const dialog = document.createElement("div"), inside = document.createElement("input");
    dialog.setAttribute("role", "dialog"); dialog.appendChild(inside); document.body.appendChild(dialog);
    expect(fire(inside, { ctrlKey: true })).toBe(false);
    const nativeDialog = document.createElement("dialog"); nativeDialog.setAttribute("open", ""); document.body.appendChild(nativeDialog);
    expect(fire(host, { ctrlKey: true })).toBe(false);
  });
});

test("Ctrl+ArrowDown loads latest messages while preserving composer draft even with autocomplete open", async () => {
  await withDom({}, async (root, host, dom) => {
    const loadLatestMessages = mock(async () => {});
    function Harness() {
      const [draft, setDraft] = useState("");
      return (
        <TabContext.Provider value={{ selectedTab: "chats", selectTab: () => {}, topTabs: ["chats", "status"] }}>
          <ContactsContext.Provider value={{ contacts: [], dictionary: [], search: "", error: null, isLoading: false, getContact: () => undefined, filterContacts: () => {} }}>
            <CurrentChatContext.Provider value={makeCurrentChat({ loadLatestMessages })}>
              <MessageList /><ComposerInput value={draft} members={{ "123@lid": { id: "123@lid", displayName: "Maya", contactAvatar: "", statusMessage: "" } }} onChange={(text) => setDraft(text)} />
            </CurrentChatContext.Provider>
          </ContactsContext.Provider>
        </TabContext.Provider>
      );
    }
    await act(async () => root.render(<Harness />));
    const field = host.querySelector<HTMLElement>("[data-composer]")!, view = EditorView.findFromDOM(field)!;
    await act(async () => { view.focus(); view.dispatch({ changes: { from: 0, insert: "@ma" }, selection: { anchor: 3 } }); });
    expect(host.querySelector('[role="option"]')?.textContent).toContain("Maya");
    const shortcut = new dom.KeyboardEvent("keydown", { key: "ArrowDown", ctrlKey: true, bubbles: true, cancelable: true });
    await act(async () => { field.dispatchEvent(shortcut as unknown as Event); });
    expect(shortcut.defaultPrevented).toBe(true); expect(loadLatestMessages).toHaveBeenCalledTimes(1); expect(view.state.doc.toString()).toBe("@ma");
  });
});

test("chat messages, sidebar previews, and pinned banner resolve group and everyone mentions", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = (async () => Response.json([{
    id: "pin-1", senderId: "111@lid", text: "@120363430025782169@g.us @all check @111",
    mentionedJids: ["111@lid"], groupMentions: [{ groupJid: "120363430025782169@g.us", groupSubject: "Core Team" }],
    mentionsEveryone: true, expires: Date.now() + 60_000,
  }])) as unknown as typeof fetch;
  try {
    await withDom({}, async (root, host) => {
      const alice = { id: "111@lid", displayName: "Alice", contactAvatar: "", statusMessage: "" };
      const chatsList: Chat[] = [
        {
          id: "active-chat@g.us", contactId: ["111@lid"], group: true, groupName: "Main Group", isMember: true,
          participants: [{ id: "111@lid", name: "Alice" }], unreadCount: 0, read: true, favorite: false,
          archived: false, pinned: false, muted: false, canSend: true,
          messages: [{
            id: "last-1", contactId: "111@lid", timestamp: "2026-01-01T00:00:00Z", isSentFromUser: false,
            message: "@120363430025782169@g.us any idea? @everyone",
            groupMentions: [{ groupJid: "120363430025782169@g.us", groupSubject: "Core Team" }], mentionsEveryone: true,
          }],
        },
        {
          id: "120363430025782169@g.us", contactId: [], group: true, groupName: "Core Team", isMember: true,
          participants: [], unreadCount: 3, read: false, favorite: false, archived: false, pinned: false, muted: false, canSend: true,
          messages: [],
        },
      ];
      const opened: string[] = [];
      const chatsCtx = {
        filter: "all", search: "", setChatUnreadCount: () => {}, setChatPinned: async () => {}, setChatMuted: async () => {}, setChatArchived: async () => {},
        updateFilter: () => {}, updateSearch: () => {}, setOpenGroup: () => {},
        chats: { complete: chatsList, filtered: chatsList, isLoading: false, error: null },
      } as unknown as ContextType<typeof ChatsContext>;
      const contactsCtx = { contacts: [alice], dictionary: [["A", [alice]]] as [string, typeof alice[]][], search: "", error: null, isLoading: false, getContact: (id: string) => (id === alice.id ? alice : undefined), filterContacts: () => {} };
      const profileCtx = { profile: { id: "me@s.whatsapp.net", name: "Me", pushName: "Me", readReceiptsEnabled: true, blueTickEnabled: true, avatarUrl: "" }, isLoading: false, setReadReceiptsEnabled: () => {} };
      const currentChat = makeCurrentChat({
        chatId: "active-chat@g.us",
        group: { name: "Main Group", avatar: "", contacts: { "111@lid": alice } },
        messages: [{
          id: "msg-1", contactId: "111@lid", timestamp: "2026-01-01T00:00:00Z", isSentFromUser: false,
          message: "@120363430025782169@g.us and @external@g.us and @111 and @everyone",
          mentionedJids: ["111@lid"],
          groupMentions: [
            { groupJid: "120363430025782169@g.us", groupSubject: "Core Team" },
            { groupJid: "external@g.us", groupSubject: "External Group" },
          ],
          mentionsEveryone: true,
        }],
      });

      await act(async () => root.render(
        <RealtimeProvider>
          <TabContext.Provider value={{ selectedTab: "chats", selectTab: () => {}, topTabs: ["chats"] }}>
            <ProfileContext.Provider value={profileCtx}>
              <ContactsContext.Provider value={contactsCtx}>
                <ChatsContext.Provider value={chatsCtx}>
                  <CurrentChatContext.Provider value={currentChat}>
                    <Chats selectedTab="chats" onNewChat={() => {}} />
                    <MessageActions chat="active-chat@g.us" canSend>
                      <MessageRow
                        message={currentChat.messages[0]} isGroup senderName="Alice"
                        mentionTargets={[{ jid: alice.id, name: alice.displayName }]}
                        resolveGroupMention={(jid) => { const g = chatsList.find((c) => c.id === jid); return g ? { groupJid: g.id, name: g.groupName, isMember: g.isMember !== false } : undefined; }}
                        onOpenMention={(jid) => opened.push(jid)}
                        showSender compact={false} isLast blueTickEnabled
                      />
                    </MessageActions>
                  </CurrentChatContext.Provider>
                </ChatsContext.Provider>
              </ContactsContext.Provider>
            </ProfileContext.Provider>
          </TabContext.Provider>
        </RealtimeProvider>,
      ));

      // Sidebar preview resolves @Core Team and @everyone without raw JID.
      const sidebar = host.textContent ?? "";
      expect(sidebar).toContain("@Core Team any idea? @everyone");
      expect(sidebar).not.toContain("120363430025782169@g.us");

      // Pinned banner resolves @Core Team, @all, and @Alice without nested buttons.
      const pinBanner = host.querySelector('button[aria-label*="Pinned message"]')!;
      expect(pinBanner.textContent).toContain("@Core Team @all check @Alice");
      expect(pinBanner.querySelector("button")).toBeNull();

      // Message row: member group mention is clickable, non-member @External Group and @everyone are spans.
      const memberBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Open group Core Team"]')!;
      await act(async () => memberBtn.click());
      expect(opened).toEqual(["120363430025782169@g.us"]);
      expect(host.querySelector('button[aria-label*="External Group"]')).toBeNull();
      expect(host.querySelector('button[aria-label*="everyone"]')).toBeNull();
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("ChatInfoPanel hides empty pins and shows active pins for direct and group chats with jump and unpin", async () => {
  await withDom({}, async (root, host) => {
    const chats = { chats: { complete: [] } } as unknown as ContextType<typeof ChatsContext>;
    const contacts = { contacts: [], dictionary: [], search: "", error: null, isLoading: false, getContact: () => undefined, filterContacts: () => {} } as unknown as ContextType<typeof ContactsContext>;
    const baseActions: ContextType<typeof ActionContext> = {
      toggle: () => {}, forward: () => {}, change: () => {}, react: () => {}, pickReaction: () => {}, reply: () => {}, clear: () => {},
      jump: () => {}, pin: () => {}, pins: [], canSend: false, notify: () => {},
    };
    const contact = { id: "alice@s.whatsapp.net", displayName: "Alice", contactAvatar: "", statusMessage: "" };
    await act(async () => root.render(
      <ChatsContext.Provider value={chats}><ContactsContext.Provider value={contacts}><ActionContext.Provider value={baseActions}>
        <ChatInfoPanel chatId={contact.id} contact={contact} group={null} messages={[]} userId="me@s.whatsapp.net" />
      </ActionContext.Provider></ContactsContext.Provider></ChatsContext.Provider>,
    ));
    expect(host.querySelector('[aria-label="Pinned messages"]')).toBeNull();

    const expires = new Date("2026-12-24T12:00:00Z").getTime();
    await act(async () => root.render(
      <ChatsContext.Provider value={chats}><ContactsContext.Provider value={contacts}>
        <ActionContext.Provider value={{
          ...baseActions,
          pins: [
            { id: "p1", senderId: "me@s.whatsapp.net", isFromMe: true, text: "Check *agenda*", mediaType: "image", expires },
            { id: "p2", senderId: contact.id, text: "Notes at https://example.com", expires },
          ],
        }}>
          <ChatInfoPanel chatId={contact.id} contact={contact} group={null} messages={[]} userId="me@s.whatsapp.net" />
        </ActionContext.Provider>
      </ContactsContext.Provider></ChatsContext.Provider>,
    ));
    const directSection = host.querySelector('[aria-label="Pinned messages"]')!;
    expect(directSection.textContent).toContain("You");
    expect(directSection.textContent).toContain("Alice");
    expect(directSection.textContent).toContain("image");
    expect(directSection.textContent).toContain("Check agenda");
    expect(directSection.textContent).toContain("Expires Dec 24");
    expect(directSection.querySelector('button[aria-label^="Unpin"]')).toBeNull();

    const jump = mock(() => {}), pin = mock(() => {}), onNavigate = mock(() => {});
    const group = { name: "Team", avatar: "", contacts: { "123@lid": { id: "123@lid", displayName: "Maya", contactAvatar: "", statusMessage: "" } } };
    await act(async () => root.render(
      <ChatsContext.Provider value={chats}><ContactsContext.Provider value={contacts}>
        <ActionContext.Provider value={{
          ...baseActions, canSend: true, jump, pin,
          pins: [{ id: "g1", senderId: "123@lid", text: "Ping @123", mentionedJids: ["123@lid"], expires }],
        }}>
          <ChatInfoPanel chatId="team@g.us" contact={null} group={group} messages={[]} userId="me@s.whatsapp.net" onNavigate={onNavigate} />
        </ActionContext.Provider>
      </ContactsContext.Provider></ChatsContext.Provider>,
    ));
    const groupSection = host.querySelector('[aria-label="Pinned messages"]')!;
    expect(groupSection.textContent).toContain("Maya");
    expect(groupSection.textContent).toContain("Ping @Maya");
    const buttons = groupSection.querySelectorAll("button");
    expect(buttons).toHaveLength(2);
    await act(async () => { buttons[0].click(); });
    expect(jump).toHaveBeenCalledWith("g1"); expect(onNavigate).toHaveBeenCalledTimes(1); expect(pin).not.toHaveBeenCalled();
    await act(async () => { buttons[1].click(); });
    expect(pin).toHaveBeenCalledWith("g1", 0); expect(jump).toHaveBeenCalledTimes(1); expect(onNavigate).toHaveBeenCalledTimes(1);
  });
});

test("MessageActions shares active pins with ChatInfoPanel, loads off-window targets, and unpins", async () => {
  const expires = Date.now() + 86_400_000;
  let pins = [{ id: "m-old", senderId: "alice@s.whatsapp.net", text: "Important update", expires }];
  const requests: string[] = [];
  await withDom({
    EventSource: class { addEventListener() {} removeEventListener() {} close() {} },
    fetch: async (input: string, init?: RequestInit) => {
      const url = String(input);
      requests.push(`${init?.method ?? "GET"} ${url}`);
      if (init?.method === "POST" && url.endsWith("/pins")) { pins = []; return Response.json(true); }
      if (url.endsWith("/pins")) return Response.json(pins);
      return Response.json([]);
    },
  }, async (root, host) => {
    const loadTarget = mock(async () => {}), onNavigate = mock(() => {});
    const chats = { chats: { complete: [] } } as unknown as ContextType<typeof ChatsContext>;
    const contacts = { contacts: [], dictionary: [], search: "", error: null, isLoading: false, getContact: () => undefined, filterContacts: () => {} } as unknown as ContextType<typeof ContactsContext>;
    const contact = { id: "alice@s.whatsapp.net", displayName: "Alice", contactAvatar: "", statusMessage: "" };
    await act(async () => root.render(
      <RealtimeProvider><ChatsContext.Provider value={chats}><ContactsContext.Provider value={contacts}>
        <ProfileContext.Provider value={{ profile: { id: "me@s.whatsapp.net", name: "Me", blueTickEnabled: true, readReceiptsEnabled: true, avatarUrl: "" }, isLoading: false, setReadReceiptsEnabled: () => {} }}>
          <CurrentChatContext.Provider value={makeCurrentChat({ chatId: contact.id, contact, loadTarget })}>
            <MessageActions chat={contact.id} canSend aside={<ChatInfoPanel chatId={contact.id} contact={contact} group={null} messages={[]} userId="me@s.whatsapp.net" onNavigate={onNavigate} />}>
              <span>Messages</span>
            </MessageActions>
          </CurrentChatContext.Provider>
        </ProfileContext.Provider>
      </ContactsContext.Provider></ChatsContext.Provider></RealtimeProvider>,
    ));
    expect(requests).toEqual(["GET http://localhost:8090/api/chats/alice%40s.whatsapp.net/pins"]);
    const section = host.querySelector('[aria-label="Pinned messages"]')!;
    expect(section.textContent).toContain("Important update");
    await act(async () => { section.querySelector("button")!.click(); });
    expect(loadTarget).toHaveBeenCalledWith("m-old"); expect(onNavigate).toHaveBeenCalledTimes(1);
    await act(async () => { section.querySelector<HTMLButtonElement>('button[aria-label^="Unpin"]')!.click(); });
    expect(requests.filter((r) => r.startsWith("POST"))).toEqual(["POST http://localhost:8090/api/chats/alice%40s.whatsapp.net/pins"]);
    expect(host.querySelector('[aria-label="Pinned messages"]')).toBeNull();
  });
});
