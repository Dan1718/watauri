import { useCallback, useEffect, useState, type MutableRefObject } from "react";
import { useChatPollingActive } from "./use-chat-polling-active";
import { canReadConversation, visibleUnreadIds } from "../read-marking/viewport";

export function useViewportReadMarking(
  chatId: string,
  markVisibleMessagesRead: (chatId: string, ids: string[]) => void,
  enabled = true,
) {
  const [scroller, setScroller] = useState<HTMLElement | null>(null);
  const active = useChatPollingActive() && enabled;

  useEffect(() => {
    if (!scroller || !active) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const since = new Map<string, number>();
    const reset = () => {
      since.clear();
      clearTimeout(timer);
    };
    const schedule = () => {
      clearTimeout(timer);
      if (!canReadConversation(active, document.visibilityState, document.hasFocus())) return reset();
      const now = performance.now();
      const visible = new Set(visibleUnreadIds(scroller, window.innerWidth, window.innerHeight));
      for (const id of since.keys()) if (!visible.has(id)) since.delete(id);
      const ready: string[] = [];
      let delay = Infinity;
      for (const id of visible) {
        const start = since.get(id) ?? now;
        since.set(id, start);
        const remaining = 200 - (now - start);
        if (remaining <= 0) ready.push(id);
        else delay = Math.min(delay, remaining);
      }
      if (delay < Infinity) timer = setTimeout(schedule, Math.ceil(delay));
      if (ready.length) markVisibleMessagesRead(chatId, ready);
    };
    const observer = new MutationObserver(schedule);
    observer.observe(scroller, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-unread-message-id", "style"] });
    const resize = new ResizeObserver(schedule);
    resize.observe(scroller);
    scroller.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("focus", schedule);
    window.addEventListener("blur", reset);
    window.addEventListener("resize", schedule);
    document.addEventListener("visibilitychange", schedule);
    // Retry failures and rows that became visible while a previous batch was in flight.
    const retry = setInterval(() => {
      schedule();
      if (!since.size && canReadConversation(active, document.visibilityState, document.hasFocus())) {
        markVisibleMessagesRead(chatId, []);
      }
    }, 1000);
    schedule();
    return () => {
      clearTimeout(timer);
      clearInterval(retry);
      observer.disconnect();
      resize.disconnect();
      scroller.removeEventListener("scroll", schedule);
      window.removeEventListener("focus", schedule);
      window.removeEventListener("blur", reset);
      window.removeEventListener("resize", schedule);
      document.removeEventListener("visibilitychange", schedule);
    };
  }, [active, chatId, markVisibleMessagesRead, scroller]);

  return useCallback((element: HTMLElement | Window | null) => {
    setScroller(element instanceof HTMLElement ? element : null);
  }, []);
}

export function useViewportScrollerRef(
  setScroller: (element: HTMLElement | Window | null) => void,
  scrollerRef: MutableRefObject<HTMLElement | null>,
) {
  return useCallback((element: HTMLElement | Window | null) => {
    scrollerRef.current = element instanceof HTMLElement ? element : null;
    setScroller(element);
  }, [scrollerRef, setScroller]);
}
