use std::{io::Write, path::Path, time::Duration};
use tauri::{AppHandle, Url};
use tauri_plugin_dialog::DialogExt;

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

    let mut url = Url::parse("http://127.0.0.1:8090/api/media/").map_err(|err| err.to_string())?;
    url.path_segments_mut()
        .map_err(|_| "Invalid attachment URL")?
        .pop_if_empty()
        .push(&message_id);
    url.query_pairs_mut().append_pair("chatId", &chat_id);
    let mut response = reqwest::Client::new()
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
    file.persist(destination)
        .map_err(|err| format!("Could not save attachment: {err}"))?;
    Ok(true)
}
