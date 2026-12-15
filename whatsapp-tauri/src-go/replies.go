package main

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

type Quote struct {
	ID        string `json:"id"`
	SenderID  string `json:"senderId"`
	Text      string `json:"text"`
	MediaType string `json:"mediaType,omitempty"`
	FromMe    bool   `json:"isFromMe,omitempty"`
}

func (q *Quote) encode() string {
	if q == nil {
		return ""
	}
	data, _ := json.Marshal(q)
	return string(data)
}

func decodeQuote(data string) *Quote {
	var q Quote
	if data == "" || json.Unmarshal([]byte(data), &q) != nil || q.ID == "" {
		return nil
	}
	return &q
}

func extractQuote(m *waE2E.Message) *Quote {
	for _, c := range []*waE2E.ContextInfo{m.GetExtendedTextMessage().GetContextInfo(), m.GetImageMessage().GetContextInfo(), m.GetVideoMessage().GetContextInfo(), m.GetAudioMessage().GetContextInfo(), m.GetDocumentMessage().GetContextInfo()} {
		if c.GetStanzaID() == "" || c.GetQuotedMessage() == nil {
			continue
		}
		original := c.GetQuotedMessage()
		kind, caption, _, _ := attachmentFromMessage(original, false)
		text := original.GetConversation()
		if text == "" {
			text = original.GetExtendedTextMessage().GetText()
		}
		if text == "" {
			text = caption
		}
		return &Quote{ID: c.GetStanzaID(), SenderID: c.GetParticipant(), Text: text, MediaType: kind}
	}
	return nil
}

func (s *UserDataStore) messageTarget(ctx context.Context, chat, id string) (*Quote, error) {
	q := &Quote{ID: id}
	err := s.db.QueryRowContext(ctx, `SELECT sender_jid,text,COALESCE(media_type,''),is_from_me FROM messages WHERE chat_jid=? AND id=? AND change_kind NOT IN ('delete','revoke')`, chat, id).Scan(&q.SenderID, &q.Text, &q.MediaType, &q.FromMe)
	return q, err
}

var mentionToken = regexp.MustCompile(`@[0-9]+`)

func validMentions(chat, text string, mentions []string) bool {
	if len(mentions) == 0 {
		return true
	}
	if !strings.HasSuffix(chat, "@g.us") {
		return false
	}
	i := 0
	for _, token := range mentionToken.FindAllString(text, -1) {
		jid := mentions[i]
		normalized, err := normalizeParticipantJID(jid)
		if err != nil || normalized != jid {
			return false
		}
		if strings.SplitN(jid, "@", 2)[0] == token[1:] {
			i++
			if i == len(mentions) {
				return true
			}
		}
	}
	return false
}

func replyContext(q *Quote) *waE2E.ContextInfo {
	if q == nil {
		return &waE2E.ContextInfo{}
	}
	sender := q.SenderID
	if jid, err := types.ParseJID(sender); err == nil {
		sender = jid.ToNonAD().String()
	}
	original := &waE2E.Message{}
	switch q.MediaType {
	case "image":
		original.ImageMessage = &waE2E.ImageMessage{Caption: &q.Text}
	case "video":
		original.VideoMessage = &waE2E.VideoMessage{Caption: &q.Text}
	case "document":
		original.DocumentMessage = &waE2E.DocumentMessage{Caption: &q.Text}
	case "audio":
		original.AudioMessage = &waE2E.AudioMessage{}
	default:
		original.Conversation = &q.Text
	}
	return &waE2E.ContextInfo{StanzaID: proto.String(q.ID), Participant: &sender, QuotedMessage: original}
}

func attachMessageContext(m *waE2E.Message, q *Quote, mentions []string) {
	c := replyContext(q)
	c.MentionedJID = mentions
	switch {
	case m.ImageMessage != nil:
		m.ImageMessage.ContextInfo = c
	case m.VideoMessage != nil:
		m.VideoMessage.ContextInfo = c
	case m.DocumentMessage != nil:
		m.DocumentMessage.ContextInfo = c
	case m.AudioMessage != nil:
		m.AudioMessage.ContextInfo = c
	default:
		m.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: m.Conversation, ContextInfo: c}
		m.Conversation = nil
	}
}
