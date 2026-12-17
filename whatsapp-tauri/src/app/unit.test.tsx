import { afterEach, describe, expect, test } from "bun:test";
import { EditorState } from "@codemirror/state";
import { unzipSync } from "fflate";
import type { ContextType } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { clearRequestCache, fetchAttachment, request, sendBackendAttachment } from "./backend";
import { messageQuery } from "./components/message-search";
import ChatInfoPanel from "./components/tab-active-panel/chat-info-panel";
import { composerMarks, findEmojiByShortcode, getEmojiShortcode, groupMembers, mentionField, mentionQuery, searchEmojiShortcodes, searchMembers, selectMember, serializeMentions } from "./components/tab-active-panel/composer-input";
import { ContactHeader, resolveMentionNavigation } from "./components/tab-active-panel/current-chat";
import { clearMediaCaches, loadAttachmentMetadata, previewBytes, saveZip, type Result } from "./components/tab-active-panel/media";
import { canChange, canForward, forwardRecipients, toggleID } from "./components/tab-active-panel/message-actions";
import { formatText, getMessageHref, MessageText, splitMessageContent, splitMessageText } from "./components/tab-active-panel/message-text";
import { canReadConversation, CurrentChatContext, intersectsViewport, mergeMessages, ReadBatches, visibleUnreadIds } from "./context/current-chat-provider";
import { ChatsContext, mergeChatUpdates, type Chat, type Contact, type Message } from "./context/providers";
import { contactAliasKey, contactMatches, createContactLookup, resolveChatContact, resolveContactDisplayName, resolveGroupMention, resolveMentions, resolveMessageIdentity } from "./utils";

const originalFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = originalFetch; clearRequestCache(); clearMediaCaches(); });

const contact = (fields: Partial<Contact> & Pick<Contact, "id">): Contact => ({ displayName: "Unknown contact", contactAvatar: "", statusMessage: "", ...fields });
const msg = (id: string, extra: Partial<Message> = {}): Message => ({ id, contactId: "sender", message: id, timestamp: 1, isSentFromUser: false, read: false, ...extra });
const renderFmt = (text: string, preview = false) => renderToStaticMarkup(<>{formatText(text, preview)}</>);
const png = new Uint8Array(Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=", "base64"));

test("message search keeps literal quotes, scopes by chat and includes sender aliases once", () => {
  const params = new URLSearchParams(messageQuery(' "green tea" ', { sender: "a", mediaType: "image", from: "2026-01-31", through: "2026-01-31" }, ["a", "a", "b"], "group@g.us"));
  expect(params.get("q")).toBe('"green tea"'); expect(params.get("chatId")).toBe("group@g.us"); expect(params.getAll("senderId")).toEqual(["a", "b"]);
  expect(params.get("mediaType")).toBe("image"); expect(params.get("after")).toBe(new Date(2026, 0, 31).toISOString()); expect(params.get("before")).toBe(new Date(2026, 1, 1).toISOString());
});
test("scoping alone stays idle and media alone searches", () => {
  const f = { sender: "", mediaType: "", from: "", through: "" };
  expect(messageQuery(" ", f, [], "chat")).toBe("");
  expect(messageQuery("", { ...f, mediaType: "audio" }, [])).toBe("mediaType=audio");
});
test("pin order survives incoming messages and unpin restores message order", () => {
  const mk = (id: string, pinChangedAt: number, timestamp: number) => ({ id, pinned: pinChangedAt > 0, pinChangedAt, messages: [{ timestamp }] }) as Chat;
  const updated = mergeChatUpdates([mk("a", 20, 1), mk("b", 10, 2), mk("c", 0, 3)], [mk("b", 10, 4), mk("c", 0, 5)], ["b", "c"]);
  expect(updated.map((c) => c.id)).toEqual(["a", "b", "c"]);
  const repinned = mergeChatUpdates(updated, [mk("b", 30, 4)], ["b"]);
  expect(repinned.map((c) => c.id)).toEqual(["b", "a", "c"]); expect(repinned[0].pinChangedAt).toBe(30);
  expect(mergeChatUpdates(repinned, [mk("b", 0, 4)], ["b"]).map((c) => c.id)).toEqual(["a", "c", "b"]);
});

describe("resolveContactDisplayName", () => {
  test("prefers saved names over push names and phone numbers", () => { expect(resolveContactDisplayName({ name: "Alice Smith", pushName: "Ali", phoneNumber: "123", jid: "123@s.whatsapp.net" })).toBe("Alice Smith"); });
  test("uses a usable push name before the phone number", () => { expect(resolveContactDisplayName({ name: "123", pushName: "Ali", phoneNumber: "456", jid: "456@s.whatsapp.net" })).toBe("Ali"); });
  test("uses the mapped phone number when names are missing or phone placeholders", () => { expect(resolveContactDisplayName({ name: "123", pushName: "+456", phoneNumber: "789", jid: "opaque@lid" })).toBe("+789"); });
  test("derives a phone number from a phone JID and never displays a JID fallback", () => {
    expect(resolveContactDisplayName({ jid: "919876543210@s.whatsapp.net" })).toBe("+919876543210");
    expect(resolveContactDisplayName({ jid: "opaque@lid" })).toBe("Unknown contact");
  });
});

describe("contact identity lookup", () => {
  test("a duplicate LID placeholder cannot hide a saved phone contact", () => {
    const lookup = createContactLookup([contact({ id: "15550001@s.whatsapp.net", name: "Saved Hansika", phone: "15550001", lidJid: "900001@lid" }), contact({ id: "900001@lid", pushName: "+1••••01", phone: "15550001", phoneJid: "15550001@s.whatsapp.net" })]);
    const get = (id: string) => lookup.get(contactAliasKey(id));
    for (const alias of ["15550001@s.whatsapp.net", "900001:27@lid", "+15550001"]) expect(get(alias)?.displayName).toBe("Saved Hansika");
    expect(resolveMessageIdentity("900001:27@lid", [], get)?.name).toBe("Saved Hansika");
  });
  test("keeps a usable push name when another alias has a masked placeholder", () => {
    const lookup = createContactLookup([contact({ id: "15550002@s.whatsapp.net", pushName: "Akshat", phone: "15550002", lidJid: "900002@lid" }), contact({ id: "900002@lid", pushName: "+1••••02", phone: "15550002", phoneJid: "15550002@s.whatsapp.net" })]);
    const get = (id: string) => lookup.get(contactAliasKey(id));
    expect(resolveMessageIdentity("900002:7@lid", [], get)?.name).toBe("Akshat");
    expect(resolveMessageIdentity("900002", [], get, true)).toEqual({ jid: "15550002@s.whatsapp.net", name: "Akshat" });
    expect(resolveMessageIdentity("999999", [], get, true)).toBeUndefined();
  });
});

test("new chat search matches names and formatted phone numbers without treating a LID as a phone", () => {
  const person = contact({ id: "987654@lid", displayName: "Maya", phoneJid: "12125550001@s.whatsapp.net" });
  expect(contactMatches(" MAY ")(person)).toBe(true); expect(contactMatches("+1 (212) 555-0001")(person)).toBe(true);
  expect(contactMatches("987654")(person)).toBe(false); expect(contactMatches("unrelated 212")(person)).toBe(false);
});

const lidId = "42@lid", phoneJid = "123@s.whatsapp.net", emptyMeta = { contactAvatar: "", statusMessage: "" };
test("a saved phone alias beats a push-only LID even after contacts load late", () => {
  const participant = { id: lidId, phoneJid, pushName: "Profile", rank: 1 };
  expect(resolveChatContact(lidId, participant, () => undefined).displayName).toBe("Profile");
  const member = resolveChatContact(lidId, participant, (key) => key === phoneJid ? { ...emptyMeta, id: phoneJid, name: "Saved", displayName: "Saved" } : { ...emptyMeta, id: lidId, pushName: "Profile", displayName: "Profile" });
  expect(member).toMatchObject({ id: lidId, name: "Saved", displayName: "Saved", isSaved: true, rank: 1 });
});
test("a phone participant can resolve a push name through its LID", () => {
  expect(resolveChatContact(phoneJid, { id: phoneJid, lidJid: lidId }, (key) => (key === lidId ? { ...emptyMeta, id: lidId, pushName: "Profile", displayName: "Profile" } : undefined)).displayName).toBe("Profile");
});
test("participant names and phone fallbacks work without directory entries", () => {
  const lookup = () => undefined;
  expect(resolveChatContact(lidId, { id: lidId, name: "Saved", isSaved: true }, lookup).displayName).toBe("Saved");
  expect(resolveChatContact(lidId, { id: lidId, phoneJid }, lookup).displayName).toBe("+123");
  expect(resolveChatContact(lidId, undefined, lookup).displayName).toBe("Unknown contact");
});

describe("read batches", () => {
  test("batches only visible unread incoming IDs and never sends empty batches", async () => {
    const batches = new ReadBatches(), requests: string[][] = [], messages = [msg("visible"), msg("offscreen"), msg("outgoing", { isSentFromUser: true }), msg("read", { read: true })];
    const send = async (ids: string[]) => { requests.push(ids); return { unreadCount: 3 }; };
    let count = 0;
    await batches.mark("a", messages, ["visible", "visible", "outgoing", "read", "unknown"], () => true, send, (_ids, remaining) => { count = remaining; });
    expect(requests).toEqual([["visible"]]); expect(count).toBe(3);
    await batches.mark("a", messages, [], () => true, send, () => {});
    await batches.mark("a", messages, ["visible"], () => true, send, () => {});
    expect(requests).toHaveLength(1);
    const reconciled = batches.reconcile("a", messages);
    expect(reconciled[0].read).toBe(true); expect(reconciled[1]).toBe(messages[1]);
    expect(batches.reconcile("b", messages)).toBe(messages); expect(batches.reconcile("a", reconciled)).toBe(reconciled);
  });
  test("serializes per chat, deduplicates in-flight IDs, and lets the next viewport retry", async () => {
    const batches = new ReadBatches(), requests: string[][] = [], messages = [msg("1"), msg("2")];
    let resolvePending!: (v: { unreadCount: number }) => void;
    const pending = new Promise<{ unreadCount: number }>((r) => { resolvePending = r; });
    const first = batches.mark("a", messages, ["1"], () => true, async (ids) => { requests.push(ids); return pending; }, () => {});
    await batches.mark("a", messages, ["1", "2"], () => true, async (ids) => { requests.push(ids); return { unreadCount: 0 }; }, () => {});
    expect(requests).toEqual([["1"]]);
    resolvePending({ unreadCount: 1 }); await first;
    await batches.mark("a", messages, ["1", "2"], () => true, async (ids) => { requests.push(ids); return { unreadCount: 0 }; }, () => {});
    expect(requests).toEqual([["1"], ["2"]]);
  });
  test("failed requests leave messages unread and can retry", async () => {
    const batches = new ReadBatches(), messages = [msg("1")];
    await expect(batches.mark("a", messages, ["1"], () => true, async () => { throw new Error("offline"); }, () => {})).rejects.toThrow("offline");
    expect(batches.reconcile("a", messages)).toBe(messages);
    let called = false;
    await batches.mark("a", messages, ["1"], () => true, async () => ({ unreadCount: 0 }), () => { called = true; });
    expect(called).toBe(true);
  });
  test("marks the whole chat and retries that operation after failure", async () => {
    const batches = new ReadBatches(), messages = [msg("1"), msg("2", { isSentFromUser: true }), msg("3", { read: true })], optimistic: string[][] = [], requests: string[][] = [];
    await expect(batches.markAll("a", messages, () => true, async () => { throw new Error("offline"); }, () => {}, (ids) => optimistic.push(ids))).rejects.toThrow("offline");
    expect(optimistic).toEqual([["1"]]);
    await batches.mark("a", messages, ["1"], () => true, async (ids) => { requests.push(ids); return { unreadCount: 0 }; }, () => {});
    expect(requests).toEqual([[]]); expect(batches.reconcile("a", messages)[0].read).toBe(true);
  });
  test("does not dispatch for inactive conversations", async () => {
    await new ReadBatches().mark("a", [msg("1")], ["1"], () => false, async () => { throw new Error("must not send"); }, () => {});
  });
});

describe("viewport visibility", () => {
  const viewport = { top: 50, bottom: 300, left: 0, right: 500 }, row = (top: number, bottom: number) => ({ top, bottom, left: 10, right: 100 });
  test("requires the bottom edge of ordinary and tall messages", () => {
    expect(intersectsViewport(row(300, 400), viewport, 500, 500)).toBe(false); expect(intersectsViewport(row(10, 50), viewport, 500, 500)).toBe(false);
    expect(intersectsViewport(row(299, 400), viewport, 500, 500)).toBe(false); expect(intersectsViewport(row(0, 700), viewport, 500, 500)).toBe(false);
    expect(intersectsViewport(row(-500, 300), viewport, 500, 500)).toBe(true); expect(intersectsViewport(row(150, 200), viewport, 500, 100)).toBe(false);
    expect(intersectsViewport({ ...row(100, 200), left: 500, right: 600 }, viewport, 500, 500)).toBe(false);
    expect(intersectsViewport(row(100, 200), { ...viewport, bottom: 50 }, 500, 500)).toBe(false);
  });
  test("checks actual row geometry rather than Virtuoso mounted items or indices", () => {
    const scroller = { getBoundingClientRect: () => viewport, querySelectorAll: () => [{ dataset: { unreadMessageId: "visible" }, getBoundingClientRect: () => row(100, 150) }, { dataset: { unreadMessageId: "overscan" }, getBoundingClientRect: () => row(310, 360) }] } as unknown as HTMLElement;
    expect(visibleUnreadIds(scroller, 500, 500)).toEqual(["visible"]);
  });
  test("requires chats tab, visible document, and window focus", () => {
    expect(canReadConversation(true, "visible", true)).toBe(true); expect(canReadConversation(false, "visible", true)).toBe(false);
    expect(canReadConversation(true, "hidden", true)).toBe(false); expect(canReadConversation(true, "visible", false)).toBe(false);
  });
});

describe("splitMessageText", () => {
  test("separates web URLs from message text without trailing punctuation", () => { expect(splitMessageText("See https://example.com/docs, then http://example.org.")).toEqual(["See ", "https://example.com/docs", ", then ", "http://example.org", "."]); });
  test("recognizes scheme-less domains with supported TLDs", () => {
    expect(splitMessageText("Open courses.iiit.ac.in, not courses.iiit.ac.invalid.")).toEqual(["Open ", "courses.iiit.ac.in", ", not ", "courses.iiit.ac.invalid", "."]);
    expect(getMessageHref("courses.iiit.ac.in")).toBe("https://courses.iiit.ac.in"); expect(getMessageHref("courses.iiit.ac.invalid")).toBeNull();
  });
  test("does not detect domains inside email addresses", () => { expect(splitMessageText("Email user@example.com")).toEqual(["Email user@example.com"]); });
});

describe("splitMessageContent", () => {
  test("resolves known legacy IDs without metadata, preserving punctuation and unknown IDs", () => {
    const parts = splitMessageContent("Thanks @900001. @900001 and @999999; email a@900001", [], (id) => (id === "900001" ? { jid: "900001@lid", name: "Hansika" } : undefined));
    expect(parts.filter((p) => p.type === "mention").map((p) => p.target.name)).toEqual(["Hansika", "Hansika"]);
    expect(parts.map((p) => (p.type === "mention" ? `@${p.target.name}` : p.text)).join("")).toBe("Thanks @Hansika. @Hansika and @999999; email a@900001");
  });
  test("resolves mention labels in JID order while preserving links and text", () => {
    expect(splitMessageContent("Hi @+91......80, then @919876543210 https://example.com", [{ jid: "first@lid", name: "Alice" }, { jid: "919876543210@s.whatsapp.net", name: "+919876543210" }])).toEqual([
      { type: "text", text: "Hi " }, { type: "mention", target: { jid: "first@lid", name: "Alice" }, fallbackText: "@+91......80" },
      { type: "text", text: ", then " }, { type: "mention", target: { jid: "919876543210@s.whatsapp.net", name: "+919876543210" }, fallbackText: "@919876543210" },
      { type: "text", text: " " }, { type: "text", text: "https://example.com" },
    ]);
  });
  test("keeps unmatched mentions as plain text and preserves unresolved mentioned tokens", () => {
    expect(splitMessageContent("@+91......80 and @opaque", [{ jid: "unknown@lid" }])).toEqual([{ type: "mention", target: { jid: "unknown@lid" }, fallbackText: "@+91......80" }, { type: "text", text: " and @opaque" }]);
  });
});

test("plain numeric text before a selected mention keeps its own label", () => {
  const parts = splitMessageContent("@123 then @456", [{ jid: "456@lid", name: "Maya" }]);
  expect(parts[0]).toEqual({ type: "text", text: "@123" }); expect(parts.at(-1)).toMatchObject({ type: "mention", fallbackText: "@456", target: { name: "Maya" } });
});
test("pin previews preserve mention order across formatting without nesting buttons or links", () => {
  const html = renderToStaticMarkup(
    <MessageText
      value="*@123* in @120363430025782169@g.us with @456 and @all see https://example.com"
      mentionTargets={[{ jid: "123@lid", name: "Sam" }, { jid: "456@lid", name: "Kim" }]}
      groupMentions={[{ groupJid: "120363430025782169@g.us", groupSubject: "Core Team" }]}
      mentionsEveryone
    />,
  );
  expect(html.replace(/<[^>]+>/g, "")).toBe("@Sam in @Core Team with @Kim and @all see https://example.com");
  expect(html).toContain("<strong>"); expect(html).not.toMatch(/<(button|a)\b/);
});
test("group mentions parse entire token without consuming user mentions and resolve local fallback", () => {
  const mixed = splitMessageContent(
    "@120363430025782169@g.us any idea? Ask @111 and @everyone",
    [{ jid: "111@lid", name: "Alice" }],
    undefined,
    undefined,
    { groupMentions: [{ groupJid: "120363430025782169@g.us", groupSubject: "Core Team" }], mentionsEveryone: true },
  );
  expect(mixed).toEqual([
    { type: "groupMention", groupJid: "120363430025782169@g.us", name: "Core Team", fallbackText: "@120363430025782169@g.us", text: "@Core Team", isMember: false },
    { type: "text", text: " any idea? Ask " },
    { type: "mention", target: { jid: "111@lid", name: "Alice" }, fallbackText: "@111" },
    { type: "text", text: " and " },
    { type: "everyoneMention", text: "@everyone" },
  ]);

  const chats = [
    { id: "120363430025782169@g.us", group: true, groupName: "Local Team", isMember: true } as Chat,
    { id: "555@g.us", group: true, groupName: "555", isMember: true } as Chat,
    { id: "777@g.us", group: true, groupName: "Departed Group", isMember: false } as Chat,
  ];
  const resolveGroup = (jid: string) => resolveGroupMention(jid, chats);
  const legacy = splitMessageContent("@120363430025782169@g.us any idea?", undefined, undefined, undefined, { resolveGroupMention: resolveGroup });
  expect(legacy).toEqual([
    { type: "groupMention", groupJid: "120363430025782169@g.us", name: "Local Team", fallbackText: "@120363430025782169@g.us", text: "@Local Team", isMember: true },
    { type: "text", text: " any idea?" },
  ]);
  // Numeric JID fallback on local chat does not override wire groupSubject.
  const subjectWinsOverPlaceholder = splitMessageContent("@555@g.us", undefined, undefined, undefined, {
    groupMentions: [{ groupJid: "555@g.us", groupSubject: "Wire Subject" }],
    resolveGroupMention: resolveGroup,
  });
  expect(subjectWinsOverPlaceholder).toEqual([
    { type: "groupMention", groupJid: "555@g.us", name: "Wire Subject", fallbackText: "@555@g.us", text: "@Wire Subject", isMember: true },
  ]);
  // Departed group prefers wire groupSubject over potentially stale local name, keeping local fallback when subject is absent.
  expect(splitMessageContent("@777@g.us and @999@g.us", undefined, undefined, undefined, {
    groupMentions: [{ groupJid: "777@g.us", groupSubject: "Fresh Wire Subject" }],
    resolveGroupMention: resolveGroup,
  })).toEqual([
    { type: "groupMention", groupJid: "777@g.us", name: "Fresh Wire Subject", fallbackText: "@777@g.us", text: "@Fresh Wire Subject", isMember: false },
    { type: "text", text: " and " },
    { type: "text", text: "@999@g.us" },
  ]);
  expect(splitMessageContent("@777@g.us", undefined, undefined, undefined, { resolveGroupMention: resolveGroup })).toEqual([
    { type: "groupMention", groupJid: "777@g.us", name: "Departed Group", fallbackText: "@777@g.us", text: "@Departed Group", isMember: false },
  ]);

  // Legacy mixed mentions filter group JIDs out of user-target list so user alignment is preserved.
  const alice = contact({ id: "111@lid", displayName: "Alice" });
  const userTargets = resolveMentions(["999@g.us", "111@lid"], [alice], () => undefined);
  expect(userTargets).toEqual([{ jid: "111@lid", name: "Alice" }]);
  expect(splitMessageContent("@999@g.us @111", userTargets, undefined, undefined, {
    groupMentions: [{ groupJid: "999@g.us", groupSubject: "Alpha" }],
  })).toEqual([
    { type: "groupMention", groupJid: "999@g.us", name: "Alpha", fallbackText: "@999@g.us", text: "@Alpha", isMember: false },
    { type: "text", text: " " },
    { type: "mention", target: { jid: "111@lid", name: "Alice" }, fallbackText: "@111" },
  ]);
});
test("everyone and all mentions require protocol flag and avoid false positives", () => {
  const withoutFlag = splitMessageContent("Hello @everyone and @all", [{ jid: "1@lid", name: "Ada" }]);
  expect(withoutFlag.some((p) => p.type === "everyoneMention")).toBe(false);

  const withFlag = splitMessageContent("Hi @all, user@all.com @all.com @allergy @everyone2 @everyone!", undefined, undefined, undefined, { mentionsEveryone: true });
  expect(withFlag.filter((p) => p.type === "everyoneMention").map((p) => p.text)).toEqual(["@all", "@everyone"]);
  expect(withFlag.map((p) => (p.type === "mention" ? p.fallbackText : p.text)).join("")).toBe("Hi @all, user@all.com @all.com @allergy @everyone2 @everyone!");

  // Numeric regex does not backtrack inside email/domain tokens, @123@g.us.com stays plain, and hello @all.com renders no link.
  expect(splitMessageContent("@123@example.com @•••", [{ jid: "999@lid", name: "Bob" }])).toEqual([
    { type: "text", text: "@123@example.com " },
    { type: "mention", target: { jid: "999@lid", name: "Bob" }, fallbackText: "@•••" },
  ]);
  expect(splitMessageContent("@123@g.us.com", [{ jid: "999@lid", name: "Bob" }], undefined, undefined, {
    groupMentions: [{ groupJid: "123@g.us", groupSubject: "Team" }],
  })).toEqual([{ type: "text", text: "@123@g.us.com" }]);
  const noLinkHtml = renderToStaticMarkup(<MessageText value="hello @all.com" mentionsEveryone onOpenMention={() => {}} />);
  expect(noLinkHtml).not.toContain("<a ");
  expect(noLinkHtml.replace(/<[^>]+>/g, "")).toBe("hello @all.com");
});
test("member group mentions open the group while non-members and group JIDs never route to direct contacts", () => {
  const chats = [
    { id: "member@g.us", group: true, groupName: "Members", unreadCount: 2, isMember: true } as Chat,
    { id: "left@g.us", group: true, groupName: "Left", unreadCount: 0, isMember: false } as Chat,
  ];
  expect(resolveMentionNavigation("member@g.us", chats, undefined, () => undefined)).toEqual({ chatId: "member@g.us", page: 0, unreadCount: 2 });
  expect(resolveMentionNavigation("left@g.us", chats, undefined, () => undefined)).toBeNull();
  expect(resolveMentionNavigation("unknown@g.us", chats, undefined, () => undefined)).toBeNull();
  expect(resolveMentions(["member@g.us"], [], () => ({ id: "member@g.us", displayName: "Wrong Direct", contactAvatar: "", statusMessage: "" }))).toEqual([]);

  let opened = "";
  const html = renderToStaticMarkup(
    <MessageText
      value="@member@g.us and @unknown@g.us and @everyone"
      groupMentions={[{ groupJid: "member@g.us", groupSubject: "Members" }, { groupJid: "unknown@g.us", groupSubject: "External" }]}
      mentionsEveryone
      resolveGroupMention={(jid) => resolveGroupMention(jid, chats)}
      onOpenMention={(jid) => { opened = jid; }}
    />,
  );
  expect(opened).toBe("");
  expect(html).toContain('aria-label="Open group Members"');
  expect(html).not.toContain("Open group External");
  expect(html).not.toContain("Open chat with");
  expect(html).toContain(">@External</span>");
  expect(html).toContain(">@everyone</span>");
});
test("styles can nest and editing preserves markers", () => {
  expect(renderFmt("*_~done~_*")).toContain("<strong><em><s>done</s></em></strong>"); expect(renderFmt("*hi*", true).replace(/<[^>]+>/g, "")).toBe("*hi*"); expect(renderFmt("*hi*").replace(/<[^>]+>/g, "")).toBe("hi");
});
test("code stays literal, including multiline monospace", () => { expect(renderFmt("`*a*`")).toContain(">*a*</code>"); expect(renderFmt("```*a*\n_b_```")).toContain("<code>*a*\n_b_</code>"); });
test("lists and block quotes are line anchored", () => {
  const html = renderFmt("- a\n* b\n1. c\n> d\nx > y");
  expect(html).toContain("• a"); expect(html).toContain("• b"); expect(html).toContain("1. c"); expect(html).toContain("border-l-4"); expect(html).toContain("x &gt; y");
});
test("unmatched and doubled delimiters remain visible", () => { for (const t of ["*open", "**bold**", "__italic__", "an_id_here", "~ space ~"]) expect(renderFmt(t).replace(/<[^>]+>/g, "")).toBe(t); });
test("editor styles use original character offsets across lines, emoji, and nested markers", () => {
  const text = "👋 *_Hello_*\n> ~old~\n```*literal*\ncode```\n- `test`", styles: string[] = [];
  composerMarks(text).between(0, text.length, (from, to, mark) => { styles.push(mark.spec.class + ":" + text.slice(from, to)); });
  expect(styles).toContain("font-bold:_Hello_"); expect(styles).toContain("italic:Hello"); expect(styles).toContain("line-through:old");
  expect(styles).toContain("font-mono:*literal*\ncode"); expect(styles).toContain("text-white/40:- "); expect(styles).toContain("font-mono rounded bg-black/25:test"); expect(styles).not.toContain("font-bold:literal");
});
test("finds a shortcode at the caret and includes the suffix when editing it", () => {
  expect(getEmojiShortcode("👋 :smile: again", 6)).toEqual({ query: "sm", closed: false, start: 3, end: 10 });
  expect(getEmojiShortcode("say :+1:", 8)).toEqual({ query: "+1", closed: true, start: 4, end: 8 });
});
test("leaves URLs, timestamps and ordinary colon punctuation alone", () => { for (const t of ["https://example.com", "12:30", "word:smile", "note: ", ":"]) expect(getEmojiShortcode(t, t.length)).toBeNull(); });
test("ranks exact matches first and resolves aliases to Unicode", async () => {
  expect(searchEmojiShortcodes("smile")[0]).toEqual({ shortcode: "smile", native: "😄" }); expect(searchEmojiShortcodes("thumbsup")).toEqual([{ shortcode: "thumbsup", native: "👍" }]);
  expect(findEmojiByShortcode("+1")).toBe("👍"); expect(findEmojiByShortcode("constructor")).toBeUndefined();
  const { default: fullEmojiData } = await import("@emoji-mart/data/sets/15/native.json");
  for (const [id, entry] of Object.entries(fullEmojiData.emojis)) {
    expect(findEmojiByShortcode(id)).toBe(entry.skins[0].native);
  }
  for (const [alias, target] of Object.entries(fullEmojiData.aliases)) {
    expect(findEmojiByShortcode(alias)).toBe(fullEmojiData.emojis[target as keyof typeof fullEmojiData.emojis].skins[0].native);
  }
});

const maya = { jid: "123@lid", name: "Maya Rao" }, sam = { jid: "456@s.whatsapp.net", name: "Sam" };
test("member search excludes self and handles names and phone numbers", () => {
  const members = groupMembers({ "123@lid": { id: maya.jid, displayName: maya.name, phone: "+91 12345", contactAvatar: "", statusMessage: "" }, "456@s.whatsapp.net": undefined }, "456:1@s.whatsapp.net");
  expect(members).toHaveLength(1); expect(searchMembers(members, "rao")[0].jid).toBe(maya.jid); expect(searchMembers(members, "9112")[0].jid).toBe(maya.jid);
  expect(mentionQuery("hello@site", 10, [])).toBeNull(); expect(mentionQuery("Hi @Ma", 6, [])).toEqual({ from: 3, to: 6, query: "ma" });
});
test("selected mentions follow edits and serialize in document order", () => {
  let state = EditorState.create({ extensions: mentionField });
  state = state.update(selectMember(state, 0, 0, maya)).state;
  state = state.update(selectMember(state, 0, 0, sam)).state;
  state = state.update({ changes: { from: 0, insert: "Hi " } }).state;
  const serialize = () => serializeMentions(state.doc.toString(), state.field(mentionField));
  expect(serialize()).toEqual({ text: "Hi @456 @123", mentionedJids: [sam.jid, maya.jid] });
  state = state.update({ changes: { from: 5, to: 6, insert: "i" } }).state;
  expect(serialize()).toEqual({ text: "Hi @Sim @123", mentionedJids: [maya.jid] });
  expect(mentionQuery("@Maya Rao", 9, [{ from: 0, to: 9, jid: maya.jid }])).toBeNull();
});
test("group info and header show the resolved name even without raw name fields", () => {
  const member = { id: "42@lid", displayName: "Resolved member", phone: "123", contactAvatar: "", statusMessage: "" }, group = { name: "Test group", avatar: "", contacts: { [member.id]: member } };
  expect(renderToStaticMarkup(<CurrentChatContext.Provider value={{ group, contact: null } as ContextType<typeof CurrentChatContext>}><ContactHeader infoOpen onToggleInfo={() => {}} /></CurrentChatContext.Provider>)).toContain(member.displayName);
  expect(renderToStaticMarkup(<ChatsContext.Provider value={{ chats: { complete: [] } } as unknown as ContextType<typeof ChatsContext>}><ChatInfoPanel chatId="group" contact={null} group={group} messages={[]} userId="me" /></ChatsContext.Provider>)).toContain(member.displayName);
});

test("browser upload preserves the file and sends its token, caption and reply", async () => {
  const requests: Request[] = [];
  globalThis.fetch = (async (input, init) => { requests.push(new Request(input, init)); return Response.json({ id: "staged" }); }) as typeof fetch;
  await sendBackendAttachment("chat", new File([png], "pixel.png"), "caption", "reply");
  const file = (await requests[0].formData()).get("file") as File;
  expect(file.name).toBe("pixel.png"); expect(new Uint8Array(await file.arrayBuffer())).toEqual(png);
  expect(await requests[1].json()).toEqual({ mediaId: "staged", text: "caption", replyToId: "reply" });
});
test("preview encodes identifiers and enforces the size limit", async () => {
  let url = "";
  globalThis.fetch = (async (input) => { url = String(input); return new Response(png, { headers: { "Content-Length": "33554433" } }); }) as typeof fetch;
  await fetchAttachment("a+b", "a/b", true);
  expect(url).toEndWith("/api/media/a%2Fb?chatId=a%2Bb&preview=metadata");
  await expect(previewBytes("chat", "large")).rejects.toThrow("32 MiB");
});
test("ZIP keeps duplicate files, isolates traversal names and reports retrieval failures", async () => {
  globalThis.fetch = (async (input) => (String(input).includes("/missing?") ? Response.json({ error: "expired" }, { status: 502 }) : new Response(png))) as typeof fetch;
  const progress: Result[] = [], archives: Blob[] = [];
  const results = await saveZip("chat", [{ messageId: "1", filename: "photo.png" }, { messageId: "missing", filename: "lost.png" }, { messageId: "2", filename: "photo.png" }, { messageId: "3", filename: "../photo.png" }], (r) => progress.push(r), (b) => archives.push(b));
  expect(progress).toEqual(results); expect(results[1].error).toContain("expired"); expect(archives).toHaveLength(1);
  const entries = unzipSync(new Uint8Array(await archives[0].arrayBuffer()));
  expect(Object.keys(entries)).toEqual(["photo.png", "2-photo.png", ".._photo.png"]);
  for (const entry of Object.values(entries)) expect(entry).toEqual(png);
});

test("selection toggles without duplicating messages and enforces the picker limit", () => {
  let selected: string[] = [];
  for (let i = 0; i < 21; i++) selected = toggleID(selected, String(i), 20);
  expect(selected).toHaveLength(20); expect(selected).not.toContain("20");
  expect(toggleID(toggleID(selected, "1", 20), "20", 20)).toContain("20"); expect(toggleID(["m"], "m")).toEqual([]);
});
test("pending, unavailable and unsupported messages cannot be forwarded", () => {
  const text = { message: "hi" } as Message;
  expect(canForward(text)).toBe(true); expect(canForward({ ...text, change: "revoke" })).toBe(false); expect(canForward({ ...text, pending: true })).toBe(false);
  expect(canForward({ ...text, mediaType: "image" })).toBe(false); expect(canForward({ ...text, mediaType: "poll", attachmentName: "poll" })).toBe(false);
  expect(canForward({ ...text, mediaType: "sticker", attachmentName: "sticker.webp" })).toBe(true);
});
test("recent chats precede contacts, deduplicating LIDs and excluding restricted groups", () => {
  const c = { id: "1@lid", phoneJid: "2@s.whatsapp.net", displayName: "Alex" } as Contact, other = { id: "3@s.whatsapp.net", displayName: "Jo" } as Contact;
  const rows = forwardRecipients([{ id: "1@lid" }, { id: "2@s.whatsapp.net" }, { id: "4@g.us", group: true, canSend: false }, { id: "5@g.us", group: true, canSend: true, groupName: "Team" }, { id: "status@broadcast" }] as Chat[], [other, c], (id) => (id === c.id || id === c.phoneJid ? c : undefined));
  expect(rows.map((r) => r.name)).toEqual(["Alex", "Team", "Jo"]);
});

const own: Message = { id: "a", timestamp: "2026-01-01T00:00:00Z", contactId: "self", isSentFromUser: true, message: "old" }, ownTime = Date.parse(String(own.timestamp));
test("edit and revoke actions respect ownership, content and time windows", () => {
  expect(canChange(own, "edit", ownTime + 14 * 60000)).toBe(true); expect(canChange(own, "edit", ownTime + 16 * 60000)).toBe(false);
  expect(canChange(own, "revoke", ownTime + 47 * 3600000)).toBe(true); expect(canChange(own, "revoke", ownTime + 49 * 3600000)).toBe(false);
  expect(canChange({ ...own, mediaType: "video" }, "edit", ownTime)).toBe(true); expect(canChange({ ...own, mediaType: "audio" }, "edit", ownTime)).toBe(false);
  for (const item of [{ ...own, pending: true }, { ...own, isSentFromUser: false }, { ...own, change: "revoke" as const }]) {
    expect(canChange(item, "edit", ownTime)).toBe(false); expect(canChange(item, "revoke", ownTime)).toBe(false);
  }
});
test("revision updates replace the original bubble and remove personal deletions", () => {
  const other = { ...own, id: "b" }, edited = mergeMessages([own, other], [{ ...own, change: "edit", message: "new" }]);
  expect(edited.map((m) => m.message)).toEqual(["new", "old"]);
  const revoked = mergeMessages(edited, [{ ...own, change: "revoke", message: "" }]);
  expect(revoked[0].change).toBe("revoke");
  expect(mergeMessages(revoked, [{ ...own, change: "delete" }])).toEqual([other]);
  expect(mergeMessages([], [{ ...own, change: "delete" }], true)).toEqual([]);
});

test("request revalidates GET responses with If-None-Match and reuses cached JSON on 304", async () => {
  const seenHeaders: (string | null)[] = [];
  let calls = 0;
  globalThis.fetch = (async (_input, init) => {
    calls++;
    seenHeaders.push(new Headers(init?.headers).get("If-None-Match"));
    if (calls === 1) return Response.json({ count: 1 }, { headers: { ETag: '"v1"' } });
    if (calls === 2) return new Response(null, { status: 304, headers: { ETag: '"v1"' } });
    return Response.json({ count: 2 }, { headers: { ETag: '"v2"' } });
  }) as typeof fetch;
  expect(await request<{ count: number }>("/api/profile")).toEqual({ count: 1 });
  expect(await request<{ count: number }>("/api/profile")).toEqual({ count: 1 });
  expect(await request<{ count: number }>("/api/profile")).toEqual({ count: 2 });
  expect(seenHeaders).toEqual([null, '"v1"', '"v1"']);
});

test("attachment metadata batches concurrent requests per chat and reuses cached entries", async () => {
  const urls: string[] = [];
  globalThis.fetch = (async (input) => {
    urls.push(String(input));
    return Response.json({
      m1: { mime: "image/jpeg", size: 100, thumbnail: "YQ==" },
      m2: { mime: "video/mp4", size: 200, thumbnail: "Yg==" },
    });
  }) as typeof fetch;

  const [a, b, aDup] = await Promise.all([
    loadAttachmentMetadata("chat@s.whatsapp.net", "m2"),
    loadAttachmentMetadata("chat@s.whatsapp.net", "m1"),
    loadAttachmentMetadata("chat@s.whatsapp.net", "m2"),
  ]);
  expect(urls).toHaveLength(1);
  expect(urls[0]).toEndWith("/api/media/metadata?chatId=chat%40s.whatsapp.net&id=m1&id=m2");
  expect(a).toEqual({ mime: "video/mp4", size: 200, thumbnail: "Yg==" });
  expect(b).toEqual({ mime: "image/jpeg", size: 100, thumbnail: "YQ==" });
  expect(aDup).toEqual(a);

  // Subsequent lookups hit the in-memory LRU cache without another network request.
  expect(await loadAttachmentMetadata("chat@s.whatsapp.net", "m1")).toEqual(b);
  expect(urls).toHaveLength(1);
});

test("previewBytes caches downloaded blobs and saveZip reuses cached previews", async () => {
  const calls: string[] = [];
  globalThis.fetch = (async (input) => {
    calls.push(String(input));
    return new Response(png);
  }) as typeof fetch;

  const first = await previewBytes("chat", "m1");
  const second = await previewBytes("chat", "m1");
  expect(calls).toHaveLength(1);
  expect(new Uint8Array(await first.arrayBuffer())).toEqual(png);
  expect(new Uint8Array(await second.arrayBuffer())).toEqual(png);

  const archives: Blob[] = [];
  await saveZip("chat", [{ messageId: "m1", filename: "cached.png" }], () => {}, (b) => archives.push(b));
  expect(calls).toHaveLength(1);
  expect(archives).toHaveLength(1);
});
