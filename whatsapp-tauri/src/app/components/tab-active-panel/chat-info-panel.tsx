import { useCallback, useContext, useEffect, useMemo, useRef, useState, type MutableRefObject } from "react";
import dayjs from "dayjs";
import {
  ArchiveBoxIcon, ArrowLeftIcon, ArrowUUpLeftIcon, BellIcon, BellSlashIcon, CaretDownIcon, CaretRightIcon, CaretUpIcon, CheckIcon, ClockIcon, DotsThreeIcon,
  FileAudioIcon, FileTextIcon, FilmStripIcon, ImageIcon, LinkIcon, MagnifyingGlassIcon, ProhibitIcon, PushPinIcon, PushPinSlashIcon, SignOutIcon, TrashIcon, UserPlusIcon, XIcon,
} from "@phosphor-icons/react";
import type { Pin } from "@/app/backend";
import { CurrentChatContactsGroup } from "@/app/context/current-chat-provider";
import { Chat, Contact, ContactsContext, Message, useChats } from "@/app/context/providers";
import { getDisplayNameFromJid, isImeEvent, isPlainKey, normalizeJid, resolveContactDisplayName, resolveMessageIdentity, toMs, useAsyncAction } from "@/app/utils";
import { Profile } from "../ui";
import { PinText, useActions } from "./message-actions";

const DURATIONS = ["Off", "1 day", "7 days", "3 months"];
const MEDIA_FILTERS = [["image", "Images"], ["video", "Videos"], ["audio", "Audio"], ["link", "Links"], ["file", "Files"]] as const;
const MEDIA_ICONS = { image: ImageIcon, video: FilmStripIcon, audio: FileAudioIcon, document: FileTextIcon } as const;
const GREEN_BTN = "rounded text-sm font-medium text-emerald-400 hover:bg-transparent focus-visible:outline-2 focus-visible:outline-emerald-400";
const NAV_BTN = "flex min-w-0 flex-col items-center gap-1 rounded-lg py-2 text-[11px] hover:bg-white/8 focus-visible:outline-2 focus-visible:outline-emerald-400";

const GroupRow = ({ chat }: { chat: Chat }) => (
  <div className="flex items-center gap-3 px-1 py-2.5"><Profile size="11" url={chat.groupAvatar} isGroup /><span className="min-w-0 flex-1 truncate text-sm text-white/85">{chat.groupName ?? getDisplayNameFromJid(chat.id)}</span></div>
);

const formatPinExpiry = (expires: number) => {
  if (!Number.isFinite(expires) || expires <= 0) return "";
  const d = dayjs(expires);
  return d.isValid() ? `Expires ${d.format(d.year() === dayjs().year() ? "MMM D" : "MMM D, YYYY")}` : "";
};

export default function ChatInfoPanel({ chatId, contact, group, messages, userId, onNavigate, onClose, escapeRef }: {
  chatId: string; contact: Contact | null; group: CurrentChatContactsGroup | null; messages: Message[]; userId: string;
  onNavigate?: () => void; onClose?: () => void; escapeRef?: MutableRefObject<(() => boolean) | null>;
}) {
  const { chats: { complete }, setChatArchived, setChatMuted, setChatPinned } = useChats();
  const actions = useActions(), getContact = useContext(ContactsContext)?.getContact ?? (() => undefined);
  const pins = actions?.pins ?? [];
  const chat = complete.find((c) => c.id === chatId), muted = Boolean(chat?.muted), pinned = Boolean(chat?.pinned), archived = Boolean(chat?.archived);
  const muteAction = useAsyncAction("Could not update chat mute."), pinAction = useAsyncAction("Could not update chat pin.", true), archiveAction = useAsyncAction("Could not sync archive. Check your WhatsApp connection.");
  const [showAll, setShowAll] = useState(false), [mediaFilter, setMediaFilter] = useState<(typeof MEDIA_FILTERS)[number][0]>("image");
  const [duration, setDuration] = useState("Off"), [durationOpen, setDurationOpen] = useState(false), [overflowOpen, setOverflowOpen] = useState(false);
  const [notes, setNotes] = useState(""), [memberSearch, setMemberSearch] = useState(""), [showAllMembers, setShowAllMembers] = useState(false);
  const [commonGroupsOpen, setCommonGroupsOpen] = useState(false), [commonGroupSearch, setCommonGroupSearch] = useState("");
  const asideRef = useRef<HTMLElement>(null), durationBtnRef = useRef<HTMLButtonElement>(null), moreBtnRef = useRef<HTMLButtonElement>(null), showMoreGroupsRef = useRef<HTMLButtonElement>(null);
  useEffect(() => { setNotes(localStorage.getItem(`chat-notes:${chatId}`) ?? ""); }, [chatId]);

  const dismissInfoLayer = useCallback(() => {
    if (document.querySelector('dialog[open], [popover]:popover-open')) return false;
    if (durationOpen) { setDurationOpen(false); durationBtnRef.current?.focus(); return true; }
    if (overflowOpen) { setOverflowOpen(false); moreBtnRef.current?.focus(); return true; }
    if (commonGroupsOpen) { setCommonGroupsOpen(false); (showMoreGroupsRef.current ?? asideRef.current)?.focus(); return true; }
    if (onClose) { onClose(); return true; }
    return false;
  }, [commonGroupsOpen, durationOpen, onClose, overflowOpen]);
  useEffect(() => {
    if (!escapeRef) return;
    escapeRef.current = dismissInfoLayer;
    return () => { if (escapeRef.current === dismissInfoLayer) escapeRef.current = null; };
  }, [dismissInfoLayer, escapeRef]);

  const commonGroups = useMemo(() => {
    const directId = chat && !chat.group && typeof chat.contactId === "string" ? chat.contactId : null;
    return directId ? complete.filter((c) => c.group && Array.isArray(c.contactId) && c.contactId.includes(directId)).sort((a, b) => toMs(b.messages.at(-1)?.timestamp) - toMs(a.messages.at(-1)?.timestamp)) : [];
  }, [chat, complete]);
  const members = useMemo(() => (group ? Object.entries(group.contacts) : []).map(([id, member]) => ({
    contact: member, id, isSelf: id === userId || member?.id === userId, role: member?.rank === 2 ? "Superadmin" : member?.rank === 1 ? "Admin" : undefined, name: member?.displayName ?? resolveContactDisplayName({ jid: id }),
  })).sort((a, b) => Number(Boolean(b.contact?.isSaved)) - Number(Boolean(a.contact?.isSaved)) || Number(b.isSelf) - Number(a.isSelf) || a.name.localeCompare(b.name)), [group, userId]);

  const participants = useMemo(() => Object.values(group?.contacts ?? {}).filter((c): c is Contact => Boolean(c)), [group]);
  const pinSender = (pin: Pin) => {
    const own = pin.isFromMe || (Boolean(userId) && normalizeJid(pin.senderId) === normalizeJid(userId)) || messages.find((m) => m.id === pin.id)?.isSentFromUser;
    if (own) return "You";
    return resolveMessageIdentity(pin.senderId, participants, getContact)?.name || (!group ? contact?.displayName : undefined) || "Unknown sender";
  };

  const query = memberSearch.trim().toLowerCase();
  const matchingMembers = members.filter(({ contact: m, id, isSelf, name, role }) => [name, id, m?.phone, m?.statusMessage, role, isSelf ? "You" : ""].some((v) => v?.toLowerCase().includes(query)));
  const visibleMembers = showAllMembers ? matchingMembers : matchingMembers.slice(0, 5);
  const media = messages.filter((m) => m.mediaType || /https?:\/\/\S+/i.test(m.message));
  const mediaCategory = (m: Message) => !m.mediaType && /https?:\/\/\S+/i.test(m.message) ? "link" : ["image", "video", "audio", "link"].includes(m.mediaType ?? "") ? m.mediaType : "file";
  const visibleMedia = showAll ? media.filter((m) => mediaCategory(m) === mediaFilter) : media.slice(0, 4);
  const visibleCommonGroups = commonGroups.filter((c) => (c.groupName ?? getDisplayNameFromJid(c.id)).toLowerCase().includes(commonGroupSearch.toLowerCase()));
  const headerToggles = [
    { id: "mute", active: muted, busy: muteAction.busy, label: muted ? "Unmute chat" : "Mute chat", Icon: muted ? BellSlashIcon : BellIcon, run: () => muteAction.run(() => setChatMuted(chatId, !muted)) },
    { id: "pin", active: pinned, busy: pinAction.busy, label: pinned ? "Unpin chat" : "Pin chat", Icon: pinned ? PushPinSlashIcon : PushPinIcon, run: () => pinAction.run(() => setChatPinned(chatId, !pinned)) },
  ];
  const closeLabel = group ? "Close group info" : "Close contact info";
  const actionErrors = [pinAction.error, archiveAction.error, muteAction.error].filter(Boolean);

  return (
    <aside ref={asideRef} tabIndex={-1} aria-label={group ? "Group info" : "Contact info"}
      onKeyDown={(e) => { if (e.key === "Escape" && !e.defaultPrevented && !isImeEvent(e.nativeEvent) && isPlainKey(e.nativeEvent) && dismissInfoLayer()) { e.preventDefault(); e.stopPropagation(); } }}
      className="relative flex h-full w-[min(366px,40%)] min-w-72 shrink-0 flex-col overflow-hidden border-l border-white/10 bg-panel text-white outline-none @max-[700px]:absolute @max-[700px]:inset-0 @max-[700px]:w-full [&_button]:cursor-pointer">
      <header className="flex shrink-0 items-center justify-between gap-2 px-4 pb-1 pt-3">
        <div className="flex items-center gap-1">
          {headerToggles.map(({ id, active, busy, label, Icon, run }) => (
            <button key={id} type="button" aria-label={label} title={label} aria-pressed={active} disabled={!chat || busy} onClick={() => void run()}
              className={`flex size-8 items-center justify-center rounded-full transition-colors focus-visible:outline-2 focus-visible:outline-emerald-400 disabled:cursor-not-allowed disabled:opacity-40 ${active ? "bg-emerald-400/15 text-emerald-400 enabled:hover:bg-emerald-400/25" : "text-white/75 enabled:hover:bg-white/10 enabled:hover:text-white"}`}>
              <Icon aria-hidden size={20} />
            </button>
          ))}
        </div>
        <div className="flex items-center gap-2">
          {group && <button type="button" className={`${GREEN_BTN} h-8 px-2`}>Edit</button>}
          {onClose && (
            <button type="button" aria-label={closeLabel} title={closeLabel} aria-keyshortcuts="Escape" onClick={onClose}
              className="flex size-8 items-center justify-center rounded-full text-white/75 transition-colors hover:bg-white/10 hover:text-white focus-visible:outline-2 focus-visible:outline-emerald-400">
              <XIcon aria-hidden size={18} weight="bold" />
            </button>
          )}
        </div>
      </header>
      {actionErrors.length > 0 && (
        <div className="shrink-0 space-y-1 px-5 py-1 text-center">
          {actionErrors.map((err) => <p key={err} role="alert" className="text-sm text-red-300">{err}</p>)}
        </div>
      )}
      <div className="min-h-0 flex-1 overflow-y-auto px-5 pb-8">
        <section className="flex flex-col items-center pb-3 pt-2 text-center">
          <div className="mb-3 rounded-full ring-1 ring-white/10"><Profile size="24" url={group?.avatar || contact?.contactAvatar} isGroup={Boolean(group)} /></div>
          <h3 className="max-w-full truncate text-xl font-semibold">{group?.name ?? contact?.displayName}</h3>
          {group ? <button type="button" className={`${GREEN_BTN} mt-1 px-1 font-normal`}>Add a description</button> : <p className="mt-1 text-sm text-white/50">{contact?.statusMessage || "Online"}</p>}
        </section>
        {pins.length > 0 && (
          <section aria-label="Pinned messages" className="py-3">
            <div className="mb-3 flex items-center justify-between py-1"><h3 className="text-sm font-medium text-white/70">Pinned messages</h3><span className="text-xs text-white/45">{pins.length}</span></div>
            <div className="divide-y divide-white/8 overflow-hidden rounded-xl border border-white/10 bg-white/3">
              {pins.map((pin) => {
                const sender = pinSender(pin), expiry = formatPinExpiry(pin.expires);
                return (
                  <div key={pin.id} className="flex items-start gap-1 p-1.5 transition-colors hover:bg-white/6">
                    <button type="button" onClick={() => { actions?.jump(pin.id); onNavigate?.(); }} className="flex min-w-0 flex-1 items-start gap-2.5 rounded-lg px-2 py-1.5 text-left focus-visible:outline-2 focus-visible:outline-emerald-400">
                      <PushPinIcon aria-hidden size={16} weight="fill" className="mt-0.5 shrink-0 text-[#a8adb0]" />
                      <span className="min-w-0 flex-1">
                        <span className="flex items-center justify-between gap-2 text-xs">
                          <span className="truncate font-medium text-emerald-400">{sender}</span>
                          {expiry && <time dateTime={new Date(pin.expires).toISOString()} className="shrink-0 text-[11px] text-white/45">{expiry}</time>}
                        </span>
                        <span className="mt-0.5 line-clamp-2 block text-sm text-white/85 [overflow-wrap:anywhere]"><PinText pin={pin} participants={participants} getContact={getContact} completeChats={complete} /></span>
                      </span>
                    </button>
                    {actions?.canSend && (
                      <button type="button" aria-label={`Unpin message from ${sender}`} title="Unpin" onClick={() => void actions.pin(pin.id, 0)}
                        className="mt-1 flex size-7 shrink-0 items-center justify-center rounded-full text-white/50 hover:bg-white/10 hover:text-white focus-visible:outline-2 focus-visible:outline-emerald-400">
                        <PushPinSlashIcon aria-hidden size={16} />
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          </section>
        )}
        {group && (
          <section className="py-3">
            <div className={`mb-3 flex items-center justify-between py-1 ${showAllMembers ? "sticky top-0 z-20 bg-panel" : ""}`}><h3 className="text-sm font-medium text-white/70">Members</h3>{showAllMembers && <button type="button" className={`${GREEN_BTN} w-20 leading-5`} onClick={() => setShowAllMembers(false)}>Show less</button>}</div>
            <div className="overflow-hidden rounded-xl border border-white/10 bg-white/3">
              <div className="flex items-center gap-2 px-3 py-2.5 text-white/50 focus-within:text-emerald-400">
                <MagnifyingGlassIcon aria-hidden size={22} />
                <input type="search" aria-label="Search group members" value={memberSearch} onChange={(e) => setMemberSearch(e.target.value)} placeholder={`Search ${members.length} group members`} className="min-w-0 flex-1 bg-transparent text-sm text-white outline-none placeholder:text-white/40 [&::-webkit-search-cancel-button]:hidden" />
                {memberSearch && <button type="button" aria-label="Clear search" className="flex rounded-full p-1 text-white/80" onClick={() => setMemberSearch("")}><XIcon className="size-4" weight="bold" /></button>}
              </div>
              <div className="px-2"><button type="button" className="flex w-full items-center gap-3 rounded-lg px-2 py-2 text-left text-sm font-medium text-emerald-400 transition-colors hover:bg-white/10 focus-visible:outline-2 focus-visible:outline-emerald-400"><span className="grid size-8 place-items-center rounded-full bg-emerald-400/15"><UserPlusIcon aria-hidden size={22} /></span>Add members</button></div>
              <div className="px-2 pb-2">
                {visibleMembers.map(({ contact: member, id, isSelf, name, role }) => (
                  <div key={id} className="flex min-w-0 items-center gap-3 rounded-lg px-2 py-2 transition-colors hover:bg-white/10">
                    <Profile size="8" url={member?.contactAvatar} />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2"><span className="truncate text-sm text-white/90">{name}</span>{isSelf && <span className="rounded-full bg-emerald-400/12 px-2 py-0.5 text-[10px] font-medium text-emerald-400">You</span>}{role && <span className="shrink-0 rounded-full bg-white/10 px-2 py-0.5 text-[10px] font-medium text-white/65">{role}</span>}</div>
                      {member?.statusMessage && <p className="mt-0.5 truncate text-xs text-white/45">{member.statusMessage}</p>}
                    </div>
                  </div>
                ))}
                {!visibleMembers.length && <p className="py-5 text-center text-sm text-white/35">{memberSearch ? "No members found" : "No member data available"}</p>}
                {matchingMembers.length > 5 && !showAllMembers && <button type="button" className={`${GREEN_BTN} flex w-full items-center justify-center gap-1 rounded-lg py-2.5`} onClick={() => setShowAllMembers(true)}>Show all <CaretDownIcon aria-hidden size={22} /></button>}
              </div>
            </div>
          </section>
        )}
        {media.length > 0 && (
          <section className="py-3">
            <div className={`mb-3 flex items-center justify-between py-1 ${showAll ? "sticky top-0 z-20 bg-panel" : ""}`}><h3 className="text-sm font-medium text-white/70">Media</h3><button type="button" className={`${GREEN_BTN} w-20 leading-5`} onClick={() => { if (!showAll) setMediaFilter("image"); setShowAll(!showAll); }}>{showAll ? "Show less" : "Show all"}</button></div>
            <div className={showAll ? "rounded-xl bg-white/5 p-2" : ""}>
              {showAll && (
                <div aria-label="Filter media" className="relative mb-2 grid grid-cols-5 rounded-xl bg-black/60 p-1">
                  <span aria-hidden="true" className="absolute bottom-1 left-1 top-1 w-[calc((100%-0.5rem)/5)] rounded-lg bg-white/15 transition-transform duration-200 ease-out motion-reduce:transition-none" style={{ transform: `translateX(${MEDIA_FILTERS.findIndex(([v]) => v === mediaFilter) * 100}%)` }} />
                  {MEDIA_FILTERS.map(([value, label]) => <button key={value} type="button" aria-pressed={mediaFilter === value} onClick={() => setMediaFilter(value)} className={`relative z-10 rounded-lg px-1 py-1.5 text-xs transition-colors hover:bg-transparent ${mediaFilter === value ? "text-white" : "text-white/60 hover:text-white"}`}>{label}</button>)}
                </div>
              )}
              {visibleMedia.length > 0 ? <div className="grid grid-cols-2 gap-2">{visibleMedia.map((m) => { const type = m.mediaType || "link", MediaIcon = MEDIA_ICONS[type as keyof typeof MEDIA_ICONS] ?? LinkIcon; return <div key={m.id} className="flex aspect-[4/3] min-w-0 flex-col items-center justify-center gap-2 rounded-xl border border-white/8 bg-[#1d1e1e] p-3 text-center text-white/55"><MediaIcon aria-hidden size={22} /><span className="max-w-full truncate text-xs capitalize">{type}</span></div>; })}</div>
                : <p className="py-6 text-center text-sm text-white/35">Nothing here</p>}
            </div>
          </section>
        )}
        <section className="py-3">
          <label className="mb-2 block text-sm font-medium text-white/70">Disappearing messages</label>
          <div className="relative">
            <button ref={durationBtnRef} type="button" aria-expanded={durationOpen} onClick={() => setDurationOpen((v) => !v)} className={`flex w-full items-center justify-between rounded-xl border border-white/10 bg-[#1d1e1e] px-4 py-3 text-left text-sm focus-visible:outline-2 focus-visible:outline-emerald-400 ${durationOpen ? "rounded-b-none border-b-0" : ""}`}>{duration}{durationOpen ? <CaretUpIcon aria-hidden size={22} /> : <CaretDownIcon aria-hidden size={22} />}</button>
            {durationOpen && <div role="menu" className="absolute inset-x-0 top-full z-30 overflow-hidden rounded-b-xl border border-t-0 border-white/10 bg-[#1d1e1e] py-1 shadow-2xl">{DURATIONS.map((option) => <button key={option} type="button" role="menuitemradio" aria-checked={duration === option} onClick={() => { setDuration(option); setDurationOpen(false); }} className="flex w-full items-center justify-between px-4 py-2.5 text-left text-sm text-white/80 hover:bg-white/8 focus:bg-white/8 focus:outline-none">{option}{duration === option && <CheckIcon aria-hidden size={22} />}</button>)}</div>}
          </div>
        </section>
        <section className="pb-6 pt-3"><textarea aria-label="Notes" id={`notes-${chatId}`} placeholder="Notes" value={notes} onChange={(e) => { setNotes(e.target.value); localStorage.setItem(`chat-notes:${chatId}`, e.target.value); }} style={{ fieldSizing: "content" }} className="min-h-32 w-full resize-none overflow-hidden rounded-xl border border-white/10 bg-white/5 p-4 text-sm leading-6 caret-emerald-400 outline-none placeholder:text-white/30 focus:border-emerald-400/70" /></section>
        {!group && commonGroups.length > 0 && (
          <section className="pb-3">
            <h3 className="mb-2 text-sm font-medium text-white/70">{commonGroups.length} {commonGroups.length === 1 ? "group" : "groups"} in common</h3>
            <div>{commonGroups.slice(0, 5).map((c) => <GroupRow chat={c} key={c.id} />)}</div>
            {commonGroups.length > 5 && <button ref={showMoreGroupsRef} type="button" onClick={() => setCommonGroupsOpen(true)} className="flex w-full items-center justify-between rounded-lg px-1 py-2 text-sm text-white/70 hover:bg-white/5 hover:text-white focus-visible:outline-2 focus-visible:outline-emerald-400"><span>Show more</span><CaretRightIcon aria-hidden size={22} /></button>}
          </section>
        )}
      </div>
      <nav aria-label="Chat actions" className="relative grid shrink-0 grid-cols-4 bg-panel px-2 py-2">
        <button type="button" aria-pressed={archived} disabled={archiveAction.busy} onClick={() => void archiveAction.run(() => setChatArchived(chatId, !archived))} className={`${NAV_BTN} ${archived ? "text-emerald-400" : "text-white/60 hover:text-white"}`}>{archived ? <ArrowUUpLeftIcon aria-hidden size={22} /> : <ArchiveBoxIcon aria-hidden size={22} />}<span className="truncate">{archived ? "Unarchive" : "Archive"}</span></button>
        {[{ Icon: ClockIcon, label: "Remind me" }, { Icon: MagnifyingGlassIcon, label: "Search" }].map(({ Icon, label }) => <button key={label} type="button" className={`${NAV_BTN} text-white/60 hover:text-white`}><Icon aria-hidden size={22} /><span className="truncate">{label}</span></button>)}
        <button ref={moreBtnRef} type="button" aria-expanded={overflowOpen} aria-label="More chat actions" onClick={() => setOverflowOpen((v) => !v)} className={`${NAV_BTN} text-white/60 hover:text-white`}><DotsThreeIcon aria-hidden size={22} /><span>More</span></button>
        {overflowOpen && <div role="menu" className="absolute bottom-[68px] right-3 w-48 overflow-hidden rounded-xl border border-white/10 bg-[#1d1e1e] py-1 shadow-2xl">{(group ? [{ Icon: SignOutIcon, label: "Exit group" }, { Icon: TrashIcon, label: "Delete group" }] : [{ Icon: ProhibitIcon, label: "Block contact" }, { Icon: TrashIcon, label: "Delete chat" }]).map(({ Icon, label }) => <button key={label} type="button" role="menuitem" className="flex w-full items-center gap-3 px-4 py-3 text-left text-sm text-[#ff8a8a]"><Icon aria-hidden size={22} />{label}</button>)}</div>}
      </nav>
      <section aria-hidden={!commonGroupsOpen} aria-label="Groups in common" inert={!commonGroupsOpen} className={`absolute inset-0 z-40 flex flex-col bg-panel transition-transform duration-300 ease-out motion-reduce:transition-none ${commonGroupsOpen ? "translate-x-0" : "pointer-events-none translate-x-full"}`}>
        <header className="flex shrink-0 items-center gap-3 border-b border-white/10 px-4 py-4"><button type="button" aria-label="Back to contact info" onClick={() => setCommonGroupsOpen(false)} className="flex size-9 items-center justify-center rounded-full text-white/75 hover:bg-white/10 hover:text-white focus-visible:outline-2 focus-visible:outline-emerald-400"><ArrowLeftIcon aria-hidden size={22} /></button><h2 className="text-base font-semibold">Groups in common</h2></header>
        <div className="shrink-0 px-4 pb-3 pt-4"><label className="flex items-center gap-2 rounded-full bg-white/10 px-4 py-2.5 text-white/50 focus-within:ring-1 focus-within:ring-emerald-400/70"><MagnifyingGlassIcon aria-hidden size={22} /><input type="search" aria-label="Search groups in common" value={commonGroupSearch} onChange={(e) => setCommonGroupSearch(e.target.value)} placeholder="Search groups" className="min-w-0 flex-1 bg-transparent text-sm text-white outline-none placeholder:text-white/40" /></label></div>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 pb-6">{visibleCommonGroups.map((c) => <GroupRow chat={c} key={c.id} />)}{!visibleCommonGroups.length && <p className="py-10 text-center text-sm text-white/40">No groups found</p>}</div>
      </section>
    </aside>
  );
}
