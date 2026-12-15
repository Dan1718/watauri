package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestAttachmentUploadStagesSingleUseFile(t *testing.T) {
	content := []byte("%PDF-1.7\nexample PDF")
	var body bytes.Buffer
	multipartWriter := multipart.NewWriter(&body)
	part, err := multipartWriter.CreateFormFile("file", "example.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := multipartWriter.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/media/upload", &body)
	req.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	response := httptest.NewRecorder()
	handleAttachmentUpload(response, req)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload returned %d: %s", response.Code, response.Body.String())
	}
	var token struct{ ID string }
	if err := json.Unmarshal(response.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	attachment := takeAttachment(token.ID)
	if attachment == nil {
		t.Fatal("upload token did not resolve")
	}
	defer attachment.close()
	if attachment.name != "example.pdf" || attachment.mediaKind() != whatsmeow.MediaDocument {
		t.Fatalf("unexpected staged metadata: %s, %s", attachment.name, attachment.mime)
	}
	read := make([]byte, len(content))
	if _, err := attachment.file.Read(read); err != nil || !bytes.Equal(read, content) {
		t.Fatalf("staged file mismatch: %q, %v", read, err)
	}
	if takeAttachment(token.ID) != nil {
		t.Fatal("upload token could be used twice")
	}
}

func TestAttachmentReferencesPersistWithoutExposingDownloadKeys(t *testing.T) {
	newTestStore(t)
	wire := &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		FileName: proto.String("example.pdf"), Caption: proto.String("example"),
		URL: proto.String("https://ignored.invalid/file"), DirectPath: proto.String("/document?q=1"),
		MediaKey: []byte{1, 2, 3}, FileSHA256: []byte{4, 5, 6},
		FileEncSHA256: []byte{7, 8, 9}, Mimetype: proto.String("application/pdf"),
	}}
	kind, caption, name, payload := attachmentFromMessage(wire, true)
	if kind != "document" || caption != "example" || name != "example.pdf" {
		t.Fatalf("unexpected attachment metadata: %s, %s, %s", kind, caption, name)
	}
	message := Message{
		ID: "live", ChatJID: "c1", SenderID: "sender", Text: caption,
		Timestamp: "2026-01-01T00:00:00Z", Status: "received",
		MediaType: kind, AttachmentName: name, MediaPayload: payload,
	}
	if err := store.InsertMessage(message, true); err != nil {
		t.Fatal(err)
	}
	message.ID = "history"
	if _, err := store.InsertHistoryMessages([]Message{message}, nil); err != nil {
		t.Fatal(err)
	}
	code, page := getMessagePage(t, "/api/chats/c1")
	if code != http.StatusOK || len(page.Messages) != 2 {
		t.Fatalf("unexpected message page: %d, %+v", code, page)
	}
	for _, msg := range page.Messages {
		if msg.AttachmentName != name || msg.MediaType != kind || len(msg.MediaPayload) != 0 {
			t.Fatalf("unexpected public attachment fields: %+v", msg)
		}
		var reference []byte
		if err := store.db.QueryRow("SELECT media_payload FROM messages WHERE id = ?", msg.ID).Scan(&reference); err != nil {
			t.Fatal(err)
		}
		var restored waE2E.Message
		if err := proto.Unmarshal(reference, &restored); err != nil {
			t.Fatal(err)
		}
		doc := restored.GetDocumentMessage()
		if doc.GetDirectPath() != wire.DocumentMessage.GetDirectPath() ||
			!bytes.Equal(doc.GetMediaKey(), wire.DocumentMessage.GetMediaKey()) ||
			!bytes.Equal(doc.GetFileSHA256(), wire.DocumentMessage.GetFileSHA256()) ||
			!bytes.Equal(doc.GetFileEncSHA256(), wire.DocumentMessage.GetFileEncSHA256()) ||
			doc.GetURL() != "" {
			t.Fatalf("unexpected persisted download reference: %v", doc)
		}
	}
}

func TestViewOnceAttachmentHasNoDownloadReference(t *testing.T) {
	wire := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		DirectPath: proto.String("/image?q=1"), ViewOnce: proto.Bool(true), Caption: proto.String("private"),
	}}
	kind, caption, name, payload := attachmentFromMessage(wire, true)
	if kind != "image" || caption != "" || name != "" || len(payload) != 0 {
		t.Fatal("view-once attachment exposed content")
	}
}

func TestLocalPreviewMetadata(t *testing.T) {
	newTestStore(t)
	wire := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		DirectPath: proto.String("/video"), Mimetype: proto.String("video/mp4"),
		JPEGThumbnail: []byte("abc"), MediaKey: []byte("secret"),
	}}
	kind, _, name, payload := attachmentFromMessage(wire, true)
	if err := store.InsertMessage(Message{ID: "clip", ChatJID: "c1", SenderID: "sender", Timestamp: "2026-01-01T00:00:00Z", Status: "received", MediaType: kind, AttachmentName: name, MediaPayload: payload}, false); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "http://127.0.0.1:8090/api/media/clip?chatId=c1&preview=metadata", nil)
	req.RemoteAddr = "127.0.0.1:4567"
	req.SetPathValue("messageId", "clip")
	rec := httptest.NewRecorder()
	localMedia(handleAttachmentDownload)(rec, req)
	if rec.Code != 200 || rec.Body.String() != "{\"mime\":\"video/mp4\",\"size\":0,\"thumbnail\":\"YWJj\"}\n" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	localMedia(handleAttachmentDownload)(rec, req)
	if rec.Code != 403 {
		t.Fatal(rec.Code)
	}
}

func TestBrowserMediaAccess(t *testing.T) {
	const origin = "http://localhost:3000"
	for _, tc := range []struct {
		host, remote, origin string
		status               int
	}{
		{"localhost:8090", "[::1]:5555", origin, 401},
		{"127.0.0.1:8090", "127.0.0.1:5555", "http://127.0.0.1:1420", 401},
		{"localhost:8090", "127.0.0.1:5555", "https://example.org", 403},
		{"localhost:8090", "192.0.2.1:5555", origin, 403},
		{"example.org:8090", "127.0.0.1:5555", origin, 403},
		{"localhost:8090", "127.0.0.1:5555", "null", 403},
	} {
		req := httptest.NewRequest("GET", "http://"+tc.host+"/api/media/id?chatId=c", nil)
		req.RemoteAddr = tc.remote
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Sec-Fetch-Site", "same-site")
		rec := httptest.NewRecorder()
		localMedia(func(w http.ResponseWriter, _ *http.Request) {
			writeJSONError(w, "Not paired", http.StatusUnauthorized)
		})(rec, req)
		want := ""
		if tc.status == 401 {
			want = tc.origin
		}
		if rec.Code != tc.status || rec.Header().Get("Access-Control-Allow-Origin") != want {
			t.Errorf("%+v: got %d %v", tc, rec.Code, rec.Header())
		}
	}
}
