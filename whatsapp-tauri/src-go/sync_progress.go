package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"time"
)

var syncLog = log.Default()

// Keep aggregate timings available even when the launcher discards stderr.
func openSyncLog() {
	file, err := os.OpenFile("sync-progress.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		log.Printf("[wa] cannot open sync progress log: %v", err)
		return
	}
	syncLog = log.New(io.MultiWriter(file, log.Writer()), "", log.LstdFlags)
}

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
	m.start, m.last = now, now
	m.label, m.queue, m.progress = label, queue, progress
	m.seen, m.stored, m.previous = 0, 0, 0
	m.parse, m.persist = 0, 0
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
		if m.timer != timer {
			return
		}
		m.report("running", time.Now())
		m.schedule()
	})
	m.timer = timer
}

func (m *syncMeter) add(seen, stored int, parse, persist time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer == nil {
		return
	}
	m.seen += seen
	m.stored += stored
	m.parse += parse
	m.persist += persist
}

func (m *syncMeter) end(state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer == nil {
		return
	}
	m.timer.Stop()
	m.timer = nil
	m.report(state, time.Now())
}

func (m *syncMeter) report(state string, now time.Time) {
	elapsed := now.Sub(m.start)
	interval := now.Sub(m.last)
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
	syncLog.Printf("[sync] %s %s elapsed=%s processed=%d stored=%d skipped=%d msg_per_sec=%.2f avg_msg_per_sec=%.2f%s", m.label, state, elapsed.Round(time.Millisecond), m.seen, m.stored, m.seen-m.stored, rate, float64(m.seen)/max(elapsed.Seconds(), 1e-9), extra)
	m.previous, m.last = m.seen, now
}
