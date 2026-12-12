package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
)

func TestOutgoingDispatchAndAckBypassStoreLock(t *testing.T) {
	newTestStore(t)
	wa := &WAManager{store: store}
	message := Message{
		ID: "outgoing", ChatJID: "123@s.whatsapp.net", SenderID: "456@s.whatsapp.net",
		Text: "hello", Timestamp: "2026-07-19T12:00:00Z", Status: "sent", IsFromMe: true,
	}
	store.mu.Lock()
	locked := true
	defer func() {
		if locked {
			store.mu.Unlock()
		}
	}()
	// Queue an ordinary writer while an existing writer still holds the lock.
	observed := make(chan string, 1)
	go func() {
		wa.store.mu.Lock()
		defer wa.store.mu.Unlock()
		var status string
		_ = wa.store.db.QueryRow("SELECT status FROM messages WHERE id = ?", message.ID).Scan(&status)
		observed <- status
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		message Message
		err     error
	}
	ack := make(chan result, 1)
	go func() {
		response, err := wa.dispatchOutgoing(ctx, message, func() (whatsmeow.SendResponse, error) {
			wa.outgoing.captureReceipts([]string{message.ID}, "read")
			wa.outgoing.captureReceipts([]string{message.ID}, "delivered")
			return whatsmeow.SendResponse{}, nil
		})
		ack <- result{response, err}
	}()
	select {
	case got := <-ack:
		if got.err != nil || got.message.ID != message.ID || got.message.Status != "sent" {
			t.Fatalf("send response = %+v, error = %v", got.message, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("acknowledged send waited for the store lock")
	}
	cancel()
	store.mu.Unlock()
	locked = false
	select {
	case status := <-observed:
		if status != "read" {
			t.Fatalf("ordinary writer observed status %q, want committed read receipt", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ordinary writer did not resume")
	}
}

func TestFailedOutgoingSendIsDiscarded(t *testing.T) {
	newTestStore(t)
	wa := &WAManager{store: store}
	sendErr := errors.New("send failed")
	_, err := wa.dispatchOutgoing(context.Background(), Message{ID: "failed"}, func() (whatsmeow.SendResponse, error) {
		return whatsmeow.SendResponse{}, sendErr
	})
	if !errors.Is(err, sendErr) {
		t.Fatalf("send error = %v, want %v", err, sendErr)
	}
	if len(wa.outgoing.tracked) != 0 || len(wa.outgoing.ready) != 0 || wa.outgoing.running {
		t.Fatal("failed send left persistence work in the queue")
	}
}

func TestOutgoingWriteRetriesAfterSQLiteFailure(t *testing.T) {
	newTestStore(t)
	wa := &WAManager{store: store}
	if _, err := wa.store.db.Exec(`CREATE TRIGGER reject_outgoing BEFORE INSERT ON messages
		BEGIN SELECT RAISE(ABORT, 'write unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	message := Message{
		ID: "retry", ChatJID: "123@s.whatsapp.net", SenderID: "456@s.whatsapp.net",
		Text: "hello", Timestamp: "2026-07-19T12:00:00Z", Status: "sent", IsFromMe: true,
	}
	sends := 0
	_, err := wa.dispatchOutgoing(context.Background(), message, func() (whatsmeow.SendResponse, error) {
		sends++
		return whatsmeow.SendResponse{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	waitForOutgoing(t, func() bool {
		wa.outgoing.mu.Lock()
		defer wa.outgoing.mu.Unlock()
		return !wa.outgoing.running && wa.outgoing.tracked[message.ID] != nil
	})
	if _, err := wa.store.db.Exec("DROP TRIGGER reject_outgoing"); err != nil {
		t.Fatal(err)
	}
	waitForOutgoing(t, func() bool {
		wa.outgoing.mu.Lock()
		defer wa.outgoing.mu.Unlock()
		return wa.outgoing.tracked[message.ID] == nil
	})
	var status string
	if err := wa.store.db.QueryRow("SELECT status FROM messages WHERE id = ?", message.ID).Scan(&status); err != nil || status != "sent" {
		t.Fatalf("retried write status = %q, error = %v", status, err)
	}
	if sends != 1 {
		t.Fatalf("WhatsApp calls = %d, want 1", sends)
	}
}

func waitForOutgoing(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("timed out waiting for outgoing persistence")
		}
	}
}
