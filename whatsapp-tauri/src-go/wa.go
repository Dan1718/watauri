package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var (
	errInvalidChatID  = errors.New("invalid chat ID")
	errWAUnavailable  = errors.New("WhatsApp client is unavailable")
	errPersistMessage = errors.New("failed to store message")
)

type WAManager struct {
	client            *whatsmeow.Client
	historyWrites     historyWritePriority
	chatPinWrites     sync.Mutex
	restorePinsOnce   sync.Once
	pinWrites         sync.Mutex
	outgoing          outgoingQueue
	status            string
	paired            bool
	authError         string
	qrCode            string // base64 PNG data URL of the current QR
	store             *UserDataStore
	mu                sync.RWMutex
	avatarLocks       sync.Map // JID string -> *sync.Mutex; serializes fetches and removal per avatar.
	avatarRefreshes   sync.Map // JID string -> *avatarRefreshFlight; coalesces concurrent refreshes.
	avatarSlots       chan struct{}
	avatarBackfillMu  sync.Mutex
	avatarBackfillRun bool
	pairingAttempt    uint64
	pairingQRTimeout  time.Duration // zero uses pairingQRTimeout
	getQRChannel      func(context.Context) (<-chan whatsmeow.QRChannelItem, error)
	connectForPairing func() error
	historySyncMu     sync.Mutex
	historySyncs      map[string]*historySyncStats
}

type historySyncStats struct {
	startedAt            time.Time
	traceID              string
	chunks               int
	progress             uint32
	conversationsSeen    int
	conversationsStored  int
	conversationsSkipped int
	messagesSeen         int
	messagesStored       int
	messagesSkipped      int
	pushnamesStored      int
	pushnamesSeen        int
	jidMappingsStored    int
	jidMappingsSeen      int
	jidMappingsSkipped   int
}

const pairingQRTimeout = 30 * time.Second
const latestWAVersionTimeout = 10 * time.Second

const relinkError = "The WhatsApp session ended. Restart WaTauri to link a device again."

const clientOutdatedError = "WhatsApp rejected the current client version. Restart the backend to fetch the latest version and try again."

func newWAManager(store *UserDataStore) (*WAManager, error) {
	log.Println("[wa] Opening session store: wa-session.db")
	storeContainer, err := sqlstore.New(context.Background(), "sqlite3", "file:wa-session.db?_foreign_keys=on", nil)
	if err != nil {
		return nil, err
	}

	log.Println("[wa] Looking up stored device...")
	device, err := storeContainer.GetFirstDevice(context.Background())
	if err != nil {
		log.Printf("[wa] GetFirstDevice error: %v", err)
		return nil, err
	}

	if device.ID != nil {
		log.Printf("[wa] Found stored device (ID: %v)", device.ID)
	} else {
		log.Println("[wa] No stored device found, will need QR pairing")
	}
	wastore.SetOSInfo("WaTauri", [3]uint32{0, 1, 0})
	log.Println("[wa] Linked device name set to WaTauri")

	device.Platform = "Tauri"
	log.Printf("[wa] Device platform set to %s", device.Platform)

	client := whatsmeow.NewClient(device, nil)
	client.EmitAppStateEventsOnFullSync = true
	client.InitialAutoReconnect = true
	wa := &WAManager{client: client, status: "unauthenticated", store: store, avatarSlots: make(chan struct{}, 4)}
	if device.ID != nil {
		wa.bindCache(device.ID.ToNonAD().String(), true)
	} else if err := store.bindAccount("", false); err != nil {
		return nil, fmt.Errorf("prepare cache ownership: %w", err)
	}
	syncTiming := os.Getenv("WATAURI_LOG_SYNC_TIMING") == "1"
	offline := syncMeter{notify: func(state string, metrics SyncMetrics) {
		publishRealtime(RealtimeEvent{Type: "sync", SyncType: "offline", SyncState: state, Metrics: &metrics})
	}}
	history := newHistoryQueue(wa, syncTiming)
	client.AddEventHandler(func(evt interface{}) {
		eventCtx, finishEventTrace := traceStart(context.Background(), "whatsapp.event", map[string]any{"type": fmt.Sprintf("%T", evt)})
		defer func() { finishEventTrace(nil) }()
		switch evt.(type) {
		case *events.PairSuccess, *events.Connected, *events.Disconnected, *events.ClientOutdated, *events.LoggedOut:
		default:
			if !wa.authSnapshot().Paired {
				return
			}
		}
		switch v := evt.(type) {
		case *events.PairSuccess:
			wa.bindCache(v.ID.ToNonAD().String(), false)
			if client.IsLoggedIn() {
				wa.onConnected(eventCtx)
			}
		case *events.Connected:
			wa.onConnected(eventCtx)
		case *events.Disconnected:
			offline.end("disconnected")
			wa.mu.Lock()
			if wa.paired && wa.status != "client_outdated" {
				wa.status = "offline"
				wa.authError = ""
			}
			wa.qrCode = ""
			wa.mu.Unlock()
			log.Println("[wa] Disconnected from WhatsApp")
		case *events.ClientOutdated:
			wa.mu.Lock()
			wa.status = "client_outdated"
			wa.authError = clientOutdatedError
			wa.qrCode = ""
			wa.mu.Unlock()
			log.Printf("[wa] Client version rejected by WhatsApp: %s", clientOutdatedError)
		case *events.OfflineSyncPreview:
			offline.begin(fmt.Sprintf("offline expected_messages=%d expected_receipts=%d", v.Messages, v.Receipts), nil, 0)
			if syncTiming {
				log.Printf("[wa] offline sync preview total=%d messages=%d receipts=%d", v.Total, v.Messages, v.Receipts)
			}
		case *events.OfflineSyncCompleted:
			offline.end("completed")
			if syncTiming {
				log.Printf("[wa] offline sync completed count=%d", v.Count)
			}
		case *events.Archive:
			if wa.store != nil && v.Action != nil && v.Action.Archived != nil {
				if err := wa.store.applyChatArchive(v.JID, v.Action.GetArchived(), v.Timestamp.UnixMilli()); err != nil {
					log.Printf("[wa] archive: %v", err)
				}
			}
		case *events.UnarchiveChatsSetting:
			if wa.store != nil && v.Action != nil && v.Action.UnarchiveChats != nil {
				if err := wa.store.setAutoUnarchive(v.Action.GetUnarchiveChats(), max(1, v.Timestamp.UnixMilli())); err != nil {
					log.Printf("[wa] archive setting: %v", err)
				}
			}
		case *events.DeleteForMe:
			if wa.store == nil {
				break
			}
			if err := wa.store.changeMessage(v.ChatJID.ToNonAD().String(), messageChange{Kind: "delete", ID: v.MessageID, At: v.Timestamp.UnixMilli()}); err != nil {
				log.Print(err)
			}
		case *events.Pin:
			if v.Action != nil {
				if err := wa.store.applyChatPin(v.JID, v.Action.GetPinned(), v.Timestamp.UnixMilli()); err != nil {
					log.Printf("[wa] chat pin: %v", err)
				}
			}
		case *events.Message:
			var started time.Time
			if syncTiming {
				started = time.Now()
			}
			if wa.store == nil {
				log.Println("[wa] Skipping message: store is nil")
				break
			}

			inserted := wa.handleCurrentMessage(eventCtx, v, syncTiming, started)
			offline.add(1, boolToInt(inserted), 0, 0)
		case *events.Receipt:
			log.Printf("[wa] Event: receipt type=%s ids=%v chat=%s sender=%s", v.Type, v.MessageIDs, v.Chat, v.Sender)
			if len(v.MessageIDs) > 0 && wa.store != nil {
				ids := v.MessageIDs
				newStatus := "delivered"
				if v.Type == "read" {
					newStatus = "read"
				}
				if v.Type != "read-self" {
					ids = wa.outgoing.captureReceipts(ids, newStatus)
					if len(ids) == 0 {
						break
					}
				}
				chatJID := v.Chat.String()
				if canonical, err := wa.store.CanonicalDirectChatJID(chatJID); err == nil {
					chatJID = canonical
				}
				var err error
				if v.Type == "read-self" {
					_, err = wa.store.MarkChatRead(chatJID, ids)
				} else {
					err = wa.store.UpdateMessageStatusContext(eventCtx, ids, newStatus)
				}
				if err != nil {
					log.Printf("[wa] Failed to update receipt status for %v: %v", v.MessageIDs, err)
				} else {
					publishRealtime(RealtimeEvent{Type: "receipt", ChatID: chatJID, MessageIDs: ids})
					if v.Type == "read-self" {
						publishRealtime(RealtimeEvent{Type: "chat", ChatID: chatJID})
					}
				}
			}
		case *events.Presence:
			log.Printf("[wa] Event: presence from=%s unavailable=%v lastSeen=%v", v.From, v.Unavailable, v.LastSeen)
		case *events.Picture:
			jid := v.JID.ToNonAD()
			if v.Remove {
				go wa.removeAvatar(jid, jid.Server == types.GroupServer)
			} else {
				go wa.refreshAvatar(eventCtx, jid)
			}
		case *events.GroupInfo:
			wa.handleGroupInfoEvent(v)
		case *events.JoinedGroup:
			if _, err := wa.persistGroupInfo(v.GroupInfo); err != nil {
				log.Printf("[wa] failed to persist joined group %s: %v", v.JID, err)
			}
		case *events.HistorySync:
			if wa.store != nil && v.Data != nil {
				history.enqueue(v.Data)
			}
		case *events.PushName:
			log.Printf("[wa] Event: pushName jid=%s old=%q new=%q", v.JID, v.OldPushName, v.NewPushName)
			if wa.store != nil {
				if err := wa.store.UpsertContact(User{
					ID:       v.JID.String(),
					PushName: v.NewPushName,
				}); err == nil {
					go wa.fetchMissingAvatar(eventCtx, v.JID)
					publishRealtime(RealtimeEvent{Type: "chat"})
				}
			}
		case *events.LoggedOut:
			offline.end("logged_out")
			wa.endSession()
			log.Println("[wa] Logged out (session revoked)")
		default:
			log.Printf("[wa] Event: unhandled type=%T", evt)
		}
	})

	if wa.paired {
		log.Println("[wa] Auto-connecting with stored session...")
		go func() {
			if err := wa.connect(); err != nil {
				wa.mu.Lock()
				if wa.status == "reconnecting" {
					wa.status = "offline"
				}
				wa.mu.Unlock()
				log.Printf("[wa] Auto-connect error: %v", err)
			}
		}()
	}

	return wa, nil
}

func (wa *WAManager) beginHistorySync(data *waHistorySync.HistorySync) historySyncStats {
	syncType := data.GetSyncType().String()
	wa.historySyncMu.Lock()
	if wa.historySyncs == nil {
		wa.historySyncs = make(map[string]*historySyncStats)
	}
	if wa.historySyncs[syncType] == nil {
		stats := &historySyncStats{startedAt: time.Now()}
		if traceEnabled {
			stats.traceID = newTraceID()
		}
		wa.historySyncs[syncType] = stats
		realtimeHub.BeginHistorySync(syncType)
		log.Printf("[wa] history sync started type=%s", syncType)
	}
	snapshot := *wa.historySyncs[syncType]
	wa.historySyncMu.Unlock()
	return snapshot
}

func (wa *WAManager) historySyncTraceContext(syncType string) context.Context {
	if !traceEnabled {
		return context.Background()
	}
	wa.historySyncMu.Lock()
	stats := wa.historySyncs[syncType]
	if stats == nil {
		stats = &historySyncStats{startedAt: time.Now(), traceID: newTraceID()}
		wa.historySyncs[syncType] = stats
	}
	id := stats.traceID
	wa.historySyncMu.Unlock()
	return context.WithValue(context.Background(), traceIDKey{}, id)
}

func (wa *WAManager) finishHistorySyncChunk(data *waHistorySync.HistorySync, chunk historySyncStats) {
	syncType := data.GetSyncType().String()
	wa.historySyncMu.Lock()
	stats := wa.historySyncs[syncType]
	if stats == nil {
		stats = &historySyncStats{startedAt: time.Now()}
		if traceEnabled {
			stats.traceID = newTraceID()
		}
		wa.historySyncs[syncType] = stats
	}
	stats.chunks++
	if progress := data.GetProgress(); progress > stats.progress {
		stats.progress = progress
	}
	stats.conversationsSeen += chunk.conversationsSeen
	stats.conversationsStored += chunk.conversationsStored
	stats.conversationsSkipped += chunk.conversationsSkipped
	stats.messagesSeen += chunk.messagesSeen
	stats.messagesStored += chunk.messagesStored
	stats.messagesSkipped += chunk.messagesSkipped
	stats.pushnamesStored += chunk.pushnamesStored
	stats.pushnamesSeen += chunk.pushnamesSeen
	stats.jidMappingsStored += chunk.jidMappingsStored
	stats.jidMappingsSeen += chunk.jidMappingsSeen
	stats.jidMappingsSkipped += chunk.jidMappingsSkipped

	if data.GetProgress() < 100 {
		wa.historySyncMu.Unlock()
		return
	}
	done := *stats
	delete(wa.historySyncs, syncType)
	wa.historySyncMu.Unlock()
	realtimeHub.EndHistorySync(syncType)

	elapsed := time.Since(done.startedAt)
	syncLog.Printf("[wa] history sync completed type=%s chunks=%d progress=%d conversations=%d stored=%d skipped=%d messages=%d stored=%d skipped=%d pushnames=%d/%d jidMappings=%d/%d skipped=%d duration=%s avg_msg_per_sec=%.2f",
		syncType, done.chunks, done.progress,
		done.conversationsSeen, done.conversationsStored, done.conversationsSkipped,
		done.messagesSeen, done.messagesStored, done.messagesSkipped,
		done.pushnamesStored, done.pushnamesSeen,
		done.jidMappingsStored, done.jidMappingsSeen, done.jidMappingsSkipped,
		elapsed.Round(time.Millisecond), float64(done.messagesSeen)/max(elapsed.Seconds(), 1e-9))
}

func (wa *WAManager) handleCurrentMessage(ctx context.Context, v *events.Message, syncTiming bool, started time.Time) bool {
	waiting := time.Now()
	wa.historyWrites.lockCurrent()
	defer wa.historyWrites.unlock()
	logSlowSyncWait("incoming_admission", time.Since(waiting))
	// insertMessageLocked creates the chat in the same transaction as the message.
	ok, inserted := wa.storeMessageEventContext(ctx, v, "live")
	if ok && syncTiming {
		log.Printf("[wa] message sync timing timestamp=%s handler=%v", v.Info.Timestamp.UTC().Format(time.RFC3339), time.Since(started))
	}
	return inserted
}

func dumpHistorySync(data *waHistorySync.HistorySync) {
	if data == nil || os.Getenv("WATAURI_DUMP_HISTORY_SYNC") != "1" {
		return
	}

	dir := os.Getenv("WATAURI_HISTORY_SYNC_DUMP_DIR")
	if dir == "" {
		dir = "history-sync-dumps"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[wa] failed to create history sync dump dir %s: %v", dir, err)
		return
	}

	timestamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	filename := fmt.Sprintf(
		"history-sync-%s-%s-chunk-%d.json",
		timestamp,
		data.GetSyncType().String(),
		data.GetChunkOrder(),
	)
	path := filepath.Join(dir, filename)

	payload, err := protojson.MarshalOptions{
		Multiline:       true,
		Indent:          "  ",
		EmitUnpopulated: false,
	}.Marshal(data)
	if err != nil {
		log.Printf("[wa] failed to marshal history sync dump: %v", err)
		return
	}

	if err := os.WriteFile(path, payload, 0o600); err != nil {
		log.Printf("[wa] failed to write history sync dump %s: %v", path, err)
		return
	}
	log.Printf("[wa] wrote history sync dump: %s", path)
}

// storeMessageEvent reports whether the event was handled, including duplicates.
func (wa *WAManager) storeMessageEvent(evt *events.Message, source string) bool {
	ok, _ := wa.storeMessageEventContext(context.Background(), evt, source)
	return ok
}

func (wa *WAManager) storeMessageEventContext(ctx context.Context, evt *events.Message, source string) (bool, bool) {
	if evt == nil {
		return false, false
	}
	if c, ok := eventChange(evt); ok {
		err := wa.store.changeMessage(evt.Info.Chat.ToNonAD().String(), c)
		if err != nil {
			log.Print(err)
		}
		return err == nil, false
	}
	if evt.Message.GetReactionMessage() != nil {
		chat, err := wa.store.CanonicalDirectChatJID(evt.Info.Chat.ToNonAD().String())
		if err == nil {
			err = wa.store.applyReactions(ctx, chat, []reactionUpdate{eventReaction(evt)})
		}
		if err != nil {
			log.Printf("[wa] reaction: %v", err)
			return false, false
		}
		return true, false
	}
	if evt.Message.GetPinInChatMessage() != nil {
		chat, err := wa.store.CanonicalDirectChatJID(evt.Info.Chat.String())
		if err == nil {
			err = wa.store.applyPin(chat, evt.Message, evt.Info.Timestamp)
		}
		if err != nil {
			log.Print(err)
			return false, false
		}
		publishRealtime(RealtimeEvent{Type: "chat", ChatID: chat})
		return true, false
	}
	ourMsg, ok := messageFromEvent(evt)
	if !ok {
		log.Printf("[wa] Skipping message %s: empty text, no media (reaction/receipt)", evt.Info.ID)
		return false, false
	}
	ctx, finish := traceStart(ctx, "whatsapp.persist_message", map[string]any{"source": source, "text_bytes": len(ourMsg.Text), "media_type": ourMsg.MediaType, "from_me": ourMsg.IsFromMe})
	defer func() { finish(nil) }()
	log.Printf("[wa] Event: message source=%s has_text=%v media=%s isFromMe=%v", source, ourMsg.Text != "", ourMsg.MediaType, ourMsg.IsFromMe)

	if evt.Info.Chat.Server != types.GroupServer {
		canonicalChatJID, err := wa.store.CanonicalDirectChatJID(ourMsg.ChatJID)
		if err != nil {
			log.Printf("[wa] Failed to canonicalize message chat %s: %v", ourMsg.ChatJID, err)
			return false, false
		}
		ourMsg.ChatJID = canonicalChatJID
	}
	if source == "history" && evt.Info.PushName != "" && evt.Info.Sender.User != "" && evt.Info.Sender.Server != "" {
		if err := wa.store.UpsertContact(User{ID: evt.Info.Sender.String(), PushName: evt.Info.PushName}); err != nil {
			log.Printf("[wa] failed to upsert history message pushname %s: %v", evt.Info.Sender, err)
		}
	}
	inserted, err := wa.store.insertMessageContext(ctx, ourMsg, source == "live")
	if err != nil {
		log.Printf("[wa] Failed to store message %s: %v", evt.Info.ID, err)
		return false, false
	}
	if source == "live" && inserted {
		publishRealtime(RealtimeEvent{Type: "message", ChatID: ourMsg.ChatJID, MessageIDs: []string{ourMsg.ID}, Incoming: !ourMsg.IsFromMe && ourMsg.ChatJID != types.StatusBroadcastJID.String()})
	}
	return true, inserted
}

func messageFromEvent(evt *events.Message) (Message, bool) {
	if evt == nil || evt.Message == nil {
		return Message{}, false
	}
	text := evt.Message.GetConversation()

	if text == "" {
		if ext := evt.Message.GetExtendedTextMessage(); ext != nil {
			text = ext.GetText()
		}
	}
	mediaType, caption, name, payload := attachmentFromMessage(evt.Message, !evt.IsViewOnce && !evt.IsEphemeral)
	if text == "" && !evt.IsViewOnce {
		text = caption
	}
	if text == "" && mediaType == "" {
		return Message{}, false
	}

	status := "received"

	if evt.Info.IsFromMe {
		status = "sent"
	}
	chatJID := evt.Info.Chat.String()
	ourMsg := Message{
		ID:             evt.Info.ID,
		ChatJID:        chatJID,
		SenderID:       evt.Info.Sender.String(),
		Text:           text,
		Timestamp:      evt.Info.Timestamp.Format(time.RFC3339),
		Status:         status,
		MediaType:      mediaType,
		AttachmentName: name,
		MediaPayload:   payload,
		IsFromMe:       evt.Info.IsFromMe,
		Quote:          extractQuote(evt.Message),
		MentionedJIDs:  extractMentionedJIDs(evt.Message),
	}
	return ourMsg, true
}

// extractMentionedJIDs reads the ContextInfo directly attached to a message
// payload. It deliberately does not walk into quoted messages, whose mentions
// belong to the quoted message rather than the current one.
func extractMentionedJIDs(message *waE2E.Message) []string {
	mentionedJIDs := []string{}
	if message == nil {
		return mentionedJIDs
	}

	messageReflect := message.ProtoReflect()
	fields := messageReflect.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if field.Kind() != protoreflect.MessageKind || field.IsList() || !messageReflect.Has(field) {
			continue
		}
		payload := messageReflect.Get(field).Message()
		contextField := payload.Descriptor().Fields().ByName("contextInfo")
		if contextField == nil || !payload.Has(contextField) {
			continue
		}
		contextInfo := payload.Get(contextField).Message()
		mentionField := contextInfo.Descriptor().Fields().ByName("mentionedJID")
		if mentionField == nil || !contextInfo.Has(mentionField) {
			continue
		}
		mentions := contextInfo.Get(mentionField).List()
		for j := 0; j < mentions.Len(); j++ {
			mentionedJIDs = append(mentionedJIDs, mentions.Get(j).String())
		}
	}
	return mentionedJIDs
}

func (wa *WAManager) StartPairing() {
	wa.mu.Lock()
	if wa.status != "unauthenticated" {
		wa.mu.Unlock()
		return
	}
	wa.status = "connecting"
	wa.authError = ""
	wa.qrCode = ""
	wa.pairingAttempt++
	attempt := wa.pairingAttempt
	wa.mu.Unlock()
	go wa.runPairingAttempt(attempt)
}

func (wa *WAManager) runPairingAttempt(attempt uint64) {
	getQRChannel := wa.getQRChannel
	connect := wa.connectForPairing
	if getQRChannel == nil {
		if wa.client == nil {
			wa.failPairingAttempt(attempt, "WhatsApp client is unavailable")
			return
		}
		getQRChannel = wa.client.GetQRChannel
	}
	if connect == nil {
		if wa.client == nil {
			wa.failPairingAttempt(attempt, "WhatsApp client is unavailable")
			return
		}
		connect = wa.connect
	}

	ch, err := getQRChannel(context.Background())
	if err != nil {
		wa.failPairingAttempt(attempt, fmt.Sprintf("GetQRChannel failed: %v", err))
		return
	}

	qrTimeout := wa.pairingQRTimeout
	if qrTimeout <= 0 {
		qrTimeout = pairingQRTimeout
	}
	timer := time.NewTimer(qrTimeout)
	defer timer.Stop()
	timeout := timer.C
	connectResult := make(chan error, 1)
	go func() {
		connectResult <- connect()
	}()
	gotQR := false
	for {
		select {
		case err := <-connectResult:
			connectResult = nil
			if err != nil {
				wa.failPairingAttempt(attempt, fmt.Sprintf("Connect failed: %v", err))
				return
			}
		case item, ok := <-ch:
			if !ok {
				wa.failPairingAttempt(attempt, "QR channel closed before pairing succeeded")
				return
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				png, err := qrcode.Encode(item.Code, qrcode.Medium, 256)
				if err != nil {
					wa.failPairingAttempt(attempt, fmt.Sprintf("QR encoding failed: %v", err))
					return
				}
				dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
				wa.mu.Lock()
				if wa.pairingAttempt == attempt && wa.status == "connecting" {
					wa.qrCode = dataURL
				}
				wa.mu.Unlock()
				if !gotQR {
					gotQR = true
					timer.Stop()
					timeout = nil
				}
			case "success":
				// PairSuccess binds the cache and clears the QR.
				return
			case "timeout":
				wa.failPairingAttempt(attempt, "QR code expired before pairing succeeded")
				return
			case "err-scanned-without-multidevice":
				// whatsmeow emits this warning without closing the QR channel;
				// preserve the existing behavior and continue waiting for pairing.
				log.Println("[wa] Phone doesn't have multi-device enabled")
			default:
				if item.Event == whatsmeow.QRChannelEventError {
					wa.failPairingAttempt(attempt, fmt.Sprintf("pairing error: %v", item.Error))
				} else {
					wa.failPairingAttempt(attempt, fmt.Sprintf("pairing ended with event %q", item.Event))
				}
				return
			}
		case <-timeout:
			if !gotQR {
				wa.failPairingAttempt(attempt, "no QR code received before timeout")
				return
			}
		}
	}
}

func (wa *WAManager) failPairingAttempt(attempt uint64, reason string) {
	log.Printf("[wa] Pairing attempt %d failed: %s", attempt, reason)
	wa.mu.Lock()
	if wa.pairingAttempt == attempt && wa.status == "connecting" {
		wa.status = "unauthenticated"
		wa.qrCode = ""
	}
	wa.mu.Unlock()
}

func (wa *WAManager) onConnected(ctx context.Context) {
	wa.mu.Lock()
	if !wa.paired || wa.status == "connected" {
		wa.mu.Unlock()
		return
	}
	wa.status = "connected"
	wa.authError = ""
	wa.qrCode = ""
	wa.mu.Unlock()

	log.Println("[wa] Connected to WhatsApp")
	publishRealtime(RealtimeEvent{Type: "resync"})
	go func() {
		wa.SyncGroups(ctx)
		wa.SyncContacts(ctx)
		wa.restorePinsOnce.Do(func() { wa.restoreChatPins(ctx) })
	}()
}

type authState struct {
	Status string `json:"status"`
	QR     string `json:"qr"`
	Error  string `json:"error"`
	Paired bool   `json:"paired"`
}

func (wa *WAManager) authSnapshot() authState {
	wa.mu.RLock()
	defer wa.mu.RUnlock()
	return authState{Status: wa.status, QR: wa.qrCode, Error: wa.authError, Paired: wa.paired}
}

func (wa *WAManager) bindCache(account string, legacySession bool) {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	if !legacySession && wa.status != "connecting" {
		return
	}
	err := wa.store.bindAccount(account, legacySession)
	wa.qrCode = ""
	if err != nil {
		log.Printf("[wa] Cache ownership verification failed: %v", err)
		wa.paired = false
		wa.status = "cache_unavailable"
		wa.authError = "This data directory contains a cache that cannot be verified for this account."
		return
	}
	wa.paired = true
	wa.status = "reconnecting"
	wa.authError = ""
}

var fetchWAVersionOnce sync.Once

func (wa *WAManager) connect() error {
	fetchWAVersionOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), latestWAVersionTimeout)
		defer cancel()
		version, err := whatsmeow.GetLatestVersion(ctx, nil)
		if err != nil {
			log.Printf("[wa] GetLatestVersion failed, using built-in version: %v", err)
			return
		}
		wastore.SetWAVersion(*version)
	})
	status := wa.GetStatus()
	if status != "reconnecting" && status != "connecting" {
		return context.Canceled
	}
	return wa.client.Connect()
}

func (wa *WAManager) GetStatus() string {
	wa.mu.RLock()
	defer wa.mu.RUnlock()
	return wa.status
}

func (wa *WAManager) GetQR() string {
	wa.mu.RLock()
	defer wa.mu.RUnlock()
	return wa.qrCode
}

func (wa *WAManager) GetProfile() Profile {
	wa.mu.RLock()
	defer wa.mu.RUnlock()
	if wa.client == nil || wa.client.Store == nil {
		return Profile{}
	}
	profile := Profile{PushName: wa.client.Store.PushName}
	if wa.client.Store.ID != nil {
		profile.ID = wa.client.Store.ID.String()
	}
	return profile
}

func (wa *WAManager) SyncContacts(ctx context.Context) {
	ctx, finish := traceStart(ctx, "whatsapp.sync_contacts", nil)
	defer func() { finish(nil) }()
	start := time.Now()
	wa.mu.RLock()
	client := wa.client
	store := wa.store
	wa.mu.RUnlock()

	if client == nil || client.Store == nil || store == nil {
		log.Println("[wa] Skipping contact sync: client or store is nil")
		return
	}
	contacts, err := client.Store.Contacts.GetAllContacts(ctx)
	if err != nil {
		log.Printf("[wa] Failed to load contacts from whatsmeow store : %v", err)
		return
	}
	stored := 0
	skipped := 0

	for jid, info := range contacts {
		name := info.FullName
		if name == "" {
			name = info.FirstName
		}
		if name == "" {
			name = info.BusinessName
		}
		if err := store.UpsertContact(User{
			ID:       jid.String(),
			Name:     name,
			PushName: info.PushName,
		}); err != nil {
			log.Printf("[wa] Failed to upsert synced contact %s: %v", jid, err)
			skipped++
			continue

		}
		stored++
	}
	log.Printf("[wa] Contact sync complete: stored = %d, skipped = %d, total = %d (%v)", stored, skipped, len(contacts), time.Since(start))
	wa.backfillMissingAvatars(ctx)
	if stored > 0 {
		publishRealtime(RealtimeEvent{Type: "chat"})
	}
}

func groupParticipantRank(participant types.GroupParticipant) int {
	if participant.IsSuperAdmin {
		return 2
	}
	if participant.IsAdmin {
		return 1
	}
	return 0
}

func groupParticipantJID(participant types.GroupParticipant) types.JID {
	for _, candidate := range []types.JID{participant.PhoneNumber, participant.JID, participant.LID} {
		if normalized, err := normalizeParticipantJID(candidate.String()); err == nil {
			jid, _ := types.ParseJID(normalized)
			return jid
		}
	}
	return types.JID{}
}

func (wa *WAManager) SyncGroups(ctx context.Context) {
	ctx, finish := traceStart(ctx, "whatsapp.sync_groups", nil)
	defer func() { finish(nil) }()
	wa.mu.RLock()
	client := wa.client
	store := wa.store
	wa.mu.RUnlock()
	if client == nil || store == nil {
		log.Println("[wa] Skipping group sync: client or store is nil")
		return
	}
	// A response already in flight must not undo a departure processed while
	// waiting for the network. Use a durable logical revision, not wall time.
	snapshotRevision, err := store.participantRevision()
	if err != nil {
		log.Printf("[wa] Failed to read participant revision: %v", err)
		return
	}
	started := time.Now()
	groups, err := client.GetJoinedGroups(ctx)
	fetched := time.Now()
	var stats rosterStats
	if err != nil {
		log.Printf("[wa] Failed to load joined groups: %v", err)
		return
	}
	groupsStored := 0
	participantsStored := 0
	groupsSkipped := 0
	lastReport := fetched
	report := func(state string) {
		syncLog.Printf("[sync] groups %s groups=%d total=%d skipped=%d participants=%d unchanged=%d failed_members=%d batches=%d elapsed=%s fetch=%s write_wait=%s max_write_wait=%s",
			state, groupsStored, len(groups), groupsSkipped, participantsStored, stats.unchanged, stats.failed, stats.batches,
			time.Since(started).Round(time.Millisecond), fetched.Sub(started).Round(time.Millisecond),
			stats.wait.Round(time.Millisecond), stats.maxWait.Round(time.Millisecond))
	}

	for _, group := range groups {
		if time.Since(lastReport) >= 5*time.Second {
			report("running")
			lastReport = time.Now()
		}
		if group == nil || group.JID.User == "" || group.JID.Server == "" {
			groupsSkipped++
			continue
		}
		storedParticipants, err := wa.persistGroupSnapshot(*group, &snapshotRevision, &stats)
		participantsStored += storedParticipants
		if err != nil {
			log.Printf("[wa] failed to upsert synced group %s: %v", group.JID, err)
			groupsSkipped++
			continue
		}
		groupsStored++
	}

	report("completed")
}

func (wa *WAManager) persistGroupInfo(group types.GroupInfo) (int, error) {
	// Unsolicited snapshots (JoinedGroup) have no request-start boundary and
	// cannot safely clear a departure. Explicit live joins can still restore it.
	return wa.persistGroupInfoAtRevision(group, nil)
}

func (wa *WAManager) persistGroupInfoAtRevision(group types.GroupInfo, snapshotRevision *int64) (int, error) {
	return wa.persistGroupSnapshot(group, snapshotRevision, &rosterStats{})
}

func (wa *WAManager) persistGroupSnapshot(group types.GroupInfo, snapshotRevision *int64, stats *rosterStats) (int, error) {
	if group.JID.User == "" || group.JID.Server != types.GroupServer {
		return 0, fmt.Errorf("invalid group JID %s", group.JID)
	}
	chatJID := group.JID.ToNonAD().String()
	chat := Chat{
		ID:             chatJID,
		IsGroup:        true,
		IsCommunity:    group.GroupParent.IsParent,
		IsCommunitySet: true,
	}
	if group.Name != "" {
		chat.Name = &group.Name
	}
	err := wa.writeHistoryMetadata(func() error {
		if err := wa.store.UpsertChat(chat); err != nil {
			return err
		}
		return wa.store.UpsertGroupMetadata(chatJID, groupMetadataUpdateFromGroupInfo(group))
	})
	defer publishRealtime(RealtimeEvent{Type: "chat", ChatID: chatJID})
	if err != nil {
		return 0, err
	}
	// Reconnect already runs the bounded avatar backfill after SyncContacts.
	if snapshotRevision == nil {
		go wa.fetchMissingAvatar(context.Background(), group.JID.ToNonAD())
	}
	return wa.persistRoster(chatJID, group.Participants, snapshotRevision, stats)
}

func (wa *WAManager) handleGroupInfoEvent(evt *events.GroupInfo) {
	if evt == nil || wa.store == nil || evt.JID.User == "" || evt.JID.Server != types.GroupServer {
		return
	}
	chatJID := evt.JID.ToNonAD().String()
	chat := Chat{ID: chatJID, IsGroup: true}
	if evt.Name != nil {
		chat.Name = &evt.Name.Name
	}
	patch := groupMetadataUpdateFromGroupInfoEvent(evt)
	if evt.Link != nil && evt.Link.Type == types.GroupLinkChangeTypeParent {
		chat.IsCommunity = true
		chat.IsCommunitySet = true
	}
	if evt.Unlink != nil && evt.Unlink.Type == types.GroupLinkChangeTypeParent {
		chat.IsCommunitySet = true
	}
	if err := wa.store.UpsertChat(chat); err != nil {
		log.Printf("[wa] failed to upsert group chat %s after metadata event: %v", chatJID, err)
		return
	}
	if err := wa.store.UpsertGroupMetadata(chatJID, patch); err != nil {
		log.Printf("[wa] failed to persist group metadata event for %s: %v", chatJID, err)
	}
	wa.persistLiveParticipants(evt)
	publishRealtime(RealtimeEvent{Type: "chat", ChatID: chatJID})

	if evt.Link != nil && evt.Link.Type == types.GroupLinkChangeTypeSub && evt.Link.Group.JID.User != "" {
		parentJID := chatJID
		childJID := evt.Link.Group.JID.ToNonAD().String()
		if err := wa.store.UpsertChat(Chat{ID: childJID, IsGroup: true}); err != nil {
			log.Printf("[wa] failed to create child group chat %s: %v", childJID, err)
			return
		}
		if err := wa.store.UpsertGroupMetadata(childJID, GroupMetadataPatch{
			ParentGroupJID:  &parentJID,
			LinkedParentJID: &parentJID,
		}); err != nil {
			log.Printf("[wa] failed to persist parent relationship for %s: %v", childJID, err)
		} else {
			publishRealtime(RealtimeEvent{Type: "chat", ChatID: childJID})
		}
	}
	if evt.Unlink != nil && evt.Unlink.Type == types.GroupLinkChangeTypeSub && evt.Unlink.Group.JID.User != "" {
		childJID := evt.Unlink.Group.JID.ToNonAD().String()
		cleared := ""
		if err := wa.store.UpsertGroupMetadata(childJID, GroupMetadataPatch{
			ParentGroupJID:  &cleared,
			LinkedParentJID: &cleared,
		}); err != nil {
			log.Printf("[wa] failed to clear parent relationship for %s: %v", childJID, err)
		} else {
			publishRealtime(RealtimeEvent{Type: "chat", ChatID: childJID})
		}
	}
}

func groupMetadataUpdateFromGroupInfo(group types.GroupInfo) GroupMetadataPatch {
	patch := GroupMetadataPatch{
		IsLocked:               boolPointer(group.GroupLocked.IsLocked),
		IsAnnouncement:         boolPointer(group.GroupAnnounce.IsAnnounce),
		IsEphemeral:            boolPointer(group.GroupEphemeral.IsEphemeral),
		DisappearingTimer:      intPointer(int(group.GroupEphemeral.DisappearingTimer)),
		IsJoinApprovalRequired: boolPointer(group.GroupMembershipApprovalMode.IsJoinApprovalRequired),
		IsDefaultSubgroup:      boolPointer(group.GroupIsDefaultSub.IsDefaultSubGroup),
		IsSuspended:            boolPointer(group.Suspended),
	}
	if group.OwnerJID.User != "" && group.OwnerJID.Server != "" {
		owner := group.OwnerJID.ToNonAD().String()
		patch.OwnerJID = &owner
	}
	if !group.GroupCreated.IsZero() {
		createdAt := group.GroupCreated.UTC().Format(time.RFC3339Nano)
		patch.CreatedAt = &createdAt
	}
	if group.GroupTopic.Topic != "" || group.GroupTopic.TopicDeleted {
		description := group.GroupTopic.Topic
		if group.GroupTopic.TopicDeleted {
			description = ""
		}
		patch.Description = &description
	}
	if group.GroupLinkedParent.LinkedParentJID.User != "" {
		linkedParent := group.GroupLinkedParent.LinkedParentJID.ToNonAD().String()
		patch.LinkedParentJID = &linkedParent
	}
	return patch
}

func groupMetadataUpdateFromHistoryConversation(conv *waHistorySync.Conversation) GroupMetadataPatch {
	var patch GroupMetadataPatch
	if conv == nil {
		return patch
	}
	if conv.Description != nil {
		patch.Description = conv.Description
	}
	if conv.CreatedBy != nil {
		patch.OwnerJID = conv.CreatedBy
		patch.OwnerJIDFallback = true
	}
	if conv.CreatedAt != nil && conv.GetCreatedAt() > 0 {
		createdAt := time.Unix(int64(conv.GetCreatedAt()), 0).UTC().Format(time.RFC3339)
		patch.CreatedAt = &createdAt
	}
	if conv.Locked != nil {
		patch.IsLocked = boolPointer(conv.GetLocked())
	}
	if conv.EphemeralExpiration != nil {
		timer := int(conv.GetEphemeralExpiration())
		patch.DisappearingTimer = &timer
		patch.IsEphemeral = boolPointer(timer > 0)
	}
	if conv.Suspended != nil {
		patch.IsSuspended = boolPointer(conv.GetSuspended())
	}
	if conv.Terminated != nil {
		patch.IsDeleted = boolPointer(conv.GetTerminated())
	}
	if conv.ParentGroupID != nil {
		patch.ParentGroupJID = conv.ParentGroupID
	}
	if conv.IsDefaultSubgroup != nil {
		patch.IsDefaultSubgroup = boolPointer(conv.GetIsDefaultSubgroup())
	}
	return patch
}

func groupMetadataUpdateFromGroupInfoEvent(evt *events.GroupInfo) GroupMetadataPatch {
	var patch GroupMetadataPatch
	if evt == nil {
		return patch
	}
	if evt.Topic != nil {
		description := evt.Topic.Topic
		if evt.Topic.TopicDeleted {
			description = ""
		}
		patch.Description = &description
	}
	if evt.Locked != nil {
		patch.IsLocked = boolPointer(evt.Locked.IsLocked)
	}
	if evt.Announce != nil {
		patch.IsAnnouncement = boolPointer(evt.Announce.IsAnnounce)
	}
	if evt.Ephemeral != nil {
		patch.IsEphemeral = boolPointer(evt.Ephemeral.IsEphemeral)
		timer := int(evt.Ephemeral.DisappearingTimer)
		patch.DisappearingTimer = &timer
	}
	if evt.MembershipApprovalMode != nil {
		patch.IsJoinApprovalRequired = boolPointer(evt.MembershipApprovalMode.IsJoinApprovalRequired)
	}
	if evt.Delete != nil {
		patch.IsDeleted = boolPointer(evt.Delete.Deleted)
	}
	if evt.Suspended {
		patch.IsSuspended = boolPointer(true)
	} else if evt.Unsuspended {
		patch.IsSuspended = boolPointer(false)
	}
	return patch
}

func boolPointer(value bool) *bool { return &value }

func intPointer(value int) *int { return &value }

func (wa *WAManager) SendText(ctx context.Context, chatID, text, clientSendID string) (result Message, resultErr error) {
	ctx, finish := traceStart(ctx, "whatsapp.send_text", map[string]any{"text_bytes": len(text), "client_send_id_present": clientSendID != ""})
	defer func() { finish(resultErr) }()
	return wa.sendOutgoing(ctx, chatID, text, clientSendID, nil, "")
}

func (wa *WAManager) sendOutgoing(ctx context.Context, chatID, text, clientSendID string, attachment *stagedAttachment, replyID string, mentions ...string) (Message, error) {
	to, err := types.ParseJID(chatID)
	if err != nil {
		return Message{}, fmt.Errorf("%w: %v", errInvalidChatID, err)
	}
	if to.User == "" || to.Server == "" {
		return Message{}, errInvalidChatID
	}
	wa.mu.RLock()
	client := wa.client
	wa.mu.RUnlock()
	if client == nil || wa.store == nil {
		return Message{}, errWAUnavailable
	}
	id := client.GenerateMessageID()
	senderID := ""
	if client.Store.ID != nil {
		senderID = client.Store.ID.String()
	}
	message := Message{
		ID:            string(id),
		ClientSendID:  clientSendID,
		ChatJID:       chatID,
		SenderID:      senderID,
		Text:          text,
		Timestamp:     time.Now().UTC().Format(time.RFC3339Nano),
		Status:        "sent",
		IsFromMe:      true,
		MentionedJIDs: append([]string{}, mentions...),
	}
	wire := &waE2E.Message{Conversation: proto.String(text)}
	if replyID != "" {
		message.Quote, err = wa.store.messageTarget(ctx, chatID, replyID)
		if err != nil {
			return Message{}, err
		}
	}
	if attachment != nil {
		wire, err = uploadAttachment(ctx, client, attachment, text)
		if err != nil {
			return Message{}, err
		}
		message.MediaType, _, message.AttachmentName, message.MediaPayload = attachmentFromMessage(wire, true)
		if len(message.MediaPayload) > 0 {
			message.AttachmentName = attachment.name
		}
	}
	if message.Quote != nil || len(mentions) > 0 {
		attachMessageContext(wire, message.Quote, mentions)
	}
	return wa.dispatchOutgoing(ctx, message, func() (whatsmeow.SendResponse, error) {
		return client.SendMessage(ctx, to, wire, whatsmeow.SendRequestExtra{ID: id})
	})
}

func (wa *WAManager) dispatchOutgoing(ctx context.Context, message Message, send func() (whatsmeow.SendResponse, error)) (Message, error) {
	write := wa.trackOutgoing(ctx, message)
	sendStarted := time.Now()
	response, err := send()
	traceEvent(ctx, "whatsapp.send_network", map[string]any{
		"duration_ns": time.Since(sendStarted).Nanoseconds(),
		"queue_ns":    response.DebugTimings.Queue.Nanoseconds(),
		"send_ns":     response.DebugTimings.Send.Nanoseconds(),
		"response_ns": response.DebugTimings.Resp.Nanoseconds(),
		"failed":      err != nil,
	})
	if err != nil {
		wa.outgoing.mu.Lock()
		delete(wa.outgoing.tracked, message.ID)
		wa.outgoing.mu.Unlock()
		return Message{}, fmt.Errorf("failed to send message: %w", err)
	}
	wa.enqueueOutgoing(write)
	return message, nil
}

func (wa *WAManager) MarkRead(ctx context.Context, chatID string, sendReceipt bool, messageIDs []string) (int, error) {
	chatJID, err := types.ParseJID(chatID)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errInvalidChatID, err)
	}
	if chatJID.User == "" || chatJID.Server == "" {
		return 0, errInvalidChatID
	}

	wa.mu.RLock()
	store := wa.store
	wa.mu.RUnlock()
	if store == nil {
		return 0, errPersistMessage
	}
	unreadCount, err := store.readThrough(chatJID.String(), messageIDs, len(messageIDs) == 0, sendReceipt)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errPersistMessage, err)
	}
	publishRealtime(RealtimeEvent{Type: "receipt", ChatID: chatJID.String(), MessageIDs: messageIDs})
	publishRealtime(RealtimeEvent{Type: "chat", ChatID: chatJID.String()})
	return unreadCount, nil
}

func (wa *WAManager) Disconnect() { wa.client.Disconnect() }

func (wa *WAManager) endSession() {
	wa.mu.Lock()
	defer wa.mu.Unlock()
	wa.paired = false
	wa.pairingAttempt++
	wa.authError = relinkError
	wa.status = "session_ended"
	wa.qrCode = ""
}

func (wa *WAManager) Logout() error {
	if err := wa.client.Logout(context.Background()); err != nil {
		return err
	}
	wa.endSession()
	return nil
}

func (wa *WAManager) ResetSession() error {
	wa.endSession()
	wa.client.Disconnect()
	return wa.client.Store.Delete(context.Background())
}
