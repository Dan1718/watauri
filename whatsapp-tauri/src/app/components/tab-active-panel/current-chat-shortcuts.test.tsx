import { afterEach, beforeEach, expect, mock, test } from "bun:test";
import { Window } from "happy-dom";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { EditorView } from "@codemirror/view";
import { ContactsContext } from "../../context/contacts-provider";
import { CurrentChatContext, type CurrentChat } from "../../context/current-chat-provider";
import { TabContext } from "../../context/tab-provider";
import ComposerInput from "./composer-input";
import { isJumpToLatestShortcut, MessageList } from "./current-chat";

let dom: Window;
let root: Root;
const browserGlobals = [
  "window", "document", "Element", "HTMLElement", "Node",
  "MutationObserver", "ResizeObserver", "IntersectionObserver",
  "requestAnimationFrame", "cancelAnimationFrame", "IS_REACT_ACT_ENVIRONMENT",
] as const;
const originalGlobals = new Map(browserGlobals.map((key) => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));

beforeEach(() => {
  dom = new Window({ url: "http://localhost" });
  Object.assign(globalThis, {
    window: dom,
    document: dom.document,
    Element: dom.Element,
    HTMLElement: dom.HTMLElement,
    Node: dom.Node,
    MutationObserver: dom.MutationObserver,
    ResizeObserver: dom.ResizeObserver,
    IntersectionObserver: dom.IntersectionObserver,
    requestAnimationFrame: (callback: FrameRequestCallback) => setTimeout(() => callback(Date.now()), 0),
    cancelAnimationFrame: (id: number) => clearTimeout(id),
    IS_REACT_ACT_ENVIRONMENT: true,
  });
});

afterEach(async () => {
  if (root) {
    await act(async () => root.unmount());
  }
  dom.close();
  for (const key of browserGlobals) {
    const descriptor = originalGlobals.get(key);
    if (descriptor) Object.defineProperty(globalThis, key, descriptor);
    else delete (globalThis as Record<string, unknown>)[key];
  }
});

function makeCurrentChat(overrides: Partial<CurrentChat> = {}): CurrentChat {
  return {
    chatId: "chat-1",
    contact: null,
    messages: [{
      id: "m1",
      contactId: "alice",
      message: "Hello",
      timestamp: "2026-01-01T00:00:00Z",
      isSentFromUser: false,
      sent: true,
      delivered: true,
      read: false,
    }],
    group: null,
    page: 0,
    unreadCount: 0,
    isLoading: false,
    error: null,
    hasMoreMessages: false,
    hasNewerMessages: true,
    unreadAnchorMessageId: null,
    canUseWhatsApp: true,
    loadCurrentChat: async () => {},
    sendMessage: () => true,
    loadTarget: async () => {},
    loadOlderMessages: async () => {},
    loadLatestMessages: async () => {},
    loadNewerMessages: async () => {},
    markVisibleMessagesRead: () => {},
    markEntireChatRead: async () => {},
    ...overrides,
  };
}

test("isJumpToLatestShortcut accepts Ctrl+ArrowDown and rejects modifiers, repeats, and open dialogs", () => {
  const target = document.createElement("div");
  document.body.appendChild(target);
  const key = (init: {
    ctrlKey?: boolean;
    shiftKey?: boolean;
    altKey?: boolean;
    metaKey?: boolean;
    repeat?: boolean;
    isComposing?: boolean;
  }) => new dom.KeyboardEvent("keydown", {
    key: "ArrowDown", bubbles: true, cancelable: true, ...init,
  });

  const valid = key({ ctrlKey: true });
  target.dispatchEvent(valid as unknown as Event);
  expect(isJumpToLatestShortcut(valid as unknown as KeyboardEvent)).toBe(true);

  expect(isJumpToLatestShortcut(key({}) as unknown as KeyboardEvent)).toBe(false);
  expect(isJumpToLatestShortcut(key({ ctrlKey: true, shiftKey: true }) as unknown as KeyboardEvent)).toBe(false);
  expect(isJumpToLatestShortcut(key({ ctrlKey: true, altKey: true }) as unknown as KeyboardEvent)).toBe(false);
  expect(isJumpToLatestShortcut(key({ ctrlKey: true, metaKey: true }) as unknown as KeyboardEvent)).toBe(false);
  expect(isJumpToLatestShortcut(key({ ctrlKey: true, repeat: true }) as unknown as KeyboardEvent)).toBe(false);
  expect(isJumpToLatestShortcut(key({ ctrlKey: true, isComposing: true }) as unknown as KeyboardEvent)).toBe(false);

  const cancelled = key({ ctrlKey: true });
  cancelled.preventDefault();
  expect(isJumpToLatestShortcut(cancelled as unknown as KeyboardEvent)).toBe(false);

  const dialog = document.createElement("div");
  dialog.setAttribute("role", "dialog");
  const insideDialog = document.createElement("input");
  dialog.appendChild(insideDialog);
  document.body.appendChild(dialog);
  const dialogEvent = key({ ctrlKey: true });
  insideDialog.dispatchEvent(dialogEvent as unknown as Event);
  expect(isJumpToLatestShortcut(dialogEvent as unknown as KeyboardEvent)).toBe(false);

  const nativeDialog = document.createElement("dialog");
  nativeDialog.setAttribute("open", "");
  document.body.appendChild(nativeDialog);
  const withNativeDialog = key({ ctrlKey: true });
  target.dispatchEvent(withNativeDialog as unknown as Event);
  expect(isJumpToLatestShortcut(withNativeDialog as unknown as KeyboardEvent)).toBe(false);
});

test("Ctrl+ArrowDown loads latest messages while preserving composer draft even with autocomplete open", async () => {
  const host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  const loadLatestMessages = mock(async () => {});
  const context = makeCurrentChat({ loadLatestMessages });

  function Harness() {
    const [draft, setDraft] = useState("");
    return (
      <TabContext.Provider value={{ selectedTab: "chats", selectTab: () => {}, topTabs: ["chats", "status"] }}>
        <ContactsContext.Provider value={{
          contacts: [], dictionary: [], filteredContacts: [], search: "", error: null, isLoading: false,
          getContact: () => undefined, filterContacts: () => {}, setIsContactTyping: () => {},
        }}>
          <CurrentChatContext.Provider value={context}>
            <MessageList
              chatId={context.chatId!}
              messages={context.messages}
              isGroup={false}
              blueTickEnabled={true}
              isLoading={false}
              error={null}
              hasMoreMessages={false}
              hasNewerMessages={context.hasNewerMessages}
              loadOlderMessages={async () => {}}
              unreadCount={0}
              unreadAnchorMessageId={null}
              scrollToBottomRequest={0}
              markVisibleMessagesRead={() => {}}
              onOpenMention={() => {}}
            />
            <ComposerInput
              value={draft}
              members={{ "123@lid": { id: "123@lid", displayName: "Maya", contactAvatar: "", statusMessage: "" } }}
              onChange={(text) => setDraft(text)}
            />
          </CurrentChatContext.Provider>
        </ContactsContext.Provider>
      </TabContext.Provider>
    );
  }

  await act(async () => root.render(<Harness />));
  const field = host.querySelector<HTMLElement>("[data-composer]")!;
  const view = EditorView.findFromDOM(field)!;
  await act(async () => {
    view.focus();
    view.dispatch({ changes: { from: 0, insert: "@ma" }, selection: { anchor: 3 } });
  });
  expect(host.querySelector('[role="option"]')?.textContent).toContain("Maya");

  const shortcut = new dom.KeyboardEvent("keydown", {
    key: "ArrowDown", ctrlKey: true, bubbles: true, cancelable: true,
  });
  await act(async () => {
    field.dispatchEvent(shortcut as unknown as Event);
  });

  expect(shortcut.defaultPrevented).toBe(true);
  expect(loadLatestMessages).toHaveBeenCalledTimes(1);
  expect(view.state.doc.toString()).toBe("@ma");
});
