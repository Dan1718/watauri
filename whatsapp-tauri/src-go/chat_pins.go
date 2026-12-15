package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types"
)

const maxChatPins = 3

// App-state can arrive before history. Keep even an unpin timestamp so that
// stale history cannot resurrect a pin.
func (s *UserDataStore) applyChatPin(jid types.JID, pinned bool, changed int64) error {
	s.mu.Lock()
	id, err := s.canonicalDirectChatJIDLocked(jid.ToNonAD().String())
	if err != nil {
		s.mu.Unlock()
		return err
	}
	result, err := s.db.Exec(`INSERT INTO chats(jid,is_group,is_pinned,pin_changed_at) VALUES(?,?,?,?)
 ON CONFLICT(jid) DO UPDATE SET is_pinned=excluded.is_pinned,pin_changed_at=excluded.pin_changed_at
 WHERE excluded.pin_changed_at>chats.pin_changed_at`, id, jid.Server == types.GroupServer, pinned, max(changed, 1))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if n > 0 {
		publishRealtime(RealtimeEvent{Type: "chat", ChatID: id})
	}
	return err
}

// Older installations already processed full sync in WhatsMeow.
func (wa *WAManager) restoreChatPins(ctx context.Context) {
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil || client.Store == nil || client.Store.ChatSettings == nil || wa.store == nil {
		return
	}
	ids, err := wa.store.uninitializedPinIDs(ctx)
	if err != nil {
		log.Printf("[wa] read chat pins: %v", err)
		return
	}
	for _, id := range ids {
		jid, err := types.ParseJID(id)
		if err != nil {
			continue
		}
		settings, err := client.Store.ChatSettings.GetChatSettings(ctx, jid)
		if err != nil {
			log.Printf("[wa] read chat settings: %v", err)
			return
		}
		if settings.Pinned {
			if err := wa.store.applyChatPin(jid, true, 1); err != nil {
				log.Printf("[wa] restore chat pin: %v", err)
			}
		}
	}
}

func (s *UserDataStore) uninitializedPinIDs(ctx context.Context) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.QueryContext(ctx, `SELECT jid FROM chats WHERE pin_changed_at=0
 UNION SELECT lid_jid FROM jid_mappings JOIN chats ON jid=phone_jid WHERE pin_changed_at=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func handleChatPin(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		Pinned *bool `json:"pinned"`
	}
	jid, err := types.ParseJID(id)
	if err != nil || jid.User == "" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Pinned == nil {
		writeJSONError(w, "expected chat ID and pinned boolean", 400)
		return
	}
	if wa == nil {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	wa.chatPinWrites.Lock()
	defer wa.chatPinWrites.Unlock()
	var current bool
	var count int
	store.mu.RLock()
	err = store.db.QueryRowContext(r.Context(), "SELECT is_pinned,(SELECT COUNT(*) FROM chats WHERE is_pinned=1) FROM chats WHERE jid=?", id).Scan(&current, &count)
	store.mu.RUnlock()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
		return
	case err != nil:
		writeJSONError(w, "failed to read chat pins", 500)
		return
	case current == *body.Pinned:
		w.WriteHeader(204)
		return
	case *body.Pinned && count >= maxChatPins:
		writeJSONError(w, "Unpin a chat first. You can pin up to three chats.", 409)
		return
	}
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil || !client.IsConnected() {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	patch := appstate.BuildPin(jid, *body.Pinned)
	patch.Timestamp = time.Now()
	if err := client.SendAppState(r.Context(), patch); err != nil {
		writeJSONError(w, "failed to sync chat pin", 502)
		return
	}
	if err := store.applyChatPin(jid, *body.Pinned, patch.Timestamp.UnixMilli()); err != nil {
		writeJSONError(w, "failed to save chat pin", 500)
		return
	}
	w.WriteHeader(204)
}

// A pin can arrive under a linked ID before its phone mapping is known.
func mergeChatPinAlias(tx *sql.Tx, lid, phone string) error {
	_, err := tx.Exec(`INSERT INTO chats(jid,is_pinned,pin_changed_at)
 SELECT ?,is_pinned,pin_changed_at FROM chats WHERE jid=? AND pin_changed_at>0
 ON CONFLICT(jid) DO UPDATE SET is_pinned=excluded.is_pinned,pin_changed_at=excluded.pin_changed_at
 WHERE excluded.pin_changed_at>chats.pin_changed_at`, phone, lid)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE chats SET is_pinned=0 WHERE jid=? AND is_pinned=1", lid)
	return err
}
