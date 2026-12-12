#[cfg(desktop)]
mod attachments;

#[cfg(desktop)]
mod desktop_notifications;

use std::sync::Mutex;
#[cfg(desktop)]
use tauri::{
    menu::{Menu, MenuItem},
    tray::TrayIconBuilder,
    AppHandle, Emitter, WebviewWindowBuilder,
};
use tauri::{Manager, RunEvent};
use tauri_plugin_shell::{process::CommandChild, ShellExt};

struct BackendChild(Mutex<Option<CommandChild>>);

#[cfg(desktop)]
fn show_main_window(app: AppHandle) {
    // WebView2 can deadlock when a window is created inside a synchronous UI event.
    tauri::async_runtime::spawn_blocking(move || {
        static OPEN_WINDOW: Mutex<()> = Mutex::new(());
        let _opening = OPEN_WINDOW.lock().unwrap();
        if let Err(error) = open_main_window(&app) {
            eprintln!("Could not open WaTauri: {error}");
        }
        let _ = app.emit_to("main", "notification-chat-ready", ());
    });
}

#[cfg(desktop)]
fn open_main_window(app: &AppHandle) -> tauri::Result<()> {
    let window = match app.get_webview_window("main") {
        Some(window) => window,
        None => {
            let config = app
                .config()
                .app
                .windows
                .iter()
                .find(|window| window.label == "main")
                .expect("main window is configured");
            WebviewWindowBuilder::from_config(app, config)?.build()?
        }
    };
    if window.is_minimized().unwrap_or(false) {
        window.unminimize()?;
    }
    window.show()?;
    window.set_focus()
}

#[cfg(desktop)]
fn setup_tray(app: &tauri::App) -> tauri::Result<()> {
    let open = MenuItem::with_id(app, "open", "Open WaTauri", true, None::<&str>)?;
    let quit = MenuItem::with_id(app, "quit", "Quit WaTauri", true, None::<&str>)?;
    let menu = Menu::with_items(app, &[&open, &quit])?;
    let mut tray = TrayIconBuilder::new()
        .tooltip("WaTauri")
        .menu(&menu)
        .on_menu_event(|app, event| match event.id.as_ref() {
            "open" => show_main_window(app.clone()),
            "quit" => app.exit(0),
            _ => {}
        });
    if let Some(icon) = app.default_window_icon() {
        tray = tray.icon(icon.clone());
    }
    tray.build(app)?;
    Ok(())
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    let builder = tauri::Builder::default();
    #[cfg(desktop)]
    let builder = builder.invoke_handler(tauri::generate_handler![
        desktop_notifications::notification_preferences,
        desktop_notifications::set_notification_preferences,
        desktop_notifications::take_notification_chat,
        attachments::save_attachment,
        attachments::save_attachments,
        attachments::attachment_metadata,
        attachments::preview_attachment,
    ]);

    builder
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_fs::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_shell::init())
        .setup(|app| {
            #[cfg(desktop)]
            {
                setup_tray(app)?;
                desktop_notifications::setup(app)?;
            }
            #[cfg(debug_assertions)]
            if std::env::var("WATAURI_DEV_BACKEND").as_deref() == Ok("external") {
                app.manage(BackendChild(Mutex::new(None)));
                return Ok(());
            }
            let sidecar = app.shell().sidecar("backend")?;
            #[cfg(debug_assertions)]
            let sidecar = {
                let data_dir = app.path().home_dir()?.join(".local/share/watauri-dev");
                std::fs::create_dir_all(&data_dir)?;
                sidecar.current_dir(data_dir)
            };
            let (mut rx, child) = sidecar.spawn()?;
            app.manage(BackendChild(Mutex::new(Some(child))));
            tauri::async_runtime::spawn(async move {
                use tauri_plugin_shell::process::CommandEvent;
                while let Some(event) = rx.recv().await {
                    match event {
                        CommandEvent::Stdout(line) => {
                            println!("[go] {}", String::from_utf8_lossy(&line));
                        }
                        CommandEvent::Stderr(line) => {
                            eprintln!("[go:err] {}", String::from_utf8_lossy(&line));
                        }
                        _ => {}
                    }
                }
            });
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("error while building tauri application")
        .run(|app, event| match event {
            RunEvent::Exit => {
                if let Some(child) = app.state::<BackendChild>().0.lock().unwrap().take() {
                    let _ = child.kill();
                }
            }
            #[cfg(desktop)]
            RunEvent::ExitRequested {
                code: None, api, ..
            } => api.prevent_exit(),
            #[cfg(target_os = "macos")]
            RunEvent::Reopen {
                has_visible_windows: false,
                ..
            } => show_main_window(app.clone()),
            _ => {}
        });
}
