export default function PinIcon({ size = 20, unpin = false, label, className }: {
  size?: number;
  unpin?: boolean;
  label?: string;
  className?: string;
}) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="currentColor"
      className={`shrink-0 text-[#a8adb0] ${className ?? ""}`}
      role={label ? "img" : undefined} aria-label={label} aria-hidden={!label}>
      <g transform="rotate(45 12 12)">
        <path d="M7 2h10a1 1 0 0 1 1 1v1a1 1 0 0 1-1 1h-1v6l3 3v1H5v-1l3-3V5H7a1 1 0 0 1-1-1V3a1 1 0 0 1 1-1Z" />
        <path d="M11 15h2v5l-1 3-1-3Z" />
      </g>
      {unpin && <path d="M3 3 21 21" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />}
    </svg>
  );
}
