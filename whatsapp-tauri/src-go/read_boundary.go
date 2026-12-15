package main

import (
	"database/sql"
	"errors"
	"strings"
)

// Use the timeline's exact ordering, including its tie-break for equal timestamps.
const afterBoundary = "(m.timestamp_epoch,m.id) > (COALESCE(c.last_read_timestamp,-9223372036854775808),COALESCE(c.last_read_message_id,''))"
const unreadCountSQL = `(SELECT COUNT(*) FROM messages m WHERE m.chat_jid=c.jid AND m.change_kind NOT IN ('delete','revoke') AND m.is_from_me=0 AND ` + afterBoundary + `)`

func migrateReadBoundary(tx *sql.Tx) error {
	var legacy, flags, through bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('chats') WHERE name='unread_count'),
 EXISTS(SELECT 1 FROM pragma_table_info('messages') WHERE name='unread'),
 EXISTS(SELECT 1 FROM pragma_table_info('chats') WHERE name='read_through_end')`).Scan(&legacy, &flags, &through); err != nil {
		return err
	}
	if _, err := tx.Exec(`
 CREATE TABLE IF NOT EXISTS receipt_settings (
   singleton INTEGER PRIMARY KEY CHECK(singleton=1), enabled INTEGER NOT NULL
 );
 INSERT OR IGNORE INTO receipt_settings VALUES(1,0);
 CREATE TABLE IF NOT EXISTS pending_reads (
   message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
   retry_at INTEGER NOT NULL DEFAULT 0
 )`); err != nil {
		return err
	}
	if legacy {
		if _, err := tx.Exec(`UPDATE chats SET initial_unread=MAX(0,COALESCE(unread_count,0))`); err != nil {
			return err
		}
		if flags {
			if _, err := tx.Exec(`UPDATE chats SET (last_read_timestamp,last_read_message_id)=(
 SELECT timestamp_epoch,id FROM messages WHERE chat_jid=chats.jid AND is_from_me=0 AND (unread=0 OR status='read')
 ORDER BY timestamp_epoch DESC,id DESC LIMIT 1) WHERE EXISTS(SELECT 1 FROM messages WHERE chat_jid=chats.jid AND unread IS NOT NULL)`); err != nil {
				return err
			}
		}
		rows, err := tx.Query("SELECT jid FROM chats WHERE last_read_timestamp IS NULL")
		if err != nil {
			return err
		}
		var chats []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			chats = append(chats, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		for _, chat := range chats {
			if err := seedHistoryPosition(tx, chat, true); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("ALTER TABLE chats DROP COLUMN unread_count"); err != nil {
			return err
		}
	}
	if through {
		if _, err := tx.Exec("ALTER TABLE chats DROP COLUMN read_through_end"); err != nil {
			return err
		}
	}
	if flags {
		if _, err := tx.Exec("DROP INDEX IF EXISTS messages_unread_idx; ALTER TABLE messages DROP COLUMN unread"); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`DROP VIEW IF EXISTS message_state; CREATE VIEW message_state AS SELECT m.*, (m.change_kind NOT IN ('delete','revoke') AND m.is_from_me=0 AND ` + afterBoundary + `) AS unread
 FROM messages m JOIN chats c ON c.jid=m.chat_jid`)
	return err
}

// The snapshot only seeds a position. Until enough history arrives every local
// inbound row is unread. A live read or send supersedes the hint permanently.
func seedHistory(tx *sql.Tx, chat string) error {
	return seedHistoryPosition(tx, chat, false)
}

func seedHistoryPosition(tx *sql.Tx, chat string, migrating bool) error {
	var hint int
	var known bool
	if err := tx.QueryRow("SELECT COALESCE(initial_unread,0),last_read_timestamp IS NOT NULL FROM chats WHERE jid=?", chat).Scan(&hint, &known); err != nil {
		return err
	}
	query := `SELECT timestamp_epoch,id FROM messages WHERE chat_jid=? AND is_from_me=0 AND status='read'`
	args := []any{chat}
	if !known {
		query += ` UNION ALL SELECT * FROM (SELECT timestamp_epoch,id FROM messages WHERE chat_jid=? AND is_from_me=0 ORDER BY timestamp_epoch DESC,id DESC LIMIT 1 OFFSET ?)`
		args = append(args, chat, hint)
	}
	var epoch int64
	var id string
	err := tx.QueryRow(query+" ORDER BY timestamp_epoch DESC,id DESC LIMIT 1", args...).Scan(&epoch, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if migrating {
		_, err = tx.Exec("UPDATE chats SET last_read_timestamp=?,last_read_message_id=?,initial_unread=NULL WHERE jid=?", epoch, id, chat)
		return err
	}
	return advanceBoundary(tx, chat, epoch, id, false)
}

func advanceBoundary(tx *sql.Tx, chat string, epoch int64, id string, queue bool) error {
	// Every changed row needs a distinct revision so paginated deltas cannot
	// skip part of a read. Reserve the range before advancing the boundary.
	const affected = ` FROM message_state WHERE chat_jid=? AND unread=1 AND (timestamp_epoch,id)<=(?,?)`
	var count int
	if err := tx.QueryRow("SELECT COUNT(*)"+affected, chat, epoch, id).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		if queue {
			if _, err := tx.Exec("INSERT OR IGNORE INTO pending_reads(message_id) SELECT id"+affected+" AND (SELECT enabled FROM receipt_settings)", chat, epoch, id); err != nil {
				return err
			}
		}
		var last int64
		if err := tx.QueryRow("UPDATE message_revision SET revision=revision+? WHERE singleton=1 RETURNING revision", count).Scan(&last); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH changes AS MATERIALIZED (
 SELECT id, ROW_NUMBER() OVER (ORDER BY timestamp_epoch,id) AS position`+affected+`
 ) UPDATE messages SET revision=?+changes.position FROM changes WHERE messages.id=changes.id`, chat, epoch, id, last-int64(count)); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`UPDATE chats SET last_read_timestamp=?,last_read_message_id=?,initial_unread=NULL WHERE jid=? AND (last_read_timestamp IS NULL OR (last_read_timestamp,last_read_message_id)<(?,?))`, epoch, id, chat, epoch, id)
	return err
}

func (s *UserDataStore) readThrough(chat string, ids []string, whole, queue bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if whole || len(ids) > 0 {
		q := "SELECT timestamp_epoch,id FROM messages WHERE chat_jid=?"
		args := []any{chat}
		if !whole {
			q += " AND id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
			for _, id := range ids {
				args = append(args, id)
			}
		}
		var epoch int64
		var id string
		err = tx.QueryRow(q+" ORDER BY timestamp_epoch DESC,id DESC LIMIT 1", args...).Scan(&epoch, &id)
		if err == nil {
			if err := advanceBoundary(tx, chat, epoch, id, queue); err != nil {
				return 0, err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	var count int
	if err := tx.QueryRow("SELECT "+unreadCountSQL+" FROM chats c WHERE jid=?", chat).Scan(&count); err != nil {
		return 0, err
	}
	return count, tx.Commit()
}
