package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestForwardRecipients(t *testing.T) {
	body := forwardRequest{MessageIDs: []string{"m"}}
	for i := 1; i <= 20; i++ {
		body.Recipients = append(body.Recipients, fmt.Sprintf("%d@s.whatsapp.net", i))
	}
	if len(body.destinations()) != 20 {
		t.Fatal("expected 20 recipients")
	}
	for _, ids := range [][]string{nil, append(body.Recipients, "1@g.us"), {"1@lid", "1@lid"}, {"status@broadcast"}, {"@g.us"}, {"invalid"}} {
		body.Recipients = ids
		if body.destinations() != nil {
			t.Fatalf("accepted %v", ids)
		}
	}
	body.Recipients = []string{"1@g.us"}
	body.MessageIDs = []string{"m", "m"}
	if body.destinations() != nil {
		t.Fatal("accepted duplicate source")
	}
}

func TestForwardOrderAndFailures(t *testing.T) {
	newTestStore(t)
	ctx := context.Background()
	for i, id := range []string{"a", "b"} {
		if err := store.InsertMessage(Message{ID: id, ChatJID: "chat", SenderID: "source", Text: id, Timestamp: fmt.Sprintf("2026-01-01T00:00:0%dZ", i), Status: "received"}, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.forwardItems(ctx, "other", []string{"a"}); !errors.Is(err, errForwardUnavailable) {
		t.Fatal(err)
	}
	if _, err := store.forwardItems(ctx, "chat", []string{"a", "missing"}); !errors.Is(err, errForwardUnavailable) {
		t.Fatal(err)
	}
	items, err := store.forwardItems(ctx, "chat", []string{"b", "a"})
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	to := forwardRequest{[]string{"b", "a"}, []string{"1@lid", "2@g.us"}}.destinations()
	results := deliverForwards(ctx, to, items, func(jid types.JID, item forwardItem) error {
		text := item.wire.GetExtendedTextMessage()
		if !text.GetContextInfo().GetIsForwarded() || text.GetContextInfo().GetForwardingScore() != 1 {
			t.Fatal("missing forwarding context")
		}
		calls = append(calls, jid.User+text.GetText())
		if len(calls) == 1 {
			return errors.New("failed")
		}
		return nil
	})
	if !reflect.DeepEqual(calls, []string{"1a", "1b", "2a", "2b"}) || !reflect.DeepEqual(results, []forwardResult{{"1@lid", []string{"a"}}, {"2@g.us", []string{}}}) {
		t.Fatalf("%v %v", calls, results)
	}
}

func TestForwardAttachments(t *testing.T) {
	path := proto.String("/media")
	caption := proto.String("caption")
	for _, original := range []*waE2E.Message{
		{ImageMessage: &waE2E.ImageMessage{DirectPath: path, Caption: caption, ContextInfo: &waE2E.ContextInfo{Participant: proto.String("source")}}},
		{VideoMessage: &waE2E.VideoMessage{DirectPath: path, Caption: caption}},
		{DocumentMessage: &waE2E.DocumentMessage{DirectPath: path, Caption: caption, FileName: proto.String("test.pdf")}},
		{AudioMessage: &waE2E.AudioMessage{DirectPath: path, PTT: proto.Bool(true)}},
		{StickerMessage: &waE2E.StickerMessage{DirectPath: path, IsAnimated: proto.Bool(true)}},
	} {
		kind, text, name, payload := attachmentFromMessage(original, true)
		wire, err := forwardWire(Message{MediaType: kind, MediaPayload: payload, Text: text, AttachmentName: name})
		if err != nil {
			t.Fatal(kind, err)
		}
		forwarded, body, filename, media := getAttachment(wire)
		info := media.(interface{ GetContextInfo() *waE2E.ContextInfo }).GetContextInfo()
		if forwarded != kind || body != text || media.GetDirectPath() != *path || !info.GetIsForwarded() || info.GetParticipant() != "" || (kind == "document" && filename != "test.pdf") || (kind == "audio" && !wire.GetAudioMessage().GetPTT()) || (kind == "sticker" && !wire.GetStickerMessage().GetIsAnimated()) {
			t.Fatalf("bad forward: %v", wire)
		}
	}
	if _, err := forwardWire(Message{MediaType: "image", Text: "caption"}); err == nil {
		t.Fatal("forwarded unavailable media")
	}
}
