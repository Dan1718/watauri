import { history, historyKeymap, invertedEffects } from "@codemirror/commands";
import { Compartment, EditorState, Prec, StateEffect, StateField, Transaction, type Range } from "@codemirror/state";
import { Decoration, EditorView, keymap, placeholder, type DecorationSet } from "@codemirror/view";
import { SmileyIcon } from "@phosphor-icons/react";
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { CurrentChatContacts } from "../../context/current-chat-provider";
import { isImeEvent, isPlainKey, normalizeJid, resolveContactDisplayName } from "../../utils";
import { Profile } from "../ui";
import shortcodesData from "./emoji-shortcodes.json";
import { codeBlocks, inlineTokens, linePrefix } from "./message-text";

export function composerMarks(text: string) {
  const marks: Range<Decoration>[] = [];
  const mark = (from: number, to: number, cls: string) => { if (to > from) marks.push(Decoration.mark({ class: cls }).range(from, to)); };
  const pair = (s: number, e: number, sz: number, cls: string) => { mark(s, s + sz, "text-white/40"); mark(s + sz, e - sz, cls); mark(e - sz, e, "text-white/40"); };
  const inline = (line: string, offset: number, depth = 0) => {
    if (depth >= 3) return;
    for (const match of line.matchAll(inlineTokens)) {
      const [whole, code, delim, body] = match, start = offset + match.index;
      pair(start, start + whole.length, 1, code !== undefined ? "font-mono rounded bg-black/25" : delim === "*" ? "font-bold" : delim === "_" ? "italic" : "line-through");
      if (body) inline(body, start + 1, depth + 1);
    }
  };
  let offset = 0;
  text.split(codeBlocks).forEach((chunk, i) => {
    if (i % 2) { pair(offset, offset + chunk.length, 3, "font-mono"); offset += chunk.length; return; }
    chunk.split("\n").forEach((line, j) => {
      if (j) offset++;
      const prefix = ((j || !i) && line.match(linePrefix)?.[0]) || "";
      mark(offset, offset + prefix.length, "text-white/40");
      if (prefix === "> ") mark(offset, offset + line.length, "border-l-4 border-emerald-400/70 pl-2 text-white/75");
      inline(line.slice(prefix.length), offset + prefix.length);
      offset += line.length;
    });
  });
  return Decoration.set(marks, true);
}

const formatting = StateField.define<DecorationSet>({
  create: (s) => composerMarks(s.doc.toString()), update: (marks, tr) => (tr.docChanged ? composerMarks(tr.newDoc.toString()) : marks),
  provide: (field) => EditorView.decorations.from(field),
});
const composerTheme = EditorView.theme({
  "&": { color: "white", fontSize: "15px", minHeight: "44px" }, "&.cm-focused": { outline: "none" },
  ".cm-scroller": { fontFamily: "inherit", lineHeight: "24px", maxHeight: "160px", overflow: "auto" },
  ".cm-content": { padding: "10px 0", caretColor: "#fff" }, ".cm-line": { padding: "0" }, ".cm-placeholder": { color: "#a1a1aa" },
});

export const toggleStyle = (marker: string) => (view: EditorView) => {
  const { doc, selection: { main: { from, to } }, readOnly } = view.state;
  if (readOnly || from === to) return false;
  const wrapped = from >= marker.length && doc.sliceString(from - marker.length, from) === marker && doc.sliceString(to, to + marker.length) === marker;
  const delta = wrapped ? -marker.length : marker.length;
  view.dispatch({ changes: wrapped ? [{ from: from + delta, to: from }, { from: to, to: to - delta }] : [{ from, insert: marker }, { from: to, insert: marker }], selection: { anchor: from + delta, head: to + delta }, userEvent: "input.format" });
  return true;
};

const emojis: Record<string, string | undefined> = shortcodesData.emojis;
const aliases: Record<string, string | undefined> = shortcodesData.aliases;
const shortcodes = [...Object.keys(emojis), ...Object.keys(aliases)];

export function getEmojiShortcode(text: string, caret: number) {
  const match = /(?:^|\s):([a-z\d_+-]+)(:?)$/i.exec(text.slice(0, caret));
  if (!match) return null;
  const end = caret + (/^[a-z\d_+-]*:?/i.exec(text.slice(caret))?.[0].length ?? 0);
  return { query: match[1].toLowerCase(), closed: Boolean(match[2]), start: caret - match[1].length - 1 - match[2].length, end: match[2] ? caret : end };
}

export function findEmojiByShortcode(shortcode: string) {
  const id = Object.hasOwn(aliases, shortcode) ? aliases[shortcode] : shortcode;
  return id && Object.hasOwn(emojis, id) ? emojis[id] : undefined;
}

export function searchEmojiShortcodes(query: string) {
  const matches = shortcodes.filter((s) => s.startsWith(query));
  if (matches.includes(query)) { matches.splice(matches.indexOf(query), 1); matches.unshift(query); }
  const seen = new Set<string>(), out = [];
  for (const shortcode of matches) {
    const native = findEmojiByShortcode(shortcode);
    if (!native || seen.has(native)) continue;
    seen.add(native); out.push({ shortcode, native });
    if (out.length === 6) break;
  }
  return out;
}

export type Mention = { from: number; to: number; jid: string };
type Member = { jid: string; name: string; phone?: string; avatar?: string };

export function groupMembers(contacts: CurrentChatContacts, self?: string) {
  const members = new Map<string, Member>();
  for (const [id, c] of Object.entries(contacts)) {
    const jid = normalizeJid(id);
    if (!/^\d+@(lid|s\.whatsapp\.net)$/.test(jid) || (self && [jid, c?.id, c?.lidJid, c?.phoneJid].some((a) => a && normalizeJid(a) === normalizeJid(self)))) continue;
    const phone = c?.phone || (c?.phoneJid || (jid.endsWith("@s.whatsapp.net") ? jid : "")).split("@")[0];
    members.set(c?.phoneJid || jid, { jid, name: c?.displayName || resolveContactDisplayName({ jid, phoneNumber: phone }), phone, avatar: c?.contactAvatar });
  }
  return Array.from(members.values()).sort((a, b) => a.name.localeCompare(b.name));
}

export function mentionQuery(text: string, caret: number, mentions: Mention[]) {
  const match = /(?:^|[\s([{*_~])@([\p{L}\p{N}\p{M}.'’+_-]*(?: [\p{L}\p{N}\p{M}.'’+_-]+)*)$/u.exec(text.slice(0, caret));
  if (!match) return null;
  const from = caret - match[1].length - 1;
  return mentions.some((m) => m.from <= from && m.to > from) ? null : { from, to: caret + /^[\p{L}\p{N}\p{M}_-]*/u.exec(text.slice(caret))![0].length, query: match[1].toLowerCase() };
}

export const searchMembers = (members: Member[], query: string) => {
  const digits = query.replace(/\D/g, "");
  return members.filter((m) => m.name.toLowerCase().includes(query) || (digits && /^[+\d -]+$/.test(query) && m.phone?.replace(/\D/g, "").includes(digits)));
};

const addMention = StateEffect.define<Mention>(), restoreMentions = StateEffect.define<Mention[]>();
export const mentionField = StateField.define<Mention[]>({
  create: () => [],
  update(prev, tr) {
    const next = tr.docChanged ? prev.flatMap((m) => {
      let touched = false;
      tr.changes.iterChangedRanges((from, to) => { if (from < m.to && to > m.from) touched = true; });
      return touched ? [] : [{ ...m, from: tr.changes.mapPos(m.from, 1), to: tr.changes.mapPos(m.to, -1) }];
    }) : prev;
    for (const e of tr.effects) { if (e.is(restoreMentions)) return e.value; if (e.is(addMention)) return [...next, e.value].sort((a, b) => a.from - b.from); }
    return next;
  },
  provide: (field) => [
    EditorView.decorations.from(field, (ms) => Decoration.set(ms.map(({ from, to }) => Decoration.mark({ class: "text-[#53bdeb] font-medium" }).range(from, to)))),
    invertedEffects.of((tr) => (tr.docChanged ? [restoreMentions.of(tr.startState.field(field))] : [])),
  ],
});

export function selectMember(state: EditorState, from: number, to: number, member: Member) {
  const label = "@" + member.name, insert = label + (/^\s/.test(state.sliceDoc(to, to + 1)) ? "" : " ");
  return { changes: { from, to, insert }, selection: { anchor: from + insert.length }, effects: addMention.of({ jid: member.jid, from, to: from + label.length }), scrollIntoView: true };
}

export function serializeMentions(value: string, mentions: Mention[]) {
  let text = "", start = 0;
  for (const m of mentions) { text += value.slice(start, m.from) + "@" + m.jid.split("@")[0]; start = m.to; }
  return { text: (text + value.slice(start)).trim(), mentionedJids: mentions.map((m) => m.jid) };
}

export function EmojiPicker({ id, onSelect, onDismiss, inline }: { inline?: boolean; id: string; onSelect: (emoji: string) => void; onDismiss: () => void }) {
  const container = useRef<HTMLDivElement>(null), [failed, setFailed] = useState(false), callbacks = useRef({ onSelect, onDismiss });
  callbacks.current = { onSelect, onDismiss };
  useEffect(() => {
    const parent = container.current;
    if (!parent) return;
    let disposed = false;
    void Promise.all([import("emoji-mart"), import("@emoji-mart/data/sets/15/native.json")]).then(([{ Picker }, { default: data }]) => {
      if (disposed) return;
      const picker = new Picker({ data, set: "native", theme: "dark", autoFocus: true, skinTonePosition: "search", onEmojiSelect: ({ native }: { native: string }) => callbacks.current.onSelect(native) }) as unknown as HTMLElement;
      picker.style.cssText = "height: min(400px, calc(100dvh - 130px)); width: 100%; --rgb-accent: 0, 168, 132;";
      picker.shadowRoot?.addEventListener("keydown", (e) => { const ke = e as KeyboardEvent; if (ke.key === "Escape" && !isImeEvent(ke) && isPlainKey(ke)) { ke.preventDefault(); ke.stopPropagation(); callbacks.current.onDismiss(); } }, true);
      parent.appendChild(picker);
    }).catch(() => { if (!disposed) setFailed(true); });
    return () => { disposed = true; parent.replaceChildren(); };
  }, []);
  return (
    <div id={id} role="dialog" aria-label="Emoji picker" className={inline ? "w-full" : "absolute left-0 bottom-full z-20 mb-2 w-[352px] max-w-[calc(100%+2.75rem)] rounded-xl bg-[#151617] shadow-xl"}>
      {failed && <p role="status" className="p-3 text-sm text-white">Couldn’t load the emoji picker.</p>}<div ref={container} />
    </div>
  );
}

export default function ComposerInput({ value, onChange, members, self, readOnly = false }: { value: string; readOnly?: boolean; members?: CurrentChatContacts; self?: string; onChange: (text: string, mentions: Mention[]) => void }) {
  const id = useId(), empty = value === "", host = useRef<HTMLDivElement>(null), input = useRef<EditorView | null>(null);
  const editable = useRef(new Compartment()).current, makeState = useRef<() => EditorState>(() => EditorState.create());
  const wrapper = useRef<HTMLDivElement>(null), selection = useRef({ start: value.length, end: value.length });
  const [pickerOpen, setPickerOpen] = useState(false), [focused, setFocused] = useState(false), [composing, setComposing] = useState(false);
  const [dismissed, setDismissed] = useState(false), [caret, setCaret] = useState<number | null>(null), [active, setActive] = useState(0), [mentions, setMentions] = useState<Mention[]>([]);

  useEffect(() => {
    if (!pickerOpen) return;
    const closeOutside = (e: Event) => { if (!wrapper.current || !e.composedPath().includes(wrapper.current)) setPickerOpen(false); };
    document.addEventListener("pointerdown", closeOutside); document.addEventListener("focusin", closeOutside);
    return () => { document.removeEventListener("pointerdown", closeOutside); document.removeEventListener("focusin", closeOutside); };
  }, [pickerOpen]);

  const roster = useMemo(() => groupMembers(members ?? {}, self), [members, self]);
  const suggest = focused && !readOnly && !composing && !pickerOpen && !dismissed && caret !== null;
  const query = suggest && roster.length ? mentionQuery(value, caret, mentions) : null;
  const matches = query ? searchMembers(roster, query.query) : [], member = matches[active];
  const token = suggest && !query ? getEmojiShortcode(value, caret) : null;
  const suggestions = token && !token.closed ? searchEmojiShortcodes(token.query) : [], selected = suggestions[active];
  const listId = `${id}-suggestions`, pickerId = `${id}-picker`;

  const chooseMember = (i: number) => { const view = input.current; if (view && query && matches[i] && !readOnly) { view.dispatch(selectMember(view.state, query.from, query.to, matches[i])); view.focus(); } };
  const insertEmoji = (emoji: string, start: number, end: number) => {
    if (readOnly) return;
    setDismissed(true); setPickerOpen(false);
    input.current?.dispatch({ changes: { from: start, to: end, insert: emoji }, selection: { anchor: start + emoji.length }, scrollIntoView: true });
    input.current?.focus();
  };
  const dismissPicker = () => { setPickerOpen(false); input.current?.focus(); };
  const handleKeyDown = (event: KeyboardEvent) => {
    if (isImeEvent(event) || (!member && !selected) || !isPlainKey(event)) return;
    const count = member ? matches.length : suggestions.length;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") { event.preventDefault(); setActive((active + (event.key === "ArrowDown" ? 1 : -1) + count) % count); }
    else if (event.key === "Escape") { event.preventDefault(); setDismissed(true); }
    else if (event.key === "Enter" || event.key === "Tab") { event.preventDefault(); if (member) chooseMember(active); else if (token && selected) insertEmoji(selected.native, token.start, token.end); }
  };
  const callbacks = useRef({ onChange, handleKeyDown });
  callbacks.current = { onChange, handleKeyDown };

  useLayoutEffect(() => {
    const extensions = [
      history(), mentionField, formatting, composerTheme, EditorView.lineWrapping, placeholder("Type a message"), editable.of(EditorView.editable.of(true)),
      keymap.of([{ key: "Mod-b", run: toggleStyle("*") }, { key: "Mod-i", run: toggleStyle("_") }, { key: "Mod-Shift-x", run: toggleStyle("~") }, { key: "Mod-Shift-m", run: toggleStyle("```") }, ...historyKeymap]),
      Prec.highest(EditorView.domEventHandlers({
        keydown(event, view) {
          if (isImeEvent(event) || view.composing) return false;
          callbacks.current.handleKeyDown(event);
          if (event.defaultPrevented) return true;
          if (event.key !== "Enter") return false;
          if (event.shiftKey) view.dispatch(view.state.replaceSelection("\n"), { scrollIntoView: true });
          else view.dom.closest("form")?.requestSubmit();
          return true;
        },
        compositionstart: () => setComposing(true), compositionend: () => setComposing(false),
      })),
      EditorState.transactionFilter.of((tr) => {
        if (!tr.isUserEvent("input.type") || tr.isUserEvent("input.type.compose") || tr.newDoc.length !== tr.startState.doc.length + 1 || !tr.newSelection.main.empty) return tr;
        const pos = tr.newSelection.main.head;
        if (tr.newDoc.sliceString(Math.max(0, pos - 1), pos) !== ":") return tr;
        const match = getEmojiShortcode(tr.newDoc.toString(), pos), emoji = match?.closed && findEmojiByShortcode(match.query);
        return match && emoji ? [tr, { sequential: true, changes: { from: match.start, to: match.end, insert: emoji }, selection: { anchor: match.start + emoji.length } }] : tr;
      }),
      EditorView.updateListener.of((update) => {
        if (update.focusChanged) setFocused(update.view.hasFocus);
        if (!update.docChanged && !update.selectionSet && !update.focusChanged) return;
        const { from, to } = update.state.selection.main;
        selection.current = { start: from, end: to }; setCaret(from === to ? from : null); setActive(0);
        if (update.docChanged) { setDismissed(false); const ranges = update.state.field(mentionField); setMentions(ranges); callbacks.current.onChange(update.state.doc.toString(), ranges); }
      }),
    ];
    makeState.current = () => EditorState.create({ extensions });
    const view = new EditorView({ parent: host.current!, state: makeState.current() });
    input.current = view; view.focus();
    return () => { input.current = null; view.destroy(); };
  }, [editable]);

  useLayoutEffect(() => {
    const view = input.current!;
    if (view.state.doc.toString() === value) return;
    if (!value) { const hadFocus = view.hasFocus; view.setState(makeState.current()); if (hadFocus) view.focus(); setMentions([]); selection.current = { start: 0, end: 0 }; setCaret(0); }
    else view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: value }, selection: { anchor: value.length }, annotations: Transaction.addToHistory.of(false) });
  }, [value]);
  useLayoutEffect(() => { input.current!.dispatch({ effects: editable.reconfigure([EditorView.editable.of(!readOnly), EditorState.readOnly.of(readOnly)]) }); }, [editable, readOnly, empty]);
  useLayoutEffect(() => {
    const field = input.current!.contentDOM, expanded = Boolean(selected || member);
    for (const [k, v] of [["data-composer", ""], ["role", "combobox"], ["aria-label", "Message"], ["aria-autocomplete", "list"], ["aria-expanded", String(expanded)]]) field.setAttribute(k, v);
    if (expanded) { document.getElementById(`${listId}-${active}`)?.scrollIntoView?.({ block: "nearest" }); field.setAttribute("aria-controls", listId); field.setAttribute("aria-activedescendant", `${listId}-${active}`); }
    else { field.removeAttribute("aria-controls"); field.removeAttribute("aria-activedescendant"); }
  });

  const listItems = member
    ? { label: "Group members", cls: "mb-3 max-h-64 max-w-96 border-white/5 bg-[#242626]", items: matches.map((p, i) => ({ key: p.jid, pad: "py-2", onSelect: () => chooseMember(i), body: <><Profile size="8" url={p.avatar} /><span className="min-w-0 flex-1 truncate">{p.name}</span>{p.phone && p.name.replace(/\D/g, "") !== p.phone.replace(/\D/g, "") && <span className="truncate text-xs text-white/60">{p.phone}</span>}</> })) }
    : selected && token
      ? { label: "Emoji suggestions", cls: "mb-2 max-w-80 border-white/10 bg-[#202223]", items: suggestions.map(({ shortcode, native }) => ({ key: shortcode, pad: "py-1.5", onSelect: () => insertEmoji(native, token.start, token.end), body: <><span className="text-xl" aria-hidden="true">{native}</span><span className="truncate">:{shortcode}:</span></> })) } : null;

  return (
    <div ref={wrapper} className="relative min-w-0 flex-1" onKeyDownCapture={(e) => { if (pickerOpen && e.key === "Escape" && !e.defaultPrevented && !isImeEvent(e.nativeEvent) && isPlainKey(e.nativeEvent)) { e.preventDefault(); e.stopPropagation(); dismissPicker(); } }}>
      <div ref={host} className="min-w-0 pl-12 pr-3" />
      <button type="button" aria-label={pickerOpen ? "Close emoji picker" : "Open emoji picker"} disabled={readOnly} aria-haspopup="dialog" aria-expanded={pickerOpen} aria-controls={pickerOpen ? pickerId : undefined}
        className={`absolute left-1 bottom-1.5 grid size-8 cursor-pointer place-items-center rounded-full hover:text-[#00a884] focus-visible:outline-[#00a884] ${pickerOpen ? "text-[#00a884]" : "text-white"}`}
        onClick={() => { setDismissed(true); setPickerOpen(!pickerOpen); if (pickerOpen) input.current?.focus(); }}><SmileyIcon size={22} /></button>
      {pickerOpen && <EmojiPicker id={pickerId} onSelect={(emoji) => insertEmoji(emoji, selection.current.start, selection.current.end)} onDismiss={dismissPicker} />}
      {listItems && (
        <ul id={listId} role="listbox" aria-label={listItems.label} className={`absolute bottom-full left-0 z-20 w-full overflow-y-auto rounded-xl border p-1.5 shadow-xl ${listItems.cls}`}>
          {listItems.items.map((item, i) => (
            <li key={item.key} id={`${listId}-${i}`} role="option" aria-selected={i === active} onMouseDown={(e) => e.preventDefault()} onMouseMove={() => setActive(i)} onMouseEnter={() => setActive(i)} onClick={item.onSelect}
              className={`flex cursor-pointer items-center gap-3 rounded-lg px-3 text-sm text-white ${item.pad} ${i === active ? "bg-white/10" : ""}`}>{item.body}</li>
          ))}
        </ul>
      )}
    </div>
  );
}
