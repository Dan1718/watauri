package main

import (
	"database/sql"
	"errors"
	"testing"
)

func TestReadThroughQueuesSkippedRowsAndRespectsPrivacy(t *testing.T) {
	newTestStore(t)
	if err := store.setReceiptSettings(true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c", "a", "b"} {
		if err := store.InsertMessage(Message{ID: id, ChatJID: "c1", SenderID: "alice", Timestamp: "2026-01-01T00:00:00Z"}, true); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.readThrough("c1", []string{"b"}, false, true); err != nil || n != 1 {
		t.Fatalf("remaining=%d err=%v", n, err)
	}
	chat, sender, batch, err := store.claimReads()
	if err != nil || chat != "c1" || sender != "alice" || len(batch) != 2 {
		t.Fatalf("claim %s %s %v %v", chat, sender, batch, err)
	}
	if _, _, _, err = store.claimReads(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("premature retry: %v", err)
	}
	if _, err = store.db.Exec("UPDATE pending_reads SET retry_at=0"); err != nil {
		t.Fatal(err)
	}
	if _, _, batch, err = store.claimReads(); err != nil || len(batch) != 2 {
		t.Fatalf("retry %v %v", batch, err)
	}
	ctx, cancel, ok := store.receiptContext(batch[0])
	if !ok {
		t.Fatal("expected active receipt claim")
	}
	defer cancel()
	if err = store.setReceiptSettings(false); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("opt-out did not cancel dispatch")
	}
	if _, _, ok := store.receiptContext(batch[0]); ok {
		t.Fatal("discarded receipt can still be dispatched")
	}
	if n, err := store.readThrough("c1", nil, true, true); err != nil || n != 0 {
		t.Fatalf("remaining=%d err=%v", n, err)
	}
	if err = store.setReceiptSettings(true); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = store.db.QueryRow("SELECT COUNT(*) FROM pending_reads").Scan(&count); err != nil || count != 0 {
		t.Fatalf("pending=%d err=%v", count, err)
	}
}

func TestPartialHistoryAndReminderShareNoCounter(t *testing.T) {
	newTestStore(t)
	if err := store.UpsertHistoryChat(Chat{ID: "c1", UnreadCount: 100, UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}
	history := []Message{
		{ID: "a", ChatJID: "c1", Timestamp: "2026-01-01T00:00:01Z", Status: "received"},
		{ID: "b", ChatJID: "c1", Timestamp: "2026-01-01T00:00:02Z", Status: "received"},
	}
	if _, err := store.InsertHistoryMessages(history, nil); err != nil {
		t.Fatal(err)
	}
	assertUnreadCount(t, "c1", 2)
	if _, err := store.MarkChatRead("c1", []string{"b"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUnreadReminder(t.Context(), "c1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertHistoryMessages([]Message{{ID: "old", ChatJID: "c1", Timestamp: "2025-01-01T00:00:00Z"}}, nil); err != nil {
		t.Fatal(err)
	}
	chats, err := store.GetChats()
	if err != nil || len(chats) != 1 || !chats[0].UnreadReminder || chats[0].UnreadCount != 0 {
		t.Fatalf("chats=%v err=%v", chats, err)
	}
	rows, err := store.GetUnreadInboundMessages("c1", nil)
	if err != nil || len(rows) != 0 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
}

func TestHistoryWithoutSnapshotIsReadAndLiveMessagesStayUnread(t *testing.T) {
	newTestStore(t)
	if err := store.InsertMessage(Message{ID: "live", ChatJID: "c1", Timestamp: "2026-01-02T00:00:00Z"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertHistoryMessages([]Message{{ID: "history", ChatJID: "c1", Timestamp: "2026-01-01T00:00:00Z"}}, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := store.GetUnreadInboundMessages("c1", nil)
	if err != nil || ids(rows) != "live" {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
}
