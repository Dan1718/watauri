import { useState } from "react";

export function useChatArchive(chatId: string, archived: boolean, save: (id: string, archived: boolean) => Promise<void>) {
  const [savingArchive, setSavingArchive] = useState(false);
  const [archiveError, setArchiveError] = useState("");
  const toggleArchive = async () => {
    setSavingArchive(true);
    setArchiveError("");
    try {
      await save(chatId, !archived);
    } catch {
      setArchiveError("Could not sync archive. Check your WhatsApp connection.");
    } finally {
      setSavingArchive(false);
    }
  };
  return { toggleArchive, savingArchive, archiveError };
}
