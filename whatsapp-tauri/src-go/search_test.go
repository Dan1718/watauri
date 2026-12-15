package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMessageSearch(t *testing.T) {
	newTestStore(t)
	for _, m := range []Message{
		{ID: "a", ChatJID: "one", SenderID: "alice", Text: "Green tea OR coffee", Timestamp: "2026-01-01T00:00:00Z", MediaType: "image"},
		{ID: "b", ChatJID: "two", SenderID: "bob", Text: "Green iced tea", Timestamp: "2026-01-01T00:00:00Z"},
		{ID: "c", ChatJID: "one", SenderID: "self", IsFromMe: true, Timestamp: "2026-01-02T00:00:00Z", MediaType: "image"},
	} {
		if err := store.InsertMessage(m, true); err != nil {
			t.Fatal(err)
		}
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
			rec := httptest.NewRecorder()
			handleMessageSearch(rec, httptest.NewRequest("GET", "/api/messages/search?"+query, nil))
			if want == "invalid" && rec.Code == 400 {
				return
			}
			var rows []Message
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &rows) != nil || rows == nil {
				t.Fatal(rec.Code, rec.Body.String())
			}
			var ids strings.Builder
			for _, row := range rows {
				ids.WriteString(row.ID)
			}
			if ids.String() != want {
				t.Errorf("got %q want %q", ids.String(), want)
			}
		})
	}
}
