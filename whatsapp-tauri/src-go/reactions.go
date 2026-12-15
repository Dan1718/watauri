package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"

	"github.com/rivo/uniseg"
	"go.mau.fi/whatsmeow/types"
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
	if err = store.saveReaction(context.WithoutCancel(ctx), chat, body.ID, *body.Emoji); err != nil {
		writeJSONError(w, "Reaction sent but could not be saved", 500)
		return
	}
	publishRealtime(RealtimeEvent{Type: "message", ChatID: chat, MessageIDs: []string{body.ID}})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(true)
}

func (s *UserDataStore) saveReaction(ctx context.Context, chat, id, emoji string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	revision, err := nextMessageRevision(tx)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE messages SET own_reaction=?, revision=? WHERE chat_jid=? AND id=?`, emoji, revision, chat, id); err != nil {
		return err
	}
	return tx.Commit()
}
