package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/rivo/uniseg"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	changeConflict        = ` ON CONFLICT(chat,id) DO UPDATE SET kind=excluded.kind,at=excluded.at,data=excluded.data WHERE excluded.kind='delete' OR (kind='edit' AND (excluded.kind='revoke' OR excluded.at>at))`
	messagePinConflict    = ` ON CONFLICT(chat_jid,message_id) DO UPDATE SET changed=excluded.changed,expires=excluded.expires WHERE excluded.changed>message_pins.changed OR (excluded.changed=message_pins.changed AND excluded.expires=0)`
	reactionColumns       = `COALESCE((SELECT emoji FROM reactions WHERE chat_jid=m.chat_jid AND target=m.id AND reactor=''),''), (SELECT json_group_array(json_object('emoji',emoji,'senderId',CASE WHEN reactor='' THEN COALESCE((SELECT jid FROM cache_account WHERE singleton=1),'') ELSE reactor END,'timestamp',timestamp_ms/1000) ORDER BY timestamp_ms,reactor) FROM reactions WHERE chat_jid=m.chat_jid AND target=m.id AND emoji<>'')`
	reactionConflict      = ` ON CONFLICT(chat_jid,target,reactor) DO UPDATE SET emoji=excluded.emoji,timestamp_ms=excluded.timestamp_ms WHERE (excluded.timestamp_ms,excluded.emoji='',excluded.emoji) > (reactions.timestamp_ms,reactions.emoji='',reactions.emoji)`
	maxAttachmentBytes    = 32 << 20
	maxAvatarBytes        = 8 << 20
	maxMediaCacheBytes    = 128 << 20
	avatarRefreshTimeout  = 30 * time.Second
	avatarRefreshAttempts = 3
)

var (
	mentionToken          = regexp.MustCompile(`@[0-9]+`)
	reactionSymbol        = regexp.MustCompile(`[\p{So}\x{1F3FB}-\x{1F3FF}\x{20E3}\x{2190}-\x{21FF}\x{2300}-\x{27FF}\x{3030}\x{303D}\x{3297}\x{3299}\x{203C}\x{2049}\x{2122}\x{2139}]`)
	avatarIDPattern       = regexp.MustCompile(`^[a-f0-9]{32}$`)
	errForwardUnavailable = errors.New("one or more messages cannot be forwarded")
	attachmentSlots       = make(chan struct{}, 8)
	stagedAttachments     sync.Map
)

// --- Replies & Mentions ---

type Quote struct {
	ID        string `json:"id"`
	SenderID  string `json:"senderId"`
	Text      string `json:"text"`
	MediaType string `json:"mediaType,omitempty"`
	FromMe    bool   `json:"isFromMe,omitempty"`
}

func (q *Quote) encode() string {
	if q == nil {
		return ""
	}
	data, _ := json.Marshal(q)
	return string(data)
}
func messageText(m *waE2E.Message) string {
	return cmp.Or(m.GetConversation(), m.GetExtendedTextMessage().GetText())
}

func extractQuote(m *waE2E.Message) *Quote {
	for _, c := range []*waE2E.ContextInfo{
		m.GetExtendedTextMessage().GetContextInfo(), m.GetImageMessage().GetContextInfo(),
		m.GetVideoMessage().GetContextInfo(), m.GetAudioMessage().GetContextInfo(), m.GetDocumentMessage().GetContextInfo(),
	} {
		if orig := c.GetQuotedMessage(); c.GetStanzaID() != "" && orig != nil {
			kind, caption, _, _ := attachmentFromMessage(orig, false)
			return &Quote{ID: c.GetStanzaID(), SenderID: c.GetParticipant(), Text: cmp.Or(messageText(orig), caption), MediaType: kind}
		}
	}
	return nil
}

func (s *UserDataStore) messageTarget(ctx context.Context, chat, id string) (*Quote, error) {
	q := &Quote{ID: id}
	return q, s.db.QueryRowContext(ctx, `SELECT sender_jid,text,COALESCE(media_type,''),is_from_me FROM messages WHERE chat_jid=? AND id=? AND change_kind NOT IN ('delete','revoke')`, chat, id).Scan(&q.SenderID, &q.Text, &q.MediaType, &q.FromMe)
}

func validMentions(chat, text string, mentions []string) bool {
	if len(mentions) == 0 {
		return true
	}
	if !strings.HasSuffix(chat, "@g.us") {
		return false
	}
	i := 0
	for _, tok := range mentionToken.FindAllString(text, -1) {
		jid := mentions[i]
		if norm, err := normalizeParticipantJID(jid); err != nil || norm != jid {
			return false
		}
		if user, _, _ := strings.Cut(jid, "@"); user == tok[1:] {
			if i++; i == len(mentions) {
				return true
			}
		}
	}
	return false
}

func mediaCaptionWire(kind, text string, info *waE2E.ContextInfo) *waE2E.Message {
	switch kind {
	case "image":
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: &text, ContextInfo: info}}
	case "video":
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: &text, ContextInfo: info}}
	case "document":
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: &text, ContextInfo: info}}
	case "audio":
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{ContextInfo: info}}
	default:
		if info != nil {
			return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &text, ContextInfo: info}}
		}
		return &waE2E.Message{Conversation: &text}
	}
}

func attachMessageContext(m *waE2E.Message, q *Quote, mentions []string) {
	c := &waE2E.ContextInfo{MentionedJID: mentions}
	if q != nil {
		sender := q.SenderID
		if jid, err := types.ParseJID(sender); err == nil {
			sender = jid.ToNonAD().String()
		}
		c.StanzaID, c.Participant, c.QuotedMessage = &q.ID, &sender, mediaCaptionWire(q.MediaType, q.Text, nil)
	}
	switch {
	case m.ImageMessage != nil:
		m.ImageMessage.ContextInfo = c
	case m.VideoMessage != nil:
		m.VideoMessage.ContextInfo = c
	case m.DocumentMessage != nil:
		m.DocumentMessage.ContextInfo = c
	case m.AudioMessage != nil:
		m.AudioMessage.ContextInfo = c
	default:
		m.ExtendedTextMessage, m.Conversation = &waE2E.ExtendedTextMessage{Text: m.Conversation, ContextInfo: c}, nil
	}
}

// --- Edits, Revokes & Deletions ---

type messageChange struct {
	ID, Kind, Text, Sender string
	Mentions               []string
	GroupMentions          []GroupMention
	MentionsEveryone       bool
	At                     int64
	Own, CheckAuthor       bool
}

func eventChange(e *events.Message) (messageChange, bool) {
	p := cmp.Or(e.RawMessage.GetEditedMessage().GetMessage().GetProtocolMessage(), e.Message.GetProtocolMessage(), e.RawMessage.GetProtocolMessage())
	if p == nil || p.GetKey().GetID() == "" {
		return messageChange{}, false
	}
	c := messageChange{ID: p.GetKey().GetID(), At: e.Info.Timestamp.UnixMilli(), Own: e.Info.IsFromMe, Sender: e.Info.Sender.ToNonAD().String()}
	switch p.GetType() {
	case waE2E.ProtocolMessage_REVOKE:
		c.Kind, c.CheckAuthor = "revoke", e.Info.Edit != types.EditAttributeAdminRevoke
	case waE2E.ProtocolMessage_MESSAGE_EDIT:
		c.Kind, c.CheckAuthor = "edit", true
		if p.GetTimestampMS() > 0 {
			c.At = p.GetTimestampMS()
		}
		m, _, _ := unwrapIncomingMessage(p.GetEditedMessage())
		if m == nil {
			return messageChange{}, false
		}
		if kind, caption, _, _ := getAttachment(m); kind != "" {
			c.Text = caption
		} else if c.Text = cmp.Or(m.GetExtendedTextMessage().GetText(), m.GetConversation()); c.Text == "" {
			return messageChange{}, false
		}
		meta := extractMentionMetadata(m, e.SourceWebMsg)
		c.Mentions, c.GroupMentions = meta.mentionedJIDs, meta.groupMentions
		c.MentionsEveryone = meta.mentionsEveryone && e.Info.Chat.Server == types.GroupServer
	default:
		return messageChange{}, false
	}
	return c, true
}

func (s *UserDataStore) changeMessage(chat string, c messageChange) error {
	if c.ID == "" || chat == "" {
		return errors.New("missing message key")
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	origChat := chat
	err = s.withTx(context.Background(), func(tx *sql.Tx) error {
		if strings.HasSuffix(origChat, "@lid") {
			var phone string
			if err := tx.QueryRow(`SELECT phone_jid FROM jid_mappings WHERE lid_jid = ?`, origChat).Scan(&phone); err == nil && phone != "" {
				chat = phone
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var existing string
		if err := tx.QueryRow(`SELECT chat_jid FROM messages WHERE id=? AND (chat_jid IN (?,?) OR chat_jid=(SELECT lid_jid FROM jid_mappings WHERE phone_jid=?))`, c.ID, chat, origChat, chat).Scan(&existing); err == nil {
			chat = existing
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO pending_changes(chat,id,kind,at,data) VALUES(?,?,?,?,?)`+changeConflict, chat, c.ID, c.Kind, c.At, data); err != nil {
			return err
		}
		return applyPendingChanges(tx, chat)
	})
	if err == nil {
		realtimeHub.Publish(RealtimeEvent{Type: "message", ChatID: chat, MessageIDs: []string{c.ID}})
		realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "meta", ChatID: chat})
	}
	return err
}
func applyPendingChanges(tx *sql.Tx, chat string) error {
	changes, err := queryRows(context.Background(), tx, `SELECT p.data FROM pending_changes p JOIN messages m ON m.id=p.id AND m.chat_jid=p.chat WHERE p.chat=?`, func(r *sql.Rows) (messageChange, error) {
		var raw []byte
		var c messageChange
		if err := r.Scan(&raw); err != nil {
			return c, err
		}
		return c, json.Unmarshal(raw, &c)
	}, chat)
	if err != nil {
		return err
	}
	r := sqlRun{tx: tx}
	const author = ` AND (? OR (is_from_me=? AND (? OR sender_jid=? OR EXISTS(SELECT 1 FROM jid_mappings WHERE (lid_jid=? AND phone_jid=sender_jid) OR (phone_jid=? AND lid_jid=sender_jid)))))`
	for _, c := range changes {
		r.exec("DELETE FROM pending_changes WHERE chat=? AND id=?", chat, c.ID)
		rev := r.nextRev(1)
		mentions, _ := json.Marshal(c.Mentions)
		groupMentions, _ := encodeGroupMentions(c.GroupMentions)
		args := []any{!c.CheckAuthor, c.Own, c.Own || !strings.HasSuffix(chat, "@g.us"), c.Sender, c.Sender, c.Sender}
		var n int64
		if c.Kind == "edit" {
			n = r.affected(`UPDATE messages SET text=?,mentioned_jids=?,group_mentions=?,mentions_everyone=?,change_kind='edit',changed_at=?,revision=? WHERE chat_jid=? AND id=? AND change_kind IN ('','edit') AND changed_at<?`+author, append([]any{c.Text, string(mentions), groupMentions, c.MentionsEveryone, c.At, rev, chat, c.ID, c.At}, args...)...)
		} else {
			n = r.affected(`UPDATE messages SET text='',media_type='',attachment_name='',media_payload=NULL,quote='',mentioned_jids='[]',group_mentions='[]',mentions_everyone=0,change_kind=?,changed_at=?,revision=? WHERE chat_jid=? AND id=? AND change_kind!='delete' AND change_kind!=?`+author, append([]any{c.Kind, c.At, rev, chat, c.ID, c.Kind}, args...)...)
		}
		if n == 0 {
			continue
		}
		if c.Kind == "delete" {
			r.exec(`UPDATE chats SET (last_message_id,last_message_text,last_message_timestamp,last_message_timestamp_epoch,last_message_sender)=(SELECT id,text,timestamp,timestamp_epoch,sender_jid FROM messages WHERE chat_jid=? AND change_kind!='delete' ORDER BY timestamp_epoch DESC,id DESC LIMIT 1) WHERE jid=? AND last_message_id=?`, chat, chat, c.ID)
		} else {
			r.exec("UPDATE chats SET last_message_text=? WHERE jid=? AND last_message_id=?", c.Text, chat, c.ID)
		}
	}
	return r.err
}
func deletionPatch(chat types.JID, id string, own bool, at time.Time) appstate.PatchInfo {
	from := "0"
	if own {
		from = "1"
	}
	return appstate.PatchInfo{Timestamp: time.Now(), Type: appstate.WAPatchRegularHigh, Mutations: []appstate.MutationInfo{{
		Index: []string{appstate.IndexDeleteMessageForMe, chat.String(), id, from, "0"}, Version: 3,
		Value: &waSyncAction.SyncActionValue{DeleteMessageForMeAction: &waSyncAction.DeleteMessageForMeAction{DeleteMedia: proto.Bool(false), MessageTimestamp: proto.Int64(at.Unix())}},
	}}}
}

func handleMessageChange(w http.ResponseWriter, r *http.Request, chat string) {
	serveAPI(w, r, http.MethodPost, func() (any, error) {
		var body struct {
			ID, Kind, Text string
			Mentions       []string
		}
		to, ok := parseChatJID(chat, true)
		if !ok || json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&body) != nil || body.ID == "" || !strings.Contains("|edit|delete|revoke|", "|"+body.Kind+"|") {
			return nil, apiError{http.StatusBadRequest, "Invalid message action"}
		}
		c, ctx := messageChange{ID: body.ID, Kind: body.Kind, Text: body.Text, Mentions: body.Mentions}, r.Context()
		var epoch int64
		var media, state string
		if store.db.QueryRowContext(ctx, `SELECT timestamp_epoch,is_from_me,COALESCE(media_type,''),change_kind FROM messages WHERE chat_jid=? AND id=?`, chat, c.ID).Scan(&epoch, &c.Own, &media, &state) != nil || state == "delete" || (state == "revoke" && c.Kind != "delete") {
			return nil, apiError{http.StatusNotFound, "Message unavailable"}
		}
		at := time.Unix(0, epoch)
		if c.Kind != "delete" && (!c.Own || time.Since(at) > 48*time.Hour || (c.Kind == "edit" && time.Since(at) > 15*time.Minute)) {
			return nil, apiError{http.StatusForbidden, "You can no longer change this message"}
		}
		if c.Kind == "edit" && ((media == "" && strings.TrimSpace(c.Text) == "") || (media != "" && !strings.Contains("|image|video|document|", "|"+media+"|")) || !validMentions(chat, c.Text, c.Mentions)) {
			return nil, apiError{http.StatusBadRequest, "Invalid edit"}
		}
		client, err := requireWAClient(true)
		if err != nil {
			return nil, err
		}
		c.At = time.Now().UnixMilli()
		if c.Kind == "delete" {
			err = client.SendAppState(ctx, deletionPatch(to, c.ID, c.Own, at))
		} else {
			wire := client.BuildRevoke(to, types.EmptyJID, c.ID)
			if c.Kind == "edit" {
				wire = client.BuildEdit(to, c.ID, mediaCaptionWire(media, c.Text, &waE2E.ContextInfo{MentionedJID: c.Mentions}))
				c.At = wire.GetEditedMessage().GetMessage().GetProtocolMessage().GetTimestampMS()
			}
			_, err = client.SendMessage(ctx, to, wire)
		}
		if err != nil {
			return nil, apiError{http.StatusBadGateway, "WhatsApp could not apply this change"}
		}
		return true, apiErr(store.changeMessage(chat, c), http.StatusInternalServerError, "Change sent but could not be saved locally")
	})
}

// --- Reactions ---

func handleReaction(w http.ResponseWriter, r *http.Request, chat string) {
	serveAPI(w, r, http.MethodPost, func() (any, error) {
		var body struct {
			ID    string  `json:"id"`
			Emoji *string `json:"emoji"`
		}
		to, ok := parseChatJID(chat, true)
		if !ok || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil || body.ID == "" || body.Emoji == nil ||
			(*body.Emoji != "" && (len(*body.Emoji) > 128 || uniseg.GraphemeClusterCount(*body.Emoji) != 1 || !reactionSymbol.MatchString(*body.Emoji))) {
			return nil, apiError{http.StatusBadRequest, "Invalid reaction request"}
		}
		ctx := r.Context()
		target, err := store.messageTarget(ctx, chat, body.ID)
		if err != nil {
			return nil, apiError{http.StatusNotFound, "Message unavailable"}
		}
		sender := types.EmptyJID
		if !target.FromMe {
			if sender, ok = parseChatJID(target.SenderID, false); !ok {
				return nil, apiError{http.StatusBadRequest, "Message sender unavailable"}
			}
		}
		client, err := requireWAClient(true)
		if err != nil {
			return nil, err
		}
		wire := client.BuildReaction(to, sender, body.ID, *body.Emoji)
		if _, err = client.SendMessage(ctx, to, wire); err != nil {
			return nil, apiError{http.StatusBadGateway, "Could not send reaction"}
		}
		return true, apiErr(store.applyReactions(context.WithoutCancel(ctx), chat, []reactionUpdate{{target: body.ID, emoji: *body.Emoji, ms: wire.GetReactionMessage().GetSenderTimestampMS()}}), http.StatusInternalServerError, "Reaction sent but could not be saved")
	})
}

type reactionList []Reaction

func (r *reactionList) Scan(src any) error {
	if v, ok := src.(string); !ok {
		return fmt.Errorf("invalid reaction list %T", src)
	} else {
		return json.Unmarshal([]byte(v), r)
	}
}

type reactionUpdate struct {
	target, reactor, emoji string
	ms                     int64
}

func eventReaction(evt *events.Message) reactionUpdate {
	r := evt.Message.GetReactionMessage()
	u := reactionUpdate{target: r.GetKey().GetID(), emoji: r.GetText(), ms: r.GetSenderTimestampMS()}
	if u.ms <= 0 && !evt.Info.Timestamp.IsZero() {
		u.ms = evt.Info.Timestamp.UnixMilli()
	}
	if !evt.Info.IsFromMe {
		sender := evt.Info.Sender.ToNonAD()
		if sender.IsEmpty() && evt.Info.Chat.Server != types.GroupServer {
			sender = evt.Info.Chat.ToNonAD()
		}
		if sender.IsEmpty() {
			return reactionUpdate{}
		}
		u.reactor = sender.String()
	}
	return u
}

func historyReactions(chat types.JID, info *waWeb.WebMessageInfo) []reactionUpdate {
	var updates []reactionUpdate
	add := func(key *waCommon.MessageKey, emoji string, ms int64) {
		if key == nil {
			return
		}
		u := reactionUpdate{target: info.GetKey().GetID(), emoji: emoji, ms: ms}
		if !key.GetFromMe() {
			sender := chat
			if chat.Server == types.GroupServer {
				var ok bool
				if sender, ok = parseChatJID(key.GetParticipant(), false); !ok {
					return
				}
			}
			u.reactor = sender.ToNonAD().String()
		}
		updates = append(updates, u)
	}
	for _, r := range info.GetReactions() {
		add(r.GetKey(), r.GetText(), r.GetSenderTimestampMS())
	}
	for _, a := range info.GetMessageAddOns() {
		if r := a.GetMessageAddOn().GetReactionMessage(); r != nil {
			add(a.GetMessageAddOnKey(), r.GetText(), cmp.Or(r.GetSenderTimestampMS(), a.GetSenderTimestampMS()))
		}
	}
	return updates
}

func (s *UserDataStore) applyReactions(ctx context.Context, chat string, updates []reactionUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	var ids []string
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		r, seen := sqlRun{tx: tx, ctx: ctx}, map[string]bool{}
		for _, u := range updates {
			if u.target == "" || u.ms < 0 {
				continue
			}
			if r.affected(`INSERT INTO reactions(chat_jid,target,reactor,emoji,timestamp_ms) VALUES(?,?,COALESCE((SELECT phone_jid FROM jid_mappings WHERE lid_jid=?),?),?,?)`+reactionConflict, chat, u.target, u.reactor, u.reactor, u.emoji, u.ms) == 0 || seen[u.target] {
				continue
			}
			seen[u.target] = true
			if r.affected(`UPDATE messages SET revision=? WHERE chat_jid=? AND id=?`, r.nextRev(1), chat, u.target) > 0 {
				ids = append(ids, u.target)
			}
		}
		return r.err
	})
	if err == nil && len(ids) > 0 {
		realtimeHub.Publish(RealtimeEvent{Type: "message", ChatID: chat, MessageIDs: ids})
	}
	return err
}

// --- Forwarding ---

type forwardRequest struct {
	MessageIDs []string `json:"messageIds"`
	Recipients []string `json:"recipients"`
}
type forwardItem struct {
	source Message
	wire   *waE2E.Message
}
type forwardResult struct {
	Recipient string   `json:"recipient"`
	Failed    []string `json:"failed"`
}

func uniqueIDs(ids []string) bool {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return len(ids) > 0
}
func (body forwardRequest) destinations() []types.JID {
	if len(body.Recipients) > 20 || !uniqueIDs(body.Recipients) || !uniqueIDs(body.MessageIDs) {
		return nil
	}
	var out []types.JID
	for _, id := range body.Recipients {
		if to, ok := parseChatJID(id, true); !ok || to.ToNonAD().String() != id {
			return nil
		} else {
			out = append(out, to)
		}
	}
	return out
}
func forwardWire(m Message) (*waE2E.Message, error) {
	info := &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(1)}
	if m.MediaType == "" {
		if strings.TrimSpace(m.Text) == "" {
			return nil, errForwardUnavailable
		}
		return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: &m.Text, ContextInfo: info}}, nil
	}
	var wire waE2E.Message
	if proto.Unmarshal(m.MediaPayload, &wire) != nil {
		return nil, errForwardUnavailable
	}
	kind, _, _, media := getAttachment(&wire)
	if media == nil || kind != m.MediaType || media.GetDirectPath() == "" {
		return nil, errForwardUnavailable
	}
	switch v := media.(type) {
	case *waE2E.ImageMessage:
		v.ContextInfo, v.Caption = info, &m.Text
	case *waE2E.VideoMessage:
		v.ContextInfo, v.Caption = info, &m.Text
	case *waE2E.AudioMessage:
		v.ContextInfo = info
	case *waE2E.StickerMessage:
		v.ContextInfo = info
	case *waE2E.DocumentMessage:
		v.ContextInfo, v.FileName = info, &m.AttachmentName
		if m.Text != "" {
			v.Caption = &m.Text
			return &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &wire}}, nil
		}
	default:
		return nil, errForwardUnavailable
	}
	return &wire, nil
}
func (s *UserDataStore) forwardItems(ctx context.Context, chat string, ids []string) ([]forwardItem, error) {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, s.db, `SELECT id, COALESCE(text,''), COALESCE(media_type,''), attachment_name, media_payload FROM messages WHERE chat_jid=? AND change_kind NOT IN ('delete','revoke') AND id IN (SELECT value FROM json_each(?)) ORDER BY timestamp_epoch, id`,
		func(r *sql.Rows) (forwardItem, error) {
			var m Message
			if err := r.Scan(&m.ID, &m.Text, &m.MediaType, &m.AttachmentName, &m.MediaPayload); err != nil {
				return forwardItem{}, err
			}
			wire, err := forwardWire(m)
			return forwardItem{m, wire}, err
		}, chat, string(encoded))
	if err == nil && len(items) != len(ids) {
		return nil, errForwardUnavailable
	}
	return items, err
}
func deliverForwards(ctx context.Context, to []types.JID, items []forwardItem, send func(types.JID, forwardItem) error) []forwardResult {
	var results []forwardResult
	for _, jid := range to {
		res := forwardResult{jid.String(), []string{}}
		for _, item := range items {
			if ctx.Err() != nil || send(jid, item) != nil {
				res.Failed = append(res.Failed, item.source.ID)
			}
		}
		results = append(results, res)
	}
	return results
}

func handleForward(w http.ResponseWriter, r *http.Request, chat string) {
	serveAPI(w, r, http.MethodPost, func() (any, error) {
		var body forwardRequest
		if err := decodeBody(w, r, 64<<10, true, false, &body); err != nil {
			return nil, err
		}
		to := body.destinations()
		if len(to) == 0 {
			return nil, apiError{http.StatusBadRequest, "Choose messages and up to 20 distinct recipients"}
		}
		client := activeWAClient(false)
		if store == nil || client == nil || client.Store.ID == nil {
			return nil, apiError{http.StatusServiceUnavailable, "WhatsApp is unavailable"}
		}
		sender, ctx := client.Store.ID.String(), r.Context()
		items, err := store.forwardItems(ctx, chat, body.MessageIDs)
		if errors.Is(err, errForwardUnavailable) {
			return nil, apiError{http.StatusBadRequest, err.Error()}
		}
		if err != nil {
			return nil, apiError{http.StatusInternalServerError, "Could not load messages"}
		}
		return deliverForwards(ctx, to, items, func(jid types.JID, item forwardItem) error {
			id, m := client.GenerateMessageID(), item.source
			m.ID, m.ChatJID, m.SenderID, m.IsFromMe, m.Status, m.Timestamp = id, jid.String(), sender, true, "sent", time.Now().UTC().Format(time.RFC3339Nano)
			_, err := wa.dispatchOutgoing(ctx, m, func() (whatsmeow.SendResponse, error) {
				return client.SendMessage(ctx, jid, proto.Clone(item.wire).(*waE2E.Message), whatsmeow.SendRequestExtra{ID: id})
			})
			return err
		}), nil
	})
}

// --- In-Chat Message Pins ---

type pinnedMessage struct {
	Quote
	MentionedJIDs    []string       `json:"mentionedJids"`
	GroupMentions    []GroupMention `json:"groupMentions,omitempty"`
	MentionsEveryone bool           `json:"mentionsEveryone,omitempty"`
	Expires          int64          `json:"expires"`
}

func (s *UserDataStore) activePins(ctx context.Context, chat string) ([]pinnedMessage, error) {
	return queryRows(ctx, s.db, `SELECT p.message_id,COALESCE(m.sender_jid,''),COALESCE(m.text,''),COALESCE(m.media_type,''),COALESCE(m.is_from_me,0),COALESCE(m.mentioned_jids,'[]'),COALESCE(m.group_mentions,'[]'),COALESCE(m.mentions_everyone,0),p.expires FROM message_pins p LEFT JOIN messages m ON m.chat_jid=p.chat_jid AND m.id=p.message_id WHERE COALESCE(m.change_kind,'') NOT IN ('delete','revoke') AND p.chat_jid=? AND p.expires>? ORDER BY p.changed DESC,p.message_id LIMIT 3`,
		func(r *sql.Rows) (pinnedMessage, error) {
			var p pinnedMessage
			var mentions, groupMentions string
			err := r.Scan(&p.ID, &p.SenderID, &p.Text, &p.MediaType, &p.FromMe, &mentions, &groupMentions, &p.MentionsEveryone, &p.Expires)
			p.MentionedJIDs = decodeMentionedJIDs(mentions)
			p.GroupMentions = decodeGroupMentions(groupMentions)
			return p, err
		}, chat, time.Now().UnixMilli())
}

func (s *UserDataStore) applyPin(chat string, m *waE2E.Message, at time.Time) error {
	pin := m.GetPinInChatMessage()
	changed := pin.GetSenderTimestampMS()
	if changed <= 0 {
		changed = at.UnixMilli()
	}
	if changed <= 0 {
		return nil
	}
	return s.recordPin(chat, pin.GetKey().GetID(), changed, pin.GetType(), m.GetMessageContextInfo().GetMessageAddOnDurationInSecs())
}

func (s *UserDataStore) historyPin(chat string, info *waWeb.WebMessageInfo) error {
	pin := info.GetPinInChat()
	changed := cmp.Or(pin.GetSenderTimestampMS(), pin.GetServerTimestampMS())
	if changed <= 0 {
		return nil
	}
	return s.recordPin(chat, info.GetKey().GetID(), changed, waE2E.PinInChatMessage_Type(pin.GetType()), pin.GetMessageAddOnContextInfo().GetMessageAddOnDurationInSecs())
}

func (s *UserDataStore) recordPin(chat, id string, changed int64, kind waE2E.PinInChatMessage_Type, duration uint32) error {
	if id == "" || (kind != waE2E.PinInChatMessage_PIN_FOR_ALL && kind != waE2E.PinInChatMessage_UNPIN_FOR_ALL) {
		return nil
	}
	var expires int64
	if kind == waE2E.PinInChatMessage_PIN_FOR_ALL {
		expires = changed + int64(cmp.Or(duration, 604800))*1000
	}
	_, err := s.db.Exec(`INSERT INTO message_pins(chat_jid,message_id,changed,expires) VALUES(?,?,?,?)`+messagePinConflict, chat, id, changed, expires)
	return err
}

func canPinInGroup(group *types.GroupInfo, phone, lid types.JID) bool {
	if group == nil || group.Suspended {
		return false
	}
	for _, member := range group.Participants {
		for _, id := range []types.JID{member.JID, member.PhoneNumber, member.LID} {
			if !id.IsEmpty() && (id.ToNonAD() == phone.ToNonAD() || id.ToNonAD() == lid.ToNonAD()) {
				return member.IsAdmin || member.IsSuperAdmin || (!group.IsLocked && !group.IsAnnounce)
			}
		}
	}
	return false
}

func handlePins(w http.ResponseWriter, r *http.Request, chat string) {
	ctx := r.Context()
	if r.Method == http.MethodGet {
		serveAPI(w, r, "", func() (any, error) {
			p, err := store.activePins(ctx, chat)
			return p, apiErr(err, 500, "Could not load pins")
		})
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "GET, POST")
		return
	}
	serveAPI(w, r, "", func() (any, error) {
		var body struct {
			ID      string  `json:"id"`
			Seconds *uint32 `json:"seconds"`
		}
		to, ok := parseChatJID(chat, true)
		if !ok || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body) != nil || body.ID == "" || body.Seconds == nil {
			return nil, apiError{http.StatusBadRequest, "Invalid pin request"}
		}
		seconds := *body.Seconds
		if seconds != 0 && seconds != 86400 && seconds != 604800 && seconds != 2592000 {
			return nil, apiError{http.StatusBadRequest, "Invalid pin duration"}
		}
		target, err := store.messageTarget(ctx, chat, body.ID)
		if err != nil {
			return nil, apiError{http.StatusNotFound, "Message unavailable"}
		}
		sender := types.EmptyJID
		if !target.FromMe {
			if sender, ok = parseChatJID(target.SenderID, false); !ok {
				return nil, apiError{http.StatusBadRequest, "Message sender unavailable"}
			}
		}
		client, err := requireWAClient(true)
		if err != nil {
			return nil, err
		}
		if to.Server == types.GroupServer {
			if group, err := client.GetGroupInfo(ctx, to); err != nil {
				return nil, apiError{http.StatusBadGateway, "Could not check group permissions"}
			} else if !canPinInGroup(group, client.Store.GetJID(), client.Store.GetLID()) {
				return nil, apiError{http.StatusForbidden, "You cannot pin messages in this group"}
			}
		}
		wa.pinWrites.Lock()
		defer wa.pinWrites.Unlock()
		kind := waE2E.PinInChatMessage_UNPIN_FOR_ALL
		if seconds != 0 {
			if pins, err := store.activePins(ctx, chat); err != nil {
				return nil, apiError{http.StatusInternalServerError, "Could not load pins"}
			} else if len(pins) >= 3 && !slices.ContainsFunc(pins, func(p pinnedMessage) bool { return p.ID == body.ID }) {
				return nil, apiError{http.StatusConflict, "Unpin a message first"}
			}
			kind = waE2E.PinInChatMessage_PIN_FOR_ALL
		}
		now := time.Now()
		wire := &waE2E.Message{
			PinInChatMessage:   &waE2E.PinInChatMessage{Key: client.BuildMessageKey(to, sender, body.ID), Type: &kind, SenderTimestampMS: proto.Int64(now.UnixMilli())},
			MessageContextInfo: &waE2E.MessageContextInfo{MessageAddOnDurationInSecs: &seconds},
		}
		if _, err = client.SendMessage(ctx, to, wire); err != nil {
			return nil, apiError{http.StatusBadGateway, "WhatsApp rejected the pin change"}
		}
		if err = store.applyPin(chat, wire, now); err != nil {
			return nil, apiError{http.StatusInternalServerError, "Could not save pin"}
		}
		realtimeHub.Publish(RealtimeEvent{Type: "chat", Scope: "pins", ChatID: chat})
		return true, nil
	})
}

// --- Attachments ---

type stagedAttachment struct {
	file       *os.File
	name, mime string
	expiry     *time.Timer
}

func (a *stagedAttachment) close() { a.file.Close(); os.Remove(a.file.Name()); <-attachmentSlots }

func takeAttachment(id string) *stagedAttachment {
	if v, ok := stagedAttachments.LoadAndDelete(id); ok {
		a := v.(*stagedAttachment)
		a.expiry.Stop()
		return a
	}
	return nil
}

func attachmentFilename(name string) string {
	name = strings.Trim(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, path.Base(strings.ReplaceAll(name, "\\", "/"))), " .")
	for len(name) > 240 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

func handleAttachmentUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	serveAPI(w, r, "", func() (any, error) {
		select {
		case attachmentSlots <- struct{}{}:
		default:
			return nil, apiError{http.StatusServiceUnavailable, "too many pending attachments"}
		}
		file, err := os.CreateTemp("", "watauri-upload-*")
		if err != nil {
			<-attachmentSlots
			return nil, apiError{http.StatusInternalServerError, "could not stage attachment"}
		}
		att, staged := &stagedAttachment{file: file}, false
		defer func() {
			if !staged {
				att.close()
			}
		}()
		r.Body = http.MaxBytesReader(w, r.Body, maxAttachmentBytes+64*1024)
		reader, err := r.MultipartReader()
		if err != nil {
			return nil, apiError{http.StatusBadRequest, "expected a multipart file"}
		}
		part, err := reader.NextPart()
		if err != nil || part.FormName() != "file" {
			return nil, apiError{http.StatusBadRequest, "expected a file field"}
		}
		if att.name = attachmentFilename(part.FileName()); att.name == "" {
			return nil, apiError{http.StatusBadRequest, "missing attachment filename"}
		}
		size, err := io.Copy(file, io.LimitReader(part, maxAttachmentBytes+1))
		if size > maxAttachmentBytes {
			return nil, apiError{http.StatusRequestEntityTooLarge, "attachments are limited to 32 MiB"}
		}
		if err != nil || size == 0 {
			return nil, apiError{http.StatusBadRequest, "could not read attachment or file is empty"}
		}
		header := make([]byte, min(size, 512))
		if _, err := file.ReadAt(header, 0); err != nil {
			return nil, apiError{http.StatusInternalServerError, "could not inspect attachment"}
		}
		att.mime = http.DetectContentType(header)
		if byExt, _, _ := mime.ParseMediaType(mime.TypeByExtension(strings.ToLower(path.Ext(att.name)))); byExt != "" &&
			(att.mime == "application/octet-stream" || strings.HasPrefix(att.mime, "audio/") || strings.HasPrefix(att.mime, "video/") || att.mime == "application/ogg") {
			att.mime = byExt
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, apiError{http.StatusInternalServerError, "could not stage attachment"}
		}
		id := uuid.NewString()
		att.expiry = time.AfterFunc(10*time.Minute, func() {
			if expired := takeAttachment(id); expired != nil {
				expired.close()
			}
		})
		stagedAttachments.Store(id, att)
		staged = true
		return statusResult{http.StatusCreated, map[string]string{"id": id}}, nil
	})
}
func (a *stagedAttachment) mediaKind() whatsmeow.MediaType {
	switch {
	case strings.HasPrefix(a.mime, "image/") && a.mime != "image/svg+xml":
		return whatsmeow.MediaImage
	case strings.HasPrefix(a.mime, "video/"):
		return whatsmeow.MediaVideo
	case strings.HasPrefix(a.mime, "audio/"), a.mime == "application/ogg":
		return whatsmeow.MediaAudio
	default:
		return whatsmeow.MediaDocument
	}
}
func uploadAttachment(ctx context.Context, client *whatsmeow.Client, att *stagedAttachment, caption string) (*waE2E.Message, error) {
	kind := att.mediaKind()
	enc, err := os.CreateTemp("", "watauri-encrypted-*")
	if err != nil {
		return nil, err
	}
	defer func() { enc.Close(); os.Remove(enc.Name()) }()
	up, err := client.UploadReader(ctx, att.file, enc, kind)
	if err != nil {
		return nil, err
	}
	u, dp, mt, fl := &up.URL, &up.DirectPath, &att.mime, &up.FileLength
	var wire waE2E.Message
	switch kind {
	case whatsmeow.MediaImage:
		wire.ImageMessage = &waE2E.ImageMessage{URL: u, DirectPath: dp, Mimetype: mt, FileLength: fl, FileSHA256: up.FileSHA256, FileEncSHA256: up.FileEncSHA256, MediaKey: up.MediaKey, Caption: &caption}
	case whatsmeow.MediaVideo:
		wire.VideoMessage = &waE2E.VideoMessage{URL: u, DirectPath: dp, Mimetype: mt, FileLength: fl, FileSHA256: up.FileSHA256, FileEncSHA256: up.FileEncSHA256, MediaKey: up.MediaKey, Caption: &caption}
	case whatsmeow.MediaAudio:
		wire.AudioMessage = &waE2E.AudioMessage{URL: u, DirectPath: dp, Mimetype: mt, FileLength: fl, FileSHA256: up.FileSHA256, FileEncSHA256: up.FileEncSHA256, MediaKey: up.MediaKey}
	default:
		wire.DocumentMessage = &waE2E.DocumentMessage{URL: u, DirectPath: dp, Mimetype: mt, FileLength: fl, FileSHA256: up.FileSHA256, FileEncSHA256: up.FileEncSHA256, MediaKey: up.MediaKey, Caption: &caption, FileName: &att.name}
	}
	if wire.DocumentMessage != nil && caption != "" {
		return &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &wire}}, nil
	}
	return &wire, nil
}

type downloadableAttachment interface {
	proto.Message
	whatsmeow.DownloadableMessage
	GetMimetype() string
	GetFileLength() uint64
}

func getAttachment(wire *waE2E.Message) (kind, caption, name string, media downloadableAttachment) {
	if inner := wire.GetDocumentWithCaptionMessage().GetMessage(); inner != nil {
		wire = inner
	}
	switch {
	case wire.GetStickerMessage() != nil:
		return "sticker", "", "", wire.GetStickerMessage()
	case wire.GetImageMessage() != nil:
		return "image", wire.GetImageMessage().GetCaption(), "", wire.GetImageMessage()
	case wire.GetVideoMessage() != nil:
		return "video", wire.GetVideoMessage().GetCaption(), "", wire.GetVideoMessage()
	case wire.GetAudioMessage() != nil:
		return "audio", "", "", wire.GetAudioMessage()
	case wire.GetDocumentMessage() != nil:
		m := wire.GetDocumentMessage()
		return "document", m.GetCaption(), m.GetFileName(), m
	default:
		return "", "", "", nil
	}
}

func attachmentFromMessage(wire *waE2E.Message, downloadable bool) (kind, caption, name string, payload []byte) {
	kind, caption, name, media := getAttachment(wire)
	if wire.GetAudioMessage().GetViewOnce() || wire.GetImageMessage().GetViewOnce() || wire.GetVideoMessage().GetViewOnce() {
		return kind, "", "", nil
	}
	if !downloadable || media == nil || media.GetDirectPath() == "" {
		return kind, caption, "", nil
	}
	if name = attachmentFilename(name); name == "" {
		name = kind
		if mt, _, _ := mime.ParseMediaType(media.GetMimetype()); mt != "" {
			if exts, _ := mime.ExtensionsByType(mt); len(exts) > 0 {
				name += exts[0]
			}
		}
	}
	clean := proto.Clone(media)
	fields := clean.ProtoReflect()
	fields.Range(func(f protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch f.Name() {
		case "JPEGThumbnail":
			if (kind != "image" && kind != "video") || len(fields.Get(f).Bytes()) > 128<<10 {
				fields.Clear(f)
			}
		case "PTT", "seconds", "width", "height", "isAnimated", "gifPlayback", "directPath", "mediaKey", "fileSHA256", "fileEncSHA256", "fileLength", "mimetype":
		default:
			fields.Clear(f)
		}
		return true
	})
	fields.SetUnknown(nil)
	var ref waE2E.Message
	ref.ProtoReflect().Set(ref.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(kind+"Message")), protoreflect.ValueOfMessage(clean.ProtoReflect()))
	if payload, err := proto.Marshal(&ref); err == nil {
		return kind, caption, name, payload
	}
	return kind, caption, "", nil
}

func mediaCacheKey(chatID, messageID string, media downloadableAttachment) string {
	if sum := media.GetFileSHA256(); len(sum) == 32 {
		return hex.EncodeToString(sum)
	}
	h := sha256.Sum256([]byte(chatID + "\x00" + messageID + "\x00" + media.GetDirectPath()))
	return hex.EncodeToString(h[:])
}

func (s *UserDataStore) mediaCachePath(key string) (string, bool) {
	if s == nil || s.mediaCacheDir == "" || len(key) != 64 {
		return "", false
	}
	for i := range len(key) {
		c := key[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return filepath.Join(s.mediaCacheDir, key), true
}

func (s *UserDataStore) openCachedMedia(key string) (*os.File, time.Time, bool) {
	p, ok := s.mediaCachePath(key)
	if !ok {
		return nil, time.Time{}, false
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, time.Time{}, false
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		f.Close()
		return nil, time.Time{}, false
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now)
	return f, info.ModTime(), true
}

func (s *UserDataStore) storeCachedMedia(key string, src *os.File) {
	p, ok := s.mediaCachePath(key)
	if !ok || src == nil {
		return
	}
	s.mediaCacheMu.Lock()
	defer s.mediaCacheMu.Unlock()
	if err := os.MkdirAll(s.mediaCacheDir, 0o700); err != nil {
		return
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return
	}
	tmp, err := os.CreateTemp(s.mediaCacheDir, ".media-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	n, err := io.Copy(tmp, io.LimitReader(src, maxAttachmentBytes+1))
	closeErr := tmp.Close()
	if err != nil || closeErr != nil || n == 0 || n > maxAttachmentBytes {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Chmod(tmpName, 0o600)
	if os.Rename(tmpName, p) != nil {
		_ = os.Remove(tmpName)
		return
	}
	s.pruneMediaCacheLocked()
}

func (s *UserDataStore) pruneMediaCacheLocked() {
	entries, err := os.ReadDir(s.mediaCacheDir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		mod  time.Time
	}
	var items []item
	var total int64
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		total += info.Size()
		items = append(items, item{path: filepath.Join(s.mediaCacheDir, e.Name()), size: info.Size(), mod: info.ModTime()})
	}
	if total <= maxMediaCacheBytes {
		return
	}
	slices.SortFunc(items, func(a, b item) int { return a.mod.Compare(b.mod) })
	for _, it := range items {
		if total <= maxMediaCacheBytes {
			break
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}

func localMedia(next http.HandlerFunc) http.HandlerFunc {
	wrapped := withWireOptimizations(next)
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		origin := r.Header.Get("Origin")
		desktop := origin == "" && r.Host == "127.0.0.1:8090" && r.Header.Get("Sec-Fetch-Site") == ""
		browser := (r.Host == "localhost:8090" || r.Host == "127.0.0.1:8090") &&
			strings.Contains("|http://localhost:3000|http://127.0.0.1:3000|http://localhost:1420|http://127.0.0.1:1420|", "|"+origin+"|")
		if !net.ParseIP(host).IsLoopback() || (!desktop && !browser) {
			writeJSONError(w, "attachment downloads are local only", http.StatusForbidden)
			return
		}
		if browser {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
			w.Header().Set("Access-Control-Expose-Headers", "ETag")
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.Header().Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		wrapped(w, r)
	}
}

type attachmentMetadata struct {
	Mime      string `json:"mime"`
	Size      uint64 `json:"size"`
	Thumbnail []byte `json:"thumbnail"`
}

func extractAttachmentMetadata(wire *waE2E.Message, media downloadableAttachment) attachmentMetadata {
	thumb := wire.GetImageMessage().GetJPEGThumbnail()
	if thumb == nil {
		thumb = wire.GetVideoMessage().GetJPEGThumbnail()
	}
	ct, _, _ := mime.ParseMediaType(media.GetMimetype())
	return attachmentMetadata{Mime: ct, Size: media.GetFileLength(), Thumbnail: thumb}
}

func handleAttachmentMetadataBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	serveAPI(w, r, "", func() (any, error) {
		if store == nil {
			return nil, apiError{http.StatusServiceUnavailable, "WhatsApp is unavailable"}
		}
		chatID := strings.TrimSpace(r.URL.Query().Get("chatId"))
		if chatID == "" {
			return nil, apiError{http.StatusBadRequest, "missing chatId"}
		}
		rawIDs := r.URL.Query()["id"]
		ids := make([]string, 0, len(rawIDs))
		seen := make(map[string]struct{}, len(rawIDs))
		for _, id := range rawIDs {
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
		if len(ids) > 50 {
			return nil, apiError{http.StatusBadRequest, "too many attachment IDs"}
		}
		w.Header().Set("Cache-Control", "private, max-age=86400")
		out := make(map[string]attachmentMetadata, len(ids))
		if len(ids) == 0 {
			return out, nil
		}
		encoded, err := json.Marshal(ids)
		if err != nil {
			return nil, apiError{http.StatusInternalServerError, "could not load attachment metadata"}
		}
		rows, err := store.db.QueryContext(r.Context(),
			`SELECT id, media_payload FROM messages WHERE chat_jid = ? AND media_payload IS NOT NULL AND id IN (SELECT value FROM json_each(?))`,
			chatID, string(encoded))
		if err != nil {
			return nil, apiError{http.StatusInternalServerError, "could not load attachment metadata"}
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var payload []byte
			if err := rows.Scan(&id, &payload); err != nil {
				return nil, apiError{http.StatusInternalServerError, "could not load attachment metadata"}
			}
			var wire waE2E.Message
			if proto.Unmarshal(payload, &wire) != nil {
				continue
			}
			_, _, _, media := getAttachment(&wire)
			if media == nil {
				continue
			}
			out[id] = extractAttachmentMetadata(&wire, media)
		}
		if err := rows.Err(); err != nil {
			return nil, apiError{http.StatusInternalServerError, "could not load attachment metadata"}
		}
		return out, nil
	})
}

func handleAttachmentDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	serveAPI(w, r, "", func() (any, error) {
		if store == nil {
			return nil, apiError{http.StatusServiceUnavailable, "WhatsApp is unavailable"}
		}
		var name string
		var payload []byte
		var wire waE2E.Message
		chatID, messageID := r.URL.Query().Get("chatId"), r.PathValue("messageId")
		err := store.db.QueryRowContext(r.Context(), `SELECT attachment_name, media_payload FROM messages WHERE id = ? AND chat_jid = ? AND media_payload IS NOT NULL`, messageID, chatID).Scan(&name, &payload)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, apiError{http.StatusNotFound, "attachment is unavailable"}
		}
		if err != nil || proto.Unmarshal(payload, &wire) != nil {
			return nil, apiError{http.StatusInternalServerError, "could not load attachment"}
		}
		_, _, _, media := getAttachment(&wire)
		if media == nil {
			return nil, apiError{http.StatusNotFound, "attachment is unavailable"}
		}
		if r.URL.Query().Get("preview") == "metadata" {
			w.Header().Set("Cache-Control", "private, max-age=86400")
			return extractAttachmentMetadata(&wire, media), nil
		}
		cacheKey := mediaCacheKey(chatID, messageID, media)
		etag := fmt.Sprintf(`"%s"`, cacheKey)
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "private, max-age=86400")
		if ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return statusResult{}, nil
		}
		serveFile := func(f *os.File, modTime time.Time) {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": cmp.Or(name, "attachment")}))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeContent(w, r, name, modTime, f)
		}
		if cached, modTime, ok := store.openCachedMedia(cacheKey); ok {
			defer cached.Close()
			serveFile(cached, modTime)
			return statusResult{}, nil
		}
		client, err := requireWAClient(false)
		if err != nil {
			return nil, err
		}
		file, err := os.CreateTemp("", "watauri-download-*")
		if err != nil {
			return nil, apiError{http.StatusInternalServerError, "could not stage download"}
		}
		defer func() { file.Close(); os.Remove(file.Name()) }()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		if client.DownloadToFile(ctx, media, file) != nil {
			return nil, apiError{http.StatusBadGateway, "WhatsApp could not retrieve this attachment"}
		}
		store.storeCachedMedia(cacheKey, file)
		_, _ = file.Seek(0, io.SeekStart)
		serveFile(file, time.Time{})
		return statusResult{}, nil
	})
}

// --- Avatars ---

type avatarRefreshFlight struct {
	done chan struct{}
	err  error
}
type avatarCandidate struct {
	jid    string
	recent bool
}

func (s *UserDataStore) avatarPath(id string) (string, error) {
	if !avatarIDPattern.MatchString(id) {
		return "", os.ErrNotExist
	}
	return filepath.Join(cmp.Or(s.avatarDir, "avatars"), id), nil
}
func (wa *WAManager) lockAvatar(jid types.JID) func() {
	v, _ := wa.avatarLocks.LoadOrStore(jid.String(), &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
func isRasterImage(contentType string) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	return strings.Contains("|image/jpeg|image/png|image/gif|image/webp|", "|"+mt+"|")
}
func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func publishAvatarEvent(jid types.JID, group bool) {
	ev := RealtimeEvent{Type: "contact", ChatID: jid.String()}
	if group {
		ev = RealtimeEvent{Type: "chat", Scope: "meta", ChatID: jid.String()}
	}
	realtimeHub.Publish(ev)
}
func allowedAvatarHost(host string) bool {
	h := "." + strings.ToLower(strings.TrimSuffix(host, "."))
	return strings.HasSuffix(h, ".whatsapp.net") || strings.HasSuffix(h, ".whatsapp.com")
}

func (wa *WAManager) fetchMissingAvatar(ctx context.Context, jid types.JID) {
	if wa.store == nil || jid.IsEmpty() {
		return
	}
	jid = jid.ToNonAD()
	if assetID, _, err := wa.store.AvatarMetadataContext(ctx, jid.String(), jid.Server == types.GroupServer); err == nil && assetID == "" {
		if err := wa.refreshAvatarWithRetries(ctx, jid, true); err != nil {
			log.Printf("[avatar] giving up after %d attempts for %s: %v", avatarRefreshAttempts, jid, err)
		}
	}
}

func (wa *WAManager) refreshAvatarWithRetries(ctx context.Context, jid types.JID, onlyIfMissing bool) error {
	if wa.store == nil || wa.client == nil || jid.IsEmpty() {
		return nil
	}
	jid = jid.ToNonAD()
	key := jid.String()
	fv, loaded := wa.avatarRefreshes.LoadOrStore(key, &avatarRefreshFlight{done: make(chan struct{})})
	flight := fv.(*avatarRefreshFlight)
	if loaded {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-flight.done:
			return flight.err
		}
	}
	defer func() { wa.avatarRefreshes.Delete(key); close(flight.done) }()
	for attempt := 1; attempt <= avatarRefreshAttempts; attempt++ {
		if flight.err = wa.refreshAvatarAttempt(ctx, jid, onlyIfMissing); flight.err == nil || attempt == avatarRefreshAttempts {
			return flight.err
		}
		if !sleepContext(ctx, time.Duration(attempt)*500*time.Millisecond) {
			return ctx.Err()
		}
	}
	return nil
}

func (wa *WAManager) refreshAvatarAttempt(ctx context.Context, jid types.JID, onlyIfMissing bool) error {
	ctx, cancel := context.WithTimeout(ctx, avatarRefreshTimeout)
	defer cancel()
	if wa.avatarSlots != nil {
		select {
		case wa.avatarSlots <- struct{}{}:
			defer func() { <-wa.avatarSlots }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer wa.lockAvatar(jid)()
	group := jid.Server == types.GroupServer
	oldAssetID, prevPicID, err := wa.store.AvatarMetadataContext(ctx, jid.String(), group)
	if err != nil || (onlyIfMissing && oldAssetID != "") {
		return err
	}
	if oldAssetID == "" {
		prevPicID = ""
	}
	info, err := wa.client.GetProfilePictureInfo(ctx, jid, &whatsmeow.GetProfilePictureParams{Preview: true, ExistingID: prevPicID})
	if errors.Is(err, whatsmeow.ErrProfilePictureNotSet) {
		wa.removeAvatarLocked(ctx, jid, group)
		return nil
	}
	if errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized) {
		if oldID, clearErr := wa.store.setAvatarStatusContext(ctx, jid.String(), group, "unavailable"); clearErr == nil && oldID != "" {
			if p, err := wa.store.avatarPath(oldID); err == nil {
				_ = os.Remove(p)
			}
			publishAvatarEvent(jid, group)
		}
		return nil
	}
	if err != nil || info == nil {
		if err == nil && oldAssetID == "" {
			return errors.New("picture lookup returned no data for missing avatar")
		}
		return err
	}
	if info.ID == "" || info.URL == "" {
		return errors.New("picture lookup returned incomplete data")
	}
	data, err := downloadAvatar(ctx, info.URL)
	if err != nil {
		return err
	}
	var rawID [16]byte
	if _, err := rand.Read(rawID[:]); err != nil {
		return err
	}
	assetID := hex.EncodeToString(rawID[:])
	p, err := wa.store.avatarPath(assetID)
	if err != nil || writeAvatarAtomically(p, data) != nil {
		return cmp.Or(err, errors.New("failed to write avatar"))
	}
	if err := wa.store.SaveAvatarContext(ctx, jid.String(), assetID, info.ID, group); err != nil {
		_ = os.Remove(p)
		return err
	}
	if oldPath, err := wa.store.avatarPath(oldAssetID); oldAssetID != "" && err == nil {
		_ = os.Remove(oldPath)
	}
	publishAvatarEvent(jid, group)
	return nil
}

func (wa *WAManager) backfillMissingAvatars(ctx context.Context) {
	wa.avatarBackfillMu.Lock()
	if wa.avatarBackfillRun {
		wa.avatarBackfillMu.Unlock()
		return
	}
	wa.avatarBackfillRun = true
	wa.avatarBackfillMu.Unlock()
	defer func() { wa.avatarBackfillMu.Lock(); wa.avatarBackfillRun = false; wa.avatarBackfillMu.Unlock() }()
	candidates, err := wa.store.MissingAvatarCandidatesPrioritized(50)
	if err != nil {
		return
	}
	var recent, background []avatarCandidate
	for _, c := range candidates {
		if c.recent {
			recent = append(recent, c)
		} else {
			background = append(background, c)
		}
	}
	if wa.processAvatarCandidates(ctx, recent, 4, 0) {
		wa.processAvatarCandidates(ctx, background, 1, time.Second)
	}
}

func (wa *WAManager) processAvatarCandidates(ctx context.Context, candidates []avatarCandidate, workerCount int, delay time.Duration) bool {
	if len(candidates) == 0 {
		return ctx.Err() == nil
	}
	jobs := make(chan avatarCandidate)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				if jid, err := types.ParseJID(c.jid); err == nil {
					wa.fetchMissingAvatar(ctx, jid)
				}
				if delay > 0 && !sleepContext(ctx, delay) {
					return
				}
			}
		}()
	}
	defer func() { close(jobs); wg.Wait() }()
	for _, c := range candidates {
		select {
		case <-ctx.Done():
			return false
		case jobs <- c:
		}
	}
	return ctx.Err() == nil
}

func (wa *WAManager) removeAvatarLocked(ctx context.Context, jid types.JID, group bool) {
	if oldID, err := wa.store.ClearAvatarContext(ctx, jid.String(), group); err == nil && oldID != "" {
		if p, err := wa.store.avatarPath(oldID); err == nil {
			_ = os.Remove(p)
		}
		publishAvatarEvent(jid, group)
	}
}

func downloadAvatar(ctx context.Context, rawURL string) ([]byte, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || !allowedAvatarHost(parsed.Hostname()) {
		return nil, errors.New("rejected avatar URL")
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || !allowedAvatarHost(req.URL.Hostname()) || len(via) > 5 {
			return errors.New("rejected avatar redirect")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("avatar server returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAvatarBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxAvatarBytes || !isRasterImage(http.DetectContentType(data)) {
		return nil, cmp.Or(err, errors.New("invalid avatar content"))
	}
	return data, nil
}

func writeAvatarAtomically(p string, data []byte) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".avatar-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return cmp.Or(err, closeErr)
	}
	return os.Rename(tmp.Name(), p)
}

func handleAvatar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/avatars/")
	p, err := store.avatarPath(id)
	info, statErr := os.Lstat(p)
	if id == r.URL.Path || strings.Contains(id, "/") || err != nil || statErr != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	etag := fmt.Sprintf(`"%s"`, id)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if ifNoneMatchMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	file, err := os.Open(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	buf := make([]byte, 512)
	n, err := file.Read(buf)
	if err != nil && err != io.EOF {
		http.Error(w, "failed to read avatar", http.StatusInternalServerError)
		return
	}
	if ct := http.DetectContentType(buf[:n]); !isRasterImage(ct) {
		http.NotFound(w, r)
	} else if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "failed to read avatar", http.StatusInternalServerError)
	} else {
		w.Header().Set("Content-Type", ct)
		http.ServeContent(w, r, "avatar", info.ModTime(), file)
	}
}
