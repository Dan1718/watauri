import { useEffect, useRef, useState } from "react";
import { ArrowLeftIcon, MagnifyingGlassIcon, UserPlusIcon, UsersIcon, UsersThreeIcon, XIcon } from "@phosphor-icons/react";
import { useCurrentChat } from "@/app/context/current-chat-provider";
import { type Contact, useChats, useContacts } from "@/app/context/providers";
import { findDirectChat } from "@/app/utils";
import { Profile } from "../ui";

const PAGE = 50;
const SHORTCUTS = [{ label: "New group", Icon: UsersIcon }, { label: "New contact", Icon: UserPlusIcon }, { label: "New community", Icon: UsersThreeIcon }];

export default function NewChatWindow({ onClose }: { onClose: () => void }) {
  const inputRef = useRef<HTMLInputElement>(null), [visibleCount, setVisibleCount] = useState(PAGE);
  const { dictionary, filterContacts, search, isLoading, error } = useContacts(), { chats: { complete } } = useChats(), { loadCurrentChat } = useCurrentChat();

  useEffect(() => { inputRef.current?.focus(); }, []);
  useEffect(() => () => filterContacts(""), [filterContacts]);

  const openContact = (contact: Contact) => {
    const chat = findDirectChat(complete, contact.id, contact);
    loadCurrentChat({ chatId: chat?.id ?? contact.phoneJid ?? contact.id, unreadCount: chat?.unreadCount ?? 0, page: 0, contact, group: null });
    onClose(); document.getElementById("active-chat-panel")?.focus();
  };

  const contactCount = dictionary.reduce((sum, [, list]) => sum + list.length, 0);
  let remaining = visibleCount;
  const visibleDictionary = dictionary.flatMap(([letter, list]) => { const slice = list.slice(0, remaining); remaining -= slice.length; return slice.length ? [[letter, slice] as const] : []; });

  return (
    <section role="dialog" aria-label="New chat" className="absolute inset-0 z-10 flex flex-col bg-panel"
      onKeyDown={(e) => { if (e.key === "Escape" && !e.nativeEvent.isComposing) { e.preventDefault(); if (search) { filterContacts(""); inputRef.current?.focus(); } else onClose(); } }}>
      <header className="flex h-[60px] shrink-0 items-center gap-3 px-3">
        <button aria-label="Back to chats" className="rounded-full p-2 text-white" onClick={onClose} type="button"><ArrowLeftIcon className="size-6" /></button>
        <h2 className="text-lg font-medium text-white">New chat</h2>
      </header>
      <div className="relative mx-4 mb-2">
        <MagnifyingGlassIcon aria-hidden className="pointer-events-none absolute left-4 top-2.5 size-5 text-secondary" />
        <input ref={inputRef} value={search} placeholder="Search name or number" aria-label="Search contacts by name or number"
          className="h-10 w-full rounded-full border-2 border-transparent bg-selected pl-12 pr-9 text-[15px] text-white caret-accent outline-none placeholder:text-secondary focus:border-accent focus:bg-panel"
          onChange={(e) => { setVisibleCount(PAGE); filterContacts(e.target.value); }}
          onKeyDown={(e) => { if (e.key === "Enter" && !e.nativeEvent.isComposing && search.trim() && visibleDictionary.length) openContact(visibleDictionary[0][1][0]); }} />
        {search && <button aria-label="Clear contact search" type="button" className="absolute right-2 top-2 rounded-full p-1 text-secondary" onClick={() => { filterContacts(""); inputRef.current?.focus(); }}><XIcon className="size-4" weight="bold" /></button>}
      </div>
      <div key={search} className="min-h-0 flex-1 overflow-y-auto px-2 pb-4"
        onScroll={(e) => { const { clientHeight, scrollHeight, scrollTop } = e.currentTarget; if (scrollTop + clientHeight >= scrollHeight - 200) setVisibleCount((c) => Math.min(c + PAGE, contactCount)); }}>
        {!search && SHORTCUTS.map(({ label, Icon }) => (
          <button key={label} type="button" disabled className="flex h-16 w-full items-center gap-3 rounded-xl px-3 text-white">
            <span className="mx-1 grid size-10 place-items-center rounded-full bg-accent text-panel"><Icon className="size-6" weight="fill" /></span>{label}
          </button>
        ))}
        {contactCount === 0 && <p role="status" className="px-3 py-8 text-center text-sm text-secondary">{error ? "Couldn’t load contacts" : isLoading ? "Loading contacts…" : search ? "No contacts found" : "No contacts yet"}</p>}
        {visibleDictionary.map(([letter, list]) => (
          <section key={letter}>
            <h3 className="px-4 pb-2 pt-5 text-sm font-medium text-accent">{letter}</h3>
            {list.map((contact) => (
              <button key={contact.id} type="button" onClick={() => openContact(contact)} className="flex h-[72px] w-full items-center gap-3 rounded-xl px-3 text-left hover:bg-white/5">
                <Profile size="12" url={contact.contactAvatar} />
                <span className="min-w-0 flex-1"><span className="block truncate text-white">{contact.displayName}</span>{contact.statusMessage && <span className="block truncate text-sm text-secondary">{contact.statusMessage}</span>}</span>
              </button>
            ))}
          </section>
        ))}
      </div>
    </section>
  );
}
