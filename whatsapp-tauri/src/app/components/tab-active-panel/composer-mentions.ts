import { StateEffect, StateField, type EditorState } from "@codemirror/state";
import { invertedEffects } from "@codemirror/commands";
import { Decoration, EditorView } from "@codemirror/view";
import type { CurrentChatContacts } from "../../context/current-chat-provider";
import { normalizeJid, resolveContactDisplayName } from "../../utils";

export type Mention = { from: number; to: number; jid: string };
type Member = { jid: string; name: string; phone?: string; avatar?: string };

export function groupMembers(contacts: CurrentChatContacts, self?: string) {
  const members = new Map<string, Member>();
  for (const [id, contact] of Object.entries(contacts)) {
    const jid = normalizeJid(id);
    if (!/^\d+@(lid|s\.whatsapp\.net)$/.test(jid)) continue;
    if (self && [jid, contact?.id, contact?.lidJid, contact?.phoneJid].some(alias =>
      alias && normalizeJid(alias) === normalizeJid(self))) continue;
    const phone = contact?.phone || (contact?.phoneJid || (jid.endsWith("@s.whatsapp.net") ? jid : "")).split("@")[0];
    const name = contact?.displayName || resolveContactDisplayName({ jid, phoneNumber: phone });
    members.set(contact?.phoneJid || jid, { jid, name, phone, avatar: contact?.contactAvatar });
  }
  return Array.from(members.values()).sort((a, b) => a.name.localeCompare(b.name));
}

export function mentionQuery(text: string, caret: number, mentions: Mention[]) {
  const match = /(?:^|[\s([{*_~])@([\p{L}\p{N}\p{M}.'’+_-]*(?: [\p{L}\p{N}\p{M}.'’+_-]+)*)$/u.exec(text.slice(0, caret));
  if (!match) return null;
  const from = caret - match[1].length - 1;
  if (mentions.some(m => m.from <= from && m.to > from)) return null;
  const suffix = /^[\p{L}\p{N}\p{M}_-]*/u.exec(text.slice(caret))![0];
  return { from, to: caret + suffix.length, query: match[1].toLowerCase() };
}

export function searchMembers(members: Member[], query: string) {
  const digits = query.replace(/\D/g, "");
  return members.filter(m => m.name.toLowerCase().includes(query) ||
    (digits && /^[+\d -]+$/.test(query) && m.phone?.replace(/\D/g, "").includes(digits)));
}

const addMention = StateEffect.define<Mention>();
const restoreMentions = StateEffect.define<Mention[]>();
export const mentionField = StateField.define<Mention[]>({
  create: () => [],
  update(previous, tr) {
    // Edits inside a name turn it back into ordinary text. Never retag by display name.
    const next = tr.docChanged ? previous.flatMap(m => {
      let touched = false;
      tr.changes.iterChangedRanges((from, to) => {
        if (from < m.to && to > m.from) touched = true;
      });
      if (touched) return [];
      return [{ ...m, from: tr.changes.mapPos(m.from, 1), to: tr.changes.mapPos(m.to, -1) }];
    }) : previous;
    for (const effect of tr.effects) {
      if (effect.is(restoreMentions)) return effect.value;
      if (effect.is(addMention)) return [...next, effect.value].sort((a, b) => a.from - b.from);
    }
    return next;
  },
  provide: field => [
    EditorView.decorations.from(field, mentions => Decoration.set(mentions.map(({ from, to }) =>
      Decoration.mark({ class: "text-[#53bdeb] font-medium" }).range(from, to)))),
    invertedEffects.of(tr => tr.docChanged ? [restoreMentions.of(tr.startState.field(field))] : []),
  ],
});

export function selectMember(state: EditorState, from: number, to: number, member: Member) {
  const label = "@" + member.name;
  const insert = label + (/^\s/.test(state.sliceDoc(to, to + 1)) ? "" : " ");
  return {
    changes: { from, to, insert },
    selection: { anchor: from + insert.length },
    effects: addMention.of({ jid: member.jid, from, to: from + label.length }),
    scrollIntoView: true,
  };
}

export function serializeMentions(value: string, mentions: Mention[]) {
  let text = "";
  let start = 0;
  for (const m of mentions) {
    text += value.slice(start, m.from) + "@" + m.jid.split("@")[0];
    start = m.to;
  }
  return { text: (text + value.slice(start)).trim(), mentionedJids: mentions.map(m => m.jid) };
}
