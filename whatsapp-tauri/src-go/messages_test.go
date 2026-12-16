package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestReplyWireAndHistory(t *testing.T) {
	newTestStore(t)
	q := &Quote{ID: "original", SenderID: "100@s.whatsapp.net", MediaType: "image", Text: "*photo*"}
	for _, m := range []*waE2E.Message{{Conversation: proto.String("reply")}, {AudioMessage: &waE2E.AudioMessage{}}, {ImageMessage: &waE2E.ImageMessage{}}, {VideoMessage: &waE2E.VideoMessage{}}, {DocumentMessage: &waE2E.DocumentMessage{}}} {
		attachMessageContext(m, q, nil)
		got := extractQuote(m)
		failf(t, got == nil || *got != *q || m.Conversation != nil, "reply metadata = %+v", got)
	}
	msg := Message{ID: "reply", ChatJID: "c1", SenderID: "1", Text: "reply", Timestamp: "2026-01-01T00:00:00Z", Quote: q}
	insertMsg(t, msg, false)
	msg.ID = "history"
	insertHist(t, []Message{msg}, nil)
	status, page := getMessagePage(t, "/api/chats/c1?anchor=message:reply")
	failf(t, status != 200 || len(page.Messages) != 2 || page.AnchorMessageID != "reply", "page: %+v", page)
	for _, row := range page.Messages {
		failf(t, row.Quote == nil || *row.Quote != *q, "bad quote: %+v", row)
	}
	status, _ = getMessagePage(t, "/api/chats/c2?anchor=message:reply")
	eq(t, status, 404)
	_, err := store.messageTarget(t.Context(), "c2", "reply")
	failIf(t, err == nil, "cross-chat reply allowed")
}

func TestPinsRespectExpiryAndOutOfOrderHistory(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "m", Text: "hello @123 @456", MentionedJIDs: []string{"123@lid", "456@s.whatsapp.net"}, Timestamp: "2026-01-01T00:00:00Z"})
	now, key := time.Now(), &waCommon.MessageKey{ID: proto.String("m")}
	info := &waWeb.WebMessageInfo{Key: key, PinInChat: &waWeb.PinInChat{Type: waWeb.PinInChat_PIN_FOR_ALL.Enum(), SenderTimestampMS: proto.Int64(now.UnixMilli()), MessageAddOnContextInfo: &waWeb.MessageAddOnContextInfo{MessageAddOnDurationInSecs: proto.Uint32(86400)}}}
	must(t, store.historyPin("c1", info))
	pins := mustVal(store.activePins(t.Context(), "c1"))(t)
	failf(t, len(pins) != 1 || pins[0].Text != "hello @123 @456" || pins[0].Expires != now.Add(24*time.Hour).UnixMilli() || !slices.Equal(pins[0].MentionedJIDs, []string{"123@lid", "456@s.whatsapp.net"}), "%+v", pins)
	wire := &waE2E.Message{PinInChatMessage: &waE2E.PinInChatMessage{Key: key, Type: waE2E.PinInChatMessage_UNPIN_FOR_ALL.Enum()}}
	must(t, store.applyPin("c1", wire, now.Add(time.Second)))
	must(t, store.historyPin("c1", info))
	must(t, store.recordPin("c1", "expired", now.Add(-48*time.Hour).UnixMilli(), waE2E.PinInChatMessage_PIN_FOR_ALL, 86400))
	must(t, store.applyPin("c1", &waE2E.Message{PinInChatMessage: &waE2E.PinInChatMessage{Key: &waCommon.MessageKey{ID: proto.String("m")}, Type: waE2E.PinInChatMessage_PIN_FOR_ALL.Enum()}}, time.Time{}))
	must(t, store.applyPin("c1", &waE2E.Message{PinInChatMessage: &waE2E.PinInChatMessage{Key: &waCommon.MessageKey{ID: proto.String("m")}, Type: waE2E.PinInChatMessage_UNKNOWN_TYPE.Enum()}}, now))
	eq(t, len(mustVal(store.activePins(t.Context(), "c1"))(t)), 0)
}

func TestPinMappingAndRequestValidation(t *testing.T) {
	newTestStore(t)
	lid, phone, now := "10001@lid", "15550001@s.whatsapp.net", time.Now()
	insertMsg(t, Message{ID: "m1", ChatJID: phone, SenderID: phone, Text: "pinned", Timestamp: "2026-01-01T00:00:00Z"}, false)
	must(t, store.applyPin(lid, &waE2E.Message{
		PinInChatMessage:   &waE2E.PinInChatMessage{Key: &waCommon.MessageKey{ID: proto.String("m1")}, Type: waE2E.PinInChatMessage_PIN_FOR_ALL.Enum(), SenderTimestampMS: proto.Int64(now.UnixMilli())},
		MessageContextInfo: &waE2E.MessageContextInfo{MessageAddOnDurationInSecs: proto.Uint32(86400)},
	}, now))
	eq(t, len(mustVal(store.activePins(t.Context(), phone))(t)), 0)
	must(t, store.UpsertJIDMapping(lid, phone))
	pins := mustVal(store.activePins(t.Context(), phone))(t)
	failf(t, len(pins) != 1 || pins[0].ID != "m1" || pins[0].Text != "pinned", "migrated pins = %+v", pins)

	eq(t, doReq(handleMessages, http.MethodPost, "/api/chats/status@broadcast/pins", `{"id":"m1","seconds":86400}`).Code, http.StatusBadRequest)
	insertMsg(t, Message{ID: "bad-sender", ChatJID: phone, SenderID: "invalid", Text: "x", Timestamp: "2026-01-01T00:00:01Z"}, false)
	eq(t, doReq(handleMessages, http.MethodPost, "/api/chats/"+phone+"/pins", `{"id":"bad-sender","seconds":86400}`).Code, http.StatusBadRequest)
}

func TestGroupPinPermissions(t *testing.T) {
	phone, lid := types.NewJID("100", types.DefaultUserServer), types.NewJID("200", types.HiddenUserServer)
	group := &types.GroupInfo{Participants: []types.GroupParticipant{{JID: lid, PhoneNumber: phone}}}
	failIf(t, !canPinInGroup(group, phone, types.EmptyJID) || canPinInGroup(group, types.EmptyJID, types.EmptyJID), "membership check")
	group.IsLocked = true
	failIf(t, canPinInGroup(group, phone, lid), "non-admin may pin in locked group")
	group.Participants[0].IsAdmin = true
	failIf(t, !canPinInGroup(group, types.EmptyJID, lid), "admin cannot pin")
	group.Suspended = true
	failIf(t, canPinInGroup(group, phone, lid), "admin may pin in suspended group")
}

func TestHistoryBackfillsQuoteAndPreservesReadState(t *testing.T) {
	newTestStore(t)
	m := Message{ID: "old", ChatJID: "c1", Text: "answer", Status: "read", Timestamp: "2026-01-01T00:00:00Z"}
	insertMsg(t, m, false)
	m.Quote = &Quote{ID: "q", Text: "question"}
	eq(t, insertHist(t, []Message{m}, nil), 0)
	_, page := getMessagePage(t, "/api/chats/c1")
	failf(t, len(page.Messages) != 1 || page.Messages[0].Unread || page.Messages[0].Quote == nil || page.Messages[0].Quote.ID != "q", "%+v", page.Messages)
}

func TestOutgoingMentionContext(t *testing.T) {
	mentions, text := []string{"123@lid", "456@s.whatsapp.net"}, "Hello @123 and @456"
	failIf(t, !validMentions("1@g.us", text, mentions) || validMentions("123@lid", text, mentions) || validMentions("1@g.us", "@456 @123", mentions) || validMentions("1@g.us", text, []string{"123@g.us"}), "mention validation")
	for _, wire := range []*waE2E.Message{{Conversation: &text}, {ImageMessage: &waE2E.ImageMessage{Caption: &text}}, {DocumentMessage: &waE2E.DocumentMessage{Caption: &text}}, {VideoMessage: &waE2E.VideoMessage{Caption: &text}}} {
		attachMessageContext(wire, &Quote{ID: "original", Text: "Hi", SenderID: mentions[0]}, mentions)
		got := extractMentionedJIDs(wire)
		failf(t, !slices.Equal(got, mentions) || extractQuote(wire).ID != "original", "missing context %v", got)
	}
	wire := &waE2E.Message{Conversation: &text}
	attachMessageContext(wire, nil, mentions)
	failIf(t, wire.GetExtendedTextMessage().GetText() != text || extractQuote(wire) != nil || len(extractMentionedJIDs(wire)) != 2, "standalone mentions")
}

func TestMessageChangesPersistAndRefresh(t *testing.T) {
	newTestStore(t)
	original := Message{ID: "two", ChatJID: "c1", SenderID: "sender", Text: "original", Timestamp: "2026-01-01T00:00:01Z", Status: "received", MediaType: "image", AttachmentName: "photo.png", MediaPayload: []byte{1}}
	apply := func(kind, text string, at int64) {
		t.Helper()
		must(t, store.changeMessage("c1", messageChange{ID: "two", Kind: kind, At: at, Text: text}))
	}
	apply("edit", "replacement", 20)
	apply("edit", "stale", 10)
	must(t, store.migrate())
	insertTestMessages(t, Message{ID: "one", Text: "earlier", Timestamp: "2026-01-01T00:00:00Z", Status: "received"}, original)
	rows, _, rev := getMsgs(t, "c1", 10, nil, nil)
	failf(t, len(rows) != 2 || rows[1].Text != "replacement" || rows[1].Change != "edit" || rows[1].AttachmentName != "photo.png", "edited rows %+v", rows)
	for _, q := range []string{"original", "replacement"} {
		found := mustVal(store.SearchMessages(t.Context(), messageSearch{expression: searchExpression(q), limit: 10}))(t)
		failf(t, (len(found) == 1) != (q == "replacement"), "search %s %v", q, found)
	}
	checkFiltered := func() {
		t.Helper()
		found := mustVal(store.SearchMessages(t.Context(), messageSearch{senders: []string{"sender"}, limit: 10}))(t)
		failf(t, len(found) != 1 || found[0].ID != "one", "sender search after removal %+v", found)
	}
	apply("revoke", "", 21)
	checkFiltered()
	apply("edit", "late", 22)
	rows, _, rev = getMsgs(t, "c1", 10, nil, &messageCursor{Mode: "after", Revision: rev})
	failf(t, len(rows) != 1 || rows[0].Change != "revoke" || rows[0].Text != "" || rows[0].Unread || rows[0].MediaType != "" || rows[0].AttachmentName != "", "revoke %+v", rows)
	apply("delete", "", 23)
	checkFiltered()
	apply("revoke", "", 24)
	insertHist(t, []Message{original}, nil)
	must(t, store.migrate())
	rows, _, _ = getMsgs(t, "c1", 10, nil, &messageCursor{Mode: "after", Revision: rev})
	failf(t, len(rows) != 1 || rows[0].Change != "delete", "delta %+v", rows)
	rows, _, _ = getMsgs(t, "c1", 10, nil, nil)
	failf(t, len(rows) != 1 || rows[0].ID != "one", "timeline %+v", rows)
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].LastMessage.ID != "one" || chats[0].UnreadCount != 1, "preview %+v", chats)
}

func TestIncomingMessageChange(t *testing.T) {
	newTestStore(t)
	chat, sender := types.NewJID("123", types.GroupServer), types.NewJID("456", types.DefaultUserServer)
	original := Message{ID: "original", ChatJID: chat.String(), SenderID: sender.String(), Text: "old", Timestamp: "2026-01-01T00:00:01Z", Status: "received"}
	wire := (&whatsmeow.Client{}).BuildEdit(chat, original.ID, mediaCaptionWire("image", "caption", nil))
	evt := &events.Message{RawMessage: wire, Message: wire.GetEditedMessage().GetMessage()}
	evt.Info.Chat, evt.Info.Sender = chat, sender
	manager := WAManager{store: store}
	ok, _ := manager.storeMessageEventContext(t.Context(), evt, "live")
	failIf(t, !ok, "edit inserted as new message")
	insertHist(t, []Message{original}, nil)
	evt.Message = evt.Message.GetProtocolMessage().GetEditedMessage()
	c, ok := eventChange(evt)
	failf(t, !ok || c.Text != "caption" || c.ID != original.ID, "history edit %+v", c)
	evt.RawMessage, evt.Info.Sender = nil, types.NewJID("999", types.DefaultUserServer)
	evt.Message = &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Key: &waCommon.MessageKey{ID: proto.String(original.ID)}, Type: waE2E.ProtocolMessage_REVOKE.Enum()}}
	for _, admin := range []bool{false, true} {
		if admin {
			evt.Info.Edit = types.EditAttributeAdminRevoke
		}
		manager.storeMessageEventContext(t.Context(), evt, "live")
		rows, _, _ := getMsgs(t, chat.String(), 10, nil, nil)
		failf(t, len(rows) != 1 || (rows[0].Change == "revoke") != admin || (!admin && rows[0].Text != "caption"), "admin %v %+v", admin, rows)
	}
}

func TestIncomingEditAndRevokeUpdateGroupAndEveryoneMentions(t *testing.T) {
	newTestStore(t)
	chat, sender := types.NewJID("123", types.GroupServer), types.NewJID("456", types.DefaultUserServer)
	insertMsg(t, Message{ID: "m1", ChatJID: chat.String(), SenderID: sender.String(), Text: "old", Timestamp: "2026-01-01T00:00:01Z", Status: "received"}, false)
	editWire := (&whatsmeow.Client{}).BuildEdit(chat, "m1", &waE2E.Message{GroupMentionedMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("@120363430025782169@g.us @all"),
			ContextInfo: &waE2E.ContextInfo{
				GroupMentions:  []*waE2E.GroupMention{{GroupJID: proto.String("120363430025782169@g.us"), GroupSubject: proto.String("Team")}},
				NonJIDMentions: proto.Uint32(1),
			},
		},
	}}})
	evt := &events.Message{RawMessage: editWire, Message: editWire.GetEditedMessage().GetMessage()}
	evt.Info.Chat, evt.Info.Sender = chat, sender
	manager := WAManager{store: store}
	manager.storeMessageEventContext(t.Context(), evt, "live")
	rows, _, _ := getMsgs(t, chat.String(), 10, nil, nil)
	failf(t, len(rows) != 1 || len(rows[0].GroupMentions) != 1 || rows[0].GroupMentions[0].GroupSubject != "Team" || !rows[0].MentionsEveryone, "edited=%+v", rows)

	evt.RawMessage, evt.Info.Edit = nil, types.EditAttributeAdminRevoke
	evt.Message = &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Key: &waCommon.MessageKey{ID: proto.String("m1")}, Type: waE2E.ProtocolMessage_REVOKE.Enum()}}
	manager.storeMessageEventContext(t.Context(), evt, "live")
	rows, _, _ = getMsgs(t, chat.String(), 10, nil, nil)
	failf(t, len(rows) != 1 || len(rows[0].GroupMentions) != 0 || rows[0].MentionsEveryone, "revoked=%+v", rows)
}

func TestHistoryReplayBackfillsMissingMentionMetadataWithoutOverwritingChanges(t *testing.T) {
	newTestStore(t)
	chat := "123@g.us"
	insertMsg(t, Message{ID: "unchanged", ChatJID: chat, SenderID: "sender", Text: "@999@g.us @all", Timestamp: "2026-01-01T00:00:01Z", Status: "received"}, false)
	insertMsg(t, Message{ID: "edited", ChatJID: chat, SenderID: "sender", Text: "edited", Timestamp: "2026-01-01T00:00:02Z", Status: "received"}, false)
	must(t, store.changeMessage(chat, messageChange{ID: "edited", Kind: "edit", At: 100, Text: "edited text"}))
	insertMsg(t, Message{ID: "revoked", ChatJID: chat, SenderID: "sender", Text: "old", Timestamp: "2026-01-01T00:00:03Z", Status: "received"}, false)
	must(t, store.changeMessage(chat, messageChange{ID: "revoked", Kind: "revoke", At: 100}))

	revBefore := queryVal[int64](t, store.db, `SELECT revision FROM messages WHERE id='unchanged'`)
	insertHist(t, []Message{
		{
			ID: "unchanged", ChatJID: chat, SenderID: "sender", Text: "@999@g.us @all", Timestamp: "2026-01-01T00:00:01Z", Status: "received",
			MentionedJIDs: []string{"111@lid"}, GroupMentions: []GroupMention{{GroupJID: "999@g.us", GroupSubject: "Recovered"}}, MentionsEveryone: true,
		},
		{
			ID: "edited", ChatJID: chat, SenderID: "sender", Text: "original", Timestamp: "2026-01-01T00:00:02Z", Status: "received",
			GroupMentions: []GroupMention{{GroupJID: "999@g.us", GroupSubject: "Ignored"}}, MentionsEveryone: true,
		},
		{
			ID: "revoked", ChatJID: chat, SenderID: "sender", Text: "original", Timestamp: "2026-01-01T00:00:03Z", Status: "received",
			GroupMentions: []GroupMention{{GroupJID: "999@g.us", GroupSubject: "Ignored"}}, MentionsEveryone: true,
		},
	}, nil)

	rows, _, _ := getMsgs(t, chat, 10, nil, nil)
	byID := map[string]Message{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	u := byID["unchanged"]
	failf(t, !slices.Equal(u.MentionedJIDs, []string{"111@lid"}) || len(u.GroupMentions) != 1 || u.GroupMentions[0].GroupSubject != "Recovered" || !u.MentionsEveryone || u.Revision <= revBefore, "unchanged=%+v revBefore=%d", u, revBefore)
	failf(t, len(byID["edited"].GroupMentions) != 0 || byID["edited"].MentionsEveryone, "edited overwritten=%+v", byID["edited"])
	failf(t, len(byID["revoked"].GroupMentions) != 0 || byID["revoked"].MentionsEveryone, "revoked overwritten=%+v", byID["revoked"])
}

func TestChangePermissionsAndPatch(t *testing.T) {
	newTestStore(t)
	chat, at := types.NewJID("123", types.DefaultUserServer), time.Now().Add(-72*time.Hour)
	m := deletionPatch(chat, "m", true, at).Mutations[0]
	failIf(t, strings.Join(m.Index, "/") != "deleteMessageForMe/123@s.whatsapp.net/m/1/0" || m.Version != 3 || m.Value.GetDeleteMessageForMeAction().GetMessageTimestamp() != at.Unix(), "invalid app state patch")
	for _, own := range []bool{true, false} {
		id := "m"
		if !own {
			id, at = "other", time.Now()
		}
		insertMsg(t, Message{ID: id, ChatJID: chat.String(), SenderID: "sender", IsFromMe: own, Timestamp: at.Format(time.RFC3339), Text: "hello"}, true)
		for _, kind := range []string{"edit", "revoke"} {
			eq(t, (doReq(handleMessages, "POST", "/api/chats/"+chat.String()+"/change", `{"id":"`+id+`","kind":"`+kind+`","text":"new"}`)).Code, 403)
		}
	}
}

func TestPendingPersonalDeletionFollowsChatMapping(t *testing.T) {
	newTestStore(t)
	const phone, lid = "123@s.whatsapp.net", "456@lid"
	must(t, store.changeMessage(lid, messageChange{Kind: "delete", ID: "hidden", At: 30}))
	must(t, store.UpsertJIDMapping(lid, phone))
	insertHist(t, []Message{{ID: "hidden", ChatJID: phone, SenderID: phone, Timestamp: "2026-01-01T00:00:00Z", Text: "secret", Status: "received"}}, nil)
	rows, _, _ := getMsgs(t, phone, 10, nil, nil)
	eq(t, len(rows), 0)
	eq(t, queryVal[int](t, store.db, "SELECT COUNT(*) FROM pending_changes"), 0)
}

func TestReactionRequest(t *testing.T) {
	newTestStore(t)
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"id":"a"}`, 400}, {`{"id":"a","emoji":"hello"}`, 400}, {`{"id":"a","emoji":"😂😂"}`, 400},
		{`{"id":"a","emoji":"👩🏾‍💻"}`, 404}, {`{"id":"a","emoji":""}`, 404},
	} {
		eq(t, (doReq(handleMessages, "POST", "/api/chats/123@s.whatsapp.net/reactions", tc.body)).Code, tc.status)
	}
}

func TestReactionPages(t *testing.T) {
	newTestStore(t)
	insertMsg(t, Message{ID: "a", ChatJID: "c1", SenderID: "1", Text: "hi", Timestamp: "2026-01-01T00:00:00Z"}, false)
	var revision int64
	for i, emoji := range []string{"👍", "❤️", ""} {
		must(t, store.applyReactions(t.Context(), "c1", []reactionUpdate{{target: "a", emoji: emoji, ms: int64(i + 1)}}))
		for _, u := range []string{"/api/chats/c1", "/api/chats/c1?anchor=message:a"} {
			status, page := getMessagePage(t, u)
			failf(t, status != 200 || len(page.Messages) != 1 || page.Messages[0].OwnReaction != emoji, "%s: %+v", u, page)
		}
		next := queryVal[int64](t, store.db, "SELECT revision FROM messages WHERE id='a'")
		failf(t, next <= revision, "revision %d", next)
		revision = next
	}
}

func reactionTarget(t *testing.T, chat string) Message {
	t.Helper()
	msgs, _, _ := getMsgs(t, chat, 10, nil, nil)
	failf(t, len(msgs) != 1, "messages %v", msgs)
	return msgs[0]
}

func TestReactionSync(t *testing.T) {
	newTestStore(t)
	const account = "100@s.whatsapp.net"
	must(t, store.bindAccount(account, true))
	manager, chat, sender := WAManager{store: store}, types.NewJID("123", types.GroupServer), types.NewJID("222", types.DefaultUserServer)
	sender.Device = 4
	send := func(own bool, emoji string, ms int64) {
		t.Helper()
		evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsFromMe: own}}, Message: &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Key: &waCommon.MessageKey{ID: new("target")}, Text: &emoji, SenderTimestampMS: &ms}}}
		ok, inserted := manager.storeMessageEventContext(t.Context(), evt, "live")
		failIf(t, !ok || inserted, "reaction treated as a message")
	}
	send(false, "👍", 1010)
	insertMsg(t, Message{ID: "target", ChatJID: chat.String(), SenderID: "333@s.whatsapp.net", Timestamp: "2026-01-01T00:00:00Z", Text: "hi", Status: "received"}, true)
	first := reactionTarget(t, chat.String())
	failIf(t, !slices.Equal(first.Reactions, []Reaction{{"👍", sender.ToNonAD().String(), 1}}), first)
	ch, cancel := realtimeHub.Subscribe()
	defer cancel()
	send(true, "❤️", 2050)
	select {
	case e := <-ch:
		failIf(t, e.Type != "message" || e.ChatID != chat.String() || e.Incoming || !slices.Equal(e.MessageIDs, []string{"target"}), e)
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
	failIf(t, m.OwnReaction != "❤️" || !slices.Equal(m.Reactions, []Reaction{{"👍", sender.ToNonAD().String(), 1}, {"❤️", account, 2}}) || m.Revision != first.Revision+1, m)
	send(false, "😂", 3040)
	send(true, "", 4000)
	info := &waWeb.WebMessageInfo{Key: &waCommon.MessageKey{ID: new("target")}, Reactions: []*waWeb.Reaction{
		{Key: &waCommon.MessageKey{FromMe: new(true)}, Text: new("👍"), SenderTimestampMS: new(int64(3999))},
		{Key: &waCommon.MessageKey{Participant: new(sender.String())}, Text: new(""), SenderTimestampMS: new(int64(3041))},
		{Key: &waCommon.MessageKey{Participant: new("333@s.whatsapp.net")}, Text: new("🎉"), SenderTimestampMS: new(int64(5111))},
	}}
	must(t, store.applyReactions(t.Context(), chat.String(), historyReactions(chat, info)))
	send(false, "😂", 3041)
	m = reactionTarget(t, chat.String())
	failIf(t, !m.Unread || m.OwnReaction != "" || !slices.Equal(m.Reactions, []Reaction{{"🎉", "333@s.whatsapp.net", 5}}), m)
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].UnreadCount != 1 || !slices.Equal(chats[0].LastMessage.Reactions, m.Reactions), "%+v", chats)
}

func TestReactionMigration(t *testing.T) {
	newTestStore(t)
	must(t, store.bindAccount("1@s.whatsapp.net", true))
	insertTestMessages(t, Message{ID: "a", Text: "hi", Timestamp: "2026-01-01T00:00:00Z"})
	mustExec(t, store.db, `DROP TABLE reactions; UPDATE messages SET own_reaction='👍'`)
	must(t, store.migrate())
	m := reactionTarget(t, "c1")
	failIf(t, m.OwnReaction != "👍" || !slices.Equal(m.Reactions, []Reaction{{"👍", "1@s.whatsapp.net", 0}}), m)
	must(t, store.applyReactions(t.Context(), "c1", []reactionUpdate{{target: "a", ms: 12}}))
	must(t, store.migrate())
	m = reactionTarget(t, "c1")
	failIf(t, m.OwnReaction != "" || m.Reactions == nil || len(m.Reactions) != 0, m)
}

func TestReactionLateMapping(t *testing.T) {
	newTestStore(t)
	const lid, phone = "123@lid", "456@s.whatsapp.net"
	for _, chat := range []string{lid, "123@g.us"} {
		must(t, store.applyReactions(t.Context(), chat, []reactionUpdate{{target: chat, reactor: lid, emoji: "👍", ms: 1000}}))
	}
	must(t, store.applyReactions(t.Context(), "123@g.us", []reactionUpdate{{target: "123@g.us", reactor: phone, ms: 2000}}))
	must(t, store.UpsertJIDMapping(lid, phone))
	for chat, id := range map[string]string{phone: lid, "123@g.us": "123@g.us"} {
		insertHist(t, []Message{{ID: id, ChatJID: chat, SenderID: phone, Text: "hi", Timestamp: "2026-01-01T00:00:00Z"}}, nil)
	}
	failIf(t, !slices.Equal(reactionTarget(t, phone).Reactions, []Reaction{{"👍", phone, 1}}), "phone reaction mismatch")
	failIf(t, len(reactionTarget(t, "123@g.us").Reactions) != 0, "group reaction not cleared")
}

func TestForwardRecipients(t *testing.T) {
	body := forwardRequest{MessageIDs: []string{"m"}}
	for i := 1; i <= 20; i++ {
		body.Recipients = append(body.Recipients, fmt.Sprintf("%d@s.whatsapp.net", i))
	}
	failIf(t, len(body.destinations()) != 20, "expected 20 recipients")
	for _, r := range [][]string{nil, append(body.Recipients, "1@g.us"), {"1@lid", "1@lid"}, {"status@broadcast"}, {"@g.us"}, {"invalid"}} {
		body.Recipients = r
		failf(t, body.destinations() != nil, "accepted %v", r)
	}
	body.Recipients, body.MessageIDs = []string{"1@g.us"}, []string{"m", "m"}
	failIf(t, body.destinations() != nil, "accepted duplicate source")
}

func TestForwardOrderAndFailures(t *testing.T) {
	newTestStore(t)
	ctx := context.Background()
	for i, id := range []string{"a", "b"} {
		insertMsg(t, Message{ID: id, ChatJID: "chat", SenderID: "source", Text: id, Timestamp: fmt.Sprintf("2026-01-01T00:00:0%dZ", i), Status: "received"}, true)
	}
	_, err := store.forwardItems(ctx, "other", []string{"a"})
	failIf(t, !errors.Is(err, errForwardUnavailable), err)
	_, err = store.forwardItems(ctx, "chat", []string{"a", "missing"})
	failIf(t, !errors.Is(err, errForwardUnavailable), err)
	items := mustVal(store.forwardItems(ctx, "chat", []string{"b", "a"}))(t)
	var calls []string
	to := forwardRequest{[]string{"b", "a"}, []string{"1@lid", "2@g.us"}}.destinations()
	results := deliverForwards(ctx, to, items, func(jid types.JID, item forwardItem) error {
		text := item.wire.GetExtendedTextMessage()
		failIf(t, !text.GetContextInfo().GetIsForwarded() || text.GetContextInfo().GetForwardingScore() != 1, "missing forwarding context")
		calls = append(calls, jid.User+text.GetText())
		if len(calls) == 1 {
			return errors.New("failed")
		}
		return nil
	})
	failf(t, !reflect.DeepEqual(calls, []string{"1a", "1b", "2a", "2b"}) || !reflect.DeepEqual(results, []forwardResult{{"1@lid", []string{"a"}}, {"2@g.us", []string{}}}), "%v %v", calls, results)
}

func TestForwardAttachments(t *testing.T) {
	path, caption := proto.String("/media"), proto.String("caption")
	for _, original := range []*waE2E.Message{
		{ImageMessage: &waE2E.ImageMessage{DirectPath: path, Caption: caption, ContextInfo: &waE2E.ContextInfo{Participant: proto.String("source")}}},
		{VideoMessage: &waE2E.VideoMessage{DirectPath: path, Caption: caption}},
		{DocumentMessage: &waE2E.DocumentMessage{DirectPath: path, Caption: caption, FileName: proto.String("test.pdf")}},
		{AudioMessage: &waE2E.AudioMessage{DirectPath: path, PTT: proto.Bool(true)}},
		{StickerMessage: &waE2E.StickerMessage{DirectPath: path, IsAnimated: proto.Bool(true)}},
	} {
		kind, text, name, payload := attachmentFromMessage(original, true)
		wire := mustVal(forwardWire(Message{MediaType: kind, MediaPayload: payload, Text: text, AttachmentName: name}))(t)
		forwarded, body, filename, media := getAttachment(wire)
		info := media.(interface{ GetContextInfo() *waE2E.ContextInfo }).GetContextInfo()
		failf(t, forwarded != kind || body != text || media.GetDirectPath() != *path || !info.GetIsForwarded() || info.GetParticipant() != "" || (kind == "document" && filename != "test.pdf") || (kind == "audio" && !wire.GetAudioMessage().GetPTT()) || (kind == "sticker" && !wire.GetStickerMessage().GetIsAnimated()), "bad forward: %v", wire)
	}
	if _, err := forwardWire(Message{MediaType: "image", Text: "caption"}); err == nil {
		t.Fatal("forwarded unavailable media")
	}
}

func TestOutgoingDispatchAndAckBypassStoreLock(t *testing.T) {
	newTestStore(t)
	m := &WAManager{store: store}
	msg := Message{ID: "outgoing", ChatJID: "123@s.whatsapp.net", SenderID: "456@s.whatsapp.net", Text: "hello", Timestamp: "2026-07-19T12:00:00Z", Status: "sent", IsFromMe: true}
	store.mu.Lock()
	locked := true
	defer func() {
		if locked {
			store.mu.Unlock()
		}
	}()
	observed := make(chan string, 1)
	go func() {
		m.store.mu.Lock()
		defer m.store.mu.Unlock()
		var status string
		_ = m.store.db.QueryRow("SELECT status FROM messages WHERE id = ?", msg.ID).Scan(&status)
		observed <- status
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type res struct {
		msg Message
		err error
	}
	ack := make(chan res, 1)
	go func() {
		r, err := m.dispatchOutgoing(ctx, msg, func() (whatsmeow.SendResponse, error) {
			m.outgoing.captureReceipts([]string{msg.ID}, "read")
			m.outgoing.captureReceipts([]string{msg.ID}, "delivered")
			return whatsmeow.SendResponse{}, nil
		})
		ack <- res{r, err}
	}()
	select {
	case got := <-ack:
		failf(t, got.err != nil || got.msg.ID != msg.ID || got.msg.Status != "sent", "send response = %+v, error = %v", got.msg, got.err)
	case <-time.After(3 * time.Second):
		t.Fatal("acknowledged send waited for the store lock")
	}
	cancel()
	store.mu.Unlock()
	locked = false
	select {
	case status := <-observed:
		failf(t, status != "read", "ordinary writer observed status %q, want read", status)
	case <-time.After(3 * time.Second):
		t.Fatal("ordinary writer did not resume")
	}
}

func TestFailedOutgoingSendIsDiscarded(t *testing.T) {
	newTestStore(t)
	m, sendErr := &WAManager{store: store}, errors.New("send failed")
	if _, err := m.dispatchOutgoing(context.Background(), Message{ID: "failed"}, func() (whatsmeow.SendResponse, error) { return whatsmeow.SendResponse{}, sendErr }); !errors.Is(err, sendErr) {
		t.Fatalf("send error = %v, want %v", err, sendErr)
	}
	failIf(t, len(m.outgoing.tracked) != 0 || len(m.outgoing.ready) != 0 || m.outgoing.running, "failed send left persistence work in the queue")
}

func TestOutgoingWriteRetriesAfterSQLiteFailure(t *testing.T) {
	newTestStore(t)
	m := &WAManager{store: store}
	mustExec(t, m.store.db, `CREATE TRIGGER reject_outgoing BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT, 'write unavailable'); END`)
	msg := Message{ID: "retry", ChatJID: "123@s.whatsapp.net", SenderID: "456@s.whatsapp.net", Text: "hello", Timestamp: "2026-07-19T12:00:00Z", Status: "sent", IsFromMe: true}
	sends := 0
	mustVal(m.dispatchOutgoing(context.Background(), msg, func() (whatsmeow.SendResponse, error) { sends++; return whatsmeow.SendResponse{}, nil }))(t)
	waitUntil(t, 5*time.Second, "waiting for retry", func() bool {
		m.outgoing.mu.Lock()
		defer m.outgoing.mu.Unlock()
		return !m.outgoing.running && m.outgoing.tracked[msg.ID] != nil
	})
	mustExec(t, m.store.db, "DROP TRIGGER reject_outgoing")
	waitUntil(t, 5*time.Second, "waiting for commit", func() bool {
		m.outgoing.mu.Lock()
		defer m.outgoing.mu.Unlock()
		return m.outgoing.tracked[msg.ID] == nil
	})
	status := queryVal[string](t, m.store.db, "SELECT status FROM messages WHERE id = ?", msg.ID)
	failf(t, status != "sent" || sends != 1, "status=%q sends=%d", status, sends)
}
