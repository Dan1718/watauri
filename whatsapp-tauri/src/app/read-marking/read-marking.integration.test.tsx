import { afterEach, beforeEach, expect, test } from "bun:test";
import { Window } from "happy-dom";
import { act, useCallback, useContext, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { markBackendChatRead, sendReaction } from "../backend";
import { ChatSearch } from "../components/message-search";
import CurrentChatProvider, { isUnreadInbound, useCurrentChat, useViewportReadMarking, useViewportScrollerRef, type CurrentChat } from "../context/current-chat-provider";
import { ChatsContext, ChatsProvider, ContactsContext, ProfileContext, RealtimeProvider, TabContext, type Chats } from "../context/providers";

let root: Root, dom: Window, current: CurrentChat, chats: Chats, setArchived: (id: string, archived: boolean) => Promise<void>;
let focused = true, visibility = "visible", selectedTab = "chats", receipts = true, deferChats = false, serverUnreadCount = 3, groupWindow = false;
let requests: { chatId: string; sendReceipt: boolean; messageIds?: string[] }[], readResponses: ((res: Response) => void)[], resolveChats: ((res: Response) => void) | undefined;
const originalFetch = globalThis.fetch;
const browserGlobals = ["EventSource", "window", "document", "HTMLElement", "MutationObserver", "ResizeObserver", "IS_REACT_ACT_ENVIRONMENT"] as const;
const originalGlobals = new Map(browserGlobals.map((k) => [k, Object.getOwnPropertyDescriptor(globalThis, k)]));

const backendChat = (id: string) => ({ id, unreadCount: serverUnreadCount, isGroup: false, isArchived: false, isPinned: false, isMuted: false, canSend: true });
const wrapFetch = (fn: (url: URL, init: RequestInit | undefined, base: typeof fetch, input: string | URL | Request) => Promise<Response>) => {
  const base = globalThis.fetch;
  globalThis.fetch = ((input, init) => fn(new URL(String(input)), init, base, input)) as typeof fetch;
};
function mockEvents() {
  const events = new EventTarget();
  Object.defineProperty(globalThis, "EventSource", { configurable: true, value: class { addEventListener = events.addEventListener.bind(events); removeEventListener = events.removeEventListener.bind(events); close() {} } });
  return (type: string, data: object) => act(async () => { events.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(data) })); });
}

function Probe() { current = useCurrentChat(); const ctx = useContext(ChatsContext)!; chats = ctx.chats; setArchived = ctx.setChatArchived; return null; }
function Harness({ canUseWhatsApp, children }: { canUseWhatsApp: boolean; children?: React.ReactNode }) {
  return (
    <TabContext.Provider value={{ selectedTab, selectTab: () => {}, topTabs: ["chats", "status"] }}>
      <ProfileContext.Provider value={{ profile: { id: "me", name: "Me", blueTickEnabled: true, readReceiptsEnabled: receipts, avatarUrl: "" }, isLoading: false, setReadReceiptsEnabled: () => {} }}>
        <ContactsContext.Provider value={{ contacts: [], dictionary: [], search: "", error: null, isLoading: false, getContact: () => undefined, filterContacts: () => {} }}>
          <RealtimeProvider><ChatsProvider><CurrentChatProvider canUseWhatsApp={canUseWhatsApp}><Probe />{children}</CurrentChatProvider></ChatsProvider></RealtimeProvider>
        </ContactsContext.Provider>
      </ProfileContext.Provider>
    </TabContext.Provider>
  );
}

beforeEach(() => {
  dom = new Window({ url: "http://localhost" });
  Object.assign(globalThis, { window: dom, document: dom.document, HTMLElement: dom.HTMLElement, MutationObserver: dom.MutationObserver, ResizeObserver: dom.ResizeObserver, IS_REACT_ACT_ENVIRONMENT: true });
  focused = true; visibility = "visible"; selectedTab = "chats"; receipts = true; deferChats = false; resolveChats = undefined; serverUnreadCount = 3; groupWindow = false; requests = []; readResponses = [];
  Object.defineProperty(dom.document, "visibilityState", { get: () => visibility });
  dom.document.hasFocus = () => focused;
  globalThis.fetch = (async (input, init) => {
    const url = new URL(String(input));
    if (url.pathname === "/api/chats") {
      if (deferChats) return new Promise<Response>((r) => { resolveChats = r; });
      const ids = url.searchParams.getAll("id");
      return Response.json((ids.length ? ids : ["a", "b"]).map(backendChat));
    }
    const chatId = url.pathname.split("/api/chats/")[1].split("/")[0];
    if (url.pathname.endsWith("/read")) { requests.push({ chatId, ...JSON.parse(String(init?.body)) }); return new Promise<Response>((r) => { readResponses.push(r); }); }
    if (groupWindow) {
      const forward = url.searchParams.get("after") === "forward";
      return Response.json({
        messages: (forward ? [4] : [1, 2, 3]).map((id) => ({ id: `${chatId}-${id}`, senderId: "sender", text: String(id), timestamp: `2026-01-01T00:00:0${id}Z`, status: "received", unread: id === 2 || id === 4, isFromMe: id === 3 })),
        anchorMessageId: forward ? undefined : `${chatId}-2`, nextCursor: null, latestCursor: "revision", newerCursor: forward ? null : "forward", hasMore: false,
      });
    }
    return Response.json({ messages: ["1", "2", "3"].map((id) => ({ id: `${chatId}-${id}`, senderId: "sender", text: id, timestamp: `2026-01-01T00:00:0${id}Z`, status: "received", isFromMe: id === "3" })), nextCursor: null, latestCursor: "cursor", hasMore: false });
  }) as typeof fetch;
  root = createRoot(dom.document.createElement("div") as unknown as HTMLElement);
});

afterEach(async () => {
  await act(async () => root.unmount()); await dom.happyDOM.close(); globalThis.fetch = originalFetch;
  for (const k of browserGlobals) { const d = originalGlobals.get(k); if (d) Object.defineProperty(globalThis, k, d); else Reflect.deleteProperty(globalThis, k); }
});

const render = (canUseWhatsApp = true) => act(async () => root.render(<Harness canUseWhatsApp={canUseWhatsApp} />));
const open = (chatId: string) => act(async () => current.loadCurrentChat({ chatId, unreadCount: 3 }));
const mark = (chatId: string, ids: string[]) => act(async () => current.markVisibleMessagesRead(chatId, ids));
const respond = (i: number, unreadCount: number) => act(async () => readResponses[i](Response.json({ unreadCount })));

test("archiving keeps the chat open and accepts later linked-device changes", async () => {
  let archived = false, offline = false;
  const emitEvent = mockEvents();
  wrapFetch(async (url, init, base, input) => {
    if (url.pathname === "/api/chats/a/archive" && init?.method === "PUT") { if (offline) return new Response(null, { status: 503 }); archived = JSON.parse(String(init.body)).archived; return new Response(null, { status: 204 }); }
    if (url.pathname === "/api/chats" && url.searchParams.get("id") === "a") return Response.json([{ ...backendChat("a"), isArchived: archived }]);
    return base(input, init);
  });
  await render(); await open("a");
  const isArchived = () => chats.complete.find((c) => c.id === "a")?.archived;
  await act(async () => setArchived("a", true)); expect(isArchived()).toBe(true); expect(current.chatId).toBe("a");
  offline = true; await expect(setArchived("a", false)).rejects.toThrow(); expect(isArchived()).toBe(true);
  archived = false; await emitEvent("chat", { chatId: "a" }); expect(isArchived()).toBe(false);
});
test("realtime receipts refresh only affected summaries and preserve other chats", async () => {
  const emitEvent = mockEvents(), queries: string[] = [];
  wrapFetch((url, init, base, input) => { queries.push(url.search); return base(input, init); });
  await render(); const untouched = chats.complete[1]; serverUnreadCount = 1;
  await emitEvent("receipt", { chatId: "a" });
  expect(queries).toEqual(["?summary=1", "?summary=1&id=a"]); expect(chats.complete[0].unreadCount).toBe(1); expect(chats.complete[1]).toBe(untouched);
});
test("opening a group loads just its roster and changing chats drops it", async () => {
  const queries: string[] = [];
  wrapFetch(async (url, init, base, input) => {
    if (url.pathname !== "/api/chats") return base(input, init);
    queries.push(url.search);
    const group = { ...backendChat("a"), isGroup: true, name: "Test group" };
    return url.searchParams.has("summary") ? Response.json([group, backendChat("b")]) : Response.json([{ ...group, participants: [{ id: "123@lid", name: "Alex", isSaved: true }] }]);
  });
  await render(); expect(queries).toEqual(["?summary=1"]);
  await open("a"); expect(queries).toEqual(["?summary=1", "?id=a"]); expect(current.group?.contacts["123@lid"]?.displayName).toBe("Alex");
  await open("b"); expect(chats.complete.find((c) => c.id === "a")?.participants).toEqual([]);
});
test("cached messages can be marked read offline while sending stays disabled", async () => {
  await render(false); await open("a");
  expect(current.messages.map(({ id }) => id)).toEqual(["a-1", "a-2", "a-3"]); expect(current.sendMessage("offline draft")).toBe(false);
  await mark("a", ["a-1"]); expect(requests).toEqual([{ chatId: "a", sendReceipt: true, messageIds: ["a-1"] }]);
  await respond(0, 2); expect(current.unreadCount).toBe(2);
});
test("opening never reads a chat; explicit reads honor privacy, deduplicate, and reconcile cache", async () => {
  await render(); await open("a"); expect(requests).toHaveLength(0);
  receipts = false; await render();
  await mark("a", ["a-1", "a-2", "a-3"]); expect(requests).toEqual([{ chatId: "a", sendReceipt: false, messageIds: ["a-2"] }]);
  await mark("a", ["a-1"]); expect(requests).toHaveLength(1);
  await respond(0, 1); expect(current.unreadCount).toBe(1); expect(current.messages.map(({ read }) => read)).toEqual([true, true, false]);
  expect(chats.complete.find(({ id }) => id === "a")!.unreadCount).toBe(1);
  await open("b"); await open("a"); expect(current.messages[0].read).toBe(true);
  await mark("a", ["a-1", "a-2"]); expect(requests).toHaveLength(1);
});
test("a partial unread window excludes old history and blocks whole-chat reads", async () => {
  groupWindow = true; await render(); await open("a");
  expect(current.hasNewerMessages).toBe(true); expect(current.unreadAnchorMessageId).toBe("a-2");
  await mark("a", ["a-1", "a-3"]); await act(async () => current.markEntireChatRead("a")); expect(requests).toHaveLength(0);
  await act(async () => current.loadNewerMessages!());
  expect(current.hasNewerMessages).toBe(false); expect(current.messages.map(({ id }) => id)).toEqual(["a-1", "a-2", "a-3", "a-4"]);
  await mark("a", ["a-4"]); expect(requests[0].messageIds).toEqual(["a-4"]);
  await respond(0, 0); expect(current.messages.find(isUnreadInbound)).toBeUndefined();
  await act(async () => current.markEntireChatRead("a")); expect(requests).toHaveLength(2); expect(requests[1].messageIds).toBeUndefined(); await respond(1, 0);
});
test("a late read response only changes its own chat and cache after switching chats", async () => {
  await render(); await open("a"); await mark("a", ["a-1"]); await open("b"); await mark("a", ["a-2"]); expect(requests).toHaveLength(1);
  await respond(0, 2); expect(current.chatId).toBe("b"); expect(current.unreadCount).toBe(3); expect(current.messages.every(({ read }) => !read)).toBe(true);
  expect(chats.complete.find(({ id }) => id === "a")!.unreadCount).toBe(2);
  await open("a"); expect(current.messages[0].read).toBe(true);
});
test("dispatch is blocked when unfocused, hidden, or on another app tab", async () => {
  await render(); await open("a");
  focused = false; await mark("a", ["a-1"]); focused = true; visibility = "hidden"; await mark("a", ["a-1"]); visibility = "visible";
  selectedTab = "status"; await render(); await mark("a", ["a-1"]); expect(requests).toHaveLength(0);
  selectedTab = "chats"; await render(); await mark("a", ["a-1"]); expect(requests[0].sendReceipt).toBe(true); await respond(0, 2);
});
test("API omits IDs for a whole-chat read request", async () => {
  const pending = markBackendChatRead("a", true, []); expect(requests).toEqual([{ chatId: "a", sendReceipt: true }]);
  await respond(0, 0); await expect(pending).resolves.toEqual({ unreadCount: 0 });
});
test("viewport batch remeasures after scrolling, excludes overscan, and checks focus at flush", async () => {
  const batches: string[][] = [], scroller = dom.document.createElement("div"), row = dom.document.createElement("div");
  row.dataset.unreadMessageId = "1"; scroller.append(row); let top = 310;
  scroller.getBoundingClientRect = () => new dom.DOMRect(0, 50, 500, 250); row.getBoundingClientRect = () => new dom.DOMRect(0, top, 100, 50);
  const markVisible = (_chatId: string, ids: string[]) => { if (ids.length) batches.push(ids); };
  function ViewportProbe() { const set = useViewportReadMarking("a", markVisible); return <div ref={(n) => { if (n) set(scroller as unknown as HTMLElement); }} />; }
  await act(async () => root.render(<TabContext.Provider value={{ selectedTab: "chats", selectTab: () => {}, topTabs: [] }}><ViewportProbe /></TabContext.Provider>));
  await act(async () => { await Bun.sleep(230); }); expect(batches).toHaveLength(0);
  top = 100; scroller.dispatchEvent(new dom.Event("scroll")); await act(async () => { await Bun.sleep(130); });
  top = 280; scroller.dispatchEvent(new dom.Event("scroll")); top = 100; scroller.dispatchEvent(new dom.Event("scroll"));
  await act(async () => { await Bun.sleep(120); }); expect(batches).toHaveLength(0);
  focused = false; dom.dispatchEvent(new dom.Event("blur")); await act(async () => { await Bun.sleep(230); }); expect(batches).toHaveLength(0);
  focused = true; dom.dispatchEvent(new dom.Event("focus")); await act(async () => { await Bun.sleep(230); }); expect(batches).toEqual([["1"]]);
});
test("viewport scroller ref stays attached across state and parent rerenders", async () => {
  const attached: (HTMLElement | globalThis.Window | null)[] = [];
  function RefProbe({ revision }: { revision: number }) {
    const [scroller, setScroller] = useState<HTMLElement | null>(null), scrollerRef = useRef<HTMLElement | null>(null);
    const track = useCallback((el: HTMLElement | globalThis.Window | null) => { attached.push(el); setScroller(el instanceof HTMLElement ? el : null); }, []);
    return <div data-revision={revision} data-attached={Boolean(scroller)} ref={useViewportScrollerRef(track, scrollerRef)} />;
  }
  await act(async () => root.render(<RefProbe revision={0} />)); await act(async () => root.render(<RefProbe revision={1} />));
  expect(attached).toHaveLength(1); expect(attached[0]).toBeInstanceOf(dom.HTMLElement);
});
test("a chat poll started before a read cannot restore its old count; fresh polls still update counts", async () => {
  await render(); await open("a"); selectedTab = "status"; await render(); deferChats = true; selectedTab = "chats"; await render();
  expect(resolveChats).toBeDefined();
  await mark("a", ["a-1"]); await respond(0, 2); await act(async () => resolveChats!(Response.json([backendChat("a"), backendChat("b")])));
  expect(current.unreadCount).toBe(2); expect(chats.complete.find(({ id }) => id === "a")!.unreadCount).toBe(2); expect(current.messages[0].read).toBe(true);
  selectedTab = "status"; await render(); deferChats = false; serverUnreadCount = 4; selectedTab = "chats"; await render();
  expect(current.unreadCount).toBe(4); expect(current.messages[0].read).toBe(true);
});
test("switching away and back while a read is in flight reconciles the reopened chat", async () => {
  await render(); await open("a"); await mark("a", ["a-1"]); await open("b"); await open("a"); await respond(0, 2);
  expect(current.chatId).toBe("a"); expect(current.unreadCount).toBe(2); expect(current.messages[0].read).toBe(true);
  await mark("a", ["a-1"]); expect(requests).toHaveLength(1);
});
test("failed reads keep their optimistic marker, retry, and do not set errors on another chat", async () => {
  await render(); await open("a"); await mark("a", ["a-1"]); await open("b");
  await act(async () => readResponses[0](new Response(null, { status: 500 }))); expect(current.error).toBeNull();
  await open("a"); await mark("a", ["a-1"]); await open("b"); await open("a");
  await act(async () => readResponses[1](new Response(null, { status: 500 }))); expect(current.error).toBeNull(); expect(current.messages[0].read).toBe(true);
  await mark("a", ["a-1"]); expect(requests).toHaveLength(3); await respond(2, 2); expect(current.messages[0].read).toBe(true);
});
test("sending a reply keeps the quote through acknowledgement and transmits raw formatting", async () => {
  await render(); await open("a");
  const quote = { id: "a-1", senderId: "sender", text: "1" }; let ack!: (res: Response) => void, body: unknown;
  wrapFetch(async (url, init, base, input) => { if (!url.pathname.endsWith("/a/send")) return base(input, init); body = JSON.parse(String(init?.body)); return new Promise<Response>((r) => { ack = r; }); });
  await act(async () => { expect(current.sendMessage("*hello* @123", quote, ["123@lid"])).toBe(true); });
  expect(body).toMatchObject({ text: "*hello* @123", replyToId: "a-1", mentionedJids: ["123@lid"] });
  expect(current.messages.find((m) => m.pending)?.quote).toEqual(quote); expect(current.messages.find((m) => m.pending)?.mentionedJids).toEqual(["123@lid"]);
  await act(async () => ack(Response.json({ id: "sent", senderId: "me", text: "*hello* @123", mentionedJids: ["123@lid"], timestamp: "2026-01-02T00:00:00Z", isFromMe: true, status: "sent", quote })));
  expect(current.messages.find((m) => m.id === "sent")?.quote).toEqual(quote); expect(current.messages.some((m) => m.pending)).toBe(false);
});
test("jump to latest replaces the unread window without walking forward or marking it read", async () => {
  groupWindow = true; await render(); await open("a"); expect(current.hasNewerMessages).toBe(true);
  const queries: string[] = [];
  wrapFetch(async (url, init, base, input) => {
    if (url.pathname !== "/api/chats/a") return base(input, init); queries.push(url.search);
    return Response.json({ messages: [{ id: "a-500", senderId: "sender", text: "last", timestamp: "2026-01-02T00:00:00Z", status: "received" }], nextCursor: "older", latestCursor: "revision-500", hasMore: true });
  });
  await act(async () => current.loadLatestMessages());
  expect(queries).toEqual(["?limit=100"]); expect(current.messages.map((m) => m.id)).toEqual(["a-500"]);
  expect(current.hasNewerMessages).toBe(false); expect(current.hasMoreMessages).toBe(true); expect(current.unreadAnchorMessageId).toBeNull(); expect(requests).toEqual([]);
});
test("reaction requests and message pages preserve the selected emoji", async () => {
  const sent: unknown[] = [];
  wrapFetch(async (url, init, base, input) => {
    if (url.pathname === "/api/chats/a/reactions" && init?.method === "POST") { sent.push(JSON.parse(String(init.body))); return Response.json(true); }
    const res = await base(input, init); if (url.pathname !== "/api/chats/a") return res;
    const page = await res.json(); page.messages[0].ownReaction = "👩🏾‍💻"; return Response.json(page);
  });
  await render(true); await open("a"); expect(current.messages[0].reactions).toEqual([{ emoji: "👩🏾‍💻", count: 1 }]);
  await sendReaction("a", "a-1", "❤️"); await sendReaction("a", "a-1", ""); expect(sent).toEqual([{ id: "a-1", emoji: "❤️" }, { id: "a-1", emoji: "" }]);
});
test("reaction groups update on message events even when only ownership changes", async () => {
  const emitEvent = mockEvents(); let ownReaction: string | undefined = "😂", emojis = ["😂", "❤️", "👍", "❤️"];
  wrapFetch(async (url, init, base, input) => {
    const res = await base(input, init); if (url.pathname !== "/api/chats/a") return res;
    const page = await res.json(); page.messages[0].ownReaction = ownReaction;
    page.messages[0].reactions = emojis.map((emoji, timestamp) => ({ emoji, timestamp, senderId: String(timestamp) }));
    return Response.json(page);
  });
  await render(); await open("a");
  const refresh = () => emitEvent("message", { chatId: "a", messageIds: ["a-1"] });
  expect(current.messages[0].reactions).toEqual([{ emoji: "❤️", count: 2 }, { emoji: "😂", count: 1 }, { emoji: "👍", count: 1 }]); expect(current.messages[0].ownReaction).toBe("😂");
  ownReaction = "👍"; await refresh(); expect(current.messages[0].ownReaction).toBe("👍");
  ownReaction = undefined; emojis = []; await refresh(); expect(current.messages[0].reactions).toBeUndefined(); expect(current.messages[0].ownReaction).toBeUndefined();
});
test("selecting a search hit anchors the conversation without marking it read", async () => {
  const anchors: string[] = [];
  wrapFetch((url, init, base, input) => { if (url.searchParams.has("anchor")) anchors.push(url.searchParams.get("anchor")!); return base(input, init); });
  await render();
  await act(async () => current.loadCurrentChat({ chatId: "a", unreadCount: 3, searchTarget: { id: "a-2" } }));
  await act(async () => current.loadCurrentChat({ chatId: "a", searchTarget: { id: "older" } }));
  await open("b"); expect(anchors).toEqual(["message:a-2", "message:older", "oldestUnread"]); expect(current.searchTarget).toBeUndefined(); expect(requests).toEqual([]);
});
test("in-chat media filters find captionless messages and open the selected hit", async () => {
  const searches: URLSearchParams[] = []; let closed = false;
  wrapFetch(async (url, init, base, input) => {
    if (url.pathname !== "/api/messages/search") return base(input, init);
    searches.push(url.searchParams);
    return Response.json([{ chatJid: "a", id: "a-2", senderId: "sender", timestamp: "2026-01-01T00:00:00Z", mediaType: "audio", text: "" }]);
  });
  const container = document.createElement("div");
  await act(async () => root.render(<Harness canUseWhatsApp>{createPortal(<ChatSearch chatId="a" close={() => { closed = true; }} />, container)}</Harness>));
  await act(async () => container.querySelector<HTMLButtonElement>("button[aria-expanded]")!.click());
  const media = container.querySelectorAll("select")[1];
  await act(async () => { media.value = "audio"; media.dispatchEvent(new window.Event("change", { bubbles: true })); });
  await act(async () => { await new Promise((r) => setTimeout(r, 300)); });
  expect(searches[0].get("mediaType")).toBe("audio"); expect(searches[0].get("chatId")).toBe("a");
  const hit = container.querySelector<HTMLButtonElement>('section[aria-label="Message results"] button')!;
  expect(hit.textContent).toContain("audio"); await act(async () => hit.click());
  expect(current.searchTarget?.id).toBe("a-2"); expect(closed).toBe(true); expect(requests).toEqual([]);
});
test("connected SSE caches group rosters across switches and ignores unrelated meta scopes", async () => {
  const events = new EventTarget();
  let triggerOpen!: () => void;
  Object.defineProperty(globalThis, "EventSource", {
    configurable: true,
    value: class {
      onopen: (() => void) | null = null;
      addEventListener = events.addEventListener.bind(events);
      removeEventListener = events.removeEventListener.bind(events);
      close() {}
      constructor() { triggerOpen = () => this.onopen?.(); }
    },
  });
  const queries: string[] = [];
  wrapFetch(async (url, init, base, input) => {
    if (url.pathname !== "/api/chats") return base(input, init);
    queries.push(url.search);
    const group = { ...backendChat("a"), isGroup: true, name: "Group A" };
    return url.searchParams.has("summary") ? Response.json([group, backendChat("b")]) : Response.json([{ ...group, participants: [{ id: "123@lid", name: "Alex", isSaved: true }] }]);
  });
  await render();
  await act(async () => triggerOpen());
  expect(queries).toEqual(["?summary=1"]);
  await open("a"); expect(queries).toEqual(["?summary=1", "?id=a"]);
  await open("b"); await open("a");
  expect(queries).toEqual(["?summary=1", "?id=a"]);
  await act(async () => { events.dispatchEvent(new MessageEvent("chat", { data: JSON.stringify({ chatId: "a", scope: "meta" }) })); });
  expect(queries).toEqual(["?summary=1", "?id=a", "?summary=1&id=a"]);
  await act(async () => { events.dispatchEvent(new MessageEvent("chat", { data: JSON.stringify({ chatId: "a", scope: "roster" }) })); });
  expect(queries).toEqual(["?summary=1", "?id=a", "?summary=1&id=a", "?summary=1&id=a", "?id=a"]);
});
