package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReactionRequest(t *testing.T) {
	newTestStore(t)
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"id":"a"}`, 400}, {`{"id":"a","emoji":"hello"}`, 400}, {`{"id":"a","emoji":"😂😂"}`, 400},
		{`{"id":"a","emoji":"👩🏾‍💻"}`, 404}, {`{"id":"a","emoji":""}`, 404},
	} {
		w := httptest.NewRecorder()
		handleMessages(w, httptest.NewRequest("POST", "/api/chats/123@s.whatsapp.net/reactions", strings.NewReader(tc.body)))
		if w.Code != tc.status {
			t.Errorf("%s: status %d", tc.body, w.Code)
		}
	}
}

func TestReactionPages(t *testing.T) {
	newTestStore(t)
	if err := store.InsertMessage(Message{ID: "a", ChatJID: "c1", SenderID: "1", Text: "hi", Timestamp: "2026-01-01T00:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	var revision int64
	for _, emoji := range []string{"👍", "❤️", ""} {
		if err := store.saveReaction(t.Context(), "c1", "a", emoji); err != nil {
			t.Fatal(err)
		}
		for _, url := range []string{"/api/chats/c1", "/api/chats/c1?anchor=message:a"} {
			status, page := getMessagePage(t, url)
			if status != 200 || len(page.Messages) != 1 || page.Messages[0].OwnReaction != emoji {
				t.Fatalf("%s: %+v", url, page)
			}
		}
		var next int64
		if err := store.db.QueryRow("SELECT revision FROM messages WHERE id='a'").Scan(&next); err != nil || next <= revision {
			t.Fatalf("revision %d: %v", next, err)
		}
		revision = next
	}
}
