package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	wastore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	pairingQRTimeout       = 30 * time.Second
	latestWAVersionTimeout = 10 * time.Second
	relinkError            = "The WhatsApp session ended. Restart WaTauri to link a device again."
	clientOutdatedError    = "WhatsApp rejected the current client version. Restart the backend to fetch the latest version and try again."
	historyBatchMessages   = 100
	historyQueueBytes      = 16 << 20
	historyQueueChunks     = 4
	rosterBatchSize        = 32
)

var (
	errInvalidChatID  = errors.New("invalid chat ID")
	errWAUnavailable  = errors.New("WhatsApp client is unavailable")
	errPersistMessage = errors.New("failed to store message")
	fetchWAVersion    sync.Once
	syncLog           = log.Default()
)

func logSlowSyncWait(operation string, wait time.Duration) {
	if wait >= 100*time.Millisecond {
		syncLog.Printf("[sync] slow_lock operation=%s wait=%s", operation, wait.Round(time.Millisecond))
	}
}

type WAManager struct {
	client                                                    *whatsmeow.Client
	store                                                     *UserDataStore
	historyWrites                                             priorityGate
	chatPinWrites, pinWrites, avatarBackfillMu, historySyncMu sync.Mutex
	restorePinsOnce                                           sync.Once
	outgoing                                                  outgoingQueue
	mu                                                        sync.RWMutex
	status, authError, qrCode                                 string
	paired, avatarBackfillRun                                 bool
	avatarLocks, avatarRefreshes                              sync.Map
	avatarSlots                                               chan struct{}
	pairingAttempt                                            uint64
	pairingQRTimeout                                          time.Duration
	getQRChannel                                              func(context.Context) (<-chan whatsmeow.QRChannelItem, error)
	connectForPairing                                         func() error
	historySyncs                                              map[string]*historySyncStats
	historySyncGen                                            uint64
}

type historySyncStats struct {
	startedAt                                                                              time.Time
	chunks                                                                                 int
	progress                                                                               uint32
	lastRate                                                                               float64
	publishesProgress                                                                      bool
	conversationsSeen, conversationsStored, conversationsSkipped                           int
	messagesSeen, messagesStored, messagesSkipped                                          int
	pushnamesStored, pushnamesSeen, jidMappingsStored, jidMappingsSeen, jidMappingsSkipped int
}

type authState struct {
	Status string `json:"status"`
	QR     string `json:"qr"`
	Error  string `json:"error"`
	Paired bool   `json:"paired"`
}

func newWAManager(store *UserDataStore) (*WAManager, error) {
	storeContainer, err := sqlstore.New(context.Background(), "sqlite3", "file:wa-session.db?_foreign_keys=on", nil)
	if err != nil {
		return nil, err
	}
	device, err := storeContainer.GetFirstDevice(context.Background())
	if err != nil {
		return nil, err
	}
	wastore.SetOSInfo("WaTauri", [3]uint32{0, 1, 0})
	device.Platform = "Tauri"
	client := whatsmeow.NewClient(device, nil)
	client.EmitAppStateEventsOnFullSync, client.InitialAutoReconnect = true, true
	wa := &WAManager{client: client, status: "unauthenticated", store: store, avatarSlots: make(chan struct{}, 4)}
	if device.ID != nil {
		wa.bindCache(device.ID.ToNonAD().String(), true)
	} else if err := store.bindAccount("", false); err != nil {
		return nil, fmt.Errorf("prepare cache ownership: %w", err)
	}
	syncTiming := os.Getenv("WATAURI_LOG_SYNC_TIMING") == "1"
	offline := syncMeter{notify: func(state string, m SyncMetrics) {
		realtimeHub.Publish(RealtimeEvent{Type: "sync", SyncType: "offline", SyncState: state, Metrics: &m})
	}}
	history := newHistoryQueue(wa, syncTiming)
	client.AddEventHandler(func(evt any) {
		ctx, finish := traceStart(context.Background(), "whatsapp.event", map[string]any{"type": fmt.Sprintf("%T", evt)})
		defer finish(nil)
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
				wa.onConnected(ctx)
			}
		case *events.Connected:
			wa.onConnected(ctx)
		case *events.Disconnected:
			offline.end("disconnected")
			wa.mu.Lock()
			if wa.paired && wa.status != "client_outdated" {
				wa.status, wa.authError = "offline", ""
			}
			wa.qrCode = ""
			wa.mu.Unlock()
			wa.publishAuth()
		case *events.ClientOutdated:
			if wa.store != nil {
				wa.store.clearWAVersion()
			}
			wa.mu.Lock()
			wa.status, wa.authError, wa.qrCode = "client_outdated", clientOutdatedError, ""
			wa.mu.Unlock()
			wa.publishAuth()
		case *events.OfflineSyncPreview:
			offline.begin(fmt.Sprintf("offline expected_messages=%d expected_receipts=%d", v.Messages, v.Receipts), nil, 0)
		case *events.OfflineSyncCompleted:
			offline.end("completed")
		case *events.LoggedOut:
			offline.end("logged_out")
			wa.endSession()
		case *events.Picture:
			if jid := v.JID.ToNonAD(); v.Remove {
				go func() {
					defer wa.lockAvatar(jid)()
					wa.removeAvatarLocked(context.Background(), jid, jid.Server == types.GroupServer)
				}()
			} else {
				go func() { _ = wa.refreshAvatarWithRetries(ctx, jid, false) }()
			}
		case *events.GroupInfo:
			wa.handleGroupInfoEvent(v)
		case *events.JoinedGroup:
			_, _ = wa.persistGroupSnapshot(v.GroupInfo, nil, &rosterStats{})
		default:
			if wa.store == nil {
				return
			}
			switch v := evt.(type) {
			case *events.Archive:
				if v.Action != nil && v.Action.Archived != nil {
					_ = wa.store.applyChatArchive(v.JID, v.Action.GetArchived(), v.Timestamp.UnixMilli())
				}
			case *events.UnarchiveChatsSetting:
				if v.Action != nil && v.Action.UnarchiveChats != nil {
					_ = wa.store.setAutoUnarchive(v.Action.GetUnarchiveChats(), max(1, v.Timestamp.UnixMilli()))
				}
			case *events.DeleteForMe:
				_ = wa.store.changeMessage(v.ChatJID.ToNonAD().String(), messageChange{Kind: "delete", ID: v.MessageID, At: v.Timestamp.UnixMilli()})
			case *events.Pin:
				if v.Action != nil {
					_ = wa.store.applyChatPin(v.JID, v.Action.GetPinned(), v.Timestamp.UnixMilli())
				}
			case *events.Message:
				stored := 0
				if wa.handleCurrentMessage(ctx, v, syncTiming, time.Now()) {
					stored = 1
				}
				offline.add(1, stored, 0, 0)
			case *events.Receipt:
				if len(v.MessageIDs) > 0 {
					wa.handleReceipt(ctx, v)
				}
			case *events.HistorySync:
				if v.Data != nil {
					history.enqueue(v.Data)
				}
			case *events.PushName:
				if changed, err := wa.store.upsertContactChanged(User{ID: v.JID.String(), PushName: v.NewPushName}); err == nil {
					go wa.fetchMissingAvatar(ctx, v.JID)
					if changed {
						realtimeHub.Publish(RealtimeEvent{Type: "contact", ChatID: v.JID.String()})
					}
				}
			}
		}
	})
	if wa.paired {
		go func() {
			if err := wa.connect(); err != nil {
				wa.mu.Lock()
				if wa.status == "reconnecting" {
					wa.status = "offline"
				}
				wa.mu.Unlock()
				wa.publishAuth()
				log.Printf("[wa] Auto-connect error: %v", err)
			}
		}()
	}
	return wa, nil
}

// --- Sync Meter, Queues & History Sync ---

type syncMeter struct {
	notify                 func(string, SyncMetrics)
	mu                     sync.Mutex
	label                  string
	start, last            time.Time
	seen, stored, previous int
	parse, persist         time.Duration
	progress               uint32
	queue                  *historyQueue
	timer                  *time.Timer
}

func (m *syncMeter) begin(label string, queue *historyQueue, progress uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer != nil {
		m.timer.Stop()
	}
	now := time.Now()
	m.start, m.last, m.label, m.queue, m.progress = now, now, label, queue, progress
	m.seen, m.stored, m.previous, m.parse, m.persist = 0, 0, 0, 0, 0
	syncLog.Printf("[sync] %s started", label)
	if m.notify != nil {
		m.notify("running", SyncMetrics{})
	}
	m.schedule()
}

func (m *syncMeter) schedule() {
	var timer *time.Timer
	timer = time.AfterFunc(5*time.Second, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.timer == timer {
			m.report("running", time.Now())
			m.schedule()
		}
	})
	m.timer = timer
}
func (m *syncMeter) add(seen, stored int, parse, persist time.Duration) {
	m.mu.Lock()
	if m.timer != nil {
		m.seen, m.stored, m.parse, m.persist = m.seen+seen, m.stored+stored, m.parse+parse, m.persist+persist
	}
	m.mu.Unlock()
}
func (m *syncMeter) end(state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
		m.report(state, time.Now())
	}
}

func (m *syncMeter) report(state string, now time.Time) {
	elapsed, interval := now.Sub(m.start), now.Sub(m.last)
	rate := float64(m.seen-m.previous) / max(interval.Seconds(), 1e-9)
	if m.notify != nil {
		m.notify(state, SyncMetrics{Processed: m.seen, ElapsedSeconds: int(elapsed.Seconds()), MessagesPerSecond: rate})
	}
	extra := ""
	if m.queue != nil {
		m.queue.ready.L.Lock()
		pending := len(m.queue.pending)
		m.queue.ready.L.Unlock()
		extra = fmt.Sprintf(" progress=%d%% queued=%d parse=%s persist=%s", m.progress, pending, m.parse.Round(time.Millisecond), m.persist.Round(time.Millisecond))
	}
	syncLog.Printf("[sync] %s %s elapsed=%s processed=%d stored=%d skipped=%d msg_per_sec=%.2f avg_msg_per_sec=%.2f%s",
		m.label, state, elapsed.Round(time.Millisecond), m.seen, m.stored, m.seen-m.stored, rate, float64(m.seen)/max(elapsed.Seconds(), 1e-9), extra)
	m.previous, m.last = m.seen, now
}

type outgoingWrite struct {
	message    Message
	ctx        context.Context
	retryDelay time.Duration
}

type outgoingQueue struct {
	mu      sync.Mutex
	tracked map[string]*outgoingWrite
	ready   []*outgoingWrite
	running bool
}

func (wa *WAManager) enqueueOutgoing(w *outgoingWrite) {
	wa.outgoing.mu.Lock()
	wa.enqueueOutgoingLocked(w)
	wa.outgoing.mu.Unlock()
}
func (wa *WAManager) enqueueOutgoingLocked(w *outgoingWrite) {
	q := &wa.outgoing
	wa.store.mu.reservePriorityWrite()
	if q.ready = append(q.ready, w); !q.running {
		q.running = true
		go wa.persistOutgoingQueue()
	}
}
func (q *outgoingQueue) captureReceipts(ids []string, status string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var stored []string
	for _, id := range ids {
		if w := q.tracked[id]; w != nil {
			if status == "read" || w.message.Status == "sent" {
				w.message.Status = status
			}
		} else {
			stored = append(stored, id)
		}
	}
	return stored
}
func (wa *WAManager) persistOutgoingQueue() {
	q := &wa.outgoing
	for {
		q.mu.Lock()
		if len(q.ready) == 0 {
			q.ready, q.running = nil, false
			q.mu.Unlock()
			return
		}
		w := q.ready[0]
		q.ready[0], q.ready = nil, q.ready[1:]
		msg := w.message
		q.mu.Unlock()
		wa.store.mu.lockWriter(true)
		_, err := wa.store.insertMessageLocked(w.ctx, msg, false, true)
		wa.store.mu.Unlock()
		if err != nil {
			log.Printf("[wa] Failed to persist acknowledged message %s, retrying: %v", msg.ID, err)
			w.retryDelay = min(30*time.Second, max(time.Second, 2*w.retryDelay))
			time.AfterFunc(w.retryDelay, func() { wa.enqueueOutgoing(w) })
			continue
		}
		q.mu.Lock()
		if msg.Status != w.message.Status {
			wa.enqueueOutgoingLocked(w)
		} else {
			delete(q.tracked, msg.ID)
		}
		q.mu.Unlock()
		realtimeHub.Publish(RealtimeEvent{Type: "message", ChatID: msg.ChatJID, MessageIDs: []string{msg.ID}, ClientSendID: msg.ClientSendID})
	}
}

type queuedHistory struct {
	data *waHistorySync.HistorySync
	size int
	gen  uint64
}
type historyQueue struct {
	wa            *WAManager
	ready         *sync.Cond
	pending       []queuedHistory
	bytes, active int
}

func newHistoryQueue(wa *WAManager, syncTiming bool) *historyQueue {
	q := &historyQueue{wa: wa, ready: sync.NewCond(&sync.Mutex{})}
	go func() {
		for {
			q.ready.L.Lock()
			for len(q.pending) == 0 {
				q.ready.Wait()
			}
			next := q.pending[0]
			q.pending[0], q.pending = queuedHistory{}, q.pending[1:]
			q.ready.L.Unlock()
			wa.processHistoryChunkGen(next.data, syncTiming, q, next.gen)
			q.ready.L.Lock()
			q.bytes, q.active = q.bytes-next.size, q.active-1
			q.ready.Broadcast()
			q.ready.L.Unlock()
		}
	}()
	return q
}

func (q *historyQueue) enqueue(data *waHistorySync.HistorySync) {
	size := proto.Size(data)
	var gen uint64
	if q.wa != nil {
		gen = q.wa.historySyncGeneration()
	}
	q.ready.L.Lock()
	defer q.ready.L.Unlock()
	for q.active >= historyQueueChunks || (q.active > 0 && q.bytes+size > historyQueueBytes) {
		q.ready.Wait()
	}
	q.pending, q.bytes, q.active = append(q.pending, queuedHistory{data, size, gen}), q.bytes+size, q.active+1
	q.ready.Broadcast()
}

func (wa *WAManager) historySyncGeneration() uint64 {
	wa.historySyncMu.Lock()
	gen := wa.historySyncGen
	wa.historySyncMu.Unlock()
	return gen
}

func (wa *WAManager) writeHistoryMetadata(write func() error) error {
	wa.historyWrites.acquire(false, false)
	defer wa.historyWrites.release()
	return write()
}
func (wa *WAManager) getHistorySyncLocked(syncType string) (*historySyncStats, bool) {
	if wa.historySyncs == nil {
		wa.historySyncs = map[string]*historySyncStats{}
	}
	if s := wa.historySyncs[syncType]; s != nil {
		return s, false
	}
	s := &historySyncStats{startedAt: time.Now()}
	wa.historySyncs[syncType] = s
	return s, true
}
func historySyncChunkFinal(data *waHistorySync.HistorySync) bool {
	if data.Progress == nil || data.GetProgress() >= 100 {
		return true
	}
	if data.GetProgress() > 0 {
		return false
	}
	switch data.GetSyncType() {
	case waHistorySync.HistorySync_RECENT, waHistorySync.HistorySync_FULL:
		return false
	default:
		return true
	}
}

func historySyncTracksProgress(data *waHistorySync.HistorySync) bool {
	if len(data.GetConversations()) > 0 {
		return true
	}
	switch data.GetSyncType() {
	case waHistorySync.HistorySync_INITIAL_BOOTSTRAP, waHistorySync.HistorySync_RECENT, waHistorySync.HistorySync_FULL, waHistorySync.HistorySync_ON_DEMAND:
		return true
	default:
		return false
	}
}

func (wa *WAManager) resetHistorySyncs() {
	wa.historySyncMu.Lock()
	wa.historySyncGen++
	for syncType, st := range wa.historySyncs {
		if st.publishesProgress {
			realtimeHub.Publish(RealtimeEvent{Type: "sync", SyncType: syncType, SyncState: "logged_out"})
		}
		realtimeHub.EndHistorySync(syncType)
	}
	clear(wa.historySyncs)
	wa.historySyncMu.Unlock()
}

func (wa *WAManager) finishHistorySyncChunk(data *waHistorySync.HistorySync, st *historySyncStats, gen uint64, c historySyncStats, lastRate float64) {
	syncType := data.GetSyncType().String()
	finalChunk := historySyncChunkFinal(data)
	wa.historySyncMu.Lock()
	if wa.historySyncGen != gen || wa.historySyncs[syncType] != st {
		wa.historySyncMu.Unlock()
		return
	}
	st.chunks, st.progress = st.chunks+1, max(st.progress, data.GetProgress())
	if lastRate > 0 {
		st.lastRate = lastRate
	}
	st.conversationsSeen, st.conversationsStored, st.conversationsSkipped = st.conversationsSeen+c.conversationsSeen, st.conversationsStored+c.conversationsStored, st.conversationsSkipped+c.conversationsSkipped
	st.messagesSeen, st.messagesStored, st.messagesSkipped = st.messagesSeen+c.messagesSeen, st.messagesStored+c.messagesStored, st.messagesSkipped+c.messagesSkipped
	st.pushnamesStored, st.pushnamesSeen = st.pushnamesStored+c.pushnamesStored, st.pushnamesSeen+c.pushnamesSeen
	st.jidMappingsStored, st.jidMappingsSeen, st.jidMappingsSkipped = st.jidMappingsStored+c.jidMappingsStored, st.jidMappingsSeen+c.jidMappingsSeen, st.jidMappingsSkipped+c.jidMappingsSkipped
	if !finalChunk {
		wa.historySyncMu.Unlock()
		return
	}
	done := *st
	delete(wa.historySyncs, syncType)
	realtimeHub.EndHistorySync(syncType)
	wa.historySyncMu.Unlock()
	elapsed := time.Since(done.startedAt)
	syncLog.Printf("[wa] history sync completed type=%s chunks=%d progress=%d conversations=%d stored=%d skipped=%d messages=%d stored=%d skipped=%d pushnames=%d/%d jidMappings=%d/%d skipped=%d duration=%s avg_msg_per_sec=%.2f",
		syncType, done.chunks, done.progress, done.conversationsSeen, done.conversationsStored, done.conversationsSkipped,
		done.messagesSeen, done.messagesStored, done.messagesSkipped, done.pushnamesStored, done.pushnamesSeen,
		done.jidMappingsStored, done.jidMappingsSeen, done.jidMappingsSkipped, elapsed.Round(time.Millisecond), float64(done.messagesSeen)/max(elapsed.Seconds(), 1e-9))
}

func (wa *WAManager) processHistoryChunk(data *waHistorySync.HistorySync, syncTiming bool, queue *historyQueue) {
	wa.processHistoryChunkGen(data, syncTiming, queue, wa.historySyncGeneration())
}

func (wa *WAManager) processHistoryChunkGen(data *waHistorySync.HistorySync, syncTiming bool, queue *historyQueue, gen uint64) {
	syncType := data.GetSyncType().String()
	publishProgress, finalChunk := historySyncTracksProgress(data), historySyncChunkFinal(data)
	wa.historySyncMu.Lock()
	if gen != wa.historySyncGen {
		wa.historySyncMu.Unlock()
		return
	}
	st, created := wa.getHistorySyncLocked(syncType)
	if publishProgress {
		st.publishesProgress = true
	}
	if created {
		realtimeHub.BeginHistorySync(syncType)
	}
	base, ctx := *st, context.Background()
	wa.historySyncMu.Unlock()
	var lastRate float64
	meter := syncMeter{}
	if base.publishesProgress {
		first := true
		meter.notify = func(state string, m SyncMetrics) {
			isInitial := first
			first = false
			if m.MessagesPerSecond > 0 {
				lastRate = m.MessagesPerSecond
			}
			syncState := "running"
			progress := int(base.progress)
			if state == "chunk_completed" {
				progress = max(progress, int(data.GetProgress()))
				if finalChunk {
					syncState = "completed"
				}
			}
			m.Processed, m.ElapsedSeconds = m.Processed+base.messagesSeen, int(time.Since(base.startedAt).Seconds())
			if isInitial && m.MessagesPerSecond == 0 && base.lastRate > 0 {
				m.MessagesPerSecond = base.lastRate
			}
			ev := RealtimeEvent{Type: "sync", SyncType: syncType, SyncState: syncState, Metrics: &m}
			if data.Progress != nil || base.progress > 0 {
				ev.Progress = &progress
			}
			wa.historySyncMu.Lock()
			if wa.historySyncGen != gen || wa.historySyncs[syncType] != st {
				wa.historySyncMu.Unlock()
				return
			}
			realtimeHub.Publish(ev)
			wa.historySyncMu.Unlock()
		}
	}
	meter.begin(fmt.Sprintf("history type=%s chunk=%d", data.GetSyncType(), data.GetChunkOrder()), queue, data.GetProgress())
	started := time.Now()
	var parseTime, persistTime time.Duration
	if os.Getenv("WATAURI_DUMP_HISTORY_SYNC") == "1" {
		dir := cmp.Or(os.Getenv("WATAURI_HISTORY_SYNC_DUMP_DIR"), "history-sync-dumps")
		if payload, err := (protojson.MarshalOptions{Multiline: true, Indent: "  "}).Marshal(data); err == nil && os.MkdirAll(dir, 0o700) == nil {
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("history-sync-%s-%s-chunk-%d.json", time.Now().UTC().Format("20060102T150405.000000000Z"), data.GetSyncType(), data.GetChunkOrder())), payload, 0o600)
		}
	}
	if settings := data.GetGlobalSettings(); settings != nil && settings.AutoUnarchiveChats != nil && wa.store != nil {
		_ = wa.store.setAutoUnarchive(settings.GetAutoUnarchiveChats(), 0)
	}
	stats := historySyncStats{conversationsSeen: len(data.GetConversations()), pushnamesSeen: len(data.GetPushnames()), jidMappingsSeen: len(data.GetPhoneNumberToLidMappings())}
	for _, push := range data.GetPushnames() {
		if jid := push.GetID(); jid != "" && wa.writeHistoryMetadata(func() error { return wa.store.UpsertContact(User{ID: jid, PushName: push.GetPushname()}) }) == nil {
			stats.pushnamesStored++
		}
	}
	for _, m := range data.GetPhoneNumberToLidMappings() {
		if lid, pn, ok := normalizedParticipantMapping(m.GetLidJID(), m.GetPnJID()); !ok || wa.writeHistoryMetadata(func() error { return wa.store.UpsertJIDMapping(lid, pn) }) != nil {
			stats.jidMappingsSkipped++
		} else {
			stats.jidMappingsStored++
		}
	}
	for _, conv := range data.GetConversations() {
		if wa.historySyncGeneration() != gen {
			break
		}
		chatJID, err := types.ParseJID(conv.GetID())
		if err != nil {
			stats.conversationsSkipped++
			continue
		}
		canonical := chatJID.String()
		if chatJID.Server != types.GroupServer {
			if canonical, err = wa.store.CanonicalDirectChatJID(canonical); err != nil {
				stats.conversationsSkipped++
				continue
			}
		}
		chat := Chat{
			ID: canonical, UnreadCount: int(conv.GetUnreadCount()), UnreadCountSet: conv.UnreadCount != nil,
			IsGroup: chatJID.Server == types.GroupServer, IsPinned: conv.GetPinned() != 0,
			PinChangedAt: int64(conv.GetPinned()), IsArchived: conv.GetArchived(), IsArchivedSet: conv.Archived != nil,
		}
		if chat.IsGroup && conv.IsParentGroup != nil {
			chat.IsCommunity, chat.IsCommunitySet = conv.GetIsParentGroup(), true
		}
		if name := cmp.Or(conv.GetName(), conv.GetDisplayName()); name != "" {
			chat.Name = &name
		}
		if wa.writeHistoryMetadata(func() error { return wa.store.UpsertChat(chat) }) != nil {
			stats.conversationsSkipped++
			continue
		}
		if chat.IsGroup {
			wa.historyWrites.acquire(false, false)
			wa.persistHistoryParticipants(conv)
			wa.historyWrites.release()
			_ = wa.writeHistoryMetadata(func() error {
				return wa.store.UpsertGroupMetadata(canonical, groupMetadataUpdateFromHistoryConversation(conv))
			})
		}
		stats.conversationsStored++
		history := slices.Clone(conv.GetMessages())
		slices.SortFunc(history, func(a, b *waHistorySync.HistorySyncMsg) int {
			l, r := a.GetMessage(), b.GetMessage()
			return cmp.Or(cmp.Compare(r.GetMessageTimestamp(), l.GetMessageTimestamp()), strings.Compare(r.GetKey().GetID(), l.GetKey().GetID()))
		})
		for start := 0; start < len(history); start += historyBatchMessages {
			end := min(start+historyBatchMessages, len(history))
			phase := time.Now()
			msgs, pushNames := make([]Message, 0, end-start), make(map[string]string)
			var reactions []reactionUpdate
			for _, hmsg := range history[start:end] {
				stats.messagesSeen++
				info := hmsg.GetMessage()
				reactions = append(reactions, historyReactions(chatJID, info)...)
				if info.GetPinInChat() != nil {
					_ = wa.store.historyPin(canonical, info)
				}
				if st := info.GetMessageStubType(); st == waWeb.WebMessageInfo_REVOKE || st == waWeb.WebMessageInfo_ADMIN_REVOKE {
					if wa.store.changeMessage(canonical, messageChange{Kind: "revoke", ID: info.GetKey().GetID(), At: int64(info.GetMessageTimestamp()) * 1000}) == nil && info.GetMessageTimestamp() > 0 {
						key, status := info.GetKey(), "received"
						sender := cmp.Or(key.GetParticipant(), info.GetParticipant())
						if key.GetFromMe() {
							status = "sent"
						} else if sender == "" {
							sender = chatJID.String()
						}
						msgs = append(msgs, Message{ID: key.GetID(), ChatJID: canonical, SenderID: sender, IsFromMe: key.GetFromMe(), Timestamp: time.Unix(int64(info.GetMessageTimestamp()), 0).Format(time.RFC3339), Status: status})
					}
					continue
				}
				evt, err := wa.client.ParseWebMessage(chatJID, info)
				if err != nil || evt == nil {
					stats.messagesSkipped++
					continue
				}
				if handled, _ := wa.applySpecialEvent(ctx, canonical, evt, &reactions, false); handled {
					continue
				}
				msg, ok := messageFromEvent(evt)
				if !ok {
					stats.messagesSkipped++
					continue
				}
				msg.ChatJID = canonical
				msgs = append(msgs, msg)
				if evt.Info.PushName != "" && evt.Info.Sender.User != "" && evt.Info.Sender.Server != "" {
					pushNames[evt.Info.Sender.String()] = evt.Info.PushName
				}
			}
			batchParse := time.Since(phase)
			parseTime, phase = parseTime+batchParse, time.Now()
			wa.historyWrites.acquire(false, false)
			inserted, err := wa.store.InsertHistoryMessagesContext(ctx, msgs, pushNames)
			_ = wa.store.applyReactions(ctx, canonical, reactions)
			wa.historyWrites.release()
			batchPersist := time.Since(phase)
			persistTime += batchPersist
			if err != nil {
				inserted = 0
			}
			stats.messagesStored, stats.messagesSkipped = stats.messagesStored+inserted, stats.messagesSkipped+len(msgs)-inserted
			meter.add(end-start, inserted, batchParse, batchPersist)
		}
	}
	if syncTiming {
		total := time.Since(started)
		log.Printf("[wa] history sync timing type=%s chunk=%d total=%v parse=%v persist=%v other=%v", data.GetSyncType(), data.GetChunkOrder(), total, parseTime, persistTime, total-parseTime-persistTime)
	}
	meter.end("chunk_completed")
	wa.finishHistorySyncChunk(data, st, gen, stats, lastRate)
	if wa.historySyncGeneration() != gen {
		return
	}
	go wa.SyncContacts(ctx)
	if stats.messagesStored > 0 || stats.conversationsStored > 0 {
		realtimeHub.Publish(RealtimeEvent{Type: "resync"})
	} else if stats.pushnamesStored > 0 || stats.jidMappingsStored > 0 {
		realtimeHub.Publish(RealtimeEvent{Type: "chat"})
	}
}

// --- Live Message & Receipt Events ---

func (wa *WAManager) applySpecialEvent(ctx context.Context, chat string, evt *events.Message, reactions *[]reactionUpdate, publishPin bool) (bool, error) {
	if c, ok := eventChange(evt); ok {
		return true, wa.store.changeMessage(chat, c)
	}
	if evt.Message.GetReactionMessage() != nil {
		if reactions != nil {
			*reactions = append(*reactions, eventReaction(evt))
			return true, nil
		}
		c, err := wa.store.CanonicalDirectChatJID(chat)
		if err == nil {
			err = wa.store.applyReactions(ctx, c, []reactionUpdate{eventReaction(evt)})
		}
		return true, err
	}
	if evt.Message.GetPinInChatMessage() != nil {
		c, err := chat, error(nil)
		if publishPin && evt.Info.Chat.Server != types.GroupServer {
			c, err = wa.store.CanonicalDirectChatJID(chat)
		}
		if err == nil {
			err = wa.store.applyPin(c, evt.Message, evt.Info.Timestamp)
		}
		if err == nil && publishPin {
			realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "pins", ChatID: c})
		}
		return true, err
	}
	return false, nil
}

func (wa *WAManager) handleReceipt(ctx context.Context, v *events.Receipt) {
	ids, status := v.MessageIDs, "delivered"
	if v.Type == "read" {
		status = "read"
	}
	if v.Type != "read-self" {
		if ids = wa.outgoing.captureReceipts(ids, status); len(ids) == 0 {
			return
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
		err = wa.store.UpdateMessageStatusContext(ctx, ids, status)
	}
	if err == nil {
		realtimeHub.Publish(RealtimeEvent{Type: "receipt", ChatID: chatJID, MessageIDs: ids})
		if v.Type == "read-self" {
			realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "unread", ChatID: chatJID})
		}
	}
}

func (wa *WAManager) handleCurrentMessage(ctx context.Context, v *events.Message, syncTiming bool, started time.Time) bool {
	waiting := time.Now()
	wa.historyWrites.acquire(true, false)
	defer wa.historyWrites.release()
	logSlowSyncWait("incoming_admission", time.Since(waiting))
	ok, inserted := wa.storeMessageEventContext(ctx, v, "live")
	if ok && syncTiming {
		log.Printf("[wa] message sync timing timestamp=%s handler=%v", v.Info.Timestamp.UTC().Format(time.RFC3339), time.Since(started))
	}
	return inserted
}
func (wa *WAManager) storeMessageEventContext(ctx context.Context, evt *events.Message, source string) (bool, bool) {
	if evt == nil {
		return false, false
	}
	if handled, err := wa.applySpecialEvent(ctx, evt.Info.Chat.ToNonAD().String(), evt, nil, true); handled {
		return err == nil, false
	}
	msg, ok := messageFromEvent(evt)
	if !ok {
		return false, false
	}
	if evt.Info.Chat.Server != types.GroupServer {
		var err error
		if msg.ChatJID, err = wa.store.CanonicalDirectChatJID(msg.ChatJID); err != nil {
			return false, false
		}
	}
	inserted, err := wa.store.insertMessageContext(ctx, msg, source == "live")
	if err != nil {
		return false, false
	}
	if source == "live" && inserted {
		realtimeHub.Publish(RealtimeEvent{Type: "message", ChatID: msg.ChatJID, MessageIDs: []string{msg.ID}, Incoming: !msg.IsFromMe && msg.ChatJID != types.StatusBroadcastJID.String()})
	}
	return true, inserted
}
type mentionMetadata struct {
	mentionedJIDs    []string
	groupMentions    []GroupMention
	mentionsEveryone bool
}

func unwrapIncomingMessage(m *waE2E.Message) (*waE2E.Message, bool, bool) {
	var viewOnce, ephemeral bool
	for range 8 {
		if m == nil {
			break
		}
		switch {
		case m.GetGroupMentionedMessage().GetMessage() != nil:
			m = m.GetGroupMentionedMessage().GetMessage()
		case m.GetEphemeralMessage().GetMessage() != nil:
			ephemeral = true
			m = m.GetEphemeralMessage().GetMessage()
		case m.GetViewOnceMessage().GetMessage() != nil:
			viewOnce = true
			m = m.GetViewOnceMessage().GetMessage()
		case m.GetViewOnceMessageV2().GetMessage() != nil:
			viewOnce = true
			m = m.GetViewOnceMessageV2().GetMessage()
		case m.GetViewOnceMessageV2Extension().GetMessage() != nil:
			viewOnce = true
			m = m.GetViewOnceMessageV2Extension().GetMessage()
		case m.GetDocumentWithCaptionMessage().GetMessage() != nil:
			m = m.GetDocumentWithCaptionMessage().GetMessage()
		case m.GetLottieStickerMessage().GetMessage() != nil:
			m = m.GetLottieStickerMessage().GetMessage()
		case m.GetBotInvokeMessage().GetMessage() != nil:
			m = m.GetBotInvokeMessage().GetMessage()
		case m.GetDeviceSentMessage().GetMessage() != nil:
			m = m.GetDeviceSentMessage().GetMessage()
		default:
			return m, viewOnce, ephemeral
		}
	}
	return m, viewOnce, ephemeral
}

func normalizeGroupMentionJID(raw string) string {
	jid, err := types.ParseJID(strings.TrimSpace(raw))
	if err != nil || jid.User == "" || jid.Server != types.GroupServer {
		return ""
	}
	return jid.ToNonAD().String()
}

func messageFromEvent(evt *events.Message) (Message, bool) {
	if evt == nil || evt.Message == nil {
		return Message{}, false
	}
	wire, wrappedViewOnce, wrappedEphemeral := unwrapIncomingMessage(evt.Message)
	if wire == nil {
		return Message{}, false
	}
	isViewOnce := evt.IsViewOnce || wrappedViewOnce
	isEphemeral := evt.IsEphemeral || wrappedEphemeral
	text := messageText(wire)
	mediaType, caption, name, payload := attachmentFromMessage(wire, !isViewOnce && !isEphemeral)
	if text == "" && !isViewOnce {
		text = caption
	}
	if text == "" && mediaType == "" {
		return Message{}, false
	}
	status := "received"
	if evt.Info.IsFromMe {
		status = "sent"
	}
	meta := extractMentionMetadata(wire, evt.SourceWebMsg)
	return Message{
		ID: evt.Info.ID, ChatJID: evt.Info.Chat.String(), SenderID: evt.Info.Sender.String(),
		Text: text, Timestamp: evt.Info.Timestamp.Format(time.RFC3339), Status: status,
		MediaType: mediaType, AttachmentName: name, MediaPayload: payload, IsFromMe: evt.Info.IsFromMe,
		Quote: extractQuote(wire), MentionedJIDs: meta.mentionedJIDs, GroupMentions: meta.groupMentions,
		MentionsEveryone: meta.mentionsEveryone && evt.Info.Chat.Server == types.GroupServer,
	}, true
}

func extractMentionMetadata(message *waE2E.Message, webMsg *waWeb.WebMessageInfo) mentionMetadata {
	out := mentionMetadata{mentionedJIDs: []string{}}
	if (webMsg.GetNonJIDMentions() & 1) != 0 {
		out.mentionsEveryone = true
	}
	message, _, _ = unwrapIncomingMessage(message)
	if message == nil {
		return out
	}
	seenGroupMentions := map[string]bool{}
	var fallbackGroupJIDs []string
	message.ProtoReflect().Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if f.Kind() != protoreflect.MessageKind || f.IsList() {
			return true
		}
		p := v.Message()
		if cf := p.Descriptor().Fields().ByName("contextInfo"); cf != nil && p.Has(cf) {
			if ci, ok := p.Get(cf).Message().Interface().(*waE2E.ContextInfo); ok && ci != nil {
				for _, jid := range ci.GetMentionedJID() {
					if groupJID := normalizeGroupMentionJID(jid); groupJID != "" {
						fallbackGroupJIDs = append(fallbackGroupJIDs, groupJID)
						continue
					}
					out.mentionedJIDs = append(out.mentionedJIDs, jid)
				}
				for _, gm := range ci.GetGroupMentions() {
					if gm == nil {
						continue
					}
					if groupJID := normalizeGroupMentionJID(gm.GetGroupJID()); groupJID != "" {
						seenGroupMentions[groupJID] = true
						out.groupMentions = append(out.groupMentions, GroupMention{GroupJID: groupJID, GroupSubject: gm.GetGroupSubject()})
					}
				}
				if (ci.GetNonJIDMentions() & 1) != 0 {
					out.mentionsEveryone = true
				}
			}
		}
		return true
	})
	for _, groupJID := range fallbackGroupJIDs {
		if !seenGroupMentions[groupJID] {
			seenGroupMentions[groupJID] = true
			out.groupMentions = append(out.groupMentions, GroupMention{GroupJID: groupJID})
		}
	}
	return out
}

func extractMentionedJIDs(message *waE2E.Message) []string {
	return extractMentionMetadata(message, nil).mentionedJIDs
}

// --- Pairing, Auth & Connection Lifecycle ---

func (wa *WAManager) StartPairing() {
	wa.mu.Lock()
	if wa.status != "unauthenticated" {
		wa.mu.Unlock()
		return
	}
	wa.status, wa.authError, wa.qrCode, wa.pairingAttempt = "connecting", "", "", wa.pairingAttempt+1
	attempt := wa.pairingAttempt
	wa.mu.Unlock()
	go wa.runPairingAttempt(attempt)
}

func (wa *WAManager) failPairingAttempt(attempt uint64, reason string) {
	log.Printf("[wa] Pairing attempt %d failed: %s", attempt, reason)
	wa.mu.Lock()
	if wa.pairingAttempt == attempt && wa.status == "connecting" {
		wa.status, wa.qrCode = "unauthenticated", ""
	}
	wa.mu.Unlock()
}

func (wa *WAManager) runPairingAttempt(attempt uint64) {
	fail := func(reason string) { wa.failPairingAttempt(attempt, reason) }
	getQR, connect := wa.getQRChannel, wa.connectForPairing
	if (getQR == nil || connect == nil) && wa.client == nil {
		fail("WhatsApp client is unavailable")
		return
	}
	if getQR == nil {
		getQR = wa.client.GetQRChannel
	}
	if connect == nil {
		connect = wa.connect
	}
	ch, err := getQR(context.Background())
	if err != nil {
		fail(fmt.Sprintf("GetQRChannel failed: %v", err))
		return
	}
	timer := time.NewTimer(cmp.Or(wa.pairingQRTimeout, pairingQRTimeout))
	defer timer.Stop()
	timeout, connectResult, gotQR := timer.C, make(chan error, 1), false
	go func() { connectResult <- connect() }()
	for {
		select {
		case err := <-connectResult:
			connectResult = nil
			if err != nil {
				fail(fmt.Sprintf("Connect failed: %v", err))
				return
			}
		case item, ok := <-ch:
			if !ok {
				fail("QR channel closed before pairing succeeded")
				return
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				png, err := qrcode.Encode(item.Code, qrcode.Medium, 256)
				if err != nil {
					fail(fmt.Sprintf("QR encoding failed: %v", err))
					return
				}
				wa.mu.Lock()
				if wa.pairingAttempt == attempt && wa.status == "connecting" {
					wa.qrCode = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
				}
				wa.mu.Unlock()
				if !gotQR {
					gotQR, timeout = true, nil
					timer.Stop()
				}
			case "success":
				return
			case "err-scanned-without-multidevice":
				log.Println("[wa] Phone doesn't have multi-device enabled")
			default:
				fail(fmt.Sprintf("pairing ended: %s (%v)", item.Event, item.Error))
				return
			}
		case <-timeout:
			if !gotQR {
				fail("no QR code received before timeout")
				return
			}
		}
	}
}

func (wa *WAManager) onConnected(ctx context.Context) {
	wa.mu.Lock()
	if !wa.paired || wa.status == "connected" {
		wa.mu.Unlock()
		return
	}
	wa.status, wa.authError, wa.qrCode = "connected", "", ""
	wa.mu.Unlock()
	wa.publishAuth()
	realtimeHub.Publish(RealtimeEvent{Type: "resync"})
	go func() {
		wa.SyncGroups(ctx)
		wa.SyncContacts(ctx)
		wa.restorePinsOnce.Do(func() { wa.restoreChatPins(ctx) })
	}()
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
	wa.qrCode = ""
	if err := wa.store.bindAccount(account, legacySession); err != nil {
		wa.paired, wa.status, wa.authError = false, "cache_unavailable", "This data directory contains a cache that cannot be verified for this account."
		return
	}
	wa.paired, wa.status, wa.authError = true, "reconnecting", ""
}

func (wa *WAManager) connect() error {
	fetchWAVersion.Do(func() {
		if wa.store != nil {
			if cached, ok := wa.store.cachedWAVersion(24 * time.Hour); ok {
				wastore.SetWAVersion(wastore.WAVersionContainer(cached))
				return
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), latestWAVersionTimeout)
		defer cancel()
		if v, err := whatsmeow.GetLatestVersion(ctx, nil); err == nil {
			wastore.SetWAVersion(*v)
			if wa.store != nil {
				wa.store.saveWAVersion([3]uint32(*v))
			}
		}
	})
	if status := wa.GetStatus(); status != "reconnecting" && status != "connecting" {
		return context.Canceled
	}
	return wa.client.Connect()
}

func (wa *WAManager) publishAuth() {
	snap := wa.authSnapshot()
	realtimeHub.Publish(RealtimeEvent{Type: "auth", Auth: &snap})
}
func (wa *WAManager) GetStatus() string { wa.mu.RLock(); defer wa.mu.RUnlock(); return wa.status }
func (wa *WAManager) endSession() {
	wa.mu.Lock()
	wa.paired, wa.authError, wa.status, wa.qrCode, wa.pairingAttempt = false, relinkError, "session_ended", "", wa.pairingAttempt+1
	wa.mu.Unlock()
	wa.resetHistorySyncs()
	wa.publishAuth()
}

// --- Contacts, Groups, Rosters & Background Sync ---

func (wa *WAManager) SyncContacts(ctx context.Context) {
	wa.mu.RLock()
	client, s := wa.client, wa.store
	wa.mu.RUnlock()
	if client == nil || client.Store == nil || s == nil {
		return
	}
	contacts, err := client.Store.Contacts.GetAllContacts(ctx)
	if err != nil {
		return
	}
	changed := 0
	for jid, info := range contacts {
		if updated, err := s.upsertContactChanged(User{ID: jid.String(), Name: cmp.Or(info.FullName, info.FirstName, info.BusinessName), PushName: info.PushName}); err == nil && updated {
			changed++
		}
	}
	wa.backfillMissingAvatars(ctx)
	if changed > 0 {
		realtimeHub.Publish(RealtimeEvent{Type: "chat"})
	}
}

func (wa *WAManager) SyncGroups(ctx context.Context) {
	wa.mu.RLock()
	client, s := wa.client, wa.store
	wa.mu.RUnlock()
	if client == nil || s == nil {
		return
	}
	snapRev, err := s.participantRevision()
	if err != nil {
		return
	}
	started := time.Now()
	groups, err := client.GetJoinedGroups(ctx)
	if err != nil {
		return
	}
	fetched, lastReport := time.Now(), time.Now()
	var stats rosterStats
	var stored, participants, skipped int
	report := func(state string) {
		syncLog.Printf("[sync] groups %s groups=%d total=%d skipped=%d participants=%d unchanged=%d failed_members=%d batches=%d elapsed=%s fetch=%s write_wait=%s max_write_wait=%s",
			state, stored, len(groups), skipped, participants, stats.unchanged, stats.failed, stats.batches,
			time.Since(started).Round(time.Millisecond), fetched.Sub(started).Round(time.Millisecond), stats.wait.Round(time.Millisecond), stats.maxWait.Round(time.Millisecond))
	}
	for _, g := range groups {
		if time.Since(lastReport) >= 5*time.Second {
			report("running")
			lastReport = time.Now()
		}
		if g == nil || g.JID.User == "" || g.JID.Server == "" {
			skipped++
			continue
		}
		if n, err := wa.persistGroupSnapshot(*g, &snapRev, &stats); err != nil {
			participants, skipped = participants+n, skipped+1
		} else {
			participants, stored = participants+n, stored+1
		}
	}
	report("completed")
}

func (wa *WAManager) persistGroupSnapshot(group types.GroupInfo, rev *int64, stats *rosterStats) (int, error) {
	if group.JID.User == "" || group.JID.Server != types.GroupServer {
		return 0, fmt.Errorf("invalid group JID %s", group.JID)
	}
	chatJID := group.JID.ToNonAD().String()
	chat := Chat{ID: chatJID, IsGroup: true, IsCommunity: group.GroupParent.IsParent, IsCommunitySet: true}
	if group.Name != "" {
		chat.Name = &group.Name
	}
	err := wa.writeHistoryMetadata(func() error {
		if err := wa.store.UpsertChat(chat); err != nil {
			return err
		}
		return wa.store.UpsertGroupMetadata(chatJID, groupMetadataUpdateFromGroupInfo(group))
	})
	if err != nil {
		return 0, err
	}
	defer realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "roster", ChatID: chatJID})
	if rev == nil {
		go wa.fetchMissingAvatar(context.Background(), group.JID.ToNonAD())
	}
	return wa.persistRoster(chatJID, group.Participants, rev, stats)
}

func (wa *WAManager) persistHistoryParticipants(conv *waHistorySync.Conversation) {
	if conv == nil || wa.store == nil {
		return
	}
	group, err := types.ParseJID(conv.GetID())
	if err != nil || group.User == "" || group.Server != types.GroupServer || len(conv.GetParticipant()) == 0 {
		return
	}
	chatJID := group.ToNonAD().String()
	_ = wa.store.withTx(context.Background(), func(tx *sql.Tx) error {
		for _, p := range conv.GetParticipant() {
			if jid, err := normalizeParticipantJID(p.GetUserJID()); p != nil && err == nil {
				if err := writeParticipantTx(tx, chatJID, jid, int(p.GetRank()), participantWrite{source: participantHistory}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (wa *WAManager) persistRoster(chat string, participants []types.GroupParticipant, revision *int64, stats *rosterStats) (int, error) {
	processed := 0
	for len(participants) > 0 {
		n := min(len(participants), rosterBatchSize)
		batch := make([]rosterMember, 0, n)
		for _, p := range participants[:n] {
			var jid types.JID
			for _, c := range []types.JID{p.PhoneNumber, p.JID, p.LID} {
				if norm, err := normalizeParticipantJID(c.String()); err == nil {
					jid, _ = types.ParseJID(norm)
					break
				}
			}
			if jid.IsEmpty() {
				continue
			}
			rank := 0
			if p.IsSuperAdmin {
				rank = 2
			} else if p.IsAdmin {
				rank = 1
			}
			m, lid := rosterMember{jid: jid, name: p.DisplayName, rank: rank}, p.LID
			if lid.User == "" || lid.Server != types.HiddenUserServer {
				lid = p.JID
			}
			if lid.User != "" && lid.Server == types.HiddenUserServer {
				if _, phone, valid := normalizedParticipantMapping(lid.ToNonAD().String(), p.PhoneNumber.String()); valid && phone == jid.String() {
					m.lid = lid.ToNonAD().String()
				}
			}
			batch = append(batch, m)
		}
		participants = participants[n:]
		if len(batch) == 0 {
			continue
		}
		written, err := wa.commitRoster(chat, batch, revision, stats)
		if processed += written; err != nil {
			return processed, err
		}
	}
	return processed, nil
}

func (wa *WAManager) commitRoster(chat string, batch []rosterMember, revision *int64, stats *rosterStats) (int, error) {
	started := time.Now()
	wa.historyWrites.acquire(false, false)
	unchanged, err := wa.store.writeRosterBatch(chat, batch, revision, started, stats)
	wa.historyWrites.release()
	if err != nil {
		var dbErr *sqlite.Error
		if !errors.As(err, &dbErr) || dbErr.Code()&0xff != sqlite3.SQLITE_CONSTRAINT {
			return 0, err
		}
		if len(batch) == 1 {
			stats.failed++
			return 0, nil
		}
		mid := len(batch) / 2
		left, err := wa.commitRoster(chat, batch[:mid], revision, stats)
		if err != nil {
			return left, err
		}
		right, err := wa.commitRoster(chat, batch[mid:], revision, stats)
		return left + right, err
	}
	stats.batches, stats.unchanged = stats.batches+1, stats.unchanged+unchanged
	if revision == nil {
		for _, m := range batch {
			go wa.fetchMissingAvatar(context.Background(), m.jid)
		}
	}
	return len(batch), nil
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
	if evt.Link != nil && evt.Link.Type == types.GroupLinkChangeTypeParent {
		chat.IsCommunity, chat.IsCommunitySet = true, true
	}
	if evt.Unlink != nil && evt.Unlink.Type == types.GroupLinkChangeTypeParent {
		chat.IsCommunitySet = true
	}
	if wa.store.UpsertChat(chat) != nil {
		return
	}
	_ = wa.store.UpsertGroupMetadata(chatJID, groupMetadataUpdateFromGroupInfoEvent(evt))
	for _, c := range []struct {
		members []types.JID
		rank    int
		remove  bool
		source  participantSource
	}{
		{evt.Join, 0, false, participantLive}, {evt.Promote, 1, false, participantRoleChange},
		{evt.Demote, 0, false, participantRoleChange}, {evt.Leave, 0, true, participantLive},
	} {
		for _, jid := range c.members {
			_ = wa.store.writeParticipant(evt.JID.String(), jid.String(), c.rank, participantWrite{source: c.source, remove: c.remove})
		}
	}
	realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "roster", ChatID: chatJID})
	updateSub := func(link *types.GroupLinkChange, parent string, create bool) {
		if link == nil || link.Type != types.GroupLinkChangeTypeSub || link.Group.JID.User == "" {
			return
		}
		childJID := link.Group.JID.ToNonAD().String()
		if create && wa.store.UpsertChat(Chat{ID: childJID, IsGroup: true}) != nil {
			return
		}
		if wa.store.UpsertGroupMetadata(childJID, GroupMetadataPatch{ParentGroupJID: &parent, LinkedParentJID: &parent}) == nil {
			realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "meta", ChatID: childJID})
		}
	}
	updateSub(evt.Link, chatJID, true)
	updateSub(evt.Unlink, "", false)
}

func topicDesc(topic string, deleted bool) *string {
	if deleted {
		return new("")
	}
	return &topic
}
func groupMetadataUpdateFromGroupInfo(g types.GroupInfo) GroupMetadataPatch {
	p := GroupMetadataPatch{
		IsLocked: new(g.GroupLocked.IsLocked), IsAnnouncement: new(g.GroupAnnounce.IsAnnounce),
		IsEphemeral: new(g.GroupEphemeral.IsEphemeral), DisappearingTimer: new(int(g.GroupEphemeral.DisappearingTimer)),
		IsJoinApprovalRequired: new(g.GroupMembershipApprovalMode.IsJoinApprovalRequired),
		IsDefaultSubgroup:      new(g.GroupIsDefaultSub.IsDefaultSubGroup), IsSuspended: new(g.Suspended),
	}
	if g.OwnerJID.User != "" && g.OwnerJID.Server != "" {
		p.OwnerJID = new(g.OwnerJID.ToNonAD().String())
	}
	if !g.GroupCreated.IsZero() {
		p.CreatedAt = new(g.GroupCreated.UTC().Format(time.RFC3339Nano))
	}
	if g.GroupTopic.Topic != "" || g.GroupTopic.TopicDeleted {
		p.Description = topicDesc(g.GroupTopic.Topic, g.GroupTopic.TopicDeleted)
	}
	if g.GroupLinkedParent.LinkedParentJID.User != "" {
		p.LinkedParentJID = new(g.GroupLinkedParent.LinkedParentJID.ToNonAD().String())
	}
	return p
}
func groupMetadataUpdateFromHistoryConversation(c *waHistorySync.Conversation) GroupMetadataPatch {
	if c == nil {
		return GroupMetadataPatch{}
	}
	p := GroupMetadataPatch{
		Description: c.Description, ParentGroupJID: c.ParentGroupID, IsLocked: c.Locked,
		IsSuspended: c.Suspended, IsDeleted: c.Terminated, IsDefaultSubgroup: c.IsDefaultSubgroup,
		OwnerJID: c.CreatedBy, OwnerJIDFallback: c.CreatedBy != nil,
	}
	if c.GetCreatedAt() > 0 {
		p.CreatedAt = new(time.Unix(int64(c.GetCreatedAt()), 0).UTC().Format(time.RFC3339))
	}
	if c.EphemeralExpiration != nil {
		timer := int(c.GetEphemeralExpiration())
		p.DisappearingTimer, p.IsEphemeral = &timer, new(timer > 0)
	}
	return p
}
func groupMetadataUpdateFromGroupInfoEvent(e *events.GroupInfo) GroupMetadataPatch {
	var p GroupMetadataPatch
	if e == nil {
		return p
	}
	if e.Topic != nil {
		p.Description = topicDesc(e.Topic.Topic, e.Topic.TopicDeleted)
	}
	if e.Locked != nil {
		p.IsLocked = new(e.Locked.IsLocked)
	}
	if e.Announce != nil {
		p.IsAnnouncement = new(e.Announce.IsAnnounce)
	}
	if e.Ephemeral != nil {
		p.IsEphemeral, p.DisappearingTimer = new(e.Ephemeral.IsEphemeral), new(int(e.Ephemeral.DisappearingTimer))
	}
	if e.MembershipApprovalMode != nil {
		p.IsJoinApprovalRequired = new(e.MembershipApprovalMode.IsJoinApprovalRequired)
	}
	if e.Delete != nil {
		p.IsDeleted = new(e.Delete.Deleted)
	}
	if e.Suspended || e.Unsuspended {
		p.IsSuspended = new(e.Suspended)
	}
	return p
}

func (wa *WAManager) restoreChatPins(ctx context.Context) {
	client := activeWAClient(false)
	if client == nil || client.Store == nil || client.Store.ChatSettings == nil || wa.store == nil {
		return
	}
	wa.store.mu.RLock()
	ids, err := queryStrings(ctx, wa.store.db, `SELECT jid FROM chats WHERE pin_changed_at=0 UNION SELECT lid_jid FROM jid_mappings JOIN chats ON jid=phone_jid WHERE pin_changed_at=0`)
	wa.store.mu.RUnlock()
	if err != nil {
		return
	}
	for _, id := range ids {
		if jid, err := types.ParseJID(id); err == nil {
			if settings, err := client.Store.ChatSettings.GetChatSettings(ctx, jid); err != nil {
				return
			} else if settings.Pinned {
				_ = wa.store.applyChatPin(jid, true, 1)
			}
		}
	}
}

func (wa *WAManager) sendPendingReads() {
	for {
		time.Sleep(time.Second)
		wa.mu.RLock()
		client, s, connected := wa.client, wa.store, wa.status == "connected" && wa.paired
		wa.mu.RUnlock()
		if !connected || client == nil || s == nil {
			continue
		}
		chat, sender, ids, err := s.claimReads()
		jid, err1 := types.ParseJID(chat)
		author, err2 := types.ParseJID(sender)
		if err != nil || err1 != nil || err2 != nil {
			continue
		}
		ctx, cancel, ok := s.receiptContext(ids[0])
		if !ok {
			continue
		}
		err = client.MarkRead(ctx, ids, time.Now(), jid, author)
		cancel()
		if err != nil {
			log.Printf("read receipt deferred: %v", err)
			continue
		}
		for _, id := range ids {
			_, _ = s.db.Exec("DELETE FROM pending_reads WHERE message_id=?", id)
		}
	}
}

// --- Outgoing Messages & Read Marking ---

func (wa *WAManager) sendOutgoing(ctx context.Context, chatID, text, clientSendID string, att *stagedAttachment, replyID string, mentions ...string) (Message, error) {
	to, ok := parseChatJID(chatID, false)
	if !ok {
		return Message{}, errInvalidChatID
	}
	client := activeWAClient(false)
	if client == nil || wa.store == nil {
		return Message{}, errWAUnavailable
	}
	id, senderID := client.GenerateMessageID(), ""
	if client.Store.ID != nil {
		senderID = client.Store.ID.String()
	}
	msg := Message{
		ID: string(id), ClientSendID: clientSendID, ChatJID: chatID, SenderID: senderID,
		Text: text, Timestamp: time.Now().UTC().Format(time.RFC3339Nano), Status: "sent",
		IsFromMe: true, MentionedJIDs: append([]string{}, mentions...),
	}
	wire := &waE2E.Message{Conversation: proto.String(text)}
	var err error
	if replyID != "" {
		if msg.Quote, err = wa.store.messageTarget(ctx, chatID, replyID); err != nil {
			return Message{}, err
		}
	}
	if att != nil {
		if wire, err = uploadAttachment(ctx, client, att, text); err != nil {
			return Message{}, err
		}
		msg.MediaType, _, msg.AttachmentName, msg.MediaPayload = attachmentFromMessage(wire, true)
		if len(msg.MediaPayload) > 0 {
			msg.AttachmentName = att.name
			if _, _, _, media := getAttachment(wire); media != nil {
				wa.store.storeCachedMedia(mediaCacheKey(chatID, msg.ID, media), att.file)
			}
		}
	}
	if msg.Quote != nil || len(mentions) > 0 {
		attachMessageContext(wire, msg.Quote, mentions)
	}
	return wa.dispatchOutgoing(ctx, msg, func() (whatsmeow.SendResponse, error) {
		return client.SendMessage(ctx, to, wire, whatsmeow.SendRequestExtra{ID: id})
	})
}

func (wa *WAManager) dispatchOutgoing(ctx context.Context, msg Message, send func() (whatsmeow.SendResponse, error)) (Message, error) {
	w, q := &outgoingWrite{message: msg, ctx: context.WithoutCancel(ctx)}, &wa.outgoing
	q.mu.Lock()
	if q.tracked == nil {
		q.tracked = map[string]*outgoingWrite{}
	}
	q.tracked[msg.ID] = w
	q.mu.Unlock()
	if _, err := send(); err != nil {
		q.mu.Lock()
		delete(q.tracked, msg.ID)
		q.mu.Unlock()
		return Message{}, fmt.Errorf("failed to send message: %w", err)
	}
	wa.enqueueOutgoing(w)
	return msg, nil
}

func (wa *WAManager) MarkRead(ctx context.Context, chatID string, sendReceipt bool, messageIDs []string) (int, error) {
	chatJID, ok := parseChatJID(chatID, false)
	if !ok {
		return 0, errInvalidChatID
	}
	if wa.store == nil {
		return 0, errPersistMessage
	}
	unread, err := wa.store.readThrough(chatJID.String(), messageIDs, len(messageIDs) == 0, sendReceipt)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errPersistMessage, err)
	}
	realtimeHub.Publish(RealtimeEvent{Type: "receipt", Scope: "local_read", ChatID: chatJID.String(), MessageIDs: messageIDs})
	realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "unread", ChatID: chatJID.String()})
	return unread, nil
}
