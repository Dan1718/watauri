package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// --- Pairing & Mention Extraction ---

func TestExtractMentionedJIDsPreservesOrderAndSkipsQuotedMessage(t *testing.T) {
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("hello"),
		ContextInfo: &waE2E.ContextInfo{
			MentionedJID:  []string{"first@lid", "second@s.whatsapp.net"},
			QuotedMessage: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("quoted"), ContextInfo: &waE2E.ContextInfo{MentionedJID: []string{"quoted@lid"}}}},
		},
	}}
	got := extractMentionedJIDs(msg)
	failf(t, !slices.Equal(got, []string{"first@lid", "second@s.whatsapp.net"}), "extractMentionedJIDs() = %#v", got)
}

func TestMessageFromEventExtractsGroupMentionsWrappedMessagesAndEveryoneFlags(t *testing.T) {
	groupChat, directChat := parseTestJID(t, "999@g.us"), parseTestJID(t, "555@s.whatsapp.net")
	sender := parseTestJID(t, "111@lid")

	wrapped := &waE2E.Message{GroupMentionedMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("@120363430025782169@g.us any idea? Ask @111 and @everyone"),
			ContextInfo: &waE2E.ContextInfo{
				MentionedJID:   []string{"111@lid", "120363430025782169@g.us"},
				GroupMentions:  []*waE2E.GroupMention{{GroupJID: proto.String("120363430025782169@g.us"), GroupSubject: proto.String("Core Team")}, {GroupJID: proto.String("bad@s.whatsapp.net"), GroupSubject: proto.String("Invalid")}},
				NonJIDMentions: proto.Uint32(1),
				QuotedMessage: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text:        proto.String("quoted"),
					ContextInfo: &waE2E.ContextInfo{GroupMentions: []*waE2E.GroupMention{{GroupJID: proto.String("888@g.us"), GroupSubject: proto.String("Quoted")}}, NonJIDMentions: proto.Uint32(1)},
				}},
			},
		},
	}}}
	msg, ok := messageFromEvent(&events.Message{
		Info:    types.MessageInfo{MessageSource: types.MessageSource{Chat: groupChat, Sender: sender, IsGroup: true}, ID: "m-wrapped", Timestamp: time.Unix(1700000000, 0)},
		Message: wrapped,
	})
	failf(t, !ok || msg.Text != "@120363430025782169@g.us any idea? Ask @111 and @everyone", "msg=%+v ok=%v", msg, ok)
	failf(t, !slices.Equal(msg.MentionedJIDs, []string{"111@lid"}), "group JID leaked into mentionedJIDs: %#v", msg.MentionedJIDs)
	failf(t, len(msg.GroupMentions) != 1 || msg.GroupMentions[0] != (GroupMention{GroupJID: "120363430025782169@g.us", GroupSubject: "Core Team"}), "groupMentions=%#v", msg.GroupMentions)
	failIf(t, !msg.MentionsEveryone, "expected MentionsEveryone from ContextInfo.NonJIDMentions=1")

	// History sync SourceWebMsg.NonJIDMentions=1 in group chat, vs bit-0 unset (2), vs direct chat.
	histMsg, ok := messageFromEvent(&events.Message{
		Info:         types.MessageInfo{MessageSource: types.MessageSource{Chat: groupChat, Sender: sender, IsGroup: true}, ID: "m-hist", Timestamp: time.Unix(1700000001, 0)},
		Message:      &waE2E.Message{Conversation: proto.String("Hey @all")},
		SourceWebMsg: &waWeb.WebMessageInfo{NonJIDMentions: proto.Uint32(1)},
	})
	failf(t, !ok || !histMsg.MentionsEveryone, "expected MentionsEveryone from WebMessageInfo.NonJIDMentions=1: %+v", histMsg)

	otherBit, ok := messageFromEvent(&events.Message{
		Info:    types.MessageInfo{MessageSource: types.MessageSource{Chat: groupChat, Sender: sender, IsGroup: true}, ID: "m-bit2", Timestamp: time.Unix(1700000002, 0)},
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("@all"), ContextInfo: &waE2E.ContextInfo{NonJIDMentions: proto.Uint32(2)}}},
	})
	failf(t, !ok || otherBit.MentionsEveryone, "non-bit-0 NonJIDMentions should not set MentionsEveryone: %+v", otherBit)

	directMsg, ok := messageFromEvent(&events.Message{
		Info:    types.MessageInfo{MessageSource: types.MessageSource{Chat: directChat, Sender: directChat}, ID: "m-dm", Timestamp: time.Unix(1700000003, 0)},
		Message: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("@everyone"), ContextInfo: &waE2E.ContextInfo{NonJIDMentions: proto.Uint32(1)}}},
	})
	failf(t, !ok || directMsg.MentionsEveryone, "direct chat should never set MentionsEveryone: %+v", directMsg)
}

func TestStartPairingFailuresRestoreUnauthenticatedState(t *testing.T) {
	closedCh := func() (<-chan whatsmeow.QRChannelItem, error) {
		ch := make(chan whatsmeow.QRChannelItem)
		close(ch)
		return ch, nil
	}
	itemCh := func(item whatsmeow.QRChannelItem) func() (<-chan whatsmeow.QRChannelItem, error) {
		return func() (<-chan whatsmeow.QRChannelItem, error) {
			ch := make(chan whatsmeow.QRChannelItem, 1)
			ch <- item
			return ch, nil
		}
	}
	openCh := func() (<-chan whatsmeow.QRChannelItem, error) { return make(chan whatsmeow.QRChannelItem), nil }
	for _, tc := range []struct {
		name         string
		getQR        func() (<-chan whatsmeow.QRChannelItem, error)
		connect      func() error
		qrTimeout    time.Duration
		blockConnect bool
	}{
		{"QR channel setup error", func() (<-chan whatsmeow.QRChannelItem, error) { return nil, errors.New("setup failed") }, nil, 0, false},
		{"connect error", openCh, func() error { return errors.New("connect failed") }, 0, false},
		{"channel closes before success", closedCh, nil, 0, false},
		{"QR channel error", itemCh(whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventError, Error: errors.New("pairing failed")}), nil, 0, false},
		{"terminal QR event", itemCh(whatsmeow.QRChannelItem{Event: "err-client-outdated"}), nil, 0, false},
		{"no QR before timeout despite Connect hanging", openCh, nil, 10 * time.Millisecond, true},
		{"WhatsApp QR timeout event", itemCh(whatsmeow.QRChannelItem{Event: "timeout"}), nil, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			if tc.blockConnect {
				defer close(release)
			}
			m := &WAManager{
				status: "connecting", qrCode: "stale-qr", pairingAttempt: 1, pairingQRTimeout: tc.qrTimeout,
				getQRChannel:      func(context.Context) (<-chan whatsmeow.QRChannelItem, error) { return tc.getQR() },
				connectForPairing: tc.connect,
			}
			if tc.blockConnect {
				m.connectForPairing = func() error { <-release; return nil }
			} else if m.connectForPairing == nil {
				m.connectForPairing = func() error { return nil }
			}
			m.runPairingAttempt(1)
			s := m.authSnapshot()
			failf(t, s.Status != "unauthenticated" || s.QR != "", "got %+v", s)
		})
	}
}

func TestStartPairingSuccessAndRetryAfterFailure(t *testing.T) {
	newTestStore(t)
	var starts atomic.Int32
	m := &WAManager{status: "connecting", pairingAttempt: 1, pairingQRTimeout: time.Second, store: store, connectForPairing: func() error { return nil }}
	m.getQRChannel = func(context.Context) (<-chan whatsmeow.QRChannelItem, error) {
		if starts.Add(1) == 1 {
			ch := make(chan whatsmeow.QRChannelItem)
			close(ch)
			return ch, nil
		}
		ch := make(chan whatsmeow.QRChannelItem, 1)
		m.bindCache("123@s.whatsapp.net", false)
		ch <- whatsmeow.QRChannelItem{Event: "success"}
		return ch, nil
	}
	m.runPairingAttempt(1)
	failf(t, m.GetStatus() != "unauthenticated", "status=%q", m.GetStatus())
	m.StartPairing()
	waitUntil(t, time.Second, "waiting for reconnecting", func() bool { return m.GetStatus() == "reconnecting" })
	failf(t, starts.Load() != 2, "starts=%d", starts.Load())
}

func TestOldPairingFailureDoesNotOverwriteCurrentAttempt(t *testing.T) {
	m := &WAManager{status: "connecting", pairingAttempt: 2}
	m.failPairingAttempt(1, "stale failure")
	failf(t, m.GetStatus() != "connecting", "status=%q", m.GetStatus())
}

func TestPairingQRTimeoutOnlyAppliesUntilFirstQR(t *testing.T) {
	newTestStore(t)
	ch := make(chan whatsmeow.QRChannelItem, 2)
	ch <- whatsmeow.QRChannelItem{Event: "err-scanned-without-multidevice"}
	ch <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "pairing-code"}
	m := &WAManager{
		status: "unauthenticated", pairingQRTimeout: 10 * time.Millisecond, store: store,
		getQRChannel: func(context.Context) (<-chan whatsmeow.QRChannelItem, error) { return ch, nil }, connectForPairing: func() error { return nil },
	}
	m.StartPairing()
	waitUntil(t, time.Second, "waiting for QR", func() bool { return m.authSnapshot().QR != "" })
	time.Sleep(20 * time.Millisecond)
	failf(t, m.GetStatus() != "connecting", "status=%q", m.GetStatus())
	m.bindCache("123@s.whatsapp.net", false)
	ch <- whatsmeow.QRChannelItem{Event: "success"}
	waitUntil(t, time.Second, "waiting for reconnecting", func() bool { return m.GetStatus() == "reconnecting" })
}

// --- Realtime SSE Hub ---

func TestEventHubPublishesAndCleansUpSubscribers(t *testing.T) {
	hub := NewEventHub()
	updates, unsubscribe := hub.Subscribe()
	failf(t, hub.SubscriberCount() != 1, "count=%d", hub.SubscriberCount())
	want := RealtimeEvent{Type: "receipt", ChatID: "chat@g.us", MessageIDs: []string{"m1", "m2"}}
	hub.Publish(want)
	select {
	case got := <-updates:
		failf(t, got.Type != want.Type || got.ChatID != want.ChatID || !slices.Equal(got.MessageIDs, want.MessageIDs), "event=%#v", got)
	case <-time.After(time.Second):
		t.Fatal("timed out")
	}
	unsubscribe()
	unsubscribe()
	failf(t, hub.SubscriberCount() != 0, "count=%d", hub.SubscriberCount())
	hub.Publish(RealtimeEvent{Type: "chat"})
}

func TestEventHubReplacesBacklogForSlowSubscribers(t *testing.T) {
	hub := NewEventHub()
	updates, unsubscribe := hub.Subscribe()
	defer unsubscribe()
	for i := range realtimeClientBuffer + 1 {
		hub.Publish(RealtimeEvent{Type: "message", ChatID: fmt.Sprintf("chat-%d", i)})
	}
	failIf(t, len(updates) != 1 || (<-updates).Type != "resync", "overflow did not collapse to resync")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range updates {
		}
	}()
	for i := range realtimeClientBuffer * 8 {
		hub.Publish(RealtimeEvent{Type: "message", ChatID: fmt.Sprintf("burst-%d", i)})
	}
	unsubscribe()
	<-done
}

func readInitialAuth(t *testing.T, scanner *bufio.Scanner, want string) {
	t.Helper()
	if !scanner.Scan() || scanner.Text() != "event: auth" || !scanner.Scan() {
		t.Fatalf("missing initial auth frame: %q (%v)", scanner.Text(), scanner.Err())
	}
	var ev RealtimeEvent
	must(t, json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &ev))
	if ev.Auth == nil || ev.Auth.Status != want || !ev.Auth.Paired || !scanner.Scan() || scanner.Text() != "" {
		t.Fatalf("unexpected auth snapshot: %+v", ev.Auth)
	}
}

func TestSSEAuthSnapshotOnConnectAndReconnect(t *testing.T) {
	manager := &WAManager{paired: true, status: "reconnecting"}
	withTempWA(t, manager)
	hub := NewEventHub()
	hub.Publish(RealtimeEvent{Type: "sync", SyncType: "recent", SyncState: "running"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleEventsWithHub(w, r, hub) }))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 3 * time.Second
	for _, status := range []string{"connected", "offline", "connected"} {
		// Transition while disconnected, without a live event to replay.
		manager.mu.Lock()
		manager.status = status
		manager.mu.Unlock()
		resp := mustVal(client.Get(srv.URL))(t)
		func() {
			defer resp.Body.Close()
			scanner := bufio.NewScanner(resp.Body)
			readInitialAuth(t, scanner, status)
			if !scanner.Scan() || scanner.Text() != "event: sync" {
				t.Fatal("missing sync replay after auth")
			}
		}()
	}
}

func TestHandleEventsStreamsEventsAndCleansUpOnDisconnect(t *testing.T) {
	withTempWA(t, &WAManager{paired: true, status: "connected"})
	hub := NewEventHub()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleEventsWithHub(w, r, hub) }))
	defer srv.Close()
	resp := mustVal(http.DefaultClient.Get(srv.URL))(t)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		resp.Body.Close()
		t.Fatalf("SSE=%d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	waitUntil(t, time.Second, "subscriber not registered", func() bool { return hub.SubscriberCount() == 1 })
	hub.Publish(RealtimeEvent{Type: "message", ChatID: "chat-1", MessageIDs: []string{"msg-1"}})
	scanner, got := bufio.NewScanner(resp.Body), ""
	readInitialAuth(t, scanner, "connected")
	for range 2 {
		if !scanner.Scan() {
			resp.Body.Close()
			t.Fatalf("scan: %v", scanner.Err())
		}
		got += scanner.Text() + "\n"
	}
	must(t, resp.Body.Close())
	failf(t, !strings.Contains(got, "event: message") || !strings.Contains(got, `"chatId":"chat-1"`), "SSE frame=%q", got)
	waitUntil(t, time.Second, "subscriber not cleaned up", func() bool { return hub.SubscriberCount() == 0 })
}

func TestHandleEventsRejectsNonGetRequests(t *testing.T) {
	rec := httptest.NewRecorder()
	handleEventsWithHub(rec, httptest.NewRequest(http.MethodPost, "/api/events", nil), NewEventHub())
	failf(t, rec.Code != http.StatusMethodNotAllowed, "status=%d", rec.Code)
}

func TestLiveMessagePersistencePublishesChatScopedInvalidation(t *testing.T) {
	newTestStore(t)
	updates, unsubscribe := realtimeHub.Subscribe()
	defer unsubscribe()
	chat, sender, m := parseTestJID(t, "123@s.whatsapp.net"), parseTestJID(t, "456@s.whatsapp.net"), &WAManager{store: store}
	evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: chat, Sender: sender}, ID: "message-1", Timestamp: time.Now()}, Message: &waE2E.Message{Conversation: proto.String("hello")}}
	if ok, _ := m.storeMessageEventContext(t.Context(), evt, "live"); !ok {
		t.Fatal("live message not persisted")
	}
	select {
	case got := <-updates:
		failf(t, got.Type != "message" || got.ChatID != chat.String() || !slices.Equal(got.MessageIDs, []string{"message-1"}) || !got.Incoming, "event=%#v", got)
	case <-time.After(time.Second):
		t.Fatal("missing message invalidation")
	}
	if ok, _ := m.storeMessageEventContext(t.Context(), evt, "live"); !ok {
		t.Fatal("replay failed")
	}
	select {
	case got := <-updates:
		t.Fatalf("replay published second event: %#v", got)
	default:
	}
}

func TestOfflineSyncReplaysMetricsWithoutDelayingMessages(t *testing.T) {
	hub := NewEventHub()
	ev := RealtimeEvent{Type: "sync", SyncType: "offline", SyncState: "running", Metrics: &SyncMetrics{Processed: 87, ElapsedSeconds: 5, MessagesPerSecond: 17.4}}
	hub.Publish(ev)
	updates, closeUpdates := hub.Subscribe()
	defer closeUpdates()
	got := <-updates
	failf(t, got.Progress != nil || got.Metrics == nil || *got.Metrics != *ev.Metrics, "snapshot=%+v", got)
	hub.Publish(RealtimeEvent{Type: "receipt"})
	failIf(t, (<-updates).Type != "receipt", "catch-up delayed receipt")
	for range realtimeClientBuffer + 1 {
		hub.Publish(RealtimeEvent{Type: "chat"})
	}
	failIf(t, len(updates) != 2 || (<-updates).SyncState != "reset" || (<-updates).SyncType != "offline", "overflow lost sync state")
	ev.SyncState = "completed"
	hub.Publish(ev)
	failIf(t, (<-updates).SyncState != "completed", "missing completion")
	later, closeLater := hub.Subscribe()
	defer closeLater()
	failIf(t, len(later) != 0, "completed sync replayed")
}

func TestHistorySyncProgressLifecycle(t *testing.T) {
	newTestStore(t)
	oldHub, hub := realtimeHub, NewEventHub()
	realtimeHub = hub
	defer func() { realtimeHub = oldHub }()

	drainSync := func(ch <-chan RealtimeEvent) []RealtimeEvent {
		var out []RealtimeEvent
		for {
			select {
			case ev := <-ch:
				if ev.Type == "sync" {
					out = append(out, ev)
				}
			default:
				return out
			}
		}
	}
	updates, closeUpdates := hub.Subscribe()
	defer closeUpdates()
	assertNoCoalescing := func(label string) {
		t.Helper()
		hub.Publish(RealtimeEvent{Type: "receipt"})
		for {
			select {
			case ev := <-updates:
				if ev.Type == "receipt" {
					return
				}
			default:
				t.Fatalf("%s left history sync coalescing active", label)
			}
		}
	}

	// Verify final-chunk classification for explicit non-zero progress vs nil/zero progress.
	failIf(t, historySyncChunkFinal(&waHistorySync.HistorySync{SyncType: waHistorySync.HistorySync_ON_DEMAND.Enum(), Progress: proto.Uint32(40)}), "explicit progress 40 on ON_DEMAND should not be final")
	failIf(t, !historySyncChunkFinal(&waHistorySync.HistorySync{SyncType: waHistorySync.HistorySync_ON_DEMAND.Enum()}), "nil progress on ON_DEMAND should be final")
	failIf(t, !historySyncChunkFinal(&waHistorySync.HistorySync{SyncType: waHistorySync.HistorySync_INITIAL_STATUS_V3.Enum(), Progress: proto.Uint32(0)}), "explicit 0 progress on INITIAL_STATUS_V3 should be final")
	failIf(t, historySyncChunkFinal(&waHistorySync.HistorySync{SyncType: waHistorySync.HistorySync_RECENT.Enum(), Progress: proto.Uint32(0)}), "explicit 0 progress on RECENT should not be final")

	m := &WAManager{store: store}

	// Metadata-only chunk (Progress == nil): emits no sidebar sync event and releases coalescing on completion.
	m.processHistoryChunk(&waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_INITIAL_STATUS_V3.Enum(),
	}, false, nil)
	failf(t, len(drainSync(updates)) != 0, "metadata-only chunk emitted sync events")
	assertNoCoalescing("metadata-only chunk")

	// Single-shot message chunk (INITIAL_BOOTSTRAP, Progress == nil): emits running -> completed and clears snapshot.
	m.processHistoryChunk(&waHistorySync.HistorySync{
		SyncType:      waHistorySync.HistorySync_INITIAL_BOOTSTRAP.Enum(),
		Conversations: []*waHistorySync.Conversation{{ID: proto.String("123@s.whatsapp.net")}},
	}, false, nil)
	bootEvents := drainSync(updates)
	failf(t, len(bootEvents) != 2 || bootEvents[0].SyncState != "running" || bootEvents[1].SyncState != "completed" || bootEvents[1].Progress != nil, "bootstrap sync events=%+v", bootEvents)
	assertNoCoalescing("bootstrap chunk")
	snapAfterBoot, closeBoot := hub.Subscribe()
	failIf(t, len(snapAfterBoot) != 0, "completed single-shot sync replayed to new subscriber")
	closeBoot()

	// Multi-chunk RECENT: chunk 1 records lastRate via finishHistorySyncChunk; chunk 2 carries it on begin only and completes at 100%.
	chunk1Data := &waHistorySync.HistorySync{
		SyncType:   waHistorySync.HistorySync_RECENT.Enum(),
		ChunkOrder: proto.Uint32(1),
		Progress:   proto.Uint32(3),
	}
	m.processHistoryChunk(chunk1Data, false, nil)
	chunk1 := drainSync(updates)
	failf(t, len(chunk1) != 2 || chunk1[0].SyncState != "running" || chunk1[1].SyncState != "running" || chunk1[1].Progress == nil || *chunk1[1].Progress != 3, "chunk1 events=%+v", chunk1)
	m.historySyncMu.Lock()
	recentSt, recentGen := m.historySyncs["RECENT"], m.historySyncGen
	m.historySyncMu.Unlock()
	m.finishHistorySyncChunk(chunk1Data, recentSt, recentGen, historySyncStats{messagesSeen: 500}, 250)

	m.processHistoryChunk(&waHistorySync.HistorySync{
		SyncType:   waHistorySync.HistorySync_RECENT.Enum(),
		ChunkOrder: proto.Uint32(2),
		Progress:   proto.Uint32(100),
	}, false, nil)
	chunk2 := drainSync(updates)
	failf(t, len(chunk2) != 2 || chunk2[0].Metrics == nil || chunk2[0].Metrics.Processed != 500 || chunk2[0].Metrics.MessagesPerSecond != 250 || chunk2[1].Metrics == nil || chunk2[1].Metrics.MessagesPerSecond != 0 || chunk2[1].SyncState != "completed" || chunk2[1].Progress == nil || *chunk2[1].Progress != 100, "chunk2 events=%+v", chunk2)
	assertNoCoalescing("completed RECENT sync")
	snapAfterRecent, closeRecent := hub.Subscribe()
	failIf(t, len(snapAfterRecent) != 0, "completed RECENT sync replayed to new subscriber")
	closeRecent()

	// Mid-chunk logout: endSession clears state and prevents the in-flight chunk from resurrecting syncProgress or historySyncs.
	m.historyWrites.acquire(false, false)
	doneChunk := make(chan struct{})
	go func() {
		defer close(doneChunk)
		m.processHistoryChunk(&waHistorySync.HistorySync{
			SyncType:      waHistorySync.HistorySync_RECENT.Enum(),
			ChunkOrder:    proto.Uint32(1),
			Progress:      proto.Uint32(40),
			Conversations: []*waHistorySync.Conversation{{ID: proto.String("456@s.whatsapp.net")}},
		}, false, nil)
	}()
	select {
	case ev := <-updates:
		failf(t, ev.Type != "sync" || ev.SyncType != "RECENT" || ev.SyncState != "running", "unexpected initial chunk event=%+v", ev)
	case <-time.After(time.Second):
		t.Fatal("chunk did not publish running state")
	}
	staleGen := m.historySyncGeneration()
	m.endSession()
	logoutEvents := drainSync(updates)
	failf(t, len(logoutEvents) != 1 || logoutEvents[0].SyncType != "RECENT" || logoutEvents[0].SyncState != "logged_out", "logout sync events=%+v", logoutEvents)
	m.historyWrites.release()
	<-doneChunk
	failf(t, len(drainSync(updates)) != 0, "in-flight chunk published sync events after logout")
	assertNoCoalescing("mid-chunk logout")
	m.historySyncMu.Lock()
	remaining := len(m.historySyncs)
	m.historySyncMu.Unlock()
	failf(t, remaining != 0, "historySyncs not empty after mid-chunk logout: %d", remaining)
	snapAfterLogout, closeLogout := hub.Subscribe()
	failIf(t, len(snapAfterLogout) != 0, "logged-out sync replayed to new subscriber")
	closeLogout()

	// Stale queued chunk from before logout is skipped without recreating historySyncs or coalescing.
	m.processHistoryChunkGen(&waHistorySync.HistorySync{
		SyncType:   waHistorySync.HistorySync_RECENT.Enum(),
		ChunkOrder: proto.Uint32(2),
		Progress:   proto.Uint32(45),
	}, false, nil, staleGen)
	failf(t, len(drainSync(updates)) != 0, "stale queued chunk emitted sync events after logout")
	assertNoCoalescing("stale queued chunk after logout")
	m.historySyncMu.Lock()
	remaining = len(m.historySyncs)
	m.historySyncMu.Unlock()
	failf(t, remaining != 0, "stale queued chunk recreated historySyncs: %d", remaining)
}

// --- Group Roster Sync & History Batches ---

func snapshotMembers(n int) []types.GroupParticipant {
	members := make([]types.GroupParticipant, n)
	for i := range members {
		id := fmt.Sprint(10000 + i)
		members[i] = types.GroupParticipant{JID: types.NewJID(id, types.HiddenUserServer), PhoneNumber: types.NewJID(id, types.DefaultUserServer), DisplayName: "Member", IsAdmin: i%10 == 0}
	}
	return members
}

func TestReconnectRosterOnlyWritesChanges(t *testing.T) {
	newTestStore(t)
	manager, group, members := &WAManager{store: store}, "123@g.us", snapshotMembers(rosterBatchSize+1)
	must(t, store.UpsertChat(Chat{ID: group, IsGroup: true}))
	var rev int64
	run := func(want int) {
		t.Helper()
		var stats rosterStats
		if n, err := manager.persistRoster(group, members, &rev, &stats); err != nil || n != len(members) || stats.batches != 2 || stats.unchanged != want {
			t.Fatalf("n=%d stats=%+v err=%v", n, stats, err)
		}
	}
	run(0)
	before := queryVal[int](t, store.db, "SELECT total_changes()")
	run(len(members))
	failIf(t, queryVal[int](t, store.db, "SELECT total_changes()") != before, "unchanged snapshot wrote rows")
	members[0].IsAdmin, members[1].DisplayName = false, "Updated"
	run(len(members) - 2)
	failIf(t, queryVal[int](t, store.db, "SELECT total_changes()")-before != 2, "expected two row changes")
	run(len(members))
	failIf(t, queryVal[string](t, store.db, "SELECT push_name FROM contacts WHERE jid=?", members[1].PhoneNumber.String()) != "Updated" || participantRanks(t, group)[members[0].PhoneNumber.String()] != 0, "updates not persisted")
}

func TestIncomingMessagePrecedesWaitingRoster(t *testing.T) {
	newTestStore(t)
	manager, group := &WAManager{store: store}, "123@g.us"
	must(t, store.UpsertChat(Chat{ID: group, IsGroup: true}))
	mustExec(t, store.db, `CREATE TRIGGER check_priority BEFORE INSERT ON chat_participants WHEN NOT EXISTS (SELECT 1 FROM messages WHERE id='first') BEGIN SELECT RAISE(ABORT,'roster passed waiting message'); END`)
	gate := &manager.historyWrites
	gate.acquire(false, false)
	rosterDone, msgDone := make(chan error, 1), make(chan bool, 1)
	go func() {
		var rev int64
		_, err := manager.persistRoster(group, snapshotMembers(1), &rev, &rosterStats{})
		rosterDone <- err
	}()
	chat := parseTestJID(t, "234@s.whatsapp.net")
	evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: chat, Sender: chat}, ID: "first", Timestamp: time.Now()}, Message: &waE2E.Message{Conversation: proto.String("test")}}
	go func() { msgDone <- manager.handleCurrentMessage(context.Background(), evt, false, time.Time{}) }()
	waitUntil(t, time.Second, "message did not enter queue", func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		return gate.currentWaiting > 0
	})
	gate.release()
	failIf(t, !<-msgDone, "incoming message not inserted")
	must(t, <-rosterDone)
	before := queryVal[int](t, store.db, "SELECT total_changes()")
	failIf(t, manager.handleCurrentMessage(context.Background(), evt, false, time.Time{}) || queryVal[int](t, store.db, "SELECT total_changes()") != before, "duplicate changed database")
}

func TestRosterConstraintFailureIsolated(t *testing.T) {
	newTestStore(t)
	manager, group := &WAManager{store: store}, "123@g.us"
	must(t, store.UpsertChat(Chat{ID: group, IsGroup: true}))
	mustExec(t, store.db, `CREATE TRIGGER reject_member BEFORE INSERT ON chat_participants WHEN NEW.user_jid='10001@s.whatsapp.net' BEGIN SELECT RAISE(ABORT,'rejected member'); END`)
	var rev int64
	var stats rosterStats
	if n, err := manager.persistRoster(group, snapshotMembers(3), &rev, &stats); err != nil || n != 2 || stats.failed != 1 || len(participantRanks(t, group)) != 2 {
		t.Fatalf("n=%d stats=%+v err=%v", n, stats, err)
	}
	failIf(t, queryVal[int](t, store.db, "SELECT COUNT(*) FROM jid_mappings WHERE lid_jid='10001@lid'") != 0, "failed member mapping leaked")
}

func TestInsertHistoryMessagesPreservesDuplicatesRevisionsAndChatSummary(t *testing.T) {
	newTestStore(t)
	msgs := []Message{
		{ID: "m1", ChatJID: "c1", SenderID: "sender", Text: "first", Timestamp: "2025-01-01T00:00:00Z", Status: "received", MentionedJIDs: []string{"a@s.whatsapp.net"}},
		{ID: "m2", ChatJID: "c1", SenderID: "sender", Text: "last", Timestamp: "2025-01-01T00:00:02Z", Status: "received"},
	}
	failIf(t, insertHist(t, msgs, map[string]string{"sender": "Sender"}) != 2 || insertHist(t, msgs, nil) != 0, "unexpected insert counts")
	r1, r2 := queryVal[int64](t, store.db, `SELECT revision FROM messages WHERE id='m1'`), queryVal[int64](t, store.db, `SELECT revision FROM messages WHERE id='m2'`)
	failIf(t, queryVal[int](t, store.db, `SELECT COUNT(*) FROM messages WHERE chat_jid = 'c1'`) != 2 || r1 == 0 || r2 != r1+1 || queryVal[string](t, store.db, `SELECT last_message_id FROM chats WHERE jid='c1'`) != "m2" || queryVal[string](t, store.db, `SELECT mentioned_jids FROM messages WHERE id='m1'`) != `["a@s.whatsapp.net"]` || queryVal[string](t, store.db, `SELECT push_name FROM contacts WHERE jid='sender'`) != "Sender", "history summary/revisions mismatch")
}

func TestHistorySyncPreservesLocalReadState(t *testing.T) {
	newTestStore(t)
	snapshot := Chat{ID: "c1", UnreadCount: 1, UnreadCountSet: true}
	must(t, store.UpsertChat(snapshot))
	viewed := Message{ID: "viewed", ChatJID: "c1", Timestamp: "2025-01-01T00:00:02Z", Status: "received"}
	insertHist(t, []Message{viewed}, nil)
	failIf(t, mustVal(store.MarkChatRead("c1", []string{viewed.ID}))(t) != 0, "expected 0 unread")
	insertMsg(t, Message{ID: "reply", ChatJID: "c1", Timestamp: "2025-01-01T00:00:05Z", Status: "sent", IsFromMe: true}, false)
	insertMsg(t, Message{ID: "live", ChatJID: "c1", Timestamp: "2025-01-01T00:00:04Z", Status: "received"}, true)
	snapshot.UnreadCount = 8
	must(t, store.UpsertChat(snapshot))
	assertUnreadCount(t, "c1", 1)
	insertHist(t, []Message{
		{ID: "older", ChatJID: "c1", Timestamp: "2025-01-01T00:00:01Z", Status: "received"},
		{ID: "same-time", ChatJID: "c1", Timestamp: viewed.Timestamp, Status: "received"},
		{ID: "newer", ChatJID: "c1", Timestamp: "2025-01-01T00:00:03Z", Status: "received"},
	}, nil)
	assertUnreadCount(t, "c1", 2)
	eq(t, strings.Join(unreadIDs(t, "c1"), ","), "newer,live")
}

func TestWriteHistoryParticipantsKeepsHistoryInsertOnlyAndDepartures(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "g@g.us", IsGroup: true}))
	must(t, store.writeParticipant("g@g.us", "admin@s.whatsapp.net", 2, participantWrite{source: participantLive}))
	mustExec(t, store.db, `INSERT INTO participant_departures (chat_jid, user_jid, revision) VALUES ('g@g.us', 'left@s.whatsapp.net', 3)`)
	(&WAManager{store: store}).persistHistoryParticipants(&waHistorySync.Conversation{
		ID: proto.String("g@g.us"),
		Participant: []*waHistorySync.GroupParticipant{
			{UserJID: proto.String("admin@s.whatsapp.net"), Rank: waHistorySync.GroupParticipant_REGULAR.Enum()},
			{UserJID: proto.String("new@s.whatsapp.net"), Rank: waHistorySync.GroupParticipant_ADMIN.Enum()},
			{UserJID: proto.String("left@s.whatsapp.net"), Rank: waHistorySync.GroupParticipant_SUPERADMIN.Enum()},
		},
	})
	ranks := participantRanks(t, "g@g.us")
	failf(t, ranks["admin@s.whatsapp.net"] != 2 || ranks["new@s.whatsapp.net"] != 1 || len(ranks) != 2, "ranks=%v", ranks)
}

func TestHistoryBackfillDoesNotReplaceEqualTimestampLivePreview(t *testing.T) {
	newTestStore(t)
	const ts = "2025-01-01T00:00:00Z"
	insertTestMessages(t, Message{ID: "live", Timestamp: ts, Text: "live preview"})
	failIf(t, insertHist(t, []Message{{ID: "history", ChatJID: "c1", SenderID: "sender", Timestamp: ts, Text: "backfill"}}, nil) != 1, "history not inserted")
	chats := getChats(t)
	failf(t, len(chats) != 1 || chats[0].LastMessage == nil || chats[0].LastMessage.ID != "live", "chats=%+v", chats)
}

func TestSyncProgressRates(t *testing.T) {
	var output bytes.Buffer
	old := syncLog
	syncLog = log.New(&output, "", 0)
	defer func() { syncLog = old }()
	q := &historyQueue{ready: sync.NewCond(&sync.Mutex{}), pending: make([]queuedHistory, 2)}
	var m syncMeter
	m.begin("history", q, 42)
	m.add(100, 90, time.Second, time.Second)
	for _, step := range []struct {
		add, stored int
		at          time.Duration
	}{{0, 0, 5 * time.Second}, {50, 40, 10 * time.Second}} {
		if step.add > 0 {
			m.add(step.add, step.stored, 0, 0)
		}
		m.mu.Lock()
		m.report("running", m.start.Add(step.at))
		m.mu.Unlock()
	}
	m.end("completed")
	for _, want := range []string{"processed=150 stored=130 skipped=20", "msg_per_sec=10.00 avg_msg_per_sec=15.00", "progress=42% queued=2 parse=1s persist=1s"} {
		failf(t, !strings.Contains(output.String(), want), "missing %q in %s", want, output.String())
	}
}

// --- Benchmarks ---

func benchmarkMessages(i, count int) []Message {
	msgs, base := make([]Message, count), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for j := range msgs {
		msgs[j] = Message{ID: fmt.Sprintf("m-%d-%d", i, j), ChatJID: "c1", SenderID: "sender", Text: "benchmark history message", Timestamp: base.Add(time.Duration(j) * time.Second).Format(time.RFC3339Nano), Status: "received", MentionedJIDs: []string{}}
	}
	return msgs
}

func benchmarkHistoryMessagePersistence(b *testing.B, newStore func(*testing.B) *UserDataStore) {
	run := func(name string, fn func(*UserDataStore, []Message)) {
		b.Run(name, func(b *testing.B) {
			s := newStore(b)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				fn(s, benchmarkMessages(i, 100))
			}
		})
	}
	run("per_message_transaction", func(s *UserDataStore, msgs []Message) {
		for _, m := range msgs {
			_, err := s.insertMessageContext(context.Background(), m, false)
			must(b, err)
		}
	})
	run("conversation_batch", func(s *UserDataStore, msgs []Message) {
		mustVal(s.InsertHistoryMessagesContext(context.Background(), msgs, nil))(b)
	})
}
func BenchmarkHistoryMessagePersistence(b *testing.B) {
	benchmarkHistoryMessagePersistence(b, func(b *testing.B) *UserDataStore { return openTestStore(b, ":memory:") })
}
func BenchmarkHistoryMessagePersistenceOnDisk(b *testing.B) {
	benchmarkHistoryMessagePersistence(b, func(b *testing.B) *UserDataStore {
		return openTestStore(b, "file:"+filepath.Join(b.TempDir(), "userdata.db")+"?_pragma=journal_mode(WAL)")
	})
}
func BenchmarkReconnectRoster(b *testing.B) {
	s := openTestStore(b, "file:"+filepath.Join(b.TempDir(), "roster.db")+"?_pragma=journal_mode(WAL)")
	m, group := &WAManager{store: s}, types.GroupInfo{JID: types.NewJID("123", types.GroupServer), Participants: snapshotMembers(200)}
	var rev int64
	run := func() {
		eq(b, mustVal(m.persistGroupSnapshot(group, &rev, &rosterStats{}))(b), len(group.Participants))
	}
	run()
	b.ResetTimer()
	for range b.N {
		run()
	}
}
