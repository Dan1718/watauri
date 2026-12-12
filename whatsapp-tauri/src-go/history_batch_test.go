package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestInsertHistoryMessagesPreservesDuplicatesRevisionsAndChatSummary(t *testing.T) {
	newTestStore(t)
	messages := []Message{
		{ID: "m1", ChatJID: "c1", SenderID: "sender", Text: "first", Timestamp: "2025-01-01T00:00:00Z", Status: "received", MentionedJIDs: []string{"a@s.whatsapp.net"}},
		{ID: "m2", ChatJID: "c1", SenderID: "sender", Text: "last", Timestamp: "2025-01-01T00:00:02Z", Status: "received"},
	}
	inserted, err := store.InsertHistoryMessages(messages, map[string]string{"sender": "Sender"})
	if err != nil || inserted != 2 {
		t.Fatalf("inserted = %d, err = %v; want 2 messages", inserted, err)
	}
	inserted, err = store.InsertHistoryMessages(messages, nil)
	if err != nil || inserted != 0 {
		t.Fatalf("duplicate insert count = %d, err = %v; want 0", inserted, err)
	}
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE chat_jid = 'c1'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("message count = %d, err = %v; want 2", count, err)
	}
	var revision1, revision2 int64
	if err := store.db.QueryRow(`SELECT revision FROM messages WHERE id='m1'`).Scan(&revision1); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT revision FROM messages WHERE id='m2'`).Scan(&revision2); err != nil {
		t.Fatal(err)
	}
	if revision1 == 0 || revision2 != revision1+1 {
		t.Fatalf("revisions = %d, %d; want consecutive nonzero revisions", revision1, revision2)
	}
	var lastID, mention string
	if err := store.db.QueryRow(`SELECT last_message_id FROM chats WHERE jid='c1'`).Scan(&lastID); err != nil || lastID != "m2" {
		t.Fatalf("last message = %q, err = %v; want m2", lastID, err)
	}
	if err := store.db.QueryRow(`SELECT mentioned_jids FROM messages WHERE id='m1'`).Scan(&mention); err != nil || mention != `["a@s.whatsapp.net"]` {
		t.Fatalf("mentions = %q, err = %v", mention, err)
	}
	var pushName string
	if err := store.db.QueryRow(`SELECT push_name FROM contacts WHERE jid='sender'`).Scan(&pushName); err != nil || pushName != "Sender" {
		t.Fatalf("push name = %q, err = %v; want Sender", pushName, err)
	}
}

func TestHistorySyncPreservesLocalReadState(t *testing.T) {
	newTestStore(t)
	snapshot := Chat{ID: "c1", UnreadCount: 1, UnreadCountSet: true}
	if err := store.UpsertHistoryChat(snapshot); err != nil {
		t.Fatal(err)
	}
	viewed := Message{ID: "viewed", ChatJID: "c1", Timestamp: "2025-01-01T00:00:02Z", Status: "received"}
	if _, err := store.InsertHistoryMessages([]Message{viewed}, nil); err != nil {
		t.Fatal(err)
	}
	if count, err := store.MarkChatRead("c1", []string{viewed.ID}); err != nil || count != 0 {
		t.Fatalf("mark read count = %d, err = %v; want 0", count, err)
	}
	reply := Message{ID: "reply", ChatJID: "c1", Timestamp: "2025-01-01T00:00:05Z", Status: "sent", IsFromMe: true}
	if err := store.InsertMessage(reply, false); err != nil {
		t.Fatal(err)
	}
	live := Message{ID: "live", ChatJID: "c1", Timestamp: "2025-01-01T00:00:04Z", Status: "received"}
	if err := store.InsertMessage(live, true); err != nil {
		t.Fatal(err)
	}

	snapshot.UnreadCount = 8
	if err := store.UpsertHistoryChat(snapshot); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRow(`SELECT unread_count FROM chats WHERE jid = 'c1'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unread count after snapshot = %d, err = %v; want 1", count, err)
	}
	history := []Message{
		{ID: "older", ChatJID: "c1", Timestamp: "2025-01-01T00:00:01Z", Status: "received"},
		{ID: "same-time", ChatJID: "c1", Timestamp: viewed.Timestamp, Status: "received"},
		{ID: "newer", ChatJID: "c1", Timestamp: "2025-01-01T00:00:03Z", Status: "received"},
	}
	if _, err := store.InsertHistoryMessages(history, nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"older": "read", "same-time": "received", "newer": "received", "live": "received"} {
		var status string
		if err := store.db.QueryRow(`SELECT status FROM messages WHERE id = ?`, id).Scan(&status); err != nil || status != want {
			t.Fatalf("%s status = %q, err = %v; want %q", id, status, err, want)
		}
	}
	if err := store.db.QueryRow(`SELECT unread_count FROM chats WHERE jid = 'c1'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unread count after import = %d, err = %v; want 1", count, err)
	}
}

func TestWriteHistoryParticipantsKeepsHistoryInsertOnlyAndDepartures(t *testing.T) {
	newTestStore(t)
	if err := store.UpsertChat(Chat{ID: "g@g.us", IsGroup: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.writeParticipant("g@g.us", "admin@s.whatsapp.net", 2, participantWrite{source: participantLive}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO participant_departures (chat_jid, user_jid, revision) VALUES ('g@g.us', 'left@s.whatsapp.net', 3)`); err != nil {
		t.Fatal(err)
	}
	participants := []historyParticipant{
		{jid: "admin@s.whatsapp.net", rank: 0},
		{jid: "new@s.whatsapp.net", rank: 1},
		{jid: "left@s.whatsapp.net", rank: 2},
	}
	if err := store.writeHistoryParticipants("g@g.us", participants); err != nil {
		t.Fatal(err)
	}
	var adminRank, newRank, leftCount int
	if err := store.db.QueryRow(`SELECT rank FROM chat_participants WHERE chat_jid='g@g.us' AND user_jid='admin@s.whatsapp.net'`).Scan(&adminRank); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT rank FROM chat_participants WHERE chat_jid='g@g.us' AND user_jid='new@s.whatsapp.net'`).Scan(&newRank); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM chat_participants WHERE chat_jid='g@g.us' AND user_jid='left@s.whatsapp.net'`).Scan(&leftCount); err != nil {
		t.Fatal(err)
	}
	if adminRank != 2 || newRank != 1 || leftCount != 0 {
		t.Fatalf("admin rank=%d, new rank=%d, departed rows=%d", adminRank, newRank, leftCount)
	}
}

func benchmarkStore(b *testing.B) *UserDataStore {
	b.Helper()
	return benchmarkStoreWithDSN(b, ":memory:")
}

func benchmarkStoreWithDSN(b *testing.B, dsn string) *UserDataStore {
	b.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		b.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	b.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		b.Fatal(err)
	}
	s := &UserDataStore{db: db}
	if err := s.migrate(); err != nil {
		b.Fatal(err)
	}
	return s
}

func benchmarkMessages(i int, count int) []Message {
	messages := make([]Message, count)
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for j := range messages {
		messages[j] = Message{
			ID: fmt.Sprintf("m-%d-%d", i, j), ChatJID: "c1", SenderID: "sender",
			Text: "benchmark history message", Timestamp: base.Add(time.Duration(j) * time.Second).Format(time.RFC3339Nano),
			Status: "received", MentionedJIDs: []string{},
		}
	}
	return messages
}

func BenchmarkHistoryMessagePersistence(b *testing.B) {
	benchmarkHistoryMessagePersistence(b, benchmarkStore)
}

func BenchmarkHistoryMessagePersistenceOnDisk(b *testing.B) {
	benchmarkHistoryMessagePersistence(b, func(b *testing.B) *UserDataStore {
		return benchmarkStoreWithDSN(b, "file:"+filepath.Join(b.TempDir(), "userdata.db")+"?_pragma=journal_mode(WAL)")
	})
}

func benchmarkHistoryMessagePersistence(b *testing.B, newStore func(*testing.B) *UserDataStore) {
	const batchSize = 100
	b.Run("per_message_transaction", func(b *testing.B) {
		s := newStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, message := range benchmarkMessages(i, batchSize) {
				if err := s.InsertMessage(message, false); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("conversation_batch", func(b *testing.B) {
		s := newStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.InsertHistoryMessages(benchmarkMessages(i, batchSize), nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func benchmarkChunkMessages(iteration, conversations, perConversation int) [][]Message {
	chunk := make([][]Message, conversations)
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for conversation := range chunk {
		chatJID := fmt.Sprintf("chat-%d@s.whatsapp.net", conversation)
		chunk[conversation] = make([]Message, perConversation)
		for i := range chunk[conversation] {
			chunk[conversation][i] = Message{
				ID:      fmt.Sprintf("chunk-%d-chat-%d-message-%d", iteration, conversation, i),
				ChatJID: chatJID, SenderID: "sender", Text: "history chunk benchmark",
				Timestamp: base.Add(time.Duration(iteration*conversations*perConversation+conversation*perConversation+i) * time.Second).Format(time.RFC3339Nano),
				Status:    "received", MentionedJIDs: []string{},
			}
		}
	}
	return chunk
}

// benchmarkInsertHistoryChunk is an isolated experiment for comparing one
// transaction across a full history chunk with the production per-conversation
// batches. Production continues to use InsertHistoryMessages.
func benchmarkInsertHistoryChunk(s *UserDataStore, chunk [][]Message) error {
	all := make([]Message, 0)
	for _, conversation := range chunk {
		all = append(all, conversation...)
	}
	if len(all) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	chatStmt, err := tx.Prepare(`INSERT INTO chats (jid, is_group, updated_at) VALUES (?, 0, ?) ON CONFLICT(jid) DO NOTHING`)
	if err != nil {
		return err
	}
	for _, conversation := range chunk {
		if len(conversation) == 0 {
			continue
		}
		if _, err := chatStmt.Exec(conversation[0].ChatJID, time.Now().Format(time.RFC3339)); err != nil {
			chatStmt.Close()
			return err
		}
	}
	if err := chatStmt.Close(); err != nil {
		return err
	}
	var lastRevision int64
	if err := tx.QueryRow(`UPDATE message_revision SET revision = revision + ? WHERE singleton = 1 RETURNING revision`, len(all)).Scan(&lastRevision); err != nil {
		return err
	}
	firstRevision := lastRevision - int64(len(all)) + 1
	insertStmt, err := tx.Prepare(`INSERT OR IGNORE INTO messages (id, chat_jid, sender_jid, text, timestamp, timestamp_epoch, status, media_type, is_from_me, mentioned_jids, revision) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	latestByChat := make(map[string]Message, len(chunk))
	latestEpochByChat := make(map[string]int64, len(chunk))
	index := 0
	for _, conversation := range chunk {
		for _, message := range conversation {
			epoch, err := timestampEpoch(message.Timestamp)
			if err != nil {
				insertStmt.Close()
				return err
			}
			mentions, err := json.Marshal(message.MentionedJIDs)
			if err != nil {
				insertStmt.Close()
				return err
			}
			result, err := insertStmt.Exec(message.ID, message.ChatJID, message.SenderID, message.Text, message.Timestamp, epoch,
				message.Status, message.MediaType, boolToInt(message.IsFromMe), string(mentions), firstRevision+int64(index))
			index++
			if err != nil {
				insertStmt.Close()
				return err
			}
			inserted, err := result.RowsAffected()
			if err != nil {
				insertStmt.Close()
				return err
			}
			if inserted > 0 && (latestByChat[message.ChatJID].ID == "" || epoch >= latestEpochByChat[message.ChatJID]) {
				latestByChat[message.ChatJID] = message
				latestEpochByChat[message.ChatJID] = epoch
			}
		}
	}
	if err := insertStmt.Close(); err != nil {
		return err
	}
	for chatJID, message := range latestByChat {
		epoch := latestEpochByChat[chatJID]
		if _, err := tx.Exec(`UPDATE chats SET
			last_message_id = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch <= ? THEN ? ELSE last_message_id END,
			last_message_text = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch <= ? THEN ? ELSE last_message_text END,
			last_message_timestamp = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch <= ? THEN ? ELSE last_message_timestamp END,
			last_message_sender = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch <= ? THEN ? ELSE last_message_sender END,
			last_message_timestamp_epoch = MAX(COALESCE(last_message_timestamp_epoch, ?), ?),
			updated_at = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch <= ? THEN ? ELSE updated_at END
			WHERE jid = ?`, epoch, message.ID, epoch, message.Text, epoch, message.Timestamp,
			epoch, message.SenderID, epoch, epoch, epoch, time.Now().Format(time.RFC3339), chatJID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func BenchmarkHistoryChunkTransactionScope(b *testing.B) {
	const conversations, perConversation = 10, 10
	b.Run("per_conversation", func(b *testing.B) {
		s := benchmarkStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, messages := range benchmarkChunkMessages(i, conversations, perConversation) {
				if _, err := s.InsertHistoryMessages(messages, nil); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("one_per_history_chunk_experimental", func(b *testing.B) {
		s := benchmarkStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := benchmarkInsertHistoryChunk(s, benchmarkChunkMessages(i, conversations, perConversation)); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("per_conversation_2000_messages", func(b *testing.B) {
		s := benchmarkStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, messages := range benchmarkChunkMessages(i, 100, 20) {
				if _, err := s.InsertHistoryMessages(messages, nil); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("one_per_chunk_2000_messages_experimental", func(b *testing.B) {
		s := benchmarkStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := benchmarkInsertHistoryChunk(s, benchmarkChunkMessages(i, 100, 20)); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkHistoryParticipantPersistence(b *testing.B) {
	const batchSize = 100
	participants := make([]historyParticipant, batchSize)
	for i := range participants {
		participants[i] = historyParticipant{jid: fmt.Sprintf("user-%d@s.whatsapp.net", i), rank: i % 3}
	}
	b.Run("per_participant_transaction", func(b *testing.B) {
		s := benchmarkStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			group := fmt.Sprintf("group-%d@g.us", i)
			b.StopTimer()
			if err := s.UpsertChat(Chat{ID: group, IsGroup: true}); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			for _, participant := range participants {
				if err := s.writeParticipant(group, participant.jid, participant.rank, participantWrite{source: participantHistory}); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("conversation_batch", func(b *testing.B) {
		s := benchmarkStore(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			group := fmt.Sprintf("group-%d@g.us", i)
			b.StopTimer()
			if err := s.UpsertChat(Chat{ID: group, IsGroup: true}); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			if err := s.writeHistoryParticipants(group, participants); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestHistoryBackfillDoesNotReplaceEqualTimestampLivePreview(t *testing.T) {
	newTestStore(t)
	const timestamp = "2025-01-01T00:00:00Z"
	insertTestMessages(t, Message{ID: "live", Timestamp: timestamp, Text: "live preview"})
	inserted, err := store.InsertHistoryMessages([]Message{{
		ID: "history", ChatJID: "c1", SenderID: "sender", Timestamp: timestamp, Text: "backfill",
	}}, nil)
	if err != nil || inserted != 1 {
		t.Fatalf("history inserted = %d, err = %v", inserted, err)
	}
	chats, err := store.GetChats()
	if err != nil || len(chats) != 1 || chats[0].LastMessage == nil || chats[0].LastMessage.ID != "live" {
		t.Fatalf("chats = %+v, err = %v; want live preview", chats, err)
	}
}
