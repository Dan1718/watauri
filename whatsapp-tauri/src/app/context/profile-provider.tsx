import { createContext, PropsWithChildren, useEffect, useState } from "react";
import { getBackendProfile, saveReceiptPreference } from "../backend";

export type Profile = {
  id: string;
  name: string;
  blueTickEnabled: boolean;
  readReceiptsEnabled: boolean;
  avatarUrl: string;
};

export const ProfileContext = createContext<
  | undefined
  | {
      profile: Profile;
      isLoading: boolean;
      savingReceipts?: boolean;
      receiptError?: string;
      setReadReceiptsEnabled: (enabled: boolean) => void;
    }
>(undefined);

const READ_RECEIPTS_KEY = "read-receipts-enabled";

const FALLBACK_PROFILE: Profile = {
  id: "me",
  name: "Me",
  blueTickEnabled: true,
  readReceiptsEnabled: true,
  avatarUrl: "",
};

const FALLBACK = {
  profile: FALLBACK_PROFILE,
  isLoading: false,
};

export default function ProfileProvider({ children }: PropsWithChildren) {
  const [value, setValue] = useState({ ...FALLBACK, isLoading: true });

  const [savingReceipts, setSavingReceipts] = useState(true);
  const [receiptError, setReceiptError] = useState("");
  const setReadReceiptsEnabled = async (enabled: boolean) => {
    setSavingReceipts(true);
    setReceiptError("");
    try {
      await saveReceiptPreference(enabled);
      localStorage.setItem(READ_RECEIPTS_KEY, String(enabled));
      setValue((current) => ({
        ...current,
        profile: { ...current.profile, readReceiptsEnabled: enabled },
      }));
    } catch {
      setReceiptError("Could not save read receipt settings. Please try again.");
    } finally {
      setSavingReceipts(false);
    }
  };

  useEffect(() => {
    const enabled = localStorage.getItem(READ_RECEIPTS_KEY) !== "false";
    setValue((current) => ({
      ...current, profile: { ...current.profile, readReceiptsEnabled: enabled },
    }));
    void setReadReceiptsEnabled(enabled);

    const controller = new AbortController();
    getBackendProfile(controller.signal)
      .then(({ id, pushName }) => setValue((current) => ({
        profile: {
          ...current.profile,
          id: id || FALLBACK_PROFILE.id,
          name: pushName || FALLBACK_PROFILE.name,
        },
        isLoading: false,
      })))
      .catch(() => {
        if (!controller.signal.aborted) setValue((current) => ({ ...current, isLoading: false }));
      });
    return () => controller.abort();
  }, []);

  return (
    <ProfileContext.Provider value={{ ...value, savingReceipts, receiptError, setReadReceiptsEnabled }}>
      {children}
    </ProfileContext.Provider>
  );
}
