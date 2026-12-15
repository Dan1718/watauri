import { useRef } from "react";
import { useCurrentChat } from "@/app/hooks/use-current-chat";
import { resolveContactDisplayName } from "@/app/utils";
import Profile from "../profile";
import {
  CaretDownIcon, DotsThreeVerticalIcon, ImagesIcon,
  InfoIcon, MagnifyingGlassIcon,
  UsersThreeIcon,
  VideoCameraIcon,
} from "@phosphor-icons/react";
import TooltipWrapper from "../tooltip-wrapper";

export default function ContactHeader({ infoOpen, onToggleInfo, onSelectMedia, onSearch, searching }: {
  onSearch?: () => void;
  searching?: boolean;
  onSelectMedia?: () => void;
  infoOpen: boolean;
  onToggleInfo: () => void;
}) {
  const menu = useRef<HTMLDivElement>(null);
  const { contact, group } = useCurrentChat();

  const renderChatOptions = () => {
    return (
      <section className="flex shrink-0 justify-end items-center gap-2">
        <TooltipWrapper tab="Video call" showTooltip={false}>
          <div className="flex justify-between items-center gap-1">
            <VideoCameraIcon className="text-white size-5" weight="bold" />
            <CaretDownIcon className="text-white size-5" weight="bold" />
          </div>
        </TooltipWrapper>
        {onSearch && <button type="button" aria-label="Search in chat" aria-expanded={searching}
          className="rounded-full p-2 text-white hover:bg-white/10 aria-expanded:text-accent" onClick={onSearch}>
          <MagnifyingGlassIcon className="size-5" weight="bold" />
        </button>}
        <button
          aria-label={infoOpen ? `Close ${group ? "group" : "contact"} info` : `Open ${group ? "group" : "contact"} info`}
          aria-pressed={infoOpen}
          className={`flex cursor-pointer rounded-full p-2 transition-colors focus-visible:outline-2 focus-visible:outline-emerald-400 ${infoOpen ? "text-emerald-400" : "text-white hover:text-white/70"}`}
          onClick={onToggleInfo}
          type="button"
        >
          <InfoIcon className="size-5" weight="bold" />
        </button>
        {onSelectMedia && <>
          <button type="button" aria-label="Chat options" aria-haspopup="menu"
            className="rounded-full p-2 text-white hover:bg-white/10"
            onClick={event => {
              const rect = event.currentTarget.getBoundingClientRect();
              const popup = menu.current!;
              popup.style.top = rect.bottom + 4 + "px";
              popup.style.right = window.innerWidth - rect.right + "px";
              popup.togglePopover();
              if (popup.matches(":popover-open")) popup.querySelector("button")?.focus();
            }}>
            <DotsThreeVerticalIcon size={22} weight="bold" />
          </button>
          <div ref={menu} popover="auto" role="menu" className="fixed inset-auto m-0 rounded-xl bg-[#292b2b] p-1.5 text-sm text-white shadow-xl">
            <button type="button" role="menuitem" className="flex w-44 items-center gap-3 rounded-lg px-3 py-2.5 hover:bg-white/10 focus-visible:bg-white/10"
              onClick={() => { menu.current?.hidePopover(); onSelectMedia(); }}>
              <ImagesIcon size={20} />Select media
            </button>
          </div>
        </>}
      </section>
    );
  };

  if (group) {
    const members = Object.entries(group.contacts).map(([jid, member]) =>
      member?.displayName ?? resolveContactDisplayName({ jid })
    ).join(", ");
    return (
      <div className="h-auto w-full flex gap-4 justify-between items-center bg-panel shrink-0 py-2.5 px-4">
        <div className="flex min-w-0 items-center justify-start gap-4">
          <Profile size="10" url={group.avatar}>
            {!group.avatar ? <div className="h-full w-full flex justify-center items-center bg-white/50">
              <UsersThreeIcon className="size-6 text-white" weight="fill" />
            </div> : undefined}
          </Profile>
          <div className="min-w-0">
            <p className="truncate text-base font-medium text-white">{group.name}</p>
            {members && <p className="truncate text-[13px] text-secondary">{members}</p>}
          </div>
        </div>
        <div>{renderChatOptions()}</div>
      </div>
    );
  }
  return (
    <div className="w-full shrink-0 h-fit bg-panel z-50">
      <div className="flex gap-4 h-full w-full justify-between items-center shrink-0 py-2.5 px-4">
        <div className="flex min-w-0 gap-4 justify-start items-center">
          <Profile size="10" url={contact?.contactAvatar} />
          <div className="flex min-w-0 flex-col">
            <p className="truncate text-base font-medium text-white">{contact?.displayName}</p>
            {contact?.typing && <p className="truncate text-[13px] text-accent">typing…</p>}
          </div>
        </div>
        <div>{renderChatOptions()}</div>
      </div>
    </div>
  );
}
