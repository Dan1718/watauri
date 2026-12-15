package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func (s *UserDataStore) setReceiptSettings(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE receipt_settings SET enabled=?", enabled); err != nil {
		return err
	}
	if !enabled {
		if s.receiptCancel != nil {
			s.receiptCancel()
		}
		if _, err = tx.Exec("DELETE FROM pending_reads"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func handleReceiptSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Enabled == nil {
		writeJSONError(w, "expected enabled", 400)
		return
	}
	if err := store.setReceiptSettings(*body.Enabled); err != nil {
		writeJSONError(w, "cannot save receipt setting", 500)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Claim one sender at a time. A failed attempt becomes eligible again after
// 30 seconds, allowing other chats to make progress even after a restart.
func (s *UserDataStore) claimReads() (chat, sender string, ids []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	const eligible = ` FROM pending_reads p JOIN messages m ON m.id=p.message_id WHERE p.retry_at<=? AND (SELECT enabled FROM receipt_settings)`
	err = tx.QueryRow("SELECT chat_jid,sender_jid"+eligible+" LIMIT 1", now).Scan(&chat, &sender)
	if err != nil {
		return
	}
	rows, err := tx.Query("SELECT m.id"+eligible+" AND chat_jid=? AND sender_jid=? LIMIT 100", now, chat, sender)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return
	}
	for _, id := range ids {
		if _, err = tx.Exec("UPDATE pending_reads SET retry_at=? WHERE message_id=?", now+30, id); err != nil {
			return
		}
	}
	err = tx.Commit()
	return
}

// Recheck the claim under the same lock used by the privacy switch. The
// network call runs outside the lock and can be canceled on opt-out.
func (s *UserDataStore) receiptContext(id string) (context.Context, context.CancelFunc, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var pending bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pending_reads WHERE message_id=?)", id).Scan(&pending); err != nil || !pending {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	s.receiptCancel = cancel
	return ctx, cancel, true
}

func (wa *WAManager) sendPendingReads() {
	for {
		time.Sleep(time.Second)
		wa.mu.RLock()
		client, s, connected := wa.client, wa.store, wa.status == "connected" && wa.paired
		wa.mu.RUnlock()
		if !connected || client == nil || s == nil {
			continue
		}
		chat, sender, ids, err := s.claimReads()
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			log.Printf("claim read receipts: %v", err)
			continue
		}
		jid, err := types.ParseJID(chat)
		if err != nil {
			continue
		}
		author, err := types.ParseJID(sender)
		if err != nil {
			continue
		}
		ctx, cancel, ok := s.receiptContext(ids[0])
		if !ok {
			continue
		}
		err = client.MarkRead(ctx, ids, time.Now(), jid, author)
		cancel()
		if err != nil {
			log.Printf("read receipt deferred: %v", err)
			continue
		}
		for _, id := range ids {
			if _, err := s.db.Exec("DELETE FROM pending_reads WHERE message_id=?", id); err != nil {
				log.Printf("ack read receipt: %v", err)
			}
		}
	}
}
