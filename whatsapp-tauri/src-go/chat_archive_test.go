package main

import (
	"context"
	"errors"
	"go.mau.fi/whatsmeow/appstate"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func TestArchiveOrderingAndAlias(t *testing.T) {
	newTestStore(t)
	lid := types.NewJID("9", types.HiddenUserServer)
	phone := "1@s.whatsapp.net"
	if err := store.applyChatArchive(lid, true, 200); err != nil {
		t.Fatal(err)
	}
	if chats, err := store.GetChats(); err != nil || len(chats) != 0 {
		t.Fatalf("placeholder visible: %+v %v", chats, err)
	}
	if err := store.UpsertHistoryChat(Chat{ID: phone, IsPinned: true, PinChangedAt: 100}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertJIDMapping(lid.String(), phone); err != nil {
		t.Fatal(err)
	}
	if err := store.applyChatArchive(lid, false, 150); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertHistoryChat(Chat{ID: phone, IsArchivedSet: true, IsPinned: true}); err != nil {
		t.Fatal(err)
	}
	chats, err := store.GetChats()
	if err != nil || len(chats) != 1 || chats[0].ID != phone || !chats[0].IsArchived || chats[0].IsPinned {
		t.Fatalf("archive: %+v %v", chats, err)
	}
	if err := store.applyChatArchive(lid, false, 300); err != nil {
		t.Fatal(err)
	}
	chats, err = store.GetChats()
	if err != nil || len(chats) != 1 || chats[0].IsArchived || chats[0].IsPinned {
		t.Fatalf("unarchive: %+v %v", chats, err)
	}
}

func TestArchiveLiveMessages(t *testing.T) {
	newTestStore(t)
	jid := types.NewJID("1", types.GroupServer)
	if err := store.UpsertHistoryChat(Chat{ID: jid.String(), IsArchived: true, IsArchivedSet: true}); err != nil {
		t.Fatal(err)
	}
	insert := func(id string, seconds int64, live, own, want bool) {
		t.Helper()
		if err := store.InsertMessage(Message{ID: id, ChatJID: jid.String(), SenderID: "2@s.whatsapp.net", Timestamp: time.Unix(seconds, 0).UTC().Format(time.RFC3339), IsFromMe: own}, live); err != nil {
			t.Fatal(err)
		}
		chats, err := store.GetChats()
		if err != nil || len(chats) != 1 || chats[0].IsArchived != want {
			t.Fatalf("%s: %+v %v", id, chats, err)
		}
	}
	insert("unknown", 1, true, false, true)
	if err := store.setAutoUnarchive(false, 0); err != nil {
		t.Fatal(err)
	}
	insert("keep", 2, true, false, true)
	if err := store.setAutoUnarchive(true, 100); err != nil {
		t.Fatal(err)
	}
	if err := store.setAutoUnarchive(false, 0); err != nil {
		t.Fatal(err)
	}
	insert("history", 3, false, false, true)
	insert("own", 4, true, true, true)
	insert("new", 5, true, false, false)
	if err := store.applyChatArchive(jid, true, 7000); err != nil {
		t.Fatal(err)
	}
	insert("new", 5, true, false, true)
	insert("delayed", 6, true, false, true)
	insert("next", 8, true, false, false)
}

func TestArchiveEndpoint(t *testing.T) {
	newTestStore(t)
	old := wa
	wa = &WAManager{store: store}
	t.Cleanup(func() { wa = old })
	if err := store.UpsertHistoryChat(Chat{ID: "1@g.us"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, id, body string
		want             int
	}{
		{"POST", "1", "{}", 405}, {"PUT", "1", "{}", 400}, {"PUT", "1", `{"archived":false}`, 204}, {"PUT", "2", `{"archived":true}`, 404}, {"PUT", "1", `{"archived":true}`, 503}, {"PUT", "1", `{"archived":false}`, 204},
	} {
		r := httptest.NewRequest(tc.method, "/api/chats/"+tc.id+"@g.us/archive", strings.NewReader(tc.body))
		w := httptest.NewRecorder()
		handleMessages(w, r)
		if w.Code != tc.want {
			t.Errorf("%+v: %d", tc, w.Code)
		}
	}
}

func TestArchivePatchAndAcknowledgement(t *testing.T) {
	newTestStore(t)
	jid := types.NewJID("123", types.GroupServer)
	msg := Message{ID: "last", ChatJID: jid.String(), SenderID: "2@s.whatsapp.net", Timestamp: "2026-01-01T00:00:00Z"}
	if err := store.InsertMessage(msg, true); err != nil {
		t.Fatal(err)
	}
	if err := store.applyChatPin(jid, true, 10); err != nil {
		t.Fatal(err)
	}
	for _, reject := range []bool{true, false} {
		w := httptest.NewRecorder()
		syncChatArchive(w, httptest.NewRequest("PUT", "/", nil), jid, true, func(_ context.Context, patch appstate.PatchInfo) error {
			if len(patch.Mutations) != 2 || patch.Mutations[1].Value.GetPinAction() == nil || patch.Mutations[1].Value.GetPinAction().GetPinned() {
				t.Fatalf("missing unpin: %+v", patch)
			}
			action := patch.Mutations[0].Value.GetArchiveChatAction()
			r := action.GetMessageRange()
			if !action.GetArchived() || len(r.GetMessages()) != 1 || r.GetLastMessageTimestamp() != time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix() {
				t.Fatalf("archive range: %v", action)
			}
			key := r.GetMessages()[0].GetKey()
			if key.GetID() != msg.ID || key.GetRemoteJID() != jid.String() || key.GetParticipant() != msg.SenderID || key.GetFromMe() {
				t.Fatalf("message key: %v", key)
			}
			if reject {
				return errors.New("rejected")
			}
			return nil
		})
		want := 204
		if reject {
			want = 502
		}
		chats, err := store.GetChats()
		if w.Code != want || err != nil || len(chats) != 1 || chats[0].IsArchived == reject || chats[0].IsPinned != reject {
			t.Fatalf("reject %v: %d %+v %v", reject, w.Code, chats, err)
		}
	}
}
