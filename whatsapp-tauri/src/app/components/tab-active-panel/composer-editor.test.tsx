import { expect, test } from "bun:test";
import { act, useState } from "react";
import { createRoot } from "react-dom/client";
import { Window } from "happy-dom";
import { EditorView } from "@codemirror/view";
import { undo } from "@codemirror/commands";
import { MediaSelection } from "./media";
import ComposerInput from "./composer-input";
import { composerMarks, toggleStyle } from "./composer-editor";

test("editor styles use original character offsets across lines, emoji, and nested markers", () => {
  const text = "👋 *_Hello_*\n> ~old~\n```*literal*\ncode```\n- `test`";
  const styles: string[] = [];
  composerMarks(text).between(0, text.length, (from, to, mark) => {
    styles.push(mark.spec.class + ":" + text.slice(from, to));
  });
  expect(styles).toContain("font-bold:_Hello_");
  expect(styles).toContain("italic:Hello");
  expect(styles).toContain("line-through:old");
  expect(styles).toContain("font-mono:*literal*\ncode");
  expect(styles).toContain("text-white/40:- ");
  expect(styles).toContain("font-mono rounded bg-black/25:test");
  expect(styles).not.toContain("font-bold:literal");
});

test("the composer edits inline, inserts a line break, and clears undo history after send", async () => {
  await withRoot(async (root, host, dom) => {
    let sent = "";
    let ids: string[] = [];
    function Harness() {
      const [value, setValue] = useState("");
      return <form onSubmit={event => { event.preventDefault(); sent = value; setValue(""); }}>
        <ComposerInput value={value} members={{ "123@lid": { id: "123@lid", displayName: "Maya", contactAvatar: "", statusMessage: "" } }}
          onChange={(text, mentions) => { setValue(text); ids = mentions.map(m => m.jid); }} />
      </form>;
    }
    await act(async () => root.render(<Harness />));
    const field = host.querySelector<HTMLElement>("[data-composer]")!;
    const view = EditorView.findFromDOM(field)!;
    await act(async () => view.dispatch({ changes: { from: 0, insert: "*Hi*" }, selection: { anchor: 4 } }));
    expect(field.querySelector(".font-bold")?.textContent).toBe("Hi");
    expect(field.textContent).toBe("*Hi*");
    await act(async () => {
      view.dispatch({ selection: { anchor: 1, head: 3 } });
      toggleStyle("*")(view);
    });
    expect(field.textContent).toBe("Hi");
    await act(async () => {
      toggleStyle("*")(view);
      view.dispatch({ selection: { anchor: 4 } });
    });
    const enter = (shiftKey: boolean) => act(async () => {
      field.dispatchEvent(new dom.KeyboardEvent("keydown", { key: "Enter", shiftKey, bubbles: true, cancelable: true }) as unknown as KeyboardEvent);
    });
    await enter(true);
    expect(view.state.doc.toString()).toBe("*Hi*\n");
    await enter(false);
    expect(sent).toBe("*Hi*\n");
    expect(view.state.doc.length).toBe(0);
    expect(undo(view)).toBe(false);
    await act(async () => {
      view.focus();
      view.dispatch({ changes: { from: 0, insert: "@ma" }, selection: { anchor: 3 } });
    });
    expect(host.querySelector('[role="option"]')?.textContent).toContain("Maya");
    await enter(false);
    expect(view.state.doc.toString()).toBe("@Maya ");
    expect(ids).toEqual(["123@lid"]);
    expect(sent).toBe("*Hi*\n");
    await act(async () => { undo(view); });
    expect(ids).toEqual([]);
  });
});

test("media toolbar only appears after selection starts and closes on cancel", async () => {
  await withRoot(async (root, host) => {
    await act(async () => root.render(
      <MediaSelection chatId="a" header={start => <button onClick={start}>Start</button>}>
        <span>Chat</span>
      </MediaSelection>
    ));
    expect(host.textContent).toBe("StartChat");
    await act(async () => host.querySelector("button")!.click());
    expect(host.textContent).toContain("0 selected");
    const cancel = Array.from(host.querySelectorAll("button")).find(button => button.textContent === "Cancel")!;
    await act(async () => cancel.click());
    expect(host.textContent).toBe("StartChat");
  });
});

async function withRoot(run: (root: ReturnType<typeof createRoot>, host: HTMLElement, dom: Window) => Promise<void>) {
  const dom = new Window();
  const env = { window: dom, document: dom.document, HTMLElement: dom.HTMLElement,
    MutationObserver: dom.MutationObserver, ResizeObserver: dom.ResizeObserver,
    Node: dom.Node, Window: dom.Window, IS_REACT_ACT_ENVIRONMENT: true };
  const originals = Object.keys(env).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const);
  Object.assign(globalThis, env);
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await run(root, host, dom);
  } finally {
    await act(async () => root.unmount());
    await dom.happyDOM.close();
    for (const [key, descriptor] of originals) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else Reflect.deleteProperty(globalThis, key);
    }
  }
}
