"use client";

import dynamic from "next/dynamic";
import { invoke, isTauri } from "@tauri-apps/api/core";
import { getCurrentWindow } from "@tauri-apps/api/window";
import { memo, useContext, useEffect, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from "react";
import { ArchiveBoxIcon, BellIcon, ChatCircleTextIcon, ChatTextIcon, ChecksIcon, CircleDashedIcon, EyeIcon, GearSixIcon, UsersThreeIcon } from "@phosphor-icons/react";
import * as Switch from "@radix-ui/react-switch";
import CurrentChatProvider, { useCurrentChat } from "../context/current-chat-provider";
import { ChatsProvider, ContactsProvider, ProfileProvider, RealtimeProvider, TabContext, TabProvider, useChats, useProfile, useTab } from "../context/providers";
import { useAsyncAction } from "../utils";
import Chats from "./tab-panel/chats";
import { Profile } from "./ui";

const NewChatWindow = dynamic(() => import("./new-chat"), { ssr: false });
const MemoizedCurrentChat = memo(dynamic(() => import("./tab-active-panel/current-chat"), {
  ssr: false,
  loading: () => <div className="h-full w-full bg-rail" />,
}));
const EmptyChatPanel = () => (
  <section className="flex h-full w-full flex-col items-center justify-center gap-4 bg-rail px-6 text-center text-white">
    <svg aria-hidden="true" className="mb-3 w-40 text-secondary" viewBox="0 0 160 106" fill="none" stroke="currentColor" strokeWidth="3" strokeLinejoin="round"><rect x="22" y="8" width="116" height="80" rx="6" /><path d="M9 88h142l-6 8H15z" /><path className="text-accent" d="M61 65l3-10a19 19 0 1 1 7 8zM72 46l6 6 11-12" strokeLinecap="round" /></svg>
    <h1 className="text-[32px] font-light">WaTauri</h1><p className="text-sm text-secondary">Select a chat to start messaging</p>
  </section>
);
const TAB_ICONS = { chats: ChatTextIcon, status: CircleDashedIcon, channels: ChatCircleTextIcon, communities: UsersThreeIcon, settings: GearSixIcon, archived: ArchiveBoxIcon };
const [WIDTH_KEY, MIN_W, ENABLED_KEY, PREVIEWS_KEY] = ["chat-list-width", 320, "desktop-notifications-enabled", "desktop-notification-previews-enabled"] as const;
const maxWidth = (left: number) => Math.max(MIN_W, window.innerWidth - left - 420);

export type NotificationPreferences = { enabled: boolean; previews: boolean };

export async function getNotificationPreferences(): Promise<NotificationPreferences> {
  const enabled = localStorage.getItem(ENABLED_KEY), previews = localStorage.getItem(PREVIEWS_KEY);
  const prefs = { enabled: enabled !== "false", previews: previews !== "false" };
  return isTauri() ? invoke("notification_preferences", { legacy: enabled !== null || previews !== null ? prefs : undefined }) : prefs;
}

export async function setNotificationPreferences(preferences: NotificationPreferences) {
  if (isTauri()) return invoke("set_notification_preferences", { preferences });
  localStorage.setItem(ENABLED_KEY, String(preferences.enabled));
  localStorage.setItem(PREVIEWS_KEY, String(preferences.previews));
}

export function NotificationChatRouter() {
  const { loadCurrentChat } = useCurrentChat(), selectTab = useContext(TabContext)?.selectTab;
  useEffect(() => {
    if (!isTauri()) return;
    let disposed = false;
    const check = async () => {
      if (disposed) return;
      try { const chat = await invoke<{ chatId: string; unreadCount: number } | null>("take_notification_chat"); if (chat && !disposed) { selectTab?.("chats"); loadCurrentChat({ ...chat, page: 0 }); } }
      catch (error) { console.error("Could not open notification chat", error); }
    };
    const listener = getCurrentWindow().listen("notification-chat-ready", () => void check());
    void listener.then(check).catch((error) => console.error("Could not listen for notification clicks", error));
    void getNotificationPreferences().catch((error) => console.error("Could not load notification preferences", error));
    return () => { disposed = true; void listener.then((unlisten) => unlisten()).catch(() => {}); };
  }, [loadCurrentChat, selectTab]);
  return null;
}

function SettingSwitch({ label, ariaLabel = label, description, icon, checked, disabled, onCheckedChange }: { label: string; ariaLabel?: string; description: string; icon: ReactNode; checked: boolean; disabled?: boolean; onCheckedChange: (checked: boolean) => void }) {
  return (
    <div className="flex w-full items-center gap-2 rounded-xl px-2 py-3 transition-colors hover:bg-white/10">
      <span className="grid size-8 shrink-0 place-items-center rounded-full text-secondary">{icon}</span>
      <div className="min-w-0 flex-1"><p className="font-medium">{label}</p><p className="text-sm leading-5 text-secondary">{description}</p></div>
      <Switch.Root checked={checked} disabled={disabled} aria-label={ariaLabel} onCheckedChange={onCheckedChange} className={`relative h-6 w-11 shrink-0 rounded-full border shadow-inner outline-none transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-50 ${checked ? "border-accent bg-accent" : "border-white/30 bg-[#4a4d4c]"}`}>
        <Switch.Thumb className={`block size-5 rounded-full bg-white shadow-md transition-transform duration-200 will-change-transform ${checked ? "translate-x-[21px]" : "translate-x-[1px]"}`} />
      </Switch.Root>
    </div>
  );
}
function Settings() {
  const { profile: { readReceiptsEnabled }, setReadReceiptsEnabled, savingReceipts, receiptError } = useProfile();
  const [prefs, setPrefs] = useState<NotificationPreferences | null>(null), save = useAsyncAction("Could not save notification settings."), { setError } = save;
  useEffect(() => {
    let active = true;
    void getNotificationPreferences().then((cur) => { if (active) setPrefs(cur); }).catch(() => { if (active) setError("Could not load notification settings."); });
    return () => { active = false; };
  }, [setError]);
  const updatePref = (patch: Partial<NotificationPreferences>) => { if (prefs) { const next = { ...prefs, ...patch }; void save.run(async () => { await setNotificationPreferences(next); setPrefs(next); }); } };
  const sections = [
    { title: "Notifications", error: save.error, items: [
      { label: "Desktop notifications", description: "Get notified about new messages when WaTauri is unfocused or running in the tray.", icon: <BellIcon aria-hidden size={22} weight="bold" />, checked: prefs?.enabled ?? true, disabled: !prefs || save.busy, onCheckedChange: (enabled: boolean) => updatePref({ enabled }) },
      { label: "Message previews", description: "Show the chat name and a message excerpt in desktop notifications.", icon: <EyeIcon aria-hidden size={22} weight="bold" />, checked: prefs?.previews ?? true, disabled: !prefs || save.busy, onCheckedChange: (previews: boolean) => updatePref({ previews }) },
    ] },
    { title: "Privacy", error: receiptError, items: [{ label: "Read receipts", ariaLabel: "Send read receipts", description: "Let people know when you have read their messages.", icon: <ChecksIcon aria-hidden size={22} weight="bold" />, disabled: savingReceipts, checked: readReceiptsEnabled, onCheckedChange: setReadReceiptsEnabled }] },
  ];
  return (
    <section className="flex h-full w-full flex-col gap-5 overflow-y-auto px-3 py-4 text-white">
      <h1 className="px-2 text-xl font-semibold">Settings</h1>
      {sections.map(({ title, items, error }) => <div key={title}><p className="mb-2 px-3 text-sm font-medium text-accent">{title}</p>{items.map((item) => <SettingSwitch key={item.label} {...item} />)}{error && <p role="alert" className="px-3 text-sm text-red-300">{error}</p>}</div>)}
    </section>
  );
}
const RailButton = ({ selected = false, tab, onClick, children }: { selected?: boolean; tab: string; onClick: () => void; children: ReactNode }) => (
  <button type="button" onClick={onClick} aria-label={tab} aria-pressed={selected || undefined} className={`group relative flex cursor-pointer items-center justify-center rounded-full p-2 outline-none hover:bg-[#343535] ${selected ? "bg-[#343535]" : "bg-transparent"}`}>
    {children}<div className="pointer-events-none absolute left-full z-50 ml-3 hidden whitespace-nowrap rounded-full bg-white px-2 py-1 text-xs font-semibold capitalize text-black group-hover:block">{tab}</div>
  </button>
);
function TabIcon({ tab, selected }: { tab: keyof typeof TAB_ICONS; selected: boolean }) {
  const Icon = TAB_ICONS[tab] ?? GearSixIcon;
  return <Icon className={`size-6 ${selected ? "text-white" : "text-secondary"}`} weight={selected && tab !== "status" ? "fill" : "regular"} />;
}

function ShellLayout() {
  const { selectedTab, selectTab, topTabs } = useTab(), { profile: { avatarUrl } } = useProfile(), { chats: { complete } } = useChats();
  const { chatId } = useCurrentChat();
  const [newChatOpen, setNewChatOpen] = useState(false);
  const [chatPanelLoaded, setChatPanelLoaded] = useState(false);
  const chatListRef = useRef<HTMLDivElement>(null), newChatButtonRef = useRef<HTMLButtonElement>(null), resizeRef = useRef<{ element: HTMLDivElement; left: number; max: number } | null>(null);
  const showChats = selectedTab === "chats" || selectedTab === "archived";
  const unreadArchived = complete.filter((c) => c.archived && (c.unreadCount > 0 || c.unreadReminder)).length;

  useEffect(() => { if (chatId) setChatPanelLoaded(true); }, [chatId]);
  useEffect(() => setNewChatOpen(false), [selectedTab]);
  const applyWidth = (el: HTMLDivElement, raw: number, max: number, sep?: HTMLElement, persist = false) => {
    const next = Math.min(Math.max(raw, MIN_W), max);
    el.style.width = `${next}px`;
    if (persist) localStorage.setItem(WIDTH_KEY, String(Math.round(next)));
    if (sep) { sep.setAttribute("aria-valuemax", String(Math.round(max))); sep.setAttribute("aria-valuenow", String(Math.round(next))); }
  };
  const withRect = (fn: (el: HTMLDivElement, rect: DOMRect, max: number) => void) => {
    const el = chatListRef.current; if (!el) return;
    const rect = el.getBoundingClientRect(); fn(el, rect, maxWidth(rect.left));
  };
  useEffect(() => { const stored = Number(localStorage.getItem(WIDTH_KEY)); if (stored && Number.isFinite(stored)) withRect((el, _r, max) => applyWidth(el, stored, max)); }, []);
  const stopResize = (e: PointerEvent<HTMLDivElement>) => {
    const r = resizeRef.current; resizeRef.current = null;
    if (r) localStorage.setItem(WIDTH_KEY, String(Math.round(r.element.getBoundingClientRect().width)));
    if (e.currentTarget.hasPointerCapture(e.pointerId)) e.currentTarget.releasePointerCapture(e.pointerId);
  };

  return (
    <section className="flex h-full w-full overflow-hidden">
      <div className="flex h-full w-[60px] shrink-0 flex-col items-center justify-between border-r border-white/10 bg-rail">
        <div className="flex flex-col items-center gap-1.5 py-3">
          {topTabs.map((tab) => <RailButton key={tab} selected={selectedTab === tab} onClick={() => selectTab(tab)} tab={tab}><TabIcon tab={tab as keyof typeof TAB_ICONS} selected={selectedTab === tab} /></RailButton>)}
          <hr className="w-full border-t border-white/10 px-4" />
          <RailButton selected={selectedTab === "ai"} onClick={() => selectTab("ai")} tab="ai">
            <div className={`size-6 rounded-full bg-[conic-gradient(#4285ff,#a27aff,#e386fc,#39caff,#4285ff)] mask-radial-[closest-side] mask-radial-from-transparent mask-radial-from-60% mask-radial-to-black mask-radial-to-65% ${selectedTab === "ai" ? "opacity-100" : "opacity-85"}`} />
          </RailButton>
        </div>
        <div className="flex flex-col items-center gap-1.5 py-3">
          <RailButton selected={selectedTab === "archived"} onClick={() => selectTab("archived")} tab={unreadArchived ? `archived (${unreadArchived} unread)` : "archived"}>
            <TabIcon tab="archived" selected={selectedTab === "archived"} />
            {unreadArchived > 0 && <span className="absolute -right-1 -top-1 min-w-4 rounded-full bg-accent px-1 text-[10px] font-semibold leading-4 text-black">{unreadArchived > 99 ? "99+" : unreadArchived}</span>}
          </RailButton>
          <hr className="w-full border-t border-white/10 px-4" />
          <RailButton selected={selectedTab === "settings"} onClick={() => selectTab("settings")} tab="settings"><TabIcon tab="settings" selected={selectedTab === "settings"} /></RailButton>
          <RailButton selected={selectedTab === "profile"} tab="profile" onClick={() => selectTab("profile")}><Profile url={avatarUrl} /></RailButton>
        </div>
      </div>
      <div ref={chatListRef} className="relative h-full shrink-0" style={{ width: "clamp(320px, 30.5vw, 560px)", minWidth: MIN_W, maxWidth: "min(560px, calc(100vw - 480px))" }}>
        <section className="relative col-span-7 flex h-full w-full flex-col overflow-hidden border-r border-white/10 bg-panel">
          <div className="relative h-full w-full" inert={newChatOpen}>
            <div className={`absolute inset-0 ${showChats ? "visible" : "pointer-events-none invisible"}`}><Chats selectedTab={selectedTab} onNewChat={() => setNewChatOpen(true)} newChatButtonRef={newChatButtonRef} /></div>
            {!showChats && (selectedTab === "settings" ? <Settings /> : <div className="text-white">Coming soon...</div>)}
          </div>
          {newChatOpen && <NewChatWindow onClose={(restore = true) => { setNewChatOpen(false); if (restore) queueMicrotask(() => newChatButtonRef.current?.focus()); }} />}
        </section>
        <div role="separator" tabIndex={0} aria-orientation="vertical" aria-label="Resize chat list" aria-valuemin={MIN_W} aria-valuemax={560} aria-valuenow={MIN_W}
          className="absolute -right-1 top-0 z-50 h-full w-2 cursor-col-resize bg-transparent"
          onPointerDown={(e) => withRect((el, { left }, max) => { e.preventDefault(); e.currentTarget.setPointerCapture(e.pointerId); resizeRef.current = { element: el, left, max }; e.currentTarget.setAttribute("aria-valuemax", String(Math.round(max))); })}
          onPointerMove={(e) => { if (resizeRef.current) applyWidth(resizeRef.current.element, e.clientX - resizeRef.current.left, resizeRef.current.max, e.currentTarget); }}
          onPointerUp={stopResize} onPointerCancel={stopResize}
          onFocus={(e) => withRect((_el, { width }, max) => { e.currentTarget.setAttribute("aria-valuemax", String(Math.round(max))); e.currentTarget.setAttribute("aria-valuenow", String(Math.round(width))); })}
          onKeyDown={(e: KeyboardEvent<HTMLDivElement>) => {
            if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) return;
            withRect((el, { width }, max) => { e.preventDefault(); applyWidth(el, e.key === "Home" ? MIN_W : e.key === "End" ? max : width + (e.key === "ArrowLeft" ? -20 : 20), max, e.currentTarget, true); });
          }} />
      </div>
      <div className="relative min-w-0 flex-1">
        <section id="active-chat-panel" tabIndex={-1} className={`absolute inset-0 bg-rail outline-none ${showChats ? "visible" : "pointer-events-none invisible"}`}>{chatId || chatPanelLoaded ? <MemoizedCurrentChat /> : <EmptyChatPanel />}</section>
        {!showChats && <section className="absolute inset-0 flex flex-col items-center justify-center gap-4 bg-rail"><GearSixIcon className="size-16 text-secondary" /><p className="text-[28px] font-light capitalize text-white">{selectedTab}</p></section>}
      </div>
    </section>
  );
}

export default function AuthenticatedShell({ connectionStatus, onAuthChange, onRealtimeStateChange }: {
  connectionStatus: string;
  onAuthChange?: (auth: { status: string; qr: string; paired: boolean; error: string }) => void;
  onRealtimeStateChange?: (connected: boolean) => void;
}) {
  return (
    <ProfileProvider><TabProvider><RealtimeProvider onAuthChange={onAuthChange} onConnectionChange={onRealtimeStateChange}><ContactsProvider><ChatsProvider>
      <CurrentChatProvider canUseWhatsApp={connectionStatus === "connected"}>
        <NotificationChatRouter />
        {connectionStatus !== "connected" && (
          <p className="pointer-events-none fixed bottom-2 left-2 z-50 rounded bg-raised px-2 py-1 text-xs text-white" role="status">
            {connectionStatus === "client_outdated" ? "WhatsApp update required" : "WhatsApp offline"}
          </p>
        )}
        <ShellLayout />
      </CurrentChatProvider>
    </ChatsProvider></ContactsProvider></RealtimeProvider></TabProvider></ProfileProvider>
  );
}
