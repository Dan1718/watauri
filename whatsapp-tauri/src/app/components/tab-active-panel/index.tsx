import { useTab } from "@/app/hooks/use-tab";
import { GearSixIcon } from "@phosphor-icons/react";
import { memo } from "react";
import CurrentChat from "./current-chat";

const MemoizedCurrentChat = memo(CurrentChat);

export default function TabActivePanel() {
  const { selectedTab } = useTab();
  const showChat = selectedTab === "chats" || selectedTab === "archived";

  return (
    <div className="relative h-full w-full">
      <section id="active-chat-panel" tabIndex={-1} className={`absolute inset-0 outline-none bg-rail ${showChat ? "visible" : "invisible pointer-events-none"}`}>
        <MemoizedCurrentChat />
      </section>
      {!showChat ? (
        <section className="absolute inset-0 flex flex-col items-center justify-center gap-4 bg-rail">
          <GearSixIcon className="size-16 text-secondary" />
          <p className="text-white text-[28px] font-light capitalize">{selectedTab}</p>
        </section>
      ) : null}
    </div>
  );
}
