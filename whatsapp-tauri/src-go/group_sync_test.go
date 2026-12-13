package main

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func snapshotMembers(n int) []types.GroupParticipant {
	members := make([]types.GroupParticipant, n)
	for i := range members {
		id := fmt.Sprint(10000 + i)
		members[i] = types.GroupParticipant{JID: types.NewJID(id, types.HiddenUserServer), PhoneNumber: types.NewJID(id, types.DefaultUserServer), DisplayName: "Member", IsAdmin: i%10 == 0}
	}
	return members
}

func BenchmarkReconnectRoster(b *testing.B) {
	s := benchmarkStoreWithDSN(b, "file:"+filepath.Join(b.TempDir(), "roster.db")+"?_pragma=journal_mode(WAL)")
	wa := &WAManager{store: s}
	group := types.GroupInfo{JID: types.NewJID("123", types.GroupServer), Participants: snapshotMembers(200)}
	var revision int64
	run := func() {
		n, err := wa.persistGroupInfoAtRevision(group, &revision)
		if err != nil || n != len(group.Participants) {
			b.Fatalf("processed %d: %v", n, err)
		}
	}
	run()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		run()
	}
}

func TestReconnectRosterOnlyWritesChanges(t *testing.T) {
	newTestStore(t)
	manager := &WAManager{store: store}
	group := "123@g.us"
	if err := store.UpsertChat(Chat{ID: group, IsGroup: true}); err != nil {
		t.Fatal(err)
	}
	members := snapshotMembers(rosterBatchSize + 1)
	var revision int64
	run := func(want int) {
		t.Helper()
		var stats rosterStats
		n, err := manager.persistRoster(group, members, &revision, &stats)
		if err != nil || n != len(members) || stats.batches != 2 || stats.unchanged != want {
			t.Fatalf("processed=%d stats=%+v err=%v", n, stats, err)
		}
	}
	run(0)
	changes := func() int {
		var n int
		if err := store.db.QueryRow("SELECT total_changes()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := changes()
	run(len(members))
	if changes() != before {
		t.Fatal("unchanged snapshot wrote rows")
	}
	members[0].IsAdmin = false
	members[1].DisplayName = "Updated"
	run(len(members) - 2)
	if n := changes() - before; n != 2 {
		t.Fatalf("expected two row changes, got %d", n)
	}
	run(len(members))
	var name string
	if err := store.db.QueryRow("SELECT push_name FROM contacts WHERE jid=?", members[1].PhoneNumber.String()).Scan(&name); err != nil || name != "Updated" {
		t.Fatalf("push name %q, err=%v", name, err)
	}
	if rank := participantRanks(t, group)[members[0].PhoneNumber.String()]; rank != 0 {
		t.Fatalf("demotion failed: %d", rank)
	}
}

func TestIncomingMessagePrecedesWaitingRoster(t *testing.T) {
	newTestStore(t)
	manager := &WAManager{store: store}
	group := "123@g.us"
	if err := store.UpsertChat(Chat{ID: group, IsGroup: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`CREATE TRIGGER check_priority BEFORE INSERT ON chat_participants
 WHEN NOT EXISTS (SELECT 1 FROM messages WHERE id='first')
 BEGIN SELECT RAISE(ABORT,'roster passed waiting message'); END`); err != nil {
		t.Fatal(err)
	}
	gate := &manager.historyWrites
	gate.lockHistory()
	rosterDone := make(chan error, 1)
	go func() {
		var revision int64
		_, err := manager.persistRoster(group, snapshotMembers(1), &revision, &rosterStats{})
		rosterDone <- err
	}()
	chat := parseTestJID(t, "234@s.whatsapp.net")
	evt := &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: chat, Sender: chat}, ID: "first", Timestamp: time.Now()}, Message: &waE2E.Message{Conversation: proto.String("test")}}
	messageDone := make(chan bool, 1)
	go func() { messageDone <- manager.handleCurrentMessage(context.Background(), evt, false, time.Time{}) }()
	deadline := time.Now().Add(time.Second)
	for {
		gate.mu.Lock()
		waiting := gate.currentWaiting
		gate.mu.Unlock()
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			gate.unlock()
			t.Fatal("message did not enter queue")
		}
		time.Sleep(time.Millisecond)
	}
	gate.unlock()
	if !<-messageDone {
		t.Fatal("incoming message was not inserted")
	}
	if err := <-rosterDone; err != nil {
		t.Fatal(err)
	}
	var before, after int
	if err := store.db.QueryRow("SELECT total_changes()").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if manager.handleCurrentMessage(context.Background(), evt, false, time.Time{}) {
		t.Fatal("duplicate inserted")
	}
	if err := store.db.QueryRow("SELECT total_changes()").Scan(&after); err != nil || after != before {
		t.Fatalf("duplicate changed database: %d -> %d, %v", before, after, err)
	}
}

func TestRosterConstraintFailureIsolated(t *testing.T) {
	newTestStore(t)
	manager := &WAManager{store: store}
	group := "123@g.us"
	if err := store.UpsertChat(Chat{ID: group, IsGroup: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`CREATE TRIGGER reject_member BEFORE INSERT ON chat_participants
 WHEN NEW.user_jid='10001@s.whatsapp.net'
 BEGIN SELECT RAISE(ABORT,'rejected member'); END`); err != nil {
		t.Fatal(err)
	}
	var revision int64
	var stats rosterStats
	n, err := manager.persistRoster(group, snapshotMembers(3), &revision, &stats)
	if err != nil || n != 2 || stats.failed != 1 || len(participantRanks(t, group)) != 2 {
		t.Fatalf("n=%d stats=%+v err=%v", n, stats, err)
	}
	var rows int
	if err := store.db.QueryRow("SELECT COUNT(*) FROM jid_mappings WHERE lid_jid='10001@lid'").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("failed member mapping leaked: %d %v", rows, err)
	}
}
