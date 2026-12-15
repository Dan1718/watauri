package main

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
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
	for i, emoji := range []string{"👍", "❤️", ""} {
		if err := store.applyReactions(t.Context(), "c1", []reactionUpdate{{target: "a", emoji: emoji, ms: int64(i + 1)}}); err != nil {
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

func reactionTarget(t *testing.T, chat string) Message {
	t.Helper()
	msgs, _, _, err := store.GetMessages(chat, 10, nil, nil)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("messages %v: %v", msgs, err)
	}
	return msgs[0]
}

func TestReactionSync(t *testing.T) {
	newTestStore(t)
	const account = "100@s.whatsapp.net"
	if err := store.bindAccount(account, true); err != nil {
		t.Fatal(err)
	}
	manager := WAManager{store: store}
	chat := types.NewJID("123", types.GroupServer)
	sender := types.NewJID("222", types.DefaultUserServer)
	sender.Device = 4
	send := func(own bool, emoji string, ms int64) {
		t.Helper()
		evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsFromMe: own}}, Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Key: &waCommon.MessageKey{ID: ptr("target")}, Text: &emoji, SenderTimestampMS: &ms}}}
		if ok, inserted := manager.storeMessageEventContext(t.Context(), evt, "live"); !ok || inserted {
			t.Fatal("reaction treated as a message")
		}
	}
	send(false, "👍", 1010)
	if err := store.InsertMessage(Message{ID: "target", ChatJID: chat.String(), SenderID: "333@s.whatsapp.net", Timestamp: "2026-01-01T00:00:00Z", Text: "hi", Status: "received"}, true); err != nil {
		t.Fatal(err)
	}
	first := reactionTarget(t, chat.String())
	if !slices.Equal(first.Reactions, []Reaction{{"👍", sender.ToNonAD().String(), 1}}) {
		t.Fatal(first)
	}
	ch, cancel := realtimeHub.Subscribe()
	defer cancel()
	send(true, "❤️", 2050)
	select {
	case e := <-ch:
		if e.Type != "message" || e.ChatID != chat.String() || e.Incoming || !slices.Equal(e.MessageIDs, []string{"target"}) {
			t.Fatal(e)
		}
	default:
		t.Fatal("missing SSE refresh")
	}
	send(true, "❤️", 2050)
	send(true, "👍", 2049)
	select {
	case e := <-ch:
		t.Fatalf("unexpected refresh %+v", e)
	default:
	}
	m := reactionTarget(t, chat.String())
	if m.OwnReaction != "❤️" || !slices.Equal(m.Reactions, []Reaction{{"👍", sender.ToNonAD().String(), 1}, {"❤️", account, 2}}) || m.Revision != first.Revision+1 {
		t.Fatal(m)
	}
	send(false, "😂", 3040)
	send(true, "", 4000)
	info := &waWeb.WebMessageInfo{Key: &waCommon.MessageKey{ID: ptr("target")}, Reactions: []*waWeb.Reaction{
		{Key: &waCommon.MessageKey{FromMe: new(true)}, Text: ptr("👍"), SenderTimestampMS: new(int64(3999))},
		{Key: &waCommon.MessageKey{Participant: ptr(sender.String())}, Text: ptr(""), SenderTimestampMS: new(int64(3041))},
		{Key: &waCommon.MessageKey{Participant: ptr("333@s.whatsapp.net")}, Text: ptr("🎉"), SenderTimestampMS: new(int64(5111))},
	}}
	if err := store.applyReactions(t.Context(), chat.String(), historyReactions(chat, info)); err != nil {
		t.Fatal(err)
	}
	send(false, "😂", 3041)
	m = reactionTarget(t, chat.String())
	if !m.Unread || m.OwnReaction != "" || !slices.Equal(m.Reactions, []Reaction{{"🎉", "333@s.whatsapp.net", 5}}) {
		t.Fatal(m)
	}
	chats, err := store.GetChats()
	if err != nil || len(chats) != 1 || chats[0].UnreadCount != 1 || !slices.Equal(chats[0].LastMessage.Reactions, m.Reactions) {
		t.Fatalf("%+v %v", chats, err)
	}
}

func TestReactionMigration(t *testing.T) {
	newTestStore(t)
	if err := store.bindAccount("1@s.whatsapp.net", true); err != nil {
		t.Fatal(err)
	}
	insertTestMessages(t, Message{ID: "a", ChatJID: "c1", SenderID: "1", Text: "hi", Timestamp: "2026-01-01T00:00:00Z"})
	if _, err := store.db.Exec(`DROP TABLE reactions; UPDATE messages SET own_reaction='👍'`); err != nil {
		t.Fatal(err)
	}
	if err := store.migrate(); err != nil {
		t.Fatal(err)
	}
	m := reactionTarget(t, "c1")
	if m.OwnReaction != "👍" || !slices.Equal(m.Reactions, []Reaction{{"👍", "1@s.whatsapp.net", 0}}) {
		t.Fatal(m)
	}
	if err := store.applyReactions(t.Context(), "c1", []reactionUpdate{{target: "a", ms: 12}}); err != nil {
		t.Fatal(err)
	}
	if err := store.migrate(); err != nil {
		t.Fatal(err)
	}
	m = reactionTarget(t, "c1")
	if m.OwnReaction != "" || m.Reactions == nil || len(m.Reactions) != 0 {
		t.Fatal(m)
	}
}

func TestReactionLateMapping(t *testing.T) {
	newTestStore(t)
	const lid, phone = "123@lid", "456@s.whatsapp.net"
	for _, chat := range []string{lid, "123@g.us"} {
		if err := store.applyReactions(t.Context(), chat, []reactionUpdate{{target: chat, reactor: lid, emoji: "👍", ms: 1000}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.applyReactions(t.Context(), "123@g.us", []reactionUpdate{{target: "123@g.us", reactor: phone, ms: 2000}}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertJIDMapping(lid, phone); err != nil {
		t.Fatal(err)
	}
	for chat, id := range map[string]string{phone: lid, "123@g.us": "123@g.us"} {
		if _, err := store.InsertHistoryMessages([]Message{{ID: id, ChatJID: chat, SenderID: phone, Text: "hi", Timestamp: "2026-01-01T00:00:00Z"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if m := reactionTarget(t, phone); !slices.Equal(m.Reactions, []Reaction{{"👍", phone, 1}}) {
		t.Fatal(m)
	}
	if m := reactionTarget(t, "123@g.us"); len(m.Reactions) != 0 {
		t.Fatal(m)
	}
}
