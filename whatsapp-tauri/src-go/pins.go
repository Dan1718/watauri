package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

type pinnedMessage struct {
	Quote
	MentionedJIDs []string `json:"mentionedJids"`
	Expires       int64    `json:"expires"`
}

func (s *UserDataStore) activePins(ctx context.Context, chat string) ([]pinnedMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.message_id,COALESCE(m.sender_jid,''),COALESCE(m.text,''),COALESCE(m.media_type,''),COALESCE(m.is_from_me,0),COALESCE(m.mentioned_jids,'[]'),p.expires
 FROM message_pins p LEFT JOIN messages m ON m.chat_jid=p.chat_jid AND m.id=p.message_id
 WHERE COALESCE(m.change_kind,'') NOT IN ('delete','revoke') AND p.chat_jid=? AND p.expires>? ORDER BY p.changed DESC,p.message_id LIMIT 3`, chat, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pins := []pinnedMessage{}
	for rows.Next() {
		var p pinnedMessage
		var mentions string
		if err = rows.Scan(&p.ID, &p.SenderID, &p.Text, &p.MediaType, &p.FromMe, &mentions, &p.Expires); err != nil {
			return nil, err
		}
		p.MentionedJIDs = decodeMentionedJIDs(mentions)
		pins = append(pins, p)
	}
	return pins, rows.Err()
}

// Keep unpin timestamps so an older history batch cannot resurrect a pin.
func (s *UserDataStore) applyPin(chat string, m *waE2E.Message, at time.Time) error {
	pin := m.GetPinInChatMessage()
	changed := pin.GetSenderTimestampMS()
	if changed <= 0 {
		changed = at.UnixMilli()
	}
	return s.recordPin(chat, pin.GetKey().GetID(), changed, pin.GetType(), m.GetMessageContextInfo().GetMessageAddOnDurationInSecs())
}

func (s *UserDataStore) historyPin(chat string, info *waWeb.WebMessageInfo) error {
	pin := info.GetPinInChat()
	id := info.GetKey().GetID()
	changed := pin.GetSenderTimestampMS()
	if changed <= 0 {
		changed = pin.GetServerTimestampMS()
	}
	if changed <= 0 {
		return nil
	}
	return s.recordPin(chat, id, changed, waE2E.PinInChatMessage_Type(pin.GetType()), pin.GetMessageAddOnContextInfo().GetMessageAddOnDurationInSecs())
}

func (s *UserDataStore) recordPin(chat, id string, changed int64, kind waE2E.PinInChatMessage_Type, duration uint32) error {
	if id == "" {
		return nil
	}
	var expires int64
	switch kind {
	case waE2E.PinInChatMessage_PIN_FOR_ALL:
		if duration == 0 {
			duration = 604800
		}
		expires = changed + int64(duration)*1000
	case waE2E.PinInChatMessage_UNPIN_FOR_ALL:
	default:
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO message_pins(chat_jid,message_id,changed,expires) VALUES(?,?,?,?)
 ON CONFLICT(chat_jid,message_id) DO UPDATE SET changed=excluded.changed,expires=excluded.expires
 WHERE excluded.changed>changed OR (excluded.changed=changed AND excluded.expires=0)`, chat, id, changed, expires)
	return err
}

func canPinInGroup(group *types.GroupInfo, phone, lid types.JID) bool {
	if group == nil || group.Suspended {
		return false
	}
	for _, member := range group.Participants {
		for _, id := range []types.JID{member.JID, member.PhoneNumber, member.LID} {
			if !id.IsEmpty() && (id.ToNonAD() == phone.ToNonAD() || id.ToNonAD() == lid.ToNonAD()) {
				return member.IsAdmin || member.IsSuperAdmin || (!group.IsLocked && !group.IsAnnounce)
			}
		}
	}
	return false
}

func handlePins(w http.ResponseWriter, r *http.Request, chat string) {
	ctx := r.Context()
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		pins, err := store.activePins(ctx, chat)
		if err != nil {
			writeJSONError(w, "Could not load pins", 500)
			return
		}
		json.NewEncoder(w).Encode(pins)
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "GET, POST")
		return
	}
	var body struct {
		ID      string  `json:"id"`
		Seconds *uint32 `json:"seconds"`
	}
	to, err := types.ParseJID(chat)
	if err != nil || to.User == "" || to.Server == "" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil || body.ID == "" || body.Seconds == nil {
		writeJSONError(w, "Invalid pin request", 400)
		return
	}
	seconds := *body.Seconds
	if seconds != 0 && seconds != 86400 && seconds != 604800 && seconds != 2592000 {
		writeJSONError(w, "Invalid pin duration", 400)
		return
	}
	target, err := store.messageTarget(ctx, chat, body.ID)
	if err != nil {
		writeJSONError(w, "Message unavailable", 404)
		return
	}
	if wa == nil {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil || !client.IsConnected() {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	if to.Server == types.GroupServer {
		group, err := client.GetGroupInfo(ctx, to)
		if err != nil {
			writeJSONError(w, "Could not check group permissions", 502)
			return
		}
		if !canPinInGroup(group, client.Store.GetJID(), client.Store.GetLID()) {
			writeJSONError(w, "You cannot pin messages in this group", 403)
			return
		}
	}
	// Serialize the local limit check through acknowledgement and storage.
	wa.pinWrites.Lock()
	defer wa.pinWrites.Unlock()
	kind := waE2E.PinInChatMessage_UNPIN_FOR_ALL
	if seconds != 0 {
		pins, err := store.activePins(ctx, chat)
		if err != nil {
			writeJSONError(w, "Could not load pins", 500)
			return
		}
		if len(pins) >= 3 {
			writeJSONError(w, "Unpin a message first", 409)
			return
		}
		kind = waE2E.PinInChatMessage_PIN_FOR_ALL
	}
	sender, _ := types.ParseJID(target.SenderID)
	if target.FromMe {
		sender = types.EmptyJID
	}
	now := time.Now()
	wire := &waE2E.Message{
		PinInChatMessage: &waE2E.PinInChatMessage{
			Key:               client.BuildMessageKey(to, sender, body.ID),
			Type:              &kind,
			SenderTimestampMS: proto.Int64(now.UnixMilli()),
		},
		MessageContextInfo: &waE2E.MessageContextInfo{MessageAddOnDurationInSecs: &seconds},
	}
	if _, err = client.SendMessage(ctx, to, wire); err != nil {
		writeJSONError(w, "WhatsApp rejected the pin change", 502)
		return
	}
	if err = store.applyPin(chat, wire, now); err != nil {
		log.Print(err)
		writeJSONError(w, "Could not save pin", 500)
		return
	}
	publishRealtime(RealtimeEvent{Type: "chat", ChatID: chat})
	json.NewEncoder(w).Encode(true)
}
