package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const maxAttachmentBytes = 32 << 20

type stagedAttachment struct {
	file   *os.File
	name   string
	mime   string
	expiry *time.Timer
}

var attachmentSlots = make(chan struct{}, 8)
var stagedAttachments sync.Map

func (a *stagedAttachment) close() {
	a.file.Close()
	os.Remove(a.file.Name())
	<-attachmentSlots
}

func takeAttachment(id string) *stagedAttachment {
	value, ok := stagedAttachments.LoadAndDelete(id)
	if !ok {
		return nil
	}
	attachment := value.(*stagedAttachment)
	attachment.expiry.Stop()
	return attachment
}

func attachmentFilename(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, path.Base(strings.ReplaceAll(name, "\\", "/")))
	name = strings.Trim(name, " .")
	for len(name) > 240 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

func handleAttachmentUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	select {
	case attachmentSlots <- struct{}{}:
	default:
		writeJSONError(w, "too many pending attachments", http.StatusServiceUnavailable)
		return
	}
	// A staged file belongs to either this request or the send/expiry handler.
	file, err := os.CreateTemp("", "watauri-upload-*")
	if err != nil {
		<-attachmentSlots
		writeJSONError(w, "could not stage attachment", http.StatusInternalServerError)
		return
	}
	attachment := &stagedAttachment{file: file}
	staged := false
	defer func() {
		if !staged {
			attachment.close()
		}
	}()
	r.Body = http.MaxBytesReader(w, r.Body, maxAttachmentBytes+64*1024)
	reader, err := r.MultipartReader()
	if err != nil {
		writeJSONError(w, "expected a multipart file", http.StatusBadRequest)
		return
	}
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "file" {
		writeJSONError(w, "expected a file field", http.StatusBadRequest)
		return
	}
	attachment.name = attachmentFilename(part.FileName())
	if attachment.name == "" {
		writeJSONError(w, "missing attachment filename", http.StatusBadRequest)
		return
	}
	size, err := io.Copy(file, io.LimitReader(part, maxAttachmentBytes+1))
	if size > maxAttachmentBytes {
		writeJSONError(w, "attachments are limited to 32 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil || size == 0 {
		writeJSONError(w, "could not read attachment or file is empty", http.StatusBadRequest)
		return
	}
	header := make([]byte, min(size, 512))
	if _, err := file.ReadAt(header, 0); err != nil {
		writeJSONError(w, "could not inspect attachment", http.StatusInternalServerError)
		return
	}
	attachment.mime = http.DetectContentType(header)
	// Several standard audio/video containers share a signature.
	extension := strings.ToLower(path.Ext(attachment.name))
	if byExtension, _, _ := mime.ParseMediaType(mime.TypeByExtension(extension)); byExtension != "" {
		if attachment.mime == "application/octet-stream" ||
			strings.HasPrefix(attachment.mime, "audio/") || strings.HasPrefix(attachment.mime, "video/") ||
			attachment.mime == "application/ogg" {
			attachment.mime = byExtension
		}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		writeJSONError(w, "could not stage attachment", http.StatusInternalServerError)
		return
	}
	id := uuid.NewString()
	// The callback cannot run before expiry, and the ID is only exposed after Store.
	attachment.expiry = time.AfterFunc(10*time.Minute, func() {
		if expired := takeAttachment(id); expired != nil {
			expired.close()
		}
	})
	stagedAttachments.Store(id, attachment)
	staged = true
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"id": id})
}

func (a *stagedAttachment) mediaKind() whatsmeow.MediaType {
	switch {
	case strings.HasPrefix(a.mime, "image/") && a.mime != "image/svg+xml":
		return whatsmeow.MediaImage
	case strings.HasPrefix(a.mime, "video/"):
		return whatsmeow.MediaVideo
	case strings.HasPrefix(a.mime, "audio/"), a.mime == "application/ogg":
		return whatsmeow.MediaAudio
	default:
		return whatsmeow.MediaDocument
	}
}

func uploadAttachment(ctx context.Context, client *whatsmeow.Client, attachment *stagedAttachment, caption string) (*waE2E.Message, error) {
	kind := attachment.mediaKind()
	encrypted, err := os.CreateTemp("", "watauri-encrypted-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(encrypted.Name())
	defer encrypted.Close()
	uploaded, err := client.UploadReader(ctx, attachment.file, encrypted, kind)
	if err != nil {
		return nil, err
	}
	url, directPath, mediaType := proto.String(uploaded.URL), proto.String(uploaded.DirectPath), proto.String(attachment.mime)
	length := proto.Uint64(uploaded.FileLength)
	var wire waE2E.Message
	switch kind {
	case whatsmeow.MediaImage:
		wire.ImageMessage = &waE2E.ImageMessage{URL: url, DirectPath: directPath, Mimetype: mediaType,
			FileLength: length, FileSHA256: uploaded.FileSHA256, FileEncSHA256: uploaded.FileEncSHA256,
			MediaKey: uploaded.MediaKey, Caption: proto.String(caption)}
	case whatsmeow.MediaVideo:
		wire.VideoMessage = &waE2E.VideoMessage{URL: url, DirectPath: directPath, Mimetype: mediaType,
			FileLength: length, FileSHA256: uploaded.FileSHA256, FileEncSHA256: uploaded.FileEncSHA256,
			MediaKey: uploaded.MediaKey, Caption: proto.String(caption)}
	case whatsmeow.MediaAudio:
		wire.AudioMessage = &waE2E.AudioMessage{URL: url, DirectPath: directPath, Mimetype: mediaType,
			FileLength: length, FileSHA256: uploaded.FileSHA256, FileEncSHA256: uploaded.FileEncSHA256,
			MediaKey: uploaded.MediaKey}
	default:
		wire.DocumentMessage = &waE2E.DocumentMessage{URL: url, DirectPath: directPath, Mimetype: mediaType,
			FileLength: length, FileSHA256: uploaded.FileSHA256, FileEncSHA256: uploaded.FileEncSHA256,
			MediaKey: uploaded.MediaKey, Caption: proto.String(caption), FileName: proto.String(attachment.name)}
	}
	if wire.DocumentMessage != nil && caption != "" {
		return &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &wire}}, nil
	}
	return &wire, nil
}

type downloadableAttachment interface {
	proto.Message
	whatsmeow.DownloadableMessage
	GetMimetype() string
	GetFileLength() uint64
}

func getAttachment(wire *waE2E.Message) (kind, caption, name string, media downloadableAttachment) {
	if inner := wire.GetDocumentWithCaptionMessage().GetMessage(); inner != nil {
		wire = inner
	}
	switch {
	case wire.GetStickerMessage() != nil:
		return "sticker", "", "", wire.GetStickerMessage()
	case wire.GetImageMessage() != nil:
		image := wire.GetImageMessage()
		return "image", image.GetCaption(), "", image
	case wire.GetVideoMessage() != nil:
		video := wire.GetVideoMessage()
		return "video", video.GetCaption(), "", video
	case wire.GetAudioMessage() != nil:
		return "audio", "", "", wire.GetAudioMessage()
	case wire.GetDocumentMessage() != nil:
		document := wire.GetDocumentMessage()
		return "document", document.GetCaption(), document.GetFileName(), document
	default:
		return "", "", "", nil
	}
}

func attachmentFromMessage(wire *waE2E.Message, downloadable bool) (kind, caption, name string, payload []byte) {
	kind, caption, name, media := getAttachment(wire)
	if wire.GetAudioMessage().GetViewOnce() || wire.GetImageMessage().GetViewOnce() || wire.GetVideoMessage().GetViewOnce() {
		return kind, "", "", nil
	}
	if !downloadable || media == nil || media.GetDirectPath() == "" {
		return kind, caption, "", nil
	}
	name = attachmentFilename(name)
	if name == "" {
		name = kind
		mediaType, _, _ := mime.ParseMediaType(media.GetMimetype())
		if extensions, _ := mime.ExtensionsByType(mediaType); len(extensions) > 0 {
			name += extensions[0]
		}
	}
	// Keep download fields and bounded inline image/video thumbnails.
	clean := proto.Clone(media)
	fields := clean.ProtoReflect()
	fields.Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch field.Name() {
		case "JPEGThumbnail":
			if (kind != "image" && kind != "video") || len(fields.Get(field).Bytes()) > 128<<10 {
				fields.Clear(field)
			}
		case "PTT", "seconds", "width", "height", "isAnimated", "gifPlayback", "directPath", "mediaKey", "fileSHA256", "fileEncSHA256", "fileLength", "mimetype":
		default:
			fields.Clear(field)
		}
		return true
	})
	fields.SetUnknown(nil)
	var reference waE2E.Message
	switch value := clean.(type) {
	case *waE2E.StickerMessage:
		reference.StickerMessage = value
	case *waE2E.ImageMessage:
		reference.ImageMessage = value
	case *waE2E.VideoMessage:
		reference.VideoMessage = value
	case *waE2E.AudioMessage:
		reference.AudioMessage = value
	case *waE2E.DocumentMessage:
		reference.DocumentMessage = value
	}
	payload, err := proto.Marshal(&reference)
	if err != nil {
		return kind, caption, "", nil
	}
	return kind, caption, name, payload
}

func localMedia(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		origin := r.Header.Get("Origin")
		desktop := origin == "" && r.Host == "127.0.0.1:8090" && r.Header.Get("Sec-Fetch-Site") == ""
		browser := (r.Host == "localhost:8090" || r.Host == "127.0.0.1:8090") &&
			(origin == "http://localhost:3000" || origin == "http://127.0.0.1:3000" ||
				origin == "http://localhost:1420" || origin == "http://127.0.0.1:1420")
		if !net.ParseIP(host).IsLoopback() || (!desktop && !browser) {
			writeJSONError(w, "attachment downloads are local only", http.StatusForbidden)
			return
		}
		if browser {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		}
		next(w, r)
	}
}

func handleAttachmentDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if store == nil {
		writeJSONError(w, "WhatsApp is unavailable", http.StatusServiceUnavailable)
		return
	}
	var name string
	var payload []byte
	err := store.db.QueryRowContext(r.Context(),
		`SELECT attachment_name, media_payload FROM messages WHERE id = ? AND chat_jid = ? AND media_payload IS NOT NULL`,
		r.PathValue("messageId"), r.URL.Query().Get("chatId")).Scan(&name, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSONError(w, "attachment is unavailable", http.StatusNotFound)
		return
	}
	var wire waE2E.Message
	if err != nil || proto.Unmarshal(payload, &wire) != nil {
		writeJSONError(w, "could not load attachment", http.StatusInternalServerError)
		return
	}
	_, _, _, media := getAttachment(&wire)
	if media == nil {
		writeJSONError(w, "attachment is unavailable", http.StatusNotFound)
		return
	}
	if r.URL.Query().Get("preview") == "metadata" {
		thumbnail := wire.GetImageMessage().GetJPEGThumbnail()
		if thumbnail == nil {
			thumbnail = wire.GetVideoMessage().GetJPEGThumbnail()
		}
		contentType, _, _ := mime.ParseMediaType(media.GetMimetype())
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"mime": contentType, "thumbnail": thumbnail, "size": media.GetFileLength()})
		return
	}
	if wa == nil {
		writeJSONError(w, "WhatsApp is unavailable", http.StatusServiceUnavailable)
		return
	}
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil {
		writeJSONError(w, "WhatsApp is unavailable", http.StatusServiceUnavailable)
		return
	}
	file, err := os.CreateTemp("", "watauri-download-*")
	if err != nil {
		writeJSONError(w, "could not stage download", http.StatusInternalServerError)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if err := client.DownloadToFile(ctx, media, file); err != nil {
		writeJSONError(w, "WhatsApp could not retrieve this attachment", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, time.Time{}, file)
}
