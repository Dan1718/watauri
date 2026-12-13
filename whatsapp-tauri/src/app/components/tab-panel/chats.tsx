import {
  DotsThreeVerticalIcon,
  MagnifyingGlassIcon,
  UsersThreeIcon,
  XIcon,
} from "@phosphor-icons/react";
import { memo, useEffect, useMemo, useRef, useState } from "react";
import SyncIndicator from "./sync-indicator";
import TooltipWrapper from "../tooltip-wrapper";
import { useNewChat } from "@/app/hooks/use-new-chat";
import { useChats } from "@/app/hooks/use-chats";
import { Chat, Filters } from "@/app/context/chats-provider";
import Profile from "../profile";
import { useContacts } from "@/app/hooks/use-contacts";
import { useCurrentChat } from "@/app/hooks/use-current-chat";
import { formatTime, getDisplayNameFromJid, resolveContactDisplayName } from "@/app/utils";
import MessageStatusIcon from "../message-status-icon";
import { useProfile } from "@/app/hooks/use-profile";
import { createPortal } from "react-dom";
import { splitMessageContent, type MessageContentPart } from "../tab-active-panel/chat-message";
import { resolveMessageIdentity } from "@/app/utils/message-identity";

const unreadCountFormatter = new Intl.NumberFormat("en", {
  notation: "compact",
  maximumFractionDigits: 1,
});
const CHAT_PAGE_SIZE = 50;

const headerMenuItems: ReadonlyArray<{
  label: string;
  icon: string;
  dividerAfter?: boolean;
  dangerous?: boolean;
}> = [
  { label: "New group", icon: "M500-482q29-32 44.5-73t15.5-85q0-44-15.5-85T500-798q60 8 100 53t40 105q0 60-40 105t-100 53Zm220 322v-120q0-36-16-68.5T662-406q51 18 94.5 46.5T800-280v120h-80Zm80-280v-80h-80v-80h80v-80h80v80h80v80h-80v80h-80Zm-593-87q-47-47-47-113t47-113q47-47 113-47t113 47q47 47 47 113t-47 113q-47 47-113 47t-113-47ZM0-160v-112q0-34 17.5-62.5T64-378q62-31 126-46.5T320-440q66 0 130 15.5T576-378q29 15 46.5 43.5T640-272v112H0Zm320-400q33 0 56.5-23.5T400-640q0-33-23.5-56.5T320-720q-33 0-56.5 23.5T240-640q0 33 23.5 56.5T320-560ZM80-240h480v-32q0-11-5.5-20T540-306q-54-27-109-40.5T320-360q-56 0-111 13.5T100-306q-9 5-14.5 14T80-272v32Zm240-400Zm0 400Z" },
  { label: "Starred messages", icon: "m354-287 126-76 126 77-33-144 111-96-146-13-58-136-58 135-146 13 111 97-33 143ZM233-120l65-281L80-590l288-25 112-265 112 265 288 25-218 189 65 281-247-149-247 149Zm247-350Z" },
  { label: "Select chats", icon: "m424-312 282-282-56-56-226 226-114-114-56 56 170 170ZM200-120q-33 0-56.5-23.5T120-200v-560q0-33 23.5-56.5T200-840h560q33 0 56.5 23.5T840-760v560q0 33-23.5 56.5T760-120H200Zm0-80h560v-560H200v560Zm0-560v560-560Z" },
  { label: "Mark all as read", icon: "M694-160 553-302l56-56 85 85 170-170 56 57-226 226ZM80-80v-720q0-33 23.5-56.5T160-880h640q33 0 56.5 23.5T880-800v280h-80v-280H160v525l46-45h274v80H240L80-80Zm80-240v-480 480Z", dividerAfter: true },
  { label: "App lock", icon: "M240-80q-33 0-56.5-23.5T160-160v-400q0-33 23.5-56.5T240-640h40v-80q0-83 58.5-141.5T480-920q83 0 141.5 58.5T680-720v80h40q33 0 56.5 23.5T800-560v400q0 33-23.5 56.5T720-80H240Zm0-80h480v-400H240v400Zm296.5-143.5Q560-327 560-360t-23.5-56.5Q513-440 480-440t-56.5 23.5Q400-393 400-360t23.5 56.5Q447-280 480-280t56.5-23.5ZM360-640h240v-80q0-50-35-85t-85-35q-50 0-85 35t-35 85v80ZM240-160v-400 400Z" },
  { label: "Log out", icon: "M200-120q-33 0-56.5-23.5T120-200v-560q0-33 23.5-56.5T200-840h280v80H200v560h280v80H200Zm440-160-55-58 102-102H360v-80h327L585-622l55-58 200 200-200 200Z", dangerous: true },
];

type ChatRowProps = {
  chat: Chat;
  name: string;
  avatar?: string;
  senderName?: string;
  previewMessage: MessageContentPart[];
  isCurrent: boolean;
  isHighlighted: boolean;
  typingMatchesLastSender: boolean;
  blueTickEnabled: boolean;
  loadCurrentChat: (chat: { chatId: string; page: number; unreadCount: number }) => void;
};

const ChatRow = memo(function ChatRow({
  chat,
  name,
  avatar,
  senderName,
  previewMessage,
  isCurrent,
  isHighlighted,
  typingMatchesLastSender,
  blueTickEnabled,
  loadCurrentChat,
}: ChatRowProps) {
  const rowRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (isHighlighted) rowRef.current?.scrollIntoView({ block: "nearest" });
  }, [isHighlighted]);

  const lastMessage = chat.messages[chat.messages.length - 1];
  const previewContent = previewMessage.map((part, index) => part.type === "mention"
    ? <span key={index} style={{ color: "#53bdeb" }}>@{part.target.name ?? part.fallbackText.slice(1)}</span>
    : part.text);
  const metaMessage = lastMessage
    ? !chat.group && typingMatchesLastSender
      ? "typing..."
      : lastMessage.isSentFromUser
        ? <>You: {previewContent}</>
        : chat.group
          ? <>{senderName}: {previewContent}</>
          : previewContent
    : "No messages yet";

  return (
    <button
      ref={rowRef}
      style={isHighlighted ? { boxShadow: "inset 0 0 0 2px #21c063" } : undefined}
      onClick={() => loadCurrentChat({
        chatId: chat.id,
        page: 0,
        unreadCount: chat.unreadCount,
      })}
      className={`outline-none flex items-center text-left w-full gap-4 p-3.5 hover:bg-white/5 rounded-xl cursor-pointer ${
        isCurrent ? "bg-[#2e2f2f] hover:bg-[#2e2f2f]" : ""
      }`}
    >
      <div className="shrink-0">
        {!chat.group ? (
          <Profile size="13" url={avatar} />
        ) : (
          <Profile size="13" url={chat.groupAvatar}>
            {!chat.groupAvatar ? (
              <div className="h-full w-full flex justify-center items-center bg-white/50">
                <UsersThreeIcon className="size-7 text-white" weight="fill" />
              </div>
            ) : undefined}
          </Profile>
        )}
      </div>
      <div className="min-w-0 flex-1 flex flex-col justify-center items-start">
        <p className="text-white truncate text-[17px] leading-6 mb-1 w-full" style={{ textAlign: "left" }}>
          {name}
        </p>
        <div className="flex justify-start items-center gap-1 w-full">
          {lastMessage && (
            <MessageStatusIcon
              isSentFromUser={lastMessage.isSentFromUser}
              read={lastMessage.read}
              delivered={lastMessage.delivered}
              sent={lastMessage.sent}
              pending={lastMessage.pending}
              blueTickEnabled={blueTickEnabled}
            />
          )}
          {lastMessage && typingMatchesLastSender ? (
            <p className="text-[#21c063] truncate text-[15px]">{metaMessage}</p>
          ) : (
            <p
              className={`text-[15px] leading-5 ${
                !lastMessage || chat.read || lastMessage.isSentFromUser
                  ? "text-white/60"
                  : "text-white font-semibold"
              } whitespace-nowrap truncate text-ellipsis overflow-hidden`}
            >
              {metaMessage}
            </p>
          )}
        </div>
      </div>
      <div className="shrink-0 flex flex-col justify-center items-end">
        <p
          className={`text-[13px] ${
            !lastMessage || chat.read || lastMessage.isSentFromUser
              ? "text-white/60"
              : "text-[#21c063] font-semibold"
          }`}
        >
          {lastMessage ? formatTime(lastMessage.timestamp) : ""}
        </p>
        {chat.unreadCount > 0 ? (
          <span
            aria-label={`${chat.unreadCount} unread ${chat.unreadCount === 1 ? "message" : "messages"}`}
            className="mt-1 grid place-items-center rounded-full text-xs font-semibold leading-4"
            style={{
              backgroundColor: "#21c063",
              color: "#081c15",
              height: 22,
              minWidth: 22,
              paddingInline: chat.unreadCount < 10 ? 0 : 6,
            }}
          >
            {unreadCountFormatter.format(chat.unreadCount).toLowerCase()}
          </span>
        ) : null}
      </div>
    </button>
  );
});

const ChatList = memo(function ChatList({
  chats,
  search,
  highlightedIndex,
  getChatName,
  isLoading,
  error,
  getContact,
  currentChatId,
  typingContactId,
  blueTickEnabled,
  loadCurrentChat,
}: {
  chats: Chat[];
  search: string;
  highlightedIndex: number;
  getChatName: (chat: Chat) => string;
  isLoading: boolean;
  error: string | null;
  getContact: ReturnType<typeof useContacts>["getContact"];
  currentChatId: string | null;
  typingContactId?: string;
  blueTickEnabled: boolean;
  loadCurrentChat: ChatRowProps["loadCurrentChat"];
}) {
  const [pagination, setPagination] = useState({ search, count: CHAT_PAGE_SIZE });

  if (isLoading) {
    return (
      <div className="w-full h-full flex justify-center items-center text-white/50">
        Loading...
      </div>
    );
  }

  if (error) {
    return (
      <div className="w-full h-full flex justify-center items-center text-red-300 text-sm text-center px-4">
        {error}
      </div>
    );
  }

  const visibleCount = Math.max(
    pagination.search === search ? pagination.count : CHAT_PAGE_SIZE,
    highlightedIndex + 1,
  );

  const renderChat = (chat: Chat, index: number) => {
    const contactId = typeof chat.contactId === "string" ? chat.contactId : undefined;
    const contact = contactId ? getContact(contactId) : undefined;
    const lastMessage = chat.messages[chat.messages.length - 1];
    const senderName = lastMessage?.isSentFromUser
      ? "You"
      : lastMessage && chat.group
        ? resolveMessageIdentity(lastMessage.contactId, chat.participants ?? [], getContact)?.name ?? "Unknown contact"
        : undefined;
    const mentionTargets = lastMessage?.mentionedJids?.map((jid) =>
      resolveMessageIdentity(jid, chat.participants ?? [], getContact) ?? { jid });
    const previewMessage = lastMessage
      ? splitMessageContent(lastMessage.message, mentionTargets, (identifier) =>
          resolveMessageIdentity(identifier, chat.participants ?? [], getContact, true))
      : [];
    return (
      <ChatRow
        key={chat.id}
        chat={chat}
        name={getChatName(chat)}
        avatar={contact?.contactAvatar}
        senderName={senderName}
        previewMessage={previewMessage}
        isCurrent={chat.id === currentChatId}
        isHighlighted={index === highlightedIndex}
        typingMatchesLastSender={Boolean(lastMessage && typingContactId === lastMessage.contactId)}
        blueTickEnabled={blueTickEnabled}
        loadCurrentChat={loadCurrentChat}
      />
    );
  };

  return chats.length > 0 ? (
    <div
      className="h-full w-full overflow-y-auto"
      onScroll={(event) => {
        const { clientHeight, scrollHeight, scrollTop } = event.currentTarget;
        if (scrollTop + clientHeight < scrollHeight - 200) return;
        setPagination((current) => ({
          search,
          count: Math.min(
            Math.max(current.search === search ? current.count : CHAT_PAGE_SIZE, visibleCount) + CHAT_PAGE_SIZE,
            chats.length,
          ),
        }));
      }}
    >
      {chats.slice(0, visibleCount).map(renderChat)}
    </div>
  ) : (
    <div className="flex h-full items-center justify-center px-4 text-center text-xl text-white">No chats, contacts or messages found</div>
  );
});

function ChatHeaderMenu() {
  const [isOpen, setIsOpen] = useState(false);
  const menuRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const [position, setPosition] = useState({ left: 0, top: 0 });

  const updatePosition = () => {
    const rect = triggerRef.current?.getBoundingClientRect();
    if (!rect) return;
    setPosition({
      left: rect.left + window.scrollX,
      top: rect.bottom + window.scrollY + 6,
    });
  };

  const toggleMenu = () => {
    if (!isOpen) updatePosition();
    setIsOpen((open) => !open);
  };

  useEffect(() => {
    if (!isOpen) return;

    const closeMenu = (event: MouseEvent) => {
      const target = event.target as Node;
      if (menuRef.current?.contains(target) || triggerRef.current?.contains(target)) return;
      setIsOpen(false);
    };
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.stopPropagation();
        setIsOpen(false);
      }
    };

    updatePosition();
    document.addEventListener("mousedown", closeMenu);
    document.addEventListener("keydown", closeOnEscape);
    window.addEventListener("resize", updatePosition);
    return () => {
      document.removeEventListener("mousedown", closeMenu);
      document.removeEventListener("keydown", closeOnEscape);
      window.removeEventListener("resize", updatePosition);
    };
  }, [isOpen]);

  return (
    <>
      <button
        aria-expanded={isOpen}
        aria-label="Open chat menu"
        className="flex cursor-pointer items-center justify-center rounded-full bg-transparent p-2 outline-none hover:bg-gray-700/90"
        onClick={toggleMenu}
        ref={triggerRef}
        type="button"
      >
        <DotsThreeVerticalIcon className="size-6 text-white" weight="bold" />
      </button>
      {typeof document !== "undefined"
        ? createPortal(
          <div
            className="rounded-2xl border border-white/10 p-2 shadow-[0_18px_48px_rgba(0,0,0,0.45)]"
            ref={menuRef}
            role="menu"
            style={{
              backgroundColor: "#161717",
              left: position.left,
              opacity: isOpen ? 1 : 0,
              pointerEvents: isOpen ? "auto" : "none",
              position: "absolute",
              top: position.top,
              transform: isOpen ? "scale(0.86)" : "scale(0.72)",
              transformOrigin: "top left",
              transition: `opacity ${isOpen ? 140 : 70}ms ease-out, transform 180ms cubic-bezier(0.22, 1, 0.36, 1)`,
              zIndex: 9999,
            }}
          >
            {headerMenuItems.map(({ label, icon, dangerous, dividerAfter }) => (
              <div key={label}>
                <button
                  className="my-0.5 flex w-full items-center gap-3 rounded-xl px-3 py-2.5 text-left text-[15px] leading-5 whitespace-nowrap transition-colors duration-150"
                  role="menuitem"
                  style={{ color: "#ffffff" }}
                  type="button"
                  onMouseOver={(event) => {
                    event.currentTarget.style.backgroundColor = dangerous ? "#2e1d1f" : "#2e2f2f";
                    event.currentTarget.style.color = dangerous ? "#db8690" : "#ffffff";
                  }}
                  onMouseOut={(event) => {
                    event.currentTarget.style.backgroundColor = "transparent";
                    event.currentTarget.style.color = "#ffffff";
                  }}
                >
                  <svg aria-hidden="true" className="size-5 shrink-0" fill="currentColor" viewBox="0 -960 960 960">
                    <path d={icon} />
                  </svg>
                  <span>{label}</span>
                </button>
                {dividerAfter ? <div className="mx-3 mt-1 mb-2 h-px bg-white/10" /> : null}
              </div>
            ))}
          </div>,
          document.body,
        )
        : null}
    </>
  );
}

function Chats({ selectedTab }: { selectedTab: string }) {
  const { openNewChatWindow } = useNewChat();
  const {
    filter,
    search,
    updateFilter,
    updateSearch,
    chats: { filtered, isLoading, error },
  } = useChats();
  const { getContact } = useContacts();
  const { loadCurrentChat, contact, chatId } = useCurrentChat();
  const { profile: { blueTickEnabled } } = useProfile();

  const [searchIndex, setSearchIndex] = useState(0);
  const sidebarChats = useMemo(
    () => filtered.filter((chat) => chat.archived === (selectedTab === "archived")),
    [filtered, selectedTab],
  );
  const getChatName = useMemo(() => (chat: Chat) => {
    const contactId = typeof chat.contactId === "string" ? chat.contactId : undefined;
    const contact = contactId ? getContact(contactId) : undefined;
    return contactId
      ? resolveContactDisplayName({ name: contact?.name, pushName: contact?.pushName, phoneNumber: contact?.phone, jid: contactId })
      : chat.groupName ?? getDisplayNameFromJid(chat.id);
  }, [getContact]);
  const matchingChats = useMemo(() => {
    const query = search.toLowerCase();
    return query ? sidebarChats.filter((chat) => getChatName(chat).toLowerCase().includes(query)) : sidebarChats;
  }, [getChatName, search, sidebarChats]);
  const highlightedIndex = search ? Math.min(searchIndex, matchingChats.length - 1) : -1;

  useEffect(() => {
    if (selectedTab !== "chats" && selectedTab !== "archived") return;

    const handleShortcut = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return;
      if (event.target instanceof Element && event.target.closest('[role="menu"], [role="dialog"], [aria-modal="true"]')) return;

      if (event.key === "Escape" && search) {
        event.preventDefault();
        updateSearch("");
        setSearchIndex(0);
        document.getElementById("active-chat-panel")?.focus();
        return;
      }

      if (!event.ctrlKey || event.altKey || event.metaKey || event.shiftKey || !/^[1-9]$/.test(event.key)) return;
      const chat = sidebarChats[Number(event.key) - 1];
      if (!chat || isLoading || error) return;

      event.preventDefault();
      if (event.repeat) return;
      loadCurrentChat({ chatId: chat.id, page: 0, unreadCount: chat.unreadCount });
      document.getElementById("active-chat-panel")?.focus();
    };

    document.addEventListener("keydown", handleShortcut, true);
    return () => document.removeEventListener("keydown", handleShortcut, true);
  }, [error, isLoading, loadCurrentChat, search, selectedTab, sidebarChats, updateSearch]);

  function changeSearch(value: string) {
    updateSearch(value);
    setSearchIndex(0);
  }

  return (
    <section className="w-full h-full flex flex-col gap-3 px-2.5 pt-3.5 relative">
      <section className="flex justify-between items-center px-3">
        <p className="text-white text-2xl font-bold tracking-tight capitalize">
          {selectedTab === "chats" ? "WhatsApp" : selectedTab}
        </p>
        <section className="flex flex-row-reverse items-center gap-2">
          <TooltipWrapper showTooltip={false} onClick={openNewChatWindow}>
            <svg aria-hidden="true" className="size-11 -m-2 rounded-full bg-[#21c063] p-2.5 text-[#081c15]" fill="none" viewBox="0 0 24 24">
              <path fill="currentColor" d="M9.53 13h1.98v1.97c0 .43.25.85.67.98a1 1 0 0 0 1.31-.94v-2.02h1.98c.43 0 .85-.25.98-.67a1 1 0 0 0-.94-1.31h-2.02V9.03c0-.43-.25-.85-.67-.98a1 1 0 0 0-1.31.94v2.02H9.49a1 1 0 0 0-.94 1.31c.13.42.55.67.98.67Z" />
              <path fill="currentColor" fillRule="evenodd" d="M.94 5.53 3 8.85v8.48C3 18.81 4.2 20 5.67 20h13.66c1.48 0 2.67-1.2 2.67-2.67V6.67C22 5.19 20.8 4 19.33 4H1.8a1 1 0 0 0-.85 1.53ZM5 8.28v9.05c0 .37.3.67.67.67h13.66c.37 0 .67-.3.67-.67V6.67c0-.37-.3-.67-.67-.67H3.6L5 8.28Z" clipRule="evenodd" />
            </svg>
          </TooltipWrapper>
          <div className="relative">
            <ChatHeaderMenu />
          </div>
        </section>
      </section>
      <section className="w-full flex flex-col gap-1 px-3">
        <div className="relative">
          <MagnifyingGlassIcon aria-hidden="true" className="pointer-events-none absolute left-4 top-1/2 z-10 size-5 -translate-y-1/2 text-white/60" />
          <input
            className="w-full rounded-full border-2 border-transparent bg-[#2e2f2f] h-11 text-[15px] pl-12 pr-10 text-white caret-[#21c063] outline-none placeholder-white/60 hover:border-gray-600 focus:border-[#21c063] focus:bg-[#161717]"
            placeholder="Search or start a new chat"
            value={search}
            onChange={(event) => changeSearch(event.target.value)}
            onKeyDown={(event) => {
              if (event.nativeEvent.isComposing || event.ctrlKey || event.altKey || event.metaKey || event.shiftKey) return;
              if (highlightedIndex < 0 || isLoading || error) return;

              if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                event.preventDefault();
                const step = event.key === "ArrowDown" ? 1 : -1;
                setSearchIndex(Math.max(0, Math.min(highlightedIndex + step, matchingChats.length - 1)));
              } else if (event.key === "Enter") {
                event.preventDefault();
                if (event.repeat) return;
                const chat = matchingChats[highlightedIndex];
                loadCurrentChat({ chatId: chat.id, page: 0, unreadCount: chat.unreadCount });
                document.getElementById("active-chat-panel")?.focus();
              }
            }}
          />
          {search ? (
            <button aria-label="Clear search" className="absolute right-2 top-1/2 flex -translate-y-1/2 cursor-pointer rounded-full p-1 text-white/80" onClick={() => changeSearch("")} type="button">
              <XIcon className="size-4" weight="bold" />
            </button>
          ) : null}
        </div>
        <div className="flex justify-start items-center text-white flex-wrap gap-2 mt-2">
          {Object.values(Filters).map((f: string) => (
            <button
              key={f}
              className={`${
                f === filter
                  ? "selected-filter bg-[#103529] text-green-100 border-white/10"
                  : "border-white/10 text-white/60 hover:bg-white/10"
              } text-sm font-medium py-1.5 px-3 border rounded-full cursor-pointer capitalize`}
              onClick={() => updateFilter(f)}
            >
              {f}
            </button>
          ))}
        </div>
      </section>
      <SyncIndicator />
      <section className="flex min-h-0 w-full flex-1 flex-col overflow-hidden">
        <ChatList
          chats={matchingChats}
          highlightedIndex={highlightedIndex}
          getChatName={getChatName}
          search={search}
          isLoading={isLoading}
          error={error}
          getContact={getContact}
          currentChatId={chatId}
          typingContactId={contact?.typing ? contact.id : undefined}
          blueTickEnabled={blueTickEnabled}
          loadCurrentChat={loadCurrentChat}
        />
      </section>
    </section>
  );
}

export default memo(Chats);
