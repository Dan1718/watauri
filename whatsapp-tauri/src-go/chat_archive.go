package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types"
)

func (s *UserDataStore) setAutoUnarchive(enabled bool, changed int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO archive_settings(id,auto_unarchive,changed) VALUES(1,?,?)
 ON CONFLICT(id) DO UPDATE SET auto_unarchive=excluded.auto_unarchive,changed=excluded.changed
 WHERE excluded.changed>archive_settings.changed`, enabled, changed)
	return err
}

// Archive patches also unpin. Preserve any later pin from another device.
const archiveConflict = ` ON CONFLICT(jid) DO UPDATE SET
 is_archived=excluded.is_archived, archive_changed_at=excluded.archive_changed_at,
 is_pinned=CASE WHEN excluded.is_archived AND chats.pin_changed_at<=excluded.archive_changed_at THEN 0 ELSE chats.is_pinned END,
 pin_changed_at=CASE WHEN excluded.is_archived THEN max(chats.pin_changed_at,excluded.archive_changed_at) ELSE chats.pin_changed_at END
 WHERE excluded.archive_changed_at>chats.archive_changed_at`

func (s *UserDataStore) applyChatArchive(jid types.JID, archived bool, changed int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.canonicalDirectChatJIDLocked(jid.ToNonAD().String())
	if err != nil {
		return err
	}
	changed = max(1, changed)
	result, err := s.db.Exec(`INSERT INTO chats(jid,is_group,is_archived,archive_changed_at,pin_changed_at)
 VALUES(?,?,?,?,CASE WHEN ? THEN ? ELSE 0 END)`+archiveConflict, id, jid.Server == types.GroupServer, archived, changed, archived, changed)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if n > 0 {
		publishRealtime(RealtimeEvent{Type: "chat", ChatID: id})
	}
	return err
}

func mergeChatArchiveAlias(tx *sql.Tx, lid, phone string) error {
	_, err := tx.Exec(`INSERT INTO chats(jid,is_archived,archive_changed_at)
 SELECT ?,is_archived,archive_changed_at FROM chats WHERE jid=? AND archive_changed_at>0`+archiveConflict, phone, lid)
	return err
}

func handleChatArchive(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		Archived *bool `json:"archived"`
	}
	jid, err := types.ParseJID(id)
	if err != nil || jid.User == "" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Archived == nil {
		writeJSONError(w, "expected chat ID and archived boolean", 400)
		return
	}
	if wa == nil {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	// Serialize with pins because archiving changes both fields.
	wa.chatPinWrites.Lock()
	defer wa.chatPinWrites.Unlock()
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	var send func(context.Context, appstate.PatchInfo) error
	if client != nil && client.IsConnected() {
		send = client.SendAppState
	}
	syncChatArchive(w, r, jid, *body.Archived, send)
}

func syncChatArchive(w http.ResponseWriter, r *http.Request, jid types.JID, archived bool, send func(context.Context, appstate.PatchInfo) error) {
	id := jid.String()
	var current bool
	var epoch int64
	var messageID, sender string
	var fromMe bool
	store.mu.RLock()
	err := store.db.QueryRowContext(r.Context(), `SELECT c.is_archived,COALESCE(c.last_message_timestamp_epoch,0),
 COALESCE(m.id,''),COALESCE(m.sender_jid,''),COALESCE(m.is_from_me,0)
 FROM chats c LEFT JOIN messages m ON m.id=c.last_message_id AND m.chat_jid=c.jid WHERE c.jid=?`, id).Scan(&current, &epoch, &messageID, &sender, &fromMe)
	store.mu.RUnlock()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
		return
	case err != nil:
		writeJSONError(w, "failed to read chat", 500)
		return
	case current == archived:
		w.WriteHeader(204)
		return
	}
	if send == nil {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	var last time.Time
	if epoch != 0 {
		last = time.Unix(0, epoch)
	}
	var key *waCommon.MessageKey
	if messageID != "" {
		key = &waCommon.MessageKey{RemoteJID: &id, ID: &messageID, FromMe: &fromMe}
		if jid.Server == types.GroupServer && !fromMe && sender != "" {
			key.Participant = &sender
		}
	}
	patch := appstate.BuildArchive(jid, archived, last, key)
	patch.Timestamp = time.Now()
	if err := send(r.Context(), patch); err != nil {
		writeJSONError(w, "failed to sync archive", 502)
		return
	}
	if err := store.applyChatArchive(jid, archived, patch.Timestamp.UnixMilli()); err != nil {
		writeJSONError(w, "failed to save archive", 500)
		return
	}
	w.WriteHeader(204)
}
