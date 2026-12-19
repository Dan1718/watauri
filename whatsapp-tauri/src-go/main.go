package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types"
)

const (
	defaultMessageLimit      = 100
	maxMessageLimit          = 200
	maxMessageTextBytes      = 4096
	maxChatPins              = 3
	realtimeClientBuffer     = 32
	realtimeHeartbeat        = 25 * time.Second
	historySyncFlushInterval = time.Minute
	gzipMinBytes             = 256
)

var (
	wa          *WAManager
	store       *UserDataStore
	realtimeHub = NewEventHub()
	searchWords = regexp.MustCompile(`[\pL\pN\pM\p{Co}]+`)
)

func main() {
	listener, err := net.Listen("tcp", ":8090")
	if err != nil {
		log.Fatalf("[main] Failed to bind backend: %v", err)
	}
	if file, err := os.OpenFile("sync-progress.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		syncLog = log.New(io.MultiWriter(file, log.Writer()), "", log.LstdFlags)
	}
	if store, err = newUserDataStore(); err != nil {
		log.Fatalf("[main] Failed to open userdata.db: %v", err)
	}
	if wa, err = newWAManager(store); err != nil {
		log.Fatalf("[main] Failed to create WAManager: %v", err)
	}
	go wa.sendPendingReads()
	mux := newAPIMux()
	log.Printf("[main] Listening on :8090 at %s", time.Now().Format(time.RFC3339))
	log.Fatal(http.Serve(listener, mux))
}

func newAPIMux() *http.ServeMux {
	mux := http.NewServeMux()
	authAction := func(fn func() error, errMsg string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if fn() != nil {
				writeJSONError(w, errMsg, http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		}
	}
	for pattern, handler := range map[string]http.HandlerFunc{
		"/health": func(w http.ResponseWriter, _ *http.Request) {
			mode := "go"
			if wa.authSnapshot().Status == "connected" {
				mode = "whatsmeow"
			}
			writeJSON(w, http.StatusOK, map[string]string{"name": "whatsapp-tauri", "status": "ok", "mode": mode})
		},
		"/api/auth/status": handleAuthStatus,
		"/api/auth/start":  func(w http.ResponseWriter, r *http.Request) { wa.StartPairing(); handleAuthStatus(w, r) },
		"/api/auth/logout": authAction(func() error {
			err := wa.client.Logout(context.Background())
			if err == nil {
				wa.endSession()
			}
			return err
		}, "logout failed"),
		"/api/auth/reset": authAction(func() error {
			wa.endSession()
			wa.client.Disconnect()
			return wa.client.Store.Delete(context.Background())
		}, "session reset failed"),
		"/api/messages/search": requirePaired(handleMessageSearch),
		"/api/chats":           requirePaired(handleChats),
		"/api/chats/":          requirePaired(handleMessages),
		"/api/events":          requirePaired(func(w http.ResponseWriter, r *http.Request) { handleEventsWithHub(w, r, realtimeHub) }),
		"/api/profile": requirePaired(func(w http.ResponseWriter, r *http.Request) {
			serveAPI(w, r, http.MethodGet, func() (any, error) {
				p := Profile{}
				if store != nil {
					if enabled, err := store.getReceiptSettings(); err == nil {
						p.ReadReceiptsEnabled = &enabled
					}
				}
				wa.mu.RLock()
				defer wa.mu.RUnlock()
				if wa.client == nil || wa.client.Store == nil {
					return p, nil
				}
				p.PushName = wa.client.Store.PushName
				if wa.client.Store.ID != nil {
					p.ID = wa.client.Store.ID.String()
				}
				return p, nil
			})
		}),
		"/api/read-receipts": requirePaired(handleReceiptSettings),
		"/api/contacts": requirePaired(func(w http.ResponseWriter, r *http.Request) {
			serveAPI(w, r, "", func() (any, error) {
				ids := r.URL.Query()["id"]
				if len(ids) > 200 {
					return nil, apiError{http.StatusBadRequest, "too many contact IDs"}
				}
				c, err := store.GetContactsByID(ids)
				return c, apiErr(err, 500, "failed to fetch contacts")
			})
		}),
		"/api/avatars/":     requirePaired(handleAvatar),
		"/api/media/upload": requirePaired(handleAttachmentUpload),
	} {
		mux.HandleFunc(pattern, withCORS(handler))
	}
	mux.HandleFunc("/api/media/metadata", localMedia(requirePaired(handleAttachmentMetadataBatch)))
	mux.HandleFunc("/api/media/{messageId}", localMedia(requirePaired(handleAttachmentDownload)))
	return mux
}

// --- Domain Types ---

type User struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	PushName    string `json:"pushName,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	Status      string `json:"status,omitempty"`
	PhoneNumber string `json:"phoneNumber,omitempty"`
	PhoneJID    string `json:"phoneJid,omitempty"`
	LIDJID      string `json:"lidJid,omitempty"`
	IsSaved     bool   `json:"isSaved,omitempty"`
	Rank        *int   `json:"rank,omitempty"`
}

type Reaction struct {
	Emoji     string `json:"emoji"`
	SenderID  string `json:"senderId"`
	Timestamp int64  `json:"timestamp"`
}

type GroupMention struct {
	GroupJID     string `json:"groupJid"`
	GroupSubject string `json:"groupSubject,omitempty"`
}

type Message struct {
	Change           string         `json:"change,omitempty"`
	Reactions        []Reaction     `json:"reactions,omitempty"`
	OwnReaction      string         `json:"ownReaction,omitempty"`
	Quote            *Quote         `json:"quote,omitempty"`
	Unread           bool           `json:"unread"`
	ID               string         `json:"id"`
	ClientSendID     string         `json:"clientSendId,omitempty"`
	ChatJID          string         `json:"chatJid,omitempty"`
	SenderID         string         `json:"senderId"`
	Text             string         `json:"text"`
	Timestamp        string         `json:"timestamp"`
	Status           string         `json:"status"`
	MediaType        string         `json:"mediaType,omitempty"`
	AttachmentName   string         `json:"attachmentName,omitempty"`
	MediaPayload     []byte         `json:"-"`
	IsFromMe         bool           `json:"isFromMe,omitempty"`
	MentionedJIDs    []string       `json:"mentionedJids"`
	GroupMentions    []GroupMention `json:"groupMentions,omitempty"`
	MentionsEveryone bool           `json:"mentionsEveryone,omitempty"`
	Revision         int64          `json:"-"`
}

type SearchHit struct {
	ID             string `json:"id"`
	ChatJID        string `json:"chatJid"`
	SenderID       string `json:"senderId"`
	Text           string `json:"text"`
	Timestamp      string `json:"timestamp"`
	MediaType      string `json:"mediaType,omitempty"`
	AttachmentName string `json:"attachmentName,omitempty"`
	IsFromMe       bool   `json:"isFromMe,omitempty"`
}

type Profile struct {
	ID                  string `json:"id"`
	PushName            string `json:"pushName"`
	ReadReceiptsEnabled *bool  `json:"readReceiptsEnabled,omitempty"`
}

type MessagePage struct {
	Messages        []Message `json:"messages"`
	AnchorMessageID string    `json:"anchorMessageId,omitempty"`
	NextCursor      *string   `json:"nextCursor,omitempty"`
	LatestCursor    *string   `json:"latestCursor,omitempty"`
	HasMore         bool      `json:"hasMore,omitempty"`
	OlderCursor     *string   `json:"olderCursor,omitempty"`
	NewerCursor     *string   `json:"newerCursor,omitempty"`
	HasOlder        bool      `json:"hasOlder,omitempty"`
	HasNewer        bool      `json:"hasNewer,omitempty"`
}

type GroupMetadata struct {
	Description            *string `json:"description,omitempty"`
	OwnerJID               *string `json:"ownerJid,omitempty"`
	CreatedAt              *string `json:"createdAt,omitempty"`
	IsLocked               bool    `json:"isLocked"`
	IsAnnouncement         bool    `json:"isAnnouncement"`
	IsEphemeral            bool    `json:"isEphemeral"`
	DisappearingTimer      *int    `json:"disappearingTimer,omitempty"`
	IsJoinApprovalRequired bool    `json:"isJoinApprovalRequired"`
	ParentGroupJID         *string `json:"parentGroupJid,omitempty"`
	LinkedParentJID        *string `json:"linkedParentJid,omitempty"`
	IsDefaultSubgroup      bool    `json:"isDefaultSubgroup"`
	IsSuspended            bool    `json:"isSuspended"`
	IsDeleted              bool    `json:"isDeleted"`
}

type GroupMetadataPatch struct {
	Description, OwnerJID, CreatedAt, ParentGroupJID, LinkedParentJID                                        *string
	OwnerJIDFallback                                                                                         bool
	IsLocked, IsAnnouncement, IsEphemeral, IsJoinApprovalRequired, IsDefaultSubgroup, IsSuspended, IsDeleted *bool
	DisappearingTimer                                                                                        *int
}

type Chat struct {
	ID                                                                      string         `json:"id"`
	Participants                                                            []User         `json:"participants,omitempty"`
	LastMessage                                                             *Message       `json:"lastMessage,omitempty"`
	UnreadCount                                                             int            `json:"unreadCount,omitempty"`
	UnreadCountSet, IsArchivedSet, IsStarredSet, IsCommunitySet             bool           `json:"-"`
	IsGroup                                                                 bool           `json:"isGroup,omitempty"`
	Name                                                                    *string        `json:"name,omitempty"`
	Avatar                                                                  *string        `json:"avatar,omitempty"`
	IsArchived                                                              bool           `json:"isArchived,omitempty"`
	IsStarred                                                               bool           `json:"isStarred,omitempty"`
	IsCommunity                                                             bool           `json:"isCommunity,omitempty"`
	GroupMetadata                                                           *GroupMetadata `json:"groupMetadata,omitempty"`
	LastMessageID, LastMessageText, LastMessageTimestamp, LastMessageSender string         `json:"-"`
	CanSend                                                                 bool           `json:"canSend"`
	IsMember                                                                *bool          `json:"isMember,omitempty"`
	PinChangedAt                                                            int64          `json:"pinChangedAt,omitempty"`
	IsPinned                                                                bool           `json:"isPinned,omitempty"`
	HasPins                                                                 bool           `json:"hasPins,omitempty"`
	UnreadReminder                                                          bool           `json:"unreadReminder,omitempty"`
	IsMuted                                                                 bool           `json:"isMuted,omitempty"`
	IsFavorite                                                              bool           `json:"isFavorite,omitempty"`
	IsAnnouncement                                                          bool           `json:"isAnnouncement,omitempty"`
	IsSuspended                                                             bool           `json:"isSuspended,omitempty"`
}

// --- Realtime SSE Event Hub ---

type SyncMetrics struct {
	Processed         int     `json:"processed"`
	ElapsedSeconds    int     `json:"elapsedSeconds"`
	MessagesPerSecond float64 `json:"messagesPerSecond"`
}

type RealtimeEvent struct {
	SyncState    string       `json:"syncState,omitempty"`
	Metrics      *SyncMetrics `json:"metrics,omitempty"`
	Type         string       `json:"type,omitempty"`
	Scope        string       `json:"scope,omitempty"`
	ChatID       string       `json:"chatId,omitempty"`
	MessageIDs   []string     `json:"messageIds,omitempty"`
	ClientSendID string       `json:"clientSendId,omitempty"`
	Incoming     bool         `json:"incoming,omitempty"`
	Progress     *int         `json:"progress,omitempty"`
	SyncType     string       `json:"syncType,omitempty"`
	Auth         *authState   `json:"auth,omitempty"`
}

type EventHub struct {
	mu           sync.RWMutex
	subscribers  map[chan RealtimeEvent]struct{}
	syncTypes    map[string]struct{}
	syncProgress map[string]RealtimeEvent
	pending      bool
	flushTimer   *time.Timer
}

func NewEventHub() *EventHub {
	return &EventHub{subscribers: map[chan RealtimeEvent]struct{}{}, syncTypes: map[string]struct{}{}, syncProgress: map[string]RealtimeEvent{}}
}

func (h *EventHub) flushPendingLocked() {
	if h.pending {
		h.pending = false
		h.publishLocked(RealtimeEvent{Type: "resync"})
	}
}

func (h *EventHub) BeginHistorySync(syncType string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.syncTypes[syncType]; exists {
		return
	}
	wasActive := len(h.syncTypes) > 0
	h.syncTypes[syncType] = struct{}{}
	ev := RealtimeEvent{Type: "sync", Progress: new(0), SyncType: syncType}
	h.syncProgress[syncType] = ev
	h.publishLocked(ev)
	if !wasActive {
		var flush func()
		flush = func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.syncTypes) == 0 {
				h.flushTimer = nil
				return
			}
			h.flushPendingLocked()
			h.flushTimer = time.AfterFunc(historySyncFlushInterval, flush)
		}
		h.flushTimer = time.AfterFunc(historySyncFlushInterval, flush)
	}
}

func (h *EventHub) EndHistorySync(syncType string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if delete(h.syncTypes, syncType); len(h.syncTypes) > 0 {
		return
	}
	if h.flushTimer != nil {
		h.flushTimer.Stop()
		h.flushTimer = nil
	}
	h.flushPendingLocked()
}

func trySend(ch chan RealtimeEvent, ev RealtimeEvent) bool {
	select {
	case ch <- ev:
		return true
	default:
		return false
	}
}

func (h *EventHub) Subscribe() (<-chan RealtimeEvent, func()) {
	ch := make(chan RealtimeEvent, realtimeClientBuffer)
	h.mu.Lock()
	h.subscribers[ch] = struct{}{}
	for _, ev := range h.syncProgress {
		trySend(ch, ev)
	}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() { once.Do(func() { h.mu.Lock(); delete(h.subscribers, ch); close(ch); h.mu.Unlock() }) }
}

func (h *EventHub) Publish(event RealtimeEvent) {
	if event.Type == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if event.Type == "sync" && event.SyncType != "" {
		if (event.Progress != nil && *event.Progress >= 100) || (event.SyncState != "" && event.SyncState != "running") {
			delete(h.syncProgress, event.SyncType)
		} else {
			h.syncProgress[event.SyncType] = event
		}
	}
	if !event.Incoming && len(h.syncTypes) > 0 && strings.Contains("|message|receipt|chat|contact|resync|", "|"+event.Type+"|") {
		h.pending = true
		return
	}
	h.publishLocked(event)
}

func (h *EventHub) publishLocked(event RealtimeEvent) {
	for ch := range h.subscribers {
		if trySend(ch, event) {
			continue
		}
		for draining := true; draining; {
			select {
			case <-ch:
			default:
				draining = false
			}
		}
		trySend(ch, RealtimeEvent{Type: "resync", SyncState: "reset"})
		for _, snap := range h.syncProgress {
			trySend(ch, snap)
		}
	}
}

func (h *EventHub) SubscriberCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subscribers)
}

func eventFrame(ev RealtimeEvent) string {
	kind := ev.Type
	ev.Type = ""
	payload, err := json.Marshal(ev)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("event: %s\ndata: %s\n\n", kind, payload)
}

func handleEventsWithHub(w http.ResponseWriter, r *http.Request, hub *EventHub) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	if hub == nil {
		http.Error(w, "event stream is unavailable", http.StatusServiceUnavailable)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	incomingOnly := r.URL.Query().Get("filter") == "incoming"
	updates, unsubscribe := hub.Subscribe()
	defer unsubscribe()
	for k, v := range map[string]string{"Content-Type": "text/event-stream", "Cache-Control": "no-cache, no-transform", "Connection": "keep-alive", "X-Accel-Buffering": "no"} {
		w.Header().Set(k, v)
	}
	w.WriteHeader(http.StatusOK)
	// Subscribe first so transitions during the snapshot are also queued.
	if !incomingOnly {
		snap := wa.authSnapshot()
		if _, err := io.WriteString(w, eventFrame(RealtimeEvent{Type: "auth", Auth: &snap})); err != nil {
			return
		}
	}
	flusher.Flush()
	ticker := time.NewTicker(realtimeHeartbeat)
	defer ticker.Stop()
	for {
		var chunk string
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-updates:
			if !open {
				return
			}
			if incomingOnly && (ev.Type != "message" || !ev.Incoming) {
				continue
			}
			chunk = eventFrame(ev)
		case <-ticker.C:
			chunk = ":\n\n"
		}
		if chunk != "" {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// --- HTTP Framework & Handlers ---

type apiError struct {
	code int
	msg  string
}
type statusResult struct {
	code int
	body any
}

func (e apiError) Error() string { return e.msg }
func apiErr(err error, code int, msg string) error {
	if err == nil {
		return nil
	}
	return apiError{code, msg}
}

func serveAPI(w http.ResponseWriter, r *http.Request, method string, fn func() (any, error)) {
	if method != "" && r.Method != method {
		methodNotAllowed(w, method)
		return
	}
	res, err := fn()
	if err != nil {
		var ae apiError
		if errors.As(err, &ae) {
			if ae.msg == "" {
				http.Error(w, http.StatusText(ae.code), ae.code)
			} else {
				writeJSONError(w, ae.msg, ae.code)
			}
			return
		}
		writeJSONError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	switch v := res.(type) {
	case statusResult:
		if v.code != 0 {
			writeJSON(w, v.code, v.body)
		}
	case nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if status != 0 && status != http.StatusOK {
		w.WriteHeader(status)
	}
	json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, message string, status int) {
	writeJSON(w, status, map[string]string{"error": message})
}
func methodNotAllowed(w http.ResponseWriter, methods ...string) {
	w.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
}
func handleAuthStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, wa.authSnapshot())
}
func decodeBoolField(r *http.Request, field string) (bool, bool) {
	var raw map[string]json.RawMessage
	var val bool
	return val, json.NewDecoder(r.Body).Decode(&raw) == nil && raw[field] != nil && json.Unmarshal(raw[field], &val) == nil
}

func decodeBody(w http.ResponseWriter, r *http.Request, maxBytes int64, strict, allowEmpty bool, dst any) error {
	if maxBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	}
	dec := json.NewDecoder(r.Body)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); (err != nil && !(allowEmpty && errors.Is(err, io.EOF))) || (strict && !errors.Is(dec.Decode(&struct{}{}), io.EOF)) {
		return apiError{http.StatusBadRequest, "invalid request body"}
	}
	return nil
}

func parseChatJID(raw string, knownServer bool) (types.JID, bool) {
	jid, err := types.ParseJID(raw)
	if err != nil || jid.User == "" || jid.Server == "" || (knownServer && jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer && jid.Server != types.GroupServer) {
		return types.EmptyJID, false
	}
	return jid, true
}

func activeWAClient(requireConnected bool) *whatsmeow.Client {
	if wa == nil {
		return nil
	}
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil || (requireConnected && !client.IsConnected()) {
		return nil
	}
	return client
}
func requireWAClient(requireConnected bool) (*whatsmeow.Client, error) {
	if c := activeWAClient(requireConnected); c != nil {
		return c, nil
	}
	return nil, apiError{http.StatusServiceUnavailable, "WhatsApp unavailable"}
}

func mapWAError(err error, persistMsg, fallbackMsg string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sql.ErrNoRows):
		return apiError{http.StatusNotFound, "Message unavailable"}
	case errors.Is(err, errInvalidChatID):
		return apiError{http.StatusBadRequest, "invalid chat ID"}
	case errors.Is(err, errWAUnavailable):
		return apiError{http.StatusServiceUnavailable, "WhatsApp is unavailable"}
	case persistMsg != "" && errors.Is(err, errPersistMessage):
		return apiError{http.StatusInternalServerError, persistMsg}
	default:
		return apiError{http.StatusBadGateway, fallbackMsg}
	}
}

func traceRoute(path string) string {
	for _, p := range []string{"/api/chats/", "/api/avatars/", "/api/media/"} {
		if rest, ok := strings.CutPrefix(path, p); ok {
			if _, tail, has := strings.Cut(rest, "/"); has {
				if sub, _, hasID := strings.Cut(tail, "/"); hasID {
					return p + ":id/" + sub + "/:id"
				}
				return p + ":id/" + tail
			}
			return p + ":id"
		}
	}
	return path
}

var (
	gzipWriterPool = sync.Pool{New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return zw
	}}
	wireBufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}
)

func acceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		for param := range strings.SplitSeq(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
					return false
				}
			}
		}
		return true
	}
	return false
}

func ifNoneMatchMatches(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	norm := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for tag := range strings.SplitSeq(header, ",") {
		t := strings.TrimSpace(tag)
		if t == "*" || strings.TrimPrefix(t, "W/") == norm {
			return true
		}
	}
	return false
}

type wireResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	passthrough bool
	buf         *bytes.Buffer
}

func (w *wireResponseWriter) isJSON() bool {
	return strings.HasPrefix(w.Header().Get("Content-Type"), "application/json")
}

func (w *wireResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader, w.status = true, code
	if !w.isJSON() || code == http.StatusNoContent || code == http.StatusNotModified {
		w.passthrough = true
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *wireResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.passthrough {
		return w.ResponseWriter.Write(p)
	}
	if w.buf == nil {
		w.buf = wireBufPool.Get().(*bytes.Buffer)
		w.buf.Reset()
	}
	return w.buf.Write(p)
}

func (w *wireResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *wireResponseWriter) finish(r *http.Request) {
	if w.passthrough || !w.wroteHeader {
		if w.buf != nil {
			w.buf.Reset()
			wireBufPool.Put(w.buf)
			w.buf = nil
		}
		return
	}
	var body []byte
	if w.buf != nil {
		body = w.buf.Bytes()
		defer func() {
			w.buf.Reset()
			wireBufPool.Put(w.buf)
			w.buf = nil
		}()
	}
	if r.Method == http.MethodGet && w.status == http.StatusOK {
		sum := sha256.Sum256(body)
		etag := fmt.Sprintf(`"%x"`, sum[:8])
		w.Header().Set("ETag", etag)
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		if ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
			w.Header().Del("Content-Type")
			w.Header().Del("Content-Length")
			w.ResponseWriter.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if acceptsGzip(r) && len(body) >= gzipMinBytes {
		gzBuf := wireBufPool.Get().(*bytes.Buffer)
		gzBuf.Reset()
		zw := gzipWriterPool.Get().(*gzip.Writer)
		zw.Reset(gzBuf)
		_, wErr := zw.Write(body)
		cErr := zw.Close()
		gzipWriterPool.Put(zw)
		if wErr == nil && cErr == nil && gzBuf.Len() < len(body) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Add("Vary", "Accept-Encoding")
			w.Header().Set("Content-Length", strconv.Itoa(gzBuf.Len()))
			w.ResponseWriter.WriteHeader(w.status)
			_, _ = w.ResponseWriter.Write(gzBuf.Bytes())
			gzBuf.Reset()
			wireBufPool.Put(gzBuf)
			return
		}
		gzBuf.Reset()
		wireBufPool.Put(gzBuf)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(body)
}

func withWireOptimizations(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/events" || r.Method == http.MethodOptions {
			h(w, r)
			return
		}
		ww := &wireResponseWriter{ResponseWriter: w}
		h(ww, r)
		ww.finish(r)
	}
}

func withCORS(h http.HandlerFunc) http.HandlerFunc {
	wrapped := withWireOptimizations(h)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, finish := traceStart(r.Context(), "http.request", map[string]any{"method": r.Method, "route": traceRoute(r.URL.Path)})
		defer finish(nil)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
		w.Header().Set("Access-Control-Expose-Headers", "ETag")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		wrapped(w, r.WithContext(ctx))
	}
}

func requirePaired(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := wa.authSnapshot()
		if !auth.Paired {
			writeJSONError(w, "No verified WhatsApp account", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/send") || r.URL.Path == "/api/media/upload") && auth.Status != "connected" {
			writeJSONError(w, "WhatsApp is offline", http.StatusServiceUnavailable)
			return
		}
		handler(w, r)
	}
}

func handleChats(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/chats" {
		http.NotFound(w, r)
		return
	}
	serveAPI(w, r, http.MethodGet, func() (any, error) {
		params := r.URL.Query()
		if len(params["id"]) > 200 {
			return nil, apiError{http.StatusBadRequest, "too many chat IDs"}
		}
		chats, err := store.queryChats(r.Context(), params["id"], params.Get("summary") != "1")
		return chats, apiErr(err, http.StatusInternalServerError, "failed to fetch chats")
	})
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
		routes := map[string]struct {
			method string
			fn     func(http.ResponseWriter, *http.Request, string)
		}{
			"forward": {http.MethodPost, handleForward}, "change": {http.MethodPost, handleMessageChange},
			"reactions": {http.MethodPost, handleReaction}, "pins": {"", handlePins},
			"send": {http.MethodPost, handleSendMessage}, "read": {http.MethodPost, handleReadMessage},
			"archive": {http.MethodPut, handleChatArchive}, "pin": {http.MethodPost, handleChatPin},
			"notification": {http.MethodGet, handleMessageNotification},
			"reminder": {http.MethodPost, func(w http.ResponseWriter, r *http.Request, id string) {
				handleChatBoolFlag(w, r, id, "enabled", "failed to update unread reminder", `UPDATE chats SET unread_reminder = ? WHERE jid = ?`)
			}},
			"mute": {http.MethodPost, func(w http.ResponseWriter, r *http.Request, id string) {
				handleChatBoolFlag(w, r, id, "muted", "failed to update chat mute", `UPDATE chats SET is_muted = ?, mute_until = NULL WHERE jid = ?`)
			}},
		}
		route, ok := routes[parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if route.method != "" && r.Method != route.method {
			methodNotAllowed(w, route.method)
			return
		}
		route.fn(w, r, chatID)
		return
	}
	serveAPI(w, r, http.MethodGet, func() (any, error) {
		limit, before, after, anchor, err := messagePageParams(r)
		if err != nil {
			return nil, apiError{http.StatusBadRequest, "invalid pagination parameters"}
		}
		revCursor := func(rev int64) *string {
			return new(encodeMessageCursor(messageCursor{Version: 1, Mode: "after", Revision: rev}))
		}
		timeCur := func(mode string, m Message) *string {
			if epoch, err := timestampEpoch(m.Timestamp); err == nil {
				return new(encodeMessageCursor(messageCursor{Version: 1, Mode: mode, TimestampEpoch: epoch, ID: m.ID}))
			}
			return nil
		}
		if anchor != "" {
			msgs, hasOlder, hasNewer, latestRev, anchorID, err := store.messageWindow(r.Context(), chatID, limit, anchor)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, apiError{http.StatusNotFound, "Message unavailable"}
			}
			if err != nil {
				return nil, apiError{http.StatusInternalServerError, "failed to fetch messages"}
			}
			var older, newer *string
			if len(msgs) > 0 && hasOlder {
				older = timeCur("before", msgs[0])
			}
			if len(msgs) > 0 && hasNewer {
				newer = timeCur("afterTime", msgs[len(msgs)-1])
			}
			for i := range msgs {
				msgs[i].ChatJID = ""
			}
			return MessagePage{Messages: msgs, AnchorMessageID: anchorID, NextCursor: older, LatestCursor: revCursor(latestRev), HasMore: hasOlder, OlderCursor: older, NewerCursor: newer, HasOlder: hasOlder, HasNewer: hasNewer}, nil
		}
		msgs, hasMore, rev, err := store.GetMessagesContext(r.Context(), chatID, limit, before, after)
		if err != nil {
			return nil, apiError{http.StatusInternalServerError, "failed to fetch messages"}
		}
		if after != nil && after.Mode == "after" && (hasMore || len(msgs) == 0) {
			rev = after.Revision
			if len(msgs) > 0 {
				rev = msgs[len(msgs)-1].Revision
			}
		}
		page := MessagePage{Messages: msgs, LatestCursor: revCursor(rev), HasMore: hasMore}
		if hasMore && len(msgs) > 0 {
			switch {
			case after != nil && after.Mode == "after":
				page.NextCursor = revCursor(msgs[len(msgs)-1].Revision)
			case after != nil && after.Mode == "afterTime":
				page.NextCursor = timeCur("afterTime", msgs[len(msgs)-1])
				page.NewerCursor, page.HasNewer = page.NextCursor, true
			default:
				page.NextCursor = timeCur("before", msgs[0])
				page.OlderCursor, page.HasOlder = page.NextCursor, true
			}
		}
		for i := range page.Messages {
			page.Messages[i].ChatJID = ""
		}
		return page, nil
	})
}

func messagePageParams(r *http.Request) (int, *messageCursor, *messageCursor, string, error) {
	limit, query, anchor, invalid := defaultMessageLimit, r.URL.Query(), "", errors.New("invalid pagination")
	if v, ok := query["anchor"]; ok {
		if len(v) != 1 || (v[0] != "oldestUnread" && !(strings.HasPrefix(v[0], "message:") && len(v[0]) > 8 && len(v[0]) <= 256)) {
			return 0, nil, nil, "", invalid
		}
		anchor = v[0]
	}
	if v, ok := query["limit"]; ok {
		if parsed, err := strconv.Atoi(v[0]); len(v) != 1 || err != nil || parsed < 1 || parsed > maxMessageLimit {
			return 0, nil, nil, "", invalid
		} else {
			limit = parsed
		}
	}
	if (query.Has("before") && query.Has("after")) || (anchor != "" && (query.Has("before") || query.Has("after"))) {
		return 0, nil, nil, "", invalid
	}
	decode := func(name, mode string) (*messageCursor, error) {
		values, ok := query[name]
		if !ok {
			return nil, nil
		}
		var c messageCursor
		if len(values) != 1 || values[0] == "" {
			return nil, invalid
		}
		decoded, err := base64.RawURLEncoding.DecodeString(values[0])
		if err != nil || json.Unmarshal(decoded, &c) != nil || c.Version != 1 ||
			(mode != "" && c.Mode != mode) || (mode == "" && c.Mode != "after" && c.Mode != "afterTime") ||
			(c.Mode == "after" && (c.ID != "" || c.TimestampEpoch != 0 || c.Revision < 0)) ||
			((c.Mode == "before" || c.Mode == "afterTime") && (c.ID == "" || c.TimestampEpoch == 0 || c.Revision != 0)) {
			return nil, invalid
		}
		return &c, nil
	}
	before, err := decode("before", "before")
	if err != nil {
		return 0, nil, nil, "", err
	}
	after, err := decode("after", "")
	return limit, before, after, anchor, err
}

func encodeMessageCursor(c messageCursor) string {
	payload, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(payload)
}

func handleSendMessage(w http.ResponseWriter, r *http.Request, chatID string) {
	serveAPI(w, r, "", func() (any, error) {
		var body struct {
			MentionedJIDs []string `json:"mentionedJids"`
			ReplyID       string   `json:"replyToId"`
			MediaID       string   `json:"mediaId"`
			Text          string   `json:"text"`
			ClientSendID  string   `json:"clientSendId"`
		}
		if err := decodeBody(w, r, 64<<10, true, false, &body); err != nil {
			return nil, err
		}
		if (body.MediaID == "" && strings.TrimSpace(body.Text) == "") || len(body.Text) > maxMessageTextBytes {
			return nil, apiError{http.StatusBadRequest, "text must be between 1 and 4096 bytes"}
		}
		if len(body.MentionedJIDs) > 0 && !validMentions(chatID, body.Text, body.MentionedJIDs) {
			return nil, apiError{http.StatusBadRequest, "mentions require ordered group member IDs matching the text"}
		}
		if len(body.ClientSendID) > 128 {
			return nil, apiError{http.StatusBadRequest, "clientSendId must be at most 128 bytes"}
		}
		if wa == nil {
			return nil, apiError{http.StatusServiceUnavailable, "WhatsApp is unavailable"}
		}
		var att *stagedAttachment
		ctx := r.Context()
		if body.MediaID != "" {
			if att = takeAttachment(body.MediaID); att == nil {
				return nil, apiError{http.StatusNotFound, "staged attachment is unavailable"}
			}
			defer att.close()
			if att.mediaKind() == whatsmeow.MediaAudio && strings.TrimSpace(body.Text) != "" {
				return nil, apiError{http.StatusBadRequest, "audio attachments cannot have captions. Clear the caption and try again."}
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
		}
		msg, err := wa.sendOutgoing(ctx, chatID, body.Text, body.ClientSendID, att, body.ReplyID, body.MentionedJIDs...)
		return msg, mapWAError(err, "", "failed to send message")
	})
}

func handleReadMessage(w http.ResponseWriter, r *http.Request, chatID string) {
	serveAPI(w, r, "", func() (any, error) {
		var body struct {
			SendReceipt *bool    `json:"sendReceipt"`
			MessageIds  []string `json:"messageIds"`
		}
		if err := decodeBody(w, r, 0, true, true, &body); err != nil {
			return nil, err
		}
		if wa == nil {
			return nil, apiError{http.StatusServiceUnavailable, "whatsapp is unavailable"}
		}
		unread, err := wa.MarkRead(r.Context(), chatID, body.SendReceipt == nil || *body.SendReceipt, body.MessageIds)
		return map[string]int{"unreadCount": unread}, mapWAError(err, "failed to update local read state", "failed to mark chat read")
	})
}

func searchExpression(text string) string {
	var terms []string
	for i, part := range strings.Split(text, `"`) {
		words := searchWords.FindAllString(part, -1)
		if i%2 == 1 && len(words) > 0 {
			terms = append(terms, `"`+strings.Join(words, " ")+`"`)
		} else {
			for _, w := range words {
				terms = append(terms, `"`+w+`"*`)
			}
		}
	}
	return strings.Join(terms, " ")
}

func handleMessageSearch(w http.ResponseWriter, r *http.Request) {
	serveAPI(w, r, http.MethodGet, func() (any, error) {
		q, bad := r.URL.Query(), apiError{http.StatusBadRequest, "Invalid message search"}
		f := messageSearch{chat: q.Get("chatId"), media: q.Get("mediaType"), senders: q["senderId"], limit: 30}
		if len(q.Get("q")) > 512 || len(f.senders) > 3 || (f.media != "" && !strings.Contains("|image|video|audio|document|", "|"+f.media+"|")) {
			return nil, bad
		}
		for _, id := range f.senders {
			if id == "" || (id == "me" && len(f.senders) != 1) {
				return nil, bad
			}
		}
		for name, dest := range map[string]*int{"limit": &f.limit, "offset": &f.offset} {
			if q.Has(name) {
				if n, err := strconv.Atoi(q.Get(name)); err != nil || n < 0 {
					return nil, bad
				} else {
					*dest = n
				}
			}
		}
		for name, dest := range map[string]**int64{"after": &f.after, "before": &f.before} {
			if q.Has(name) {
				t, err := time.Parse(time.RFC3339Nano, q.Get(name))
				if ts := t.UnixNano(); err != nil || !time.Unix(0, ts).Equal(t) {
					return nil, bad
				} else {
					*dest = &ts
				}
			}
		}
		if f.limit < 1 || f.limit > 100 || (f.after != nil && f.before != nil && *f.after >= *f.before) {
			return nil, bad
		}
		f.expression = searchExpression(q.Get("q"))
		if f.expression == "" && (strings.TrimSpace(q.Get("q")) != "" || (len(f.senders) == 0 && f.media == "" && f.after == nil && f.before == nil)) {
			return []SearchHit{}, nil
		}
		msgs, err := store.SearchMessages(r.Context(), f)
		if err != nil {
			return nil, apiErr(err, http.StatusInternalServerError, "Message search failed")
		}
		hits := make([]SearchHit, len(msgs))
		for i, m := range msgs {
			hits[i] = SearchHit{ID: m.ID, ChatJID: m.ChatJID, SenderID: m.SenderID, Text: m.Text, Timestamp: m.Timestamp, MediaType: m.MediaType, AttachmentName: m.AttachmentName, IsFromMe: m.IsFromMe}
		}
		return hits, nil
	})
}

func handleChatBoolFlag(w http.ResponseWriter, r *http.Request, chatID, field, errMsg, query string) {
	serveAPI(w, r, "", func() (any, error) {
		val, ok := decodeBoolField(r, field)
		if !ok {
			return nil, apiError{http.StatusBadRequest, field + " must be a boolean"}
		}
		if err := store.setChatFlag(r.Context(), query, val, chatID); errors.Is(err, sql.ErrNoRows) {
			return nil, apiError{http.StatusNotFound, ""}
		} else if err != nil {
			return nil, apiError{http.StatusInternalServerError, errMsg}
		}
		realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "meta", ChatID: chatID})
		return nil, nil
	})
}

func handleMessageNotification(w http.ResponseWriter, r *http.Request, chatID string) {
	serveAPI(w, r, "", func() (any, error) {
		messageID := r.URL.Query().Get("messageId")
		if messageID == "" {
			return nil, apiError{http.StatusBadRequest, "messageId is required"}
		}
		n, err := store.GetMessageNotification(r.Context(), chatID, messageID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return n, apiErr(err, http.StatusInternalServerError, "failed to fetch message notification")
	})
}

func parseChatBoolBody(r *http.Request, id, field string) (types.JID, bool, error) {
	jid, err := types.ParseJID(id)
	val, ok := decodeBoolField(r, field)
	if err != nil || jid.User == "" || !ok {
		return types.EmptyJID, false, apiError{http.StatusBadRequest, "expected chat ID and " + field + " boolean"}
	}
	if wa == nil {
		return types.EmptyJID, false, apiError{http.StatusServiceUnavailable, "WhatsApp unavailable"}
	}
	return jid, val, nil
}

func handleChatArchive(w http.ResponseWriter, r *http.Request, id string) {
	jid, archived, err := parseChatBoolBody(r, id, "archived")
	if err != nil {
		serveAPI(w, r, "", func() (any, error) { return nil, err })
		return
	}
	wa.chatPinWrites.Lock()
	defer wa.chatPinWrites.Unlock()
	var send func(context.Context, appstate.PatchInfo) error
	if client := activeWAClient(true); client != nil {
		send = client.SendAppState
	}
	syncChatArchive(w, r, jid, archived, send)
}

func syncChatArchive(w http.ResponseWriter, r *http.Request, jid types.JID, archived bool, send func(context.Context, appstate.PatchInfo) error) {
	serveAPI(w, r, "", func() (any, error) {
		id := jid.String()
		var current, fromMe bool
		var epoch int64
		var messageID, sender string
		store.mu.RLock()
		err := store.db.QueryRowContext(r.Context(), `SELECT c.is_archived,COALESCE(c.last_message_timestamp_epoch,0),COALESCE(m.id,''),COALESCE(m.sender_jid,''),COALESCE(m.is_from_me,0) FROM chats c LEFT JOIN messages m ON m.id=c.last_message_id AND m.chat_jid=c.jid WHERE c.jid=?`, id).Scan(&current, &epoch, &messageID, &sender, &fromMe)
		store.mu.RUnlock()
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil, apiError{http.StatusNotFound, ""}
		case err != nil:
			return nil, apiError{http.StatusInternalServerError, "failed to read chat"}
		case current == archived:
			return nil, nil
		case send == nil:
			return nil, apiError{http.StatusServiceUnavailable, "WhatsApp unavailable"}
		}
		var last time.Time
		if epoch != 0 {
			last = time.Unix(0, epoch)
		}
		var key *waCommon.MessageKey
		if messageID != "" {
			key = &waCommon.MessageKey{RemoteJID: &id, ID: &messageID, FromMe: &fromMe}
			if jid.Server == types.GroupServer && !fromMe && sender != "" {
				key.Participant = &sender
			}
		}
		patch := appstate.BuildArchive(jid, archived, last, key)
		patch.Timestamp = time.Now()
		if err := send(r.Context(), patch); err != nil {
			return nil, apiError{http.StatusBadGateway, "failed to sync archive"}
		}
		return nil, apiErr(store.applyChatArchive(jid, archived, patch.Timestamp.UnixMilli()), http.StatusInternalServerError, "failed to save archive")
	})
}

func handleChatPin(w http.ResponseWriter, r *http.Request, id string) {
	serveAPI(w, r, "", func() (any, error) {
		jid, pinned, err := parseChatBoolBody(r, id, "pinned")
		if err != nil {
			return nil, err
		}
		wa.chatPinWrites.Lock()
		defer wa.chatPinWrites.Unlock()
		var current bool
		var count int
		store.mu.RLock()
		err = store.db.QueryRowContext(r.Context(), "SELECT is_pinned,(SELECT COUNT(*) FROM chats WHERE is_pinned=1) FROM chats WHERE jid=?", id).Scan(&current, &count)
		store.mu.RUnlock()
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil, apiError{http.StatusNotFound, ""}
		case err != nil:
			return nil, apiError{http.StatusInternalServerError, "failed to read chat pins"}
		case current == pinned:
			return nil, nil
		case pinned && count >= maxChatPins:
			return nil, apiError{http.StatusConflict, "Unpin a chat first. You can pin up to three chats."}
		}
		client, err := requireWAClient(true)
		if err != nil {
			return nil, err
		}
		patch := appstate.BuildPin(jid, pinned)
		patch.Timestamp = time.Now()
		if client.SendAppState(r.Context(), patch) != nil {
			return nil, apiError{http.StatusBadGateway, "failed to sync chat pin"}
		}
		return nil, apiErr(store.applyChatPin(jid, pinned, patch.Timestamp.UnixMilli()), http.StatusInternalServerError, "failed to save chat pin")
	})
}

func handleReceiptSettings(w http.ResponseWriter, r *http.Request) {
	serveAPI(w, r, http.MethodPost, func() (any, error) {
		enabled, ok := decodeBoolField(r, "enabled")
		if !ok {
			return nil, apiError{http.StatusBadRequest, "expected enabled"}
		}
		return nil, apiErr(store.setReceiptSettings(enabled), http.StatusInternalServerError, "cannot save receipt setting")
	})
}
