import { useChats } from "../hooks/use-chats";
import Profile from "./profile";
import TooltipWrapper from "./tooltip-wrapper";
import { useTab } from "../hooks/use-tab";
import TabIcon from "./tab-icon";
import { useProfile } from "../hooks/use-profile";

export default function TabIcons() {
  const {
    profile: { avatarUrl },
  } = useProfile();
  const { chats: { complete } } = useChats();
  const unreadArchived = complete.filter(chat => chat.archived && (chat.unreadCount > 0 || chat.unreadReminder)).length;
  const { selectedTab, selectTab, topTabs } = useTab();

  return (
    <section className="flex flex-col justify-between items-center w-full h-full bg-rail border-r-[1px] border-white/10">
      <section className="flex flex-col justify-between items-center gap-1.5 py-3">
        {topTabs.map((tab: string, index: number) => (
          <TooltipWrapper
            key={index}
            selected={selectedTab === tab}
            onClick={() => selectTab(tab)}
            tab={tab}
          >
            <TabIcon tab={tab} />
          </TooltipWrapper>
        ))}
        <hr className="px-4 w-full border-t border-white/10" />
        <TooltipWrapper
          selected={selectedTab === "ai"}
          onClick={() => selectTab("ai")}
          tab="ai"
        >
          <div
            className={`size-6 ${
              selectedTab === "ai" ? "opacity-100" : "opacity-85"
            } bg-[conic-gradient(#4285ff,#a27aff,#e386fc,#39caff,#4285ff)] mask-radial-[closest-side] mask-radial-from-transparent mask-radial-from-60% mask-radial-to-black mask-radial-to-65% rounded-full`}
          ></div>
        </TooltipWrapper>
      </section>
      <section className="flex flex-col justify-between items-center gap-1.5 py-3">
        <TooltipWrapper
          selected={selectedTab === "archived"}
          onClick={() => selectTab("archived")}
          tab={unreadArchived ? `archived (${unreadArchived} unread)` : "archived"}
        >
          <TabIcon tab="archived" />
          {unreadArchived > 0 && (
            <span className="absolute -right-1 -top-1 min-w-4 rounded-full bg-accent px-1 text-[10px] font-semibold leading-4 text-black">
              {unreadArchived > 99 ? "99+" : unreadArchived}
            </span>
          )}
        </TooltipWrapper>
        <hr className="px-4 w-full border-t border-white/10" />
        <TooltipWrapper
          selected={selectedTab === "settings"}
          onClick={() => selectTab("settings")}
          tab="settings"
        >
          <TabIcon tab="settings" />
        </TooltipWrapper>
        <TooltipWrapper selected={selectedTab === "profile"} tab="profile" onClick={() => selectTab("profile")}>
          <Profile url={avatarUrl} />
        </TooltipWrapper>
      </section>
    </section>
  );
}
