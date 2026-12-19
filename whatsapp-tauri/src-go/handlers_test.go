package main

import (
	"bufio"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestHandleMessagesPaginatesAtPageBoundaries(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t,
		Message{ID: "m1", Timestamp: "2026-07-21T10:01:00Z"}, Message{ID: "m2", Timestamp: "2026-07-21T10:02:00Z"},
		Message{ID: "m3", Timestamp: "2026-07-21T10:03:00Z"}, Message{ID: "m4", Timestamp: "2026-07-21T10:04:00Z"},
		Message{ID: "m5", Timestamp: "2026-07-21T10:05:00Z"},
	)
	status, first := getMessagePage(t, "/api/chats/c1?limit=2")
	failf(t, status != http.StatusOK || !first.HasMore || first.NextCursor == nil || ids(first.Messages) != "m4,m5", "first page = %d %q %v %v", status, ids(first.Messages), first.HasMore, first.NextCursor)
	_, second := getMessagePage(t, "/api/chats/c1?limit=2&before="+url.QueryEscape(*first.NextCursor))
	failf(t, !second.HasMore || second.NextCursor == nil || ids(second.Messages) != "m2,m3", "second page = %q %v %v", ids(second.Messages), second.HasMore, second.NextCursor)
	_, last := getMessagePage(t, "/api/chats/c1?limit=2&before="+url.QueryEscape(*second.NextCursor))
	failf(t, last.HasMore || last.NextCursor != nil || ids(last.Messages) != "m1", "last page = %q %v %v", ids(last.Messages), last.HasMore, last.NextCursor)
}

func TestMessageMentionsPersistAndReturnInOrder(t *testing.T) {
	newTestStore(t)
	insertMsg(t, Message{
		ID: "with-mentions", ChatJID: "chat@g.us", SenderID: "sender", Timestamp: "2026-07-21T10:01:00Z", Status: "received",
		MentionedJIDs:    []string{"first@lid", "second@s.whatsapp.net"},
		GroupMentions:    []GroupMention{{GroupJID: "120363430025782169@g.us", GroupSubject: "Core Team"}},
		MentionsEveryone: true,
	}, true)
	insertMsg(t, Message{ID: "without-mentions", ChatJID: "chat@g.us", SenderID: "sender", Timestamp: "2026-07-21T10:02:00Z", Status: "received"}, true)
	status, page := getMessagePage(t, "/api/chats/chat@g.us?limit=10")
	failf(t, status != http.StatusOK || len(page.Messages) != 2 || !slices.Equal(page.Messages[0].MentionedJIDs, []string{"first@lid", "second@s.whatsapp.net"}) || len(page.Messages[0].GroupMentions) != 1 || page.Messages[0].GroupMentions[0] != (GroupMention{GroupJID: "120363430025782169@g.us", GroupSubject: "Core Team"}) || !page.Messages[0].MentionsEveryone || page.Messages[1].MentionedJIDs == nil || len(page.Messages[1].MentionedJIDs) != 0 || len(page.Messages[1].GroupMentions) != 0 || page.Messages[1].MentionsEveryone, "page=%d %#v", status, page.Messages)

	// Verify sidebar lastMessage preserves groupMentions and mentionsEveryone.
	insertMsg(t, Message{
		ID: "sidebar-msg", ChatJID: "chat@g.us", SenderID: "alice@s.whatsapp.net",
		Text: "@120363430025782169@g.us @all", Timestamp: "2026-07-21T10:03:00Z", Status: "received",
		GroupMentions: []GroupMention{{GroupJID: "120363430025782169@g.us", GroupSubject: "Core Team"}}, MentionsEveryone: true,
	}, true)
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].LastMessage == nil || len(chats[0].LastMessage.GroupMentions) != 1 || chats[0].LastMessage.GroupMentions[0].GroupSubject != "Core Team" || !chats[0].LastMessage.MentionsEveryone || chats[0].IsMember == nil || !*chats[0].IsMember, "chats=%#v", chats)
}

func TestChatMembershipReflectsDeparturesAndDeletedGroups(t *testing.T) {
	newTestStore(t)
	must(t, store.bindAccount("100@s.whatsapp.net", false))
	must(t, store.UpsertChat(Chat{ID: "active@g.us", IsGroup: true}))
	must(t, store.UpsertChat(Chat{ID: "left@g.us", IsGroup: true}))
	must(t, store.UpsertChat(Chat{ID: "deleted@g.us", IsGroup: true}))
	must(t, store.UpsertChat(Chat{ID: "direct@s.whatsapp.net"}))
	mustExec(t, store.db, `INSERT INTO participant_departures (chat_jid, user_jid, revision) VALUES ('left@g.us', '100@s.whatsapp.net', 1)`)
	must(t, store.UpsertGroupMetadata("deleted@g.us", GroupMetadataPatch{IsDeleted: new(true)}))

	byID := map[string]Chat{}
	for _, c := range getChats(t) {
		byID[c.ID] = c
	}
	failf(t, byID["active@g.us"].IsMember == nil || !*byID["active@g.us"].IsMember, "active group should be member: %#v", byID["active@g.us"])
	failf(t, byID["left@g.us"].IsMember == nil || *byID["left@g.us"].IsMember, "left group should not be member: %#v", byID["left@g.us"])
	failf(t, byID["deleted@g.us"].IsMember == nil || *byID["deleted@g.us"].IsMember, "deleted group should not be member: %#v", byID["deleted@g.us"])
	failIf(t, byID["direct@s.whatsapp.net"].IsMember != nil, "direct chat should omit isMember")

	// Link-only community subgroup stub lacks membership evidence until participants or messages arrive.
	manager := &WAManager{store: store}
	manager.handleGroupInfoEvent(&events.GroupInfo{
		JID:  parseTestJID(t, "community@g.us"),
		Link: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeSub, Group: types.GroupLinkTarget{JID: parseTestJID(t, "subgroup-stub@g.us")}},
	})
	byID = map[string]Chat{}
	for _, c := range getChats(t) {
		byID[c.ID] = c
	}
	failf(t, byID["subgroup-stub@g.us"].IsMember == nil || *byID["subgroup-stub@g.us"].IsMember, "link-only subgroup stub should not be member: %#v", byID["subgroup-stub@g.us"])
	must(t, store.writeParticipant("subgroup-stub@g.us", "100@s.whatsapp.net", 0, participantWrite{source: participantLive}))
	byID = map[string]Chat{}
	for _, c := range getChats(t) {
		byID[c.ID] = c
	}
	failf(t, byID["subgroup-stub@g.us"].IsMember == nil || !*byID["subgroup-stub@g.us"].IsMember, "joined subgroup should be member: %#v", byID["subgroup-stub@g.us"])
}

func TestNewerRecordedReadSupersedesSnapshot(t *testing.T) {
	newTestStore(t)
	for _, m := range []Message{
		{ID: "m1", ChatJID: "c1", SenderID: "alice", Text: "old inbound", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
		{ID: "m2", ChatJID: "c1", SenderID: "me", Text: "outgoing", Timestamp: "2026-07-21T10:02:00Z", Status: "sent", IsFromMe: true},
		{ID: "m3", ChatJID: "c1", SenderID: "alice", Text: "read inbound", Timestamp: "2026-07-21T10:03:00Z", Status: "read"},
		{ID: "m4", ChatJID: "c1", SenderID: "me", Text: "outgoing", Timestamp: "2026-07-21T10:04:00Z", Status: "sent", IsFromMe: true},
		{ID: "m5", ChatJID: "c1", SenderID: "alice", Text: "unread inbound", Timestamp: "2026-07-21T10:05:00Z", Status: "received"},
		{ID: "m6", ChatJID: "c1", SenderID: "alice", Text: "read inbound", Timestamp: "2026-07-21T10:06:00Z", Status: "read"},
	} {
		insertMsg(t, m, false)
	}
	must(t, store.UpsertChat(Chat{ID: "c1", UnreadCount: 2, UnreadCountSet: true}))
	status, page := getMessagePage(t, "/api/chats/c1?limit=4&anchor=oldestUnread")
	failf(t, status != http.StatusOK || ids(page.Messages) != "m3,m4,m5,m6" || !page.HasOlder || page.HasNewer || page.AnchorMessageID != "", "page=%d %#v", status, page)
	assertUnreadCount(t, "c1", 0)
}

func TestGroupBoundaryNeverMovesBackwards(t *testing.T) {
	newTestStore(t)
	const chatID = "123@g.us"
	must(t, store.UpsertChat(Chat{ID: chatID, UnreadCount: 2, UnreadCountSet: true}))
	insertHist(t, []Message{
		{ID: "boundary", ChatJID: chatID, Timestamp: "2026-07-21T10:02:00Z", Status: "received"},
		{ID: "outgoing", ChatJID: chatID, Timestamp: "2026-07-21T10:03:00Z", Status: "sent", IsFromMe: true},
		{ID: "latest", ChatJID: chatID, Timestamp: "2026-07-21T10:04:00Z", Status: "received"},
	}, nil)
	insertMsg(t, Message{ID: "old", ChatJID: chatID, Timestamp: "2026-07-21T10:01:00Z", Status: "received"}, false)
	_, first := getMessagePage(t, "/api/chats/"+chatID+"?limit=2&anchor=oldestUnread")
	failf(t, first.AnchorMessageID != "boundary" || !first.HasNewer || first.NewerCursor == nil, "unexpected first window: %#v", first)
	eq(t, mustVal(store.MarkChatRead(chatID, []string{"old", "latest"}))(t), 0)
	_, page := getMessagePage(t, "/api/chats/"+chatID+"?limit=2&anchor=oldestUnread")
	eq(t, page.AnchorMessageID, "")
	eq(t, mustVal(store.MarkChatRead(chatID, []string{"boundary", "boundary", "old"}))(t), 0)
	eq(t, mustVal(store.readThrough(chatID, nil, true, false))(t), 0)
}

func TestUnreadMigrationKeepsRecordedReadsAndCountsOnlyLocalHistory(t *testing.T) {
	newTestStore(t)
	for _, m := range []Message{
		{ID: "old", ChatJID: "a", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
		{ID: "boundary", ChatJID: "a", Timestamp: "2026-07-21T10:02:00Z", Status: "received"},
		{ID: "read", ChatJID: "a", Timestamp: "2026-07-21T10:03:00Z", Status: "read"},
		{ID: "only", ChatJID: "b", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
	} {
		insertMsg(t, m, false)
	}
	mustExec(t, store.db, `DROP VIEW message_state; DROP INDEX messages_unread_idx;
		ALTER TABLE messages ADD COLUMN unread INTEGER; ALTER TABLE chats ADD COLUMN unread_count INTEGER DEFAULT 2;
		UPDATE messages SET unread=1 WHERE chat_jid='a'; UPDATE chats SET last_read_timestamp=NULL,last_read_message_id=NULL`)
	for range 2 {
		must(t, store.migrate())
		for chat, want := range map[string]int{"a": 0, "b": 1} {
			n := mustVal(store.MarkChatRead(chat, nil))(t)
			failf(t, n != want || len(unreadIDs(t, chat)) != want, "%s count=%d unread=%v want=%d", chat, n, unreadIDs(t, chat), want)
		}
	}
}

func TestOldestUnreadAnchorUsesLatestPageWhenUnreadCountIsZero(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "m1", Timestamp: "2026-07-21T10:01:00Z"}, Message{ID: "m2", Timestamp: "2026-07-21T10:02:00Z"}, Message{ID: "m3", Timestamp: "2026-07-21T10:03:00Z"})
	mustVal(store.MarkChatRead("c1", []string{"m3"}))(t)
	status, page := getMessagePage(t, "/api/chats/c1?limit=2&anchor=oldestUnread")
	failf(t, status != http.StatusOK || ids(page.Messages) != "m2,m3" || !page.HasMore || !page.HasOlder || page.HasNewer, "status=%d page=%#v", status, page)
}

func TestOldestUnreadAnchorFallsBackToLatestWhenNoStoredUnread(t *testing.T) {
	newTestStore(t)
	for _, m := range []Message{
		{ID: "m1", ChatJID: "c1", SenderID: "alice", Timestamp: "2026-07-21T10:01:00Z", Status: "read"},
		{ID: "m2", ChatJID: "c1", SenderID: "me", Timestamp: "2026-07-21T10:02:00Z", Status: "sent", IsFromMe: true},
		{ID: "m3", ChatJID: "c1", SenderID: "alice", Timestamp: "2026-07-21T10:03:00Z", Status: "read"},
	} {
		insertMsg(t, m, false)
	}
	must(t, store.UpsertChat(Chat{ID: "c1", UnreadCount: 5, UnreadCountSet: true}))
	status, page := getMessagePage(t, "/api/chats/c1?limit=2&anchor=oldestUnread")
	failf(t, status != http.StatusOK || ids(page.Messages) != "m2,m3" || page.AnchorMessageID != "" || page.HasNewer, "status=%d page=%#v", status, page)
}

func TestHandleMessagesOrdersEqualTimestampsByIDAndFetchesDeltas(t *testing.T) {
	newTestStore(t)
	ts := "2026-07-21T10:00:00Z"
	insertTestMessages(t, Message{ID: "a", Timestamp: ts}, Message{ID: "b", Timestamp: ts}, Message{ID: "c", Timestamp: ts})
	_, first := getMessagePage(t, "/api/chats/c1?limit=2")
	failf(t, ids(first.Messages) != "b,c" || first.NextCursor == nil || first.LatestCursor == nil, "first=%#v", first)
	_, older := getMessagePage(t, "/api/chats/c1?before="+url.QueryEscape(*first.NextCursor))
	eq(t, ids(older.Messages), "a")
	insertTestMessages(t, Message{ID: "d", Timestamp: ts}, Message{ID: "e", Timestamp: ts})
	_, delta := getMessagePage(t, "/api/chats/c1?limit=1&after="+url.QueryEscape(*first.LatestCursor))
	failf(t, ids(delta.Messages) != "d" || !delta.HasMore || delta.NextCursor == nil, "delta=%#v", delta)
}

func TestHandleMessagesRejectsInvalidPagination(t *testing.T) {
	newTestStore(t)
	valid := encodeMessageCursor(messageCursor{Version: 1, Mode: "before", TimestampEpoch: 1, ID: "m1"})
	missingEpoch := encodeMessageCursor(messageCursor{Version: 1, Mode: "before", ID: "m1"})
	after := encodeMessageCursor(messageCursor{Version: 1, Mode: "after", Revision: 1})
	for _, target := range []string{
		"/api/chats/c1?limit=", "/api/chats/c1?limit=0", "/api/chats/c1?limit=201", "/api/chats/c1?limit=nope", "/api/chats/c1?limit=1&limit=2",
		"/api/chats/c1?anchor=", "/api/chats/c1?anchor=nope", "/api/chats/c1?anchor=oldestUnread&anchor=oldestUnread",
		"/api/chats/c1?before=not-base64!", "/api/chats/c1?after=", "/api/chats/c1?before=" + valid + "&after=" + valid,
		"/api/chats/c1?anchor=oldestUnread&before=" + valid, "/api/chats/c1?anchor=oldestUnread&after=" + after,
		"/api/chats/c1?before=" + missingEpoch, "/api/chats/c1?after=" + valid, "/api/chats/c1?before=" + after,
	} {
		t.Run(target, func(t *testing.T) {
			status, _ := getMessagePage(t, target)
			eq(t, status, http.StatusBadRequest)
		})
	}
}

func TestHandleMessagesAcceptsChatIDPath(t *testing.T) {
	newTestStore(t)
	eq(t, doReq(handleMessages, http.MethodGet, "/api/chats/c1", "").Code, http.StatusOK)
}

func TestHandleMessagesReturnsReceiptChanges(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "m1", Timestamp: "2026-07-21T10:00:00Z", Status: "sent", IsFromMe: true})
	_, initial := getMessagePage(t, "/api/chats/c1")
	must(t, store.UpdateMessageStatusContext(t.Context(), []string{"m1"}, "read"))
	_, delta := getMessagePage(t, "/api/chats/c1?after="+url.QueryEscape(*initial.LatestCursor))
	failf(t, len(delta.Messages) != 1 || delta.Messages[0].ID != "m1" || delta.Messages[0].Status != "read", "receipt delta = %#v", delta.Messages)
}

func TestHandleMessagesReturnsBackfilledChanges(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "new", Timestamp: "2026-07-21T10:00:00Z"})
	_, initial := getMessagePage(t, "/api/chats/c1")
	insertTestMessages(t, Message{ID: "old", Timestamp: "2020-01-01T00:00:00Z"})
	_, delta := getMessagePage(t, "/api/chats/c1?after="+url.QueryEscape(*initial.LatestCursor))
	eq(t, ids(delta.Messages), "old")
}

func TestHandleMessagesOrdersEqualInstantsWithMixedOffsets(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "a", Timestamp: "2026-07-21T12:00:00+02:00"}, Message{ID: "b", Timestamp: "2026-07-21T10:00:00Z"}, Message{ID: "c", Timestamp: "2026-07-21T10:01:00Z"})
	_, first := getMessagePage(t, "/api/chats/c1?limit=2")
	failf(t, ids(first.Messages) != "b,c" || first.NextCursor == nil, "first=%q", ids(first.Messages))
	_, older := getMessagePage(t, "/api/chats/c1?before="+url.QueryEscape(*first.NextCursor))
	eq(t, ids(older.Messages), "a")
}

func TestChatRoutesAreExactAndMethodSpecific(t *testing.T) {
	newTestStore(t)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/chats/c1", 200}, {"POST", "/api/chats/c1", 405}, {"GET", "/api/chats/c1/send", 405},
		{"GET", "/api/chats/c1/messages", 404}, {"POST", "/api/chats/c1/send/extra", 404},
	} {
		eq(t, (doReq(handleMessages, tc.method, tc.path, "")).Code, tc.want)
	}
}

func TestSendMessageValidatesBeforeNetworkCall(t *testing.T) {
	withTempWA(t, nil)
	for _, body := range []string{`{}`, `{"text":"   "}`, `{"text":`, `{"text":"ok","extra":true}`, `{"text":"` + strings.Repeat("x", maxMessageTextBytes+1) + `"}`} {
		eq(t, (doReq(handleMessages, http.MethodPost, "/api/chats/c1/send", body)).Code, http.StatusBadRequest)
	}
}

func TestSendMessageReturnsInformativeJSONErrors(t *testing.T) {
	withTempWA(t, nil)
	for _, tc := range []struct {
		name, chatID, errMsg string
		manager              *WAManager
		status               int
	}{
		{"unavailable", "123@s.whatsapp.net", "WhatsApp is unavailable", nil, http.StatusServiceUnavailable},
		{"invalid chat ID", "invalid chat id", "invalid chat ID", &WAManager{}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wa = tc.manager
			rec := httptest.NewRecorder()
			handleSendMessage(rec, httptest.NewRequest(http.MethodPost, "/api/chats/c1/send", strings.NewReader(`{"text":"hello"}`)), tc.chatID)
			var body map[string]string
			failf(t, rec.Code != tc.status || rec.Header().Get("Content-Type") != "application/json" || json.NewDecoder(rec.Body).Decode(&body) != nil || body["error"] != tc.errMsg, "code=%d ct=%q body=%#v", rec.Code, rec.Header().Get("Content-Type"), body)
		})
	}
}

func TestMigrateBackfillsExistingMessageMetadata(t *testing.T) {
	db := mustVal(sql.Open("sqlite", ":memory:"))(t)
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE chats (jid TEXT PRIMARY KEY, last_message_timestamp TEXT)`,
		`CREATE TABLE messages (id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, sender_jid TEXT NOT NULL, text TEXT, timestamp TEXT, status TEXT, media_type TEXT, is_from_me INTEGER)`,
		`INSERT INTO chats (jid, last_message_timestamp) VALUES ('c1', '2026-07-21T12:00:00+02:00')`,
		`INSERT INTO messages (id, chat_jid, sender_jid, text, timestamp, status, is_from_me) VALUES ('m1', 'c1', 'sender', 'hello', '2026-07-21T12:00:00+02:00', 'sent', 0)`,
	} {
		mustExec(t, db, q)
	}
	s := &UserDataStore{db: db}
	must(t, s.migrate())
	msgs, _, rev, err := s.GetMessagesContext(t.Context(), "c1", 10, nil, nil)
	failf(t, err != nil || ids(msgs) != "m1" || rev == 0 || queryVal[int64](t, db, `SELECT timestamp_epoch FROM messages WHERE id = 'm1'`) == 0, "msgs=%q rev=%d err=%v", ids(msgs), rev, err)
}

func TestMigrateAddsChatAndGroupMetadataWithoutLosingExistingData(t *testing.T) {
	dbPath := filepath.ToSlash(filepath.Join(t.TempDir(), "userdata.db"))
	db := mustVal(sql.Open("sqlite", "file:"+dbPath+"?_journal_mode=WAL&_pragma=foreign_keys(1)"))(t)
	defer db.Close()
	db.SetMaxOpenConns(1)
	mustExec(t, db, `CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, avatar TEXT, last_message_timestamp TEXT, unread_count INTEGER DEFAULT 0, is_group INTEGER DEFAULT 0, is_archived INTEGER DEFAULT 0, is_starred INTEGER DEFAULT 0, is_community INTEGER DEFAULT 0, updated_at TEXT)`)
	mustExec(t, db, `INSERT INTO chats (jid, name, unread_count, is_archived, is_starred) VALUES ('group@g.us', 'Existing group', 4, 1, 1)`)
	s := &UserDataStore{db: db}
	must(t, s.migrate())
	assertCols := func(table string, want ...string) {
		t.Helper()
		cols := map[string]bool{}
		for _, c := range mustVal(queryStrings(t.Context(), db, `SELECT name FROM pragma_table_info(?)`, table))(t) {
			cols[c] = true
		}
		for _, w := range want {
			failf(t, !cols[w], "table %s missing %s", table, w)
		}
	}
	assertCols("chats", "avatar_id", "avatar_picture_id", "avatar_status", "avatar_updated_at", "is_pinned", "is_muted", "mute_until")
	assertCols("messages", "mentioned_jids", "group_mentions", "mentions_everyone")
	assertCols("group_metadata", "chat_jid", "description", "owner_jid", "created_at", "is_locked", "is_announce", "is_ephemeral", "disappearing_timer", "is_join_approval_required", "parent_group_jid", "linked_parent_jid", "is_default_subgroup", "is_suspended", "is_deleted")
	must(t, s.migrate())
	var name string
	var unreadCount, archived, starred, pinned, muted int
	var avatarID, muteUntil sql.NullString
	must(t, db.QueryRow(`SELECT name, initial_unread, is_archived, is_starred, avatar_id, is_pinned, is_muted, mute_until FROM chats WHERE jid = 'group@g.us'`).Scan(&name, &unreadCount, &archived, &starred, &avatarID, &pinned, &muted, &muteUntil))
	failf(t, name != "Existing group" || unreadCount != 4 || archived != 1 || starred != 1 || avatarID.Valid || muteUntil.Valid || pinned != 0 || muted != 0, "unexpected row: %q %d %d %d %v %d %d %v", name, unreadCount, archived, starred, avatarID, pinned, muted, muteUntil)
	mustExec(t, db, `INSERT INTO group_metadata (chat_jid, description, owner_jid, disappearing_timer) VALUES (?, ?, ?, ?)`, "group@g.us", "Group description", "owner@s.whatsapp.net", 86400)
	failIf(t, queryVal[int](t, db, `SELECT COUNT(*) FROM group_metadata WHERE chat_jid = 'group@g.us'`) != 1, "missing group_metadata row")
	mustExec(t, db, `DELETE FROM chats WHERE jid = 'group@g.us'`)
	failIf(t, queryVal[int](t, db, `SELECT COUNT(*) FROM group_metadata WHERE chat_jid = 'group@g.us'`) != 0, "group_metadata did not cascade delete")
}

func TestGetChatsReturnsCompleteLastMessage(t *testing.T) {
	newTestStore(t)
	insertMsg(t, Message{ID: "incoming", ChatJID: "incoming-chat", SenderID: "alice@s.whatsapp.net", Text: "hello", Timestamp: "2026-07-21T10:00:00Z", Status: "received"}, true)
	insertMsg(t, Message{ID: "outgoing", ChatJID: "outgoing-chat", SenderID: "me@s.whatsapp.net", Text: "voice note", Timestamp: "2026-07-21T10:01:00Z", Status: "sent", MediaType: "audio", IsFromMe: true}, true)
	must(t, store.UpdateMessageStatusContext(t.Context(), []string{"outgoing"}, "delivered"))
	byID := map[string]Chat{}
	for _, c := range getChats(t) {
		byID[c.ID] = c
	}
	in := byID["incoming-chat"].LastMessage
	failf(t, in == nil || in.ID != "incoming" || in.ChatJID != "incoming-chat" || in.SenderID != "alice@s.whatsapp.net" || in.Text != "hello" || in.Status != "received" || in.IsFromMe, "incoming last message = %#v", in)
	out := byID["outgoing-chat"].LastMessage
	failf(t, out == nil || out.ID != "outgoing" || out.ChatJID != "outgoing-chat" || out.SenderID != "me@s.whatsapp.net" || out.Text != "voice note" || out.Status != "delivered" || out.MediaType != "audio" || !out.IsFromMe, "outgoing last message = %#v", out)
}

func TestGetChatsOmitsLastMessageWithoutStoredMessage(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "orphan-chat", Name: new("Orphaned chat"), LastMessageID: "missing-message", LastMessageText: "stale text", LastMessageTimestamp: "2026-07-21T10:00:00Z", LastMessageSender: "someone@s.whatsapp.net"}))
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].LastMessage != nil, "chats=%#v", chats)
	payload := mustVal(json.Marshal(chats[0]))(t)
	failf(t, strings.Contains(string(payload), `"lastMessage"`), "serialized chat contains lastMessage: %s", payload)
}

func TestSnapshotWithoutLocalMessagesHasZeroUnread(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "c1", UnreadCount: 5, UnreadCountSet: true}))
	must(t, store.UpsertChat(Chat{ID: "c1"}))
	assertUnreadCount(t, "c1", 0)
	must(t, store.UpsertChat(Chat{ID: "c1", UnreadCountSet: true}))
	assertUnreadCount(t, "c1", 0)
}

func TestInsertMessageUnreadCountPolicy(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "c1", UnreadCount: 3, UnreadCountSet: true}))
	insertMsg(t, Message{ID: "history-inbound", ChatJID: "c1", SenderID: "sender", Timestamp: "2026-07-21T10:00:00Z"}, false)
	assertUnreadCount(t, "c1", 1)
	insertMsg(t, Message{ID: "outgoing", ChatJID: "c1", SenderID: "me", Timestamp: "2026-07-21T10:01:00Z", IsFromMe: true}, true)
	assertUnreadCount(t, "c1", 0)
	live := Message{ID: "live-inbound", ChatJID: "c1", SenderID: "sender", Timestamp: "2026-07-21T10:02:00Z"}
	insertMsg(t, live, true)
	assertUnreadCount(t, "c1", 1)
	insertMsg(t, live, true)
	assertUnreadCount(t, "c1", 1)
	eq(t, queryVal[int](t, store.db, `SELECT COUNT(*) FROM messages WHERE id = ?`, live.ID), 1)
}

func TestDesktopNotificationUsesExactMessageAndRespectsMute(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t,
		Message{ID: "incoming", Text: "the matching message", Timestamp: "2026-07-21T10:01:00Z", Status: "received"},
		Message{ID: "outgoing", Text: "previous reply", Timestamp: "2026-07-21T10:00:00Z", Status: "sent", IsFromMe: true},
	)
	getNotif := func(id string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := doReq(handleMessages, http.MethodGet, "/api/chats/c1/notification?messageId="+id, "")
		failf(t, rec.Code != want, "notification %q=%d want %d: %s", id, rec.Code, want, rec.Body)
		return rec
	}
	setMute := func(muted string, want bool) {
		t.Helper()
		eq(t, (doReq(handleMessages, http.MethodPost, "/api/chats/c1/mute", `{"muted":`+muted+`}`)).Code, http.StatusNoContent)
		chats := getChats(t)
		failf(t, len(chats) != 1 || chats[0].IsMuted != want, "chats=%#v", chats)
	}
	var n messageNotification
	must(t, json.NewDecoder(getNotif("incoming", http.StatusOK).Body).Decode(&n))
	failf(t, n.Text != "the matching message" || n.ChatName != "c1" || n.UnreadCount != 1, "notification=%#v", n)
	getNotif("outgoing", http.StatusNoContent)
	getNotif("missing", http.StatusNoContent)
	setMute("true", true)
	getNotif("incoming", http.StatusNoContent)
	setMute("false", false)
	getNotif("incoming", http.StatusOK)
}

func TestDesktopNotificationUsesSavedNameFromLinkedContact(t *testing.T) {
	newTestStore(t)
	const lid, phone = "111@lid", "123@s.whatsapp.net"
	must(t, store.UpsertJIDMapping(lid, phone))
	must(t, store.UpsertContact(User{ID: lid, PushName: "WhatsApp profile"}))
	must(t, store.UpsertContact(User{ID: phone, Name: "Saved contact"}))
	insertMsg(t, Message{ID: "incoming", ChatJID: lid, SenderID: lid, Text: "Hello", Timestamp: "2026-07-21T10:01:00Z", Status: "received"}, true)
	rec := doReq(handleMessages, http.MethodGet, "/api/chats/"+lid+"/notification?messageId=incoming", "")
	var n messageNotification
	failf(t, rec.Code != http.StatusOK || json.NewDecoder(rec.Body).Decode(&n) != nil || n.ChatName != "Saved contact", "code=%d n=%#v", rec.Code, n)
}

func TestOfflineStartupServesVerifiedCacheAndPausesWrites(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "cached", Timestamp: "2025-01-01T00:00:00Z", Text: "cached text"})
	insertMsg(t, Message{ID: "offline", ChatJID: "123@s.whatsapp.net", Timestamp: "2025-01-01T00:00:00Z"}, true)
	withTempWA(t, &WAManager{store: store, status: "unauthenticated"})
	wa.bindCache("123@s.whatsapp.net", true)
	var state authState
	err := json.Unmarshal(doReq(handleAuthStatus, http.MethodGet, "/api/auth/status", "").Body.Bytes(), &state)
	failf(t, err != nil || !state.Paired || state.Status != "reconnecting", "startup auth = %+v, err = %v", state, err)
	for _, tc := range []struct {
		method, path string
		handler      http.HandlerFunc
		want         int
	}{
		{"GET", "/api/chats", handleChats, 200}, {"GET", "/api/chats/c1", handleMessages, 200},
		{"POST", "/api/chats/123@s.whatsapp.net/read", handleMessages, 200}, {"POST", "/api/chats/c1/send", handleMessages, 503},
	} {
		res := doReq(requirePaired(tc.handler), tc.method, tc.path, "")
		failf(t, res.Code != tc.want || (tc.method == "GET" && !strings.Contains(res.Body.String(), "cached text")), "%s %s = %d %s", tc.method, tc.path, res.Code, res.Body)
	}
	wa = &WAManager{store: store, status: "connecting"}
	wa.bindCache("456@s.whatsapp.net", false)
	s := wa.authSnapshot()
	failf(t, s.Paired || s.Status != "cache_unavailable", "mismatched auth = %+v", s)
	res := doReq(requirePaired(handleChats), http.MethodGet, "/api/chats", "")
	failf(t, res.Code != http.StatusUnauthorized || strings.Contains(res.Body.String(), "cached text"), "mismatched cache response = %d %s", res.Code, res.Body)
}

func TestUnpairedLegacyCacheRemainsUnverifiedOnRestart(t *testing.T) {
	newTestStore(t)
	insertTestMessages(t, Message{ID: "cached", Timestamp: "2025-01-01T00:00:00Z"})
	must(t, store.bindAccount("", false))
	for _, storedSession := range []bool{false, true} {
		failf(t, store.bindAccount("123@s.whatsapp.net", storedSession) == nil, "unverified cache accepted with stored session=%t", storedSession)
	}
}

func TestReadThroughQueuesSkippedRowsAndRespectsPrivacy(t *testing.T) {
	newTestStore(t)
	must(t, store.setReceiptSettings(true))
	for _, id := range []string{"c", "a", "b"} {
		insertMsg(t, Message{ID: id, ChatJID: "c1", SenderID: "alice", Timestamp: "2026-01-01T00:00:00Z"}, true)
	}
	eq(t, mustVal(store.readThrough("c1", []string{"b"}, false, true))(t), 1)
	chat, sender, batch, err := store.claimReads()
	failf(t, err != nil || chat != "c1" || sender != "alice" || len(batch) != 2, "claim %s %s %v %v", chat, sender, batch, err)
	_, _, _, err = store.claimReads()
	failf(t, !errors.Is(err, sql.ErrNoRows), "premature retry: %v", err)
	mustExec(t, store.db, "UPDATE pending_reads SET retry_at=0")
	_, _, batch, err = store.claimReads()
	failf(t, err != nil || len(batch) != 2, "retry %v %v", batch, err)
	ctx, cancel, ok := store.receiptContext(batch[0])
	failIf(t, !ok, "expected active receipt claim")
	defer cancel()
	must(t, store.setReceiptSettings(false))
	failIf(t, ctx.Err() == nil, "opt-out did not cancel dispatch")
	_, _, ok = store.receiptContext(batch[0])
	failIf(t, ok, "discarded receipt can still be dispatched")
	eq(t, mustVal(store.readThrough("c1", nil, true, true))(t), 0)
	must(t, store.setReceiptSettings(true))
	eq(t, queryVal[int](t, store.db, "SELECT COUNT(*) FROM pending_reads"), 0)
}

func TestPartialHistoryAndReminderShareNoCounter(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "c1", UnreadCount: 100, UnreadCountSet: true}))
	insertHist(t, []Message{{ID: "a", ChatJID: "c1", Timestamp: "2026-01-01T00:00:01Z", Status: "received"}, {ID: "b", ChatJID: "c1", Timestamp: "2026-01-01T00:00:02Z", Status: "received"}}, nil)
	assertUnreadCount(t, "c1", 2)
	mustVal(store.MarkChatRead("c1", []string{"b"}))(t)
	must(t, store.setChatFlag(t.Context(), `UPDATE chats SET unread_reminder = ? WHERE jid = ?`, true, "c1"))
	insertHist(t, []Message{{ID: "old", ChatJID: "c1", Timestamp: "2025-01-01T00:00:00Z"}}, nil)
	chats := getChats(t)
	failf(t, len(chats) != 1 || !chats[0].UnreadReminder || chats[0].UnreadCount != 0 || len(unreadIDs(t, "c1")) != 0, "chats=%v unread=%v", chats, unreadIDs(t, "c1"))
}

func TestHistoryWithoutSnapshotIsReadAndLiveMessagesStayUnread(t *testing.T) {
	newTestStore(t)
	insertMsg(t, Message{ID: "live", ChatJID: "c1", Timestamp: "2026-01-02T00:00:00Z"}, true)
	insertHist(t, []Message{{ID: "history", ChatJID: "c1", Timestamp: "2026-01-01T00:00:00Z"}}, nil)
	eq(t, strings.Join(unreadIDs(t, "c1"), ","), "live")
}

func TestWireCompressionAndETagRevalidation(t *testing.T) {
	newTestStore(t)
	for i := range 20 {
		insertMsg(t, Message{ID: "m" + string(rune('a'+i)), ChatJID: "c1", SenderID: "alice", Text: strings.Repeat("hello world ", 10), Timestamp: time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC).Format(time.RFC3339)}, true)
	}
	h := withCORS(handleChats)

	// Uncompressed baseline
	rawReq := httptest.NewRequest(http.MethodGet, "/api/chats?summary=1", nil)
	rawRec := httptest.NewRecorder()
	h(rawRec, rawReq)
	etag := rawRec.Header().Get("ETag")
	failf(t, rawRec.Code != http.StatusOK || rawRec.Header().Get("Content-Encoding") != "" || etag == "" || rawRec.Header().Get("Access-Control-Expose-Headers") != "ETag", "raw=%d ce=%q etag=%q", rawRec.Code, rawRec.Header().Get("Content-Encoding"), etag)

	// Gzip compressed
	gzReq := httptest.NewRequest(http.MethodGet, "/api/chats?summary=1", nil)
	gzReq.Header.Set("Accept-Encoding", "gzip, deflate")
	gzRec := httptest.NewRecorder()
	h(gzRec, gzReq)
	failf(t, gzRec.Code != http.StatusOK || gzRec.Header().Get("Content-Encoding") != "gzip" || gzRec.Body.Len() >= rawRec.Body.Len(), "gz=%d ce=%q gzLen=%d rawLen=%d", gzRec.Code, gzRec.Header().Get("Content-Encoding"), gzRec.Body.Len(), rawRec.Body.Len())
	zr := mustVal(gzip.NewReader(gzRec.Body))(t)
	decoded := mustVal(io.ReadAll(zr))(t)
	must(t, zr.Close())
	failIf(t, string(decoded) != rawRec.Body.String(), "gzipped payload mismatch")

	// gzip;q=0 disables compression
	q0Req := httptest.NewRequest(http.MethodGet, "/api/chats?summary=1", nil)
	q0Req.Header.Set("Accept-Encoding", "gzip;q=0")
	q0Rec := httptest.NewRecorder()
	h(q0Rec, q0Req)
	failIf(t, q0Rec.Header().Get("Content-Encoding") != "", "q=0 was compressed")

	// ETag 304 Not Modified (including weak prefix)
	condReq := httptest.NewRequest(http.MethodGet, "/api/chats?summary=1", nil)
	condReq.Header.Set("If-None-Match", "W/"+etag)
	condRec := httptest.NewRecorder()
	h(condRec, condReq)
	failf(t, condRec.Code != http.StatusNotModified || condRec.Body.Len() != 0, "304=%d len=%d", condRec.Code, condRec.Body.Len())

	// Mutation invalidates ETag
	insertMsg(t, Message{ID: "m-new", ChatJID: "c1", SenderID: "alice", Text: "fresh", Timestamp: "2026-01-02T00:00:00Z"}, true)
	freshReq := httptest.NewRequest(http.MethodGet, "/api/chats?summary=1", nil)
	freshReq.Header.Set("If-None-Match", etag)
	freshRec := httptest.NewRecorder()
	h(freshRec, freshReq)
	failf(t, freshRec.Code != http.StatusOK || freshRec.Header().Get("ETag") == etag, "fresh=%d etag=%q", freshRec.Code, freshRec.Header().Get("ETag"))
}

func TestAvatarImmutableCachingAnd304(t *testing.T) {
	newTestStore(t)
	store.avatarDir = t.TempDir()
	const id = "abcdef0123456789abcdef0123456789"
	img := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x00}
	must(t, os.WriteFile(filepath.Join(store.avatarDir, id), img, 0o600))
	rec := doReq(handleAvatar, http.MethodGet, "/api/avatars/"+id, "")
	etag := rec.Header().Get("ETag")
	failf(t, rec.Code != http.StatusOK || etag != `"`+id+`"` || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable"), "avatar headers=%v", rec.Header())
	req := httptest.NewRequest(http.MethodGet, "/api/avatars/"+id, nil)
	req.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	handleAvatar(rec304, req)
	failf(t, rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0, "avatar 304=%d len=%d", rec304.Code, rec304.Body.Len())
}

func TestMediaDiskCacheServesWithoutWhatsAppAndSupports304(t *testing.T) {
	newTestStore(t)
	store.mediaCacheDir = t.TempDir()
	withTempWA(t, nil)
	sum := make([]byte, 32)
	sum[0] = 0x42
	wire := &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{DirectPath: proto.String("/doc"), Mimetype: proto.String("application/pdf"), FileName: proto.String("spec.pdf"), FileSHA256: sum}}
	kind, _, name, payload := attachmentFromMessage(wire, true)
	insertMsg(t, Message{ID: "doc1", ChatJID: "c1", SenderID: "s", Timestamp: "2026-01-01T00:00:00Z", MediaType: kind, AttachmentName: name, MediaPayload: payload}, false)

	// Seed disk cache directly (simulating prior download or outgoing upload)
	tmp := mustVal(os.CreateTemp(t.TempDir(), "seed-*"))(t)
	mustVal(tmp.WriteString("%PDF-1.7 cached bytes"))(t)
	_, _, _, media := getAttachment(wire)
	store.storeCachedMedia(mediaCacheKey("c1", "doc1", media), tmp)
	tmp.Close()

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/api/media/doc1?chatId=c1", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.SetPathValue("messageId", "doc1")
	rec := httptest.NewRecorder()
	localMedia(handleAttachmentDownload)(rec, req)
	etag := rec.Header().Get("ETag")
	failf(t, rec.Code != http.StatusOK || rec.Body.String() != "%PDF-1.7 cached bytes" || etag == "", "cached media=%d body=%q etag=%q", rec.Code, rec.Body.String(), etag)

	req304 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/api/media/doc1?chatId=c1", nil)
	req304.RemoteAddr = "127.0.0.1:1234"
	req304.SetPathValue("messageId", "doc1")
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	localMedia(handleAttachmentDownload)(rec304, req304)
	failf(t, rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0, "media 304=%d len=%d", rec304.Code, rec304.Body.Len())
}

func TestSSEIncomingFilterAndCompactFrame(t *testing.T) {
	withTempWA(t, &WAManager{paired: true, status: "connected"})
	hub := NewEventHub()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleEventsWithHub(w, r, hub) }))
	defer srv.Close()
	resp := mustVal(http.DefaultClient.Get(srv.URL + "?filter=incoming"))(t)
	defer resp.Body.Close()
	waitUntil(t, time.Second, "subscriber", func() bool { return hub.SubscriberCount() == 1 })
	hub.Publish(RealtimeEvent{Type: "chat", ChatID: "ignored"})
	hub.Publish(RealtimeEvent{Type: "message", ChatID: "outgoing", Incoming: false})
	hub.Publish(RealtimeEvent{Type: "message", ChatID: "incoming-chat", MessageIDs: []string{"m1"}, Incoming: true})
	scanner := bufio.NewScanner(resp.Body)
	failIf(t, !scanner.Scan(), "missing event line")
	evLine := scanner.Text()
	failIf(t, !scanner.Scan(), "missing data line")
	dataLine := scanner.Text()
	failf(t, evLine != "event: message" || !strings.Contains(dataLine, `"chatId":"incoming-chat"`) || strings.Contains(dataLine, `"type":`), "lines=%q / %q", evLine, dataLine)
}

func TestSlimSummaryChatsScopedContactsAndVersionCache(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertContact(User{ID: "15551111111@s.whatsapp.net", Name: "Alice"}))
	must(t, store.SaveAvatarContext(t.Context(), "15551111111@s.whatsapp.net", "0123456789abcdef0123456789abcdef", "pic1", false))
	must(t, store.UpsertContact(User{ID: "15552222222@s.whatsapp.net", Name: "Bob"}))
	must(t, store.UpsertJIDMapping("999@lid", "15551111111@s.whatsapp.net"))
	insertMsg(t, Message{ID: "dm1", ChatJID: "15551111111@s.whatsapp.net", SenderID: "15551111111@s.whatsapp.net", Text: strings.Repeat("a", 300), Timestamp: "2026-01-01T00:00:00Z"}, true)
	must(t, store.UpsertChat(Chat{ID: "grp@g.us", IsGroup: true, Name: new("Team")}))
	must(t, store.UpsertGroupMetadata("grp@g.us", GroupMetadataPatch{Description: new("long description")}))
	insertMsg(t, Message{ID: "g1", ChatJID: "grp@g.us", SenderID: "15551111111@s.whatsapp.net", Text: "pinned", Timestamp: "2026-01-01T00:00:01Z"}, true)
	must(t, store.recordPin("grp@g.us", "g1", time.Now().UnixMilli(), waE2E.PinInChatMessage_PIN_FOR_ALL, 86400))

	rec := doReq(handleChats, http.MethodGet, "/api/chats?summary=1", "")
	var chats []Chat
	must(t, json.Unmarshal(rec.Body.Bytes(), &chats))
	byID := map[string]Chat{}
	for _, c := range chats {
		byID[c.ID] = c
	}
	dm, grp := byID["15551111111@s.whatsapp.net"], byID["grp@g.us"]
	failf(t, dm.Avatar == nil || *dm.Avatar != "/api/avatars/0123456789abcdef0123456789abcdef" || dm.HasPins || dm.LastMessage == nil || len(dm.LastMessage.Text) != 200 || dm.LastMessage.ChatJID != "", "dm summary=%+v", dm)
	failf(t, grp.GroupMetadata != nil || !grp.HasPins, "grp summary=%+v", grp)

	// Scoped contacts query returns target + mapped alias without redundant self phoneJid/phoneNumber
	scoped := mustVal(store.GetContactsByID([]string{"999@lid"}))(t)
	failf(t, len(scoped) != 1 || scoped[0].ID != "15551111111@s.whatsapp.net" || scoped[0].PhoneJID != "" || scoped[0].PhoneNumber != "" || scoped[0].LIDJID != "999@lid", "scoped=%+v", scoped)

	// Unavailable avatar status excludes contact from missing candidates
	_, err := store.setAvatarStatusContext(t.Context(), "15552222222@s.whatsapp.net", false, "unavailable")
	must(t, err)
	cands := mustVal(store.MissingAvatarCandidatesPrioritized(10))(t)
	for _, c := range cands {
		failIf(t, c.jid == "15552222222@s.whatsapp.net", "unavailable avatar still queued")
	}

	// WA version cache round-trip and invalidation
	store.saveWAVersion([3]uint32{2, 3000, 123})
	v, ok := store.cachedWAVersion(time.Hour)
	failf(t, !ok || v != [3]uint32{2, 3000, 123}, "cached version=%v ok=%v", v, ok)
	store.clearWAVersion()
	_, ok = store.cachedWAVersion(time.Hour)
	failIf(t, ok, "cleared version still cached")
}

func TestScopedRealtimeEventsAndAuthPush(t *testing.T) {
	newTestStore(t)
	withTempWA(t, &WAManager{store: store, status: "connected", paired: true})
	updates, unsub := realtimeHub.Subscribe()
	defer unsub()

	must(t, store.UpsertChat(Chat{ID: "1@g.us", IsGroup: true}))
	eq(t, doReq(handleMessages, http.MethodPost, "/api/chats/1@g.us/mute", `{"muted":true}`).Code, http.StatusNoContent)
	ev := <-updates
	failf(t, ev.Type != "chat" || ev.Scope != "meta" || ev.ChatID != "1@g.us", "mute event=%+v", ev)

	wa.endSession()
	authEv := <-updates
	failf(t, authEv.Type != "auth" || authEv.Auth == nil || authEv.Auth.Status != "session_ended" || authEv.Auth.Paired, "auth event=%+v", authEv)
}
