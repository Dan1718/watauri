package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func TestChatPinSyncOrdering(t *testing.T) {
	newTestStore(t)
	a := types.NewJID("1", types.DefaultUserServer)
	b := types.NewJID("2", types.GroupServer)
	apply := func(id types.JID, pin bool, ts int64) {
		t.Helper()
		if err := store.applyChatPin(id, pin, ts); err != nil {
			t.Fatal(err)
		}
	}
	apply(a, true, 100)
	apply(b, true, 200)
	if err := store.UpsertHistoryChat(Chat{ID: a.String(), LastMessageTimestamp: "2026-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	chats, err := store.GetChats()
	if err != nil || len(chats) != 2 || chats[0].ID != b.String() || !chats[0].IsGroup || !chats[1].IsPinned || chats[1].PinChangedAt != 100 {
		t.Fatalf("pins: %+v %v", chats, err)
	}
	apply(b, false, 300)
	apply(b, true, 250)
	if err := store.UpsertHistoryChat(Chat{ID: b.String(), IsPinned: true}); err != nil {
		t.Fatal(err)
	}
	chats, err = store.GetChats()
	if err != nil || len(chats) != 2 || chats[0].ID != a.String() || chats[1].IsPinned {
		t.Fatalf("stale pin: %+v %v", chats, err)
	}
}

func TestChatPinEndpoint(t *testing.T) {
	newTestStore(t)
	old := wa
	wa = &WAManager{store: store}
	t.Cleanup(func() { wa = old })
	for _, id := range []string{"1@g.us", "2@g.us", "3@g.us", "4@g.us"} {
		if err := store.UpsertHistoryChat(Chat{ID: id, IsPinned: id != "4@g.us"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		id, body string
		want     int
	}{
		{"1", "{}", 400}, {"1", `{"pinned":true}`, 204}, {"4", `{"pinned":true}`, 409}, {"1", `{"pinned":false}`, 503}, {"5", `{"pinned":true}`, 404},
	} {
		r := httptest.NewRequest("POST", "/api/chats/"+tc.id+"@g.us/pin", strings.NewReader(tc.body))
		w := httptest.NewRecorder()
		handleMessages(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s: got %d want %d", tc.id, tc.body, w.Code, tc.want)
		}
	}
	var count int
	if err := store.db.QueryRow("SELECT count(*) FROM chats WHERE is_pinned=1").Scan(&count); err != nil || count != 3 {
		t.Fatalf("pins after rejected changes: %d %v", count, err)
	}
}

func TestEarlyChatPinAlias(t *testing.T) {
	newTestStore(t)
	lid := types.NewJID("9", types.HiddenUserServer)
	phone := "1@s.whatsapp.net"
	if err := store.applyChatPin(lid, false, 100); err != nil {
		t.Fatal(err)
	}
	if chats, err := store.GetChats(); err != nil || len(chats) != 0 {
		t.Fatalf("phantom chat: %v %v", chats, err)
	}
	if err := store.applyChatPin(lid, true, 200); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertJIDMapping(lid.String(), phone); err != nil {
		t.Fatal(err)
	}
	if chats, err := store.GetChats(); err != nil || len(chats) != 1 || chats[0].ID != phone || !chats[0].IsPinned {
		t.Fatalf("alias: %v %v", chats, err)
	}
}
