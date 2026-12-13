"use client";

import { createContext, PropsWithChildren, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";

const API_BASE = "http://localhost:8090";

export type RealtimeNotification = {
  type: "message" | "receipt" | "chat" | "contact" | "sync" | "resync" | "connected";
  chatId?: string;
  messageIds?: string[];
  clientSendId?: string;
  progress?: number;
  syncType?: string;
  syncState?: "running" | "completed" | "disconnected" | "logged_out" | "reset";
  metrics?: { processed: number; elapsedSeconds: number; messagesPerSecond: number };
};

type RealtimeContextValue = {
  connected: boolean;
  historySync: RealtimeNotification | null;
  subscribe: (listener: (event: RealtimeNotification) => void) => () => void;
};

export const RealtimeContext = createContext<RealtimeContextValue | undefined>(undefined);

export function useRealtime() {
  const value = useContext(RealtimeContext);
  if (!value) throw new Error("useRealtime must be used within a RealtimeProvider");
  return value;
}

export default function RealtimeProvider({ children }: PropsWithChildren) {
  const [connected, setConnected] = useState(false);
  const [historySync, setHistorySync] = useState<RealtimeNotification | null>(null);
  const listenersRef = useRef(new Set<(event: RealtimeNotification) => void>());

  const subscribe = useCallback((listener: (event: RealtimeNotification) => void) => {
    listenersRef.current.add(listener);
    return () => {
      listenersRef.current.delete(listener);
    };
  }, []);

  useEffect(() => {
    if (typeof EventSource === "undefined") return;
    const source = new EventSource(`${API_BASE}/api/events`);
    const active = new Map<string, RealtimeNotification>();
    let completion: ReturnType<typeof setTimeout> | undefined;
    const reset = () => {
      clearTimeout(completion);
      active.clear();
      setHistorySync(null);
    };
    const notify = (event: RealtimeNotification) => {
      if (event.syncState === "reset") reset();
      if (event.type === "sync" && event.syncType) {
        clearTimeout(completion);
        const done = event.syncState === "completed" || (event.progress ?? 0) >= 100;
        if (done || event.syncState === "disconnected" || event.syncState === "logged_out") {
          active.delete(event.syncType);
        } else {
          active.set(event.syncType, event);
        }
        // Show one real stream at a time. Different imports have unrelated totals.
        const current = active.get("offline") ?? active.values().next().value;
        if (current) setHistorySync(current);
        else if (done) {
          setHistorySync({ ...event, syncState: "completed" });
          completion = setTimeout(() => setHistorySync(null), 2500);
        } else setHistorySync(null);
      }
      for (const listener of listenersRef.current) listener(event);
    };

    source.onopen = () => {
      setConnected(true);
      notify({ type: "connected" });
    };
    source.onerror = () => {
      reset();
      setConnected(false);
    };

    const eventTypes: RealtimeNotification["type"][] = ["message", "receipt", "chat", "contact", "sync", "resync"];
    const handlers = eventTypes.map((type) => {
      const handler = (message: Event) => {
        try {
          const payload = JSON.parse((message as MessageEvent<string>).data) as RealtimeNotification;
          notify({ ...payload, type });
        } catch {
          // Ignore malformed events without taking down the stream.
        }
      };
      source.addEventListener(type, handler);
      return [type, handler] as const;
    });

    return () => {
      clearTimeout(completion);
      source.close();
      for (const [type, handler] of handlers) source.removeEventListener(type, handler);
    };
  }, []);

  const value = useMemo(() => ({ connected, historySync, subscribe }), [connected, historySync, subscribe]);
  return <RealtimeContext.Provider value={value}>{children}</RealtimeContext.Provider>;
}
