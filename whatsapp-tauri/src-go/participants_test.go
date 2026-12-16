package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestHistoryParticipantsAreGroupScopedAndConservative(t *testing.T) {
	newTestStore(t)
	manager := &WAManager{store: store}
	for _, g := range []string{"one@g.us", "two@g.us"} {
		must(t, store.UpsertChat(Chat{ID: g, IsGroup: true}))
	}
	must(t, store.writeParticipant("one@g.us", "existing@s.whatsapp.net", 2, participantWrite{source: participantLive}))
	conv := &waHistorySync.Conversation{ID: proto.String("one@g.us"), Participant: []*waHistorySync.GroupParticipant{
		{UserJID: proto.String("existing@s.whatsapp.net")},
		{UserJID: proto.String("admin@s.whatsapp.net"), Rank: waHistorySync.GroupParticipant_ADMIN.Enum()},
		{UserJID: proto.String("unknown@lid")}, {UserJID: proto.String("bad@g.us")}, nil,
	}}
	manager.persistHistoryParticipants(conv)
	manager.persistHistoryParticipants(conv)
	manager.persistHistoryParticipants(&waHistorySync.Conversation{ID: conv.ID})
	manager.persistHistoryParticipants(nil)
	got := participantRanks(t, "one@g.us")
	_, ok := got["unknown@lid"]
	failf(t, !ok || len(got) != 3 || got["existing@s.whatsapp.net"] != 2 || got["admin@s.whatsapp.net"] != 1, "unexpected history participants: %#v", got)
	failIf(t, len(participantRanks(t, "two@g.us")) != 0, "wrong group modified")
	must(t, store.UpsertChat(Chat{ID: "direct@s.whatsapp.net"}))
	conv.ID = proto.String("direct@s.whatsapp.net")
	manager.persistHistoryParticipants(conv)
	failIf(t, len(participantRanks(t, conv.GetID())) != 0, "direct participants modified")
}

func TestLiveParticipantsAndChatInvalidation(t *testing.T) {
	newTestStore(t)
	manager, group, member := &WAManager{store: store}, parseTestJID(t, "one@g.us"), parseTestJID(t, "member@s.whatsapp.net")
	must(t, store.UpsertChat(Chat{ID: "two@g.us", IsGroup: true}))
	must(t, store.writeParticipant("two@g.us", member.String(), 2, participantWrite{source: participantLive}))
	updates, unsubscribe := realtimeHub.Subscribe()
	defer unsubscribe()
	for _, step := range []struct {
		name   string
		event  events.GroupInfo
		want   int
		absent bool
	}{
		{"join", events.GroupInfo{Join: []types.JID{member}}, 0, false},
		{"promote", events.GroupInfo{Promote: []types.JID{member}}, 1, false},
		{"demote", events.GroupInfo{Demote: []types.JID{member}}, 0, false},
		{"leave", events.GroupInfo{Leave: []types.JID{member}}, 0, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			step.event.JID = group
			manager.handleGroupInfoEvent(&step.event)
			got := participantRanks(t, group.String())
			val, ok := got[member.String()]
			failf(t, ok == step.absent || val != step.want, "participants: %#v", got)
			select {
			case u := <-updates:
				failf(t, u.Type != "chat" || u.ChatID != group.String(), "unexpected invalidation: %#v", u)
			case <-time.After(time.Second):
				t.Fatal("missing chat invalidation")
			}
		})
	}
	failIf(t, participantRanks(t, "two@g.us")[member.String()] != 2, "other group modified")
}

func TestParticipantMappingsMergeAliasesAndAcceptAllSources(t *testing.T) {
	newTestStore(t)
	manager, group := &WAManager{store: store}, "one@g.us"
	must(t, store.UpsertChat(Chat{ID: group, IsGroup: true}))
	must(t, store.writeParticipant(group, "111@lid", 2, participantWrite{source: participantLive}))
	must(t, store.writeParticipant(group, "123@s.whatsapp.net", 0, participantWrite{source: participantLive}))
	must(t, store.UpsertJIDMapping("111@lid", "123@s.whatsapp.net"))
	got := participantRanks(t, group)
	failf(t, len(got) != 1 || got["123@s.whatsapp.net"] != 2, "aliases not merged: %#v", got)
	manager.persistHistoryParticipants(&waHistorySync.Conversation{ID: proto.String(group), Participant: []*waHistorySync.GroupParticipant{{UserJID: proto.String("111@lid")}}})
	got = participantRanks(t, group)
	failf(t, len(got) != 1 || got["123@s.whatsapp.net"] != 2, "history downgraded rank: %#v", got)
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: parseTestJID(t, group), Demote: []types.JID{parseTestJID(t, "111@lid")}})
	got = participantRanks(t, group)
	failf(t, len(got) != 1 || got["123@s.whatsapp.net"] != 0, "mapped demotion failed: %#v", got)
	must(t, store.writeParticipant(group, "123:4@c.us", 1, participantWrite{source: participantLive}))
	got = participantRanks(t, group)
	failf(t, len(got) != 1 || got["123@s.whatsapp.net"] != 1, "legacy/device normalization failed: %#v", got)
	must(t, store.writeParticipant(group, "111@lid", 0, participantWrite{remove: true}))
	failIf(t, len(participantRanks(t, group)) != 0, "mapped deletion failed")
	snapshot := types.GroupInfo{JID: parseTestJID(t, group), Participants: []types.GroupParticipant{{JID: parseTestJID(t, "222@lid"), PhoneNumber: parseTestJID(t, "456@s.whatsapp.net"), IsAdmin: true}}}
	mustVal(manager.persistGroupSnapshot(snapshot, nil, &rosterStats{}))(t)
	mustVal(manager.persistGroupSnapshot(snapshot, nil, &rosterStats{}))(t)
	got = participantRanks(t, group)
	failf(t, len(got) != 1 || got["456@s.whatsapp.net"] != 1, "snapshot not idempotent: %#v", got)
}

func TestChatAPIParticipantsIncludeRanksAndOptionalContactEnrichment(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "one@g.us", IsGroup: true}))
	must(t, store.UpsertChat(Chat{ID: "direct@s.whatsapp.net"}))
	must(t, store.UpsertJIDMapping("111@lid", "123@s.whatsapp.net"))
	must(t, store.UpsertContact(User{ID: "111@lid", Name: "Alice", PushName: "Ali"}))
	for _, jid := range []string{"111@lid", "unmapped@lid", "456@s.whatsapp.net"} {
		must(t, store.writeParticipant("one@g.us", jid, 0, participantWrite{source: participantLive}))
	}
	rec := doReq(handleChats, http.MethodGet, "/api/chats", "")
	var chats []Chat
	failf(t, rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &chats) != nil, "HTTP %d: %s", rec.Code, rec.Body)
	for _, c := range chats {
		if !c.IsGroup {
			for _, p := range c.Participants {
				failIf(t, p.Rank != nil, "rank leaked to direct chat")
			}
			continue
		}
		failf(t, len(c.Participants) != 3, "missing participants: %#v", c.Participants)
		for _, p := range c.Participants {
			failf(t, p.Rank == nil || *p.Rank != 0 || p.Name == "" || (p.ID == "123@s.whatsapp.net" && (p.Name != "Alice" || p.LIDJID != "111@lid")), "bad participant: %#v", p)
		}
	}
}

func TestDepartureBlocksHistoryAndRoleChangesUntilRejoin(t *testing.T) {
	newTestStore(t)
	manager, group, member := &WAManager{store: store}, parseTestJID(t, "one@g.us"), parseTestJID(t, "member@s.whatsapp.net")
	conv := &waHistorySync.Conversation{ID: proto.String(group.String()), Participant: []*waHistorySync.GroupParticipant{{UserJID: proto.String(member.String())}}}
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Join: []types.JID{member}})
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Leave: []types.JID{member}})
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Leave: []types.JID{member}})
	manager.persistHistoryParticipants(conv)
	manager.persistHistoryParticipants(conv)
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Promote: []types.JID{member}})
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Demote: []types.JID{member}})
	failIf(t, len(participantRanks(t, group.String())) != 0 || queryVal[int](t, store.db, `SELECT COUNT(*) FROM participant_departures WHERE chat_jid = ?`, group.String()) != 1, "departure guard failed")
	must(t, store.UpsertChat(Chat{ID: "two@g.us", IsGroup: true}))
	other := proto.Clone(conv).(*waHistorySync.Conversation)
	other.ID = proto.String("two@g.us")
	manager.persistHistoryParticipants(other)
	failIf(t, len(participantRanks(t, "two@g.us")) != 1, "departure leaked to another group")
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Join: []types.JID{member}})
	manager.persistHistoryParticipants(conv)
	failIf(t, len(participantRanks(t, group.String())) != 1 || queryVal[int](t, store.db, `SELECT COUNT(*) FROM participant_departures WHERE chat_jid = ?`, group.String()) != 0, "rejoin failed")
}

func TestSnapshotFreshnessGuardsDepartures(t *testing.T) {
	newTestStore(t)
	manager, group, member := &WAManager{store: store}, parseTestJID(t, "one@g.us"), parseTestJID(t, "member@s.whatsapp.net")
	must(t, store.UpsertChat(Chat{ID: group.String(), IsGroup: true}))
	beforeLeave := mustVal(store.participantRevision())(t)
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Leave: []types.JID{member}})
	snapshot := types.GroupInfo{JID: group, Participants: []types.GroupParticipant{{JID: member, IsAdmin: true}}}
	mustVal(manager.persistGroupSnapshot(snapshot, &beforeLeave, &rosterStats{}))(t)
	mustVal(manager.persistGroupSnapshot(snapshot, nil, &rosterStats{}))(t)
	failIf(t, len(participantRanks(t, group.String())) != 0, "stale/unknown snapshot restored departed member")
	afterLeave := mustVal(store.participantRevision())(t)
	mustVal(manager.persistGroupSnapshot(snapshot, &afterLeave, &rosterStats{}))(t)
	got := participantRanks(t, group.String())
	failf(t, len(got) != 1 || got[member.String()] != 1, "fresh snapshot failed: %#v", got)
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Leave: []types.JID{member}})
	mustVal(manager.persistGroupSnapshot(snapshot, &afterLeave, &rosterStats{}))(t)
	failIf(t, len(participantRanks(t, group.String())) != 0, "snapshot crossed a second departure")
}

func TestDepartureMappingsPreventAliasResurrection(t *testing.T) {
	for _, leaveAsLID := range []bool{true, false} {
		t.Run(map[bool]string{true: "leave_as_lid", false: "leave_as_phone"}[leaveAsLID], func(t *testing.T) {
			newTestStore(t)
			manager, group, lid, phone := &WAManager{store: store}, parseTestJID(t, "one@g.us"), parseTestJID(t, "111@lid"), parseTestJID(t, "123@s.whatsapp.net")
			departed, historical := phone, lid
			if leaveAsLID {
				departed, historical = lid, phone
			}
			manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Leave: []types.JID{departed}})
			conv := &waHistorySync.Conversation{ID: proto.String(group.String()), Participant: []*waHistorySync.GroupParticipant{{UserJID: proto.String(historical.String())}}}
			manager.persistHistoryParticipants(conv)
			failIf(t, len(participantRanks(t, group.String())) != 1, "valid unmapped fallback lost")
			must(t, store.UpsertJIDMapping(lid.String(), phone.String()))
			manager.persistHistoryParticipants(conv)
			failIf(t, len(participantRanks(t, group.String())) != 0 || queryVal[string](t, store.db, `SELECT user_jid FROM participant_departures WHERE chat_jid = ?`, group.String()) != phone.String(), "mapped alias resurrected or wrong departure alias")
			manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Join: []types.JID{lid}})
			failIf(t, len(participantRanks(t, group.String())) != 1, "mapped rejoin failed")
		})
	}
}

func TestDeparturePersistsAcrossStoreRestart(t *testing.T) {
	oldStore := store
	t.Cleanup(func() { store = oldStore })
	dbPath := filepath.Join(t.TempDir(), "participants.db")
	store = openTestStore(t, dbPath)
	group, member := parseTestJID(t, "one@g.us"), parseTestJID(t, "member@lid")
	(&WAManager{store: store}).handleGroupInfoEvent(&events.GroupInfo{JID: group, Leave: []types.JID{member}})
	must(t, store.db.Close())
	store = openTestStore(t, dbPath)
	manager := &WAManager{store: store}
	manager.persistHistoryParticipants(&waHistorySync.Conversation{ID: proto.String(group.String()), Participant: []*waHistorySync.GroupParticipant{{UserJID: proto.String(member.String())}}})
	failIf(t, len(participantRanks(t, group.String())) != 0 || mustVal(store.participantRevision())(t) == 0, "restart lost departure state")
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: group, Join: []types.JID{member}})
	failIf(t, len(participantRanks(t, group.String())) != 1, "rejoin after restart failed")
}

func TestDepartureAndMembershipMutationAreAtomic(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "one@g.us", IsGroup: true}))
	must(t, store.writeParticipant("one@g.us", "member@lid", 1, participantWrite{source: participantLive}))
	mustExec(t, store.db, `CREATE TRIGGER fail_member_delete BEFORE DELETE ON chat_participants BEGIN SELECT RAISE(ABORT, 'test failure'); END`)
	failIf(t, store.writeParticipant("one@g.us", "member@lid", 0, participantWrite{remove: true}) == nil, "expected deletion failure")
	failIf(t, len(participantRanks(t, "one@g.us")) != 1 || queryVal[int](t, store.db, `SELECT COUNT(*) FROM participant_departures`) != 0, "failed leave mutated state")
	mustExec(t, store.db, `DROP TRIGGER fail_member_delete`)
	must(t, store.writeParticipant("one@g.us", "member@lid", 0, participantWrite{remove: true}))
	mustExec(t, store.db, `CREATE TRIGGER fail_member_insert BEFORE INSERT ON chat_participants BEGIN SELECT RAISE(ABORT, 'test failure'); END`)
	failIf(t, store.writeParticipant("one@g.us", "member@lid", 0, participantWrite{source: participantLive}) == nil || queryVal[int](t, store.db, `SELECT COUNT(*) FROM participant_departures`) != 1, "failed rejoin cleared departure marker")
}

func TestMigrationReconcilesExistingParticipantAliases(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "one@g.us", IsGroup: true}))
	must(t, store.UpsertChat(Chat{ID: "111@lid"}))
	for _, jid := range []string{"111@lid", "123@s.whatsapp.net"} {
		must(t, store.UpsertContact(User{ID: jid}))
	}
	mustExec(t, store.db, `INSERT INTO chat_participants (chat_jid, user_jid, rank) VALUES ('one@g.us', '111@lid', 2), ('one@g.us', '123@s.whatsapp.net', 0)`)
	mustExec(t, store.db, `INSERT INTO jid_mappings (lid_jid, phone_jid) VALUES ('111@lid', '123@s.whatsapp.net')`)
	must(t, store.migrate())
	must(t, store.migrate())
	got := participantRanks(t, "one@g.us")
	failf(t, len(got) != 1 || got["123@s.whatsapp.net"] != 2 || queryVal[int](t, store.db, `SELECT COUNT(*) FROM chats WHERE jid = '111@lid'`) != 1, "migration failed: %#v", got)
}

func TestContactAndParticipantResponsesIncludePhoneAliasesAndSavedName(t *testing.T) {
	newTestStore(t)
	const lid, phone = "111@lid", "919876543210@s.whatsapp.net"
	must(t, store.UpsertContact(User{ID: lid, PushName: "~Yashaswi"}))
	must(t, store.UpsertContact(User{ID: phone, Name: "Yashaswi Priya IIITH+0"}))
	must(t, store.UpsertJIDMapping(lid, phone))
	var mapped *User
	for _, c := range mustVal(store.GetContacts())(t) {
		if c.ID == lid {
			mapped = &c
			break
		}
	}
	failf(t, mapped == nil || mapped.PhoneJID != phone || mapped.PhoneNumber != "919876543210", "mapped contact = %+v", mapped)
	must(t, store.UpsertChat(Chat{ID: "group@g.us", IsGroup: true}))
	mustExec(t, store.db, `INSERT INTO chat_participants (chat_jid, user_jid, rank) VALUES (?, ?, 0)`, "group@g.us", lid)
	chats := getChats(t)
	failf(t, len(chats) != 1 || len(chats[0].Participants) != 1, "chats=%+v", chats)
	p := chats[0].Participants[0]
	failf(t, p.Name != "Yashaswi Priya IIITH+0" || p.PushName != "~Yashaswi" || !p.IsSaved, "participant=%+v", p)
}

func TestParticipantMappingLookupFailureKeepsValidFallback(t *testing.T) {
	newTestStore(t)
	must(t, store.UpsertChat(Chat{ID: "one@g.us", IsGroup: true}))
	mustExec(t, store.db, `DROP TABLE jid_mappings`)
	must(t, store.writeParticipant("one@g.us", "111:3@lid", 0, participantWrite{source: participantLive}))
	_, ok := participantRanks(t, "one@g.us")["111@lid"]
	failIf(t, !ok, "fallback was not retained")
}

func TestScopedChatSummariesAndDetail(t *testing.T) {
	newTestStore(t)
	for _, id := range []string{"first@g.us", "second@g.us", "third@g.us"} {
		must(t, store.UpsertChat(Chat{ID: id, IsGroup: true}))
		must(t, store.writeParticipant(id, "111@lid", 1, participantWrite{source: participantLive}))
	}
	for _, tc := range []struct {
		query          string
		count, members int
	}{{"summary=1", 3, 0}, {"summary=1&id=first@g.us&id=second@g.us", 2, 0}, {"id=first@g.us", 1, 1}, {"summary=1&id=missing", 0, 0}} {
		rec := doReq(handleChats, http.MethodGet, "/api/chats?"+tc.query, "")
		var chats []Chat
		failf(t, rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &chats) != nil || len(chats) != tc.count, "%s: %s", tc.query, rec.Body)
		for _, c := range chats {
			failf(t, len(c.Participants) != tc.members || (tc.count < 3 && c.ID == "third@g.us") || (tc.count == 1 && c.ID != "first@g.us"), "%s: unexpected chat %s", tc.query, c.ID)
		}
	}
}

func TestChatListDoesNotWaitForStoreWriter(t *testing.T) {
	newTestStore(t)
	store.mu.Lock()
	defer store.mu.Unlock()
	done := make(chan error, 1)
	go func(s *UserDataStore) { _, err := s.queryChats(t.Context(), nil, true); done <- err }(store)
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(time.Second):
		t.Fatal("chat list waited for store mutex")
	}
}

func chatsByID(t *testing.T) map[string]Chat {
	byID := map[string]Chat{}
	for _, c := range getChats(t) {
		byID[c.ID] = c
	}
	return byID
}

func TestGroupMetadataPatchesPreserveOmittedFieldsAndExposeNestedAPI(t *testing.T) {
	newTestStore(t)
	const groupJID, parentJID, ownerJID, createdAt = "123@g.us", "456@g.us", "owner@s.whatsapp.net", "2026-07-20T12:30:00Z"
	must(t, store.UpsertChat(Chat{ID: groupJID, IsGroup: true, IsArchived: true, IsArchivedSet: true, IsStarred: true, IsStarredSet: true, IsCommunity: true, IsCommunitySet: true}))
	must(t, store.UpsertGroupMetadata(groupJID, GroupMetadataPatch{
		Description: new("Original description"), OwnerJID: new(ownerJID), CreatedAt: new(createdAt),
		IsLocked: new(true), IsAnnouncement: new(true), IsEphemeral: new(true), DisappearingTimer: new(86400),
		IsJoinApprovalRequired: new(true), ParentGroupJID: new(parentJID), LinkedParentJID: new(parentJID),
		IsDefaultSubgroup: new(true), IsSuspended: new(true), IsDeleted: new(false),
	}))
	must(t, store.UpsertChat(Chat{ID: groupJID}))
	must(t, store.UpsertGroupMetadata(groupJID, GroupMetadataPatch{Description: new("Updated description"), IsAnnouncement: new(false), IsEphemeral: new(false), DisappearingTimer: new(0)}))
	must(t, store.UpsertChat(Chat{ID: "direct@s.whatsapp.net"}))
	byID := chatsByID(t)
	group, direct := byID[groupJID], byID["direct@s.whatsapp.net"]
	gm := group.GroupMetadata
	failf(t, gm == nil || gm.Description == nil || *gm.Description != "Updated description" || gm.OwnerJID == nil || *gm.OwnerJID != ownerJID || gm.CreatedAt == nil || *gm.CreatedAt != createdAt || !gm.IsLocked || gm.IsAnnouncement || gm.IsEphemeral || gm.DisappearingTimer == nil || *gm.DisappearingTimer != 0 || !gm.IsJoinApprovalRequired || gm.ParentGroupJID == nil || *gm.ParentGroupJID != parentJID || gm.LinkedParentJID == nil || *gm.LinkedParentJID != parentJID || !gm.IsDefaultSubgroup || !gm.IsSuspended || gm.IsDeleted || group.IsAnnouncement || !group.IsSuspended || !group.IsGroup || !group.IsCommunity || !group.IsArchived || !group.IsStarred || direct.GroupMetadata != nil, "metadata mismatch: group=%#v direct=%#v", group, direct)
	var raw map[string]any
	must(t, json.Unmarshal(mustVal(json.Marshal(group))(t), &raw))
	_, ok := raw["groupMetadata"]
	failIf(t, !ok, "nested groupMetadata missing from JSON")
}

func TestPersistJoinedGroupMetadata(t *testing.T) {
	newTestStore(t)
	groupJID, ownerJID, parentJID := parseTestJID(t, "123@g.us"), parseTestJID(t, "owner@s.whatsapp.net"), parseTestJID(t, "456@g.us")
	created := time.Date(2026, 7, 20, 12, 30, 0, 0, time.UTC)
	mustVal((&WAManager{store: store}).persistGroupSnapshot(types.GroupInfo{
		JID: groupJID, OwnerJID: ownerJID, GroupName: types.GroupName{Name: "Design team"}, GroupTopic: types.GroupTopic{Topic: "Project discussion"},
		GroupLocked: types.GroupLocked{IsLocked: true}, GroupAnnounce: types.GroupAnnounce{IsAnnounce: true},
		GroupEphemeral:              types.GroupEphemeral{IsEphemeral: true, DisappearingTimer: 604800},
		GroupMembershipApprovalMode: types.GroupMembershipApprovalMode{IsJoinApprovalRequired: true},
		GroupParent:                 types.GroupParent{IsParent: true}, GroupLinkedParent: types.GroupLinkedParent{LinkedParentJID: parentJID},
		GroupIsDefaultSub: types.GroupIsDefaultSub{IsDefaultSubGroup: true}, GroupCreated: created, Suspended: true,
	}, nil, &rosterStats{}))(t)
	chats := getChats(t)
	failf(t, len(chats) != 1, "got %d chats", len(chats))
	c, gm := chats[0], chats[0].GroupMetadata
	failf(t, c.Name == nil || *c.Name != "Design team" || !c.IsCommunity || !c.IsAnnouncement || !c.IsSuspended || gm == nil || *gm.Description != "Project discussion" || *gm.OwnerJID != ownerJID.String() || *gm.CreatedAt != created.Format(time.RFC3339Nano) || !gm.IsLocked || !gm.IsAnnouncement || !gm.IsEphemeral || *gm.DisappearingTimer != 604800 || !gm.IsJoinApprovalRequired || *gm.LinkedParentJID != parentJID.String() || !gm.IsDefaultSubgroup || !gm.IsSuspended, "joined-group metadata=%#v gm=%#v", c, gm)
}

func TestHistoryConversationMetadataPatchOnlyIncludesPresentFields(t *testing.T) {
	created := uint64(1784550600)
	patch := groupMetadataUpdateFromHistoryConversation(&waHistorySync.Conversation{
		Description: proto.String("History description"), CreatedBy: proto.String("creator@s.whatsapp.net"), CreatedAt: &created,
		Locked: proto.Bool(false), EphemeralExpiration: proto.Uint32(3600), Suspended: proto.Bool(true),
		Terminated: proto.Bool(false), ParentGroupID: proto.String("parent@g.us"), IsDefaultSubgroup: proto.Bool(true),
	})
	failf(t, *patch.Description != "History description" || *patch.OwnerJID != "creator@s.whatsapp.net" || patch.CreatedAt == nil || *patch.IsLocked || *patch.DisappearingTimer != 3600 || !*patch.IsEphemeral || !*patch.IsSuspended || *patch.IsDeleted || *patch.ParentGroupJID != "parent@g.us" || !*patch.IsDefaultSubgroup || patch.IsAnnouncement != nil || patch.IsJoinApprovalRequired != nil || patch.LinkedParentJID != nil, "patch=%#v", patch)
	sets, _ := groupMetadataUpdates(groupMetadataUpdateFromHistoryConversation(&waHistorySync.Conversation{}))
	failf(t, len(sets) > 0, "empty conversation produced updates: %v", sets)
}

func TestHistoryCreatedByOnlyFillsMissingOwner(t *testing.T) {
	newTestStore(t)
	const actualOwner, historyCreator = "current-owner@s.whatsapp.net", "original-creator@s.whatsapp.net"
	must(t, store.UpsertGroupMetadata("123@g.us", GroupMetadataPatch{OwnerJID: new(actualOwner)}))
	patch := groupMetadataUpdateFromHistoryConversation(&waHistorySync.Conversation{CreatedBy: proto.String(historyCreator)})
	failIf(t, !patch.OwnerJIDFallback, "CreatedBy not fallback")
	must(t, store.UpsertGroupMetadata("123@g.us", patch))
	must(t, store.UpsertGroupMetadata("456@g.us", patch))
	byID := chatsByID(t)
	failf(t, *byID["123@g.us"].GroupMetadata.OwnerJID != actualOwner || *byID["456@g.us"].GroupMetadata.OwnerJID != historyCreator, "owners=%+v", byID)
}

func TestLiveGroupMetadataEventsMergeAndUpdateCommunityLinks(t *testing.T) {
	newTestStore(t)
	groupJID, childJID, manager := parseTestJID(t, "123@g.us"), parseTestJID(t, "789@g.us"), &WAManager{store: store}
	mustVal(manager.persistGroupSnapshot(types.GroupInfo{JID: groupJID, GroupName: types.GroupName{Name: "Community"}, GroupParent: types.GroupParent{IsParent: true}, GroupLocked: types.GroupLocked{IsLocked: true}}, nil, &rosterStats{}))(t)
	manager.handleGroupInfoEvent(&events.GroupInfo{
		JID: groupJID, Topic: &types.GroupTopic{Topic: "New description"}, Locked: &types.GroupLocked{IsLocked: false}, Suspended: true,
		Link: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeSub, Group: types.GroupLinkTarget{JID: childJID}},
	})
	byID := chatsByID(t)
	cm, ch := byID[groupJID.String()].GroupMetadata, byID[childJID.String()].GroupMetadata
	failf(t, cm == nil || *cm.Description != "New description" || cm.IsLocked || !cm.IsSuspended, "community=%#v", cm)
	failf(t, ch == nil || *ch.LinkedParentJID != groupJID.String() || *ch.ParentGroupJID != groupJID.String(), "child=%#v", ch)
	manager.handleGroupInfoEvent(&events.GroupInfo{JID: groupJID, Unlink: &types.GroupLinkChange{Type: types.GroupLinkChangeTypeSub, UnlinkReason: types.GroupUnlinkReasonDefault, Group: types.GroupLinkTarget{JID: childJID}}})
	child, ok := chatsByID(t)[childJID.String()]
	failf(t, !ok || *child.GroupMetadata.ParentGroupJID != "" || *child.GroupMetadata.LinkedParentJID != "", "unlink child: %v %#v", ok, child.GroupMetadata)
}
