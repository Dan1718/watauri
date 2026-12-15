import dynamic from "next/dynamic";
import { useNewChat } from "../hooks/use-new-chat";
import TabPanelSwitcher from "./tab-panel/index";

const NewChatWindow = dynamic(() => import("./new-chat"), { ssr: false });

export default function TabPanel() {
  const { isNewChatWindowOpen } = useNewChat();

  return (
    <section className="col-span-7 h-full w-full relative bg-panel border-r-[1px] border-white/10 flex flex-col overflow-hidden">
      <div className="h-full" inert={isNewChatWindowOpen}><TabPanelSwitcher /></div>
      {isNewChatWindowOpen ? <NewChatWindow /> : null}
    </section>
  );
}
