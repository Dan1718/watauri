package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type messageChange struct {
	ID, Kind, Text, Sender string
	Mentions               []string
	At                     int64
	Own, CheckAuthor       bool
}

func eventChange(e *events.Message) (messageChange, bool) {
	p := e.Message.GetProtocolMessage()
	// ParseWebMessage unwraps the edit for history imports. Read its original key.
	if raw := e.RawMessage.GetEditedMessage().GetMessage().GetProtocolMessage(); raw != nil {
		p = raw
	}
	if p == nil {
		p = e.RawMessage.GetProtocolMessage()
	}
	if p == nil || p.GetKey().GetID() == "" {
		return messageChange{}, false
	}
	c := messageChange{ID: p.GetKey().GetID(), At: e.Info.Timestamp.UnixMilli(), Own: e.Info.IsFromMe, Sender: e.Info.Sender.ToNonAD().String()}
	switch p.GetType() {
	case waE2E.ProtocolMessage_REVOKE:
		c.Kind = "revoke"
		c.CheckAuthor = e.Info.Edit != types.EditAttributeAdminRevoke
	case waE2E.ProtocolMessage_MESSAGE_EDIT:
		c.Kind = "edit"
		c.CheckAuthor = true
		if p.GetTimestampMS() > 0 {
			c.At = p.GetTimestampMS()
		}
		m := p.GetEditedMessage()
		if m == nil {
			return messageChange{}, false
		}
		c.Text = m.GetConversation()
		if m.ExtendedTextMessage != nil {
			c.Text = m.GetExtendedTextMessage().GetText()
		}
		if kind, caption, _, _ := getAttachment(m); kind != "" {
			c.Text = caption
		} else if c.Text == "" {
			return messageChange{}, false
		}
		c.Mentions = extractMentionedJIDs(m)
	default:
		return messageChange{}, false
	}
	return c, true
}

const changeConflict = ` ON CONFLICT(chat,id) DO UPDATE SET kind=excluded.kind,at=excluded.at,data=excluded.data
 WHERE excluded.kind='delete' OR (kind='edit' AND (excluded.kind='revoke' OR excluded.at>at))`

func mergeChangeAlias(tx *sql.Tx, lid, phone string) error {
	if _, err := tx.Exec(`INSERT INTO pending_changes(chat,id,kind,at,data)
 SELECT ?,id,kind,at,data FROM pending_changes WHERE chat=?`+changeConflict, phone, lid); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM pending_changes WHERE chat=?", lid); err != nil {
		return err
	}
	return applyPendingChanges(tx, phone)
}

func (s *UserDataStore) changeMessage(chat string, c messageChange) error {
	if c.ID == "" || chat == "" {
		return errors.New("missing message key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	originalChat := chat
	chat, err := s.canonicalDirectChatJIDLocked(chat)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A direct chat may have been stored under a LID before its mapping arrived.
	var existing string
	err = tx.QueryRow(`SELECT chat_jid FROM messages WHERE id=? AND
 (chat_jid IN (?,?) OR chat_jid=(SELECT lid_jid FROM jid_mappings WHERE phone_jid=?))`, c.ID, chat, originalChat, chat).Scan(&existing)
	if err == nil {
		chat = existing
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	// Keep only unapplied events. Personal deletion wins over revoke, then edit.
	_, err = tx.Exec(`INSERT INTO pending_changes(chat,id,kind,at,data) VALUES(?,?,?,?,?)
`+changeConflict, chat, c.ID, c.Kind, c.At, data)
	if err != nil {
		return err
	}
	if err = applyPendingChanges(tx, chat); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	publishRealtime(RealtimeEvent{Type: "message", ChatID: chat, MessageIDs: []string{c.ID}})
	publishRealtime(RealtimeEvent{Type: "chat", ChatID: chat})
	return nil
}

// Run in the insertion transaction so stale history never becomes visible.
func applyPendingChanges(tx *sql.Tx, chat string) error {
	rows, err := tx.Query(`SELECT p.data FROM pending_changes p JOIN messages m ON m.id=p.id AND m.chat_jid=p.chat WHERE p.chat=?`, chat)
	if err != nil {
		return err
	}
	defer rows.Close()
	var changes []messageChange
	for rows.Next() {
		var data []byte
		var c messageChange
		if err = rows.Scan(&data); err != nil {
			return err
		}
		if err = json.Unmarshal(data, &c); err != nil {
			return err
		}
		changes = append(changes, c)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, c := range changes {
		if _, err = tx.Exec("DELETE FROM pending_changes WHERE chat=? AND id=?", chat, c.ID); err != nil {
			return err
		}
		rev, err := nextMessageRevision(tx)
		if err != nil {
			return err
		}
		mentions, _ := json.Marshal(c.Mentions)
		// The envelope sender, not the embedded key, identifies the author.
		// Linked-device deletes and server-marked admin revokes can target either side.
		const author = ` AND (? OR (is_from_me=? AND (? OR sender_jid=? OR EXISTS(
   SELECT 1 FROM jid_mappings WHERE (lid_jid=? AND phone_jid=sender_jid) OR (phone_jid=? AND lid_jid=sender_jid)))))`
		args := []any{!c.CheckAuthor, c.Own, c.Own || !strings.HasSuffix(chat, "@g.us"), c.Sender, c.Sender, c.Sender}
		var result sql.Result
		if c.Kind == "edit" {
			result, err = tx.Exec(`UPDATE messages SET text=?,mentioned_jids=?,change_kind='edit',changed_at=?,revision=?
   WHERE chat_jid=? AND id=? AND change_kind IN ('','edit') AND changed_at<?`+author,
				append([]any{c.Text, string(mentions), c.At, rev, chat, c.ID, c.At}, args...)...)
		} else {
			result, err = tx.Exec(`UPDATE messages SET text='',media_type='',attachment_name='',media_payload=NULL,quote='',mentioned_jids='[]',change_kind=?,changed_at=?,revision=?
   WHERE chat_jid=? AND id=? AND change_kind!='delete' AND change_kind!=?`+author,
				append([]any{c.Kind, c.At, rev, chat, c.ID, c.Kind}, args...)...)
		}
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if c.Kind == "delete" {
			_, err = tx.Exec(`UPDATE chats SET (last_message_id,last_message_text,last_message_timestamp,last_message_timestamp_epoch,last_message_sender)=
 (SELECT id,text,timestamp,timestamp_epoch,sender_jid FROM messages WHERE chat_jid=? AND change_kind!='delete' ORDER BY timestamp_epoch DESC,id DESC LIMIT 1)
 WHERE jid=? AND last_message_id=?`, chat, chat, c.ID)
		} else {
			_, err = tx.Exec("UPDATE chats SET last_message_text=? WHERE jid=? AND last_message_id=?", c.Text, chat, c.ID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func deletionPatch(chat types.JID, id string, own bool, at time.Time) appstate.PatchInfo {
	from := "0"
	if own {
		from = "1"
	}
	return appstate.PatchInfo{Timestamp: time.Now(), Type: appstate.WAPatchRegularHigh, Mutations: []appstate.MutationInfo{{
		Index: []string{appstate.IndexDeleteMessageForMe, chat.String(), id, from, "0"}, Version: 3,
		Value: &waSyncAction.SyncActionValue{DeleteMessageForMeAction: &waSyncAction.DeleteMessageForMeAction{DeleteMedia: proto.Bool(false), MessageTimestamp: proto.Int64(at.Unix())}},
	}}}
}

func editContent(kind, text string, mentions []string) *waE2E.Message {
	info := &waE2E.ContextInfo{MentionedJID: mentions}
	switch kind {
	case "image":
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: &text, ContextInfo: info}}
	case "video":
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: &text, ContextInfo: info}}
	case "document":
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: &text, ContextInfo: info}}
	default:
		return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &text, ContextInfo: info}}
	}
}

func handleMessageChange(w http.ResponseWriter, r *http.Request, chat string) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	var body struct {
		ID, Kind, Text string
		Mentions       []string
	}
	to, err := types.ParseJID(chat)
	if err != nil || to.User == "" || (to.Server != types.GroupServer && to.Server != types.DefaultUserServer && to.Server != types.HiddenUserServer) || json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&body) != nil || body.ID == "" || (body.Kind != "edit" && body.Kind != "delete" && body.Kind != "revoke") {
		writeJSONError(w, "Invalid message action", 400)
		return
	}
	c := messageChange{ID: body.ID, Kind: body.Kind, Text: body.Text, Mentions: body.Mentions}
	ctx := r.Context()
	var epoch int64
	var media, state string
	err = store.db.QueryRowContext(ctx, `SELECT timestamp_epoch,is_from_me,COALESCE(media_type,''),change_kind FROM messages WHERE chat_jid=? AND id=?`, chat, c.ID).Scan(&epoch, &c.Own, &media, &state)
	if err != nil || state == "delete" || (state == "revoke" && c.Kind != "delete") {
		writeJSONError(w, "Message unavailable", 404)
		return
	}
	at := time.Unix(0, epoch)
	if c.Kind != "delete" && (!c.Own || time.Since(at) > 48*time.Hour || (c.Kind == "edit" && time.Since(at) > 15*time.Minute)) {
		writeJSONError(w, "You can no longer change this message", 403)
		return
	}
	if c.Kind == "edit" && ((media == "" && strings.TrimSpace(c.Text) == "") || (media != "" && media != "image" && media != "video" && media != "document") || !validMentions(chat, c.Text, c.Mentions)) {
		writeJSONError(w, "Invalid edit", 400)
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
	c.At = time.Now().UnixMilli()
	if c.Kind == "delete" {
		err = client.SendAppState(ctx, deletionPatch(to, c.ID, c.Own, at))
	} else {
		wire := client.BuildRevoke(to, types.EmptyJID, c.ID)
		if c.Kind == "edit" {
			wire = client.BuildEdit(to, c.ID, editContent(media, c.Text, c.Mentions))
			c.At = wire.GetEditedMessage().GetMessage().GetProtocolMessage().GetTimestampMS()
		}
		_, err = client.SendMessage(ctx, to, wire)
	}
	if err != nil {
		writeJSONError(w, "WhatsApp could not apply this change", 502)
		return
	}
	if err = store.changeMessage(chat, c); err != nil {
		writeJSONError(w, "Change sent but could not be saved locally", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(true)
}
