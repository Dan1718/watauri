package main

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSyncProgressRates(t *testing.T) {
	var output bytes.Buffer
	old := syncLog
	syncLog = log.New(&output, "", 0)
	defer func() { syncLog = old }()
	q := &historyQueue{pending: make([]queuedHistory, 2)}
	q.ready = sync.NewCond(&sync.Mutex{})
	var m syncMeter
	m.begin("history", q, 42)
	m.add(100, 90, time.Second, time.Second)
	m.mu.Lock()
	m.report("running", m.start.Add(5*time.Second))
	m.mu.Unlock()
	m.add(50, 40, 0, 0)
	m.mu.Lock()
	m.report("running", m.start.Add(10*time.Second))
	m.mu.Unlock()
	m.end("completed")
	for _, want := range []string{"processed=150 stored=130 skipped=20", "msg_per_sec=10.00 avg_msg_per_sec=15.00", "progress=42% queued=2 parse=1s persist=1s"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("missing %q in %s", want, output.String())
		}
	}
}
