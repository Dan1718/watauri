import { expect, test } from "bun:test";
import { resolveChatContact } from "./message-identity";

const id = "42@lid";
const phoneJid = "123@s.whatsapp.net";
const empty = { contactAvatar: "", statusMessage: "" };

test("a saved phone alias beats a push-only LID even after contacts load late", () => {
  const participant = { id, phoneJid, pushName: "Profile", rank: 1 };
  expect(resolveChatContact(id, participant, () => undefined).displayName).toBe("Profile");
  const member = resolveChatContact(id, participant, (key) => key === phoneJid
    ? { ...empty, id: phoneJid, name: "Saved", displayName: "Saved" }
    : { ...empty, id, pushName: "Profile", displayName: "Profile" });
  expect(member).toMatchObject({ id, name: "Saved", displayName: "Saved", isSaved: true, rank: 1 });
});

test("a phone participant can resolve a push name through its LID", () => {
  const member = resolveChatContact(phoneJid, { id: phoneJid, lidJid: id }, (key) =>
    key === id ? { ...empty, id, pushName: "Profile", displayName: "Profile" } : undefined);
  expect(member.displayName).toBe("Profile");
});

test("participant names and phone fallbacks work without directory entries", () => {
  const lookup = () => undefined;
  expect(resolveChatContact(id, { id, name: "Saved", isSaved: true }, lookup).displayName).toBe("Saved");
  expect(resolveChatContact(id, { id, phoneJid }, lookup).displayName).toBe("+123");
  expect(resolveChatContact(id, undefined, lookup).displayName).toBe("Unknown contact");
});
