import { expect, test } from "bun:test";
import { EditorState } from "@codemirror/state";
import { groupMembers, mentionField, mentionQuery, searchMembers, selectMember, serializeMentions } from "./composer-mentions";

const maya = { jid: "123@lid", name: "Maya Rao" };
const sam = { jid: "456@s.whatsapp.net", name: "Sam" };

test("member search excludes self and handles names and phone numbers", () => {
  const members = groupMembers({
    "123@lid": { id: maya.jid, displayName: maya.name, phone: "+91 12345", contactAvatar: "", statusMessage: "" },
    "456@s.whatsapp.net": undefined,
  }, "456:1@s.whatsapp.net");
  expect(members).toHaveLength(1);
  expect(searchMembers(members, "rao")[0].jid).toBe(maya.jid);
  expect(searchMembers(members, "9112")[0].jid).toBe(maya.jid);
  expect(mentionQuery("hello@site", 10, [])).toBeNull();
  expect(mentionQuery("Hi @Ma", 6, [])).toEqual({ from: 3, to: 6, query: "ma" });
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
