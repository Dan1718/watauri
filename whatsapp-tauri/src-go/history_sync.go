package main

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const (
	historyBatchMessages = 100
	// Serialized size is a proxy for retained memory.
	historyQueueBytes  = 16 << 20
	historyQueueChunks = 4
)

type queuedHistory struct {
	data *waHistorySync.HistorySync
	size int
}

type historyQueue struct {
	ready   *sync.Cond
	pending []queuedHistory
	bytes   int
	active  int
}

func newHistoryQueue(wa *WAManager, syncTiming bool) *historyQueue {
	q := &historyQueue{ready: sync.NewCond(&sync.Mutex{})}
	go func() {
		for {
			q.ready.L.Lock()
			for len(q.pending) == 0 {
				q.ready.Wait()
			}
			next := q.pending[0]
			q.pending[0] = queuedHistory{}
			q.pending = q.pending[1:]
			q.ready.L.Unlock()

			wa.processHistoryChunk(next.data, syncTiming, q)

			q.ready.L.Lock()
			q.bytes -= next.size
			q.active--
			q.ready.Broadcast()
			q.ready.L.Unlock()
		}
	}()
	return q
}

func (q *historyQueue) enqueue(data *waHistorySync.HistorySync) {
	size := proto.Size(data)
	q.ready.L.Lock()
	defer q.ready.L.Unlock()
	// A single oversized chunk can run alone. The producer already holds it.
	for q.active >= historyQueueChunks || (q.active > 0 && q.bytes+size > historyQueueBytes) {
		q.ready.Wait()
	}
	q.pending = append(q.pending, queuedHistory{data: data, size: size})
	q.bytes += size
	q.active++
	q.ready.Broadcast()
}

// Current messages waiting for admission go before the next history batch.
type historyWritePriority struct {
	mu             sync.Mutex
	changed        *sync.Cond
	busy           bool
	currentWaiting int
}

func (p *historyWritePriority) lockCurrent() { p.lock(true) }
func (p *historyWritePriority) lockHistory() { p.lock(false) }

func (p *historyWritePriority) lock(current bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.changed == nil {
		p.changed = sync.NewCond(&p.mu)
	}
	if current {
		p.currentWaiting++
	}
	for p.busy || (!current && p.currentWaiting > 0) {
		p.changed.Wait()
	}
	if current {
		p.currentWaiting--
	}
	p.busy = true
}

func (p *historyWritePriority) unlock() {
	p.mu.Lock()
	p.busy = false
	p.changed.Broadcast()
	p.mu.Unlock()
}

func (wa *WAManager) writeHistoryMetadata(write func() error) error {
	wa.historyWrites.lockHistory()
	defer wa.historyWrites.unlock()
	return write()
}

func (wa *WAManager) processHistoryChunk(data *waHistorySync.HistorySync, syncTiming bool, queue *historyQueue) {
	base := wa.beginHistorySync(data)
	meter := syncMeter{notify: func(state string, metrics SyncMetrics) {
		progress := int(base.progress)
		if state == "chunk_completed" {
			progress = max(progress, int(data.GetProgress()))
		}
		metrics.Processed += base.messagesSeen
		metrics.ElapsedSeconds = int(time.Since(base.startedAt).Seconds())
		publishRealtime(RealtimeEvent{Type: "sync", SyncType: data.GetSyncType().String(), Progress: &progress, Metrics: &metrics})
	}}
	meter.begin(fmt.Sprintf("history type=%s chunk=%d", data.GetSyncType(), data.GetChunkOrder()), queue, data.GetProgress())
	ctx, finishChunk := traceStart(wa.historySyncTraceContext(data.GetSyncType().String()), "history_sync.chunk", map[string]any{
		"sync_type": data.GetSyncType().String(), "progress": data.GetProgress(), "conversation_count": len(data.GetConversations()),
	})
	defer finishChunk(nil)
	started := time.Now()
	var parseTime, persistTime time.Duration
	dumpHistorySync(data)
	if settings := data.GetGlobalSettings(); settings != nil && settings.AutoUnarchiveChats != nil && wa.store != nil {
		if err := wa.store.setAutoUnarchive(settings.GetAutoUnarchiveChats(), 0); err != nil {
			log.Printf("[wa] history archive setting: %v", err)
		}
	}

	pushnamesStored := 0
	inlineContactsStored := 0
	for _, push := range data.GetPushnames() {
		jid := push.GetID()
		pushName := push.GetPushname()
		if jid == "" {
			continue
		}
		if err := wa.writeHistoryMetadata(func() error {
			return wa.store.UpsertContact(User{ID: jid, PushName: pushName})
		}); err != nil {
			log.Printf("[wa] failed to upsert history pushname %s: %v", jid, err)
			continue
		}
		pushnamesStored++
	}

	conversationsSeen := len(data.GetConversations())
	conversationsStored := 0
	conversationsSkipped := 0
	messagesSeen := 0
	messagesStored := 0
	messagesSkipped := 0
	jidMappingsStored := 0
	jidMappingsSkipped := 0
	for _, mapping := range data.GetPhoneNumberToLidMappings() {
		pn, err := types.ParseJID(mapping.GetPnJID())
		if err != nil {
			log.Printf("[wa] history sync invalid phone jid mapping pn=%q lid=%q: %v", mapping.GetPnJID(), mapping.GetLidJID(), err)
			jidMappingsSkipped++
			continue
		}
		if pn.Server == types.LegacyUserServer {
			pn.Server = types.DefaultUserServer
		}
		lid, err := types.ParseJID(mapping.GetLidJID())
		if err != nil {
			log.Printf("[wa] history sync invalid lid mapping pn=%q lid=%q: %v", mapping.GetPnJID(), mapping.GetLidJID(), err)
			jidMappingsSkipped++
			continue
		}
		if lid.Server != types.HiddenUserServer || pn.Server != types.DefaultUserServer {
			log.Printf("[wa] history sync skipped unexpected jid mapping pn=%s lid=%s", pn, lid)
			jidMappingsSkipped++
			continue
		}

		if err := wa.writeHistoryMetadata(func() error {
			return wa.store.UpsertJIDMapping(lid.String(), pn.String())
		}); err != nil {
			log.Printf("[wa] failed to upsert history jid mapping %s -> %s: %v", lid, pn, err)
			jidMappingsSkipped++
			continue
		}

		jidMappingsStored++
	}
	log.Printf("[wa] Event: historySync type=%v chunk=%d progress=%d conversations=%d statusMessages=%d pushnames=%d/%d inlineContacts=%d/%d jidMappings=%d/%d skipped=%d",
		data.GetSyncType(), data.GetChunkOrder(), data.GetProgress(), conversationsSeen, len(data.GetStatusV3Messages()), pushnamesStored, len(data.GetPushnames()), inlineContactsStored, len(data.GetInlineContacts()), jidMappingsStored, len(data.GetPhoneNumberToLidMappings()), jidMappingsSkipped)

	for _, conv := range data.GetConversations() {
		chatJID, err := types.ParseJID(conv.GetID())
		if err != nil {
			log.Printf("[wa] history sync invalid chat jid %q : %v", conv.GetID(), err)
			conversationsSkipped++
			continue
		}
		canonicalChatJID := chatJID.String()
		if chatJID.Server != types.GroupServer {
			canonicalChatJID, err = wa.store.CanonicalDirectChatJID(chatJID.String())
			if err != nil {
				log.Printf("[wa] failed to canonicalize history chat %s: %v", chatJID, err)
				conversationsSkipped++
				continue
			}
		}
		name := conv.GetName()
		if name == "" {
			name = conv.GetDisplayName()
		}
		chat := Chat{
			ID:             canonicalChatJID,
			UnreadCount:    int(conv.GetUnreadCount()),
			UnreadCountSet: conv.UnreadCount != nil,
			IsGroup:        chatJID.Server == "g.us",
			IsPinned:       conv.GetPinned() != 0,
			PinChangedAt:   int64(conv.GetPinned()),
			IsArchived:     conv.GetArchived(),
			IsArchivedSet:  conv.Archived != nil,
		}
		if chat.IsGroup && conv.IsParentGroup != nil {
			chat.IsCommunity = conv.GetIsParentGroup()
			chat.IsCommunitySet = true
		}

		if name != "" {
			chat.Name = &name
		}
		if err := wa.writeHistoryMetadata(func() error {
			return wa.store.UpsertHistoryChat(chat)
		}); err != nil {
			log.Printf("[wa] failed to upsert history chat %s: %v", chatJID, err)
			conversationsSkipped++
			continue
		}
		if chat.IsGroup {
			wa.historyWrites.lockHistory()
			wa.persistHistoryParticipants(conv)
			wa.historyWrites.unlock()
			if err := wa.writeHistoryMetadata(func() error {
				return wa.store.UpsertGroupMetadata(canonicalChatJID, groupMetadataUpdateFromHistoryConversation(conv))
			}); err != nil {
				log.Printf("[wa] failed to upsert history group metadata %s: %v", canonicalChatJID, err)
			}
		}
		conversationsStored++

		// Locate the initial read boundary from the newest inbound rows first,
		// even when WhatsApp sends the conversation in a different order.
		history := slices.Clone(conv.GetMessages())
		slices.SortFunc(history, func(a, b *waHistorySync.HistorySyncMsg) int {
			left, right := a.GetMessage(), b.GetMessage()
			if left.GetMessageTimestamp() != right.GetMessageTimestamp() {
				if left.GetMessageTimestamp() > right.GetMessageTimestamp() {
					return -1
				}
				return 1
			}
			return strings.Compare(right.GetKey().GetID(), left.GetKey().GetID())
		})
		for start := 0; start < len(history); start += historyBatchMessages {
			end := min(start+historyBatchMessages, len(history))
			phaseStarted := time.Now()
			historyMessages := make([]Message, 0, end-start)
			var reactions []reactionUpdate
			historyPushNames := make(map[string]string)
			for _, historymsg := range history[start:end] {
				messagesSeen++
				reactions = append(reactions, historyReactions(chatJID, historymsg.GetMessage())...)
				if info := historymsg.GetMessage(); info.GetPinInChat() != nil {
					if err := wa.store.historyPin(canonicalChatJID, info); err != nil {
						log.Print(err)
					}
				}
				info := historymsg.GetMessage()
				if info.GetMessageStubType() == waWeb.WebMessageInfo_REVOKE || info.GetMessageStubType() == waWeb.WebMessageInfo_ADMIN_REVOKE {
					if err := wa.store.changeMessage(canonicalChatJID, messageChange{Kind: "revoke", ID: info.GetKey().GetID(), At: int64(info.GetMessageTimestamp()) * 1000}); err != nil {
						log.Print(err)
					} else if info.GetMessageTimestamp() > 0 {
						// A history stub may be the only copy of a revoked message.
						key := info.GetKey()
						sender := key.GetParticipant()
						if sender == "" {
							sender = info.GetParticipant()
						}
						if sender == "" && !key.GetFromMe() {
							sender = chatJID.String()
						}
						status := "received"
						if key.GetFromMe() {
							status = "sent"
						}
						historyMessages = append(historyMessages, Message{ID: key.GetID(), ChatJID: canonicalChatJID, SenderID: sender, IsFromMe: key.GetFromMe(), Timestamp: time.Unix(int64(info.GetMessageTimestamp()), 0).Format(time.RFC3339), Status: status})
					}
					continue
				}
				evt, err := wa.client.ParseWebMessage(chatJID, historymsg.GetMessage())
				if err != nil {
					log.Printf("[wa] failed to parse history message in %s: %v ", chatJID, err)
					messagesSkipped++
					continue
				}
				if evt == nil {
					log.Printf("[wa] skipped nil parsed history message in %s", chatJID)
					messagesSkipped++
					continue
				}
				if c, ok := eventChange(evt); ok {
					if err := wa.store.changeMessage(canonicalChatJID, c); err != nil {
						log.Print(err)
					}
					continue
				}
				if evt.Message.GetReactionMessage() != nil {
					reactions = append(reactions, eventReaction(evt))
					continue
				}
				if evt.Message.GetPinInChatMessage() != nil {
					if err := wa.store.applyPin(canonicalChatJID, evt.Message, evt.Info.Timestamp); err != nil {
						log.Print(err)
					}
					continue
				}
				message, ok := messageFromEvent(evt)
				if !ok {
					messagesSkipped++
					continue
				}
				message.ChatJID = canonicalChatJID
				historyMessages = append(historyMessages, message)
				if evt.Info.PushName != "" && evt.Info.Sender.User != "" && evt.Info.Sender.Server != "" {
					historyPushNames[evt.Info.Sender.String()] = evt.Info.PushName
				}
			}
			batchParse := time.Since(phaseStarted)
			parseTime += batchParse
			phaseStarted = time.Now()
			wa.historyWrites.lockHistory()
			insertCtx, finishInsert := traceStart(ctx, "history_sync.insert_messages", map[string]any{"count": len(historyMessages)})
			inserted, err := wa.store.InsertHistoryMessagesContext(insertCtx, historyMessages, historyPushNames)
			finishInsert(err)
			if reactionErr := wa.store.applyReactions(insertCtx, canonicalChatJID, reactions); reactionErr != nil {
				log.Printf("[wa] history reactions: %v", reactionErr)
			}
			wa.historyWrites.unlock()
			batchPersist := time.Since(phaseStarted)
			persistTime += batchPersist
			if err != nil {
				inserted = 0
			}
			meter.add(end-start, inserted, batchParse, batchPersist)
			if err != nil {
				log.Printf("[wa] failed to persist history messages for %s: %v", chatJID, err)
				messagesSkipped += len(historyMessages)
			} else {
				messagesStored += inserted
				messagesSkipped += len(historyMessages) - inserted
			}
		}
	}
	if syncTiming {
		total := time.Since(started)
		log.Printf("[wa] history sync timing type=%s chunk=%d total=%v parse=%v persist=%v other=%v",
			data.GetSyncType(), data.GetChunkOrder(), total, parseTime, persistTime, total-parseTime-persistTime)
	}
	go wa.SyncContacts(ctx)
	meter.end("chunk_completed")
	wa.finishHistorySyncChunk(data, historySyncStats{
		conversationsSeen: conversationsSeen, conversationsStored: conversationsStored, conversationsSkipped: conversationsSkipped,
		messagesSeen: messagesSeen, messagesStored: messagesStored, messagesSkipped: messagesSkipped,
		pushnamesStored: pushnamesStored, pushnamesSeen: len(data.GetPushnames()),
		jidMappingsStored: jidMappingsStored, jidMappingsSeen: len(data.GetPhoneNumberToLidMappings()), jidMappingsSkipped: jidMappingsSkipped,
	})
	log.Printf("[wa] historySync done type=%v chunk=%d progress=%d conversationsSeen=%d conversationsStored=%d conversationsSkipped=%d messagesSeen=%d messagesStored=%d messagesSkipped=%d",
		data.GetSyncType(), data.GetChunkOrder(), data.GetProgress(), conversationsSeen, conversationsStored, conversationsSkipped, messagesSeen, messagesStored, messagesSkipped)
	if messagesStored > 0 || conversationsStored > 0 {
		publishRealtime(RealtimeEvent{Type: "resync"})
	} else if conversationsStored > 0 || pushnamesStored > 0 || inlineContactsStored > 0 || jidMappingsStored > 0 {
		publishRealtime(RealtimeEvent{Type: "chat"})
	}
}
