use std::{
    fs,
    io::{self, Write},
    path::PathBuf,
    sync::Mutex,
    time::Duration,
};

use eventsource_stream::Eventsource;
use futures_util::StreamExt;
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Manager, State};
use tauri_plugin_notification::NotificationExt;
use unicode_segmentation::UnicodeSegmentation;

const BACKEND: &str = "http://127.0.0.1:8090";

#[derive(Clone, Copy, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Preferences {
    enabled: bool,
    previews: bool,
}

impl Default for Preferences {
    fn default() -> Self {
        Self {
            enabled: true,
            previews: true,
        }
    }
}

struct StoredPreferences {
    value: Preferences,
    initialized: bool,
}

pub struct DesktopNotifications {
    path: PathBuf,
    preferences: Mutex<StoredPreferences>,
    pending_chat: Mutex<Option<ChatTarget>>,
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ChatTarget {
    chat_id: String,
    unread_count: u32,
}

impl DesktopNotifications {
    fn load(path: PathBuf) -> Self {
        let (value, initialized) = match fs::read(&path) {
            Ok(data) => match serde_json::from_slice(&data) {
                Ok(preferences) => (preferences, true),
                Err(error) => {
                    eprintln!("Could not read desktop notification preferences: {error}");
                    (
                        Preferences {
                            enabled: false,
                            previews: false,
                        },
                        true,
                    )
                }
            },
            Err(error) if error.kind() == io::ErrorKind::NotFound => {
                (Preferences::default(), false)
            }
            Err(error) => {
                eprintln!("Could not read desktop notification preferences: {error}");
                (
                    Preferences {
                        enabled: false,
                        previews: false,
                    },
                    true,
                )
            }
        };
        Self {
            path,
            preferences: Mutex::new(StoredPreferences { value, initialized }),
            pending_chat: Mutex::new(None),
        }
    }

    fn persist(&self, preferences: Preferences) -> io::Result<()> {
        let directory = self.path.parent().expect("config file has a parent");
        fs::create_dir_all(directory)?;
        let mut file = tempfile::NamedTempFile::new_in(directory)?;
        serde_json::to_writer(&mut file, &preferences)?;
        file.flush()?;
        file.persist(&self.path)?;
        Ok(())
    }
}

#[tauri::command]
pub fn notification_preferences(
    state: State<'_, DesktopNotifications>,
    legacy: Option<Preferences>,
) -> Result<Preferences, String> {
    let mut stored = state.preferences.lock().unwrap();
    if let Some(legacy) = legacy.filter(|_| !stored.initialized) {
        state.persist(legacy).map_err(|error| error.to_string())?;
        stored.value = legacy;
        stored.initialized = true;
    }
    Ok(stored.value)
}

#[tauri::command]
pub fn set_notification_preferences(
    state: State<'_, DesktopNotifications>,
    preferences: Preferences,
) -> Result<(), String> {
    let mut stored = state.preferences.lock().unwrap();
    state
        .persist(preferences)
        .map_err(|error| error.to_string())?;
    stored.value = preferences;
    stored.initialized = true;
    Ok(())
}

#[tauri::command]
pub fn take_notification_chat(state: State<'_, DesktopNotifications>) -> Option<ChatTarget> {
    state.pending_chat.lock().unwrap().take()
}

pub fn setup(app: &tauri::App) -> Result<(), Box<dyn std::error::Error>> {
    let path = app
        .path()
        .app_config_dir()?
        .join("desktop-notifications.json");
    app.manage(DesktopNotifications::load(path));
    let handle = app.handle().clone();
    app.notification().on_action(move |action| {
        if action.action_id() != "tap" {
            return;
        }
        let Some(target) = action
            .notification()
            .and_then(|notification| notification.extra().get("chat"))
            .and_then(|value| serde_json::from_value::<ChatTarget>(value.clone()).ok())
        else {
            return;
        };
        let state = handle.state::<DesktopNotifications>();
        *state.pending_chat.lock().unwrap() = Some(target);
        crate::show_main_window(handle.clone());
    })?;

    let client = reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .connect_timeout(Duration::from_secs(3))
        .read_timeout(Duration::from_secs(45))
        .build()?;
    tauri::async_runtime::spawn(watch_messages(app.handle().clone(), client));
    Ok(())
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MessageEvent {
    chat_id: String,
    message_ids: Vec<String>,
    #[serde(default)]
    incoming: bool,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MessageNotification {
    chat_name: String,
    text: String,
    unread_count: u32,
}

async fn watch_messages(app: AppHandle, client: reqwest::Client) {
    loop {
        if let Ok(response) = client
            .get(format!("{BACKEND}/api/events?filter=incoming"))
            .send()
            .await
        {
            if let Ok(response) = response.error_for_status() {
                let mut events = response.bytes_stream().eventsource();
                while let Some(Ok(event)) = events.next().await {
                    if event.event != "message" {
                        continue;
                    }
                    let Ok(message) = serde_json::from_str::<MessageEvent>(&event.data) else {
                        continue;
                    };
                    if message.incoming {
                        for message_id in message.message_ids {
                            if let Err(error) =
                                notify(&app, &client, &message.chat_id, &message_id).await
                            {
                                eprintln!("Could not show desktop notification: {error}");
                            }
                        }
                    }
                }
            }
        }
        tokio::time::sleep(Duration::from_secs(1)).await;
    }
}

fn in_foreground(app: &AppHandle) -> bool {
    app.get_webview_window("main").is_some_and(|window| {
        window.is_focused().unwrap_or(false) && !window.is_minimized().unwrap_or(false)
    })
}

async fn notify(
    app: &AppHandle,
    client: &reqwest::Client,
    chat_id: &str,
    message_id: &str,
) -> Result<(), Box<dyn std::error::Error + Send + Sync>> {
    let state = app.state::<DesktopNotifications>();
    if !state.preferences.lock().unwrap().value.enabled || in_foreground(app) {
        return Ok(());
    }

    let mut url = reqwest::Url::parse(BACKEND)?;
    url.path_segments_mut()
        .expect("HTTP URL")
        .extend(["api", "chats", chat_id, "notification"]);
    let response = client
        .get(url)
        .query(&[("messageId", message_id)])
        .timeout(Duration::from_secs(5))
        .send()
        .await?
        .error_for_status()?;
    if response.status() == reqwest::StatusCode::NO_CONTENT {
        return Ok(());
    }
    let message = response.json::<MessageNotification>().await?;

    let preferences = state.preferences.lock().unwrap().value;
    if !preferences.enabled || in_foreground(app) {
        return Ok(());
    }
    let (title, body) = notification_content(preferences, chat_id, &message);

    app.notification()
        .builder()
        .title(title)
        .body(body)
        .extra(
            "chat",
            ChatTarget {
                chat_id: chat_id.to_owned(),
                unread_count: message.unread_count,
            },
        )
        .show()?;
    Ok(())
}

fn notification_content(
    preferences: Preferences,
    chat_id: &str,
    message: &MessageNotification,
) -> (String, String) {
    if !preferences.previews {
        return ("WaTauri".to_owned(), "New message".to_owned());
    }
    let title = if message.chat_name == chat_id {
        chat_id.split('@').next().unwrap_or(chat_id).to_owned()
    } else {
        message.chat_name.clone()
    };
    (title, excerpt(&message.text))
}

fn excerpt(text: &str) -> String {
    let normalized = text.split_whitespace().collect::<Vec<_>>().join(" ");
    if normalized.is_empty() {
        return "New message".to_owned();
    }
    match normalized.grapheme_indices(true).nth(120) {
        Some((end, _)) => format!("{}…", &normalized[..end]),
        None => normalized,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn restores_preferences_without_a_frontend() {
        let directory = tempfile::tempdir().unwrap();
        let path = directory.path().join("config").join("notifications.json");
        let state = DesktopNotifications::load(path.clone());
        assert!(state.preferences.lock().unwrap().value.enabled);
        assert!(state.preferences.lock().unwrap().value.previews);
        state
            .persist(Preferences {
                enabled: false,
                previews: false,
            })
            .unwrap();

        let restarted = DesktopNotifications::load(path);
        let preferences = restarted.preferences.lock().unwrap();
        assert!(preferences.initialized);
        assert!(!preferences.value.enabled);
        assert!(!preferences.value.previews);
    }

    #[test]
    fn generic_notification_hides_chat_and_message_text() {
        let preferences = Preferences {
            enabled: true,
            previews: false,
        };
        let message = MessageNotification {
            chat_name: "Project".into(),
            text: "Private message".into(),
            unread_count: 1,
        };
        assert_eq!(
            notification_content(preferences, "project@g.us", &message),
            ("WaTauri".into(), "New message".into())
        );
    }

    #[test]
    fn preview_truncates_without_splitting_graphemes() {
        let grapheme = "👩🏽‍💻";
        assert_eq!(
            excerpt(&format!("  {} \n", grapheme.repeat(121))),
            format!("{}…", grapheme.repeat(120))
        );
    }
}
