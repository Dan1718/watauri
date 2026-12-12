package main

import (
	"context"
	"log"
	"sync"
	"time"
)

type outgoingWrite struct {
	message    Message
	ctx        context.Context
	queued     time.Time
	retryDelay time.Duration
}

type outgoingQueue struct {
	mu      sync.Mutex
	tracked map[string]*outgoingWrite
	ready   []*outgoingWrite
	running bool
}

func (wa *WAManager) trackOutgoing(ctx context.Context, message Message) *outgoingWrite {
	write := &outgoingWrite{message: message, ctx: context.WithoutCancel(ctx)}
	q := &wa.outgoing
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.tracked == nil {
		q.tracked = make(map[string]*outgoingWrite)
	}
	q.tracked[message.ID] = write
	return write
}

func (wa *WAManager) enqueueOutgoing(write *outgoingWrite) {
	q := &wa.outgoing
	q.mu.Lock()
	defer q.mu.Unlock()
	wa.enqueueOutgoingLocked(write)
}

func (wa *WAManager) enqueueOutgoingLocked(write *outgoingWrite) {
	q := &wa.outgoing
	wa.store.mu.reservePriorityWrite()
	write.queued = time.Now()
	q.ready = append(q.ready, write)
	if !q.running {
		q.running = true
		go wa.persistOutgoingQueue()
	}
}

// Capture receipts until the outgoing row and its latest status are committed.
func (q *outgoingQueue) captureReceipts(ids []string, status string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var stored []string
	for _, id := range ids {
		if write := q.tracked[id]; write != nil {
			if status == "read" || write.message.Status == "sent" {
				write.message.Status = status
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
			q.ready = nil
			q.running = false
			q.mu.Unlock()
			return
		}
		write := q.ready[0]
		q.ready[0] = nil
		q.ready = q.ready[1:]
		message := write.message
		queueWait := time.Since(write.queued)
		q.mu.Unlock()

		ctx, finish := traceStart(write.ctx, "whatsapp.send_persist", map[string]any{"queue_wait_ns": queueWait.Nanoseconds()})
		err := wa.store.persistOutgoing(ctx, message)
		finish(err)
		if err != nil {
			log.Printf("[wa] Failed to persist acknowledged message %s, retrying: %v", message.ID, err)
			// Let later sends make progress during the retry delay.
			write.retryDelay = min(30*time.Second, max(time.Second, 2*write.retryDelay))
			time.AfterFunc(write.retryDelay, func() { wa.enqueueOutgoing(write) })
			continue
		}

		q.mu.Lock()
		if message.Status != write.message.Status {
			wa.enqueueOutgoingLocked(write)
		} else {
			delete(q.tracked, message.ID)
		}
		q.mu.Unlock()
		publishRealtime(RealtimeEvent{Type: "message", ChatID: message.ChatJID, MessageIDs: []string{message.ID}, ClientSendID: message.ClientSendID})
	}
}
