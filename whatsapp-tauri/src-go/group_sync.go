package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"go.mau.fi/whatsmeow/types"
	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Release both the SQLite transaction and background admission between batches.
const rosterBatchSize = 32

type rosterStats struct {
	batches, unchanged, failed int
	wait, maxWait              time.Duration
}

func logSlowSyncWait(operation string, wait time.Duration) {
	if wait >= 100*time.Millisecond {
		syncLog.Printf("[sync] slow_lock operation=%s wait=%s", operation, wait.Round(time.Millisecond))
	}
}

type rosterMember struct {
	jid       types.JID
	lid, name string
	rank      int
}

func (wa *WAManager) persistRoster(chat string, participants []types.GroupParticipant, revision *int64, stats *rosterStats) (int, error) {
	processed := 0
	for len(participants) > 0 {
		n := min(len(participants), rosterBatchSize)
		batch := make([]rosterMember, 0, n)
		for _, p := range participants[:n] {
			jid := groupParticipantJID(p)
			if jid.IsEmpty() {
				continue
			}
			member := rosterMember{jid: jid, name: p.DisplayName, rank: groupParticipantRank(p)}
			// Some snapshots supply the LID only in JID.
			lid := p.LID
			if lid.User == "" || lid.Server != types.HiddenUserServer {
				lid = p.JID
			}
			if lid.User != "" && lid.Server == types.HiddenUserServer {
				if _, phone, valid := normalizedParticipantMapping(lid.ToNonAD().String(), p.PhoneNumber.String()); valid && phone == jid.String() {
					member.lid = lid.ToNonAD().String()
				}
			}
			batch = append(batch, member)
		}
		participants = participants[n:]
		if len(batch) == 0 {
			continue
		}
		n, err := wa.commitRoster(chat, batch, revision, stats)
		processed += n
		if err != nil {
			return processed, err
		}
	}
	return processed, nil
}

// Retry only constraint failures in smaller transactions. This preserves
// valid neighbours of a malformed row without retrying disk or lock errors.
func (wa *WAManager) commitRoster(chat string, batch []rosterMember, revision *int64, stats *rosterStats) (int, error) {
	started := time.Now()
	wa.historyWrites.lockHistory()
	unchanged, err := wa.store.writeRosterBatch(chat, batch, revision, started, stats)
	wa.historyWrites.unlock()
	if err != nil {
		var dbErr *sqlite.Error
		if !errors.As(err, &dbErr) || dbErr.Code()&0xff != sqlite3.SQLITE_CONSTRAINT {
			return 0, err
		}
		if len(batch) == 1 {
			stats.failed++
			log.Printf("[wa] skipping group participant after constraint failure (code=%d)", dbErr.Code())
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
	stats.batches++
	stats.unchanged += unchanged
	if revision == nil {
		for _, member := range batch {
			go wa.fetchMissingAvatar(context.Background(), member.jid)
		}
	}
	return len(batch), nil
}

func (s *UserDataStore) writeRosterBatch(chat string, batch []rosterMember, revision *int64, started time.Time, stats *rosterStats) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wait := time.Since(started)
	stats.wait += wait
	stats.maxWait = max(stats.maxWait, wait)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Only bypass reconciliation for an exact match. A pending alias or departure
	// must still use the same revision checks as an individual snapshot write.
	same, err := tx.Prepare(`SELECT 1 FROM chat_participants p
		JOIN contacts c ON c.jid=p.user_jid
		LEFT JOIN jid_mappings m ON m.phone_jid=p.user_jid
		WHERE p.chat_jid=?1 AND p.user_jid=?2 AND p.rank=?3
		  AND (?4='' OR c.push_name=?4)
		  AND (?5='' OR m.lid_jid=?5)
		  AND NOT EXISTS (SELECT 1 FROM jid_mappings WHERE lid_jid=?2)
		  AND NOT EXISTS (SELECT 1 FROM participant_departures WHERE user_jid=?2 AND chat_jid=?1)
		  AND NOT EXISTS (SELECT 1 FROM participant_departures WHERE user_jid=m.lid_jid)
		  AND NOT EXISTS (SELECT 1 FROM chat_participants WHERE user_jid=m.lid_jid)`)
	if err != nil {
		return 0, err
	}
	defer same.Close()
	unchanged := 0
	for _, member := range batch {
		user := member.jid.String()
		var match int
		err := same.QueryRow(chat, user, member.rank, member.name, member.lid).Scan(&match)
		if err == nil {
			unchanged++
			continue
		}
		if err != sql.ErrNoRows {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO contacts(jid,push_name) VALUES(?,?)
		ON CONFLICT(jid) DO UPDATE SET push_name=excluded.push_name
		WHERE excluded.push_name<>'' AND contacts.push_name IS NOT excluded.push_name`, user, member.name); err != nil {
			return 0, err
		}
		if member.lid != "" {
			if err := upsertJIDMappingTx(tx, member.lid, user, time.Now()); err != nil {
				return 0, err
			}
		}
		if err := writeParticipantTx(tx, chat, user, member.rank, participantWrite{source: participantSnapshot, snapshotRevision: revision}); err != nil {
			return 0, err
		}
	}
	return unchanged, tx.Commit()
}
