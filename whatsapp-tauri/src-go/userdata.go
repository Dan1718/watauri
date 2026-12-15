package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
)

type UserDataStore struct {
	db        *sql.DB
	avatarDir string
	mu        traceRWMutex
}

func newUserDataStore() (*UserDataStore, error) {
	log.Println("[store] Opening userdata.db with WAL journal mode")
	db, err := openUserSQLite("file:userdata.db?_journal_mode=WAL&_pragma=foreign_keys(1)")
	if err != nil {
		log.Printf("[store] Failed to open userdata.db: %v", err)
		return nil, err
	}
	s := &UserDataStore{db: db, avatarDir: "avatars"}
	log.Println("[store] Running schema migration...")
	if err := s.migrate(); err != nil {
		log.Printf("[store] Migration failed: %v", err)
		return nil, err
	}
	if err := s.reconcileAvatarAssets(); err != nil {
		log.Printf("[store] Avatar reconciliation failed: %v", err)
		return nil, err
	}
	log.Println("[store] Schema migration complete")
	return s, nil
}

// bindAccount adopts a legacy cache only alongside its persisted session.
// An empty account records an unknown owner for a populated cache before pairing.
func (s *UserDataStore) bindAccount(account string, legacySession bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owner string
	err = tx.QueryRow(`SELECT jid FROM cache_account WHERE singleton = 1`).Scan(&owner)
	switch {
	case err == nil && (account == "" || owner == account && owner != ""):
		return tx.Commit()
	case err == nil:
		return errors.New("cache belongs to a different account")
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if !legacySession {
		var populated bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM chats)
			OR EXISTS(SELECT 1 FROM contacts) OR EXISTS(SELECT 1 FROM messages)
			OR EXISTS(SELECT 1 FROM jid_mappings)`).Scan(&populated)
		if err != nil {
			return err
		}
		if populated && account != "" {
			return errors.New("legacy cache has no verified owner")
		}
		if !populated && account == "" {
			return tx.Commit()
		}
	}
	if _, err := tx.Exec(`INSERT INTO cache_account (singleton, jid) VALUES (1, ?)`, account); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *UserDataStore) reconcileAvatarAssets() error {
	type orphan struct{ table, jid string }
	var missing []orphan
	for _, table := range []string{"chats", "contacts"} {
		rows, err := s.db.Query(`SELECT jid, avatar_id FROM ` + table + ` WHERE avatar_id IS NOT NULL AND avatar_id <> ''`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var jid, id string
			if err := rows.Scan(&jid, &id); err != nil {
				rows.Close()
				return err
			}
			path, pathErr := s.avatarPath(id)
			if pathErr != nil {
				missing = append(missing, orphan{table, jid})
				continue
			}
			info, err := os.Lstat(path)
			if os.IsNotExist(err) || (err == nil && !info.Mode().IsRegular()) {
				missing = append(missing, orphan{table, jid})
			} else if err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	for _, item := range missing {
		if _, err := s.db.Exec(`UPDATE `+item.table+` SET avatar=NULL, avatar_id=NULL, avatar_picture_id=NULL, avatar_status='missing' WHERE jid=?`, item.jid); err != nil {
			return err
		}
	}
	return nil
}

func (s *UserDataStore) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	queries := []string{
		`CREATE TABLE IF NOT EXISTS message_pins(chat_jid TEXT, message_id TEXT, changed INTEGER NOT NULL, expires INTEGER NOT NULL, PRIMARY KEY(chat_jid,message_id))`,
		`CREATE TABLE IF NOT EXISTS chats (
			jid TEXT PRIMARY KEY,
			name TEXT,
			avatar TEXT,
			last_message_id TEXT,
			last_message_text TEXT,
			last_message_timestamp TEXT,
			last_message_timestamp_epoch INTEGER,
			last_message_sender TEXT,
			unread_count INTEGER DEFAULT 0,
			is_group INTEGER DEFAULT 0,
			is_archived INTEGER DEFAULT 0,
			is_starred INTEGER DEFAULT 0,
			is_community INTEGER DEFAULT 0,
			avatar_id TEXT,
			avatar_picture_id TEXT,
			avatar_status TEXT,
			avatar_updated_at TEXT,
			is_pinned INTEGER NOT NULL DEFAULT 0,
			is_muted INTEGER NOT NULL DEFAULT 0,
			mute_until TEXT,
			updated_at TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS group_metadata (
			chat_jid TEXT PRIMARY KEY,
			description TEXT,
			owner_jid TEXT,
			created_at TEXT,
			is_locked INTEGER NOT NULL DEFAULT 0,
			is_announce INTEGER NOT NULL DEFAULT 0,
			is_ephemeral INTEGER NOT NULL DEFAULT 0,
			disappearing_timer INTEGER,
			is_join_approval_required INTEGER NOT NULL DEFAULT 0,
			parent_group_jid TEXT,
			linked_parent_jid TEXT,
			is_default_subgroup INTEGER NOT NULL DEFAULT 0,
			is_suspended INTEGER NOT NULL DEFAULT 0,
			is_deleted INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY (chat_jid) REFERENCES chats(jid) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id TEXT PRIMARY KEY,
			chat_jid TEXT NOT NULL,
			sender_jid TEXT NOT NULL,
			text TEXT,
			timestamp TEXT,
			timestamp_epoch INTEGER NOT NULL,
			status TEXT DEFAULT 'sent',
			media_type TEXT,
			is_from_me INTEGER DEFAULT 0,
			mentioned_jids TEXT NOT NULL DEFAULT '[]',
			revision INTEGER NOT NULL,
			FOREIGN KEY (chat_jid) REFERENCES chats(jid)
		)`,
		`CREATE TABLE IF NOT EXISTS contacts (
			jid TEXT PRIMARY KEY,
			name TEXT,
			avatar TEXT,
			avatar_id TEXT,
			avatar_picture_id TEXT,
			avatar_status TEXT,
			avatar_updated_at TEXT,
			push_name TEXT,
			status TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS chat_participants (
			chat_jid TEXT NOT NULL,
			user_jid TEXT NOT NULL,
			rank INTEGER DEFAULT 0,
			updated_at TEXT,
			PRIMARY KEY (chat_jid, user_jid),
			FOREIGN KEY (chat_jid) REFERENCES chats(jid),
			FOREIGN KEY (user_jid) REFERENCES contacts(jid)
		)`,
		`CREATE TABLE IF NOT EXISTS jid_mappings (
			lid_jid TEXT PRIMARY KEY,
			phone_jid TEXT NOT NULL,
			updated_at TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS participant_revision (
			singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
			revision INTEGER NOT NULL
		)`,
		`INSERT INTO participant_revision (singleton, revision) VALUES (1, 0) ON CONFLICT(singleton) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS participant_departures (
			chat_jid TEXT NOT NULL,
			user_jid TEXT NOT NULL,
			revision INTEGER NOT NULL,
			PRIMARY KEY (chat_jid, user_jid),
			FOREIGN KEY (chat_jid) REFERENCES chats(jid) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS participant_departures_user_idx ON participant_departures(user_jid)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
			text,
			content=messages,
			content_rowid=rowid
		)`,
	}
	for i, q := range queries {
		if _, err := tx.Exec(q); err != nil {
			log.Printf("[store] Migration step %d failed: %v\nQuery: %.100s", i, err, q)
			return err
		}
	}
	for _, trigger := range []string{"messages_ai", "messages_ad", "messages_au"} {
		if _, err := tx.Exec(`DROP TRIGGER IF EXISTS ` + trigger); err != nil {
			return err
		}
	}
	if err := addColumnIfMissing(tx, "chats", "unread_count", "INTEGER DEFAULT 0"); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "chats", "last_message_timestamp_epoch", "INTEGER"); err != nil {
		return err
	}
	for _, column := range []struct {
		name, definition string
	}{
		{"avatar", "TEXT"},
		{"avatar_id", "TEXT"},
		{"avatar_picture_id", "TEXT"},
		{"avatar_status", "TEXT"},
		{"avatar_updated_at", "TEXT"},
		{"is_pinned", "INTEGER NOT NULL DEFAULT 0"},
		{"is_muted", "INTEGER NOT NULL DEFAULT 0"},
		{"mute_until", "TEXT"},
		{"read_through_end", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumnIfMissing(tx, "chats", column.name, column.definition); err != nil {
			return err
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"avatar", "TEXT"},
		{"avatar_id", "TEXT"}, {"avatar_picture_id", "TEXT"},
		{"avatar_status", "TEXT"}, {"avatar_updated_at", "TEXT"},
	} {
		if err := addColumnIfMissing(tx, "contacts", column.name, column.definition); err != nil {
			return err
		}
	}
	// Rebuild API paths only from opaque local asset IDs; discard persisted remote URLs.
	if _, err := tx.Exec(`UPDATE chats SET avatar = CASE WHEN avatar_id IS NOT NULL AND length(avatar_id)=32 AND avatar_id NOT GLOB '*[^0-9a-f]*' THEN '/api/avatars/' || avatar_id ELSE NULL END`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE contacts SET avatar = CASE WHEN avatar_id IS NOT NULL AND length(avatar_id)=32 AND avatar_id NOT GLOB '*[^0-9a-f]*' THEN '/api/avatars/' || avatar_id ELSE NULL END`); err != nil {
		return err
	}
	for _, column := range []struct{ name, definition string }{
		{"attachment_name", "TEXT NOT NULL DEFAULT ''"},
		{"media_payload", "BLOB"},
	} {
		if err := addColumnIfMissing(tx, "messages", column.name, column.definition); err != nil {
			return err
		}
	}
	if err := addColumnIfMissing(tx, "messages", "timestamp_epoch", "INTEGER"); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "messages", "revision", "INTEGER"); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "messages", "mentioned_jids", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "messages", "own_reaction", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS cache_account (
		singleton INTEGER PRIMARY KEY CHECK (singleton = 1), jid TEXT NOT NULL
	)`); err != nil {
		return err
	}
	if err := migrateReactions(tx); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "messages", "quote", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := backfillEpochs(tx); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "messages", "unread", "INTEGER"); err != nil {
		return err
	}
	// NULL identifies legacy rows. Keep recorded reads and any count for
	// messages that have yet to arrive, without reviving older history.
	if _, err := tx.Exec(`WITH ranked AS (
		SELECT m.id, m.chat_jid, m.status, c.unread_count,
		       ROW_NUMBER() OVER (PARTITION BY m.chat_jid ORDER BY m.timestamp_epoch DESC, m.id DESC) AS position
		FROM messages m JOIN chats c ON c.jid = m.chat_jid
		WHERE m.unread IS NULL AND m.is_from_me = 0 AND c.unread_count > 0
	), already_read AS (
		SELECT chat_jid, COUNT(*) AS count FROM ranked
		WHERE position <= unread_count AND status = 'read' GROUP BY chat_jid
	)
	UPDATE chats SET unread_count = unread_count - already_read.count
	FROM already_read WHERE chats.jid = already_read.chat_jid`); err != nil {
		return err
	}
	if _, err := tx.Exec(`WITH ranked AS (
		SELECT m.id, m.status,
		       ROW_NUMBER() OVER (PARTITION BY m.chat_jid ORDER BY m.timestamp_epoch DESC, m.id DESC) AS position,
		       c.unread_count
		FROM messages m JOIN chats c ON c.jid = m.chat_jid
		WHERE m.unread IS NULL AND m.is_from_me = 0 AND c.unread_count > 0 AND m.status != 'read'
	)
	UPDATE messages SET unread = id IN (SELECT id FROM ranked WHERE position <= unread_count)
	WHERE unread IS NULL`); err != nil {
		return err
	}
	for _, q := range []string{
		`UPDATE messages SET revision = rowid WHERE revision IS NULL OR revision = 0`,
		`CREATE TABLE IF NOT EXISTS message_revision (singleton INTEGER PRIMARY KEY CHECK (singleton = 1), revision INTEGER NOT NULL)`,
		`INSERT INTO message_revision (singleton, revision) SELECT 1, COALESCE(MAX(revision), 0) FROM messages WHERE true ON CONFLICT(singleton) DO UPDATE SET revision = MAX(message_revision.revision, excluded.revision)`,
		`DROP INDEX IF EXISTS messages_chat_newest_idx`,
		`CREATE INDEX IF NOT EXISTS messages_chat_newest_idx ON messages(chat_jid, timestamp_epoch DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS messages_unread_idx ON messages(chat_jid, timestamp_epoch, id) WHERE unread = 1`,
		`CREATE INDEX IF NOT EXISTS messages_chat_revision_idx ON messages(chat_jid, revision)`,
		`CREATE INDEX IF NOT EXISTS chat_participants_user_idx ON chat_participants(user_jid)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS jid_mappings_phone_jid_idx ON jid_mappings(phone_jid)`,
		`INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`,
		`CREATE TRIGGER messages_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid, text) VALUES (new.rowid, new.text);
		END`,
		`CREATE TRIGGER messages_ad AFTER DELETE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, text) VALUES('delete', old.rowid, old.text);
		END`,
		`CREATE TRIGGER messages_au AFTER UPDATE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, text) VALUES('delete', old.rowid, old.text);
			INSERT INTO messages_fts(rowid, text) VALUES (new.rowid, new.text);
		END`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	if err := migrateParticipantAliases(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func addColumnIfMissing(tx *sql.Tx, table, column, definition string) error {
	rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return err
		}
		found = found || name == column
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + definition)
	return err
}

func backfillEpochs(tx *sql.Tx) error {
	for _, table := range []struct {
		name, timestampColumn, epochColumn string
	}{
		{"messages", "timestamp", "timestamp_epoch"},
		{"chats", "last_message_timestamp", "last_message_timestamp_epoch"},
	} {
		rows, err := tx.Query(fmt.Sprintf(`SELECT rowid, %s FROM %s WHERE %s IS NULL AND %s IS NOT NULL AND %s != ''`, table.timestampColumn, table.name, table.epochColumn, table.timestampColumn, table.timestampColumn))
		if err != nil {
			return err
		}
		var updates [][2]int64
		for rows.Next() {
			var rowID int64
			var timestamp string
			if err := rows.Scan(&rowID, &timestamp); err != nil {
				rows.Close()
				return err
			}
			epoch, err := timestampEpoch(timestamp)
			if err != nil {
				rows.Close()
				return fmt.Errorf("migrate %s row %d timestamp: %w", table.name, rowID, err)
			}
			updates = append(updates, [2]int64{rowID, epoch})
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, update := range updates {
			if _, err := tx.Exec(fmt.Sprintf(`UPDATE %s SET %s = ? WHERE rowid = ?`, table.name, table.epochColumn), update[1], update[0]); err != nil {
				return err
			}
		}
	}
	return nil
}

func timestampEpoch(timestamp string) (int64, error) {
	parsed, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		return 0, err
	}
	return parsed.UnixNano(), nil
}

func (s *UserDataStore) UpsertChat(chat Chat) error {
	return s.upsertChat(chat, false)
}

func (s *UserDataStore) UpsertHistoryChat(chat Chat) error {
	return s.upsertChat(chat, true)
}

func (s *UserDataStore) upsertChat(chat Chat, fromHistory bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	start := time.Now()
	now := time.Now().Format(time.RFC3339)
	var lastMessageEpoch *int64
	if chat.LastMessageTimestamp != "" {
		epoch, err := timestampEpoch(chat.LastMessageTimestamp)
		if err != nil {
			return err
		}
		lastMessageEpoch = &epoch
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	applyCount := chat.UnreadCountSet
	if applyCount && fromHistory {
		var hasRead bool
		err := tx.QueryRow(`SELECT EXISTS (
			SELECT 1 FROM messages WHERE chat_jid = ? AND is_from_me = 0 AND status = 'read'
			UNION ALL SELECT 1 FROM chats WHERE jid = ? AND read_through_end = 1
		)`, chat.ID, chat.ID).Scan(&hasRead)
		if err != nil {
			return err
		}
		applyCount = !hasRead
	}
	_, err = tx.Exec(
		`INSERT INTO chats (jid, name, last_message_id, last_message_text, last_message_timestamp, last_message_timestamp_epoch, last_message_sender, unread_count, is_group, is_archived, is_starred, is_community, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			name=COALESCE(NULLIF(EXCLUDED.name, ''), name),
			last_message_id=COALESCE(NULLIF(EXCLUDED.last_message_id, ''), last_message_id),
			last_message_text=COALESCE(NULLIF(EXCLUDED.last_message_text, ''), last_message_text),
			last_message_timestamp=COALESCE(NULLIF(EXCLUDED.last_message_timestamp, ''), last_message_timestamp),
			last_message_timestamp_epoch=COALESCE(EXCLUDED.last_message_timestamp_epoch, last_message_timestamp_epoch),
			last_message_sender=COALESCE(NULLIF(EXCLUDED.last_message_sender, ''), last_message_sender),
			unread_count=CASE WHEN ? THEN EXCLUDED.unread_count ELSE chats.unread_count END,
			is_group=CASE WHEN EXCLUDED.is_group = 1 THEN 1 ELSE chats.is_group END,
			is_archived=CASE WHEN ? THEN EXCLUDED.is_archived ELSE chats.is_archived END,
			is_starred=CASE WHEN ? THEN EXCLUDED.is_starred ELSE chats.is_starred END,
			is_community=CASE WHEN ? THEN EXCLUDED.is_community ELSE chats.is_community END,
			updated_at=EXCLUDED.updated_at`,
		chat.ID, chat.Name,
		chat.LastMessageID, chat.LastMessageText, chat.LastMessageTimestamp, lastMessageEpoch, chat.LastMessageSender,
		chat.UnreadCount, boolToInt(chat.IsGroup),
		boolToInt(chat.IsArchived), boolToInt(chat.IsStarred), boolToInt(chat.IsCommunity),
		now, applyCount, chat.IsArchivedSet, chat.IsStarredSet, chat.IsCommunitySet,
	)
	if err != nil {
		log.Printf("[store] UpsertChat(%s) error: %v (%v)", chat.ID, err, time.Since(start))
		return err
	}
	if applyCount {
		// The snapshot counts newest inbound rows, including rows already read
		// locally. Exclude those rows without moving the boundary backwards.
		if _, err := tx.Exec(`WITH recent AS MATERIALIZED (
			SELECT id, status FROM messages WHERE chat_jid = ? AND is_from_me = 0
			ORDER BY timestamp_epoch DESC, id DESC LIMIT ?
		)
		UPDATE messages SET unread = (id IN (SELECT id FROM recent WHERE status != 'read'))
		WHERE chat_jid = ? AND is_from_me = 0
		  AND unread != (id IN (SELECT id FROM recent WHERE status != 'read'))`,
			chat.ID, max(chat.UnreadCount, 0), chat.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE chats SET unread_count = MAX(unread_count - (
			SELECT COUNT(*) FROM (
				SELECT status FROM messages WHERE chat_jid = ? AND is_from_me = 0
				ORDER BY timestamp_epoch DESC, id DESC LIMIT ?
			) WHERE status = 'read'
		), 0) WHERE jid = ?`, chat.ID, max(chat.UnreadCount, 0), chat.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *UserDataStore) UpsertGroupMetadata(chatJID string, patch GroupMetadataPatch) error {
	if !hasGroupMetadataPatch(patch) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`INSERT INTO chats (jid, is_group, updated_at) VALUES (?, 1, ?) ON CONFLICT(jid) DO UPDATE SET is_group = 1`,
		chatJID, time.Now().Format(time.RFC3339),
	); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO group_metadata (chat_jid) VALUES (?) ON CONFLICT(chat_jid) DO NOTHING`, chatJID); err != nil {
		return err
	}

	var assignments []string
	var args []any
	set := func(column string, value any) {
		assignments = append(assignments, column+" = ?")
		args = append(args, value)
	}
	if patch.Description != nil {
		set("description", *patch.Description)
	}
	if patch.OwnerJID != nil {
		if patch.OwnerJIDFallback {
			assignments = append(assignments, "owner_jid = COALESCE(NULLIF(owner_jid, ''), ?)")
			args = append(args, *patch.OwnerJID)
		} else {
			set("owner_jid", *patch.OwnerJID)
		}
	}
	if patch.CreatedAt != nil {
		set("created_at", *patch.CreatedAt)
	}
	if patch.IsLocked != nil {
		set("is_locked", boolToInt(*patch.IsLocked))
	}
	if patch.IsAnnouncement != nil {
		set("is_announce", boolToInt(*patch.IsAnnouncement))
	}
	if patch.IsEphemeral != nil {
		set("is_ephemeral", boolToInt(*patch.IsEphemeral))
	}
	if patch.DisappearingTimer != nil {
		set("disappearing_timer", *patch.DisappearingTimer)
	}
	if patch.IsJoinApprovalRequired != nil {
		set("is_join_approval_required", boolToInt(*patch.IsJoinApprovalRequired))
	}
	if patch.ParentGroupJID != nil {
		set("parent_group_jid", *patch.ParentGroupJID)
	}
	if patch.LinkedParentJID != nil {
		set("linked_parent_jid", *patch.LinkedParentJID)
	}
	if patch.IsDefaultSubgroup != nil {
		set("is_default_subgroup", boolToInt(*patch.IsDefaultSubgroup))
	}
	if patch.IsSuspended != nil {
		set("is_suspended", boolToInt(*patch.IsSuspended))
	}
	if patch.IsDeleted != nil {
		set("is_deleted", boolToInt(*patch.IsDeleted))
	}
	if len(assignments) > 0 {
		args = append(args, chatJID)
		query := `UPDATE group_metadata SET ` + strings.Join(assignments, ", ") + ` WHERE chat_jid = ?`
		if _, err := tx.Exec(query, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func hasGroupMetadataPatch(patch GroupMetadataPatch) bool {
	return patch.Description != nil || patch.OwnerJID != nil || patch.CreatedAt != nil ||
		patch.IsLocked != nil || patch.IsAnnouncement != nil || patch.IsEphemeral != nil ||
		patch.DisappearingTimer != nil || patch.IsJoinApprovalRequired != nil ||
		patch.ParentGroupJID != nil || patch.LinkedParentJID != nil ||
		patch.IsDefaultSubgroup != nil || patch.IsSuspended != nil || patch.IsDeleted != nil
}

func (s *UserDataStore) UpsertChatParticipant(chatJID, userJID string, rank int) error {
	return s.writeParticipant(chatJID, userJID, rank, participantWrite{source: participantLive})
}

func (s *UserDataStore) DeleteChatParticipant(chatJID, userJID string) error {
	return s.writeParticipant(chatJID, userJID, 0, participantWrite{remove: true})
}

func (s *UserDataStore) ResolveContact(jid string) (User, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.resolveContactLocked(jid)
}

func (s *UserDataStore) resolveContactLocked(jid string) (User, bool, error) {
	return s.resolveContactContextLocked(context.Background(), jid)
}

func (s *UserDataStore) resolveContactContextLocked(ctx context.Context, jid string) (User, bool, error) {
	return resolveChatContact(ctx, s.db, jid)
}

func resolveChatContact(ctx context.Context, db chatReader, jid string) (User, bool, error) {
	candidates := []string{jid}
	if strings.HasSuffix(jid, "@lid") {
		var phoneJID string
		err := db.QueryRowContext(ctx,
			`SELECT phone_jid FROM jid_mappings WHERE lid_jid = ?`,
			jid,
		).Scan(&phoneJID)
		if err != nil && err != sql.ErrNoRows {
			return User{}, false, err
		}
		if phoneJID != "" {
			candidates = append(candidates, phoneJID)
		}
	} else if strings.HasSuffix(jid, "@s.whatsapp.net") {
		var lidJID string
		err := db.QueryRowContext(ctx,
			`SELECT lid_jid FROM jid_mappings WHERE phone_jid = ?`,
			jid,
		).Scan(&lidJID)
		if err != nil && err != sql.ErrNoRows {
			return User{}, false, err
		}
		if lidJID != "" {
			candidates = append(candidates, lidJID)
		}
	}

	var best User
	bestScore := 0
	for _, candidate := range candidates {
		var contact User
		var name, avatar, pushName, status sql.NullString
		err := db.QueryRowContext(ctx,
			`SELECT jid, name, avatar, push_name, status FROM contacts WHERE jid = ?`,
			candidate,
		).Scan(&contact.ID, &name, &avatar, &pushName, &status)

		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return User{}, false, err
		}
		if name.Valid {
			contact.Name = name.String
		}
		if avatar.Valid {
			contact.Avatar = avatar.String
		}
		if pushName.Valid {
			contact.PushName = pushName.String
		}
		if status.Valid {
			contact.Status = status.String
		}
		score := contactScore(contact)
		if score > bestScore {
			best = contact
			bestScore = score
		}
	}
	return best, bestScore > 0, nil
}

func contactScore(contact User) int {
	if contact.Name != "" {
		return 3
	}
	if contact.PushName != "" {
		return 2
	}
	return 1
}

func contactDisplayName(contact User, fallbackJID string) string {
	if contact.Name != "" {
		return contact.Name
	}
	if contact.PushName != "" {
		return contact.PushName
	}
	return displayNameFromJID(fallbackJID)
}

func displayNameFromJID(jid string) string {
	user, _, ok := strings.Cut(jid, "@")
	if ok && user != "" {
		return user
	}
	if jid != "" {
		return jid
	}
	return "Unknown chat"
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

	var phoneJID string
	err := s.db.QueryRow(
		`SELECT phone_jid FROM jid_mappings WHERE lid_jid = ?`,
		jid,
	).Scan(&phoneJID)
	if err == sql.ErrNoRows {
		return jid, nil
	}
	if err != nil {
		return "", err
	}
	if phoneJID == "" {
		return jid, nil
	}
	return phoneJID, nil
}

func (s *UserDataStore) UpsertJIDMapping(lidJID, phoneJID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	start := time.Now()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := upsertJIDMappingTx(tx, lidJID, phoneJID, start); err != nil {
		return err
	}
	return tx.Commit()
}

func upsertJIDMappingTx(tx *sql.Tx, lidJID, phoneJID string, start time.Time) error {
	if _, err := tx.Exec(`DELETE FROM jid_mappings WHERE lid_jid <> ? AND phone_jid = ?`, lidJID, phoneJID); err != nil {
		log.Printf("[store] UpsertJIDMapping(%s -> %s) delete error: %v (%v)", lidJID, phoneJID, err, time.Since(start))
		return err
	}
	result, err := tx.Exec(
		`INSERT INTO jid_mappings (lid_jid, phone_jid, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(lid_jid) DO UPDATE SET
			phone_jid = excluded.phone_jid,
			updated_at = excluded.updated_at WHERE jid_mappings.phone_jid IS NOT excluded.phone_jid`,
		lidJID, phoneJID, start.Format(time.RFC3339),
	)
	if err != nil {
		log.Printf("[store] UpsertJIDMapping(%s -> %s) error: %v (%v)", lidJID, phoneJID, err, time.Since(start))
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed > 0 && lidJID != "" && phoneJID != "" && lidJID != phoneJID {
		if err := mergeReactionAlias(tx, lidJID, phoneJID); err != nil {
			return err
		}
	}
	if err := mergeParticipantAlias(tx, lidJID, phoneJID, ""); err != nil {
		return err
	}
	return nil
}

func (s *UserDataStore) GetChats() ([]Chat, error) {
	return s.GetChatsContext(context.Background())
}

func (s *UserDataStore) GetChatsContext(ctx context.Context) ([]Chat, error) {
	return s.queryChats(ctx, nil, true)
}

type chatReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *UserDataStore) queryChats(ctx context.Context, ids []string, participants bool) ([]Chat, error) {
	// One SQLite snapshot keeps related reads consistent while WAL writers proceed.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	start := time.Now()
	query := `SELECT
		c.jid, c.name, c.avatar,
		m.id, m.chat_jid, m.sender_jid, m.text, m.timestamp, m.status, m.media_type, m.is_from_me, m.mentioned_jids, ` + reactionColumns + `,
		c.unread_count, c.is_group, c.is_archived, c.is_starred, c.is_community, c.is_muted,
		gm.chat_jid, gm.description, gm.owner_jid, gm.created_at,
		gm.is_locked, gm.is_announce, gm.is_ephemeral, gm.disappearing_timer,
		gm.is_join_approval_required, gm.parent_group_jid, gm.linked_parent_jid,
		gm.is_default_subgroup, gm.is_suspended, gm.is_deleted
		FROM chats c
		LEFT JOIN messages m ON m.id = c.last_message_id AND m.chat_jid = c.jid
		LEFT JOIN group_metadata gm ON gm.chat_jid = c.jid
		WHERE c.jid <> ?
		`
	args := []any{types.StatusBroadcastJID.String()}
	if len(ids) > 0 {
		query += " AND c.jid IN (" + strings.Repeat("?,", len(ids)-1) + "?)"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY c.last_message_timestamp_epoch DESC", args...)
	if err != nil {
		log.Printf("[store] GetChats query error: %v (%v)", err, time.Since(start))
		return nil, err
	}
	defer rows.Close()

	var chats []Chat
	for rows.Next() {
		var c Chat
		c.Participants = []User{}
		var name, avatar sql.NullString
		var lastMsgID, lastMsgChatJID, lastMsgSender, lastMsgText, lastMsgTS, lastMsgStatus, lastMsgMediaType, lastMsgMentionedJIDs sql.NullString
		var lastOwn string
		var lastReactions reactionList
		var lastMsgIsFromMe sql.NullInt64
		var isGroup, isArchived, isStarred, isCommunity, isMuted int
		var metadataChatJID, metadataDescription, metadataOwnerJID, metadataCreatedAt sql.NullString
		var metadataIsLocked, metadataIsAnnouncement, metadataIsEphemeral, metadataDisappearingTimer sql.NullInt64
		var metadataNeedsJoinApproval sql.NullInt64
		var metadataParentJID, metadataLinkedParentJID sql.NullString
		var metadataIsDefaultSubgroup, metadataIsSuspended, metadataIsDeleted sql.NullInt64

		if err := rows.Scan(&c.ID, &name, &avatar,
			&lastMsgID, &lastMsgChatJID, &lastMsgSender, &lastMsgText, &lastMsgTS, &lastMsgStatus, &lastMsgMediaType, &lastMsgIsFromMe, &lastMsgMentionedJIDs, &lastOwn, &lastReactions,
			&c.UnreadCount, &isGroup, &isArchived, &isStarred, &isCommunity, &isMuted,
			&metadataChatJID, &metadataDescription, &metadataOwnerJID, &metadataCreatedAt,
			&metadataIsLocked, &metadataIsAnnouncement, &metadataIsEphemeral, &metadataDisappearingTimer,
			&metadataNeedsJoinApproval, &metadataParentJID, &metadataLinkedParentJID,
			&metadataIsDefaultSubgroup, &metadataIsSuspended, &metadataIsDeleted); err != nil {
			log.Printf("[store] GetChats row scan error: %v (%v)", err, time.Since(start))
			return nil, err
		}

		if name.Valid {
			c.Name = &name.String
		}
		if avatar.Valid {
			c.Avatar = &avatar.String
		}
		if lastMsgID.Valid {
			lastMessage := &Message{ID: lastMsgID.String}
			if lastMsgChatJID.Valid {
				lastMessage.ChatJID = lastMsgChatJID.String
			}
			if lastMsgSender.Valid {
				lastMessage.SenderID = lastMsgSender.String
			}
			if lastMsgText.Valid {
				lastMessage.Text = lastMsgText.String
			}
			if lastMsgTS.Valid {
				lastMessage.Timestamp = lastMsgTS.String
			}
			if lastMsgStatus.Valid {
				lastMessage.Status = lastMsgStatus.String
			}
			if lastMsgMediaType.Valid {
				lastMessage.MediaType = lastMsgMediaType.String
			}
			lastMessage.IsFromMe = lastMsgIsFromMe.Valid && intToBool(int(lastMsgIsFromMe.Int64))
			lastMessage.MentionedJIDs = decodeMentionedJIDs(lastMsgMentionedJIDs.String)
			lastMessage.OwnReaction, lastMessage.Reactions = lastOwn, lastReactions
			c.LastMessage = lastMessage
		}
		c.IsGroup = intToBool(isGroup)
		c.IsArchived = intToBool(isArchived)
		c.IsStarred = intToBool(isStarred)
		c.IsCommunity = intToBool(isCommunity)
		c.CanSend = true
		c.IsPinned = false
		c.IsMuted = intToBool(isMuted)
		c.IsFavorite = c.IsStarred
		if metadataChatJID.Valid {
			metadata := &GroupMetadata{
				IsLocked:               metadataIsLocked.Valid && intToBool(int(metadataIsLocked.Int64)),
				IsAnnouncement:         metadataIsAnnouncement.Valid && intToBool(int(metadataIsAnnouncement.Int64)),
				IsEphemeral:            metadataIsEphemeral.Valid && intToBool(int(metadataIsEphemeral.Int64)),
				IsJoinApprovalRequired: metadataNeedsJoinApproval.Valid && intToBool(int(metadataNeedsJoinApproval.Int64)),
				IsDefaultSubgroup:      metadataIsDefaultSubgroup.Valid && intToBool(int(metadataIsDefaultSubgroup.Int64)),
				IsSuspended:            metadataIsSuspended.Valid && intToBool(int(metadataIsSuspended.Int64)),
				IsDeleted:              metadataIsDeleted.Valid && intToBool(int(metadataIsDeleted.Int64)),
			}
			if metadataDescription.Valid {
				metadata.Description = &metadataDescription.String
			}
			if metadataOwnerJID.Valid {
				metadata.OwnerJID = &metadataOwnerJID.String
			}
			if metadataCreatedAt.Valid {
				metadata.CreatedAt = &metadataCreatedAt.String
			}
			if metadataDisappearingTimer.Valid {
				timer := int(metadataDisappearingTimer.Int64)
				metadata.DisappearingTimer = &timer
			}
			if metadataParentJID.Valid {
				metadata.ParentGroupJID = &metadataParentJID.String
			}
			if metadataLinkedParentJID.Valid {
				metadata.LinkedParentJID = &metadataLinkedParentJID.String
			}
			c.GroupMetadata = metadata
			c.IsAnnouncement = metadata.IsAnnouncement
			c.IsSuspended = metadata.IsSuspended
		}
		chats = append(chats, c)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[store] GetChats rows iteration error: %v (%v)", err, time.Since(start))
		return nil, err
	}
	if err := rows.Close(); err != nil {
		log.Printf("[store] GetChats rows close error: %v (%v)", err, time.Since(start))
		return nil, err
	}

	// Close the chat query before loading contacts or participants. Besides
	// avoiding nested queries on an open result set, this works with stores
	// configured to use a single SQLite connection (including the in-memory DB
	// used by tests).
	for i := range chats {
		if !chats[i].IsGroup {
			contact, ok, err := resolveChatContact(ctx, tx, chats[i].ID)
			if err != nil {
				log.Printf("[store] failed to resolve contact for chat %s: %v", chats[i].ID, err)
			} else if ok {
				displayName := contactDisplayName(contact, chats[i].ID)
				chats[i].Name = &displayName
			} else if chats[i].Name == nil || *chats[i].Name == "" {
				displayName := displayNameFromJID(chats[i].ID)
				chats[i].Name = &displayName
			}
		}

		if participants && chats[i].IsGroup {
			participants, err := queryParticipants(ctx, tx, chats[i].ID)
			if err != nil {
				log.Printf("[store] failed to load participants for group chat %s: %v", chats[i].ID, err)
			} else {
				chats[i].Participants = participants
			}
		}
	}
	log.Printf("[store] GetChats -> %d chats (%v)", len(chats), time.Since(start))
	return chats, nil
}

func (s *UserDataStore) getChatParticipantsLocked(chatJID string) ([]User, error) {
	return s.getChatParticipantsContextLocked(context.Background(), chatJID)
}

func (s *UserDataStore) getChatParticipantsContextLocked(ctx context.Context, chatJID string) ([]User, error) {
	return queryParticipants(ctx, s.db, chatJID)
}

func queryParticipants(ctx context.Context, db chatReader, chatJID string) ([]User, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT
			p.user_jid,
			COALESCE(
				CASE WHEN p.user_jid LIKE '%@s.whatsapp.net' THEN p.user_jid END,
				lid_map.phone_jid
			) AS phone_jid,

			COALESCE(
				CASE WHEN p.user_jid LIKE '%@lid' THEN p.user_jid END,
				phone_map.lid_jid
			) AS lid_jid,
			COALESCE(NULLIF(c.name, ''), NULLIF(pc.name, ''), NULLIF(lc.name, '')) AS name,
			COALESCE(NULLIF(c.avatar, ''), NULLIF(pc.avatar, ''), NULLIF(lc.avatar, '')) AS avatar,
			COALESCE(NULLIF(c.push_name, ''), NULLIF(pc.push_name, ''), NULLIF(lc.push_name, '')) AS push_name,
			COALESCE(NULLIF(c.status, ''), NULLIF(pc.status, ''), NULLIF(lc.status, '')) AS status,
			CASE WHEN COALESCE(NULLIF(c.name, ''), NULLIF(pc.name, ''), NULLIF(lc.name, '')) IS NOT NULL THEN 1 ELSE 0 END AS is_saved,
			p.rank
		FROM chat_participants p
		LEFT JOIN contacts c ON c.jid = p.user_jid
		LEFT JOIN jid_mappings lid_map ON lid_map.lid_jid = p.user_jid
		LEFT JOIN contacts pc ON pc.jid = lid_map.phone_jid
		LEFT JOIN jid_mappings phone_map ON phone_map.phone_jid = p.user_jid
		LEFT JOIN contacts lc ON lc.jid = phone_map.lid_jid
		WHERE p.chat_jid = ?
		ORDER BY p.rank DESC,
			COALESCE(
				NULLIF(c.name, ''),
				NULLIF(pc.name, ''),
				NULLIF(lc.name, ''),
				NULLIF(c.push_name, ''),
				NULLIF(pc.push_name, ''),
				NULLIF(lc.push_name, ''),
				p.user_jid
			)`,
		chatJID)

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	participants := []User{}

	for rows.Next() {
		var participant User
		var rank, isSaved int
		var name, avatar, pushName, status, phoneJID, lidJID sql.NullString
		if err := rows.Scan(
			&participant.ID,
			&phoneJID,
			&lidJID,
			&name,
			&avatar,
			&pushName,
			&status,
			&isSaved,
			&rank,
		); err != nil {
			return nil, err
		}
		participant.Rank = &rank
		participant.IsSaved = isSaved != 0
		if name.Valid {
			participant.Name = name.String
		}
		if avatar.Valid {
			participant.Avatar = avatar.String
		}
		if pushName.Valid {
			participant.PushName = pushName.String
		}
		if status.Valid {
			participant.Status = status.String
		}
		if phoneJID.Valid {
			participant.PhoneJID = phoneJID.String
			participant.PhoneNumber = phoneNumberFromJID(phoneJID.String)
		}
		if participant.Name == "" {
			if participant.PushName != "" {
				participant.Name = participant.PushName
			} else if participant.PhoneNumber != "" {
				participant.Name = participant.PhoneNumber
			} else {
				participant.Name = displayNameFromJID(participant.ID)
			}
		}

		if lidJID.Valid {
			participant.LIDJID = lidJID.String
		}
		participants = append(participants, participant)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return participants, nil
}

func phoneNumberFromJID(jid string) string {
	user, server, ok := strings.Cut(jid, "@")
	if ok && server == "s.whatsapp.net" && user != "" {
		return user
	}
	return ""
}

func (s *UserDataStore) InsertMessage(msg Message, incrementUnread bool) error {
	return s.InsertMessageContext(context.Background(), msg, incrementUnread)
}

func (s *UserDataStore) InsertMessageContext(ctx context.Context, msg Message, incrementUnread bool) error {
	_, err := s.insertMessageContext(ctx, msg, incrementUnread)
	return err
}

func (s *UserDataStore) insertMessageContext(ctx context.Context, msg Message, incrementUnread bool) (bool, error) {
	waiting := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	logSlowSyncWait("message_store", time.Since(waiting))
	return s.insertMessageLocked(ctx, msg, incrementUnread, false)
}

func (s *UserDataStore) persistOutgoing(ctx context.Context, msg Message) error {
	s.mu.lockWriter(true)
	defer s.mu.Unlock()
	_, err := s.insertMessageLocked(ctx, msg, false, true)
	return err
}

func (s *UserDataStore) insertMessageLocked(ctx context.Context, msg Message, incrementUnread, outgoing bool) (bool, error) {
	start := time.Now()
	epoch, err := timestampEpoch(msg.Timestamp)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}

	// Satisfy the messages.chat_jid foreign key before inserting the message.
	// The transaction rolls this placeholder back if the message insert fails.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO chats (jid, is_group, updated_at) VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`,
		msg.ChatJID, boolToInt(strings.HasSuffix(msg.ChatJID, "@g.us")), time.Now().Format(time.RFC3339),
	); err != nil {
		tx.Rollback()
		return false, err
	}

	mentionedJIDs, err := json.Marshal(msg.MentionedJIDs)
	if err != nil {
		tx.Rollback()
		return false, err
	}
	result, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO messages (id, chat_jid, sender_jid, text, timestamp, timestamp_epoch, status, media_type, is_from_me, mentioned_jids, attachment_name, media_payload, quote, revision, unread) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		msg.ID, msg.ChatJID, msg.SenderID, msg.Text, msg.Timestamp, epoch, msg.Status, msg.MediaType, boolToInt(msg.IsFromMe), string(mentionedJIDs), msg.AttachmentName, msg.MediaPayload, msg.Quote.encode(), boolToInt(incrementUnread && !msg.IsFromMe && msg.Status != "read"),
	)
	if err != nil {
		tx.Rollback()
		log.Printf("[store] InsertMessage(%s) error: %v (%v)", msg.ID, err, time.Since(start))
		return false, err
	}

	rows, err := result.RowsAffected()
	if err != nil {
		tx.Rollback()
		return false, err
	}
	// A live event or history import may already have inserted this ID.
	if rows == 0 && outgoing {
		if err := advanceOutgoingStatus(ctx, tx, msg.ID, msg.Status); err != nil {
			tx.Rollback()
			return false, err
		}
	}
	if rows > 0 {
		revision, err := nextMessageRevision(tx)
		if err != nil {
			tx.Rollback()
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET revision = ? WHERE id = ?`, revision, msg.ID); err != nil {
			tx.Rollback()
			return false, err
		}
		unreadIncrement := 0
		if incrementUnread && !msg.IsFromMe && msg.Status != "read" {
			unreadIncrement = 1
		}
		_, err = tx.ExecContext(ctx, `
    INSERT INTO chats (
        jid,
        last_message_id,
        last_message_text,
        last_message_timestamp,
		last_message_timestamp_epoch,
        last_message_sender,
        unread_count,
        is_group,
        updated_at
    )
	    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
    ON CONFLICT(jid) DO UPDATE SET
        last_message_id = CASE
	            WHEN chats.last_message_timestamp_epoch IS NULL
	                OR excluded.last_message_timestamp_epoch >= chats.last_message_timestamp_epoch
            THEN excluded.last_message_id
            ELSE chats.last_message_id
        END,
        last_message_text = CASE
	            WHEN chats.last_message_timestamp_epoch IS NULL
	                OR excluded.last_message_timestamp_epoch >= chats.last_message_timestamp_epoch
            THEN excluded.last_message_text
            ELSE chats.last_message_text
        END,
        last_message_timestamp = CASE
	            WHEN chats.last_message_timestamp_epoch IS NULL
	                OR excluded.last_message_timestamp_epoch >= chats.last_message_timestamp_epoch
            THEN excluded.last_message_timestamp
	            ELSE chats.last_message_timestamp
	        END,
		last_message_timestamp_epoch = MAX(COALESCE(chats.last_message_timestamp_epoch, excluded.last_message_timestamp_epoch), excluded.last_message_timestamp_epoch),
	        last_message_sender = CASE
	            WHEN chats.last_message_timestamp_epoch IS NULL
	                OR excluded.last_message_timestamp_epoch >= chats.last_message_timestamp_epoch
            THEN excluded.last_message_sender
            ELSE chats.last_message_sender
        END,
        unread_count = chats.unread_count + excluded.unread_count,
        is_group = excluded.is_group,
        updated_at = CASE
	            WHEN chats.last_message_timestamp_epoch IS NULL
	                OR excluded.last_message_timestamp_epoch >= chats.last_message_timestamp_epoch
            THEN excluded.updated_at
            ELSE chats.updated_at
        END
		`,
			msg.ChatJID,
			msg.ID,
			msg.Text,
			msg.Timestamp,
			epoch,
			msg.SenderID,
			unreadIncrement,
			boolToInt(strings.HasSuffix(msg.ChatJID, "@g.us")),
			time.Now().Format(time.RFC3339),
		)
		if err != nil {
			tx.Rollback()
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return rows > 0, nil
}

// InsertHistoryMessages stores one conversation's parsed history in a single
// SQLite transaction. It retains duplicate suppression and per-message
// revisions while applying the chat summary update only once.
func (s *UserDataStore) InsertHistoryMessages(messages []Message, senderPushNames map[string]string) (int, error) {
	return s.InsertHistoryMessagesContext(context.Background(), messages, senderPushNames)
}

func (s *UserDataStore) InsertHistoryMessagesContext(ctx context.Context, messages []Message, senderPushNames map[string]string) (int, error) {
	if len(messages) == 0 {
		return 0, nil
	}
	type preparedMessage struct {
		message  Message
		epoch    int64
		mentions string
	}
	prepared := make([]preparedMessage, 0, len(messages))
	for _, message := range messages {
		epoch, err := timestampEpoch(message.Timestamp)
		if err != nil {
			return 0, err
		}
		mentions, err := json.Marshal(message.MentionedJIDs)
		if err != nil {
			return 0, err
		}
		prepared = append(prepared, preparedMessage{message: message, epoch: epoch, mentions: string(mentions)})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	start := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	chatJID := messages[0].ChatJID
	var readCutoff sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(timestamp_epoch) FROM messages
		WHERE chat_jid = ? AND is_from_me = 0 AND status = 'read'`, chatJID).Scan(&readCutoff); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chats (jid, is_group, updated_at) VALUES (?, ?, ?) ON CONFLICT(jid) DO NOTHING`,
		chatJID, boolToInt(strings.HasSuffix(chatJID, "@g.us")), time.Now().Format(time.RFC3339)); err != nil {
		return 0, err
	}
	if len(senderPushNames) > 0 {
		contactStmt, err := tx.PrepareContext(ctx, `INSERT INTO contacts (jid, push_name) VALUES (?, ?) ON CONFLICT(jid) DO UPDATE SET push_name=COALESCE(NULLIF(EXCLUDED.push_name, ''), push_name)`)
		if err != nil {
			return 0, err
		}
		for jid, pushName := range senderPushNames {
			if _, err := contactStmt.ExecContext(ctx, jid, pushName); err != nil {
				contactStmt.Close()
				return 0, err
			}
		}
		if err := contactStmt.Close(); err != nil {
			return 0, err
		}
	}
	var lastRevision int64
	if err := tx.QueryRowContext(ctx, `UPDATE message_revision SET revision = revision + ? WHERE singleton = 1 RETURNING revision`, len(prepared)).Scan(&lastRevision); err != nil {
		return 0, err
	}
	firstRevision := lastRevision - int64(len(prepared)) + 1
	insertStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO messages (id, chat_jid, sender_jid, text, timestamp, timestamp_epoch, status, media_type, is_from_me, mentioned_jids, attachment_name, media_payload, quote, revision, unread) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`)
	if err != nil {
		return 0, err
	}
	defer insertStmt.Close()
	inserted := 0
	var latest *preparedMessage
	var backfills []int
	for i := range prepared {
		item := &prepared[i]
		message := item.message
		if message.ChatJID != chatJID {
			return 0, fmt.Errorf("history message chat %q does not match conversation %q", message.ChatJID, chatJID)
		}
		if !message.IsFromMe && readCutoff.Valid && item.epoch < readCutoff.Int64 {
			message.Status = "read"
		}
		result, err := insertStmt.ExecContext(ctx, message.ID, chatJID, message.SenderID, message.Text, message.Timestamp, item.epoch,
			message.Status, message.MediaType, boolToInt(message.IsFromMe), item.mentions, message.AttachmentName, message.MediaPayload, message.Quote.encode(), firstRevision+int64(i))
		if err != nil {
			log.Printf("[store] InsertHistoryMessages(%s) insert error: %v (%v)", message.ID, err, time.Since(start))
			return 0, err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		if rows == 0 {
			if message.Quote != nil {
				backfills = append(backfills, i)
			}
			continue
		}
		inserted++
		if latest == nil || item.epoch >= latest.epoch {
			latest = item
		}
	}
	if inserted > 0 && !readCutoff.Valid {
		// An older cached page may have occupied the snapshot slots before
		// newer history arrived. Rank the combined timeline until a local read.
		if _, err := tx.ExecContext(ctx, `WITH recent AS MATERIALIZED (
			SELECT id FROM messages WHERE chat_jid = ? AND is_from_me = 0
			ORDER BY timestamp_epoch DESC, id DESC
			LIMIT (SELECT unread_count FROM chats WHERE jid = ?)
		)
		UPDATE messages SET unread = (id IN recent AND status != 'read')
		WHERE id IN (SELECT id FROM messages WHERE chat_jid = ? AND unread = 1 UNION SELECT id FROM recent)
		  AND unread != (id IN recent AND status != 'read')`, chatJID, chatJID, chatJID); err != nil {
			return 0, err
		}
	} else if inserted > 0 {
		// Only newly imported rows can fill outstanding snapshot slots.
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET unread = 1 WHERE id IN (
			SELECT id FROM messages WHERE chat_jid = ? AND revision >= ?
			  AND is_from_me = 0 AND status != 'read'
			ORDER BY timestamp_epoch DESC, id DESC LIMIT (
				SELECT MAX(unread_count - (SELECT COUNT(*) FROM messages WHERE chat_jid = ? AND unread = 1), 0)
				FROM chats WHERE jid = ?
			)
		)`, chatJID, firstRevision, chatJID, chatJID); err != nil {
			return 0, err
		}
	}
	// Backfill older rows after unread assignment, which uses the new revision range.
	for _, i := range backfills {
		message := prepared[i].message
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET quote=?,revision=? WHERE chat_jid=? AND id=? AND quote=''`, message.Quote.encode(), firstRevision+int64(i), chatJID, message.ID); err != nil {
			return 0, err
		}
	}
	if latest != nil {
		message := latest.message
		_, err := tx.ExecContext(ctx, `UPDATE chats SET
			last_message_id = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch < ? THEN ? ELSE last_message_id END,
			last_message_text = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch < ? THEN ? ELSE last_message_text END,
			last_message_timestamp = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch < ? THEN ? ELSE last_message_timestamp END,
			last_message_sender = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch < ? THEN ? ELSE last_message_sender END,
			last_message_timestamp_epoch = MAX(COALESCE(last_message_timestamp_epoch, ?), ?),
			is_group = ?, updated_at = CASE WHEN last_message_timestamp_epoch IS NULL OR last_message_timestamp_epoch < ? THEN ? ELSE updated_at END
			WHERE jid = ?`,
			latest.epoch, message.ID, latest.epoch, message.Text, latest.epoch, message.Timestamp,
			latest.epoch, message.SenderID, latest.epoch, latest.epoch,
			boolToInt(strings.HasSuffix(chatJID, "@g.us")), latest.epoch, time.Now().Format(time.RFC3339), chatJID)
		if err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return inserted, nil
}

func (s *UserDataStore) GetUnreadInboundMessages(chatJID string, messageIDs []string) ([]Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	start := time.Now()
	var rows *sql.Rows
	var err error
	if len(messageIDs) == 0 {
		rows, err = s.db.Query(`SELECT id, sender_jid, timestamp FROM messages WHERE chat_jid = ? AND unread = 1 ORDER BY timestamp_epoch ASC, id ASC`, chatJID)
	} else {
		placeholders := strings.TrimRight(strings.Repeat("?,", len(messageIDs)), ",")
		args := []any{chatJID}
		for _, id := range messageIDs {
			args = append(args, id)
		}
		rows, err = s.db.Query(`SELECT id, sender_jid, timestamp FROM messages WHERE chat_jid = ? AND id IN (`+placeholders+`) AND unread = 1 ORDER BY timestamp_epoch ASC, id ASC`, args...)
	}
	if err != nil {
		log.Printf("[store] GetUnreadInboundMessages(%s) query error: %v (%v)", chatJID, err, time.Since(start))
		return nil, err
	}
	defer rows.Close()

	var messages []Message
	for rows.Next() {
		var message Message
		message.ChatJID = chatJID
		if err := rows.Scan(&message.ID, &message.SenderID, &message.Timestamp); err != nil {
			log.Printf("[store] GetUnreadInboundMessages(%s) row scan error: %v (%v)", chatJID, err, time.Since(start))
			return nil, err
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[store] GetUnreadInboundMessages(%s) rows error: %v (%v)", chatJID, err, time.Since(start))
		return nil, err
	}

	log.Printf("[store] GetUnreadInboundMessages(%s) -> %d messages (%v)", chatJID, len(messages), time.Since(start))
	return messages, nil
}

func (s *UserDataStore) MarkChatRead(chatJID string, messageIDs []string) (int, error) {
	return s.markChatRead(chatJID, messageIDs, false, false)
}

func (s *UserDataStore) markChatRead(chatJID string, messageIDs []string, wholeChat, fromSelfReceipt bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	start := time.Now()
	if len(messageIDs) == 0 && !wholeChat {
		var unreadCount int
		err := s.db.QueryRow(`SELECT unread_count FROM chats WHERE jid = ?`, chatJID).Scan(&unreadCount)
		return unreadCount, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		log.Printf("[store] MarkChatRead begin tx error : %v (%v) ", err, time.Since(start))
		return 0, err
	}
	stmt, err := tx.Prepare(`UPDATE messages SET status = 'read', unread = 0, revision = ? WHERE chat_jid = ? AND id = ? AND unread = 1`)
	if err != nil {
		tx.Rollback()
		log.Printf("[store] MarkChatRead(%s) preparer errorr: %v (%v)", chatJID, err, time.Since(start))
		return 0, err
	}
	defer stmt.Close()

	updatedCount := int64(0)
	for _, id := range messageIDs {
		revision, err := nextMessageRevision(tx)
		if err != nil {
			tx.Rollback()
			return 0, err
		}
		result, err := stmt.Exec(revision, chatJID, id)
		if err != nil {
			tx.Rollback()
			log.Printf("[store] MarkChatRead(%s) update message %s error : %v (%v) ", chatJID, id, err, time.Since(start))
			return 0, err

		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			tx.Rollback()
			log.Printf("[store] MarkChatRead(%s) rows affected for message %s error : %v (%v) ", chatJID, id, err, time.Since(start))
			return 0, err
		}
		if fromSelfReceipt && rowsAffected == 0 {
			// Record explicit reads of inbound history without charging the badge.
			if _, err := tx.Exec(`UPDATE messages SET status = 'read', revision = ?
				WHERE chat_jid = ? AND id = ? AND is_from_me = 0 AND status != 'read'`,
				revision, chatJID, id); err != nil {
				tx.Rollback()
				return 0, err
			}
		}
		updatedCount += rowsAffected
	}
	var unreadCount int
	if _, err := tx.Exec(`
		UPDATE chats
		SET unread_count = CASE WHEN ? THEN (
			SELECT COUNT(*) FROM messages WHERE chat_jid = ? AND unread = 1
		) ELSE MAX(unread_count - ?, 0) END,
		read_through_end = MAX(read_through_end, ?),
		updated_at = ?
		WHERE jid = ?`, wholeChat, chatJID, updatedCount, wholeChat, time.Now().Format(time.RFC3339), chatJID); err != nil {
		tx.Rollback()
		log.Printf("[store] MarkChatRead(%s) update chat error : %v (%v) ", chatJID, err, time.Since(start))
		return 0, err
	}
	if err := tx.QueryRow(`SELECT unread_count FROM chats WHERE jid = ?`, chatJID).Scan(&unreadCount); err != nil {
		tx.Rollback()
		log.Printf("[store] MarkChatRead(%s) unread count query error : %v (%v) ", chatJID, err, time.Since(start))
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		log.Printf("[store] MarkChatRead(%s) commit error : %v (%v)", chatJID, err, time.Since(start))
		return 0, err
	}
	log.Printf("[store] MarkChatRead(%s) -> %d messages, %d unread remaining (%v)", chatJID, updatedCount, unreadCount, time.Since(start))
	return unreadCount, nil

}

type messageCursor struct {
	Version        int    `json:"v"`
	Mode           string `json:"mode"`
	TimestampEpoch int64  `json:"timestampEpoch,omitempty"`
	ID             string `json:"id,omitempty"`
	Revision       int64  `json:"revision,omitempty"`
}

func (s *UserDataStore) GetMessages(chatJID string, limit int, before, after *messageCursor) ([]Message, bool, int64, error) {
	return s.GetMessagesContext(context.Background(), chatJID, limit, before, after)
}

func (s *UserDataStore) GetMessagesContext(ctx context.Context, chatJID string, limit int, before, after *messageCursor) ([]Message, bool, int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	start := time.Now()
	var latestRevision int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM messages WHERE chat_jid = ?`, chatJID).Scan(&latestRevision); err != nil {
		return nil, false, 0, err
	}
	query := `SELECT id, sender_jid, text, timestamp, status, media_type, is_from_me, mentioned_jids, quote, revision, unread, attachment_name, ` + reactionColumns + ` FROM messages m WHERE chat_jid = ?`
	args := []any{chatJID}
	orderBy := ` ORDER BY timestamp_epoch DESC, id DESC`
	reverse := true

	if before != nil {
		query += ` AND (timestamp_epoch < ? OR (timestamp_epoch = ? AND id < ?))`
		args = append(args, before.TimestampEpoch, before.TimestampEpoch, before.ID)

	} else if after != nil && after.Mode == "after" {
		query += ` AND revision > ?`
		args = append(args, after.Revision)
		orderBy = ` ORDER BY revision ASC`
		reverse = false
	} else if after != nil && after.Mode == "afterTime" {
		query += ` AND (timestamp_epoch > ? OR (timestamp_epoch = ? AND id > ?))`
		args = append(args, after.TimestampEpoch, after.TimestampEpoch, after.ID)
		orderBy = ` ORDER BY timestamp_epoch ASC, id ASC`
		reverse = false
	}
	query += orderBy
	query += ` LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		log.Printf("[store] GetMessages(%s) query error: %v (%v)", chatJID, err, time.Since(start))
		return nil, false, 0, err
	}
	defer rows.Close()

	var messages []Message
	for rows.Next() {
		var m Message
		var quote string
		var mediaType, mentionedJIDs sql.NullString
		var isFromMe int

		if err := rows.Scan(&m.ID, &m.SenderID, &m.Text, &m.Timestamp, &m.Status, &mediaType, &isFromMe, &mentionedJIDs, &quote, &m.Revision, &m.Unread, &m.AttachmentName, &m.OwnReaction, (*reactionList)(&m.Reactions)); err != nil {
			log.Printf("[store] GetMessages(%s) row scan error: %v (%v)", chatJID, err, time.Since(start))
			return nil, false, 0, err
		}
		if mediaType.Valid {
			m.MediaType = mediaType.String
		}
		m.IsFromMe = intToBool(isFromMe)
		m.Quote = decodeQuote(quote)
		m.MentionedJIDs = decodeMentionedJIDs(mentionedJIDs.String)
		m.ChatJID = chatJID
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[store] GetMessages(%s) rows iteration error: %v (%v)", chatJID, err, time.Since(start))
		return nil, false, 0, err
	}
	hasMore := len(messages) > limit
	if hasMore {
		messages = messages[:limit]
	}
	if reverse {
		slices.Reverse(messages)
	}
	log.Printf("[store] GetMessages(%s) -> %d messages (%v)", chatJID, len(messages), time.Since(start))
	return messages, hasMore, latestRevision, nil
}

func nextMessageRevision(tx *sql.Tx) (int64, error) {
	var revision int64
	err := tx.QueryRow(`UPDATE message_revision SET revision = revision + 1 WHERE singleton = 1 RETURNING revision`).Scan(&revision)
	return revision, err
}

// Advance only. Receipts can arrive out of order or before the outgoing
// writer finds a row that a live event or history import already inserted.
func advanceOutgoingStatus(ctx context.Context, tx *sql.Tx, id, status string) error {
	result, err := tx.ExecContext(ctx, `UPDATE messages SET status = ?
		WHERE id = ? AND is_from_me = 1
		AND (status = 'pending' OR (status = 'sent' AND ? IN ('delivered', 'read'))
			OR (status = 'delivered' AND ? = 'read'))`, status, id, status, status)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil || rows == 0 {
		return err
	}
	revision, err := nextMessageRevision(tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE messages SET revision = ? WHERE id = ?`, revision, id)
	return err
}

func (s *UserDataStore) UpdateMessageStatus(messageIDs []string, status string) error {
	return s.UpdateMessageStatusContext(context.Background(), messageIDs, status)
}

func (s *UserDataStore) UpdateMessageStatusContext(ctx context.Context, messageIDs []string, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	start := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		log.Printf("[store] UpdateMessageStatus begin tx error: %v (%v)", err, time.Since(start))
		return err
	}
	defer tx.Rollback()
	for _, id := range messageIDs {
		if err := advanceOutgoingStatus(ctx, tx, id, status); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("[store] UpdateMessageStatus commit error: %v (%v)", err, time.Since(start))
		return err
	}
	return nil
}

func (s *UserDataStore) UpsertContact(contact User) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	start := time.Now()
	_, err := s.db.Exec(
		`INSERT INTO contacts (jid, name, push_name, status) VALUES (?, ?, ?, ?) ON CONFLICT(jid) DO UPDATE SET name=COALESCE(NULLIF(EXCLUDED.name, ''), name), push_name=COALESCE(NULLIF(EXCLUDED.push_name, ''), push_name), status=COALESCE(NULLIF(EXCLUDED.status, ''), status)
		WHERE (EXCLUDED.name <> '' AND name IS NOT EXCLUDED.name)
		   OR (EXCLUDED.push_name <> '' AND push_name IS NOT EXCLUDED.push_name)
		   OR (EXCLUDED.status <> '' AND status IS NOT EXCLUDED.status)`,
		contact.ID, contact.Name, contact.PushName, contact.Status,
	)
	if err != nil {
		log.Printf("[store] UpsertContact(%s) error: %v (%v)", contact.ID, err, time.Since(start))
	}
	return err
}
func (s *UserDataStore) GetContacts() ([]User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	start := time.Now()
	rows, err := s.db.Query(`SELECT c.jid, c.name, c.avatar, c.push_name, c.status,
		COALESCE(CASE WHEN c.jid LIKE '%@s.whatsapp.net' THEN c.jid END, lid_map.phone_jid, phone_map.phone_jid),
		COALESCE(CASE WHEN c.jid LIKE '%@lid' THEN c.jid END, phone_map.lid_jid)
		FROM contacts c
		LEFT JOIN jid_mappings lid_map ON lid_map.lid_jid = c.jid
		LEFT JOIN jid_mappings phone_map ON phone_map.phone_jid = c.jid`)
	if err != nil {
		log.Printf("[store] GetContacts query error: %v (%v)", err, time.Since(start))
		return nil, err
	}
	defer rows.Close()

	var contacts []User
	for rows.Next() {
		var u User
		var name, avatar, pushName, status, phoneJID, lidJID sql.NullString
		if err := rows.Scan(&u.ID, &name, &avatar, &pushName, &status, &phoneJID, &lidJID); err != nil {
			log.Printf("[store] GetContacts row scan error: %v (%v)", err, time.Since(start))
			return nil, err
		}
		if name.Valid {
			u.Name = name.String
		}
		if avatar.Valid {
			u.Avatar = avatar.String
		}
		if pushName.Valid {
			u.PushName = pushName.String
		}
		if status.Valid {
			u.Status = status.String
		}
		if phoneJID.Valid {
			u.PhoneJID = phoneJID.String
			u.PhoneNumber = phoneNumberFromJID(phoneJID.String)
		}
		if lidJID.Valid {
			u.LIDJID = lidJID.String
		}
		contacts = append(contacts, u)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[store] GetContacts rows iteration error: %v (%v)", err, time.Since(start))
		return nil, err
	}
	log.Printf("[store] GetContacts -> %d contacts (%v)", len(contacts), time.Since(start))
	return contacts, nil
}

func (s *UserDataStore) MissingAvatarCandidates() ([]avatarCandidate, error) {
	return s.MissingAvatarCandidatesPrioritized(0)
}

func (s *UserDataStore) MissingAvatarCandidatesPrioritized(recentChatLimit int) ([]avatarCandidate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.Query(`
		WITH recent_chats AS (
			SELECT jid, is_group, ROW_NUMBER() OVER (ORDER BY last_message_timestamp_epoch DESC) AS recent_rank
			FROM chats
			WHERE last_message_timestamp_epoch IS NOT NULL
			ORDER BY last_message_timestamp_epoch DESC
			LIMIT ?
		), recent_targets AS (
			SELECT jid, recent_rank FROM recent_chats
			UNION ALL
			SELECT participant.user_jid, recent_chats.recent_rank
			FROM recent_chats
			JOIN chat_participants AS participant ON participant.chat_jid = recent_chats.jid
			WHERE recent_chats.is_group = 1
			UNION ALL
			SELECT contact.jid, recent_chats.recent_rank
			FROM recent_chats
			JOIN jid_mappings AS mapping ON mapping.lid_jid = recent_chats.jid OR mapping.phone_jid = recent_chats.jid
			JOIN contacts AS contact ON contact.jid = mapping.lid_jid OR contact.jid = mapping.phone_jid
		), prioritized AS (
			SELECT jid, MIN(recent_rank) AS recent_rank
			FROM recent_targets
			GROUP BY jid
		), candidates AS (
			SELECT jid FROM contacts
			WHERE COALESCE(avatar_id, '') = '' AND COALESCE(avatar_status, '') <> 'removed'
			UNION
			SELECT jid FROM chats
			WHERE is_group = 1 AND COALESCE(avatar_id, '') = '' AND COALESCE(avatar_status, '') <> 'removed'
		)
		SELECT candidates.jid, prioritized.recent_rank IS NOT NULL AS is_recent
		FROM candidates
		LEFT JOIN prioritized ON prioritized.jid = candidates.jid
		ORDER BY is_recent DESC, prioritized.recent_rank ASC, candidates.jid ASC
	`, recentChatLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	candidates := make([]avatarCandidate, 0)
	for rows.Next() {
		var candidate avatarCandidate
		var recent int
		if err := rows.Scan(&candidate.jid, &recent); err != nil {
			return nil, err
		}
		candidate.recent = recent != 0
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return candidates, nil
}

func (s *UserDataStore) AvatarMetadata(jid string, group bool) (assetID, pictureID string, err error) {
	return s.AvatarMetadataContext(context.Background(), jid, group)
}

func (s *UserDataStore) AvatarMetadataContext(ctx context.Context, jid string, group bool) (assetID, pictureID string, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	table := "contacts"
	if group {
		table = "chats"
	}
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(avatar_id,''), COALESCE(avatar_picture_id,'') FROM `+table+` WHERE jid = ?`, jid).Scan(&assetID, &pictureID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return
}

func (s *UserDataStore) SaveAvatar(jid, assetID, pictureID string, group bool) error {
	return s.SaveAvatarContext(context.Background(), jid, assetID, pictureID, group)
}

func (s *UserDataStore) SaveAvatarContext(ctx context.Context, jid, assetID, pictureID string, group bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := "contacts"
	if group {
		table = "chats"
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO `+table+` (jid, avatar, avatar_id, avatar_picture_id, avatar_status, avatar_updated_at)
		VALUES (?, ?, ?, ?, 'ready', ?) ON CONFLICT(jid) DO UPDATE SET avatar=excluded.avatar, avatar_id=excluded.avatar_id,
		avatar_picture_id=excluded.avatar_picture_id, avatar_status='ready', avatar_updated_at=excluded.avatar_updated_at`,
		jid, "/api/avatars/"+assetID, assetID, pictureID, time.Now().UTC().Format(time.RFC3339))
	return err
}

func (s *UserDataStore) ClearAvatar(jid string, group bool) (string, error) {
	return s.ClearAvatarContext(context.Background(), jid, group)
}

func (s *UserDataStore) ClearAvatarContext(ctx context.Context, jid string, group bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := "contacts"
	if group {
		table = "chats"
	}
	var oldID string
	queryErr := s.db.QueryRowContext(ctx, `SELECT COALESCE(avatar_id,'') FROM `+table+` WHERE jid = ?`, jid).Scan(&oldID)
	if queryErr != nil && !errors.Is(queryErr, sql.ErrNoRows) {
		return "", queryErr
	}
	_, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET avatar=NULL, avatar_id=NULL, avatar_picture_id=NULL, avatar_status='removed', avatar_updated_at=? WHERE jid=?`, time.Now().UTC().Format(time.RFC3339), jid)
	return oldID, err
}

// SearchMessages performs full-text search across messages with optional filters.
// q is the FTS5 query string (supports AND, OR, NOT, "exact phrase").
// Filters: senderJID, mediaType, and afterTS are optional (pass empty string to skip).
// Returns up to limit results starting at offset.
func (s *UserDataStore) SearchMessages(q, senderJID, mediaType, afterTS string, limit, offset int) ([]Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	start := time.Now()
	log.Printf("[store] SearchMessages q=%q sender=%q media=%q after=%q limit=%d offset=%d", q, senderJID, mediaType, afterTS, limit, offset)

	var afterEpoch int64
	if afterTS != "" {
		var err error
		afterEpoch, err = timestampEpoch(afterTS)
		if err != nil {
			return nil, err
		}
	}
	query := `SELECT m.id, m.chat_jid, m.sender_jid, m.text, m.timestamp, m.status, m.media_type, m.is_from_me, ` + reactionColumns + `
		FROM messages m
		JOIN messages_fts fts ON m.rowid = fts.rowid
		WHERE messages_fts MATCH ?
		AND (? == '' OR m.sender_jid = ?)
		AND (? == '' OR m.media_type = ?)
		AND (? == '' OR m.timestamp_epoch >= ?)
		ORDER BY m.timestamp_epoch DESC
		LIMIT ? OFFSET ?`

	rows, err := s.db.Query(query, q, senderJID, senderJID, mediaType, mediaType, afterTS, afterEpoch, limit, offset)
	if err != nil {
		log.Printf("[store] SearchMessages query error: %v (%v)", err, time.Since(start))
		return nil, err
	}
	defer rows.Close()

	var messages []Message
	for rows.Next() {
		var m Message
		var mediaType sql.NullString
		var isFromMe int

		if err := rows.Scan(&m.ID, &m.ChatJID, &m.SenderID, &m.Text, &m.Timestamp, &m.Status, &mediaType, &isFromMe, &m.OwnReaction, (*reactionList)(&m.Reactions)); err != nil {
			log.Printf("[store] SearchMessages row scan error: %v (%v)", err, time.Since(start))
			return nil, err
		}
		if mediaType.Valid {
			m.MediaType = mediaType.String
		}
		m.IsFromMe = intToBool(isFromMe)
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[store] SearchMessages rows iteration error: %v (%v)", err, time.Since(start))
		return nil, err
	}
	log.Printf("[store] SearchMessages -> %d results (%v)", len(messages), time.Since(start))
	return messages, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func intToBool(i int) bool {
	return i == 1
}

func (s *UserDataStore) GetMessagesAnchoredAtOldestUnread(chatJID string, limit int) ([]Message, bool, bool, int64, error) {
	messages, hasOlder, hasNewer, latestRevision, _, err := s.GetMessagesAnchoredAtOldestUnreadContext(context.Background(), chatJID, limit)
	return messages, hasOlder, hasNewer, latestRevision, err
}

func (s *UserDataStore) GetMessagesAnchoredAtOldestUnreadContext(ctx context.Context, chatJID string, limit int) ([]Message, bool, bool, int64, string, error) {
	s.mu.RLock()
	var unreadCount int
	err := s.db.QueryRowContext(ctx, `SELECT unread_count FROM chats WHERE jid = ?`, chatJID).Scan(&unreadCount)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.mu.RUnlock()
		return nil, false, false, 0, "", err
	}
	if errors.Is(err, sql.ErrNoRows) || unreadCount <= 0 {
		s.mu.RUnlock()
		messages, hasMore, latestRevision, err := s.GetMessagesContext(ctx, chatJID, limit, nil, nil)
		return messages, hasMore, false, latestRevision, "", err
	}

	var anchorID string
	var anchorEpoch int64
	err = s.db.QueryRowContext(ctx, `
		SELECT id, timestamp_epoch FROM messages
		WHERE chat_jid = ? AND unread = 1
		ORDER BY timestamp_epoch ASC, id ASC LIMIT 1`, chatJID).Scan(&anchorID, &anchorEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		s.mu.RUnlock()
		messages, hasMore, latestRevision, err := s.GetMessagesContext(ctx, chatJID, limit, nil, nil)
		return messages, hasMore, false, latestRevision, "", err
	}
	if err != nil {
		s.mu.RUnlock()
		return nil, false, false, 0, "", err
	}

	defer s.mu.RUnlock()

	return s.anchorWindow(ctx, chatJID, limit, anchorID, anchorEpoch)
}

func (s *UserDataStore) messageWindow(ctx context.Context, chat string, limit int, anchor string) ([]Message, bool, bool, int64, string, error) {
	if anchor == "oldestUnread" {
		return s.GetMessagesAnchoredAtOldestUnreadContext(ctx, chat, limit)
	}
	id := strings.TrimPrefix(anchor, "message:")
	s.mu.RLock()
	defer s.mu.RUnlock()
	var epoch int64
	if err := s.db.QueryRowContext(ctx, "SELECT timestamp_epoch FROM messages WHERE chat_jid=? AND id=?", chat, id).Scan(&epoch); err != nil {
		return nil, false, false, 0, "", err
	}
	return s.anchorWindow(ctx, chat, limit, id, epoch)
}

func (s *UserDataStore) anchorWindow(ctx context.Context, chatJID string, limit int, anchorID string, anchorEpoch int64) ([]Message, bool, bool, int64, string, error) {
	var latestRevision int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(revision), 0) FROM messages where chat_jid = ? `, chatJID).Scan(&latestRevision); err != nil {
		return nil, false, false, 0, "", err
	}
	beforeLimit := limit / 2
	afterLimit := limit - beforeLimit

	older, hasOlder, err := s.getMessagesBeforeAnchorContext(ctx, chatJID, anchorEpoch, anchorID, beforeLimit)
	if err != nil {
		return nil, false, false, 0, "", err
	}

	newer, hasNewer, err := s.getMessagesFromAnchorContext(ctx, chatJID, anchorEpoch, anchorID, afterLimit)
	if err != nil {
		return nil, false, false, 0, "", err
	}

	messages := append(older, newer...)
	return messages, hasOlder, hasNewer, latestRevision, anchorID, nil

}

func (s *UserDataStore) getMessagesBeforeAnchorContext(ctx context.Context, chatJID string, anchorEpoch int64, anchorID string, limit int) ([]Message, bool, error) {
	if limit <= 0 {
		return []Message{}, false, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, sender_jid, text, timestamp, status, media_type, is_from_me, mentioned_jids, quote, revision, unread, attachment_name, `+reactionColumns+`
		FROM messages m
		WHERE chat_jid = ?
		  AND (timestamp_epoch < ? OR (timestamp_epoch = ? AND id < ?))
		ORDER BY timestamp_epoch DESC, id DESC
		LIMIT ?`,
		chatJID, anchorEpoch, anchorEpoch, anchorID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	messages, err := scanMessageRows(rows, chatJID)
	if err != nil {
		return nil, false, err
	}
	hasOlder := len(messages) > limit
	if hasOlder {
		messages = messages[:limit]
	}
	slices.Reverse(messages)
	return messages, hasOlder, nil
}

func (s *UserDataStore) getMessagesFromAnchorContext(ctx context.Context, chatJID string, anchorEpoch int64, anchorID string, limit int) ([]Message, bool, error) {
	if limit <= 0 {
		return []Message{}, false, nil
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, sender_jid, text, timestamp, status, media_type, is_from_me, mentioned_jids, quote, revision, unread, attachment_name, `+reactionColumns+`
		FROM messages m
		WHERE chat_jid = ?
		  AND (timestamp_epoch > ? OR (timestamp_epoch = ? AND id >= ?))
		ORDER BY timestamp_epoch ASC, id ASC
		LIMIT ?`, chatJID, anchorEpoch, anchorEpoch, anchorID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	messages, err := scanMessageRows(rows, chatJID)
	if err != nil {
		return nil, false, err
	}

	hasNewer := len(messages) > limit
	if hasNewer {
		messages = messages[:limit]
	}
	return messages, hasNewer, nil
}

func scanMessageRows(rows *sql.Rows, chatJID string) ([]Message, error) {

	var messages []Message
	for rows.Next() {
		var message Message
		var quote string
		var mediaType, mentionedJIDs sql.NullString
		var isFromMe int
		if err := rows.Scan(
			&message.ID,
			&message.SenderID,
			&message.Text,
			&message.Timestamp,
			&message.Status,
			&mediaType,
			&isFromMe,
			&mentionedJIDs, &quote,
			&message.Revision,
			&message.Unread,
			&message.AttachmentName, &message.OwnReaction, (*reactionList)(&message.Reactions),
		); err != nil {
			return nil, err
		}
		message.ChatJID = chatJID
		message.IsFromMe = intToBool(isFromMe)
		message.Quote = decodeQuote(quote)
		message.MentionedJIDs = decodeMentionedJIDs(mentionedJIDs.String)
		if mediaType.Valid {
			message.MediaType = mediaType.String
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return messages, nil

}

func decodeMentionedJIDs(encoded string) []string {
	mentionedJIDs := []string{}
	if encoded == "" {
		return mentionedJIDs
	}
	if err := json.Unmarshal([]byte(encoded), &mentionedJIDs); err != nil || mentionedJIDs == nil {
		return []string{}
	}
	return mentionedJIDs
}

func (s *UserDataStore) SetChatMuted(ctx context.Context, chatID string, muted bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	result, err := s.db.ExecContext(ctx, `UPDATE chats SET is_muted = ?, mute_until = NULL WHERE jid = ?`, muted, chatID)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err == nil && updated == 0 {
		return sql.ErrNoRows
	}
	return err
}

type messageNotification struct {
	ChatName    string `json:"chatName"`
	Text        string `json:"text"`
	UnreadCount int    `json:"unreadCount"`
}

func (s *UserDataStore) GetMessageNotification(ctx context.Context, chatID, messageID string) (messageNotification, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var notification messageNotification
	var isGroup bool
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(c.name, ''), NULLIF(contact.name, ''), NULLIF(contact.push_name, ''), c.jid),
		       COALESCE(m.text, ''), c.unread_count, COALESCE(c.is_group, 0)
		FROM chats c
		JOIN messages m ON m.chat_jid = c.jid AND m.id = ?
		LEFT JOIN contacts contact ON contact.jid = c.jid
		WHERE c.jid = ? AND c.jid <> ? AND c.is_muted = 0 AND m.is_from_me = 0 AND m.status <> 'read'
	`, messageID, chatID, types.StatusBroadcastJID.String()).Scan(
		&notification.ChatName, &notification.Text, &notification.UnreadCount, &isGroup,
	)
	if err != nil {
		return notification, err
	}
	if !isGroup {
		contact, found, err := s.resolveContactContextLocked(ctx, chatID)
		if err != nil {
			log.Printf("[store] failed to resolve contact for notification chat %s: %v", chatID, err)
		} else if found && (contact.Name != "" || contact.PushName != "") {
			notification.ChatName = contactDisplayName(contact, chatID)
		}
	}
	return notification, nil
}
