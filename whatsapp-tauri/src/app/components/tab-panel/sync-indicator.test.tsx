import { expect, test } from "bun:test";
import { Window } from "happy-dom";
import { act } from "react";
import { createRoot } from "react-dom/client";
import RealtimeProvider from "../../context/realtime-provider";
import SyncIndicator from "./sync-indicator";

test("catch-up, concurrent history, completion and interruption in the sidebar", async () => {
  const browser = new Window();
  const events = new EventTarget();
  const globals = {
    window: browser, document: browser.document, IS_REACT_ACT_ENVIRONMENT: true,
    EventSource: class {
      addEventListener = events.addEventListener.bind(events);
      removeEventListener = events.removeEventListener.bind(events);
      close() {}
    },
  };
  const original = Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)] as const);
  Object.assign(globalThis, globals);
  const container = document.createElement("div");
  const root = createRoot(container);
  const emit = async (data: object) => {
    await act(async () => {
      events.dispatchEvent(new MessageEvent("sync", { data: JSON.stringify(data) }));
    });
  };
  try {
    await act(async () => root.render(<RealtimeProvider><SyncIndicator /></RealtimeProvider>));
    expect(container.textContent).toBe("");
    await emit({ syncType: "offline", syncState: "running", metrics: { processed: 87, messagesPerSecond: 17.4, elapsedSeconds: 65 } });
    expect(container.textContent).toContain("87 processed");
    expect(container.textContent).toContain("17.4 msg/s");
    expect(container.textContent).toContain("1m 5s");
    expect(container.querySelector('[role="progressbar"]')?.hasAttribute("aria-valuenow")).toBe(false);
    await emit({ syncType: "RECENT", progress: 42 });
    expect(container.textContent).toContain("Syncing messages");
    await emit({ syncType: "offline", syncState: "completed" });
    expect(container.textContent).toContain("42%");
    await emit({ syncType: "RECENT", progress: 100 });
    expect(container.textContent).toBe("Sync complete");
    await emit({ syncType: "offline", syncState: "running" });
    await emit({ syncType: "offline", syncState: "disconnected" });
    expect(container.textContent).toBe("");
  } finally {
    await act(async () => root.unmount());
    await browser.happyDOM.close();
    for (const [key, descriptor] of original) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else Reflect.deleteProperty(globalThis, key);
    }
  }
});
