import { EditorState, StateField, type Range } from "@codemirror/state";
import { Decoration, EditorView, type DecorationSet } from "@codemirror/view";
import { codeBlocks, inlineTokens, linePrefix } from "./formatted-text";

export function composerMarks(text: string) {
  const marks: Range<Decoration>[] = [];
  function mark(from: number, to: number, className: string) {
    if (to > from) marks.push(Decoration.mark({ class: className }).range(from, to));
  }
  function pair(start: number, end: number, size: number, style: string) {
    mark(start, start + size, "text-white/40");
    mark(start + size, end - size, style);
    mark(end - size, end, "text-white/40");
  }
  function inline(line: string, offset: number, depth = 0) {
    if (depth >= 3) return;
    for (const match of line.matchAll(inlineTokens)) {
      const [whole, code, delimiter, body] = match;
      const start = offset + match.index;
      const style = code !== undefined ? "font-mono rounded bg-black/25" :
        delimiter === "*" ? "font-bold" : delimiter === "_" ? "italic" : "line-through";
      pair(start, start + whole.length, 1, style);
      if (body) inline(body, start + 1, depth + 1);
    }
  }
  let offset = 0;
  text.split(codeBlocks).forEach((chunk, i) => {
    if (i % 2) {
      pair(offset, offset + chunk.length, 3, "font-mono");
      offset += chunk.length;
      return;
    }
    chunk.split("\n").forEach((line, j) => {
      if (j) offset++;
      const prefix = (j || !i) && line.match(linePrefix)?.[0] || "";
      mark(offset, offset + prefix.length, "text-white/40");
      if (prefix === "> ") mark(offset, offset + line.length, "border-l-4 border-emerald-400/70 pl-2 text-white/75");
      inline(line.slice(prefix.length), offset + prefix.length);
      offset += line.length;
    });
  });
  return Decoration.set(marks, true);
}

export const formatting = StateField.define<DecorationSet>({
  create: state => composerMarks(state.doc.toString()),
  update: (marks, transaction) => transaction.docChanged ? composerMarks(transaction.newDoc.toString()) : marks,
  provide: field => EditorView.decorations.from(field),
});

export const composerTheme = EditorView.theme({
  "&": { color: "white", fontSize: "15px", minHeight: "44px" },
  "&.cm-focused": { outline: "none" },
  ".cm-scroller": { fontFamily: "inherit", lineHeight: "24px", maxHeight: "160px", overflow: "auto" },
  ".cm-content": { padding: "10px 0", caretColor: "#fff" },
  ".cm-line": { padding: "0" },
  ".cm-placeholder": { color: "#a1a1aa" },
});

// A send starts a fresh undo history so the next draft cannot restore sent text.
export function resetDraft(view: EditorView, state: EditorState) {
  const focused = view.hasFocus;
  view.setState(state);
  if (focused) view.focus();
}

export function toggleStyle(marker: string) {
  return (view: EditorView) => {
    const { doc, selection, readOnly } = view.state;
    const { from, to } = selection.main;
    if (readOnly || from === to) return false;
    const wrapped = from >= marker.length && doc.sliceString(from - marker.length, from) === marker &&
      doc.sliceString(to, to + marker.length) === marker;
    const delta = wrapped ? -marker.length : marker.length;
    view.dispatch({
      changes: wrapped
        ? [{ from: from + delta, to: from }, { from: to, to: to - delta }]
        : [{ from, insert: marker }, { from: to, insert: marker }],
      selection: { anchor: from + delta, head: to + delta },
      userEvent: "input.format",
    });
    return true;
  };
}
