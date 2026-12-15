import { groupMembers, mentionField, mentionQuery, searchMembers, selectMember, type Mention } from "./composer-mentions";
import type { CurrentChatContacts } from "../../context/current-chat-provider";
import Profile from "../profile";
import { SmileyIcon } from "@phosphor-icons/react";
import { Compartment, EditorState, Prec, Transaction } from "@codemirror/state";
import { EditorView, keymap, placeholder } from "@codemirror/view";
import { history, historyKeymap } from "@codemirror/commands";
import { composerTheme, formatting, resetDraft, toggleStyle } from "./composer-editor";
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { emojiData, findEmojiByShortcode, getEmojiShortcode, searchEmojiShortcodes } from "./composer-emoji";

export function EmojiPicker({ id, onSelect, onDismiss, inline }: {
  inline?: boolean;
  id: string;
  onSelect: (emoji: string) => void;
  onDismiss: () => void;
}) {
  const container = useRef<HTMLDivElement>(null);
  const [failed, setFailed] = useState(false);
  const callbacks = useRef({ onSelect, onDismiss });

  useLayoutEffect(() => {
    callbacks.current = { onSelect, onDismiss };
  }, [onSelect, onDismiss]);

  useEffect(() => {
    const parent = container.current;
    if (!parent) return;

    let disposed = false;
    void import("emoji-mart").then(({ Picker }) => {
      if (disposed) return;
      const picker = new Picker({
        data: emojiData,
        set: "native",
        theme: "dark",
        autoFocus: true,
        skinTonePosition: "search",
        onEmojiSelect: ({ native }: { native: string }) => callbacks.current.onSelect(native),
      }) as unknown as HTMLElement;
      picker.style.height = "min(400px, calc(100dvh - 130px))";
      picker.style.width = "100%";
      picker.style.setProperty("--rgb-accent", "0, 168, 132");
      picker.shadowRoot?.addEventListener("keydown", (nativeEvent) => {
        const event = nativeEvent as KeyboardEvent;
        if (event.key !== "Escape" || event.isComposing) return;
        event.preventDefault();
        event.stopPropagation();
        callbacks.current.onDismiss();
      }, true);
      parent.appendChild(picker);
    }).catch(() => {
      if (!disposed) setFailed(true);
    });

    return () => {
      disposed = true;
      parent.replaceChildren();
    };
  }, []);

  return (
    <div
      id={id}
      role="dialog"
      aria-label="Emoji picker"
      className={inline ? "w-full" : "absolute left-0 bottom-full z-20 mb-2 w-[328px] max-w-[calc(100%+2.75rem)] rounded-xl bg-[#151617] shadow-xl"}
    >
      {failed ? <p role="status" className="p-3 text-sm text-white">Couldn’t load the emoji picker.</p> : null}
      <div ref={container} />
    </div>
  );
}

export default function ComposerInput({
  value,
  onChange,
  members, self,
  readOnly = false,
}: {
  value: string;
  readOnly?: boolean;
  members?: CurrentChatContacts;
  self?: string;
  onChange: (text: string, mentions: Mention[]) => void;
}) {
  const id = useId();
  const empty = value === "";
  const host = useRef<HTMLDivElement>(null);
  const input = useRef<EditorView | null>(null);
  const editable = useRef(new Compartment()).current;
  const makeState = useRef<() => EditorState>(() => EditorState.create());
  const wrapper = useRef<HTMLDivElement>(null);
  const selection = useRef({ start: value.length, end: value.length });

  const [pickerOpen, setPickerOpen] = useState(false);
  const [focused, setFocused] = useState(false);
  const [composing, setComposing] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const [caret, setCaret] = useState<number | null>(null);
  const [active, setActive] = useState(0);
  const [mentions, setMentions] = useState<Mention[]>([]);

  useEffect(() => {
    if (!pickerOpen) return;
    const closeOutside = (event: Event) => {
      if (!wrapper.current || !event.composedPath().includes(wrapper.current)) setPickerOpen(false);
    };
    document.addEventListener("pointerdown", closeOutside);
    document.addEventListener("focusin", closeOutside);
    return () => {
      document.removeEventListener("pointerdown", closeOutside);
      document.removeEventListener("focusin", closeOutside);
    };
  }, [pickerOpen]);

  const roster = useMemo(() => groupMembers(members ?? {}, self), [members, self]);
  const suggest = focused && !readOnly && !composing && !pickerOpen && !dismissed && caret !== null;
  const query = suggest && roster.length ? mentionQuery(value, caret, mentions) : null;
  const matches = query ? searchMembers(roster, query.query) : [];
  const member = matches[active];
  const token = suggest && !query
    ? getEmojiShortcode(value, caret)
    : null;
  const suggestions = token && !token.closed ? searchEmojiShortcodes(token.query) : [];
  const selected = suggestions[active];
  const listId = `${id}-suggestions`;
  const pickerId = `${id}-picker`;

  function chooseMember(index: number) {
    const view = input.current;
    if (!view || !query || !matches[index] || readOnly) return;
    view.dispatch(selectMember(view.state, query.from, query.to, matches[index]));
    view.focus();
  }

  function insertEmoji(emoji: string, start: number, end: number) {
    if (readOnly) return;
    setDismissed(true);
    setPickerOpen(false);
    input.current?.dispatch({
      changes: { from: start, to: end, insert: emoji },
      selection: { anchor: start + emoji.length }, scrollIntoView: true,
    });
    input.current?.focus();
  }

  function dismissPicker() {
    setPickerOpen(false);
    input.current?.focus();
  }

  function handleKeyDown(event: KeyboardEvent) {
    if (event.isComposing || (!member && !selected)) return;
    const count = member ? matches.length : suggestions.length;

    switch (event.key) {
      case "ArrowDown":
      case "ArrowUp":
        if (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
        event.preventDefault();
        setActive((active + (event.key === "ArrowDown" ? 1 : -1) + count) % count);
        break;
      case "Escape":
        event.preventDefault();
        setDismissed(true);
        break;
      case "Enter":
      case "Tab":
        if (event.shiftKey || event.ctrlKey || event.metaKey || event.altKey) return;
        event.preventDefault();
        if (member) chooseMember(active);
        else if (token && selected) insertEmoji(selected.native, token.start, token.end);
        break;
    }
  }

  const callbacks = useRef({ onChange, handleKeyDown });
  useLayoutEffect(() => { callbacks.current = { onChange, handleKeyDown }; });

  useLayoutEffect(() => {
    const extensions = [
      history(), mentionField, formatting, composerTheme, EditorView.lineWrapping, placeholder("Type a message"),
      editable.of(EditorView.editable.of(true)),
      keymap.of([
        { key: "Mod-b", run: toggleStyle("*") },
        { key: "Mod-i", run: toggleStyle("_") },
        { key: "Mod-Shift-x", run: toggleStyle("~") },
        { key: "Mod-Shift-m", run: toggleStyle("```") },
        ...historyKeymap,
      ]),
      Prec.highest(EditorView.domEventHandlers({
        keydown(event, view) {
          if (event.isComposing || view.composing || event.keyCode === 229) return false;
          callbacks.current.handleKeyDown(event);
          if (event.defaultPrevented) return true;
          if (event.key !== "Enter") return false;
          if (event.shiftKey) view.dispatch(view.state.replaceSelection("\n"), { scrollIntoView: true });
          else view.dom.closest("form")?.requestSubmit();
          return true;
        },
        compositionstart() { setComposing(true); },
        compositionend() { setComposing(false); },
      })),
      EditorState.transactionFilter.of(tr => {
        if (!tr.isUserEvent("input.type") || tr.isUserEvent("input.type.compose") ||
          tr.newDoc.length !== tr.startState.doc.length + 1 || !tr.newSelection.main.empty) return tr;
        const pos = tr.newSelection.main.head;
        if (tr.newDoc.sliceString(Math.max(0, pos - 1), pos) !== ":") return tr;
        const match = getEmojiShortcode(tr.newDoc.toString(), pos);
        const emoji = match?.closed && findEmojiByShortcode(match.query);
        if (!match || !emoji) return tr;
        return [tr, { sequential: true, changes: { from: match.start, to: match.end, insert: emoji },
          selection: { anchor: match.start + emoji.length } }];
      }),
      EditorView.updateListener.of(update => {
        if (update.focusChanged) setFocused(update.view.hasFocus);
        if (!update.docChanged && !update.selectionSet && !update.focusChanged) return;
        const { from, to } = update.state.selection.main;
        selection.current = { start: from, end: to };
        setCaret(from === to ? from : null);
        setActive(0);
        if (update.docChanged) {
          setDismissed(false);
          const ranges = update.state.field(mentionField);
          setMentions(ranges);
          callbacks.current.onChange(update.state.doc.toString(), ranges);
        }
      }),
    ];
    makeState.current = () => EditorState.create({ extensions });
    const view = new EditorView({ parent: host.current!, state: makeState.current() });
    input.current = view;
    view.focus();
    return () => { input.current = null; view.destroy(); };
  }, [editable]);

  useLayoutEffect(() => {
    const view = input.current!;
    if (view.state.doc.toString() === value) return;
    if (!value) {
      resetDraft(view, makeState.current());
      setMentions([]);
      selection.current = { start: 0, end: 0 };
      setCaret(0);
    } else {
      view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: value },
        selection: { anchor: value.length }, annotations: Transaction.addToHistory.of(false) });
    }
  }, [value]);

  useLayoutEffect(() => {
    const view = input.current!;
    view.dispatch({ effects: editable.reconfigure([EditorView.editable.of(!readOnly), EditorState.readOnly.of(readOnly)]) });
  }, [editable, readOnly, empty]);

  useLayoutEffect(() => {
    const field = input.current!.contentDOM;
    field.setAttribute("data-composer", "");
    field.setAttribute("role", "combobox");
    field.setAttribute("aria-label", "Message");
    field.setAttribute("aria-autocomplete", "list");
    field.setAttribute("aria-expanded", String(Boolean(selected || member)));
    if (selected || member) {
      document.getElementById(`${listId}-${active}`)?.scrollIntoView?.({ block: "nearest" });
      field.setAttribute("aria-controls", listId);
      field.setAttribute("aria-activedescendant", `${listId}-${active}`);
    } else {
      field.removeAttribute("aria-controls");
      field.removeAttribute("aria-activedescendant");
    }
  });

  return (
    <div
      ref={wrapper}
      className="relative min-w-0 flex-1"
      onKeyDownCapture={(event) => {
        if (pickerOpen && event.key === "Escape" && !event.defaultPrevented) {
          event.preventDefault();
          event.stopPropagation();
          dismissPicker();
        }
      }}
    >
      <div ref={host} className="min-w-0 pl-12 pr-3" />
      <button
        type="button"
        aria-label={pickerOpen ? "Close emoji picker" : "Open emoji picker"}
        disabled={readOnly}
        aria-haspopup="dialog"
        aria-expanded={pickerOpen}
        aria-controls={pickerOpen ? pickerId : undefined}
        className={`absolute left-1 bottom-1.5 grid size-8 cursor-pointer place-items-center rounded-full hover:text-[#00a884] focus-visible:outline-[#00a884] ${pickerOpen ? "text-[#00a884]" : "text-white"}`}
        onClick={() => {
          setDismissed(true);
          setPickerOpen(!pickerOpen);
          if (pickerOpen) input.current?.focus();
        }}
      >
        <SmileyIcon size={22} />
      </button>
      {pickerOpen ? (
        <EmojiPicker
          id={pickerId}
          onSelect={(emoji) => insertEmoji(emoji, selection.current.start, selection.current.end)}
          onDismiss={dismissPicker}
        />
      ) : null}
      {member && <ul id={listId} role="listbox" aria-label="Group members"
        className="absolute bottom-full left-0 z-20 mb-3 max-h-64 w-full max-w-96 overflow-y-auto rounded-xl border border-white/5 bg-[#242626] p-1.5 shadow-xl">
        {matches.map((person, index) => (
          <li key={person.jid} id={`${listId}-${index}`} role="option" aria-selected={index === active}
            onMouseDown={event => event.preventDefault()} onMouseMove={() => setActive(index)}
            onClick={() => chooseMember(index)}
            className={`flex cursor-pointer items-center gap-3 rounded-lg px-3 py-2 text-sm text-white ${index === active ? "bg-white/10" : ""}`}>
            <Profile size="8" url={person.avatar} />
            <span className="min-w-0 flex-1 truncate">{person.name}</span>
            {person.phone && person.name.replace(/\D/g, "") !== person.phone.replace(/\D/g, "") &&
              <span className="truncate text-xs text-white/60">{person.phone}</span>}
          </li>
        ))}
      </ul>}
      {selected && token ? (
        <ul id={listId} role="listbox" aria-label="Emoji suggestions" className="absolute bottom-full left-0 z-20 mb-2 w-full max-w-80 rounded-xl border border-white/10 bg-[#202223] p-1.5 shadow-xl">
          {suggestions.map(({ shortcode, native }, index) => (
            <li
              key={shortcode}
              id={`${listId}-${index}`}
              role="option"
              aria-selected={index === active}
              onMouseDown={(event) => event.preventDefault()}
              onMouseEnter={() => setActive(index)}
              onClick={() => insertEmoji(native, token.start, token.end)}
              className={`flex cursor-pointer items-center gap-3 rounded-lg px-3 py-1.5 text-sm text-white ${index === active ? "bg-white/10" : ""}`}
            >
              <span className="text-xl" aria-hidden="true">{native}</span>
              <span className="truncate">:{shortcode}:</span>
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
}
