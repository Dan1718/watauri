#[cfg(debug_assertions)]
use tauri::Manager;
use tauri_plugin_shell::ShellExt;

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_shell::init())
        .setup(|app| {
            let sidecar = app.shell().sidecar("backend").unwrap();
            #[cfg(debug_assertions)]
            let sidecar = {
                if std::env::var("WATAURI_DEV_BACKEND").as_deref() == Ok("external") {
                    return Ok(());
                }
                let data_dir = app.path().home_dir()?.join(".local/share/watauri-dev");
                std::fs::create_dir_all(&data_dir)?;
                sidecar.current_dir(data_dir)
            };
            let (mut rx, _child) = sidecar.spawn().expect("Failed to spawn sidecar");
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
        .run(tauri::generate_context!())
        .expect("error while running tauri application");
}
