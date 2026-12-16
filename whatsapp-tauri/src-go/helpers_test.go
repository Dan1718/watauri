package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func failf(t testing.TB, bad bool, format string, args ...any) {
	t.Helper()
	if bad {
		t.Fatalf(format, args...)
	}
}
func failIf(t testing.TB, bad bool, args ...any) {
	t.Helper()
	if bad {
		t.Fatal(args...)
	}
}
func eq[T comparable](t testing.TB, got, want T, msg ...any) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v want %v %v", got, want, msg)
	}
}
func mustVal[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T { t.Helper(); must(t, err); return v }
}
func mustExec(t testing.TB, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	must(t, err)
}
func queryVal[T any](t testing.TB, db *sql.DB, q string, args ...any) T {
	t.Helper()
	var v T
	must(t, db.QueryRow(q, args...).Scan(&v))
	return v
}
func openTestStore(t testing.TB, dsn string) *UserDataStore {
	t.Helper()
	db := mustVal(sql.Open("sqlite", dsn))(t)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	mustExec(t, db, `PRAGMA foreign_keys = ON`)
	s := &UserDataStore{db: db}
	must(t, s.migrate())
	return s
}
func newTestStore(t *testing.T) {
	t.Helper()
	old := store
	store = openTestStore(t, ":memory:")
	t.Cleanup(func() { store = old })
}
func withTempWA(t *testing.T, m *WAManager) {
	t.Helper()
	old := wa
	wa = m
	t.Cleanup(func() { wa = old })
}
func insertMsg(t *testing.T, m Message, live bool) {
	t.Helper()
	_, err := store.insertMessageContext(context.Background(), m, live)
	must(t, err)
}
func insertTestMessages(t *testing.T, messages ...Message) {
	t.Helper()
	for _, m := range messages {
		m.ChatJID, m.SenderID = "c1", "sender"
		insertMsg(t, m, true)
	}
}
func insertHist(t *testing.T, msgs []Message, push map[string]string) int {
	t.Helper()
	return mustVal(store.InsertHistoryMessagesContext(context.Background(), msgs, push))(t)
}
func getChats(t *testing.T) []Chat {
	t.Helper()
	return mustVal(store.queryChats(context.Background(), nil, true))(t)
}
func getMsgs(t *testing.T, chat string, limit int, before, after *messageCursor) ([]Message, bool, int64) {
	t.Helper()
	msgs, more, rev, err := store.GetMessagesContext(context.Background(), chat, limit, before, after)
	must(t, err)
	return msgs, more, rev
}
func unreadIDs(t *testing.T, chat string) []string {
	t.Helper()
	return mustVal(queryStrings(context.Background(), store.db, `SELECT id FROM message_state WHERE chat_jid = ? AND unread = 1 ORDER BY timestamp_epoch ASC, id ASC`, chat))(t)
}
func doReq(h http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, target, r))
	return rec
}
func getMessagePage(t *testing.T, target string) (int, MessagePage) {
	t.Helper()
	rec := doReq(handleMessages, http.MethodGet, target, "")
	var page MessagePage
	if rec.Code == http.StatusOK {
		must(t, json.NewDecoder(rec.Body).Decode(&page))
	}
	return rec.Code, page
}
func ids(messages []Message) string {
	out := make([]string, len(messages))
	for i, m := range messages {
		out[i] = m.ID
	}
	return strings.Join(out, ",")
}
func parseTestJID(t *testing.T, jid string) types.JID {
	t.Helper()
	return mustVal(types.ParseJID(jid))(t)
}
func assertUnreadCount(t *testing.T, chatID string, want int) {
	t.Helper()
	for _, c := range getChats(t) {
		if c.ID == chatID {
			eq(t, c.UnreadCount, want, chatID)
			return
		}
	}
	t.Fatalf("chat %s not found", chatID)
}
func participantRanks(t *testing.T, group string) map[string]int {
	t.Helper()
	rows := mustVal(store.db.Query(`SELECT user_jid, rank FROM chat_participants WHERE chat_jid = ?`, group))(t)
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var jid string
		var rank int
		must(t, rows.Scan(&jid, &rank))
		out[jid] = rank
	}
	must(t, rows.Err())
	return out
}
func waitUntil(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !cond(); time.Sleep(time.Millisecond) {
		failIf(t, time.Now().After(deadline), msg)
	}
}
