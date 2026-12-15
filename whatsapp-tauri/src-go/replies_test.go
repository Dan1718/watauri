package main

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestReplyWireAndHistory(t *testing.T) {
	newTestStore(t)
	q := &Quote{ID: "original", SenderID: "100@s.whatsapp.net", MediaType: "image", Text: "*photo*"}
	for _, m := range []*waE2E.Message{{Conversation: proto.String("reply")}, {AudioMessage: &waE2E.AudioMessage{}}, {ImageMessage: &waE2E.ImageMessage{}}, {VideoMessage: &waE2E.VideoMessage{}}, {DocumentMessage: &waE2E.DocumentMessage{}}} {
		attachMessageContext(m, q, nil)
		if got := extractQuote(m); got == nil || *got != *q || m.Conversation != nil {
			t.Fatalf("reply metadata = %+v", got)
		}
	}
	message := Message{ID: "reply", ChatJID: "c1", SenderID: "1", Text: "reply", Timestamp: "2026-01-01T00:00:00Z", Quote: q}
	if err := store.InsertMessage(message, false); err != nil {
		t.Fatal(err)
	}
	message.ID = "history"
	if _, err := store.InsertHistoryMessages([]Message{message}, nil); err != nil {
		t.Fatal(err)
	}
	status, page := getMessagePage(t, "/api/chats/c1?anchor=message:reply")
	if status != 200 || len(page.Messages) != 2 || page.AnchorMessageID != "reply" {
		t.Fatalf("page: %+v", page)
	}
	for _, row := range page.Messages {
		if row.Quote == nil || *row.Quote != *q {
			t.Errorf("bad quote: %+v", row)
		}
	}
	if status, _ := getMessagePage(t, "/api/chats/c2?anchor=message:reply"); status != 404 {
		t.Fatal(status)
	}
	if _, err := store.messageTarget(t.Context(), "c2", "reply"); err == nil {
		t.Fatal("cross-chat reply allowed")
	}
}

func TestPinsRespectExpiryAndOutOfOrderHistory(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "m", Text: "hello @123 @456", MentionedJIDs: []string{"123@lid", "456@s.whatsapp.net"}, Timestamp: "2026-01-01T00:00:00Z"})
	now := time.Now()
	key := &waCommon.MessageKey{ID: proto.String("m")}
	info := &waWeb.WebMessageInfo{Key: key, PinInChat: &waWeb.PinInChat{Type: waWeb.PinInChat_PIN_FOR_ALL.Enum(), SenderTimestampMS: proto.Int64(now.UnixMilli()), MessageAddOnContextInfo: &waWeb.MessageAddOnContextInfo{MessageAddOnDurationInSecs: proto.Uint32(86400)}}}
	if err := store.historyPin("c1", info); err != nil {
		t.Fatal(err)
	}
	pins, err := store.activePins(t.Context(), "c1")
	if err != nil || len(pins) != 1 || pins[0].Text != "hello @123 @456" || pins[0].Expires != now.Add(24*time.Hour).UnixMilli() {
		t.Fatalf("%+v %v", pins, err)
	}
	if got := pins[0].MentionedJIDs; len(got) != 2 || got[0] != "123@lid" || got[1] != "456@s.whatsapp.net" {
		t.Fatalf("pin lost ordered mentions: %v", got)
	}
	wire := &waE2E.Message{PinInChatMessage: &waE2E.PinInChatMessage{Key: key, Type: waE2E.PinInChatMessage_UNPIN_FOR_ALL.Enum()}}
	if err := store.applyPin("c1", wire, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := store.historyPin("c1", info); err != nil {
		t.Fatal(err)
	}
	if err := store.recordPin("c1", "expired", now.Add(-48*time.Hour).UnixMilli(), waE2E.PinInChatMessage_PIN_FOR_ALL, 86400); err != nil {
		t.Fatal(err)
	}
	pins, err = store.activePins(t.Context(), "c1")
	if err != nil || len(pins) != 0 {
		t.Fatalf("%+v %v", pins, err)
	}
}

func TestGroupPinPermissions(t *testing.T) {
	phone := types.NewJID("100", types.DefaultUserServer)
	lid := types.NewJID("200", types.HiddenUserServer)
	group := &types.GroupInfo{Participants: []types.GroupParticipant{{JID: lid, PhoneNumber: phone}}}
	if !canPinInGroup(group, phone, types.EmptyJID) || canPinInGroup(group, types.EmptyJID, types.EmptyJID) {
		t.Fatal("membership check")
	}
	group.IsLocked = true
	if canPinInGroup(group, phone, lid) {
		t.Fatal("non-admin may pin in locked group")
	}
	group.Participants[0].IsAdmin = true
	if !canPinInGroup(group, types.EmptyJID, lid) {
		t.Fatal("admin cannot pin")
	}
	group.Suspended = true
	if canPinInGroup(group, phone, lid) {
		t.Fatal("admin may pin in suspended group")
	}
}

func TestHistoryBackfillsQuoteAndPreservesReadState(t *testing.T) {
	newTestStore(t)
	m := Message{ID: "old", ChatJID: "c1", Text: "answer", Status: "read", Timestamp: "2026-01-01T00:00:00Z"}
	if err := store.InsertMessage(m, false); err != nil {
		t.Fatal(err)
	}
	m.Quote = &Quote{ID: "q", Text: "question"}
	if n, err := store.InsertHistoryMessages([]Message{m}, nil); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	_, page := getMessagePage(t, "/api/chats/c1")
	if len(page.Messages) != 1 || page.Messages[0].Unread || page.Messages[0].Quote == nil || page.Messages[0].Quote.ID != "q" {
		t.Fatalf("%+v", page.Messages)
	}
}

func TestOutgoingMentionContext(t *testing.T) {
	ids := []string{"123@lid", "456@s.whatsapp.net"}
	text := "Hello @123 and @456"
	if !validMentions("1@g.us", text, ids) || validMentions("123@lid", text, ids) || validMentions("1@g.us", "@456 @123", ids) || validMentions("1@g.us", text, []string{"123@g.us"}) {
		t.Fatal("mention validation")
	}
	for _, wire := range []*waE2E.Message{{Conversation: &text}, {ImageMessage: &waE2E.ImageMessage{Caption: &text}}, {DocumentMessage: &waE2E.DocumentMessage{Caption: &text}}, {VideoMessage: &waE2E.VideoMessage{Caption: &text}}} {
		attachMessageContext(wire, &Quote{ID: "original", Text: "Hi", SenderID: ids[0]}, ids)
		got := extractMentionedJIDs(wire)
		if len(got) != 2 || got[0] != ids[0] || got[1] != ids[1] || extractQuote(wire).ID != "original" {
			t.Fatalf("missing context %v", got)
		}
	}
	wire := &waE2E.Message{Conversation: &text}
	attachMessageContext(wire, nil, ids)
	if wire.GetExtendedTextMessage().GetText() != text || extractQuote(wire) != nil || len(extractMentionedJIDs(wire)) != 2 {
		t.Fatal("standalone mentions")
	}
}
