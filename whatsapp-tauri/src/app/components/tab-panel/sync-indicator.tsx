import { ArrowsClockwiseIcon, CheckCircleIcon } from "@phosphor-icons/react";
import { useRealtime } from "../../context/realtime-provider";

function duration(seconds: number) {
  const minutes = Math.floor(seconds / 60);
  return minutes ? `${minutes}m ${seconds % 60}s` : `${seconds}s`;
}

export default function SyncIndicator() {
  const { historySync: sync } = useRealtime();
  if (!sync) return null;

  const done = sync.syncState === "completed";
  const offline = sync.syncType === "offline";
  const label = done ? "Sync complete" : offline ? "Syncing messages" : "Syncing history";
  const percent = offline || !sync.progress ? undefined : sync.progress;
  const metrics = sync.metrics;

  return (
    <div className="mx-2 shrink-0 rounded-xl bg-[#21c063]/[0.08] px-3 py-2.5 text-white">
      <div className="flex items-center gap-2 text-sm font-medium" role="status">
        {done
          ? <CheckCircleIcon aria-hidden weight="fill" className="size-4 text-[#21c063]" />
          : <ArrowsClockwiseIcon aria-hidden className="size-4 text-[#21c063] motion-safe:animate-spin" />}
        {label}
        {!done && percent !== undefined && <span className="ml-auto tabular-nums">{percent}%</span>}
      </div>
      {metrics && (
        <div className="mt-1 flex flex-wrap gap-x-2 text-xs tabular-nums text-white/70">
          <span>{metrics.processed.toLocaleString()} processed</span>
          {!done && metrics.elapsedSeconds > 0 && <span>· {metrics.messagesPerSecond.toFixed(1)} msg/s</span>}
          <span>· {duration(metrics.elapsedSeconds)}</span>
        </div>
      )}
      {!done && (
        <div role="progressbar" aria-label={label} aria-valuenow={percent}
          className="mt-2 h-1 overflow-hidden rounded-full bg-white/10">
          <div className={`h-full rounded-full bg-[#21c063] ${percent === undefined
            ? "sync-indeterminate w-1/3" : "motion-safe:transition-[width]"}`}
            style={percent === undefined ? undefined : { width: `${percent}%` }} />
        </div>
      )}
    </div>
  );
}
