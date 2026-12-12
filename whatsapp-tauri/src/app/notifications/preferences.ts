import { invoke, isTauri } from "@tauri-apps/api/core";

const DESKTOP_NOTIFICATIONS_KEY = "desktop-notifications-enabled";
const MESSAGE_PREVIEWS_KEY = "desktop-notification-previews-enabled";

export type NotificationPreferences = {
  enabled: boolean;
  previews: boolean;
};

export async function getNotificationPreferences(): Promise<NotificationPreferences> {
  const enabled = localStorage.getItem(DESKTOP_NOTIFICATIONS_KEY);
  const previews = localStorage.getItem(MESSAGE_PREVIEWS_KEY);
  const preferences = { enabled: enabled !== "false", previews: previews !== "false" };
  if (!isTauri()) return preferences;

  const legacy = enabled !== null || previews !== null ? preferences : undefined;
  return invoke("notification_preferences", { legacy });
}

export async function setNotificationPreferences(preferences: NotificationPreferences) {
  if (isTauri()) {
    await invoke("set_notification_preferences", { preferences });
    return;
  }
  localStorage.setItem(DESKTOP_NOTIFICATIONS_KEY, String(preferences.enabled));
  localStorage.setItem(MESSAGE_PREVIEWS_KEY, String(preferences.previews));
}
