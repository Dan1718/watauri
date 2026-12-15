package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
)

const (
	defaultMessageLimit = 100
	maxMessageLimit     = 200
	maxMessageTextBytes = 4096
)

func withCORS(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		traceCtx, finishTrace := traceStart(r.Context(), "http.request", map[string]any{"method": r.Method, "route": traceRoute(r.URL.Path)})
		r = r.WithContext(traceCtx)
		var tracked *traceResponseWriter
		var responseWriter http.ResponseWriter = w
		if traceEnabled {
			tracked = &traceResponseWriter{ResponseWriter: w}
			responseWriter = tracked
		}
		log.Printf("[http] %s %s from %s", r.Method, r.URL.Path, r.RemoteAddr)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
		if r.Method == http.MethodOptions {
			responseWriter.WriteHeader(http.StatusNoContent)
			log.Printf("[http] OPTIONS %s -> 204 (%v)", r.URL.Path, time.Since(start))
			finishTrace(nil)
			if tracked != nil {
				traceEvent(r.Context(), "http.response", map[string]any{"status": tracked.statusCode(), "bytes": tracked.bytes})
			}
			return
		}
		h(responseWriter, r)
		log.Printf("[http] %s %s -> done (%v)", r.Method, r.URL.Path, time.Since(start))
		finishTrace(nil)
		if tracked != nil {
			traceEvent(r.Context(), "http.response", map[string]any{"status": tracked.statusCode(), "bytes": tracked.bytes})
		}
	}
}

type traceResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *traceResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *traceResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(data)
	w.bytes += n
	return n, err
}

func (w *traceResponseWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *traceResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *traceResponseWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func traceRoute(path string) string {
	switch {
	case path == "/api/chats", path == "/api/messages/search":
		return path
	case strings.HasPrefix(path, "/api/chats/"):
		suffix := strings.TrimPrefix(path, "/api/chats/")
		if strings.HasSuffix(suffix, "/reactions") {
			return "/api/chats/:id/reactions"
		}
		if strings.HasSuffix(suffix, "/pins") {
			return "/api/chats/:id/pins"
		}
		if strings.HasSuffix(suffix, "/send") {
			return "/api/chats/:id/send"
		}
		if strings.HasSuffix(suffix, "/read") {
			return "/api/chats/:id/read"
		}
		if strings.HasSuffix(suffix, "/pin") {
			return "/api/chats/:id/pin"
		}
		if strings.HasSuffix(suffix, "/mute") {
			return "/api/chats/:id/mute"
		}
		if strings.HasSuffix(suffix, "/notification") {
			return "/api/chats/:id/notification"
		}
		return "/api/chats/:id/messages"
	case path == "/api/media/upload":
		return "/api/media/upload"
	case strings.HasPrefix(path, "/api/avatars/"):
		return "/api/avatars/:id"
	default:
		return path
	}
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	mode := "go"
	if wa.GetStatus() == "connected" {
		mode = "whatsmeow"
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"name":   "whatsapp-tauri",
		"status": "ok",
		"mode":   mode,
	})
	log.Printf("[http] GET /health -> mode=%s", mode)
}

func handleChats(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/chats" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	storeCtx, finishStore := traceStart(r.Context(), "api.chats.store_and_assemble", nil)
	params := r.URL.Query()
	ids := params["id"]
	if len(ids) > 200 {
		http.Error(w, "too many chat IDs", http.StatusBadRequest)
		return
	}
	chats, err := store.queryChats(storeCtx, ids, params.Get("summary") != "1")
	finishStore(err)
	if err != nil {
		log.Printf("[http] GET /api/chats error: %v", err)
		http.Error(w, `{"error":"failed to fetch chats"}`, http.StatusInternalServerError)
		return
	}
	if chats == nil {
		chats = []Chat{}
	}
	_, finishEncode := traceStart(r.Context(), "api.chats.encode", map[string]any{"chat_count": len(chats)})
	err = json.NewEncoder(w).Encode(chats)
	finishEncode(err)
	log.Printf("[http] GET /api/chats -> %d chats", len(chats))
}

func handleMessages(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/chats/")
	parts := strings.Split(path, "/")
	if path == r.URL.Path || parts[0] == "" || len(parts) > 2 {
		http.NotFound(w, r)
		return
	}
	chatID := parts[0]
	if len(parts) == 2 {
		switch parts[1] {
		case "forward":
			handleForward(w, r, chatID)
			return
		case "change":
			handleMessageChange(w, r, chatID)
			return
		case "reactions":
			handleReaction(w, r, chatID)
			return
		case "pins":
			handlePins(w, r, chatID)
			return
		case "send":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			handleSendMessage(w, r, chatID)
			return
		case "reminder":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			handleUnreadReminder(w, r, chatID)
			return
		case "archive":
			if r.Method != http.MethodPut {
				methodNotAllowed(w, http.MethodPut)
				return
			}
			handleChatArchive(w, r, chatID)
			return
		case "pin":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, r.Method, http.MethodPost)
				return
			}
			handleChatPin(w, r, chatID)
			return
		case "mute":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			handleChatMute(w, r, chatID)
			return
		case "notification":
			if r.Method != http.MethodGet {
				methodNotAllowed(w, http.MethodGet)
				return
			}
			handleMessageNotification(w, r, chatID)
			return
		case "read":
			if r.Method != http.MethodPost {
				methodNotAllowed(w, http.MethodPost)
				return
			}
			handleReadMessage(w, r, chatID)
			return
		default:
			http.NotFound(w, r)
			return
		}
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	log.Printf("[http] GET /api/chats/%s/messages", chatID)

	w.Header().Set("Content-Type", "application/json")
	limit, before, after, anchor, err := messagePageParams(r)

	if err != nil {
		http.Error(w, `{"error":"invalid pagination parameters"}`, http.StatusBadRequest)
		return
	}
	if anchor != "" {
		messagesCtx, finishMessages := traceStart(r.Context(), "api.messages.query_anchor", map[string]any{"limit": limit})
		messages, hasOlder, hasNewer, latestRevision, anchorMessageID, err := store.messageWindow(messagesCtx, chatID, limit, anchor)
		finishMessages(err)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSONError(w, "Message unavailable", 404)
			return
		}
		if err != nil {
			log.Printf("[http] GET /api/chats/%s error: %v", chatID, err)
			http.Error(w, `{"error":"failed to fetch messages"}`, http.StatusInternalServerError)
			return
		}
		if messages == nil {
			messages = []Message{}
		}

		var olderCursor *string
		var newerCursor *string
		if len(messages) > 0 {
			if hasOlder {
				olderCursor = beforeMessageCursor(messages[0])
			}
			if hasNewer {
				newerCursor = afterTimeMessageCursor(messages[len(messages)-1])
			}
		}

		_, finishEncode := traceStart(r.Context(), "api.messages.encode", map[string]any{"message_count": len(messages)})
		encodeErr := json.NewEncoder(w).Encode(MessagePage{
			Messages:        messages,
			AnchorMessageID: anchorMessageID,
			NextCursor:      olderCursor,
			LatestCursor:    latestRevisionCursor(latestRevision),
			HasMore:         hasOlder,
			OlderCursor:     olderCursor,
			NewerCursor:     newerCursor,
			HasOlder:        hasOlder,
			HasNewer:        hasNewer,
		})
		finishEncode(encodeErr)

		log.Printf("[http] GET /api/chats/%s -> %d anchored messages", chatID, len(messages))
		return
	}
	messagesCtx, finishMessages := traceStart(r.Context(), "api.messages.query", map[string]any{"limit": limit})
	messages, hasMore, latestRevision, err := store.GetMessagesContext(messagesCtx, chatID, limit, before, after)
	finishMessages(err)
	if err != nil {
		log.Printf("[http] GET /api/chats/%s error: %v", chatID, err)
		http.Error(w, `{"error":"failed to fetch messages"}`, http.StatusInternalServerError)
		return
	}
	if messages == nil {
		messages = []Message{}
	}
	var nextCursor *string
	revision := latestRevision
	if after != nil && after.Mode == "after" && (hasMore || len(messages) == 0) {
		revision = after.Revision
		if len(messages) > 0 {
			revision = messages[len(messages)-1].Revision
		}
	}
	latest := encodeMessageCursor(messageCursor{Version: 1, Mode: "after", Revision: revision})
	latestCursor := &latest
	var olderCursor *string
	var newerCursor *string
	hasOlder := false
	hasNewer := false
	if hasMore && len(messages) > 0 {
		message := messages[0]
		cursor := messageCursor{Version: 1, Mode: "before", ID: message.ID}
		if after != nil && after.Mode == "after" {
			message = messages[len(messages)-1]
			cursor = messageCursor{Version: 1, Mode: "after", Revision: message.Revision}
		} else if after != nil && after.Mode == "afterTime" {
			message = messages[len(messages)-1]
			cursor = messageCursor{Version: 1, Mode: "afterTime", ID: message.ID}
			epoch, _ := timestampEpoch(message.Timestamp)
			cursor.TimestampEpoch = epoch
			hasNewer = true
		} else {
			epoch, _ := timestampEpoch(message.Timestamp)
			cursor.TimestampEpoch = epoch
			hasOlder = true
		}
		encoded := encodeMessageCursor(cursor)
		nextCursor = &encoded
		if hasNewer {
			newerCursor = nextCursor
		} else if hasOlder {
			olderCursor = nextCursor
		}
	}
	_, finishEncode := traceStart(r.Context(), "api.messages.encode", map[string]any{"message_count": len(messages)})
	encodeErr := json.NewEncoder(w).Encode(MessagePage{Messages: messages, NextCursor: nextCursor, LatestCursor: latestCursor, HasMore: hasMore, OlderCursor: olderCursor, NewerCursor: newerCursor, HasOlder: hasOlder, HasNewer: hasNewer})
	finishEncode(encodeErr)
	log.Printf("[http] GET /api/chats/%s -> %d messages", chatID, len(messages))
}

func messagePageParams(r *http.Request) (int, *messageCursor, *messageCursor, string, error) {
	limit := defaultMessageLimit
	query := r.URL.Query()
	anchor := ""
	if values, ok := query["anchor"]; ok {
		if len(values) != 1 || (values[0] != "oldestUnread" && !(strings.HasPrefix(values[0], "message:") && len(values[0]) > 8 && len(values[0]) <= 256)) {
			return 0, nil, nil, "", errors.New("invalid anchor")
		}
		anchor = values[0]
	}
	if values, ok := query["limit"]; ok {
		if len(values) != 1 {
			return 0, nil, nil, "", errors.New("invalid limit")
		}
		parsed, err := strconv.Atoi(values[0])
		if err != nil || parsed < 1 || parsed > maxMessageLimit {
			return 0, nil, nil, "", errors.New("invalid limit")
		}
		limit = parsed
	}

	if _, hasBefore := query["before"]; hasBefore {
		if _, hasAfter := query["after"]; hasAfter {
			return 0, nil, nil, "", errors.New("before and after are mutually exclusive")
		}
	}
	if anchor != "" {
		if _, hasBefore := query["before"]; hasBefore {
			return 0, nil, nil, "", errors.New("anchor and before are mutually exclusive")
		}
		if _, hasAfter := query["after"]; hasAfter {
			return 0, nil, nil, "", errors.New("anchor and after are mutually exclusive")
		}
	}
	before, err := decodeMessageCursorParam(query, "before", "before")
	if err != nil {
		return 0, nil, nil, "", err
	}
	after, err := decodeMessageCursorParam(query, "after", "")
	return limit, before, after, anchor, err
}

func decodeMessageCursorParam(query map[string][]string, name, mode string) (*messageCursor, error) {
	values, ok := query[name]
	if !ok {
		return nil, nil
	}
	if len(values) != 1 || values[0] == "" {
		return nil, errors.New("invalid cursor")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(values[0])
	if err != nil {
		return nil, errors.New("invalid cursor")
	}
	var cursor messageCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.Version != 1 {
		return nil, errors.New("invalid cursor")
	}
	if mode != "" && cursor.Mode != mode {
		return nil, errors.New("invalid cursor")
	}
	if mode == "" && cursor.Mode != "after" && cursor.Mode != "afterTime" {
		return nil, errors.New("invalid cursor")
	}
	if cursor.Mode == "before" && (cursor.ID == "" || cursor.TimestampEpoch == 0 || cursor.Revision != 0) {
		return nil, errors.New("invalid cursor")
	}
	if cursor.Mode == "after" && (cursor.ID != "" || cursor.TimestampEpoch != 0 || cursor.Revision < 0) {
		return nil, errors.New("invalid cursor")
	}
	if cursor.Mode == "afterTime" && (cursor.ID == "" || cursor.TimestampEpoch == 0 || cursor.Revision != 0) {
		return nil, errors.New("invalid cursor")
	}
	return &cursor, nil
}

func encodeMessageCursor(cursor messageCursor) string {
	payload, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(payload)
}

func latestRevisionCursor(revision int64) *string {
	encoded := encodeMessageCursor(messageCursor{Version: 1, Mode: "after", Revision: revision})
	return &encoded
}

func beforeMessageCursor(message Message) *string {
	epoch, err := timestampEpoch(message.Timestamp)
	if err != nil {
		return nil
	}
	encoded := encodeMessageCursor(messageCursor{Version: 1, Mode: "before", TimestampEpoch: epoch, ID: message.ID})
	return &encoded
}

func afterTimeMessageCursor(message Message) *string {
	epoch, err := timestampEpoch(message.Timestamp)
	if err != nil {
		return nil
	}
	encoded := encodeMessageCursor(messageCursor{Version: 1, Mode: "afterTime", TimestampEpoch: epoch, ID: message.ID})
	return &encoded
}

func handleSendMessage(w http.ResponseWriter, r *http.Request, chatID string) {
	var body struct {
		MentionedJIDs []string `json:"mentionedJids"`
		ReplyID       string   `json:"replyToId"`
		MediaID       string   `json:"mediaId"`
		Text          string   `json:"text"`
		ClientSendID  string   `json:"clientSendId"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeJSONError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSONError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if (body.MediaID == "" && strings.TrimSpace(body.Text) == "") || len([]byte(body.Text)) > maxMessageTextBytes {
		writeJSONError(w, "text must be between 1 and 4096 bytes", http.StatusBadRequest)
		return
	}
	if len(body.MentionedJIDs) > 0 && !validMentions(chatID, body.Text, body.MentionedJIDs) {
		writeJSONError(w, "mentions require ordered group member IDs matching the text", http.StatusBadRequest)
		return
	}
	if len(body.ClientSendID) > 128 {
		writeJSONError(w, "clientSendId must be at most 128 bytes", http.StatusBadRequest)
		return
	}
	if wa == nil {
		writeJSONError(w, "WhatsApp is unavailable", http.StatusServiceUnavailable)
		return
	}
	var message Message
	var err error
	if body.MediaID == "" && (body.ReplyID != "" || len(body.MentionedJIDs) > 0) {
		message, err = wa.sendOutgoing(r.Context(), chatID, body.Text, body.ClientSendID, nil, body.ReplyID, body.MentionedJIDs...)
	} else if body.MediaID == "" {
		message, err = wa.SendText(r.Context(), chatID, body.Text, body.ClientSendID)
	} else {
		attachment := takeAttachment(body.MediaID)
		if attachment == nil {
			writeJSONError(w, "staged attachment is unavailable", http.StatusNotFound)
			return
		}
		defer attachment.close()
		if attachment.mediaKind() == whatsmeow.MediaAudio && strings.TrimSpace(body.Text) != "" {
			writeJSONError(w, "audio attachments cannot have captions. Clear the caption and try again.", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		message, err = wa.sendOutgoing(ctx, chatID, body.Text, body.ClientSendID, attachment, body.ReplyID, body.MentionedJIDs...)
	}
	if err != nil {
		log.Printf("[http] POST /api/chats/%s/send error: %v", chatID, err)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeJSONError(w, "Message unavailable", 404)
		case errors.Is(err, errInvalidChatID):
			writeJSONError(w, "invalid chat ID", http.StatusBadRequest)
		case errors.Is(err, errWAUnavailable):
			writeJSONError(w, "WhatsApp is unavailable", http.StatusServiceUnavailable)
		default:
			writeJSONError(w, "failed to send message", http.StatusBadGateway)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(message)
}

func handleReadMessage(w http.ResponseWriter, r *http.Request, chatID string) {
	var body struct {
		SendReceipt *bool    `json:"sendReceipt"`
		MessageIds  []string `json:"messageIds"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSONError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	sendReceipt := true
	if body.SendReceipt != nil {
		sendReceipt = *body.SendReceipt
	}

	if wa == nil {
		writeJSONError(w, "whatsapp is unavailable", http.StatusServiceUnavailable)
		return
	}
	unreadCount, err := wa.MarkRead(r.Context(), chatID, sendReceipt, body.MessageIds)
	if err != nil {
		log.Printf("[http] POST /api/chats/%s/read error: %v", chatID, err)
		switch {
		case errors.Is(err, errInvalidChatID):
			writeJSONError(w, "invalid chat ID", http.StatusBadRequest)
		case errors.Is(err, errWAUnavailable):
			writeJSONError(w, "WhatsApp is unavailable", http.StatusServiceUnavailable)
		case errors.Is(err, errPersistMessage):
			writeJSONError(w, "failed to update local read state", http.StatusInternalServerError)
		default:
			writeJSONError(w, "failed to mark chat read", http.StatusBadGateway)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int{"unreadCount": unreadCount})
}

func writeJSONError(w http.ResponseWriter, message string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func methodNotAllowed(w http.ResponseWriter, methods ...string) {
	w.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
}

func handleProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	profile := Profile{}
	if wa != nil {
		profile = wa.GetProfile()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(profile)
}

func requirePaired(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := wa.authSnapshot()
		if !auth.Paired {
			writeJSONError(w, "No verified WhatsApp account", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost &&
			(strings.HasSuffix(r.URL.Path, "/send") || r.URL.Path == "/api/media/upload") &&
			auth.Status != "connected" {
			writeJSONError(w, "WhatsApp is offline", http.StatusServiceUnavailable)
			return
		}
		handler(w, r)
	}
}

func handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(wa.authSnapshot())
}

func handleAuthStart(w http.ResponseWriter, r *http.Request) {
	wa.StartPairing()
	handleAuthStatus(w, r)
}

func handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	log.Println("[http] POST /api/auth/logout requested")
	err := wa.Logout()
	if err != nil {
		log.Printf("[http] POST /api/auth/logout error: %v", err)
		http.Error(w, `{"error":"logout failed"}`, http.StatusInternalServerError)
		return
	}
	log.Println("[http] POST /api/auth/logout -> 200")
	w.WriteHeader(http.StatusOK)
}

func handleAuthReset(w http.ResponseWriter, r *http.Request) {
	log.Println("[http] POST /api/auth/reset requested")
	if err := wa.ResetSession(); err != nil {
		log.Printf("[http] POST /api/auth/reset error: %v", err)
		writeJSONError(w, "session reset failed", http.StatusInternalServerError)
		return
	}
	log.Println("[http] POST /api/auth/reset -> 200 (session cleared)")
	w.WriteHeader(http.StatusOK)
}

func handleContacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	contacts, err := store.GetContacts()
	if err != nil {
		log.Printf("[http] GET /api/contacts error: %v", err)
		http.Error(w, `{"error":"failed to fetch contacts"}`, http.StatusInternalServerError)
		return
	}
	if contacts == nil {
		contacts = []User{}
	}
	json.NewEncoder(w).Encode(contacts)
	log.Printf("[http] GET /api/contacts -> %d contacts", len(contacts))
}

func handleUnreadReminder(w http.ResponseWriter, r *http.Request, chatID string) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Enabled == nil {
		writeJSONError(w, "enabled must be a boolean", http.StatusBadRequest)
		return
	}
	switch err := store.SetUnreadReminder(r.Context(), chatID, *body.Enabled); {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case err != nil:
		writeJSONError(w, "failed to update unread reminder", http.StatusInternalServerError)
	default:
		publishRealtime(RealtimeEvent{Type: "chat", ChatID: chatID})
		w.WriteHeader(http.StatusNoContent)
	}
}

func handleChatMute(w http.ResponseWriter, r *http.Request, chatID string) {
	var body struct {
		Muted *bool `json:"muted"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Muted == nil {
		writeJSONError(w, "muted must be a boolean", http.StatusBadRequest)
		return
	}
	switch err := store.SetChatMuted(r.Context(), chatID, *body.Muted); {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case err != nil:
		writeJSONError(w, "failed to update chat mute", http.StatusInternalServerError)
	default:
		publishRealtime(RealtimeEvent{Type: "chat", ChatID: chatID})
		w.WriteHeader(http.StatusNoContent)
	}
}

func handleMessageNotification(w http.ResponseWriter, r *http.Request, chatID string) {
	messageID := r.URL.Query().Get("messageId")
	if messageID == "" {
		writeJSONError(w, "messageId is required", http.StatusBadRequest)
		return
	}
	notification, err := store.GetMessageNotification(r.Context(), chatID, messageID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		w.WriteHeader(http.StatusNoContent)
	case err != nil:
		writeJSONError(w, "failed to fetch message notification", http.StatusInternalServerError)
	default:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(notification)
	}
}
