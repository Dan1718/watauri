use std::{io::Write, path::Path, sync::OnceLock, time::Duration};
use tauri::{AppHandle, Url};
use tauri_plugin_dialog::DialogExt;

static CLIENT: OnceLock<reqwest::Client> = OnceLock::new();

fn http_client() -> &'static reqwest::Client {
    CLIENT.get_or_init(reqwest::Client::new)
}

#[tauri::command]
pub async fn save_attachment(
    app: AppHandle,
    chat_id: String,
    message_id: String,
    filename: String,
) -> Result<bool, String> {
    let suggested_name = filename.replace(['/', '\\', ':'], "_");
    let Some(destination) = app
        .dialog()
        .file()
        .set_file_name(suggested_name)
        .blocking_save_file()
    else {
        return Ok(false);
    };
    let destination = destination.into_path().map_err(|err| err.to_string())?;
    let directory = destination
        .parent()
        .filter(|path| !path.as_os_str().is_empty())
        .unwrap_or_else(|| Path::new("."));

    let file = download(&chat_id, &message_id, directory).await?;
    file.persist(destination)
        .map_err(|err| format!("Could not save attachment: {err}"))?;
    Ok(true)
}

async fn fetch(
    chat_id: &str,
    message_id: &str,
    metadata: bool,
) -> Result<reqwest::Response, String> {
    let mut url = Url::parse("http://127.0.0.1:8090/api/media/").map_err(|err| err.to_string())?;
    url.path_segments_mut()
        .map_err(|_| "Invalid attachment URL")?
        .pop_if_empty()
        .push(message_id);
    url.query_pairs_mut().append_pair("chatId", chat_id);
    if metadata {
        url.query_pairs_mut().append_pair("preview", "metadata");
    }
    let response = http_client()
        .get(url)
        .timeout(Duration::from_secs(330))
        .send()
        .await
        .map_err(|_| "Could not reach the attachment service")?;
    if !response.status().is_success() {
        let body = response.json::<serde_json::Value>().await.ok();
        return Err(body
            .as_ref()
            .and_then(|body| body.get("error"))
            .and_then(serde_json::Value::as_str)
            .unwrap_or("Could not download attachment")
            .to_owned());
    }

    Ok(response)
}

async fn download(
    chat_id: &str,
    message_id: &str,
    directory: &Path,
) -> Result<tempfile::NamedTempFile, String> {
    let mut response = fetch(chat_id, message_id, false).await?;
    let mut file = tempfile::NamedTempFile::new_in(directory)
        .map_err(|err| format!("Could not create download file: {err}"))?;
    while let Some(chunk) = response
        .chunk()
        .await
        .map_err(|_| "Attachment download was interrupted")?
    {
        file.write_all(&chunk)
            .map_err(|err| format!("Could not write attachment: {err}"))?;
    }
    Ok(file)
}

#[tauri::command]
pub async fn attachment_metadata(
    chat_id: String,
    message_id: String,
) -> Result<serde_json::Value, String> {
    fetch(&chat_id, &message_id, true)
        .await?
        .json()
        .await
        .map_err(|e| e.to_string())
}

#[tauri::command]
pub async fn preview_attachment(
    chat_id: String,
    message_id: String,
) -> Result<tauri::ipc::Response, String> {
    let mut response = fetch(&chat_id, &message_id, false).await?;
    let mut bytes = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(|e| e.to_string())? {
        if bytes.len() + chunk.len() > 32 << 20 {
            return Err("Too large to preview".into());
        }
        bytes.extend_from_slice(&chunk);
    }
    Ok(tauri::ipc::Response::new(bytes))
}

#[derive(serde::Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Item {
    message_id: String,
    filename: String,
}

fn save_unique(
    mut file: tempfile::NamedTempFile,
    directory: &Path,
    name: &str,
) -> Result<(), String> {
    let safe = name.replace(['/', '\\', ':'], "_");
    let path = Path::new(&safe);
    let stem = path
        .file_stem()
        .and_then(|s| s.to_str())
        .ok_or("Invalid filename")?;
    let suffix = &safe[stem.len()..];
    for index in 0..10000 {
        let candidate = if index == 0 {
            safe.clone()
        } else {
            format!("{stem} ({index}){suffix}")
        };
        match file.persist_noclobber(directory.join(candidate)) {
            Ok(_) => return Ok(()),
            Err(e) if e.error.kind() == std::io::ErrorKind::AlreadyExists => file = e.file,
            Err(e) => return Err(e.error.to_string()),
        }
    }
    Err("Too many duplicate filenames".into())
}

#[tauri::command]
pub async fn save_attachments(
    app: AppHandle,
    chat_id: String,
    items: Vec<Item>,
    progress: tauri::ipc::Channel<serde_json::Value>,
) -> Result<Option<Vec<serde_json::Value>>, String> {
    let Some(folder) = app.dialog().file().blocking_pick_folder() else {
        return Ok(None);
    };
    let directory = folder.into_path().map_err(|e| e.to_string())?;
    let mut results = Vec::with_capacity(items.len());
    for item in items {
        let result = download(&chat_id, &item.message_id, &directory)
            .await
            .and_then(|file| save_unique(file, &directory, &item.filename));
        let event = serde_json::json!({"id":item.message_id,"error":result.err()});
        let _ = progress.send(event.clone());
        results.push(event);
    }
    Ok(Some(results))
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn batch_preserves_existing_files_and_confines_names() {
        let dir = tempfile::tempdir().unwrap();
        for value in ["first", "second"] {
            let mut file = tempfile::NamedTempFile::new_in(dir.path()).unwrap();
            file.write_all(value.as_bytes()).unwrap();
            save_unique(file, dir.path(), "../photo.jpg").unwrap();
        }
        for (name, value) in [(".._photo.jpg", "first"), (".._photo (1).jpg", "second")] {
            assert_eq!(
                std::fs::read_to_string(dir.path().join(name)).unwrap(),
                value
            );
        }
    }
}
