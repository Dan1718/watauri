import { expect, mock, test } from "bun:test";
import { emit } from "@tauri-apps/api/event";
import { mockIPC, mockWindows } from "@tauri-apps/api/mocks";
import { Window } from "happy-dom";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { CurrentChatContext, type CurrentChat } from "../context/current-chat-provider";
import { TabContext } from "../context/tab-provider";
import NotificationChatRouter from "./notification-chat-router";

test("opens a notification chat queued before the frontend started and handles later clicks", async () => {
  const dom = new Window({ url: "http://localhost" });
  const globals = {
    window: dom,
    document: dom.document,
    localStorage: dom.localStorage,
    isTauri: true,
    IS_REACT_ACT_ENVIRONMENT: true,
  };
  const originalGlobals = Object.keys(globals).map((key) => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const);
  Object.assign(globalThis, globals);
  const root = createRoot(dom.document.createElement("div") as unknown as HTMLElement);

  try {
    let pending: { chatId: string; unreadCount: number } | null = { chatId: "first@g.us", unreadCount: 3 };
    mockWindows("main");
    mockIPC((command) => {
      if (command === "notification_preferences") return { enabled: true, previews: true };
      if (command === "take_notification_chat") {
        const chat = pending;
        pending = null;
        return chat;
      }
      throw new Error(`Unexpected Tauri command ${command}`);
    }, { shouldMockEvents: true });

    const loadCurrentChat = mock<CurrentChat["loadCurrentChat"]>(() => {});
    const selectTab = mock(() => {});
    const current: CurrentChat = {
      chatId: "project@g.us", contact: null, group: null, messages: [], page: 0,
      unreadCount: 0, isLoading: false, error: null, hasMoreMessages: false, unreadAnchorMessageId: null,
      loadCurrentChat, sendMessage: () => false, canUseWhatsApp: true, loadOlderMessages: async () => {},
      loadLatestMessages: async () => {},
      markVisibleMessagesRead: () => {}, markEntireChatRead: () => {},
    };
    await act(async () => root.render(
      <TabContext.Provider value={{ selectedTab: "settings", selectTab, topTabs: [] }}>
        <CurrentChatContext.Provider value={current}>
          <NotificationChatRouter />
        </CurrentChatContext.Provider>
      </TabContext.Provider>,
    ));

    expect(selectTab).toHaveBeenCalledWith("chats");
    expect(loadCurrentChat).toHaveBeenCalledWith({ chatId: "first@g.us", page: 0, unreadCount: 3 });

    pending = { chatId: "second@g.us", unreadCount: 1 };
    await act(async () => { await emit("notification-chat-ready"); });
    expect(loadCurrentChat).toHaveBeenLastCalledWith({ chatId: "second@g.us", page: 0, unreadCount: 1 });
    await act(async () => { await emit("notification-chat-ready"); });
    expect(loadCurrentChat).toHaveBeenCalledTimes(2);
  } finally {
    await act(async () => root.unmount());
    for (const [key, descriptor] of originalGlobals) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else Reflect.deleteProperty(globalThis, key);
    }
    await dom.close();
  }
});
