import { useCurrentChat } from "@/app/hooks/use-current-chat";
import { resolveContactDisplayName } from "@/app/utils";
import Profile from "../profile";
import {
  CaretDownIcon,
  InfoIcon,
  UsersThreeIcon,
  VideoCameraIcon,
} from "@phosphor-icons/react";
import TooltipWrapper from "../tooltip-wrapper";

export default function ContactHeader({ infoOpen, onToggleInfo }: {
  infoOpen: boolean;
  onToggleInfo: () => void;
}) {
  const { contact, group } = useCurrentChat();

  const renderContactStatus = () => {
    return (
      <p className="text-sm text-white/60">
        {contact?.typing ? "typing" : "online"}
      </p>
    );
  };

  const renderChatOptions = () => {
    return (
      <section className="flex justify-end items-center gap-2">
        <TooltipWrapper showTooltip={false}>
          <div className="flex justify-between items-center gap-1">
            <VideoCameraIcon className="text-white size-5" weight="bold" />
            <CaretDownIcon className="text-white size-5" weight="bold" />
          </div>
        </TooltipWrapper>
        <button
          aria-label={infoOpen ? `Close ${group ? "group" : "contact"} info` : `Open ${group ? "group" : "contact"} info`}
          aria-pressed={infoOpen}
          className={`flex cursor-pointer rounded-full p-2 transition-colors focus-visible:outline-2 focus-visible:outline-emerald-400 ${infoOpen ? "text-emerald-400" : "text-white hover:text-white/70"}`}
          onClick={onToggleInfo}
          type="button"
        >
          <InfoIcon className="size-5" weight="bold" />
        </button>
      </section>
    );
  };

  if (group) {
    const members = Object.entries(group.contacts).map(([jid, member]) =>
      resolveContactDisplayName({
        name: member?.name,
        pushName: member?.pushName,
        phoneNumber: member?.phone,
        jid,
      })
    ).join(", ");
    return (
      <div className="h-auto w-full flex gap-4 justify-between items-center bg-[#161717] py-3.5 px-4">
        <div className="flex min-w-0 items-center justify-start gap-4">
          <Profile size="11" url={group.avatar}>
            {!group.avatar ? <div className="h-full w-full flex justify-center items-center bg-white/50">
              <UsersThreeIcon className="size-6 text-white" weight="fill" />
            </div> : undefined}
          </Profile>
          <div className="min-w-0">
            <p className="truncate text-[17px] font-semibold text-white">{group.name}</p>
            {members && <p className="truncate text-sm text-white/60">{members}</p>}
          </div>
        </div>
        <div>{renderChatOptions()}</div>
      </div>
    );
  }
  return (
    <div className="w-full h-fit bg-[#161717] z-50">
      <div className="flex gap-4 h-full w-full justify-between items-center py-3.5 px-4">
        <div className="flex min-w-0 gap-4 justify-start items-center">
          <Profile size="11" url={contact?.contactAvatar} />
          <div className="flex min-w-0 flex-col">
            <p className="truncate text-[17px] font-semibold text-white">{contact?.displayName}</p>
            {renderContactStatus()}
          </div>
        </div>
        <div>{renderChatOptions()}</div>
      </div>
    </div>
  );
}
