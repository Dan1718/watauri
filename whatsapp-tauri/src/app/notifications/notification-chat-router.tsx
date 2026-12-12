import { invoke, isTauri } from "@tauri-apps/api/core";
import { getCurrentWindow } from "@tauri-apps/api/window";
import { useContext, useEffect } from "react";
import { TabContext } from "../context/tab-provider";
import { useCurrentChat } from "../hooks/use-current-chat";
import { getNotificationPreferences } from "./preferences";

type NotificationChat = { chatId: string; unreadCount: number };

export default function NotificationChatRouter() {
  const { loadCurrentChat } = useCurrentChat();
  const selectTab = useContext(TabContext)?.selectTab;

  useEffect(() => {
    if (!isTauri()) return;
    let disposed = false;
    const checkPendingChat = async () => {
      if (disposed) return;
      try {
        const chat = await invoke<NotificationChat | null>("take_notification_chat");
        if (chat && !disposed) {
          selectTab?.("chats");
          loadCurrentChat({ ...chat, page: 0 });
        }
      } catch (error) {
        console.error("Could not open notification chat", error);
      }
    };

    // Register first so a click during startup is either queued or delivered to the listener.
    const listener = getCurrentWindow().listen("notification-chat-ready", () => void checkPendingChat());
    void listener.then(checkPendingChat).catch((error) => console.error("Could not listen for notification clicks", error));
    void getNotificationPreferences().catch((error) => console.error("Could not load notification preferences", error));
    return () => {
      disposed = true;
      void listener.then((unlisten) => unlisten()).catch(() => {});
    };
  }, [loadCurrentChat, selectTab]);

  return null;
}
