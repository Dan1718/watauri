import { useLayoutEffect, useRef } from "react";

// MessageList is keyed by chat. Keep the first resolved boundary for this visit.
export function useOpeningDivider(candidateId: string | undefined) {
  const openingId = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    openingId.current ??= candidateId;
  }, [candidateId]);
  return openingId.current ?? candidateId;
}
