import { expect, test } from "bun:test";
import type { ContextType } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { ChatsContext } from "../../context/chats-provider";
import { CurrentChatContext } from "../../context/current-chat-provider";
import ChatInfoPanel from "./chat-info-panel";
import ContactHeader from "./contact-header";

test("group info and header show the resolved name even without raw name fields", () => {
  const member = { id: "42@lid", displayName: "Resolved member", phone: "123", contactAvatar: "", statusMessage: "" };
  const group = { name: "Test group", avatar: "", contacts: { [member.id]: member } };
  const current = { group, contact: null } as ContextType<typeof CurrentChatContext>;
  const chats = { chats: { complete: [] } } as unknown as ContextType<typeof ChatsContext>;
  const header = renderToStaticMarkup(
    <CurrentChatContext.Provider value={current}>
      <ContactHeader infoOpen onToggleInfo={() => {}} />
    </CurrentChatContext.Provider>
  );
  const info = renderToStaticMarkup(
    <ChatsContext.Provider value={chats}>
      <ChatInfoPanel chatId="group" contact={null} group={group} messages={[]} userId="me" />
    </ChatsContext.Provider>
  );
  expect(header).toContain(member.displayName);
  expect(info).toContain(member.displayName);
});
