import Image from "next/image";
import type { PropsWithChildren } from "react";
import { CheckIcon, ChecksIcon, UserIcon, UsersThreeIcon, WarningCircleIcon } from "@phosphor-icons/react";
import { API_BASE } from "../backend";

const SIZES = { 7: ["w-7 h-7", 28], 8: ["w-8 h-8", 32], 10: ["w-10 h-10", 40], 11: ["w-11 h-11", 44], 12: ["w-12 h-12", 48], 24: ["w-24 h-24", 96] } as const;

export function Profile({ children, size, url, isGroup }: PropsWithChildren<{ size?: string; url?: string; isGroup?: boolean }>) {
  const [sizeClass, pixels] = SIZES[Number(size) as keyof typeof SIZES] ?? SIZES[7];
  const src = url?.startsWith("/api/avatars/") ? `${API_BASE}${url}` : url;
  return (
    <section className={`${sizeClass} relative flex shrink-0 cursor-pointer items-center justify-center overflow-hidden rounded-full ${src ? "bg-[#343535]" : isGroup ? "bg-white/50" : "bg-[#454646]"}`}>
      {children ?? (src
        ? <Image src={src} className={`${sizeClass} object-cover`} height={pixels} width={pixels} alt="profile" loading="lazy" decoding="async" />
        : isGroup ? <UsersThreeIcon className="size-[60%] text-white" weight="fill" /> : <UserIcon className="size-[62%] text-white/65" weight="fill" />)}
    </section>
  );
}

export function MessageStatusIcon({ isSentFromUser, read, delivered, sent, pending, blueTickEnabled, isInMessage }: {
  isSentFromUser: boolean; read?: boolean; delivered?: boolean; sent?: boolean; pending?: boolean; blueTickEnabled: boolean; isInMessage?: boolean;
}) {
  if (!isSentFromUser) return null;
  const size = isInMessage ? "size-4" : "size-[18px]", label = pending ? "Sending" : read ? "Read" : delivered ? "Delivered" : sent ? "Sent" : "Failed to send";
  const icon = pending
    ? <svg aria-hidden className={`${size} shrink-0 text-white/60`} viewBox="0 0 100 100" fill="none"><rect x="22" y="22" width="56" height="56" rx="20" stroke="currentColor" strokeWidth="8" /><path d="M49 37v15h15" stroke="currentColor" strokeWidth="8" strokeLinecap="round" strokeLinejoin="round" /></svg>
    : read ? <ChecksIcon aria-hidden className={`${size} ${blueTickEnabled ? "text-receipt" : "text-white/60"}`} />
    : delivered ? <ChecksIcon aria-hidden className={`${size} text-white/60`} />
    : sent ? <CheckIcon aria-hidden className={`${size} text-white/60`} />
    : <WarningCircleIcon aria-hidden className={`${size} text-white/60`} />;
  return <span aria-label={label} role="img">{icon}</span>;
}
