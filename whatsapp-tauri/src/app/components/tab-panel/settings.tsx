import { BellIcon, ChecksIcon, EyeIcon } from "@phosphor-icons/react";
import * as Switch from "@radix-ui/react-switch";
import { useEffect, useState, type ReactNode } from "react";
import { useProfile } from "@/app/hooks/use-profile";
import {
  getNotificationPreferences,
  setNotificationPreferences,
  type NotificationPreferences,
} from "@/app/notifications/preferences";

function SettingSwitch({ label, ariaLabel = label, description, icon, checked, disabled, onCheckedChange }: {
  label: string;
  ariaLabel?: string;
  description: string;
  icon: ReactNode;
  checked: boolean;
  disabled?: boolean;
  onCheckedChange: (checked: boolean) => void;
}) {
  return (
    <div className="flex w-full items-center gap-2 rounded-xl px-2 py-3 transition-colors hover:bg-white/10">
      <span className="grid size-8 shrink-0 place-items-center rounded-full text-secondary">{icon}</span>
      <div className="min-w-0 flex-1">
        <p className="font-medium">{label}</p>
        <p className="text-sm leading-5 text-secondary">{description}</p>
      </div>
      <Switch.Root
        checked={checked}
        disabled={disabled}
        aria-label={ariaLabel}
        className="relative h-6 w-11 shrink-0 rounded-full border shadow-inner outline-none transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-50"
        onCheckedChange={onCheckedChange}
        style={{
          backgroundColor: checked ? "#21c063" : "#4a4d4c",
          borderColor: checked ? "#21c063" : "rgba(255, 255, 255, 0.3)",
        }}
      >
        <Switch.Thumb
          className="block size-5 rounded-full bg-white shadow-md transition-transform duration-200 will-change-transform"
          style={{ transform: `translateX(${checked ? 21 : 1}px)` }}
        />
      </Switch.Root>
    </div>
  );
}

export default function Settings() {
  const {
    profile: { readReceiptsEnabled },
    setReadReceiptsEnabled, savingReceipts, receiptError,
  } = useProfile();
  const [preferences, setPreferences] = useState<NotificationPreferences | null>(null);
  const [saving, setSaving] = useState(false);
  const [notificationError, setNotificationError] = useState("");

  useEffect(() => {
    let active = true;
    void getNotificationPreferences().then((current) => {
      if (active) setPreferences(current);
    }).catch(() => {
      if (active) setNotificationError("Could not load notification settings.");
    });
    return () => { active = false; };
  }, []);

  const savePreferences = async (next: NotificationPreferences) => {
    setSaving(true);
    setNotificationError("");
    try {
      await setNotificationPreferences(next);
      setPreferences(next);
    } catch {
      setNotificationError("Could not save notification settings.");
    } finally {
      setSaving(false);
    }
  };

  return (
    <section className="flex h-full w-full flex-col gap-5 overflow-y-auto px-3 py-4 text-white">
      <h1 className="px-2 text-xl font-semibold">Settings</h1>
      <div>
        <p className="mb-2 px-3 text-sm font-medium text-accent">Notifications</p>
        <SettingSwitch
          label="Desktop notifications"
          description="Get notified about new messages when WaTauri is unfocused or running in the tray."
          icon={<BellIcon aria-hidden size={22} weight="bold" />}
          checked={preferences?.enabled ?? true}
          disabled={!preferences || saving}
          onCheckedChange={(enabled) => {
            if (preferences) void savePreferences({ ...preferences, enabled });
          }}
        />
        <SettingSwitch
          label="Message previews"
          description="Show the chat name and a message excerpt in desktop notifications."
          icon={<EyeIcon aria-hidden size={22} weight="bold" />}
          checked={preferences?.previews ?? true}
          disabled={!preferences || saving}
          onCheckedChange={(previews) => {
            if (preferences) void savePreferences({ ...preferences, previews });
          }}
        />
        {notificationError && <p role="alert" className="px-3 text-sm text-red-300">{notificationError}</p>}
      </div>
      <div>
        <p className="mb-2 px-3 text-sm font-medium text-accent">Privacy</p>
        <SettingSwitch
          label="Read receipts"
          ariaLabel="Send read receipts"
          description="Let people know when you have read their messages."
          icon={<ChecksIcon aria-hidden size={22} weight="bold" />}
          disabled={savingReceipts}
          checked={readReceiptsEnabled}
          onCheckedChange={setReadReceiptsEnabled}
        />
        {receiptError && <p role="alert" className="px-3 text-sm text-red-300">{receiptError}</p>}
      </div>
    </section>
  );
}
