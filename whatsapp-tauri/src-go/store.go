package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow/types"
	_ "modernc.org/sqlite"
)

const (
	afterBoundary   = "(m.timestamp_epoch,m.id) > (COALESCE(c.last_read_timestamp,-9223372036854775808),COALESCE(c.last_read_message_id,''))"
	unreadCountSQL  = `(SELECT COUNT(*) FROM messages m WHERE m.chat_jid=c.jid AND m.change_kind NOT IN ('delete','revoke') AND m.is_from_me=0 AND ` + afterBoundary + `)`
	messageSelect   = `SELECT id, sender_jid, text, timestamp, status, COALESCE(media_type,''), is_from_me, COALESCE(mentioned_jids,''), COALESCE(group_mentions,'[]'), COALESCE(mentions_everyone,0), quote, revision, unread, change_kind, attachment_name, ` + reactionColumns + ` FROM message_state m WHERE chat_jid = ?`
	insertMsgSQL    = `INSERT OR IGNORE INTO messages (id, chat_jid, sender_jid, text, timestamp, timestamp_epoch, status, media_type, is_from_me, mentioned_jids, group_mentions, mentions_everyone, attachment_name, media_payload, quote, revision) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	archiveConflict = ` ON CONFLICT(jid) DO UPDATE SET is_archived=excluded.is_archived, archive_changed_at=excluded.archive_changed_at,
		is_pinned=CASE WHEN excluded.is_archived AND chats.pin_changed_at<=excluded.archive_changed_at THEN 0 ELSE chats.is_pinned END,
		pin_changed_at=CASE WHEN excluded.is_archived THEN max(chats.pin_changed_at,excluded.archive_changed_at) ELSE chats.pin_changed_at END
		WHERE excluded.archive_changed_at>chats.archive_changed_at`
)

// --- Tracing & Priority Locking ---

var (
	traceEnabled  = strings.TrimSpace(os.Getenv("WATAURI_TRACE")) == "1"
	traceSequence atomic.Uint64
)

type traceIDKey struct{}

type priorityGate struct {
	mu             sync.Mutex
	cond           sync.Cond
	active         bool
	currentWaiting int
}

func (g *priorityGate) reserve() { g.mu.Lock(); g.currentWaiting++; g.mu.Unlock() }
func (g *priorityGate) acquire(priority, reserved bool) {
	g.mu.Lock()
	if g.cond.L == nil {
		g.cond.L = &g.mu
	}
	if priority && !reserved {
		g.currentWaiting++
	}
	for g.active || (!priority && g.currentWaiting > 0) {
		g.cond.Wait()
	}
	if priority {
		g.currentWaiting--
	}
	g.active = true
	g.mu.Unlock()
}
func (g *priorityGate) release() { g.mu.Lock(); g.active = false; g.cond.Broadcast(); g.mu.Unlock() }

type traceRWMutex struct {
	sync.RWMutex
	gate priorityGate
}

func (m *traceRWMutex) Lock()                 { m.gate.acquire(false, false); m.RWMutex.Lock() }
func (m *traceRWMutex) lockWriter(prio bool)  { m.gate.acquire(prio, prio); m.RWMutex.Lock() }
func (m *traceRWMutex) reservePriorityWrite() { m.gate.reserve() }
func (m *traceRWMutex) Unlock()               { m.RWMutex.Unlock(); m.gate.release() }

func traceStart(ctx context.Context, name string, fields map[string]any) (context.Context, func(error)) {
	if !traceEnabled {
		return ctx, func(error) {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	id, _ := ctx.Value(traceIDKey{}).(string)
	if id == "" {
		var b [8]byte
		_, _ = rand.Read(b[:])
		id = hex.EncodeToString(b[:])
		ctx = context.WithValue(ctx, traceIDKey{}, id)
	}
	spanID, started := traceSequence.Add(1), time.Now()
	return ctx, func(err error) {
		attrs := map[string]any{"event": "span", "trace_id": id, "span_id": spanID, "name": name, "duration_ns": time.Since(started).Nanoseconds()}
		maps.Copy(attrs, fields)
		if err != nil {
			attrs["failed"], attrs["error_type"] = true, fmt.Sprintf("%T", err)
		}
		if raw, err := json.Marshal(attrs); err == nil {
			_ = log.Output(2, "[trace] "+string(raw))
		}
	}
}

// --- Store Core & SQL Helpers ---

type UserDataStore struct {
	db            *sql.DB
	avatarDir     string
	mediaCacheDir string
	mediaCacheMu  sync.Mutex
	mu            traceRWMutex
	receiptCancel context.CancelFunc
}

type chatReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type sqlRun struct {
	tx  *sql.Tx
	ctx context.Context
	err error
}

func (r *sqlRun) exec(q string, args ...any) sql.Result {
	if r.err != nil {
		return nil
	}
	if r.ctx == nil {
		r.ctx = context.Background()
	}
	res, err := r.tx.ExecContext(r.ctx, q, args...)
	r.err = err
	return res
}
func (r *sqlRun) affected(q string, args ...any) int64 {
	if res := r.exec(q, args...); r.err == nil {
		n, err := res.RowsAffected()
		r.do(err)
		return n
	}
	return 0
}
func (r *sqlRun) scan(q string, args []any, dst ...any) {
	if r.err != nil {
		return
	}
	if r.ctx == nil {
		r.ctx = context.Background()
	}
	r.err = r.tx.QueryRowContext(r.ctx, q, args...).Scan(dst...)
}
func (r *sqlRun) nextRev(n int) int64 {
	var rev int64
	r.scan(`UPDATE message_revision SET revision = revision + ? WHERE singleton = 1 RETURNING revision`, []any{n}, &rev)
	return rev
}
func (r *sqlRun) do(err error) {
	if r.err == nil {
		r.err = err
	}
}

type messageCursor struct {
	Version        int    `json:"v"`
	Mode           string `json:"m"`
	TimestampEpoch int64  `json:"t,omitempty"`
	ID             string `json:"i,omitempty"`
	Revision       int64  `json:"r,omitempty"`
}

type messageNotification struct {
	ChatName    string `json:"chatName"`
	Text        string `json:"text"`
	UnreadCount int    `json:"unreadCount"`
}

type messageSearch struct {
	expression, chat, media string
	senders                 []string
	after, before           *int64
	limit, offset           int
}

func newUserDataStore() (*UserDataStore, error) {
	db, err := sql.Open("sqlite", "file:userdata.db?_journal_mode=WAL&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	s := &UserDataStore{db: db, avatarDir: "avatars", mediaCacheDir: "media-cache"}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, s.reconcileAvatarAssets()
}

func (s *UserDataStore) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.execTx(ctx, fn)
}
func (s *UserDataStore) execTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func queryRows[T any](ctx context.Context, q chatReader, query string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func queryStrings(ctx context.Context, q chatReader, query string, args ...any) ([]string, error) {
	return queryRows(ctx, q, query, func(r *sql.Rows) (string, error) { var s string; return s, r.Scan(&s) }, args...)
}
func inPlaceholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }
func appendStrings(dst []any, items []string) []any {
	for _, s := range items {
		dst = append(dst, s)
	}
	return dst
}
func avatarTable(group bool) string {
	if group {
		return "chats"
	}
	return "contacts"
}
func timestampEpoch(ts string) (int64, error) {
	t, err := time.Parse(time.RFC3339Nano, ts)
	return t.UnixNano(), err
}
func decodeMentionedJIDs(encoded string) []string {
	mentioned := []string{}
	if encoded != "" && (json.Unmarshal([]byte(encoded), &mentioned) != nil || mentioned == nil) {
		return []string{}
	}
	return mentioned
}
func encodeGroupMentions(items []GroupMention) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(items)
	return string(raw), err
}
func decodeGroupMentions(encoded string) []GroupMention {
	var groups []GroupMention
	if encoded == "" || encoded == "[]" || json.Unmarshal([]byte(encoded), &groups) != nil || len(groups) == 0 {
		return nil
	}
	return groups
}

// --- Schema & Migrations ---

func (s *UserDataStore) bindAccount(account string, legacySession bool) error {
	return s.execTx(context.Background(), func(tx *sql.Tx) error {
		var owner string
		err := tx.QueryRow(`SELECT jid FROM cache_account WHERE singleton = 1`).Scan(&owner)
		switch {
		case err == nil && (account == "" || owner == account && owner != ""):
			return nil
		case err == nil:
			return errors.New("cache belongs to a different account")
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if !legacySession {
			var populated bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM chats) OR EXISTS(SELECT 1 FROM contacts) OR EXISTS(SELECT 1 FROM messages) OR EXISTS(SELECT 1 FROM jid_mappings)`).Scan(&populated); err != nil {
				return err
			}
			if populated && account != "" {
				return errors.New("legacy cache has no verified owner")
			}
			if !populated && account == "" {
				return nil
			}
		}
		_, err = tx.Exec(`INSERT INTO cache_account (singleton, jid) VALUES (1, ?)`, account)
		return err
	})
}

func (s *UserDataStore) reconcileAvatarAssets() error {
	for _, table := range []string{"chats", "contacts"} {
		items, err := queryRows(context.Background(), s.db, `SELECT jid, avatar_id FROM `+table+` WHERE avatar_id IS NOT NULL AND avatar_id <> ''`,
			func(r *sql.Rows) ([2]string, error) { var p [2]string; return p, r.Scan(&p[0], &p[1]) })
		if err != nil {
			return err
		}
		for _, item := range items {
			p, err := s.avatarPath(item[1])
			info, statErr := os.Lstat(p)
			if err == nil && statErr != nil && !os.IsNotExist(statErr) {
				return statErr
			}
			if err != nil || os.IsNotExist(statErr) || !info.Mode().IsRegular() {
				if _, err := s.db.Exec(`UPDATE `+table+` SET avatar=NULL, avatar_id=NULL, avatar_picture_id=NULL, avatar_status='missing' WHERE jid=?`, item[0]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *UserDataStore) migrate() error {
	return s.execTx(context.Background(), func(tx *sql.Tx) error {
		r := sqlRun{tx: tx}
		r.exec(`
			CREATE TABLE IF NOT EXISTS archive_settings(id INTEGER PRIMARY KEY CHECK(id=1),auto_unarchive INTEGER NOT NULL,changed INTEGER NOT NULL);
			CREATE TABLE IF NOT EXISTS message_pins(chat_jid TEXT, message_id TEXT, changed INTEGER NOT NULL, expires INTEGER NOT NULL, PRIMARY KEY(chat_jid,message_id));
			CREATE TABLE IF NOT EXISTS chats(jid TEXT PRIMARY KEY, name TEXT, avatar TEXT, last_message_id TEXT, last_message_text TEXT, last_message_timestamp TEXT, last_message_timestamp_epoch INTEGER, last_message_sender TEXT, initial_unread INTEGER, is_group INTEGER DEFAULT 0, is_archived INTEGER DEFAULT 0, is_starred INTEGER DEFAULT 0, is_community INTEGER DEFAULT 0, avatar_id TEXT, avatar_picture_id TEXT, avatar_status TEXT, avatar_updated_at TEXT, archive_changed_at INTEGER NOT NULL DEFAULT 0, pin_changed_at INTEGER NOT NULL DEFAULT 0, is_pinned INTEGER NOT NULL DEFAULT 0, unread_reminder INTEGER NOT NULL DEFAULT 0, is_muted INTEGER NOT NULL DEFAULT 0, mute_until TEXT, last_read_timestamp INTEGER, last_read_message_id TEXT, updated_at TEXT);
			CREATE TABLE IF NOT EXISTS group_metadata(chat_jid TEXT PRIMARY KEY REFERENCES chats(jid) ON DELETE CASCADE, description TEXT, owner_jid TEXT, created_at TEXT, is_locked INTEGER NOT NULL DEFAULT 0, is_announce INTEGER NOT NULL DEFAULT 0, is_ephemeral INTEGER NOT NULL DEFAULT 0, disappearing_timer INTEGER, is_join_approval_required INTEGER NOT NULL DEFAULT 0, parent_group_jid TEXT, linked_parent_jid TEXT, is_default_subgroup INTEGER NOT NULL DEFAULT 0, is_suspended INTEGER NOT NULL DEFAULT 0, is_deleted INTEGER NOT NULL DEFAULT 0);
			CREATE TABLE IF NOT EXISTS pending_changes(chat TEXT,id TEXT,kind TEXT,at INTEGER,data BLOB,PRIMARY KEY(chat,id));
			CREATE TABLE IF NOT EXISTS messages(id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL REFERENCES chats(jid), sender_jid TEXT NOT NULL, text TEXT, timestamp TEXT, timestamp_epoch INTEGER NOT NULL, status TEXT DEFAULT 'sent', media_type TEXT, is_from_me INTEGER DEFAULT 0, mentioned_jids TEXT NOT NULL DEFAULT '[]', group_mentions TEXT NOT NULL DEFAULT '[]', mentions_everyone INTEGER NOT NULL DEFAULT 0, attachment_name TEXT NOT NULL DEFAULT '', media_payload BLOB, change_kind TEXT NOT NULL DEFAULT '', changed_at INTEGER NOT NULL DEFAULT 0, own_reaction TEXT NOT NULL DEFAULT '', quote TEXT NOT NULL DEFAULT '', revision INTEGER NOT NULL);
			CREATE TABLE IF NOT EXISTS contacts(jid TEXT PRIMARY KEY, name TEXT, avatar TEXT, avatar_id TEXT, avatar_picture_id TEXT, avatar_status TEXT, avatar_updated_at TEXT, push_name TEXT, status TEXT);
			CREATE TABLE IF NOT EXISTS chat_participants(chat_jid TEXT NOT NULL REFERENCES chats(jid), user_jid TEXT NOT NULL REFERENCES contacts(jid), rank INTEGER DEFAULT 0, updated_at TEXT, PRIMARY KEY (chat_jid, user_jid));
			CREATE TABLE IF NOT EXISTS jid_mappings(lid_jid TEXT PRIMARY KEY, phone_jid TEXT NOT NULL, updated_at TEXT);
			CREATE TABLE IF NOT EXISTS participant_revision(singleton INTEGER PRIMARY KEY CHECK (singleton = 1), revision INTEGER NOT NULL);
			INSERT INTO participant_revision (singleton, revision) VALUES (1, 0) ON CONFLICT(singleton) DO NOTHING;
			CREATE TABLE IF NOT EXISTS participant_departures(chat_jid TEXT NOT NULL REFERENCES chats(jid) ON DELETE CASCADE, user_jid TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY (chat_jid, user_jid));
			CREATE INDEX IF NOT EXISTS participant_departures_user_idx ON participant_departures(user_jid);
			CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(text, content=messages, content_rowid=rowid);
			CREATE TABLE IF NOT EXISTS cache_account(singleton INTEGER PRIMARY KEY CHECK (singleton = 1), jid TEXT NOT NULL);
			CREATE TABLE IF NOT EXISTS wa_version(singleton INTEGER PRIMARY KEY CHECK (singleton = 1), major INTEGER NOT NULL, minor INTEGER NOT NULL, patch INTEGER NOT NULL, fetched_at INTEGER NOT NULL);
			DROP TRIGGER IF EXISTS messages_ai; DROP TRIGGER IF EXISTS messages_ad; DROP TRIGGER IF EXISTS messages_au;
		`)
		for _, spec := range []string{
			"chats:last_message_timestamp_epoch:INTEGER", "chats:avatar:TEXT", "chats:avatar_id:TEXT", "chats:avatar_picture_id:TEXT",
			"chats:avatar_status:TEXT", "chats:avatar_updated_at:TEXT", "chats:archive_changed_at:INTEGER NOT NULL DEFAULT 0",
			"chats:pin_changed_at:INTEGER NOT NULL DEFAULT 0", "chats:is_pinned:INTEGER NOT NULL DEFAULT 0", "chats:unread_reminder:INTEGER NOT NULL DEFAULT 0",
			"chats:is_muted:INTEGER NOT NULL DEFAULT 0", "chats:mute_until:TEXT", "chats:last_read_timestamp:INTEGER",
			"chats:last_read_message_id:TEXT", "chats:initial_unread:INTEGER", "contacts:avatar:TEXT", "contacts:avatar_id:TEXT",
			"contacts:avatar_picture_id:TEXT", "contacts:avatar_status:TEXT", "contacts:avatar_updated_at:TEXT",
			"messages:attachment_name:TEXT NOT NULL DEFAULT ''", "messages:media_payload:BLOB", "messages:change_kind:TEXT NOT NULL DEFAULT ''",
			"messages:changed_at:INTEGER NOT NULL DEFAULT 0", "messages:timestamp_epoch:INTEGER", "messages:revision:INTEGER",
			"messages:mentioned_jids:TEXT NOT NULL DEFAULT '[]'", "messages:group_mentions:TEXT NOT NULL DEFAULT '[]'", "messages:mentions_everyone:INTEGER NOT NULL DEFAULT 0", "messages:own_reaction:TEXT NOT NULL DEFAULT ''", "messages:quote:TEXT NOT NULL DEFAULT ''",
		} {
			col := strings.SplitN(spec, ":", 3)
			var exists bool
			if r.scan(`SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)`, []any{col[0], col[1]}, &exists); !exists {
				r.exec(`ALTER TABLE ` + col[0] + ` ADD COLUMN ` + col[1] + ` ` + col[2])
			}
		}
		for _, tbl := range []string{"chats", "contacts"} {
			r.exec(`UPDATE ` + tbl + ` SET avatar = CASE WHEN avatar_id IS NOT NULL AND length(avatar_id)=32 AND avatar_id NOT GLOB '*[^0-9a-f]*' THEN '/api/avatars/' || avatar_id ELSE NULL END`)
		}
		r.exec(`CREATE TABLE IF NOT EXISTS reactions (chat_jid TEXT NOT NULL, target TEXT NOT NULL, reactor TEXT NOT NULL, emoji TEXT NOT NULL, timestamp_ms INTEGER NOT NULL, PRIMARY KEY(chat_jid,target,reactor)) WITHOUT ROWID; CREATE INDEX IF NOT EXISTS reactions_by_reactor ON reactions(reactor); INSERT OR IGNORE INTO reactions SELECT chat_jid,id,'',own_reaction,0 FROM messages WHERE own_reaction<>''`)
		r.do(backfillEpochs(tx))
		r.exec(`UPDATE messages SET revision = rowid WHERE revision IS NULL OR revision = 0; CREATE TABLE IF NOT EXISTS message_revision (singleton INTEGER PRIMARY KEY CHECK (singleton = 1), revision INTEGER NOT NULL); INSERT INTO message_revision (singleton, revision) SELECT 1, COALESCE(MAX(revision), 0) FROM messages WHERE true ON CONFLICT(singleton) DO UPDATE SET revision = MAX(message_revision.revision, excluded.revision);`)
		r.do(migrateReadBoundary(tx))
		r.exec(`DROP INDEX IF EXISTS messages_chat_newest_idx; CREATE INDEX IF NOT EXISTS messages_chat_newest_idx ON messages(chat_jid, timestamp_epoch DESC, id DESC); CREATE INDEX IF NOT EXISTS messages_unread_idx ON messages(chat_jid, timestamp_epoch, id) WHERE is_from_me = 0; CREATE INDEX IF NOT EXISTS messages_chat_revision_idx ON messages(chat_jid, revision); CREATE INDEX IF NOT EXISTS chat_participants_user_idx ON chat_participants(user_jid); CREATE UNIQUE INDEX IF NOT EXISTS jid_mappings_phone_jid_idx ON jid_mappings(phone_jid); INSERT INTO messages_fts(messages_fts) VALUES('rebuild'); CREATE TRIGGER messages_ai AFTER INSERT ON messages BEGIN INSERT INTO messages_fts(rowid, text) VALUES (new.rowid, new.text); END; CREATE TRIGGER messages_ad AFTER DELETE ON messages BEGIN INSERT INTO messages_fts(messages_fts, rowid, text) VALUES('delete', old.rowid, old.text); END; CREATE TRIGGER messages_au AFTER UPDATE ON messages BEGIN INSERT INTO messages_fts(messages_fts, rowid, text) VALUES('delete', old.rowid, old.text); INSERT INTO messages_fts(rowid, text) VALUES (new.rowid, new.text); END;`)
		if mappings, err := queryRows(context.Background(), tx, `SELECT lid_jid, phone_jid FROM jid_mappings m WHERE EXISTS (SELECT 1 FROM chat_participants p WHERE p.user_jid = m.lid_jid) OR EXISTS (SELECT 1 FROM participant_departures d WHERE d.user_jid = m.lid_jid)`,
			func(r *sql.Rows) ([2]string, error) { var m [2]string; return m, r.Scan(&m[0], &m[1]) }); err != nil {
			r.do(err)
		} else {
			for _, m := range mappings {
				r.do(mergeParticipantAlias(tx, m[0], m[1], ""))
			}
		}
		return r.err
	})
}

func backfillEpochs(tx *sql.Tx) error {
	r := sqlRun{tx: tx}
	for _, t := range [][3]string{{"messages", "timestamp", "timestamp_epoch"}, {"chats", "last_message_timestamp", "last_message_timestamp_epoch"}} {
		items, err := queryRows(context.Background(), tx, fmt.Sprintf(`SELECT rowid, %s FROM %s WHERE %s IS NULL AND %s IS NOT NULL AND %s != ''`, t[1], t[0], t[2], t[1], t[1]),
			func(r *sql.Rows) ([2]any, error) {
				var id int64
				var ts string
				return [2]any{id, ts}, r.Scan(&id, &ts)
			})
		if err != nil {
			return err
		}
		for _, item := range items {
			epoch, err := timestampEpoch(item[1].(string))
			if err != nil {
				return fmt.Errorf("migrate %s row %d timestamp: %w", t[0], item[0], err)
			}
			r.exec(fmt.Sprintf(`UPDATE %s SET %s = ? WHERE rowid = ?`, t[0], t[2]), epoch, item[0])
		}
	}
	return r.err
}

func migrateReadBoundary(tx *sql.Tx) error {
	r := sqlRun{tx: tx}
	var legacy, flags, through bool
	r.scan(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('chats') WHERE name='unread_count'), EXISTS(SELECT 1 FROM pragma_table_info('messages') WHERE name='unread'), EXISTS(SELECT 1 FROM pragma_table_info('chats') WHERE name='read_through_end')`, nil, &legacy, &flags, &through)
	r.exec(`CREATE TABLE IF NOT EXISTS receipt_settings (singleton INTEGER PRIMARY KEY CHECK(singleton=1), enabled INTEGER NOT NULL); INSERT OR IGNORE INTO receipt_settings VALUES(1,0); CREATE TABLE IF NOT EXISTS pending_reads (message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE, retry_at INTEGER NOT NULL DEFAULT 0);`)
	if legacy && r.err == nil {
		r.exec(`UPDATE chats SET initial_unread=MAX(0,COALESCE(unread_count,0))`)
		if flags {
			r.exec(`UPDATE chats SET (last_read_timestamp,last_read_message_id)=(SELECT timestamp_epoch,id FROM messages WHERE chat_jid=chats.jid AND is_from_me=0 AND (unread=0 OR status='read') ORDER BY timestamp_epoch DESC,id DESC LIMIT 1) WHERE EXISTS(SELECT 1 FROM messages WHERE chat_jid=chats.jid AND unread IS NOT NULL)`)
		}
		if r.err == nil {
			chats, err := queryStrings(context.Background(), tx, "SELECT jid FROM chats WHERE last_read_timestamp IS NULL")
			r.do(err)
			for _, chat := range chats {
				r.do(seedHistoryPosition(tx, chat, true))
			}
		}
		r.exec("ALTER TABLE chats DROP COLUMN unread_count")
	}
	if through {
		r.exec("ALTER TABLE chats DROP COLUMN read_through_end")
	}
	if flags {
		r.exec("DROP INDEX IF EXISTS messages_unread_idx; ALTER TABLE messages DROP COLUMN unread")
	}
	r.exec(`DROP VIEW IF EXISTS message_state; CREATE VIEW message_state AS SELECT m.*, (m.change_kind NOT IN ('delete','revoke') AND m.is_from_me=0 AND ` + afterBoundary + `) AS unread FROM messages m JOIN chats c ON c.jid=m.chat_jid`)
	return r.err
}

func seedHistoryPosition(tx *sql.Tx, chat string, migrating bool) error {
	var hint int
	var known bool
	if err := tx.QueryRow("SELECT COALESCE(initial_unread,0),last_read_timestamp IS NOT NULL FROM chats WHERE jid=?", chat).Scan(&hint, &known); err != nil {
		return err
	}
	q, args := `SELECT timestamp_epoch,id FROM messages WHERE chat_jid=? AND is_from_me=0 AND status='read'`, []any{chat}
	if !known {
		q += ` UNION ALL SELECT * FROM (SELECT timestamp_epoch,id FROM messages WHERE chat_jid=? AND is_from_me=0 ORDER BY timestamp_epoch DESC,id DESC LIMIT 1 OFFSET ?)`
		args = append(args, chat, hint)
	}
	var epoch int64
	var id string
	if err := tx.QueryRow(q+" ORDER BY timestamp_epoch DESC,id DESC LIMIT 1", args...).Scan(&epoch, &id); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if migrating {
		_, err := tx.Exec("UPDATE chats SET last_read_timestamp=?,last_read_message_id=?,initial_unread=NULL WHERE jid=?", epoch, id, chat)
		return err
	}
	return advanceBoundary(tx, chat, epoch, id, false)
}

func advanceBoundary(tx *sql.Tx, chat string, epoch int64, id string, queue bool) error {
	const affected = ` FROM message_state WHERE chat_jid=? AND unread=1 AND (timestamp_epoch,id)<=(?,?)`
	r := sqlRun{tx: tx}
	var count int
	if r.scan("SELECT COUNT(*)"+affected, []any{chat, epoch, id}, &count); count > 0 {
		if queue {
			r.exec("INSERT OR IGNORE INTO pending_reads(message_id) SELECT id"+affected+" AND (SELECT enabled FROM receipt_settings)", chat, epoch, id)
		}
		r.exec(`WITH changes AS MATERIALIZED (SELECT id, ROW_NUMBER() OVER (ORDER BY timestamp_epoch,id) AS position`+affected+`) UPDATE messages SET revision=?+changes.position FROM changes WHERE messages.id=changes.id`, chat, epoch, id, r.nextRev(count)-int64(count))
	}
	r.exec(`UPDATE chats SET last_read_timestamp=?,last_read_message_id=?,initial_unread=NULL WHERE jid=? AND (last_read_timestamp IS NULL OR (last_read_timestamp,last_read_message_id)<(?,?))`, epoch, id, chat, epoch, id)
	return r.err
}

func (s *UserDataStore) readThrough(chat string, ids []string, whole, queue bool) (int, error) {
	var count int
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		if whole || len(ids) > 0 {
			q, args := "SELECT timestamp_epoch,id FROM messages WHERE chat_jid=?", []any{chat}
			if !whole {
				q, args = q+" AND id IN ("+inPlaceholders(len(ids))+")", appendStrings(args, ids)
			}
			var epoch int64
			var id string
			if err := tx.QueryRow(q+" ORDER BY timestamp_epoch DESC,id DESC LIMIT 1", args...).Scan(&epoch, &id); err == nil {
				if err := advanceBoundary(tx, chat, epoch, id, queue); err != nil {
					return err
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return tx.QueryRow("SELECT "+unreadCountSQL+" FROM chats c WHERE jid=?", chat).Scan(&count)
	})
	return count, err
}

// --- Chat State, Pins, Archive, Read Receipts ---

func (s *UserDataStore) setAutoUnarchive(enabled bool, changed int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO archive_settings(id,auto_unarchive,changed) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET auto_unarchive=excluded.auto_unarchive,changed=excluded.changed WHERE excluded.changed>archive_settings.changed`, enabled, changed)
	return err
}
func (s *UserDataStore) applyChatState(jid types.JID, query string, args ...any) error {
	s.mu.Lock()
	id, err := s.canonicalDirectChatJIDLocked(jid.ToNonAD().String())
	var res sql.Result
	if err == nil {
		res, err = s.db.Exec(query, append([]any{id, jid.Server == types.GroupServer}, args...)...)
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "meta", ChatID: id})
	}
	return nil
}
func (s *UserDataStore) applyChatArchive(jid types.JID, archived bool, changed int64) error {
	changed = max(1, changed)
	return s.applyChatState(jid, `INSERT INTO chats(jid,is_group,is_archived,archive_changed_at,pin_changed_at) VALUES(?,?,?,?,CASE WHEN ? THEN ? ELSE 0 END)`+archiveConflict, archived, changed, archived, changed)
}
func (s *UserDataStore) applyChatPin(jid types.JID, pinned bool, changed int64) error {
	return s.applyChatState(jid, `INSERT INTO chats(jid,is_group,is_pinned,pin_changed_at) VALUES(?,?,?,?) ON CONFLICT(jid) DO UPDATE SET is_pinned=excluded.is_pinned,pin_changed_at=excluded.pin_changed_at WHERE excluded.pin_changed_at>chats.pin_changed_at`, pinned, max(changed, 1))
}
func (s *UserDataStore) getReceiptSettings() (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var enabled bool
	err := s.db.QueryRow("SELECT enabled FROM receipt_settings WHERE singleton=1").Scan(&enabled)
	return enabled, err
}
func (s *UserDataStore) cachedWAVersion(maxAge time.Duration) ([3]uint32, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var maj, min, pat uint32
	var fetched int64
	if err := s.db.QueryRow("SELECT major, minor, patch, fetched_at FROM wa_version WHERE singleton=1").Scan(&maj, &min, &pat, &fetched); err != nil {
		return [3]uint32{}, false
	}
	if time.Since(time.Unix(fetched, 0)) > maxAge {
		return [3]uint32{}, false
	}
	return [3]uint32{maj, min, pat}, true
}
func (s *UserDataStore) saveWAVersion(v [3]uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec("INSERT INTO wa_version(singleton,major,minor,patch,fetched_at) VALUES(1,?,?,?,?) ON CONFLICT(singleton) DO UPDATE SET major=excluded.major,minor=excluded.minor,patch=excluded.patch,fetched_at=excluded.fetched_at", v[0], v[1], v[2], time.Now().Unix())
}
func (s *UserDataStore) clearWAVersion() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec("DELETE FROM wa_version")
}
func (s *UserDataStore) setReceiptSettings(enabled bool) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE receipt_settings SET enabled=?", enabled); err != nil || enabled {
			return err
		}
		if s.receiptCancel != nil {
			s.receiptCancel()
		}
		_, err := tx.Exec("DELETE FROM pending_reads")
		return err
	})
}
func (s *UserDataStore) claimReads() (chat, sender string, ids []string, err error) {
	err = s.withTx(context.Background(), func(tx *sql.Tx) error {
		now := time.Now().Unix()
		const eligible = ` FROM pending_reads p JOIN messages m ON m.id=p.message_id WHERE p.retry_at<=? AND (SELECT enabled FROM receipt_settings)`
		r := sqlRun{tx: tx}
		if r.scan("SELECT chat_jid,sender_jid"+eligible+" LIMIT 1", []any{now}, &chat, &sender); r.err == nil {
			ids, r.err = queryStrings(context.Background(), tx, "SELECT m.id"+eligible+" AND chat_jid=? AND sender_jid=? LIMIT 100", now, chat, sender)
		}
		for _, id := range ids {
			r.exec("UPDATE pending_reads SET retry_at=? WHERE message_id=?", now+30, id)
		}
		return r.err
	})
	return
}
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
func (s *UserDataStore) setChatFlag(ctx context.Context, query string, val bool, chatID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, query, val, chatID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	} else {
		return err
	}
}

// --- Chats, Contacts & Group Metadata ---

func (s *UserDataStore) UpsertChat(chat Chat) error {
	var epoch *int64
	if chat.LastMessageTimestamp != "" {
		e, err := timestampEpoch(chat.LastMessageTimestamp)
		if err != nil {
			return err
		}
		epoch = &e
	}
	var snapshot any
	if chat.UnreadCountSet {
		snapshot = max(0, chat.UnreadCount)
	}
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		r := sqlRun{tx: tx}
		r.exec(
			`INSERT INTO chats (jid, name, last_message_id, last_message_text, last_message_timestamp, last_message_timestamp_epoch, last_message_sender, initial_unread, is_group, is_archived, is_starred, is_community, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(jid) DO UPDATE SET name=COALESCE(NULLIF(EXCLUDED.name, ''), name), last_message_id=COALESCE(NULLIF(EXCLUDED.last_message_id, ''), last_message_id), last_message_text=COALESCE(NULLIF(EXCLUDED.last_message_text, ''), last_message_text), last_message_timestamp=COALESCE(NULLIF(EXCLUDED.last_message_timestamp, ''), last_message_timestamp), last_message_timestamp_epoch=COALESCE(EXCLUDED.last_message_timestamp_epoch, last_message_timestamp_epoch), last_message_sender=COALESCE(NULLIF(EXCLUDED.last_message_sender, ''), last_message_sender), initial_unread=CASE WHEN ? AND chats.last_read_timestamp IS NULL AND chats.initial_unread IS NULL THEN EXCLUDED.initial_unread ELSE chats.initial_unread END, is_group=CASE WHEN EXCLUDED.is_group = 1 THEN 1 ELSE chats.is_group END, is_archived=CASE WHEN ? AND chats.archive_changed_at=0 THEN EXCLUDED.is_archived ELSE chats.is_archived END, is_starred=CASE WHEN ? THEN EXCLUDED.is_starred ELSE chats.is_starred END, is_community=CASE WHEN ? THEN EXCLUDED.is_community ELSE chats.is_community END, updated_at=EXCLUDED.updated_at`,
			chat.ID, chat.Name, chat.LastMessageID, chat.LastMessageText, chat.LastMessageTimestamp, epoch, chat.LastMessageSender, snapshot, chat.IsGroup, chat.IsArchived, chat.IsStarred, chat.IsCommunity, time.Now().Format(time.RFC3339), chat.UnreadCountSet, chat.IsArchivedSet, chat.IsStarredSet, chat.IsCommunitySet,
		)
		if chat.IsPinned {
			r.exec("UPDATE chats SET is_pinned=1, pin_changed_at=? WHERE jid=? AND pin_changed_at=0", max(chat.PinChangedAt, 1), chat.ID)
		}
		if chat.UnreadCountSet && r.err == nil {
			r.do(seedHistoryPosition(tx, chat.ID, false))
		}
		return r.err
	})
}

func groupMetadataUpdates(p GroupMetadataPatch) (sets []string, args []any) {
	add := func(expr string, v any) { sets, args = append(sets, expr), append(args, v) }
	for col, val := range map[string]*string{"description": p.Description, "created_at": p.CreatedAt, "parent_group_jid": p.ParentGroupJID, "linked_parent_jid": p.LinkedParentJID} {
		if val != nil {
			add(col+" = ?", *val)
		}
	}
	if p.OwnerJID != nil {
		expr := "owner_jid = ?"
		if p.OwnerJIDFallback {
			expr = "owner_jid = COALESCE(NULLIF(owner_jid, ''), ?)"
		}
		add(expr, *p.OwnerJID)
	}
	if p.DisappearingTimer != nil {
		add("disappearing_timer = ?", *p.DisappearingTimer)
	}
	for col, val := range map[string]*bool{
		"is_locked": p.IsLocked, "is_announce": p.IsAnnouncement, "is_ephemeral": p.IsEphemeral,
		"is_join_approval_required": p.IsJoinApprovalRequired, "is_default_subgroup": p.IsDefaultSubgroup,
		"is_suspended": p.IsSuspended, "is_deleted": p.IsDeleted,
	} {
		if val != nil {
			add(col+" = ?", *val)
		}
	}
	return
}
func (s *UserDataStore) UpsertGroupMetadata(chatJID string, p GroupMetadataPatch) error {
	sets, args := groupMetadataUpdates(p)
	if len(sets) == 0 {
		return nil
	}
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		r := sqlRun{tx: tx}
		r.exec(`INSERT INTO chats (jid, is_group, updated_at) VALUES (?, 1, ?) ON CONFLICT(jid) DO UPDATE SET is_group = 1`, chatJID, time.Now().Format(time.RFC3339))
		r.exec(`INSERT INTO group_metadata (chat_jid) VALUES (?) ON CONFLICT(chat_jid) DO NOTHING`, chatJID)
		r.exec(`UPDATE group_metadata SET `+strings.Join(sets, ", ")+` WHERE chat_jid = ?`, append(args, chatJID)...)
		return r.err
	})
}

func resolveChatContact(ctx context.Context, db chatReader, jid string) (User, bool, error) {
	var c User
	err := db.QueryRowContext(ctx, `SELECT jid, COALESCE(name,''), COALESCE(avatar,''), COALESCE(push_name,''), COALESCE(status,'') FROM contacts
		WHERE jid = ?1 OR (?1 LIKE '%@lid' AND jid = (SELECT phone_jid FROM jid_mappings WHERE lid_jid = ?1)) OR (?1 LIKE '%@s.whatsapp.net' AND jid = (SELECT lid_jid FROM jid_mappings WHERE phone_jid = ?1))
		ORDER BY CASE WHEN COALESCE(name,'') <> '' THEN 3 WHEN COALESCE(push_name,'') <> '' THEN 2 ELSE 1 END DESC, (jid = ?1) DESC LIMIT 1`, jid).Scan(&c.ID, &c.Name, &c.Avatar, &c.PushName, &c.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, false, nil
	}
	return c, err == nil, err
}

func contactDisplayName(contact User, fallbackJID string) string {
	return cmp.Or(contact.Name, contact.PushName, displayNameFromJID(fallbackJID))
}
func displayNameFromJID(jid string) string {
	if user, _, ok := strings.Cut(jid, "@"); ok && user != "" {
		return user
	}
	return cmp.Or(jid, "Unknown chat")
}
func phoneNumberFromJID(jid string) string {
	if user, server, ok := strings.Cut(jid, "@"); ok && server == "s.whatsapp.net" && user != "" {
		return user
	}
	return ""
}

func (s *UserDataStore) CanonicalDirectChatJID(jid string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.canonicalDirectChatJIDLocked(jid)
}

func (s *UserDataStore) canonicalDirectChatJIDLocked(jid string) (string, error) {
	if !strings.HasSuffix(jid, "@lid") {
		return jid, nil
	}
	var phone string
	if err := s.db.QueryRow(`SELECT phone_jid FROM jid_mappings WHERE lid_jid = ?`, jid).Scan(&phone); errors.Is(err, sql.ErrNoRows) {
		return jid, nil
	} else if err != nil {
		return "", err
	}
	return cmp.Or(phone, jid), nil
}

func (s *UserDataStore) UpsertJIDMapping(lidJID, phoneJID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error { return upsertJIDMappingTx(tx, lidJID, phoneJID, time.Now()) })
}

func upsertJIDMappingTx(tx *sql.Tx, lidJID, phoneJID string, start time.Time) error {
	r := sqlRun{tx: tx}
	r.exec(`DELETE FROM jid_mappings WHERE lid_jid <> ? AND phone_jid = ?`, lidJID, phoneJID)
	if r.affected(`INSERT INTO jid_mappings (lid_jid, phone_jid, updated_at) VALUES (?, ?, ?) ON CONFLICT(lid_jid) DO UPDATE SET phone_jid = excluded.phone_jid, updated_at = excluded.updated_at WHERE jid_mappings.phone_jid IS NOT excluded.phone_jid`, lidJID, phoneJID, start.Format(time.RFC3339)) > 0 && lidJID != "" && phoneJID != "" && lidJID != phoneJID {
		const pending = ` WHERE chat_jid=? AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.chat_jid=reactions.chat_jid AND m.id=reactions.target)`
		const pendingPins = ` WHERE chat_jid=? AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.chat_jid=message_pins.chat_jid AND m.id=message_pins.message_id)`
		r.exec(`INSERT INTO chats(jid,is_archived,archive_changed_at) SELECT ?,is_archived,archive_changed_at FROM chats WHERE jid=? AND archive_changed_at>0`+archiveConflict, phoneJID, lidJID)
		r.exec(`INSERT INTO chats(jid,is_pinned,pin_changed_at) SELECT ?,is_pinned,pin_changed_at FROM chats WHERE jid=? AND pin_changed_at>0 ON CONFLICT(jid) DO UPDATE SET is_pinned=excluded.is_pinned,pin_changed_at=excluded.pin_changed_at WHERE excluded.pin_changed_at>chats.pin_changed_at`, phoneJID, lidJID)
		r.exec("UPDATE chats SET is_pinned=0 WHERE jid=? AND is_pinned=1", lidJID)
		r.exec(`INSERT INTO pending_changes(chat,id,kind,at,data) SELECT ?,id,kind,at,data FROM pending_changes WHERE chat=?`+changeConflict, phoneJID, lidJID)
		r.exec("DELETE FROM pending_changes WHERE chat=?", lidJID)
		r.exec(`INSERT INTO reactions SELECT chat_jid,target,?,emoji,timestamp_ms FROM reactions WHERE reactor=?`+reactionConflict, phoneJID, lidJID)
		r.exec(`DELETE FROM reactions WHERE reactor=?`, lidJID)
		r.exec(`INSERT INTO reactions SELECT ?,target,reactor,emoji,timestamp_ms FROM reactions`+pending+reactionConflict, phoneJID, lidJID)
		r.exec(`DELETE FROM reactions`+pending, lidJID)
		r.exec(`INSERT INTO message_pins(chat_jid,message_id,changed,expires) SELECT ?,message_id,changed,expires FROM message_pins`+pendingPins+messagePinConflict, phoneJID, lidJID)
		r.exec(`DELETE FROM message_pins`+pendingPins, lidJID)
		if r.err == nil {
			r.do(applyPendingChanges(tx, phoneJID))
		}
	}
	if r.err == nil {
		r.do(mergeParticipantAlias(tx, lidJID, phoneJID, ""))
	}
	return r.err
}

func truncatePreview(s string, maxRunes int) string {
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

func (s *UserDataStore) queryChats(ctx context.Context, ids []string, participants bool) ([]Chat, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rxCols := `'', '[]'`
	if participants {
		rxCols = reactionColumns
	}
	nowMS := time.Now().UnixMilli()
	q := `SELECT c.jid, c.name, c.avatar,
		m.id, COALESCE(m.chat_jid,''), COALESCE(m.sender_jid,''), COALESCE(m.text,''), COALESCE(m.timestamp,''), COALESCE(m.status,''), COALESCE(m.media_type,''), COALESCE(m.is_from_me,0), COALESCE(m.mentioned_jids,''), COALESCE(m.group_mentions,'[]'), COALESCE(m.mentions_everyone,0), COALESCE(m.change_kind,''), ` + rxCols + `,
		` + unreadCountSQL + `, COALESCE(c.is_group,0),
		CASE WHEN COALESCE(c.is_group,0)=1 THEN (COALESCE(gm.is_deleted,0)=0 AND NOT EXISTS(SELECT 1 FROM cache_account ca JOIN participant_departures pd ON pd.chat_jid=c.jid WHERE ca.singleton=1 AND ca.jid<>'' AND (pd.user_jid=ca.jid OR pd.user_jid=(SELECT lid_jid FROM jid_mappings WHERE phone_jid=ca.jid) OR pd.user_jid=(SELECT phone_jid FROM jid_mappings WHERE lid_jid=ca.jid))) AND NOT ((COALESCE(gm.parent_group_jid,'')<>'' OR COALESCE(gm.linked_parent_jid,'')<>'') AND COALESCE(c.last_message_id,'')='' AND NOT EXISTS(SELECT 1 FROM messages msg WHERE msg.chat_jid=c.jid) AND NOT EXISTS(SELECT 1 FROM chat_participants cp WHERE cp.chat_jid=c.jid))) ELSE NULL END,
		COALESCE(c.is_archived,0), COALESCE(c.is_starred,0), COALESCE(c.is_community,0), c.is_pinned, c.pin_changed_at, COALESCE(c.is_muted,0), c.unread_reminder,
		EXISTS(SELECT 1 FROM message_pins mp LEFT JOIN messages pm ON pm.chat_jid=mp.chat_jid AND pm.id=mp.message_id WHERE mp.chat_jid=c.jid AND mp.expires>? AND COALESCE(pm.change_kind,'') NOT IN ('delete','revoke')),
		gm.chat_jid, gm.description, gm.owner_jid, gm.created_at, COALESCE(gm.is_locked,0), COALESCE(gm.is_announce,0), COALESCE(gm.is_ephemeral,0), gm.disappearing_timer, COALESCE(gm.is_join_approval_required,0), gm.parent_group_jid, gm.linked_parent_jid, COALESCE(gm.is_default_subgroup,0), COALESCE(gm.is_suspended,0), COALESCE(gm.is_deleted,0)
		FROM chats c LEFT JOIN messages m ON m.id = c.last_message_id AND m.chat_jid = c.jid LEFT JOIN group_metadata gm ON gm.chat_jid = c.jid
		WHERE c.jid <> ? AND ((c.pin_changed_at = 0 AND c.archive_changed_at = 0) OR c.is_pinned OR c.updated_at IS NOT NULL OR gm.chat_jid IS NOT NULL)`
	args := []any{nowMS, types.StatusBroadcastJID.String()}
	if len(ids) > 0 {
		q, args = q+" AND c.jid IN ("+inPlaceholders(len(ids))+")", appendStrings(args, ids)
	}
	chats, err := queryRows(ctx, tx, q+" ORDER BY c.is_pinned DESC, CASE WHEN c.is_pinned THEN c.pin_changed_at END DESC, CASE WHEN c.is_pinned THEN c.jid END, c.last_message_timestamp_epoch DESC", func(r *sql.Rows) (Chat, error) {
		c := Chat{CanSend: true}
		if participants {
			c.Participants = []User{}
		}
		var (
			lastID, gmID      *string
			lastMsg           Message
			lastMentions      string
			lastGroupMentions string
			gm                GroupMetadata
		)
		err := r.Scan(&c.ID, &c.Name, &c.Avatar,
			&lastID, &lastMsg.ChatJID, &lastMsg.SenderID, &lastMsg.Text, &lastMsg.Timestamp, &lastMsg.Status, &lastMsg.MediaType, &lastMsg.IsFromMe, &lastMentions, &lastGroupMentions, &lastMsg.MentionsEveryone, &lastMsg.Change, &lastMsg.OwnReaction, (*reactionList)(&lastMsg.Reactions),
			&c.UnreadCount, &c.IsGroup, &c.IsMember, &c.IsArchived, &c.IsStarred, &c.IsCommunity, &c.IsPinned, &c.PinChangedAt, &c.IsMuted, &c.UnreadReminder, &c.HasPins,
			&gmID, &gm.Description, &gm.OwnerJID, &gm.CreatedAt, &gm.IsLocked, &gm.IsAnnouncement, &gm.IsEphemeral, &gm.DisappearingTimer, &gm.IsJoinApprovalRequired, &gm.ParentGroupJID, &gm.LinkedParentJID, &gm.IsDefaultSubgroup, &gm.IsSuspended, &gm.IsDeleted)
		if lastID != nil {
			lastMsg.ID, lastMsg.MentionedJIDs, lastMsg.GroupMentions = *lastID, decodeMentionedJIDs(lastMentions), decodeGroupMentions(lastGroupMentions)
			if !participants {
				lastMsg.ChatJID = ""
				lastMsg.Reactions = nil
				if len(lastMsg.MentionedJIDs) == 0 && len(lastMsg.GroupMentions) == 0 {
					lastMsg.Text = truncatePreview(lastMsg.Text, 200)
				}
			}
			c.LastMessage = &lastMsg
		}
		c.IsFavorite = c.IsStarred
		if gmID != nil {
			c.IsAnnouncement, c.IsSuspended = gm.IsAnnouncement, gm.IsSuspended
			if participants {
				c.GroupMetadata = &gm
			}
		}
		return c, err
	}, args...)
	if err != nil {
		return nil, err
	}
	for i := range chats {
		if !chats[i].IsGroup {
			if contact, ok, err := resolveChatContact(ctx, tx, chats[i].ID); err == nil && ok {
				chats[i].Name = new(contactDisplayName(contact, chats[i].ID))
				if (chats[i].Avatar == nil || *chats[i].Avatar == "") && contact.Avatar != "" {
					chats[i].Avatar = new(contact.Avatar)
				}
			} else if chats[i].Name == nil || *chats[i].Name == "" {
				chats[i].Name = new(displayNameFromJID(chats[i].ID))
			}
		} else if participants {
			if members, err := queryParticipants(ctx, tx, chats[i].ID); err == nil {
				chats[i].Participants = members
			}
		}
	}
	return chats, nil
}

func slimUserAliases(u *User) {
	if u.PhoneJID == u.ID {
		u.PhoneJID = ""
		u.PhoneNumber = ""
	} else {
		u.PhoneNumber = phoneNumberFromJID(u.PhoneJID)
	}
	if u.LIDJID == u.ID {
		u.LIDJID = ""
	}
}

func queryParticipants(ctx context.Context, db chatReader, chatJID string) ([]User, error) {
	return queryRows(ctx, db, `SELECT p.user_jid,
		COALESCE(CASE WHEN p.user_jid LIKE '%@s.whatsapp.net' THEN p.user_jid END, lid_map.phone_jid, ''),
		COALESCE(CASE WHEN p.user_jid LIKE '%@lid' THEN p.user_jid END, phone_map.lid_jid, ''),
		COALESCE(NULLIF(c.name, ''), NULLIF(pc.name, ''), NULLIF(lc.name, ''), ''),
		COALESCE(NULLIF(c.avatar, ''), NULLIF(pc.avatar, ''), NULLIF(lc.avatar, ''), ''),
		COALESCE(NULLIF(c.push_name, ''), NULLIF(pc.push_name, ''), NULLIF(lc.push_name, ''), ''),
		COALESCE(NULLIF(c.status, ''), NULLIF(pc.status, ''), NULLIF(lc.status, ''), ''),
		COALESCE(NULLIF(c.name, ''), NULLIF(pc.name, ''), NULLIF(lc.name, '')) IS NOT NULL, p.rank
		FROM chat_participants p LEFT JOIN contacts c ON c.jid = p.user_jid
		LEFT JOIN jid_mappings lid_map ON lid_map.lid_jid = p.user_jid LEFT JOIN contacts pc ON pc.jid = lid_map.phone_jid
		LEFT JOIN jid_mappings phone_map ON phone_map.phone_jid = p.user_jid LEFT JOIN contacts lc ON lc.jid = phone_map.lid_jid
		WHERE p.chat_jid = ? ORDER BY p.rank DESC, COALESCE(NULLIF(c.name, ''), NULLIF(pc.name, ''), NULLIF(lc.name, ''), NULLIF(c.push_name, ''), NULLIF(pc.push_name, ''), NULLIF(lc.push_name, ''), p.user_jid)`,
		func(r *sql.Rows) (User, error) {
			var p User
			var rank int
			err := r.Scan(&p.ID, &p.PhoneJID, &p.LIDJID, &p.Name, &p.Avatar, &p.PushName, &p.Status, &p.IsSaved, &rank)
			p.Rank = &rank
			phone := phoneNumberFromJID(p.PhoneJID)
			p.Name = cmp.Or(p.Name, p.PushName, phone, displayNameFromJID(p.ID))
			slimUserAliases(&p)
			return p, err
		}, chatJID)
}

func (s *UserDataStore) UpsertContact(c User) error {
	_, err := s.upsertContactChanged(c)
	return err
}

func (s *UserDataStore) upsertContactChanged(c User) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`INSERT INTO contacts (jid, name, push_name, status) VALUES (?, ?, ?, ?) ON CONFLICT(jid) DO UPDATE SET name=COALESCE(NULLIF(EXCLUDED.name, ''), name), push_name=COALESCE(NULLIF(EXCLUDED.push_name, ''), push_name), status=COALESCE(NULLIF(EXCLUDED.status, ''), status) WHERE (EXCLUDED.name <> '' AND name IS NOT EXCLUDED.name) OR (EXCLUDED.push_name <> '' AND push_name IS NOT EXCLUDED.push_name) OR (EXCLUDED.status <> '' AND status IS NOT EXCLUDED.status)`, c.ID, c.Name, c.PushName, c.Status)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *UserDataStore) GetContacts() ([]User, error) {
	return s.GetContactsByID(nil)
}

func (s *UserDataStore) GetContactsByID(ids []string) ([]User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	q := `SELECT c.jid, COALESCE(c.name,''), COALESCE(c.avatar,''), COALESCE(c.push_name,''), COALESCE(c.status,''),
		COALESCE(CASE WHEN c.jid LIKE '%@s.whatsapp.net' THEN c.jid END, lid_map.phone_jid, phone_map.phone_jid, ''),
		COALESCE(CASE WHEN c.jid LIKE '%@lid' THEN c.jid END, phone_map.lid_jid, '')
		FROM contacts c LEFT JOIN jid_mappings lid_map ON lid_map.lid_jid = c.jid LEFT JOIN jid_mappings phone_map ON phone_map.phone_jid = c.jid`
	var args []any
	if len(ids) > 0 {
		ph := inPlaceholders(len(ids))
		q += ` WHERE c.jid IN (` + ph + `) OR lid_map.phone_jid IN (` + ph + `) OR phone_map.lid_jid IN (` + ph + `)`
		args = appendStrings(appendStrings(appendStrings(args, ids), ids), ids)
	}
	return queryRows(context.Background(), s.db, q,
		func(r *sql.Rows) (User, error) {
			var u User
			err := r.Scan(&u.ID, &u.Name, &u.Avatar, &u.PushName, &u.Status, &u.PhoneJID, &u.LIDJID)
			slimUserAliases(&u)
			return u, err
		}, args...)
}

// --- Participants ---

type participantSource int

const (
	participantLive participantSource = iota
	participantHistory
	participantSnapshot
	participantRoleChange
)

type participantWrite struct {
	source           participantSource
	remove           bool
	snapshotRevision *int64
}
type rosterMember struct {
	jid       types.JID
	lid, name string
	rank      int
}
type rosterStats struct {
	batches, unchanged, failed int
	wait, maxWait              time.Duration
}

func normalizeParticipantJID(raw string) (string, error) {
	jid, err := types.ParseJID(raw)
	if err != nil {
		return "", err
	}
	if jid = jid.ToNonAD(); jid.Server == types.LegacyUserServer {
		jid.Server = types.DefaultUserServer
	}
	if jid.User == "" || (jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer) {
		return "", fmt.Errorf("invalid participant JID %q", raw)
	}
	return jid.String(), nil
}

func normalizedParticipantMapping(lid, phone string) (string, string, bool) {
	lid, lidErr := normalizeParticipantJID(lid)
	phone, phoneErr := normalizeParticipantJID(phone)
	return lid, phone, lidErr == nil && phoneErr == nil &&
		strings.HasSuffix(lid, "@"+types.HiddenUserServer) && strings.HasSuffix(phone, "@"+types.DefaultUserServer)
}

func mergeParticipantAlias(tx *sql.Tx, lid, phone, group string) error {
	lid, phone, valid := normalizedParticipantMapping(lid, phone)
	if !valid {
		return nil
	}
	r := sqlRun{tx: tx}
	r.exec(`INSERT INTO participant_departures (chat_jid, user_jid, revision) SELECT chat_jid, ?, revision FROM participant_departures WHERE user_jid = ? AND (? = '' OR chat_jid = ?) ON CONFLICT(chat_jid, user_jid) DO UPDATE SET revision = MAX(participant_departures.revision, excluded.revision)`, phone, lid, group, group)
	r.exec(`DELETE FROM participant_departures WHERE user_jid = ? AND (? = '' OR chat_jid = ?)`, lid, group, group)
	r.exec(`INSERT INTO contacts (jid) SELECT ? WHERE EXISTS (SELECT 1 FROM chat_participants WHERE user_jid = ? AND (? = '' OR chat_jid = ?)) ON CONFLICT(jid) DO NOTHING`, phone, lid, group, group)
	r.exec(`INSERT INTO chat_participants (chat_jid, user_jid, rank, updated_at) SELECT chat_jid, ?, rank, updated_at FROM chat_participants WHERE user_jid = ? AND (? = '' OR chat_jid = ?) ON CONFLICT(chat_jid, user_jid) DO UPDATE SET rank = MAX(chat_participants.rank, excluded.rank), updated_at = MAX(chat_participants.updated_at, excluded.updated_at)`, phone, lid, group, group)
	r.exec(`DELETE FROM chat_participants WHERE user_jid = ? AND (? = '' OR chat_jid = ?)`, lid, group, group)
	r.exec(`DELETE FROM chat_participants WHERE user_jid = ? AND (? = '' OR chat_jid = ?) AND EXISTS (SELECT 1 FROM participant_departures d WHERE d.chat_jid = chat_participants.chat_jid AND d.user_jid = chat_participants.user_jid)`, phone, group, group)
	return r.err
}

func (s *UserDataStore) participantRevision() (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var rev int64
	return rev, s.db.QueryRow(`SELECT revision FROM participant_revision WHERE singleton = 1`).Scan(&rev)
}

func (s *UserDataStore) writeParticipant(chatJID, raw string, rank int, write participantWrite) error {
	group, err := types.ParseJID(chatJID)
	if err != nil || group.User == "" || group.Server != types.GroupServer {
		return fmt.Errorf("invalid participant group %q", chatJID)
	}
	user, err := normalizeParticipantJID(raw)
	if err != nil {
		return err
	}
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		return writeParticipantTx(tx, group.ToNonAD().String(), user, rank, write)
	})
}

func writeParticipantTx(tx *sql.Tx, chatJID, user string, rank int, write participantWrite) error {
	var lid, phone string
	if tx.QueryRow(`SELECT lid_jid, phone_jid FROM jid_mappings WHERE lid_jid = ? OR phone_jid = ?`, user, user).Scan(&lid, &phone) == nil {
		if mappedLID, mappedPhone, valid := normalizedParticipantMapping(lid, phone); valid {
			if err := mergeParticipantAlias(tx, mappedLID, mappedPhone, chatJID); err != nil {
				return err
			}
			user = mappedPhone
		}
	}
	r := sqlRun{tx: tx}
	if write.remove {
		var rev int64
		r.scan(`UPDATE participant_revision SET revision = revision + 1 WHERE singleton = 1 RETURNING revision`, nil, &rev)
		r.exec(`INSERT INTO participant_departures (chat_jid, user_jid, revision) VALUES (?, ?, ?) ON CONFLICT(chat_jid, user_jid) DO UPDATE SET revision = excluded.revision`, chatJID, user, rev)
		r.exec(`DELETE FROM chat_participants WHERE chat_jid = ? AND user_jid = ?`, chatJID, user)
		return r.err
	}
	var depRev int64
	if depErr := tx.QueryRow(`SELECT revision FROM participant_departures WHERE chat_jid = ? AND user_jid = ?`, chatJID, user).Scan(&depRev); depErr != nil && depErr != sql.ErrNoRows {
		return depErr
	} else if depErr == nil && (write.source == participantHistory || write.source == participantRoleChange ||
		(write.source == participantSnapshot && (write.snapshotRevision == nil || depRev > *write.snapshotRevision))) {
		return nil
	}
	conflict := `DO UPDATE SET rank = excluded.rank, updated_at = excluded.updated_at WHERE chat_participants.rank IS NOT excluded.rank`
	if write.source == participantHistory {
		conflict = `DO NOTHING`
	}
	r.exec(`DELETE FROM participant_departures WHERE chat_jid = ? AND user_jid = ?`, chatJID, user)
	r.exec(`INSERT INTO contacts (jid) VALUES (?) ON CONFLICT(jid) DO NOTHING`, user)
	r.exec(`INSERT INTO chat_participants (chat_jid, user_jid, rank, updated_at) VALUES (?, ?, ?, ?) ON CONFLICT(chat_jid, user_jid) `+conflict, chatJID, user, rank, time.Now().UTC().Format(time.RFC3339Nano))
	return r.err
}

func (s *UserDataStore) writeRosterBatch(chat string, batch []rosterMember, revision *int64, started time.Time, stats *rosterStats) (int, error) {
	var unchanged int
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		wait := time.Since(started)
		stats.wait, stats.maxWait = stats.wait+wait, max(stats.maxWait, wait)
		same, err := tx.Prepare(`SELECT 1 FROM chat_participants p JOIN contacts c ON c.jid=p.user_jid LEFT JOIN jid_mappings m ON m.phone_jid=p.user_jid
			WHERE p.chat_jid=?1 AND p.user_jid=?2 AND p.rank=?3 AND (?4='' OR c.push_name=?4) AND (?5='' OR m.lid_jid=?5)
			  AND NOT EXISTS (SELECT 1 FROM jid_mappings WHERE lid_jid=?2) AND NOT EXISTS (SELECT 1 FROM participant_departures WHERE user_jid=?2 AND chat_jid=?1)
			  AND NOT EXISTS (SELECT 1 FROM participant_departures WHERE user_jid=m.lid_jid) AND NOT EXISTS (SELECT 1 FROM chat_participants WHERE user_jid=m.lid_jid)`)
		if err != nil {
			return err
		}
		defer same.Close()
		r := sqlRun{tx: tx}
		for _, m := range batch {
			user := m.jid.String()
			var match int
			if err := same.QueryRow(chat, user, m.rank, m.name, m.lid).Scan(&match); err == nil {
				unchanged++
				continue
			} else if err != sql.ErrNoRows {
				return err
			}
			r.exec(`INSERT INTO contacts(jid,push_name) VALUES(?,?) ON CONFLICT(jid) DO UPDATE SET push_name=excluded.push_name WHERE excluded.push_name<>'' AND contacts.push_name IS NOT excluded.push_name`, user, m.name)
			if m.lid != "" && r.err == nil {
				r.do(upsertJIDMappingTx(tx, m.lid, user, time.Now()))
			}
			if r.err == nil {
				r.do(writeParticipantTx(tx, chat, user, m.rank, participantWrite{source: participantSnapshot, snapshotRevision: revision}))
			}
			if r.err != nil {
				return r.err
			}
		}
		return nil
	})
	return unchanged, err
}

// --- Messages & Search ---

type preparedMsg struct {
	m             Message
	epoch         int64
	mentions      string
	groupMentions string
}

func prepareMessage(m Message) (preparedMsg, error) {
	epoch, err := timestampEpoch(m.Timestamp)
	if err != nil {
		return preparedMsg{}, err
	}
	mentionsBytes := []byte("[]")
	if len(m.MentionedJIDs) > 0 {
		var err error
		if mentionsBytes, err = json.Marshal(m.MentionedJIDs); err != nil {
			return preparedMsg{}, err
		}
	}
	mentions := string(mentionsBytes)
	groupMentions, err := encodeGroupMentions(m.GroupMentions)
	return preparedMsg{m, epoch, string(mentions), groupMentions}, err
}
func updateChatLastMessage(r *sqlRun, msg Message, epoch int64, op string) {
	r.exec(`UPDATE chats SET last_message_id=?, last_message_text=?, last_message_timestamp=?, last_message_sender=?, last_message_timestamp_epoch=?, is_group=?, updated_at=? WHERE jid=? AND (last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch `+op+` ?)`,
		msg.ID, msg.Text, msg.Timestamp, msg.SenderID, epoch, strings.HasSuffix(msg.ChatJID, "@g.us"), time.Now().Format(time.RFC3339), msg.ChatJID, epoch)
}

func (s *UserDataStore) insertMessageContext(ctx context.Context, msg Message, live bool) (bool, error) {
	waiting := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	logSlowSyncWait("message_store", time.Since(waiting))
	return s.insertMessageLocked(ctx, msg, live, false)
}
func (s *UserDataStore) insertMessageLocked(ctx context.Context, msg Message, live, outgoing bool) (bool, error) {
	p, err := prepareMessage(msg)
	if err != nil {
		return false, err
	}
	var inserted bool
	err = s.execTx(ctx, func(tx *sql.Tx) error {
		r := sqlRun{tx: tx, ctx: ctx}
		r.exec(`INSERT INTO chats (jid, is_group, updated_at) VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, msg.ChatJID, strings.HasSuffix(msg.ChatJID, "@g.us"), time.Now().Format(time.RFC3339))
		if inserted = r.affected(insertMsgSQL, msg.ID, msg.ChatJID, msg.SenderID, msg.Text, msg.Timestamp, p.epoch, msg.Status, msg.MediaType, msg.IsFromMe, p.mentions, p.groupMentions, msg.MentionsEveryone, msg.AttachmentName, msg.MediaPayload, msg.Quote.encode(), 0) > 0; !inserted && outgoing && r.err == nil {
			r.do(advanceOutgoingStatus(ctx, tx, msg.ID, msg.Status))
		}
		if inserted && r.err == nil {
			r.exec(`UPDATE messages SET revision = ? WHERE id = ?`, r.nextRev(1), msg.ID)
			updateChatLastMessage(&r, msg, p.epoch, "<=")
			if live && !msg.IsFromMe {
				r.exec(`UPDATE chats SET is_archived=0,archive_changed_at=? WHERE jid=? AND is_archived=1 AND archive_changed_at<? AND last_message_timestamp_epoch=? AND (SELECT auto_unarchive FROM archive_settings WHERE id=1)=1`, p.epoch/1e6, msg.ChatJID, p.epoch/1e6, p.epoch)
			}
		}
		if (inserted || outgoing) && r.err == nil {
			switch {
			case outgoing || (live && msg.IsFromMe) || (!msg.IsFromMe && msg.Status == "read"):
				r.do(advanceBoundary(tx, msg.ChatJID, p.epoch, msg.ID, outgoing))
			case !live:
				r.do(seedHistoryPosition(tx, msg.ChatJID, false))
			default:
				r.exec("UPDATE chats SET initial_unread=COALESCE(initial_unread,0)+1 WHERE jid=? AND last_read_timestamp IS NULL", msg.ChatJID)
			}
		}
		if r.err == nil {
			r.do(applyPendingChanges(tx, msg.ChatJID))
		}
		return r.err
	})
	return inserted, err
}

func (s *UserDataStore) InsertHistoryMessagesContext(ctx context.Context, messages []Message, senderPushNames map[string]string) (int, error) {
	if len(messages) == 0 {
		return 0, nil
	}
	prepared := make([]preparedMsg, 0, len(messages))
	for _, m := range messages {
		p, err := prepareMessage(m)
		if err != nil {
			return 0, err
		}
		prepared = append(prepared, p)
	}
	var inserted int
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		chatJID, r := messages[0].ChatJID, sqlRun{tx: tx, ctx: ctx}
		r.exec(`INSERT INTO chats (jid, is_group, updated_at) VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`, chatJID, strings.HasSuffix(chatJID, "@g.us"), time.Now().Format(time.RFC3339))
		for jid, pushName := range senderPushNames {
			r.exec(`INSERT INTO contacts (jid, push_name) VALUES (?, ?) ON CONFLICT(jid) DO UPDATE SET push_name=COALESCE(NULLIF(EXCLUDED.push_name, ''), push_name)`, jid, pushName)
		}
		firstRev := r.nextRev(len(prepared)) - int64(len(prepared)) + 1
		var latest *preparedMsg
		var backfills []int
		for i := range prepared {
			item := &prepared[i]
			m := item.m
			if m.ChatJID != chatJID {
				return fmt.Errorf("history message chat %q does not match conversation %q", m.ChatJID, chatJID)
			}
			if r.affected(insertMsgSQL, m.ID, chatJID, m.SenderID, m.Text, m.Timestamp, item.epoch, m.Status, m.MediaType, m.IsFromMe, item.mentions, item.groupMentions, m.MentionsEveryone, m.AttachmentName, m.MediaPayload, m.Quote.encode(), firstRev+int64(i)) == 0 {
				if r.err != nil {
					return r.err
				}
				if m.Quote != nil || len(m.MentionedJIDs) > 0 || len(m.GroupMentions) > 0 || m.MentionsEveryone {
					backfills = append(backfills, i)
				}
				continue
			}
			inserted++
			if latest == nil || item.epoch >= latest.epoch {
				latest = item
			}
		}
		if inserted > 0 && r.err == nil {
			r.do(seedHistoryPosition(tx, chatJID, false))
		}
		for _, i := range backfills {
			item := prepared[i]
			if item.m.Quote != nil {
				r.exec(`UPDATE messages SET quote=?,revision=? WHERE chat_jid=? AND id=? AND quote='' AND change_kind IN ('','edit')`, item.m.Quote.encode(), firstRev+int64(i), chatJID, item.m.ID)
			}
			if len(item.m.MentionedJIDs) > 0 || len(item.m.GroupMentions) > 0 || item.m.MentionsEveryone {
				r.exec(`UPDATE messages SET
					mentioned_jids=CASE WHEN mentioned_jids IN ('','[]','null') AND ?1<>'[]' THEN ?1 ELSE mentioned_jids END,
					group_mentions=CASE WHEN group_mentions IN ('','[]','null') AND ?2<>'[]' THEN ?2 ELSE group_mentions END,
					mentions_everyone=CASE WHEN mentions_everyone=0 AND ?3=1 THEN 1 ELSE mentions_everyone END,
					revision=?4
					WHERE chat_jid=?5 AND id=?6 AND change_kind='' AND ((mentioned_jids IN ('','[]','null') AND ?1<>'[]') OR (group_mentions IN ('','[]','null') AND ?2<>'[]') OR (mentions_everyone=0 AND ?3=1))`,
					item.mentions, item.groupMentions, item.m.MentionsEveryone, firstRev+int64(i), chatJID, item.m.ID)
			}
		}
		if latest != nil {
			updateChatLastMessage(&r, latest.m, latest.epoch, "<")
		}
		if r.err == nil {
			r.do(applyPendingChanges(tx, chatJID))
		}
		return r.err
	})
	return inserted, err
}

func (s *UserDataStore) MarkChatRead(chatJID string, messageIDs []string) (int, error) {
	return s.readThrough(chatJID, messageIDs, false, false)
}

func (s *UserDataStore) GetMessagesContext(ctx context.Context, chatJID string, limit int, before, after *messageCursor) ([]Message, bool, int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.getMessagesLocked(ctx, chatJID, limit, before, after)
}

func (s *UserDataStore) getMessagesLocked(ctx context.Context, chatJID string, limit int, before, after *messageCursor) ([]Message, bool, int64, error) {
	var latestRev int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM messages WHERE chat_jid = ?`, chatJID).Scan(&latestRev); err != nil {
		return nil, false, 0, err
	}
	where, orderBy, reverse, args := "", ` ORDER BY timestamp_epoch DESC, id DESC`, true, []any(nil)
	if after == nil || after.Mode != "after" {
		where += " AND change_kind!='delete'"
	}
	switch {
	case before != nil:
		where, args = where+` AND (timestamp_epoch < ? OR (timestamp_epoch = ? AND id < ?))`, append(args, before.TimestampEpoch, before.TimestampEpoch, before.ID)
	case after != nil && after.Mode == "after":
		where, orderBy, reverse, args = where+` AND revision > ?`, ` ORDER BY revision ASC`, false, append(args, after.Revision)
	case after != nil && after.Mode == "afterTime":
		where, orderBy, reverse, args = where+` AND (timestamp_epoch > ? OR (timestamp_epoch = ? AND id > ?))`, ` ORDER BY timestamp_epoch ASC, id ASC`, false, append(args, after.TimestampEpoch, after.TimestampEpoch, after.ID)
	}
	msgs, hasMore, err := s.queryMessageSlice(ctx, chatJID, where, orderBy, limit, reverse, args...)
	return msgs, hasMore, latestRev, err
}

func (s *UserDataStore) messageWindow(ctx context.Context, chat string, limit int, anchor string) ([]Message, bool, bool, int64, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var anchorID string
	var epoch, latestRev int64
	if anchor == "oldestUnread" {
		if err := s.db.QueryRowContext(ctx, `SELECT id, timestamp_epoch FROM message_state WHERE chat_jid = ? AND unread = 1 ORDER BY timestamp_epoch ASC, id ASC LIMIT 1`, chat).Scan(&anchorID, &epoch); errors.Is(err, sql.ErrNoRows) {
			msgs, hasMore, rev, err := s.getMessagesLocked(ctx, chat, limit, nil, nil)
			return msgs, hasMore, false, rev, "", err
		} else if err != nil {
			return nil, false, false, 0, "", err
		}
	} else {
		anchorID = strings.TrimPrefix(anchor, "message:")
		if err := s.db.QueryRowContext(ctx, "SELECT timestamp_epoch FROM messages WHERE chat_jid=? AND id=? AND change_kind!='delete'", chat, anchorID).Scan(&epoch); err != nil {
			return nil, false, false, 0, "", err
		}
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM messages WHERE chat_jid = ?`, chat).Scan(&latestRev); err != nil {
		return nil, false, false, 0, "", err
	}
	half := limit / 2
	older, hasOlder, err := s.queryMessageSlice(ctx, chat, ` AND change_kind!='delete' AND (timestamp_epoch < ? OR (timestamp_epoch = ? AND id < ?))`, ` ORDER BY timestamp_epoch DESC, id DESC`, half, true, epoch, epoch, anchorID)
	if err != nil {
		return nil, false, false, 0, "", err
	}
	newer, hasNewer, err := s.queryMessageSlice(ctx, chat, ` AND change_kind!='delete' AND (timestamp_epoch > ? OR (timestamp_epoch = ? AND id >= ?))`, ` ORDER BY timestamp_epoch ASC, id ASC`, limit-half, false, epoch, epoch, anchorID)
	return append(older, newer...), hasOlder, hasNewer, latestRev, anchorID, err
}

func (s *UserDataStore) queryMessageSlice(ctx context.Context, chatJID, where, orderBy string, limit int, reverse bool, extraArgs ...any) ([]Message, bool, error) {
	if limit <= 0 {
		return []Message{}, false, nil
	}
	msgs, err := queryRows(ctx, s.db, messageSelect+where+orderBy+` LIMIT ?`, func(r *sql.Rows) (Message, error) {
		m := Message{ChatJID: chatJID}
		var mentions, groupMentions, quote string
		err := r.Scan(&m.ID, &m.SenderID, &m.Text, &m.Timestamp, &m.Status, &m.MediaType, &m.IsFromMe, &mentions, &groupMentions, &m.MentionsEveryone, &quote, &m.Revision, &m.Unread, &m.Change, &m.AttachmentName, &m.OwnReaction, (*reactionList)(&m.Reactions))
		if q := new(Quote); quote != "" && json.Unmarshal([]byte(quote), q) == nil && q.ID != "" {
			m.Quote = q
		}
		m.MentionedJIDs = decodeMentionedJIDs(mentions)
		m.GroupMentions = decodeGroupMentions(groupMentions)
		return m, err
	}, append(append([]any{chatJID}, extraArgs...), limit+1)...)
	if err != nil {
		return nil, false, err
	}
	hasMore := len(msgs) > limit
	if hasMore {
		msgs = msgs[:limit]
	}
	if reverse {
		slices.Reverse(msgs)
	}
	return msgs, hasMore, nil
}

func (s *UserDataStore) SearchMessages(ctx context.Context, f messageSearch) ([]Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	q, args := `SELECT m.id,m.chat_jid,m.sender_jid,coalesce(m.text,''),m.timestamp,m.status,coalesce(m.media_type,''),m.is_from_me,coalesce(m.attachment_name,'') FROM messages m`, []any(nil)
	if f.expression != "" {
		q += ` JOIN messages_fts ON messages_fts.rowid=m.rowid`
	}
	q += ` WHERE m.chat_jid!='status@broadcast' AND m.change_kind IN ('','edit')`
	for _, cond := range []struct {
		ok  bool
		sql string
		arg any
	}{
		{f.expression != "", "messages_fts MATCH ?", f.expression}, {f.chat != "", "m.chat_jid=?", f.chat},
		{f.media != "", "m.media_type=?", f.media}, {f.after != nil, "m.timestamp_epoch>=?", f.after}, {f.before != nil, "m.timestamp_epoch<?", f.before},
	} {
		if cond.ok {
			if p, ok := cond.arg.(*int64); ok {
				cond.arg = *p
			}
			q, args = q+" AND "+cond.sql, append(args, cond.arg)
		}
	}
	if len(f.senders) > 0 {
		if f.senders[0] == "me" {
			q += " AND m.is_from_me=1"
		} else {
			q, args = q+" AND m.sender_jid IN ("+inPlaceholders(len(f.senders))+")", appendStrings(args, f.senders)
		}
	}
	return queryRows(ctx, s.db, q+" ORDER BY m.timestamp_epoch DESC,m.id DESC LIMIT ? OFFSET ?", func(r *sql.Rows) (Message, error) {
		var m Message
		return m, r.Scan(&m.ID, &m.ChatJID, &m.SenderID, &m.Text, &m.Timestamp, &m.Status, &m.MediaType, &m.IsFromMe, &m.AttachmentName)
	}, append(args, f.limit, f.offset)...)
}

func advanceOutgoingStatus(ctx context.Context, tx *sql.Tx, id, status string) error {
	r := sqlRun{tx: tx, ctx: ctx}
	if r.affected(`UPDATE messages SET status = ? WHERE id = ? AND is_from_me = 1 AND (status = 'pending' OR (status = 'sent' AND ? IN ('delivered', 'read')) OR (status = 'delivered' AND ? = 'read'))`, status, id, status, status) > 0 {
		r.exec(`UPDATE messages SET revision = ? WHERE id = ?`, r.nextRev(1), id)
	}
	return r.err
}
func (s *UserDataStore) UpdateMessageStatusContext(ctx context.Context, ids []string, status string) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if err := advanceOutgoingStatus(ctx, tx, id, status); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- Avatars & Notifications DB ---

func (s *UserDataStore) MissingAvatarCandidatesPrioritized(limit int) ([]avatarCandidate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return queryRows(context.Background(), s.db, `
		WITH recent_chats AS (SELECT jid, is_group, ROW_NUMBER() OVER (ORDER BY last_message_timestamp_epoch DESC) AS recent_rank FROM chats WHERE last_message_timestamp_epoch IS NOT NULL ORDER BY last_message_timestamp_epoch DESC LIMIT ?),
		recent_targets AS (SELECT jid, recent_rank FROM recent_chats UNION ALL SELECT p.user_jid, rc.recent_rank FROM recent_chats rc JOIN chat_participants p ON p.chat_jid = rc.jid WHERE rc.is_group = 1 UNION ALL SELECT ct.jid, rc.recent_rank FROM recent_chats rc JOIN jid_mappings m ON m.lid_jid = rc.jid OR m.phone_jid = rc.jid JOIN contacts ct ON ct.jid = m.lid_jid OR ct.jid = m.phone_jid),
		prioritized AS (SELECT jid, MIN(recent_rank) AS recent_rank FROM recent_targets GROUP BY jid),
		candidates AS (SELECT jid FROM contacts WHERE COALESCE(avatar_id, '') = '' AND COALESCE(avatar_status, '') NOT IN ('removed', 'unavailable') UNION SELECT jid FROM chats WHERE is_group = 1 AND COALESCE(avatar_id, '') = '' AND COALESCE(avatar_status, '') NOT IN ('removed', 'unavailable'))
		SELECT c.jid, p.recent_rank IS NOT NULL AS is_recent FROM candidates c LEFT JOIN prioritized p ON p.jid = c.jid ORDER BY is_recent DESC, p.recent_rank ASC, c.jid ASC`,
		func(r *sql.Rows) (avatarCandidate, error) { var c avatarCandidate; return c, r.Scan(&c.jid, &c.recent) }, limit)
}
func (s *UserDataStore) AvatarMetadataContext(ctx context.Context, jid string, group bool) (assetID, picID string, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err = s.db.QueryRowContext(ctx, `SELECT COALESCE(avatar_id,''), COALESCE(avatar_picture_id,'') FROM `+avatarTable(group)+` WHERE jid = ?`, jid).Scan(&assetID, &picID); errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return
}
func (s *UserDataStore) SaveAvatarContext(ctx context.Context, jid, assetID, picID string, group bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO `+avatarTable(group)+` (jid, avatar, avatar_id, avatar_picture_id, avatar_status, avatar_updated_at) VALUES (?, ?, ?, ?, 'ready', ?) ON CONFLICT(jid) DO UPDATE SET avatar=excluded.avatar, avatar_id=excluded.avatar_id, avatar_picture_id=excluded.avatar_picture_id, avatar_status='ready', avatar_updated_at=excluded.avatar_updated_at`, jid, "/api/avatars/"+assetID, assetID, picID, time.Now().UTC().Format(time.RFC3339))
	return err
}
func (s *UserDataStore) ClearAvatarContext(ctx context.Context, jid string, group bool) (string, error) {
	return s.setAvatarStatusContext(ctx, jid, group, "removed")
}
func (s *UserDataStore) setAvatarStatusContext(ctx context.Context, jid string, group bool, status string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := avatarTable(group)
	var oldID string
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(avatar_id,'') FROM `+table+` WHERE jid = ?`, jid).Scan(&oldID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET avatar=NULL, avatar_id=NULL, avatar_picture_id=NULL, avatar_status=?, avatar_updated_at=? WHERE jid=?`, status, time.Now().UTC().Format(time.RFC3339), jid)
	return oldID, err
}
func (s *UserDataStore) GetMessageNotification(ctx context.Context, chatID, messageID string) (messageNotification, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n messageNotification
	var isGroup bool
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(c.name, ''), NULLIF(contact.name, ''), NULLIF(contact.push_name, ''), c.jid), COALESCE(m.text, ''), `+unreadCountSQL+`, COALESCE(c.is_group, 0) FROM chats c JOIN message_state m ON m.chat_jid = c.jid AND m.id = ? LEFT JOIN contacts contact ON contact.jid = c.jid WHERE c.jid = ? AND c.jid <> ? AND c.is_muted = 0 AND m.unread = 1`, messageID, chatID, types.StatusBroadcastJID.String()).Scan(&n.ChatName, &n.Text, &n.UnreadCount, &isGroup)
	if err == nil && !isGroup {
		if contact, found, err := resolveChatContact(ctx, s.db, chatID); err == nil && found && (contact.Name != "" || contact.PushName != "") {
			n.ChatName = contactDisplayName(contact, chatID)
		}
	}
	return n, err
}
