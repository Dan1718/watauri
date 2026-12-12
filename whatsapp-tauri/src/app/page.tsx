"use client";

import dynamic from "next/dynamic";
import { useEffect, useState } from "react";

const AuthenticatedShell = dynamic(() => import("./components/authenticated-shell"), {
  ssr: false,
  loading: () => <main className="h-full w-full bg-[#141414]" />,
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
    return <main className="grid h-full place-items-center bg-[#141414] text-white" role="status">Starting WaTauri…</main>;
  }
  if (!auth.paired && auth.error) {
    return <main className="grid h-full place-items-center bg-[#141414] px-6 text-center text-white" role="status">{auth.error}</main>;
  }
  if (!auth.paired) {
    return <LoginScreen qrCode={auth.qr || null} status={auth.error || auth.status} />;
  }

  return <AuthenticatedShell connectionStatus={auth.status} />;
}

function LoginScreen({ qrCode, status }: { qrCode: string | null; status: string }) {
  return (
    <main className="flex h-full w-full items-center justify-center bg-[#141414] text-white">
      <section className="grid w-full max-w-5xl grid-cols-1 items-center gap-12 rounded-3xl border border-white/10 bg-[#1b1b1b] p-10 md:grid-cols-2 md:p-16">
        <div className="space-y-8">
          <div>
            <h1 className="text-3xl font-semibold">Use WhatsApp on your computer</h1>
            <p className="mt-4 text-lg text-white/60">Pair your account with this device securely using a QR code.</p>
          </div>
          <ol className="space-y-5 text-white/65">
            <li>1. Open WhatsApp on your phone</li>
            <li>2. Tap Menu or Settings and select Linked Devices</li>
            <li>3. Point your phone to this screen to capture the code</li>
          </ol>
        </div>
        <div className="flex flex-col items-center gap-6">
          <div className="rounded-2xl bg-white p-4">
            {qrCode ? (
              // ponytail: backend returns a QR data URL; next/image does not help here.
              // eslint-disable-next-line @next/next/no-img-element
              <img alt="QR Code" className="h-64 w-64" src={qrCode} />
            ) : (
              <div className="flex h-64 w-64 items-center justify-center text-sm text-black/50">Loading QR...</div>
            )}
          </div>
          <p className="rounded-full bg-white/10 px-4 py-2 text-sm capitalize text-white/70">{status}</p>
        </div>
      </section>
    </main>
  );
}
