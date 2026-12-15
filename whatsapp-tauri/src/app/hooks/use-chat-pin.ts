import { useState } from "react";

export function useChatPin(chatId: string, pinned: boolean, save: (id: string, pinned: boolean) => Promise<void>) {
  const [savingPin, setSavingPin] = useState(false);
  const [pinError, setPinError] = useState("");
  const togglePin = async () => {
    setSavingPin(true);
    setPinError("");
    try {
      await save(chatId, !pinned);
    } catch (error) {
      setPinError(error instanceof Error ? error.message : "Could not update chat pin.");
    } finally {
      setSavingPin(false);
    }
  };
  return { togglePin, savingPin, pinError };
}
