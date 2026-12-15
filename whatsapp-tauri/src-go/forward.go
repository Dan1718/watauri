package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

type forwardRequest struct {
	MessageIDs []string `json:"messageIds"`
	Recipients []string `json:"recipients"`
}

func uniqueIDs(ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return len(ids) > 0
}

func (body forwardRequest) destinations() []types.JID {
	if len(body.Recipients) > 20 || !uniqueIDs(body.Recipients) || !uniqueIDs(body.MessageIDs) {
		return nil
	}
	var result []types.JID
	for _, id := range body.Recipients {
		to, err := types.ParseJID(id)
		if err != nil || to.User == "" || to.ToNonAD().String() != id || (to.Server != types.GroupServer && to.Server != types.DefaultUserServer && to.Server != types.HiddenUserServer) {
			return nil
		}
		result = append(result, to)
	}
	return result
}

var errForwardUnavailable = errors.New("one or more messages cannot be forwarded")

// Rebuild only the content. Never copy reply, mention or sender context across chats.
func forwardWire(m Message) (*waE2E.Message, error) {
	info := &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(1)}
	if m.MediaType == "" {
		if strings.TrimSpace(m.Text) == "" {
			return nil, errForwardUnavailable
		}
		return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &m.Text, ContextInfo: info}}, nil
	}
	var wire waE2E.Message
	if proto.Unmarshal(m.MediaPayload, &wire) != nil {
		return nil, errForwardUnavailable
	}
	kind, _, _, media := getAttachment(&wire)
	if media == nil || kind != m.MediaType || media.GetDirectPath() == "" {
		return nil, errForwardUnavailable
	}
	switch v := media.(type) {
	case *waE2E.ImageMessage:
		v.ContextInfo = info
		v.Caption = &m.Text
	case *waE2E.VideoMessage:
		v.ContextInfo = info
		v.Caption = &m.Text
	case *waE2E.AudioMessage:
		v.ContextInfo = info
	case *waE2E.StickerMessage:
		v.ContextInfo = info
	case *waE2E.DocumentMessage:
		v.ContextInfo = info
		v.FileName = &m.AttachmentName
		if m.Text != "" {
			v.Caption = &m.Text
			return &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &wire}}, nil
		}
	default:
		return nil, errForwardUnavailable
	}
	return &wire, nil
}

type forwardItem struct {
	source Message
	wire   *waE2E.Message
}

func (s *UserDataStore) forwardItems(ctx context.Context, chat string, ids []string) ([]forwardItem, error) {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
 SELECT id, COALESCE(text,''), COALESCE(media_type,''), attachment_name, media_payload
 FROM messages WHERE chat_jid=? AND change_kind NOT IN ('delete','revoke') AND id IN (SELECT value FROM json_each(?))
 ORDER BY timestamp_epoch, id`, chat, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []forwardItem
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Text, &m.MediaType, &m.AttachmentName, &m.MediaPayload); err != nil {
			return nil, err
		}
		wire, err := forwardWire(m)
		if err != nil {
			return nil, err
		}
		items = append(items, forwardItem{m, wire})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(items) != len(ids) {
		return nil, errForwardUnavailable
	}
	return items, nil
}

type forwardResult struct {
	Recipient string   `json:"recipient"`
	Failed    []string `json:"failed"`
}

func deliverForwards(ctx context.Context, to []types.JID, items []forwardItem, send func(types.JID, forwardItem) error) []forwardResult {
	var results []forwardResult
	for _, jid := range to {
		result := forwardResult{jid.String(), []string{}}
		for _, item := range items {
			if ctx.Err() != nil || send(jid, item) != nil {
				result.Failed = append(result.Failed, item.source.ID)
			}
		}
		results = append(results, result)
	}
	return results
}

func handleForward(w http.ResponseWriter, r *http.Request, chat string) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	var body forwardRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeJSONError(w, "Invalid forward request", 400)
		return
	}
	to := body.destinations()
	if len(to) == 0 {
		writeJSONError(w, "Choose messages and up to 20 distinct recipients", 400)
		return
	}
	if wa == nil || store == nil {
		writeJSONError(w, "WhatsApp is unavailable", 503)
		return
	}
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil || client.Store.ID == nil {
		writeJSONError(w, "WhatsApp is unavailable", 503)
		return
	}
	sender := client.Store.ID.String()
	ctx := r.Context()
	items, err := store.forwardItems(ctx, chat, body.MessageIDs)
	if errors.Is(err, errForwardUnavailable) {
		writeJSONError(w, err.Error(), 400)
		return
	}
	if err != nil {
		writeJSONError(w, "Could not load messages", 500)
		return
	}
	results := deliverForwards(ctx, to, items, func(jid types.JID, item forwardItem) error {
		id := client.GenerateMessageID()
		m := item.source
		m.ID = id
		m.ChatJID = jid.String()
		m.SenderID = sender
		m.IsFromMe = true
		m.Status = "sent"
		m.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
		_, err := wa.dispatchOutgoing(ctx, m, func() (whatsmeow.SendResponse, error) {
			return client.SendMessage(ctx, jid, proto.Clone(item.wire).(*waE2E.Message), whatsmeow.SendRequestExtra{ID: id})
		})
		return err
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(results)
}
