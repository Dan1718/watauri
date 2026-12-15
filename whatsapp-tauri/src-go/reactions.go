package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	"github.com/rivo/uniseg"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

var reactionSymbol = regexp.MustCompile(`[\p{So}\x{1F3FB}-\x{1F3FF}\x{20E3}\x{2190}-\x{21FF}\x{2300}-\x{27FF}\x{3030}\x{303D}\x{3297}\x{3299}\x{203C}\x{2049}\x{2122}\x{2139}]`)

func validReaction(emoji string) bool {
	return emoji == "" || (len(emoji) <= 128 && uniseg.GraphemeClusterCount(emoji) == 1 && reactionSymbol.MatchString(emoji))
}

func handleReaction(w http.ResponseWriter, r *http.Request, chat string) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	var body struct {
		ID    string  `json:"id"`
		Emoji *string `json:"emoji"`
	}
	to, err := types.ParseJID(chat)
	if err != nil || to.User == "" || (to.Server != types.GroupServer && to.Server != types.DefaultUserServer && to.Server != types.HiddenUserServer) || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil || body.ID == "" || body.Emoji == nil || !validReaction(*body.Emoji) {
		writeJSONError(w, "Invalid reaction request", 400)
		return
	}
	ctx := r.Context()
	target, err := store.messageTarget(ctx, chat, body.ID)
	if err != nil {
		writeJSONError(w, "Message unavailable", 404)
		return
	}
	sender, err := types.ParseJID(target.SenderID)
	if target.FromMe {
		sender = types.EmptyJID
	} else if err != nil || sender.User == "" || sender.Server == "" {
		writeJSONError(w, "Message sender unavailable", 400)
		return
	}
	if wa == nil {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil || !client.IsConnected() {
		writeJSONError(w, "WhatsApp unavailable", 503)
		return
	}
	wire := client.BuildReaction(to, sender, body.ID, *body.Emoji)
	if _, err = client.SendMessage(ctx, to, wire); err != nil {
		writeJSONError(w, "Could not send reaction", 502)
		return
	}
	if err = store.applyReactions(context.WithoutCancel(ctx), chat, []reactionUpdate{{target: body.ID, emoji: *body.Emoji, ms: wire.GetReactionMessage().GetSenderTimestampMS()}}); err != nil {
		writeJSONError(w, "Reaction sent but could not be saved", 500)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(true)
}

// The empty reactor identifies the account across devices and JID aliases.
// Targets may arrive in a later history chunk, so there is no message FK.
func migrateReactions(tx *sql.Tx) error {
	_, err := tx.Exec(`
        CREATE TABLE IF NOT EXISTS reactions (
            chat_jid TEXT NOT NULL, target TEXT NOT NULL, reactor TEXT NOT NULL,
            emoji TEXT NOT NULL, timestamp_ms INTEGER NOT NULL,
            PRIMARY KEY(chat_jid,target,reactor)
        ) WITHOUT ROWID;
        CREATE INDEX IF NOT EXISTS reactions_by_reactor ON reactions(reactor);
        INSERT OR IGNORE INTO reactions
            SELECT chat_jid,id,'',own_reaction,0 FROM messages WHERE own_reaction<>''`)
	return err
}

// Read both fields in the same snapshot as the message revision.
const reactionColumns = `
    COALESCE((SELECT emoji FROM reactions
        WHERE chat_jid=m.chat_jid AND target=m.id AND reactor=''),''),
    (SELECT json_group_array(json_object(
        'emoji',emoji,
        'senderId',CASE WHEN reactor='' THEN COALESCE((SELECT jid FROM cache_account WHERE singleton=1),'') ELSE reactor END,
        'timestamp',timestamp_ms/1000
    ) ORDER BY timestamp_ms,reactor)
    FROM reactions WHERE chat_jid=m.chat_jid AND target=m.id AND emoji<>'')`

// Keep removals as tombstones. Equal timestamps converge even on replay.
const reactionConflict = `
    ON CONFLICT(chat_jid,target,reactor) DO UPDATE
    SET emoji=excluded.emoji,timestamp_ms=excluded.timestamp_ms
    WHERE (excluded.timestamp_ms,excluded.emoji='',excluded.emoji) >
          (reactions.timestamp_ms,reactions.emoji='',reactions.emoji)`

// A mapping can arrive after a participant has reacted under both identities.
func mergeReactionAlias(tx *sql.Tx, lid, phone string) error {
	if _, err := tx.Exec(`INSERT INTO reactions
    SELECT chat_jid,target,?,emoji,timestamp_ms FROM reactions WHERE reactor=?`+reactionConflict, phone, lid); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM reactions WHERE reactor=?`, lid); err != nil {
		return err
	}
	// Only move pending direct reactions. Existing messages retain their chat key.
	const pending = ` WHERE chat_jid=? AND NOT EXISTS (
    SELECT 1 FROM messages m WHERE m.chat_jid=reactions.chat_jid AND m.id=reactions.target)`
	if _, err := tx.Exec(`INSERT INTO reactions
    SELECT ?,target,reactor,emoji,timestamp_ms FROM reactions`+pending+reactionConflict, phone, lid); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM reactions`+pending, lid)
	return err
}

type reactionList []Reaction

func (r *reactionList) Scan(src any) error {
	v, ok := src.(string)
	if !ok {
		return fmt.Errorf("invalid reaction list %T", src)
	}
	return json.Unmarshal([]byte(v), r)
}

type reactionUpdate struct {
	target, reactor, emoji string
	ms                     int64
}

func eventReaction(evt *events.Message) reactionUpdate {
	r := evt.Message.GetReactionMessage()
	u := reactionUpdate{target: r.GetKey().GetID(), emoji: r.GetText(), ms: r.GetSenderTimestampMS()}
	if u.ms <= 0 && !evt.Info.Timestamp.IsZero() {
		u.ms = evt.Info.Timestamp.UnixMilli()
	}
	if !evt.Info.IsFromMe {
		sender := evt.Info.Sender.ToNonAD()
		if sender.IsEmpty() && evt.Info.Chat.Server != types.GroupServer {
			sender = evt.Info.Chat.ToNonAD()
		}
		if sender.IsEmpty() {
			return reactionUpdate{}
		}
		u.reactor = sender.String()
	}
	return u
}

func historyReactions(chat types.JID, info *waWeb.WebMessageInfo) []reactionUpdate {
	var updates []reactionUpdate
	add := func(key *waCommon.MessageKey, emoji string, ms int64) {
		if key == nil {
			return
		}
		u := reactionUpdate{target: info.GetKey().GetID(), emoji: emoji, ms: ms}
		if !key.GetFromMe() {
			sender := chat
			if chat.Server == types.GroupServer {
				var err error
				sender, err = types.ParseJID(key.GetParticipant())
				if err != nil || sender.User == "" || sender.Server == "" {
					return
				}
			}
			u.reactor = sender.ToNonAD().String()
		}
		updates = append(updates, u)
	}
	for _, r := range info.GetReactions() {
		add(r.GetKey(), r.GetText(), r.GetSenderTimestampMS())
	}
	for _, a := range info.GetMessageAddOns() {
		if r := a.GetMessageAddOn().GetReactionMessage(); r != nil {
			ms := r.GetSenderTimestampMS()
			if ms == 0 {
				ms = a.GetSenderTimestampMS()
			}
			add(a.GetMessageAddOnKey(), r.GetText(), ms)
		}
	}
	return updates
}

func (s *UserDataStore) applyReactions(ctx context.Context, chat string, updates []reactionUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ids []string
	seen := make(map[string]bool)
	for _, u := range updates {
		if u.target == "" || u.ms < 0 {
			continue
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO reactions(chat_jid,target,reactor,emoji,timestamp_ms)
            VALUES(?,?,COALESCE((SELECT phone_jid FROM jid_mappings WHERE lid_jid=?),?),?,?)`+reactionConflict, chat, u.target, u.reactor, u.reactor, u.emoji, u.ms)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 || seen[u.target] {
			continue
		}
		seen[u.target] = true
		revision, err := nextMessageRevision(tx)
		if err != nil {
			return err
		}
		result, err = tx.ExecContext(ctx, `UPDATE messages SET revision=? WHERE chat_jid=? AND id=?`, revision, chat, u.target)
		if err != nil {
			return err
		}
		n, err = result.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			ids = append(ids, u.target)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(ids) > 0 {
		publishRealtime(RealtimeEvent{Type: "message", ChatID: chat, MessageIDs: ids})
	}
	return nil
}
