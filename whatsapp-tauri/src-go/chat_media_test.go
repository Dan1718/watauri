package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestArchiveOrderingAndAlias(t *testing.T) {
	newTestStore(t)
	lid, phone := types.NewJID("9", types.HiddenUserServer), "1@s.whatsapp.net"
	must(t, store.applyChatArchive(lid, true, 200))
	eq(t, len(getChats(t)), 0)
	must(t, store.UpsertChat(Chat{ID: phone, IsPinned: true, PinChangedAt: 100}))
	must(t, store.UpsertJIDMapping(lid.String(), phone))
	must(t, store.applyChatArchive(lid, false, 150))
	must(t, store.UpsertChat(Chat{ID: phone, IsArchivedSet: true, IsPinned: true}))
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].ID != phone || !chats[0].IsArchived || chats[0].IsPinned, "archive: %+v", chats)
	must(t, store.applyChatArchive(lid, false, 300))
	chats = getChats(t)
	failf(t, len(chats) != 1 || chats[0].IsArchived || chats[0].IsPinned, "unarchive: %+v", chats)
}

func TestArchiveLiveMessages(t *testing.T) {
	newTestStore(t)
	jid := types.NewJID("1", types.GroupServer)
	must(t, store.UpsertChat(Chat{ID: jid.String(), IsArchived: true, IsArchivedSet: true}))
	insert := func(id string, seconds int64, live, own, want bool) {
		t.Helper()
		insertMsg(t, Message{ID: id, ChatJID: jid.String(), SenderID: "2@s.whatsapp.net", Timestamp: time.Unix(seconds, 0).UTC().Format(time.RFC3339), IsFromMe: own}, live)
		chats := getChats(t)
		failf(t, len(chats) != 1 || chats[0].IsArchived != want, "%s: %+v", id, chats)
	}
	insert("unknown", 1, true, false, true)
	must(t, store.setAutoUnarchive(false, 0))
	insert("keep", 2, true, false, true)
	must(t, store.setAutoUnarchive(true, 100))
	must(t, store.setAutoUnarchive(false, 0))
	insert("history", 3, false, false, true)
	insert("own", 4, true, true, true)
	insert("new", 5, true, false, false)
	must(t, store.applyChatArchive(jid, true, 7000))
	insert("new", 5, true, false, true)
	insert("delayed", 6, true, false, true)
	insert("next", 8, true, false, false)
}

func TestArchiveEndpoint(t *testing.T) {
	newTestStore(t)
	withTempWA(t, &WAManager{store: store})
	must(t, store.UpsertChat(Chat{ID: "1@g.us"}))
	for _, tc := range []struct {
		method, id, body string
		want             int
	}{
		{"POST", "1", "{}", 405}, {"PUT", "1", "{}", 400}, {"PUT", "1", `{"archived":false}`, 204},
		{"PUT", "2", `{"archived":true}`, 404}, {"PUT", "1", `{"archived":true}`, 503}, {"PUT", "1", `{"archived":false}`, 204},
	} {
		eq(t, (doReq(handleMessages, tc.method, "/api/chats/"+tc.id+"@g.us/archive", tc.body)).Code, tc.want)
	}
}

func TestArchivePatchAndAcknowledgement(t *testing.T) {
	newTestStore(t)
	jid := types.NewJID("123", types.GroupServer)
	msg := Message{ID: "last", ChatJID: jid.String(), SenderID: "2@s.whatsapp.net", Timestamp: "2026-01-01T00:00:00Z"}
	insertMsg(t, msg, true)
	must(t, store.applyChatPin(jid, true, 10))
	for _, reject := range []bool{true, false} {
		w := httptest.NewRecorder()
		syncChatArchive(w, httptest.NewRequest("PUT", "/", nil), jid, true, func(_ context.Context, patch appstate.PatchInfo) error {
			failf(t, len(patch.Mutations) != 2 || patch.Mutations[1].Value.GetPinAction() == nil || patch.Mutations[1].Value.GetPinAction().GetPinned(), "missing unpin: %+v", patch)
			action := patch.Mutations[0].Value.GetArchiveChatAction()
			r := action.GetMessageRange()
			failf(t, !action.GetArchived() || len(r.GetMessages()) != 1 || r.GetLastMessageTimestamp() != time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix(), "archive range: %v", action)
			key := r.GetMessages()[0].GetKey()
			failf(t, key.GetID() != msg.ID || key.GetRemoteJID() != jid.String() || key.GetParticipant() != msg.SenderID || key.GetFromMe(), "message key: %v", key)
			if reject {
				return errors.New("rejected")
			}
			return nil
		})
		want := 204
		if reject {
			want = 502
		}
		chats := getChats(t)
		failf(t, w.Code != want || len(chats) != 1 || chats[0].IsArchived == reject || chats[0].IsPinned != reject, "reject %v: %d %+v", reject, w.Code, chats)
	}
}

func TestChatPinSyncOrdering(t *testing.T) {
	newTestStore(t)
	a, b := types.NewJID("1", types.DefaultUserServer), types.NewJID("2", types.GroupServer)
	must(t, store.applyChatPin(a, true, 100))
	must(t, store.applyChatPin(b, true, 200))
	must(t, store.UpsertChat(Chat{ID: a.String(), LastMessageTimestamp: "2026-01-01T00:00:00Z"}))
	chats := getChats(t)
	failf(t, len(chats) != 2 || chats[0].ID != b.String() || !chats[0].IsGroup || !chats[1].IsPinned || chats[1].PinChangedAt != 100, "pins: %+v", chats)
	must(t, store.applyChatPin(b, false, 300))
	must(t, store.applyChatPin(b, true, 250))
	must(t, store.UpsertChat(Chat{ID: b.String(), IsPinned: true}))
	chats = getChats(t)
	failf(t, len(chats) != 2 || chats[0].ID != a.String() || chats[1].IsPinned, "stale pin: %+v", chats)
}

func TestChatPinEndpoint(t *testing.T) {
	newTestStore(t)
	withTempWA(t, &WAManager{store: store})
	for _, id := range []string{"1@g.us", "2@g.us", "3@g.us", "4@g.us"} {
		must(t, store.UpsertChat(Chat{ID: id, IsPinned: id != "4@g.us"}))
	}
	for _, tc := range []struct {
		id, body string
		want     int
	}{
		{"1", "{}", 400}, {"1", `{"pinned":true}`, 204}, {"4", `{"pinned":true}`, 409}, {"1", `{"pinned":false}`, 503}, {"5", `{"pinned":true}`, 404},
	} {
		eq(t, (doReq(handleMessages, "POST", "/api/chats/"+tc.id+"@g.us/pin", tc.body)).Code, tc.want)
	}
	eq(t, queryVal[int](t, store.db, "SELECT count(*) FROM chats WHERE is_pinned=1"), 3)
}

func TestEarlyChatPinAlias(t *testing.T) {
	newTestStore(t)
	lid, phone := types.NewJID("9", types.HiddenUserServer), "1@s.whatsapp.net"
	must(t, store.applyChatPin(lid, false, 100))
	eq(t, len(getChats(t)), 0)
	must(t, store.applyChatPin(lid, true, 200))
	must(t, store.UpsertJIDMapping(lid.String(), phone))
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].ID != phone || !chats[0].IsPinned, "alias: %v", chats)
}

func TestAvatarMetadataPersistsOpaqueLocalURLs(t *testing.T) {
	newTestStore(t)
	ctx := t.Context()
	must(t, store.UpsertContact(User{ID: "contact@s.whatsapp.net"}))
	must(t, store.UpsertChat(Chat{ID: "group@g.us", IsGroup: true}))
	const contactID, groupID = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	must(t, store.SaveAvatarContext(ctx, "contact@s.whatsapp.net", contactID, "contact-picture", false))
	must(t, store.SaveAvatarContext(ctx, "group@g.us", groupID, "group-picture", true))
	contacts := mustVal(store.GetContacts())(t)
	failf(t, len(contacts) != 1 || contacts[0].Avatar != "/api/avatars/"+contactID, "contact avatar URL = %+v", contacts)
	assetID, picID, err := store.AvatarMetadataContext(ctx, "contact@s.whatsapp.net", false)
	failf(t, err != nil || assetID != contactID || picID != "contact-picture", "contact avatar metadata = (%q, %q, %v)", assetID, picID, err)
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].Avatar == nil || *chats[0].Avatar != "/api/avatars/"+groupID, "group avatar = %+v", chats)
	eq(t, mustVal(store.ClearAvatarContext(ctx, "contact@s.whatsapp.net", false))(t), contactID)
	contact, found, err := resolveChatContact(ctx, store.db, "contact@s.whatsapp.net")
	failf(t, err != nil || !found || contact.Avatar != "", "contact lookup after avatar removal = %+v, found=%v, err=%v", contact, found, err)
}

func TestHandleAvatarServesOnlyOpaqueLocalAssets(t *testing.T) {
	newTestStore(t)
	store.avatarDir = t.TempDir()
	const id = "0123456789abcdef0123456789abcdef"
	image := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x00}
	must(t, os.WriteFile(filepath.Join(store.avatarDir, id), image, 0o600))
	res := doReq(handleAvatar, http.MethodGet, "/api/avatars/"+id, "")
	failf(t, res.Code != http.StatusOK || res.Header().Get("Content-Type") != "image/png" || res.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(res.Body.Bytes(), image), "GET avatar: code=%d ct=%q body=%x", res.Code, res.Header().Get("Content-Type"), res.Body.Bytes())
	for _, p := range []string{"/api/avatars/../userdata.db", "/api/avatars/" + id + "/extra", "/api/avatars/" + strings.Repeat("a", 31), "/api/avatars/" + strings.Repeat("g", 32)} {
		eq(t, doReq(handleAvatar, http.MethodGet, p, "").Code, http.StatusNotFound)
	}
	eq(t, doReq(handleAvatar, http.MethodPost, "/api/avatars/"+id, "").Code, http.StatusMethodNotAllowed)
}

func TestAvatarMigrationDropsRemoteURLs(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertContact(User{ID: "contact@s.whatsapp.net", Avatar: "https://cdn.example/avatar.jpg"}))
	mustExec(t, store.db, `UPDATE contacts SET avatar = 'https://cdn.example/avatar.jpg' WHERE jid = 'contact@s.whatsapp.net'`)
	must(t, store.migrate())
	contacts := mustVal(store.GetContacts())(t)
	failf(t, len(contacts) != 1 || contacts[0].Avatar != "" || strings.HasPrefix(contacts[0].Avatar, "http"), "legacy remote avatar was returned: %+v", contacts)
}

func TestAttachmentUploadStagesSingleUseFile(t *testing.T) {
	content := []byte("%PDF-1.7\nexample PDF")
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part := mustVal(mw.CreateFormFile("file", "example.pdf"))(t)
	mustVal(part.Write(content))(t)
	must(t, mw.Close())
	req := httptest.NewRequest(http.MethodPost, "/api/media/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res := httptest.NewRecorder()
	handleAttachmentUpload(res, req)
	failf(t, res.Code != http.StatusCreated, "upload returned %d: %s", res.Code, res.Body.String())
	var token struct{ ID string }
	must(t, json.Unmarshal(res.Body.Bytes(), &token))
	att := takeAttachment(token.ID)
	failIf(t, att == nil, "upload token did not resolve")
	defer att.close()
	read := make([]byte, len(content))
	failf(t, att.name != "example.pdf" || att.mediaKind() != whatsmeow.MediaDocument, "unexpected staged metadata: %s, %s", att.name, att.mime)
	_, err := att.file.Read(read)
	failf(t, err != nil || !bytes.Equal(read, content), "staged file mismatch: %q, %v", read, err)
	failIf(t, takeAttachment(token.ID) != nil, "upload token could be used twice")
}

func TestAttachmentReferencesPersistWithoutExposingDownloadKeys(t *testing.T) {
	newTestStore(t)
	wire := &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		FileName: proto.String("example.pdf"), Caption: proto.String("example"),
		URL: proto.String("https://ignored.invalid/file"), DirectPath: proto.String("/document?q=1"),
		MediaKey: []byte{1, 2, 3}, FileSHA256: []byte{4, 5, 6}, FileEncSHA256: []byte{7, 8, 9}, Mimetype: proto.String("application/pdf"),
	}}
	kind, caption, name, payload := attachmentFromMessage(wire, true)
	failf(t, kind != "document" || caption != "example" || name != "example.pdf", "unexpected attachment metadata: %s, %s, %s", kind, caption, name)
	msg := Message{ID: "live", ChatJID: "c1", SenderID: "sender", Text: caption, Timestamp: "2026-01-01T00:00:00Z", Status: "received", MediaType: kind, AttachmentName: name, MediaPayload: payload}
	insertMsg(t, msg, true)
	msg.ID = "history"
	insertHist(t, []Message{msg}, nil)
	code, page := getMessagePage(t, "/api/chats/c1")
	failf(t, code != http.StatusOK || len(page.Messages) != 2, "unexpected message page: %d, %+v", code, page)
	for _, m := range page.Messages {
		failf(t, m.AttachmentName != name || m.MediaType != kind || len(m.MediaPayload) != 0, "unexpected public attachment fields: %+v", m)
		var restored waE2E.Message
		must(t, proto.Unmarshal(queryVal[[]byte](t, store.db, "SELECT media_payload FROM messages WHERE id = ?", m.ID), &restored))
		doc := restored.GetDocumentMessage()
		failf(t, doc.GetDirectPath() != wire.DocumentMessage.GetDirectPath() || !bytes.Equal(doc.GetMediaKey(), wire.DocumentMessage.GetMediaKey()) || !bytes.Equal(doc.GetFileSHA256(), wire.DocumentMessage.GetFileSHA256()) || !bytes.Equal(doc.GetFileEncSHA256(), wire.DocumentMessage.GetFileEncSHA256()) || doc.GetURL() != "", "unexpected persisted download reference: %v", doc)
	}
}

func TestViewOnceAttachmentHasNoDownloadReference(t *testing.T) {
	wire := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/image?q=1"), ViewOnce: proto.Bool(true), Caption: proto.String("private")}}
	kind, caption, name, payload := attachmentFromMessage(wire, true)
	failIf(t, kind != "image" || caption != "" || name != "" || len(payload) != 0, "view-once attachment exposed content")
}

func TestLocalPreviewMetadata(t *testing.T) {
	newTestStore(t)
	wire := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{DirectPath: proto.String("/video"), Mimetype: proto.String("video/mp4"), JPEGThumbnail: []byte("abc"), MediaKey: []byte("secret")}}
	kind, _, name, payload := attachmentFromMessage(wire, true)
	insertMsg(t, Message{ID: "clip", ChatJID: "c1", SenderID: "sender", Timestamp: "2026-01-01T00:00:00Z", Status: "received", MediaType: kind, AttachmentName: name, MediaPayload: payload}, false)
	req := httptest.NewRequest("GET", "http://127.0.0.1:8090/api/media/clip?chatId=c1&preview=metadata", nil)
	req.RemoteAddr = "127.0.0.1:4567"
	req.SetPathValue("messageId", "clip")
	rec := httptest.NewRecorder()
	localMedia(handleAttachmentDownload)(rec, req)
	failf(t, rec.Code != 200 || rec.Body.String() != "{\"mime\":\"video/mp4\",\"size\":0,\"thumbnail\":\"YWJj\"}\n", "%d %s", rec.Code, rec.Body)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	localMedia(handleAttachmentDownload)(rec, req)
	failIf(t, rec.Code != 403, rec.Code)
}

func TestAttachmentMetadataBatch(t *testing.T) {
	newTestStore(t)
	thumb1 := bytes.Repeat([]byte("a"), 300)
	thumb2 := bytes.Repeat([]byte("b"), 300)
	_, _, name1, p1 := attachmentFromMessage(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{DirectPath: proto.String("/p1"), Mimetype: proto.String("image/jpeg"), FileLength: proto.Uint64(1234), JPEGThumbnail: thumb1}}, true)
	_, _, name2, p2 := attachmentFromMessage(&waE2E.Message{VideoMessage: &waE2E.VideoMessage{DirectPath: proto.String("/p2"), Mimetype: proto.String("video/mp4"), FileLength: proto.Uint64(5678), JPEGThumbnail: thumb2}}, true)
	insertMsg(t, Message{ID: "m1", ChatJID: "c1", SenderID: "s", Timestamp: "2026-01-01T00:00:00Z", Status: "received", MediaType: "image", AttachmentName: name1, MediaPayload: p1}, false)
	insertMsg(t, Message{ID: "m2", ChatJID: "c1", SenderID: "s", Timestamp: "2026-01-01T00:01:00Z", Status: "received", MediaType: "video", AttachmentName: name2, MediaPayload: p2}, false)
	insertMsg(t, Message{ID: "other", ChatJID: "c2", SenderID: "s", Timestamp: "2026-01-01T00:02:00Z", Status: "received", MediaType: "image", AttachmentName: name1, MediaPayload: p1}, false)

	handler := localMedia(handleAttachmentMetadataBatch)
	req := httptest.NewRequest("GET", "http://127.0.0.1:8090/api/media/metadata?chatId=c1&id=m1&id=m2&id=other&id=m1", nil)
	req.RemoteAddr = "127.0.0.1:4567"
	rec := httptest.NewRecorder()
	handler(rec, req)
	failIf(t, rec.Code != 200, rec.Code, rec.Body.String())
	var got map[string]attachmentMetadata
	failIf(t, json.Unmarshal(rec.Body.Bytes(), &got) != nil, rec.Body.String())
	eq(t, len(got), 2)
	eq(t, got["m1"].Mime, "image/jpeg")
	eq(t, got["m1"].Size, uint64(1234))
	failIf(t, !bytes.Equal(got["m1"].Thumbnail, thumb1), "m1 thumb mismatch")
	eq(t, got["m2"].Mime, "video/mp4")
	eq(t, got["m2"].Size, uint64(5678))
	etag := rec.Header().Get("ETag")
	failIf(t, etag == "", "expected ETag on batch metadata response")

	// Matching If-None-Match returns 304 Not Modified with empty body.
	req304 := httptest.NewRequest("GET", "http://127.0.0.1:8090/api/media/metadata?chatId=c1&id=m1&id=m2&id=other", nil)
	req304.RemoteAddr = "127.0.0.1:4567"
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	handler(rec304, req304)
	eq(t, rec304.Code, http.StatusNotModified)
	eq(t, rec304.Body.Len(), 0)

	// Over 50 IDs returns 400.
	q := "chatId=c1"
	for i := range 51 {
		q += fmt.Sprintf("&id=m%d", i)
	}
	reqLimit := httptest.NewRequest("GET", "http://127.0.0.1:8090/api/media/metadata?"+q, nil)
	reqLimit.RemoteAddr = "127.0.0.1:4567"
	recLimit := httptest.NewRecorder()
	handler(recLimit, reqLimit)
	eq(t, recLimit.Code, http.StatusBadRequest)

	// Cross-site requests remain blocked by localMedia.
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	recBlocked := httptest.NewRecorder()
	handler(recBlocked, req)
	eq(t, recBlocked.Code, http.StatusForbidden)
}

func TestBrowserMediaAccess(t *testing.T) {
	const origin = "http://localhost:3000"
	for _, tc := range []struct {
		host, remote, origin string
		status               int
	}{
		{"localhost:8090", "[::1]:5555", origin, 401}, {"127.0.0.1:8090", "127.0.0.1:5555", "http://127.0.0.1:1420", 401},
		{"localhost:8090", "127.0.0.1:5555", "https://example.org", 403}, {"localhost:8090", "192.0.2.1:5555", origin, 403},
		{"example.org:8090", "127.0.0.1:5555", origin, 403}, {"localhost:8090", "127.0.0.1:5555", "null", 403},
	} {
		req := httptest.NewRequest("GET", "http://"+tc.host+"/api/media/id?chatId=c", nil)
		req.RemoteAddr = tc.remote
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Sec-Fetch-Site", "same-site")
		rec := httptest.NewRecorder()
		localMedia(func(w http.ResponseWriter, _ *http.Request) { writeJSONError(w, "Not paired", http.StatusUnauthorized) })(rec, req)
		want := ""
		if tc.status == 401 {
			want = tc.origin
		}
		failf(t, rec.Code != tc.status || rec.Header().Get("Access-Control-Allow-Origin") != want, "%+v: got %d %v", tc, rec.Code, rec.Header())
	}
}

func TestMessageSearch(t *testing.T) {
	newTestStore(t)
	for _, m := range []Message{
		{ID: "a", ChatJID: "one", SenderID: "alice", Text: "Green tea OR coffee", Timestamp: "2026-01-01T00:00:00Z", MediaType: "image"},
		{ID: "b", ChatJID: "two", SenderID: "bob", Text: "Green iced tea", Timestamp: "2026-01-01T00:00:00Z"},
		{ID: "c", ChatJID: "one", SenderID: "self", IsFromMe: true, Timestamp: "2026-01-02T00:00:00Z", MediaType: "image"},
	} {
		insertMsg(t, m, true)
	}
	for query, want := range map[string]string{
		"q=gre+te": "ba", "q=%22green+tea%22": "a", "q=OR": "a", "q=green&chatId=two": "b",
		"senderId=other&senderId=alice": "a", "senderId=me": "c", "mediaType=image": "ca",
		"q=green&mediaType=image&senderId=alice&after=2026-01-01T00:00:00Z&before=2026-01-02T00:00:00Z": "a",
		"after=2026-01-02T00:00:00Z": "c", "q=green&limit=1&offset=1": "a", "q=***": "", "chatId=one": "",
		"senderId=me&senderId=alice": "invalid", "after=9999-01-01T00:00:00Z": "invalid",
		"limit=101": "invalid", "offset=-1": "invalid", "after=bad": "invalid", "mediaType=no": "invalid",
	} {
		t.Run(query, func(t *testing.T) {
			rec := doReq(handleMessageSearch, "GET", "/api/messages/search?"+query, "")
			if want == "invalid" && rec.Code == 400 {
				return
			}
			var rows []Message
			failIf(t, rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &rows) != nil || rows == nil, rec.Code, rec.Body.String())
			eq(t, strings.ReplaceAll(ids(rows), ",", ""), want)
		})
	}
}
