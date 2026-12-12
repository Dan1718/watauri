package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func newTestStore(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}

	oldStore := store
	store = &UserDataStore{db: db}
	t.Cleanup(func() { store = oldStore })
	if err := store.migrate(); err != nil {
		t.Fatal(err)
	}
}

func insertTestMessages(t *testing.T, messages ...Message) {
	t.Helper()
	for _, message := range messages {
		message.ChatJID = "c1"
		message.SenderID = "sender"
		if err := store.InsertMessage(message, true); err != nil {
			t.Fatal(err)
		}
	}
}

func getMessagePage(t *testing.T, target string) (int, MessagePage) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	handleMessages(rec, req)
	var page MessagePage
	if rec.Code == http.StatusOK {
		if err := json.NewDecoder(rec.Body).Decode(&page); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, page
}

func TestHandleMessagesPaginatesAtPageBoundaries(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t,
		Message{ID: "m1", Timestamp: "2026-07-21T10:01:00Z"},
		Message{ID: "m2", Timestamp: "2026-07-21T10:02:00Z"},
		Message{ID: "m3", Timestamp: "2026-07-21T10:03:00Z"},
		Message{ID: "m4", Timestamp: "2026-07-21T10:04:00Z"},
		Message{ID: "m5", Timestamp: "2026-07-21T10:05:00Z"},
	)

	status, first := getMessagePage(t, "/api/chats/c1?limit=2")
	if status != http.StatusOK || !first.HasMore || first.NextCursor == nil || ids(first.Messages) != "m4,m5" {
		t.Fatalf("first page = status %d, ids %q, hasMore %v, cursor %v", status, ids(first.Messages), first.HasMore, first.NextCursor)
	}
	_, second := getMessagePage(t, "/api/chats/c1?limit=2&before="+url.QueryEscape(*first.NextCursor))
	if !second.HasMore || second.NextCursor == nil || ids(second.Messages) != "m2,m3" {
		t.Fatalf("second page = ids %q, hasMore %v, cursor %v", ids(second.Messages), second.HasMore, second.NextCursor)
	}
	_, last := getMessagePage(t, "/api/chats/c1?limit=2&before="+url.QueryEscape(*second.NextCursor))
	if last.HasMore || last.NextCursor != nil || ids(last.Messages) != "m1" {
		t.Fatalf("last page = ids %q, hasMore %v, cursor %v", ids(last.Messages), last.HasMore, last.NextCursor)
	}
}

func TestMessageMentionsPersistAndReturnInOrder(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t,
		Message{ID: "with-mentions", Timestamp: "2026-07-21T10:01:00Z", MentionedJIDs: []string{"first@lid", "second@s.whatsapp.net"}},
		Message{ID: "without-mentions", Timestamp: "2026-07-21T10:02:00Z"},
	)

	status, page := getMessagePage(t, "/api/chats/c1?limit=10")
	if status != http.StatusOK || len(page.Messages) != 2 {
		t.Fatalf("message page status=%d messages=%#v", status, page.Messages)
	}
	if got := page.Messages[0].MentionedJIDs; len(got) != 2 || got[0] != "first@lid" || got[1] != "second@s.whatsapp.net" {
		t.Fatalf("persisted mentions = %#v", got)
	}
	if got := page.Messages[1].MentionedJIDs; got == nil || len(got) != 0 {
		t.Fatalf("empty mentions = %#v, want []", got)
	}
}

func TestOldestUnreadAnchorUsesSnapshotMembership(t *testing.T) {
	newTestStore(t)
	messages := []Message{
		{ID: "m1", ChatJID: "c1", SenderID: "alice", Text: "old inbound", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
		{ID: "m2", ChatJID: "c1", SenderID: "me", Text: "outgoing", Timestamp: "2026-07-21T10:02:00Z", Status: "sent", IsFromMe: true},
		{ID: "m3", ChatJID: "c1", SenderID: "alice", Text: "read inbound", Timestamp: "2026-07-21T10:03:00Z", Status: "read"},
		{ID: "m4", ChatJID: "c1", SenderID: "me", Text: "outgoing", Timestamp: "2026-07-21T10:04:00Z", Status: "sent", IsFromMe: true},
		{ID: "m5", ChatJID: "c1", SenderID: "alice", Text: "unread inbound", Timestamp: "2026-07-21T10:05:00Z", Status: "received"},
		{ID: "m6", ChatJID: "c1", SenderID: "alice", Text: "read inbound", Timestamp: "2026-07-21T10:06:00Z", Status: "read"},
	}
	for _, message := range messages {
		if err := store.InsertMessage(message, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertChat(Chat{ID: "c1", UnreadCount: 2, UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}

	status, page := getMessagePage(t, "/api/chats/c1?limit=4&anchor=oldestUnread")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	if ids(page.Messages) != "m3,m4,m5,m6" {
		t.Fatalf("anchored page ids = %q, want m3,m4,m5,m6", ids(page.Messages))
	}
	if !page.HasOlder || page.HasNewer {
		t.Fatalf("hasOlder = %v, hasNewer = %v; want true, false", page.HasOlder, page.HasNewer)
	}
	if page.Messages[2].ID != "m5" {
		t.Fatalf("anchor message = %q, want the 2nd newest inbound message m5", page.Messages[2].ID)
	}
	inboundAtOrAfterAnchor := 0
	for _, message := range page.Messages[2:] {
		if !message.IsFromMe {
			inboundAtOrAfterAnchor++
		}
	}
	if inboundAtOrAfterAnchor != 2 {
		t.Fatalf("inbound messages from anchor through latest = %d, want 2", inboundAtOrAfterAnchor)
	}
}

func TestGroupUnreadMembershipSurvivesOutOfOrderReads(t *testing.T) {
	newTestStore(t)
	const chatID = "123@g.us"
	if err := store.UpsertHistoryChat(Chat{ID: chatID, UnreadCount: 3, UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}
	history := []Message{
		{ID: "boundary", ChatJID: chatID, Timestamp: "2026-07-21T10:02:00Z", Status: "received"},
		{ID: "outgoing", ChatJID: chatID, Timestamp: "2026-07-21T10:03:00Z", Status: "sent", IsFromMe: true},
		{ID: "latest", ChatJID: chatID, Timestamp: "2026-07-21T10:04:00Z", Status: "received"},
	}
	if _, err := store.InsertHistoryMessages(history, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate a history row that wasn't in the unread snapshot.
	if err := store.InsertMessage(Message{ID: "old", ChatJID: chatID, Timestamp: "2026-07-21T10:01:00Z", Status: "received"}, false); err != nil {
		t.Fatal(err)
	}
	_, first := getMessagePage(t, "/api/chats/"+chatID+"?limit=2&anchor=oldestUnread")
	if first.AnchorMessageID != "boundary" || !first.HasNewer || first.NewerCursor == nil {
		t.Fatalf("unexpected first window: %#v", first)
	}
	if count, err := store.MarkChatRead(chatID, []string{"old", "latest"}); err != nil || count != 2 {
		t.Fatalf("viewport count = %d, err = %v; want 2", count, err)
	}
	_, page := getMessagePage(t, "/api/chats/"+chatID+"?limit=2&anchor=oldestUnread")
	if page.AnchorMessageID != "boundary" {
		t.Fatalf("anchor = %q after newer read; want boundary", page.AnchorMessageID)
	}
	if count, err := store.markChatRead(chatID, []string{"boundary", "boundary", "old"}, false, true); err != nil || count != 1 {
		t.Fatalf("linked-device count = %d, err = %v; want 1", count, err)
	}
	if count, err := store.markChatRead(chatID, nil, true, false); err != nil || count != 0 {
		t.Fatalf("whole-chat count = %d, err = %v; want 0", count, err)
	}
}

func TestUnreadMigrationKeepsRecordedReadsAndMissingHistory(t *testing.T) {
	newTestStore(t)
	for _, message := range []Message{
		{ID: "old", ChatJID: "a", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
		{ID: "boundary", ChatJID: "a", Timestamp: "2026-07-21T10:02:00Z", Status: "received"},
		{ID: "read", ChatJID: "a", Timestamp: "2026-07-21T10:03:00Z", Status: "read"},
		{ID: "only", ChatJID: "b", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
	} {
		if err := store.InsertMessage(message, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.Exec(`UPDATE messages SET unread = NULL; UPDATE chats SET unread_count = 2`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.migrate(); err != nil {
			t.Fatal(err)
		}
		for chat, want := range map[string]int{"a": 1, "b": 2} {
			count, err := store.MarkChatRead(chat, nil)
			if err != nil || count != want {
				t.Fatalf("%s unread count = %d, err = %v; want %d", chat, count, err, want)
			}
			rows, err := store.GetUnreadInboundMessages(chat, nil)
			if err != nil || len(rows) != 1 || (chat == "a" && rows[0].ID != "boundary") {
				t.Fatalf("%s unread rows = %#v, err = %v", chat, rows, err)
			}
		}
	}
}

func TestOldestUnreadAnchorUsesLatestPageWhenUnreadCountIsZero(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t,
		Message{ID: "m1", Timestamp: "2026-07-21T10:01:00Z"},
		Message{ID: "m2", Timestamp: "2026-07-21T10:02:00Z"},
		Message{ID: "m3", Timestamp: "2026-07-21T10:03:00Z"},
	)
	if err := store.UpsertChat(Chat{ID: "c1", UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}

	status, page := getMessagePage(t, "/api/chats/c1?limit=2&anchor=oldestUnread")
	if status != http.StatusOK || ids(page.Messages) != "m2,m3" || !page.HasMore || !page.HasOlder || page.HasNewer {
		t.Fatalf("status = %d, ids = %q, hasMore = %v, hasOlder = %v, hasNewer = %v", status, ids(page.Messages), page.HasMore, page.HasOlder, page.HasNewer)
	}
}

func TestOldestUnreadAnchorFallsBackToLatestWhenNoStoredUnread(t *testing.T) {
	newTestStore(t)
	for _, message := range []Message{
		{ID: "m1", ChatJID: "c1", SenderID: "alice", Timestamp: "2026-07-21T10:01:00Z", Status: "read"},
		{ID: "m2", ChatJID: "c1", SenderID: "me", Timestamp: "2026-07-21T10:02:00Z", Status: "sent", IsFromMe: true},
		{ID: "m3", ChatJID: "c1", SenderID: "alice", Timestamp: "2026-07-21T10:03:00Z", Status: "read"},
	} {
		if err := store.InsertMessage(message, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertChat(Chat{ID: "c1", UnreadCount: 5, UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}

	status, page := getMessagePage(t, "/api/chats/c1?limit=2&anchor=oldestUnread")
	if status != http.StatusOK || ids(page.Messages) != "m2,m3" || page.AnchorMessageID != "" || page.HasNewer {
		t.Fatalf("status = %d, page = %#v; want latest page without an unread anchor", status, page)
	}
}

func TestHandleMessagesOrdersEqualTimestampsByIDAndFetchesDeltas(t *testing.T) {
	newTestStore(t)
	ts := "2026-07-21T10:00:00Z"
	insertTestMessages(t,
		Message{ID: "a", Timestamp: ts},
		Message{ID: "b", Timestamp: ts},
		Message{ID: "c", Timestamp: ts},
	)

	_, first := getMessagePage(t, "/api/chats/c1?limit=2")
	if ids(first.Messages) != "b,c" || first.NextCursor == nil {
		t.Fatalf("first page ids = %q, cursor = %v", ids(first.Messages), first.NextCursor)
	}
	_, older := getMessagePage(t, "/api/chats/c1?before="+url.QueryEscape(*first.NextCursor))
	if ids(older.Messages) != "a" {
		t.Fatalf("older page ids = %q", ids(older.Messages))
	}
	if first.LatestCursor == nil {
		t.Fatal("first page has no latest cursor")
	}
	insertTestMessages(t, Message{ID: "d", Timestamp: ts}, Message{ID: "e", Timestamp: ts})
	_, delta := getMessagePage(t, "/api/chats/c1?limit=1&after="+url.QueryEscape(*first.LatestCursor))
	if ids(delta.Messages) != "d" || !delta.HasMore || delta.NextCursor == nil {
		t.Fatalf("delta = ids %q, hasMore %v, cursor %v", ids(delta.Messages), delta.HasMore, delta.NextCursor)
	}
}

func TestHandleMessagesRejectsInvalidPagination(t *testing.T) {
	newTestStore(t)
	valid := encodeMessageCursor(messageCursor{Version: 1, Mode: "before", TimestampEpoch: 1, ID: "m1"})
	missingEpoch := encodeMessageCursor(messageCursor{Version: 1, Mode: "before", ID: "m1"})
	after := encodeMessageCursor(messageCursor{Version: 1, Mode: "after", Revision: 1})
	tests := []string{
		"/api/chats/c1?limit=",
		"/api/chats/c1?limit=0",
		"/api/chats/c1?limit=201",
		"/api/chats/c1?limit=nope",
		"/api/chats/c1?limit=1&limit=2",
		"/api/chats/c1?anchor=",
		"/api/chats/c1?anchor=nope",
		"/api/chats/c1?anchor=oldestUnread&anchor=oldestUnread",
		"/api/chats/c1?before=not-base64!",
		"/api/chats/c1?after=",
		"/api/chats/c1?before=" + valid + "&after=" + valid,
		"/api/chats/c1?anchor=oldestUnread&before=" + valid,
		"/api/chats/c1?anchor=oldestUnread&after=" + after,
		"/api/chats/c1?before=" + missingEpoch,
		"/api/chats/c1?after=" + valid,
		"/api/chats/c1?before=" + after,
	}
	for _, target := range tests {
		t.Run(target, func(t *testing.T) {
			status, _ := getMessagePage(t, target)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", status, http.StatusBadRequest)
			}
		})
	}
}

func ids(messages []Message) string {
	result := ""
	for i, message := range messages {
		if i > 0 {
			result += ","
		}
		result += message.ID
	}
	return result
}

func TestHandleMessagesAcceptsChatIDPath(t *testing.T) {
	newTestStore(t)

	req := httptest.NewRequest(http.MethodGet, "/api/chats/c1", nil)
	rec := httptest.NewRecorder()

	handleMessages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestHandleMessagesReturnsReceiptChanges(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "m1", Timestamp: "2026-07-21T10:00:00Z", Status: "sent", IsFromMe: true})
	_, initial := getMessagePage(t, "/api/chats/c1")
	if err := store.UpdateMessageStatus([]string{"m1"}, "read"); err != nil {
		t.Fatal(err)
	}
	_, delta := getMessagePage(t, "/api/chats/c1?after="+url.QueryEscape(*initial.LatestCursor))
	if len(delta.Messages) != 1 || delta.Messages[0].ID != "m1" || delta.Messages[0].Status != "read" {
		t.Fatalf("receipt delta = %#v", delta.Messages)
	}
}

func TestHandleMessagesReturnsBackfilledChanges(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "new", Timestamp: "2026-07-21T10:00:00Z"})
	_, initial := getMessagePage(t, "/api/chats/c1")
	insertTestMessages(t, Message{ID: "old", Timestamp: "2020-01-01T00:00:00Z"})
	_, delta := getMessagePage(t, "/api/chats/c1?after="+url.QueryEscape(*initial.LatestCursor))
	if ids(delta.Messages) != "old" {
		t.Fatalf("backfill delta ids = %q", ids(delta.Messages))
	}
}

func TestHandleMessagesOrdersEqualInstantsWithMixedOffsets(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t,
		Message{ID: "a", Timestamp: "2026-07-21T12:00:00+02:00"},
		Message{ID: "b", Timestamp: "2026-07-21T10:00:00Z"},
		Message{ID: "c", Timestamp: "2026-07-21T10:01:00Z"},
	)
	_, first := getMessagePage(t, "/api/chats/c1?limit=2")
	if ids(first.Messages) != "b,c" || first.NextCursor == nil {
		t.Fatalf("first page ids = %q", ids(first.Messages))
	}
	_, older := getMessagePage(t, "/api/chats/c1?before="+url.QueryEscape(*first.NextCursor))
	if ids(older.Messages) != "a" {
		t.Fatalf("older page ids = %q", ids(older.Messages))
	}
}

func TestChatRoutesAreExactAndMethodSpecific(t *testing.T) {
	newTestStore(t)
	tests := []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/api/chats/c1", http.StatusOK},
		{http.MethodPost, "/api/chats/c1", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/chats/c1/send", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/chats/c1/messages", http.StatusNotFound},
		{http.MethodPost, "/api/chats/c1/send/extra", http.StatusNotFound},
	}
	for _, test := range tests {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handleMessages(rec, httptest.NewRequest(test.method, test.path, nil))
			if rec.Code != test.want {
				t.Fatalf("status = %d, want %d", rec.Code, test.want)
			}
		})
	}
}

func TestSendMessageValidatesBeforeNetworkCall(t *testing.T) {
	oldWA := wa
	wa = nil
	t.Cleanup(func() { wa = oldWA })
	tests := []string{
		`{}`,
		`{"text":"   "}`,
		`{"text":`,
		`{"text":"ok","extra":true}`,
		`{"text":"` + strings.Repeat("x", maxMessageTextBytes+1) + `"}`,
	}
	for _, body := range tests {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/chats/c1/send", strings.NewReader(body))
		handleMessages(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body length %d: status = %d, want %d", len(body), rec.Code, http.StatusBadRequest)
		}
	}
}

func TestSendMessageReturnsInformativeJSONErrors(t *testing.T) {
	oldWA := wa
	t.Cleanup(func() { wa = oldWA })
	tests := []struct {
		name   string
		chatID string
		setup  func()
		status int
		error  string
	}{
		{"unavailable", "123@s.whatsapp.net", func() { wa = nil }, http.StatusServiceUnavailable, "WhatsApp is unavailable"},
		{"invalid chat ID", "invalid chat id", func() { wa = &WAManager{} }, http.StatusBadRequest, "invalid chat ID"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.setup()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/chats/c1/send", strings.NewReader(`{"text":"hello"}`))
			handleSendMessage(rec, req, test.chatID)
			if rec.Code != test.status || rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("status = %d, content-type = %q", rec.Code, rec.Header().Get("Content-Type"))
			}
			var body map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil || body["error"] != test.error {
				t.Fatalf("body = %#v, err = %v", body, err)
			}
		})
	}
}

func TestMigrateBackfillsExistingMessageMetadata(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE chats (jid TEXT PRIMARY KEY, last_message_timestamp TEXT)`,
		`CREATE TABLE messages (id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, sender_jid TEXT NOT NULL, text TEXT, timestamp TEXT, status TEXT, media_type TEXT, is_from_me INTEGER)`,
		`INSERT INTO chats (jid, last_message_timestamp) VALUES ('c1', '2026-07-21T12:00:00+02:00')`,
		`INSERT INTO messages (id, chat_jid, sender_jid, text, timestamp, status, is_from_me) VALUES ('m1', 'c1', 'sender', 'hello', '2026-07-21T12:00:00+02:00', 'sent', 0)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	s := &UserDataStore{db: db}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	messages, _, revision, err := s.GetMessages("c1", 10, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ids(messages) != "m1" || revision == 0 {
		t.Fatalf("messages = %q, revision = %d", ids(messages), revision)
	}
	var epoch int64
	if err := db.QueryRow(`SELECT timestamp_epoch FROM messages WHERE id = 'm1'`).Scan(&epoch); err != nil || epoch == 0 {
		t.Fatalf("epoch = %d, err = %v", epoch, err)
	}
}

func TestMigrateAddsChatAndGroupMetadataWithoutLosingExistingData(t *testing.T) {
	dbPath := filepath.ToSlash(filepath.Join(t.TempDir(), "userdata.db"))
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_journal_mode=WAL&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE chats (
			jid TEXT PRIMARY KEY,
			name TEXT,
			avatar TEXT,
			last_message_timestamp TEXT,
			unread_count INTEGER DEFAULT 0,
			is_group INTEGER DEFAULT 0,
			is_archived INTEGER DEFAULT 0,
			is_starred INTEGER DEFAULT 0,
			is_community INTEGER DEFAULT 0,
			updated_at TEXT
		)`,
		`INSERT INTO chats (jid, name, unread_count, is_archived, is_starred) VALUES ('group@g.us', 'Existing group', 4, 1, 1)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}

	s := &UserDataStore{db: db}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	assertTableHasColumns(t, db, "chats",
		"avatar_id", "avatar_picture_id", "avatar_status", "avatar_updated_at",
		"is_pinned", "is_muted", "mute_until",
	)
	assertTableHasColumns(t, db, "group_metadata",
		"chat_jid", "description", "owner_jid", "created_at", "is_locked", "is_announce",
		"is_ephemeral", "disappearing_timer", "is_join_approval_required", "parent_group_jid",
		"linked_parent_jid", "is_default_subgroup", "is_suspended", "is_deleted",
	)
	// Re-running the transactional migration must be safe and preserve data.
	if err := s.migrate(); err != nil {
		t.Fatalf("second migration run: %v", err)
	}

	var name string
	var unreadCount, archived, starred, pinned, muted int
	var avatarID, muteUntil sql.NullString
	if err := db.QueryRow(`SELECT name, unread_count, is_archived, is_starred, avatar_id, is_pinned, is_muted, mute_until FROM chats WHERE jid = 'group@g.us'`).Scan(
		&name, &unreadCount, &archived, &starred, &avatarID, &pinned, &muted, &muteUntil,
	); err != nil {
		t.Fatal(err)
	}
	if name != "Existing group" || unreadCount != 4 || archived != 1 || starred != 1 {
		t.Fatalf("existing chat data changed: name=%q unread=%d archived=%d starred=%d", name, unreadCount, archived, starred)
	}
	if avatarID.Valid || muteUntil.Valid || pinned != 0 || muted != 0 {
		t.Fatalf("new chat metadata defaults unexpected: avatarID=%v pinned=%d muted=%d muteUntil=%v", avatarID, pinned, muted, muteUntil)
	}

	if _, err := db.Exec(`INSERT INTO group_metadata (chat_jid, description, owner_jid, disappearing_timer) VALUES (?, ?, ?, ?)`, "group@g.us", "Group description", "owner@s.whatsapp.net", 86400); err != nil {
		t.Fatal(err)
	}
	var metadataRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM group_metadata WHERE chat_jid = 'group@g.us'`).Scan(&metadataRows); err != nil || metadataRows != 1 {
		t.Fatalf("group metadata rows = %d, err = %v", metadataRows, err)
	}
	if _, err := db.Exec(`DELETE FROM chats WHERE jid = 'group@g.us'`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM group_metadata WHERE chat_jid = 'group@g.us'`).Scan(&metadataRows); err != nil || metadataRows != 0 {
		t.Fatalf("group metadata rows after deleting chat = %d, err = %v; want 0", metadataRows, err)
	}
}

func assertTableHasColumns(t *testing.T, db *sql.DB, table string, expected ...string) {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range expected {
		if !columns[name] {
			t.Errorf("table %s is missing column %s", table, name)
		}
	}
}

func TestGetChatsReturnsCompleteLastMessage(t *testing.T) {
	newTestStore(t)
	messages := []Message{
		{
			ID: "incoming", ChatJID: "incoming-chat", SenderID: "alice@s.whatsapp.net",
			Text: "hello", Timestamp: "2026-07-21T10:00:00Z", Status: "received",
		},
		{
			ID: "outgoing", ChatJID: "outgoing-chat", SenderID: "me@s.whatsapp.net",
			Text: "voice note", Timestamp: "2026-07-21T10:01:00Z", Status: "sent",
			MediaType: "audio", IsFromMe: true,
		},
	}
	for _, message := range messages {
		if err := store.InsertMessage(message, true); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.UpdateMessageStatus([]string{"outgoing"}, "delivered"); err != nil {
		t.Fatal(err)
	}

	chats, err := store.GetChats()
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]Chat, len(chats))
	for _, chat := range chats {
		byID[chat.ID] = chat
	}

	incoming := byID["incoming-chat"].LastMessage
	if incoming == nil {
		t.Fatal("incoming chat has no last message")
	}
	if incoming.ID != "incoming" || incoming.ChatJID != "incoming-chat" || incoming.SenderID != "alice@s.whatsapp.net" || incoming.Text != "hello" || incoming.Status != "received" || incoming.IsFromMe {
		t.Errorf("incoming last message = %#v", incoming)
	}

	outgoing := byID["outgoing-chat"].LastMessage
	if outgoing == nil {
		t.Fatal("outgoing chat has no last message")
	}
	if outgoing.ID != "outgoing" || outgoing.ChatJID != "outgoing-chat" || outgoing.SenderID != "me@s.whatsapp.net" || outgoing.Text != "voice note" || outgoing.Status != "delivered" || outgoing.MediaType != "audio" || !outgoing.IsFromMe {
		t.Errorf("outgoing last message = %#v", outgoing)
	}
}

func TestGetChatsOmitsLastMessageWithoutStoredMessage(t *testing.T) {
	newTestStore(t)
	name := "Orphaned chat"
	if err := store.UpsertChat(Chat{
		ID:                   "orphan-chat",
		Name:                 &name,
		LastMessageID:        "missing-message",
		LastMessageText:      "stale text",
		LastMessageTimestamp: "2026-07-21T10:00:00Z",
		LastMessageSender:    "someone@s.whatsapp.net",
	}); err != nil {
		t.Fatal(err)
	}

	chats, err := store.GetChats()
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 1 {
		t.Fatalf("got %d chats, want 1", len(chats))
	}
	if chats[0].LastMessage != nil {
		t.Fatalf("lastMessage = %#v, want nil", chats[0].LastMessage)
	}
	payload, err := json.Marshal(chats[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), `"lastMessage"`) {
		t.Errorf("serialized chat contains lastMessage: %s", payload)
	}
}

func TestUpsertChatPreservesUnreadCountUnlessAuthoritative(t *testing.T) {
	newTestStore(t)
	if err := store.UpsertChat(Chat{ID: "c1", UnreadCount: 5, UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertChat(Chat{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	assertUnreadCount(t, "c1", 5)

	// An authoritative sync value of zero is meaningful and must overwrite the
	// existing count, unlike a metadata-only upsert with the default zero value.
	if err := store.UpsertChat(Chat{ID: "c1", UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}
	assertUnreadCount(t, "c1", 0)
}

func TestInsertMessageUnreadCountPolicy(t *testing.T) {
	newTestStore(t)
	if err := store.UpsertChat(Chat{ID: "c1", UnreadCount: 3, UnreadCountSet: true}); err != nil {
		t.Fatal(err)
	}
	message := Message{ID: "history-inbound", ChatJID: "c1", SenderID: "sender", Timestamp: "2026-07-21T10:00:00Z"}
	if err := store.InsertMessage(message, false); err != nil {
		t.Fatal(err)
	}
	assertUnreadCount(t, "c1", 3)

	outgoing := Message{ID: "outgoing", ChatJID: "c1", SenderID: "me", Timestamp: "2026-07-21T10:01:00Z", IsFromMe: true}
	if err := store.InsertMessage(outgoing, true); err != nil {
		t.Fatal(err)
	}
	assertUnreadCount(t, "c1", 3)

	liveInbound := Message{ID: "live-inbound", ChatJID: "c1", SenderID: "sender", Timestamp: "2026-07-21T10:02:00Z"}
	if err := store.InsertMessage(liveInbound, true); err != nil {
		t.Fatal(err)
	}
	assertUnreadCount(t, "c1", 4)

	// Replayed events are ignored by INSERT OR IGNORE and cannot increment twice.
	if err := store.InsertMessage(liveInbound, true); err != nil {
		t.Fatal(err)
	}
	assertUnreadCount(t, "c1", 4)
	var storedRows int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id = ?`, liveInbound.ID).Scan(&storedRows); err != nil {
		t.Fatal(err)
	}
	if storedRows != 1 {
		t.Fatalf("stored duplicate message rows = %d, want 1", storedRows)
	}
}

func assertUnreadCount(t *testing.T, chatID string, want int) {
	t.Helper()
	chats, err := store.GetChats()
	if err != nil {
		t.Fatal(err)
	}
	for _, chat := range chats {
		if chat.ID == chatID {
			if chat.UnreadCount != want {
				t.Fatalf("chat %s unread count = %d, want %d", chatID, chat.UnreadCount, want)
			}
			return
		}
	}
	t.Fatalf("chat %s not found", chatID)
}

func TestDesktopNotificationUsesExactMessageAndRespectsMute(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t,
		Message{ID: "incoming", Text: "the matching message", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
		Message{ID: "outgoing", Text: "my reply", Timestamp: "2026-07-21T10:02:00Z", Status: "sent", IsFromMe: true},
	)
	getNotification := func(id string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		handleMessages(rec, httptest.NewRequest(http.MethodGet, "/api/chats/c1/notification?messageId="+id, nil))
		if rec.Code != wantStatus {
			t.Fatalf("notification for %q returned %d, want %d. Body: %s", id, rec.Code, wantStatus, rec.Body)
		}
		return rec
	}
	setMute := func(muted string, wantMuted bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		handleMessages(rec, httptest.NewRequest(http.MethodPost, "/api/chats/c1/mute", strings.NewReader(`{"muted":`+muted+`}`)))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("mute returned %d. Body: %s", rec.Code, rec.Body)
		}
		chats, err := store.GetChats()
		if err != nil || len(chats) != 1 || chats[0].IsMuted != wantMuted {
			t.Fatalf("mute state in chat list = %#v, err = %v", chats, err)
		}
	}

	rec := getNotification("incoming", http.StatusOK)
	var notification messageNotification
	if err := json.NewDecoder(rec.Body).Decode(&notification); err != nil {
		t.Fatal(err)
	}
	if notification.Text != "the matching message" || notification.ChatName != "c1" || notification.UnreadCount != 1 {
		t.Fatalf("unexpected notification: %#v", notification)
	}
	getNotification("outgoing", http.StatusNoContent)
	getNotification("missing", http.StatusNoContent)
	setMute("true", true)
	getNotification("incoming", http.StatusNoContent)
	setMute("false", false)
	getNotification("incoming", http.StatusOK)
}

func TestDesktopNotificationUsesSavedNameFromLinkedContact(t *testing.T) {
	newTestStore(t)
	const lid = "111@lid"
	const phone = "123@s.whatsapp.net"
	if err := store.UpsertJIDMapping(lid, phone); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertContact(User{ID: lid, PushName: "WhatsApp profile"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertContact(User{ID: phone, Name: "Saved contact"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertMessage(Message{
		ID: "incoming", ChatJID: lid, SenderID: lid, Text: "Hello",
		Timestamp: "2026-07-21T10:01:00Z", Status: "received",
	}, true); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	handleMessages(rec, httptest.NewRequest(http.MethodGet, "/api/chats/"+lid+"/notification?messageId=incoming", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("notification returned %d, want 200. Body: %s", rec.Code, rec.Body)
	}
	var notification messageNotification
	if err := json.NewDecoder(rec.Body).Decode(&notification); err != nil {
		t.Fatal(err)
	}
	if notification.ChatName != "Saved contact" {
		t.Fatalf("notification chat name = %q, want Saved contact", notification.ChatName)
	}
}

func TestOfflineStartupServesVerifiedCacheAndPausesWrites(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "cached", Timestamp: "2025-01-01T00:00:00Z", Text: "cached text"})
	oldWA := wa
	t.Cleanup(func() { wa = oldWA })
	wa = &WAManager{store: store, status: "unauthenticated"}
	wa.bindCache("123@s.whatsapp.net", true)

	auth := httptest.NewRecorder()
	handleAuthStatus(auth, httptest.NewRequest(http.MethodGet, "/api/auth/status", nil))
	var state authState
	if err := json.Unmarshal(auth.Body.Bytes(), &state); err != nil || !state.Paired || state.Status != "reconnecting" {
		t.Fatalf("startup auth = %+v, err = %v", state, err)
	}

	for _, tc := range []struct {
		method, path string
		handler      http.HandlerFunc
		want         int
	}{
		{"GET", "/api/chats", handleChats, 200},
		{"GET", "/api/chats/c1", handleMessages, 200},
		{"POST", "/api/chats/c1/read", handleMessages, 503},
		{"POST", "/api/chats/c1/send", handleMessages, 503},
	} {
		result := httptest.NewRecorder()
		requirePaired(tc.handler)(result, httptest.NewRequest(tc.method, tc.path, nil))
		if result.Code != tc.want {
			t.Errorf("%s %s returned %d, want %d", tc.method, tc.path, result.Code, tc.want)
		}
		if tc.method == "GET" && !strings.Contains(result.Body.String(), "cached text") {
			t.Errorf("%s did not include the cached message: %s", tc.path, result.Body.String())
		}
	}

	wa = &WAManager{store: store, status: "connecting"}
	wa.bindCache("456@s.whatsapp.net", false)
	if state := wa.authSnapshot(); state.Paired || state.Status != "cache_unavailable" {
		t.Fatalf("mismatched auth = %+v", state)
	}
	result := httptest.NewRecorder()
	requirePaired(handleChats)(result, httptest.NewRequest(http.MethodGet, "/api/chats", nil))
	if result.Code != http.StatusUnauthorized || strings.Contains(result.Body.String(), "cached text") {
		t.Fatalf("mismatched cache response = %d %s", result.Code, result.Body.String())
	}
}

func TestUnpairedLegacyCacheRemainsUnverifiedOnRestart(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "cached", Timestamp: "2025-01-01T00:00:00Z"})
	if err := store.bindAccount("", false); err != nil {
		t.Fatal(err)
	}
	for _, storedSession := range []bool{false, true} {
		if err := store.bindAccount("123@s.whatsapp.net", storedSession); err == nil {
			t.Fatalf("unverified cache accepted with stored session=%t", storedSession)
		}
	}
}
