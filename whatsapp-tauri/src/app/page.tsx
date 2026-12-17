"use client";

import dynamic from "next/dynamic";
import { useEffect, useState } from "react";
import { request } from "./backend";

const AuthenticatedShell = dynamic(() => import("./components/authenticated-shell"), { ssr: false, loading: () => <main className="h-full w-full bg-panel" /> });
const STEPS = ["1. Open WhatsApp on your phone", "2. Tap Menu or Settings and select Linked Devices", "3. Tap Link a device and scan this QR code"];
type AuthStatus = { status: string; qr: string; paired: boolean; error: string };

export default function Home() {
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [sseConnected, setSseConnected] = useState(false);
  const stopPolling = Boolean(auth?.paired) && sseConnected;

  useEffect(() => {
    if (stopPolling) return;
    let active = true, timer: ReturnType<typeof setTimeout>, pairingRequested = false;
    async function refresh() {
      let delay = 2000;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") {
        if (active) timer = setTimeout(() => void refresh(), delay);
        return;
      }
      try {
        const cur = await request<AuthStatus>("/api/auth/status");
        if (!active) return;
        if (cur.paired) pairingRequested = false;
        if (cur.status === "unauthenticated" && !pairingRequested) {
          const started = await request<AuthStatus>("/api/auth/start", { method: "POST" });
          pairingRequested = true;
          if (active) setAuth(started);
        } else setAuth(cur);
      } catch {
        delay = 1000;
        if (active) setAuth((prev) => ({ paired: prev?.paired ?? false, status: "waiting for backend", qr: "", error: "" }));
      } finally { if (active) timer = setTimeout(() => void refresh(), delay); }
    }
    const onVisibility = () => { if (document.visibilityState === "visible") { clearTimeout(timer); void refresh(); } };
    document.addEventListener("visibilitychange", onVisibility);
    void refresh();
    return () => { active = false; clearTimeout(timer); document.removeEventListener("visibilitychange", onVisibility); };
  }, [stopPolling]);

  if (!auth) return <main className="grid h-full place-items-center bg-panel text-white" role="status">Starting WaTauri…</main>;
  if (!auth.paired && auth.error) return <main className="grid h-full place-items-center bg-panel px-6 text-center text-white" role="status">{auth.error}</main>;
  if (auth.paired) return <AuthenticatedShell connectionStatus={auth.status} onAuthChange={setAuth} onRealtimeStateChange={setSseConnected} />;

  return (
    <main className="grid h-full w-full place-items-center overflow-y-auto bg-panel p-5 text-white">
      <section className="grid w-full max-w-4xl grid-cols-1 items-center gap-8 rounded-2xl border border-white/10 bg-rail p-6 md:grid-cols-[1fr_auto] md:p-12">
        <div className="space-y-8">
          <div><h1 className="text-[28px] font-normal">Link your WhatsApp account</h1><p className="mt-4 text-base text-secondary">Scan the QR code with your phone to use WhatsApp on this computer.</p></div>
          <ol className="space-y-5 text-white/85">{STEPS.map((step) => <li key={step}>{step}</li>)}</ol>
        </div>
        <div className="flex flex-col items-center gap-6">
          <div className="rounded-2xl bg-white p-4">
            {auth.qr
              /* eslint-disable-next-line @next/next/no-img-element */
              ? <img alt="QR Code" className="aspect-square w-56 max-w-full" src={auth.qr} />
              : <div className="flex aspect-square w-56 max-w-full items-center justify-center text-sm text-black/50">Loading QR...</div>}
          </div>
          <p className="text-sm text-secondary" role="status">{(auth.error || auth.status).replaceAll("_", " ")}</p>
        </div>
      </section>
    </main>
  );
}
