"use client";

import dynamic from "next/dynamic";
import { useEffect, useState } from "react";

const AuthenticatedShell = dynamic(() => import("./components/authenticated-shell"), {
  ssr: false,
  loading: () => <main className="h-full w-full bg-panel" />,
});

const API_BASE = "http://localhost:8090";

type AuthStatusResponse = {
  status: string;
  qr: string;
  paired: boolean;
  error: string;
};

async function getAuthStatus(): Promise<AuthStatusResponse> {
  const response = await fetch(`${API_BASE}/api/auth/status`);
  if (!response.ok) throw new Error(`auth status failed: ${response.status}`);
  return response.json();
}

async function startAuth(): Promise<AuthStatusResponse> {
  const response = await fetch(`${API_BASE}/api/auth/start`, { method: "POST" });
  if (!response.ok) throw new Error(`auth start failed: ${response.status}`);
  return response.json();
}

export default function Home() {
  const [auth, setAuth] = useState<AuthStatusResponse | null>(null);

  useEffect(() => {
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    let pairingRequested = false;

    async function refresh() {
      let delay = 2000;
      try {
        const current = await getAuthStatus();
        if (!active) return;
        if (current.paired) pairingRequested = false;
        if (current.status === "unauthenticated" && !pairingRequested) {
          const started = await startAuth();
          pairingRequested = true;
          if (active) setAuth(started);
        } else {
          setAuth(current);
        }
      } catch {
        delay = 1000;
        if (active) {
          setAuth((previous) => ({
            paired: previous?.paired ?? false,
            status: "waiting for backend",
            qr: "",
            error: "",
          }));
        }
      } finally {
        if (active) timer = setTimeout(() => void refresh(), delay);
      }
    }

    void refresh();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, []);

  if (!auth) {
    return <main className="grid h-full place-items-center bg-panel text-white" role="status">Starting WaTauri…</main>;
  }
  if (!auth.paired && auth.error) {
    return <main className="grid h-full place-items-center bg-panel px-6 text-center text-white" role="status">{auth.error}</main>;
  }
  if (!auth.paired) {
    return <LoginScreen qrCode={auth.qr || null} status={auth.error || auth.status} />;
  }

  return <AuthenticatedShell connectionStatus={auth.status} />;
}

function LoginScreen({ qrCode, status }: { qrCode: string | null; status: string }) {
  return (
    <main className="grid h-full w-full place-items-center overflow-y-auto p-5 bg-panel text-white">
      <section className="grid w-full max-w-4xl grid-cols-1 items-center gap-8 rounded-2xl border border-white/10 bg-rail p-6 md:grid-cols-[1fr_auto] md:p-12">
        <div className="space-y-8">
          <div>
            <h1 className="text-[28px] font-normal">Link your WhatsApp account</h1>
            <p className="mt-4 text-base text-secondary">Scan the QR code with your phone to use WhatsApp on this computer.</p>
          </div>
          <ol className="space-y-5 text-white/85">
            <li>1. Open WhatsApp on your phone</li>
            <li>2. Tap Menu or Settings and select Linked Devices</li>
            <li>3. Tap Link a device and scan this QR code</li>
          </ol>
        </div>
        <div className="flex flex-col items-center gap-6">
          <div className="rounded-2xl bg-white p-4">
            {qrCode ? (
              // ponytail: backend returns a QR data URL; next/image does not help here.
              // eslint-disable-next-line @next/next/no-img-element
              <img alt="QR Code" className="aspect-square w-56 max-w-full" src={qrCode} />
            ) : (
              <div className="flex aspect-square w-56 max-w-full items-center justify-center text-sm text-black/50">Loading QR...</div>
            )}
          </div>
          <p className="text-sm text-secondary" role="status">{status.replaceAll("_", " ")}</p>
        </div>
      </section>
    </main>
  );
}
