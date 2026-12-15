package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Quote every term so punctuation and words like OR never become FTS operators.
var searchWords = regexp.MustCompile(`[\pL\pN\pM\p{Co}]+`)

func searchExpression(text string) string {
	var terms []string
	for i, part := range strings.Split(text, `"`) {
		words := searchWords.FindAllString(part, -1)
		if i%2 == 1 && len(words) > 0 {
			terms = append(terms, `"`+strings.Join(words, " ")+`"`)
		} else {
			for _, word := range words {
				terms = append(terms, `"`+word+`"*`)
			}
		}
	}
	return strings.Join(terms, " ")
}

type messageSearch struct {
	expression, chat, media string
	senders                 []string
	after, before           *int64
	limit, offset           int
}

func handleMessageSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	q := r.URL.Query()
	f := messageSearch{chat: q.Get("chatId"), media: q.Get("mediaType"), senders: q["senderId"], limit: 30}
	invalid := func() { http.Error(w, "Invalid message search", http.StatusBadRequest) }
	if len(q.Get("q")) > 512 || len(f.senders) > 3 {
		invalid()
		return
	}
	for _, id := range f.senders {
		if id == "" || (id == "me" && len(f.senders) != 1) {
			invalid()
			return
		}
	}
	switch f.media {
	case "", "image", "video", "audio", "document":
	default:
		invalid()
		return
	}
	for name, dest := range map[string]*int{"limit": &f.limit, "offset": &f.offset} {
		if q.Has(name) {
			n, err := strconv.Atoi(q.Get(name))
			if err != nil || n < 0 {
				invalid()
				return
			}
			*dest = n
		}
	}
	if f.limit < 1 || f.limit > 100 {
		invalid()
		return
	}
	for name, dest := range map[string]**int64{"after": &f.after, "before": &f.before} {
		if q.Has(name) {
			instant, err := time.Parse(time.RFC3339Nano, q.Get(name))
			ts := instant.UnixNano()
			if err != nil || !time.Unix(0, ts).Equal(instant) {
				invalid()
				return
			}
			*dest = &ts
		}
	}
	if f.after != nil && f.before != nil && *f.after >= *f.before {
		invalid()
		return
	}
	f.expression = searchExpression(q.Get("q"))
	w.Header().Set("Content-Type", "application/json")
	if f.expression == "" && (strings.TrimSpace(q.Get("q")) != "" || (len(f.senders) == 0 && f.media == "" && f.after == nil && f.before == nil)) {
		json.NewEncoder(w).Encode([]Message{})
		return
	}
	messages, err := store.SearchMessages(r.Context(), f)
	if err != nil {
		http.Error(w, "Message search failed", 500)
		return
	}
	json.NewEncoder(w).Encode(messages)
}

func (s *UserDataStore) SearchMessages(ctx context.Context, f messageSearch) ([]Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	query := `SELECT m.id,m.chat_jid,m.sender_jid,coalesce(m.text,''),m.timestamp,m.status,coalesce(m.media_type,''),m.is_from_me,coalesce(m.attachment_name,'')
 FROM messages m`
	var args []any
	if f.expression != "" {
		query += ` JOIN messages_fts ON messages_fts.rowid=m.rowid`
	}
	query += ` WHERE m.chat_jid!='status@broadcast' AND m.change_kind IN ('','edit')`
	add := func(clause string, value any) {
		query += " AND " + clause
		args = append(args, value)
	}
	if f.expression != "" {
		add("messages_fts MATCH ?", f.expression)
	}
	if f.chat != "" {
		add("m.chat_jid=?", f.chat)
	}
	if f.media != "" {
		add("m.media_type=?", f.media)
	}
	if f.after != nil {
		add("m.timestamp_epoch>=?", *f.after)
	}
	if f.before != nil {
		add("m.timestamp_epoch<?", *f.before)
	}
	if len(f.senders) > 0 {
		if f.senders[0] == "me" {
			query += " AND m.is_from_me=1"
		} else {
			query += " AND m.sender_jid IN (?" + strings.Repeat(",?", len(f.senders)-1) + ")"
			for _, id := range f.senders {
				args = append(args, id)
			}
		}
	}
	query += " ORDER BY m.timestamp_epoch DESC,m.id DESC LIMIT ? OFFSET ?"
	rows, err := s.db.QueryContext(ctx, query, append(args, f.limit, f.offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.ChatJID, &m.SenderID, &m.Text, &m.Timestamp, &m.Status, &m.MediaType, &m.IsFromMe, &m.AttachmentName); err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}
