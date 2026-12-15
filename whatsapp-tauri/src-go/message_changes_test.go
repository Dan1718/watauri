package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestMessageChangesPersistAndRefresh(t *testing.T) {
	newTestStore(t)
	original := Message{ID: "two", ChatJID: "c1", SenderID: "sender", Text: "original", Timestamp: "2026-01-01T00:00:01Z", Status: "received", MediaType: "image", AttachmentName: "photo.png", MediaPayload: []byte{1}}
	apply := func(kind, text string, at int64) {
		t.Helper()
		if err := store.changeMessage("c1", messageChange{ID: "two", Kind: kind, At: at, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	apply("edit", "replacement", 20)
	apply("edit", "stale", 10)
	if err := store.migrate(); err != nil {
		t.Fatal(err)
	}
	insertTestMessages(t, Message{ID: "one", Text: "earlier", Timestamp: "2026-01-01T00:00:00Z", Status: "received"}, original)
	read := func(after *messageCursor) ([]Message, int64) {
		t.Helper()
		rows, _, rev, err := store.GetMessages("c1", 10, nil, after)
		if err != nil {
			t.Fatal(err)
		}
		return rows, rev
	}
	rows, rev := read(nil)
	if len(rows) != 2 || rows[1].Text != "replacement" || rows[1].Change != "edit" || rows[1].AttachmentName != "photo.png" {
		t.Fatalf("edited rows %+v", rows)
	}
	for _, q := range []string{"original", "replacement"} {
		found, err := store.SearchMessages(t.Context(), messageSearch{expression: searchExpression(q), limit: 10})
		if err != nil || (len(found) == 1) != (q == "replacement") {
			t.Fatalf("search %s %v %v", q, found, err)
		}
	}
	checkFiltered := func() {
		t.Helper()
		found, err := store.SearchMessages(t.Context(), messageSearch{senders: []string{"sender"}, limit: 10})
		if err != nil || len(found) != 1 || found[0].ID != "one" {
			t.Fatalf("sender search after removal %+v %v", found, err)
		}
	}
	apply("revoke", "", 21)
	checkFiltered()
	apply("edit", "late", 22)
	rows, rev = read(&messageCursor{Mode: "after", Revision: rev})
	if len(rows) != 1 || rows[0].Change != "revoke" || rows[0].Text != "" || rows[0].Unread || rows[0].MediaType != "" || rows[0].AttachmentName != "" {
		t.Fatalf("revoke %+v", rows)
	}
	apply("delete", "", 23)
	checkFiltered()
	apply("revoke", "", 24)
	if _, err := store.InsertHistoryMessages([]Message{original}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.migrate(); err != nil {
		t.Fatal(err)
	}
	rows, _ = read(&messageCursor{Mode: "after", Revision: rev})
	if len(rows) != 1 || rows[0].Change != "delete" {
		t.Fatalf("delta %+v", rows)
	}
	rows, _ = read(nil)
	if len(rows) != 1 || rows[0].ID != "one" {
		t.Fatalf("timeline %+v", rows)
	}
	chats, err := store.GetChats()
	if err != nil || len(chats) != 1 || chats[0].LastMessage.ID != "one" || chats[0].UnreadCount != 1 {
		t.Fatalf("preview %+v %v", chats, err)
	}
}

func TestIncomingMessageChange(t *testing.T) {
	newTestStore(t)
	chat := types.NewJID("123", types.GroupServer)
	sender := types.NewJID("456", types.DefaultUserServer)
	original := Message{ID: "original", ChatJID: chat.String(), SenderID: sender.String(), Text: "old", Timestamp: "2026-01-01T00:00:01Z", Status: "received"}
	wire := (&whatsmeow.Client{}).BuildEdit(chat, original.ID, editContent("image", "caption", nil))
	evt := &events.Message{RawMessage: wire, Message: wire.GetEditedMessage().GetMessage()}
	evt.Info.Chat = chat
	evt.Info.Sender = sender
	manager := WAManager{store: store}
	if ok := manager.storeMessageEvent(evt, "live"); !ok {
		t.Fatal("edit inserted as new message")
	}
	if _, err := store.InsertHistoryMessages([]Message{original}, nil); err != nil {
		t.Fatal(err)
	}
	evt.Message = evt.Message.GetProtocolMessage().GetEditedMessage()
	if c, ok := eventChange(evt); !ok || c.Text != "caption" || c.ID != original.ID {
		t.Fatalf("history edit %+v", c)
	}
	evt.RawMessage = nil
	evt.Message = &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Key: &waCommon.MessageKey{ID: proto.String(original.ID)}, Type: waE2E.ProtocolMessage_REVOKE.Enum()}}
	evt.Info.Sender = types.NewJID("999", types.DefaultUserServer)
	for _, admin := range []bool{false, true} {
		if admin {
			evt.Info.Edit = types.EditAttributeAdminRevoke
		}
		manager.storeMessageEvent(evt, "live")
		rows, _, _, err := store.GetMessages(chat.String(), 10, nil, nil)
		if err != nil || len(rows) != 1 || (rows[0].Change == "revoke") != admin || (!admin && rows[0].Text != "caption") {
			t.Fatalf("admin %v %+v %v", admin, rows, err)
		}
	}
}

func TestChangePermissionsAndPatch(t *testing.T) {
	newTestStore(t)
	chat := types.NewJID("123", types.DefaultUserServer)
	at := time.Now().Add(-72 * time.Hour)
	patch := deletionPatch(chat, "m", true, at)
	mutation := patch.Mutations[0]
	if strings.Join(mutation.Index, "/") != "deleteMessageForMe/123@s.whatsapp.net/m/1/0" || mutation.Version != 3 || mutation.Value.GetDeleteMessageForMeAction().GetMessageTimestamp() != at.Unix() {
		t.Fatal("invalid app state patch")
	}
	for _, own := range []bool{true, false} {
		id := "m"
		if !own {
			id = "other"
			at = time.Now()
		}
		if err := store.InsertMessage(Message{ID: id, ChatJID: chat.String(), SenderID: "sender", IsFromMe: own, Timestamp: at.Format(time.RFC3339), Text: "hello"}, true); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"edit", "revoke"} {
			r := httptest.NewRequest("POST", "/api/chats/"+chat.String()+"/change", strings.NewReader(`{"id":"`+id+`","kind":"`+kind+`","text":"new"}`))
			w := httptest.NewRecorder()
			handleMessages(w, r)
			if w.Code != 403 {
				t.Fatalf("code %d: %s", w.Code, w.Body)
			}
		}
	}
}

func TestPendingPersonalDeletionFollowsChatMapping(t *testing.T) {
	newTestStore(t)
	const phone = "123@s.whatsapp.net"
	const lid = "456@lid"
	if err := store.changeMessage(lid, messageChange{Kind: "delete", ID: "hidden", At: 30}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertJIDMapping(lid, phone); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertHistoryMessages([]Message{{ID: "hidden", ChatJID: phone, SenderID: phone, Timestamp: "2026-01-01T00:00:00Z", Text: "secret", Status: "received"}}, nil); err != nil {
		t.Fatal(err)
	}
	rows, _, _, err := store.GetMessages(phone, 10, nil, nil)
	if err != nil || len(rows) != 0 {
		t.Fatalf("hidden message reappeared %v %v", rows, err)
	}
	var count int
	if err := store.db.QueryRow("SELECT COUNT(*) FROM pending_changes").Scan(&count); err != nil || count != 0 {
		t.Fatalf("pending %d %v", count, err)
	}
}
