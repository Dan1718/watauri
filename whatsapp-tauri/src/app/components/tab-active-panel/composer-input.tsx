import { type KeyboardEvent as ReactKeyboardEvent, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { emojiData, findEmojiByShortcode, getEmojiShortcode, searchEmojiShortcodes } from "./composer-emoji";

function EmojiPicker({ id, onSelect, onDismiss }: {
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
      className="absolute -right-2 bottom-full z-20 mb-2 w-[328px] max-w-[calc(100%+2.75rem)] rounded-xl bg-[#151617] shadow-xl"
    >
      {failed ? <p role="status" className="p-3 text-sm text-white">Couldn’t load the emoji picker.</p> : null}
      <div ref={container} />
    </div>
  );
}

export default function ComposerInput({
  value,
  onChange,
  readOnly = false,
}: {
  value: string;
  readOnly?: boolean;
  onChange: (text: string) => void;
}) {
  const id = useId();
  const input = useRef<HTMLInputElement>(null);
  const wrapper = useRef<HTMLDivElement>(null);
  const selection = useRef({ start: value.length, end: value.length });
  const pendingCaret = useRef<number | null>(null);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [focused, setFocused] = useState(false);
  const [composing, setComposing] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const [caret, setCaret] = useState<number | null>(null);
  const [active, setActive] = useState(0);

  useLayoutEffect(() => {
    input.current?.focus();
  }, []);

  useLayoutEffect(() => {
    if (pendingCaret.current === null) return;
    input.current?.setSelectionRange(pendingCaret.current, pendingCaret.current);
    pendingCaret.current = null;
  }, [value]);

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

  const token = focused && !composing && !pickerOpen && !dismissed && caret !== null
    ? getEmojiShortcode(value, caret)
    : null;
  const suggestions = token && !token.closed ? searchEmojiShortcodes(token.query) : [];
  const selected = suggestions[active];
  const listId = `${id}-suggestions`;
  const pickerId = `${id}-picker`;

  function trackSelection(field: HTMLInputElement) {
    const start = field.selectionStart ?? field.value.length;
    const end = field.selectionEnd ?? start;
    selection.current = { start, end };
    setCaret(start === end ? start : null);
    setActive(0);
  }

  function insertEmoji(emoji: string, start: number, end: number, text = value) {
    if (readOnly) return;
    const next = text.slice(0, start) + emoji + text.slice(end);
    const position = start + emoji.length;
    setDismissed(true);
    setPickerOpen(false);
    input.current?.focus();
    selection.current = { start: position, end: position };
    setCaret(position);
    if (next === value) input.current?.setSelectionRange(position, position);
    else pendingCaret.current = position;
    onChange(next);
  }

  function dismissPicker() {
    setPickerOpen(false);
    input.current?.focus();
  }

  function handleKeyDown(event: ReactKeyboardEvent<HTMLInputElement>) {
    if (event.nativeEvent.isComposing || !token || !selected) return;

    switch (event.key) {
      case "ArrowDown":
      case "ArrowUp":
        event.preventDefault();
        setActive((active + (event.key === "ArrowDown" ? 1 : -1) + suggestions.length) % suggestions.length);
        break;
      case "Escape":
        event.preventDefault();
        setDismissed(true);
        break;
      case "Enter":
      case "Tab":
        if (event.shiftKey || event.ctrlKey || event.metaKey || event.altKey) return;
        event.preventDefault();
        insertEmoji(selected.native, token.start, token.end);
        break;
    }
  }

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
      <input
        ref={input}
        role="combobox"
        aria-label="Message"
        aria-autocomplete="list"
        aria-controls={selected ? listId : undefined}
        aria-expanded={Boolean(selected)}
        aria-activedescendant={selected ? `${listId}-${active}` : undefined}
        className="h-11 w-full rounded-full bg-[#242626] py-3 pl-4 pr-12 text-sm text-white caret-green-400 outline-none placeholder:text-white/60"
        placeholder="Type a message"
        value={value}
        readOnly={readOnly}
        onFocus={(event) => {
          setFocused(true);
          trackSelection(event.currentTarget);
        }}
        onBlur={() => setFocused(false)}
        onSelect={(event) => trackSelection(event.currentTarget)}
        onCompositionStart={() => setComposing(true)}
        onCompositionEnd={(event) => {
          setComposing(false);
          trackSelection(event.currentTarget);
        }}
        onKeyDown={handleKeyDown}
        onChange={(event) => {
          const field = event.currentTarget;
          trackSelection(field);
          setDismissed(false);
          const shortcode = !composing && field.selectionStart === field.selectionEnd
            ? getEmojiShortcode(field.value, field.selectionStart ?? field.value.length)
            : null;
          const emoji = shortcode?.closed ? findEmojiByShortcode(shortcode.query) : undefined;
          // Only convert a completed shortcode when the closing colon was just entered.
          if (shortcode && emoji && field.value.length === value.length + 1
            && field.value.slice(0, shortcode.end - 1) + field.value.slice(shortcode.end) === value) {
            insertEmoji(emoji, shortcode.start, shortcode.end, field.value);
          } else {
            onChange(field.value);
          }
        }}
      />
      <button
        type="button"
        aria-label={pickerOpen ? "Close emoji picker" : "Open emoji picker"}
        disabled={readOnly}
        aria-haspopup="dialog"
        aria-expanded={pickerOpen}
        aria-controls={pickerOpen ? pickerId : undefined}
        className={`absolute right-2 top-1/2 grid size-8 -translate-y-1/2 cursor-pointer place-items-center rounded-full hover:text-[#00a884] focus-visible:outline-[#00a884] ${pickerOpen ? "text-[#00a884]" : "text-[#8a8a92]"}`}
        onClick={() => {
          setDismissed(true);
          setPickerOpen(!pickerOpen);
          if (pickerOpen) input.current?.focus();
        }}
      >
        <span aria-hidden="true" className="material-symbols-outlined !text-[24px]">mood</span>
      </button>
      {pickerOpen ? (
        <EmojiPicker
          id={pickerId}
          onSelect={(emoji) => insertEmoji(emoji, selection.current.start, selection.current.end)}
          onDismiss={dismissPicker}
        />
      ) : null}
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
