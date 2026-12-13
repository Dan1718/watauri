"use client";

import { useEffect, useRef, type KeyboardEvent, type PointerEvent } from "react";
import ChatsProvider from "../context/chats-provider";
import ContactsProvider from "../context/contacts-provider";
import CurrentChatProvider from "../context/current-chat-provider";
import NewChatProvider from "../context/new-chat-provider";
import ProfileProvider from "../context/profile-provider";
import RealtimeProvider, { useRealtime } from "../context/realtime-provider";
import NotificationChatRouter from "../notifications/notification-chat-router";
import TabProvider from "../context/tab-provider";
import TabActivePanel from "./tab-active-panel";
import TabIcons from "./tab-icons";
import TabPanel from "./tab-panel";

type ResizeGeometry = {
  element: HTMLDivElement;
  left: number;
  max: number;
};

const CHAT_LIST_WIDTH_KEY = "chat-list-width";

export default function AuthenticatedShell({ connectionStatus }: { connectionStatus: string }) {
  const chatListRef = useRef<HTMLDivElement>(null);
  const resizeRef = useRef<ResizeGeometry | null>(null);

  useEffect(() => {
    const element = chatListRef.current;
    const storedWidth = Number(localStorage.getItem(CHAT_LIST_WIDTH_KEY));
    if (!element || !storedWidth || !Number.isFinite(storedWidth)) return;
    const { left } = element.getBoundingClientRect();
    const max = Math.max(320, window.innerWidth - left - 420);
    element.style.width = `${Math.min(Math.max(storedWidth, 320), max)}px`;
  }, []);

  const resizeWithKeyboard = (event: KeyboardEvent<HTMLDivElement>) => {
    if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return;
    const element = chatListRef.current;
    if (!element) return;
    event.preventDefault();
    const { left, width } = element.getBoundingClientRect();
    const max = Math.max(320, window.innerWidth - left - 420);
    const next = event.key === "Home" ? 320 : event.key === "End" ? max
      : Math.min(Math.max(width + (event.key === "ArrowLeft" ? -20 : 20), 320), max);
    element.style.width = `${next}px`;
    localStorage.setItem(CHAT_LIST_WIDTH_KEY, String(Math.round(next)));
    event.currentTarget.setAttribute("aria-valuemax", String(Math.round(max)));
    event.currentTarget.setAttribute("aria-valuenow", String(Math.round(next)));
  };

  const stopResize = (event: PointerEvent<HTMLDivElement>) => {
    const resize = resizeRef.current;
    resizeRef.current = null;
    if (resize) localStorage.setItem(CHAT_LIST_WIDTH_KEY, String(Math.round(resize.element.getBoundingClientRect().width)));
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
  };

  return (
    <ProfileProvider>
      <TabProvider>
        <RealtimeProvider>
          <ContactsProvider>
            <ChatsProvider>
              <CurrentChatProvider canUseWhatsApp={connectionStatus === "connected"}>
                <NewChatProvider>
                  <NotificationChatRouter />
                  <HistorySyncProgress />
                  {connectionStatus !== "connected" && (
                    <p className="pointer-events-none fixed bottom-2 left-2 z-50 rounded bg-[#242626] px-2 py-1 text-xs text-white" role="status">
                      {connectionStatus === "client_outdated" ? "WhatsApp update required" : "WhatsApp offline"}
                    </p>
                  )}
                  <section className="flex h-full w-full overflow-hidden">
                    <div className="h-full w-[60px] shrink-0">
                      <TabIcons />
                    </div>
                    <div
                      className="relative h-full shrink-0"
                      ref={chatListRef}
                      style={{
                        width: "clamp(320px, 30.5vw, 560px)",
                        minWidth: 320,
                        maxWidth: "min(560px, calc(100vw - 480px))",
                      }}
                    >
                      <TabPanel />
                      <div
                        aria-orientation="vertical"
                        aria-label="Resize chat list"
                        aria-valuemin={320}
                        aria-valuemax={560}
                        aria-valuenow={320}
                        className="absolute -right-1 top-0 z-50 h-full w-2 cursor-col-resize bg-transparent"
                        onPointerCancel={stopResize}
                        onPointerDown={(event) => {
                          const element = chatListRef.current;
                          if (!element) return;
                          event.preventDefault();
                          event.currentTarget.setPointerCapture(event.pointerId);
                          const { left } = element.getBoundingClientRect();
                          resizeRef.current = {
                            element,
                            left,
                            max: Math.max(320, window.innerWidth - left - 420),
                          };
                          event.currentTarget.setAttribute(
                            "aria-valuemax",
                            String(Math.round(resizeRef.current.max))
                          );
                        }}
                        onPointerMove={(event) => {
                          const resize = resizeRef.current;
                          if (!resize) return;
                          const width = Math.min(Math.max(event.clientX - resize.left, 320), resize.max);
                          resize.element.style.width = `${width}px`;
                          event.currentTarget.setAttribute("aria-valuenow", String(Math.round(width)));
                        }}
                        onPointerUp={stopResize}
                        onFocus={(event) => {
                          const element = chatListRef.current;
                          if (!element) return;
                          const { left, width } = element.getBoundingClientRect();
                          event.currentTarget.setAttribute(
                            "aria-valuemax",
                            String(Math.round(Math.max(320, window.innerWidth - left - 420)))
                          );
                          event.currentTarget.setAttribute("aria-valuenow", String(Math.round(width)));
                        }}
                        onKeyDown={resizeWithKeyboard}
                        role="separator"
                        tabIndex={0}
                      />
                    </div>
                    <div className="min-w-0 flex-1">
                      <TabActivePanel />
                    </div>
                  </section>
                </NewChatProvider>
              </CurrentChatProvider>
            </ChatsProvider>
          </ContactsProvider>
        </RealtimeProvider>
      </TabProvider>
    </ProfileProvider>
  );
}

function HistorySyncProgress() {
  const { historySync } = useRealtime();
  if (!historySync.active) return null;
  return (
    <div className="pointer-events-none fixed left-0 right-0 top-0 z-[100]" role="status" aria-live="polite">
      <div
        aria-label={`${historySync.label}: ${historySync.progress}%`}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={historySync.progress}
        className="h-1 w-full bg-white/10"
        role="progressbar"
      >
        <div className="h-full bg-[#25D366] transition-[width] duration-300" style={{ width: `${historySync.progress}%` }} />
      </div>
      <div className="absolute right-3 top-2 rounded-md bg-[#202322]/95 px-2.5 py-1 text-xs text-white/80 shadow">
        {historySync.label} · {historySync.progress}%
      </div>
    </div>
  );
}
