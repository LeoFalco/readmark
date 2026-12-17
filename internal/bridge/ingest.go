package bridge

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/sessions"
	"github.com/LeoFalco/hub/internal/store"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// eventTimeout bounds the store writes of one event.
const eventTimeout = 30 * time.Second

// HandleEvent stores what a tenant's WhatsApp event changes. It is the sessions manager's OnEvent.
func (s *Service) HandleEvent(tenantID uuid.UUID, client sessions.Client, evt any) {
	wa, ok := client.(WhatsApp)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	ss := &session{Service: s, tenant: tenantID, wa: wa, st: s.state(tenantID)}

	switch v := evt.(type) {
	case *events.Message:
		ss.handleMessage(ctx, v)
	case *events.HistorySync:
		ss.handleHistorySync(ctx, v)
	case *events.Receipt:
		// A read receipt from the owner means the owner read the chat on the phone or another device.
		if v.IsFromMe && (v.Type == types.ReceiptTypeRead || v.Type == types.ReceiptTypeReadSelf) {
			if err := s.store.MarkChatRead(ctx, tenantID, v.Chat.String(), v.Timestamp); err != nil {
				s.log.Warn("store read receipt", "tenant", tenantID, "err", err)
			}
		}
	case *events.GroupInfo:
		if v.Name != nil {
			if err := s.store.RenameChat(ctx, tenantID, v.JID.String(), v.Name.Name); err != nil {
				s.log.Warn("store group name", "tenant", tenantID, "err", err)
			}
		}
	case *events.Contact:
		action := v.Action
		ss.upsertContact(ctx, store.Contact{JID: v.JID.ToNonAD().String(), FirstName: action.GetFirstName(), FullName: action.GetFullName()})
	case *events.PushName:
		ss.upsertContact(ctx, store.Contact{JID: v.JID.ToNonAD().String(), PushName: v.NewPushName})
	case *events.BusinessName:
		ss.upsertContact(ctx, store.Contact{JID: v.JID.ToNonAD().String(), BusinessName: v.NewBusinessName})
	case *events.MediaRetry:
		if ch, ok := ss.st.mediaRetryWaiters.Load(v.MessageID); ok {
			select {
			case ch.(chan *events.MediaRetry) <- v:
			default:
			}
		}
	case *events.Presence:
		ss.recordPresence(v)
	case *events.LoggedOut:
		s.forget(tenantID)
	}
}

func (ss *session) upsertContact(ctx context.Context, c store.Contact) {
	if c.JID == "" {
		return
	}
	if err := ss.store.UpsertContact(ctx, ss.tenant, c); err != nil {
		ss.log.Warn("store contact", "tenant", ss.tenant, "err", err)
	}
}

func extractTextContent(msg *waE2E.Message) string {
	switch {
	case msg == nil:
		return ""
	case msg.GetConversation() != "":
		return msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		return msg.GetExtendedTextMessage().GetText()
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetCaption()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetCaption()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage().GetCaption()
	}
	return ""
}

// remoteMedia is what the media messages have in common: where the file is and how to decrypt it.
type remoteMedia interface {
	GetURL() string
	GetMediaKey() []byte
	GetFileSHA256() []byte
	GetFileEncSHA256() []byte
	GetFileLength() uint64
}

// mediaFields fills the media columns of m from msg. The file itself is never stored: the URL and
// keys are enough to download it on demand. The name comes from the message time.
func mediaFields(m *store.Message, msg *waE2E.Message) {
	stamp := m.Timestamp.UTC().Format("20060102_150405")
	var media remoteMedia
	switch {
	case msg.GetImageMessage() != nil:
		m.MediaType, m.Filename, media = "image", "image_"+stamp+".jpg", msg.GetImageMessage()
	case msg.GetVideoMessage() != nil:
		m.MediaType, m.Filename, media = "video", "video_"+stamp+".mp4", msg.GetVideoMessage()
	case msg.GetAudioMessage() != nil:
		m.MediaType, m.Filename, media = "audio", "audio_"+stamp+".ogg", msg.GetAudioMessage()
	case msg.GetDocumentMessage() != nil:
		m.MediaType, m.Filename, media = "document", msg.GetDocumentMessage().GetFileName(), msg.GetDocumentMessage()
		if m.Filename == "" {
			m.Filename = "document_" + stamp
		}
	default:
		return
	}
	m.URL, m.MediaKey, m.FileSHA256, m.FileEncSHA256, m.FileLength =
		media.GetURL(), media.GetMediaKey(), media.GetFileSHA256(), media.GetFileEncSHA256(), media.GetFileLength()
}

// newStoredMessage turns a WhatsApp message into a messages row. ok is false when it has neither
// text nor media, which the hub does not keep.
func newStoredMessage(id, chatJID, sender string, timestamp time.Time, isFromMe bool, msg *waE2E.Message) (store.Message, bool) {
	m := store.Message{ID: id, ChatJID: chatJID, Sender: sender, Timestamp: timestamp, IsFromMe: isFromMe,
		Content: extractTextContent(msg), ForwardingScore: forwardingScore(msg)}
	mediaFields(&m, msg)
	return m, m.Content != "" || m.MediaType != ""
}

func (ss *session) handleMessage(ctx context.Context, msg *events.Message) {
	// An edit or a delete changes an existing message: it is not a new one and does not move the
	// chat's last message time.
	if pm := msg.Message.GetProtocolMessage(); pm != nil &&
		(pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT || pm.GetType() == waE2E.ProtocolMessage_REVOKE) {
		ss.applyEditOrRevoke(ctx, msg, pm)
		return
	}

	chatJID := msg.Info.Chat.String()
	if err := ss.store.StoreChat(ctx, ss.tenant, store.Chat{
		JID: chatJID, Name: ss.chatName(ctx, msg.Info.Chat, ""), LastMessageTime: msg.Info.Timestamp,
	}); err != nil {
		ss.log.Warn("store chat", "tenant", ss.tenant, "err", err)
	}
	if !msg.Info.IsFromMe && msg.Info.PushName != "" && msg.Info.Sender.Server == types.DefaultUserServer {
		ss.upsertContact(ctx, store.Contact{JID: msg.Info.Sender.ToNonAD().String(), PushName: msg.Info.PushName})
	}

	if msg.Message.GetPollUpdateMessage() != nil {
		ss.storePollVote(ctx, msg)
		return
	}

	m, ok := newStoredMessage(msg.Info.ID, chatJID, msg.Info.Sender.User, msg.Info.Timestamp, msg.Info.IsFromMe, msg.Message)
	if !ok {
		return
	}
	if err := ss.store.StoreMessage(ctx, ss.tenant, m); err != nil {
		ss.log.Warn("store message", "tenant", ss.tenant, "message", m.ID, "err", err)
	}
}

// applyEditOrRevoke updates the stored message an incoming edit or delete for everyone points to.
// The row may be keyed by phone number or by LID, in the chat and in the sender, so every known
// spelling is matched.
func (ss *session) applyEditOrRevoke(ctx context.Context, msg *events.Message, pm *waE2E.ProtocolMessage) {
	chats := []string{msg.Info.Chat.String()}
	if other := ss.wa.Counterpart(ctx, msg.Info.Chat); !other.IsEmpty() {
		chats = append(chats, other.String())
	}
	by := store.Author{FromMe: msg.Info.IsFromMe}
	for _, jid := range []types.JID{msg.Info.Sender, msg.Info.SenderAlt, ss.wa.Counterpart(ctx, msg.Info.Sender)} {
		if jid.User != "" {
			by.Users = append(by.Users, jid.User)
		}
	}
	at := msg.Info.Timestamp
	if ms := pm.GetTimestampMS(); ms != 0 {
		at = time.UnixMilli(ms)
	}
	target := pm.GetKey().GetID()
	var err error
	if pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT {
		_, err = ss.store.ApplyEdit(ctx, ss.tenant, chats, target, by, extractTextContent(pm.GetEditedMessage()), at)
	} else {
		_, err = ss.store.ApplyRevoke(ctx, ss.tenant, chats, target, by, at)
	}
	if err != nil {
		ss.log.Warn("apply edit or revoke", "tenant", ss.tenant, "message", target, "err", err)
	}
}

// isFallbackName tells a made-up name from a real one, so a real name replaces it when one
// appears: "Group <id>" for a group, a number for a person.
func isFallbackName(name string, jid types.JID) bool {
	if jid.Server == types.GroupServer {
		return name == "" || name == "Group "+jid.User
	}
	return strings.Trim(name, "0123456789") == ""
}

// chatName picks the chat name: the stored one, the group name a history sync carries
// (historyName), the group name from the network, or the contact name, with the number last.
func (ss *session) chatName(ctx context.Context, jid types.JID, historyName string) string {
	if c, err := ss.store.GetChat(ctx, ss.tenant, jid.String()); err == nil && !isFallbackName(c.Name, jid) {
		return c.Name
	}
	if jid.Server != types.GroupServer {
		// Only the address book name, not the push name: a stored push name is not a fallback,
		// so it would stay even after the person is saved as a contact.
		if contact, err := ss.wa.ContactInfo(ctx, jid); err == nil && contact.FullName != "" {
			return contact.FullName
		}
		return jid.User
	}
	name := historyName
	// One network lookup per group per run; events.GroupInfo delivers renames.
	if _, tried := ss.st.groupInfoTried.LoadOrStore(jid.String(), true); name == "" && !tried {
		if info, err := ss.wa.GetGroupInfo(ctx, jid); err == nil {
			name = info.Name
		}
	}
	if name == "" {
		name = "Group " + jid.User
	}
	return name
}

type historyWaiter struct {
	chatJID string // the chat the answer is stored under
	done    chan struct{}
}

// historySender is the stored sender of a history message: the participant in a group, the owner
// for the owner's messages, otherwise the other person in the chat.
func (ss *session) historySender(chat types.JID, msg *waHistorySync.HistorySyncMsg) string {
	key := msg.GetMessage().GetKey()
	if key.GetFromMe() {
		return ownJID(ss.wa).User
	}
	if participant, err := types.ParseJID(key.GetParticipant()); err == nil && participant.User != "" {
		return participant.User
	}
	return chat.User
}

func (ss *session) handleHistorySync(ctx context.Context, hs *events.HistorySync) {
	for _, p := range hs.Data.GetPushnames() {
		if jid, err := types.ParseJID(p.GetID()); err == nil && jid.Server == types.DefaultUserServer && p.GetPushname() != "" {
			ss.upsertContact(ctx, store.Contact{JID: jid.ToNonAD().String(), PushName: p.GetPushname()})
		}
	}

	stored := 0
	var answered []*historyWaiter
	for _, conversation := range hs.Data.GetConversations() {
		if conversation.ID == nil {
			continue
		}
		chatJID := conversation.GetID()
		if hs.Data.GetSyncType() == waHistorySync.HistorySync_ON_DEMAND {
			if w, ok := ss.st.historyWaiters.Load(chatJID); ok {
				waiter := w.(*historyWaiter)
				chatJID = waiter.chatJID
				answered = append(answered, waiter)
			}
		}
		jid, err := types.ParseJID(chatJID)
		if err != nil {
			continue
		}

		// The chat time is the newest message's. The list order is not guaranteed, and a message
		// without a timestamp must not drop the whole conversation.
		var latest uint64
		for _, msg := range conversation.GetMessages() {
			latest = max(latest, msg.GetMessage().GetMessageTimestamp())
		}
		if latest == 0 {
			continue
		}
		historyName := conversation.GetDisplayName()
		if historyName == "" {
			historyName = conversation.GetName()
		}
		if err := ss.store.StoreChat(ctx, ss.tenant, store.Chat{
			JID: chatJID, Name: ss.chatName(ctx, jid, historyName), LastMessageTime: time.Unix(int64(latest), 0),
		}); err != nil {
			ss.log.Warn("store history chat", "tenant", ss.tenant, "err", err)
			continue
		}

		var msgs []store.Message
		for _, msg := range conversation.GetMessages() {
			web := msg.GetMessage()
			ts := web.GetMessageTimestamp()
			if ts == 0 {
				continue
			}
			if m, ok := newStoredMessage(web.GetKey().GetID(), chatJID, ss.historySender(jid, msg),
				time.Unix(int64(ts), 0), web.GetKey().GetFromMe(), web.GetMessage()); ok {
				msgs = append(msgs, m)
			}
		}
		if err := ss.store.StoreMessages(ctx, ss.tenant, msgs); err != nil {
			ss.log.Warn("store history messages", "tenant", ss.tenant, "err", err)
			continue
		}
		stored += len(msgs)
	}

	// Only after the writes, so the waiting request counts the stored messages.
	for _, waiter := range answered {
		select {
		case waiter.done <- struct{}{}:
		default:
		}
	}
	ss.log.Info("history sync stored", "tenant", ss.tenant, "messages", stored)
}

// storePollVote stores the decrypted vote of a poll the hub sent. Each vote carries the full
// selection and replaces the previous one.
func (ss *session) storePollVote(ctx context.Context, msg *events.Message) {
	vote, err := ss.wa.DecryptPollVote(ctx, msg)
	if err != nil {
		ss.log.Warn("decrypt poll vote", "tenant", ss.tenant, "message", msg.Info.ID, "err", err)
		return
	}
	pollID := msg.Message.GetPollUpdateMessage().GetPollCreationMessageKey().GetID()
	poll, err := ss.store.GetPoll(ctx, ss.tenant, pollID, "")
	if err != nil {
		return // not a poll sent through the hub
	}
	var chosen []string
	hashes := whatsmeow.HashPollOptions(poll.Options)
	for _, sel := range vote.GetSelectedOptions() {
		for i, h := range hashes {
			if bytes.Equal(sel, h) {
				chosen = append(chosen, poll.Options[i])
			}
		}
	}
	if _, err := ss.store.StorePollVote(ctx, ss.tenant, store.PollVote{
		PollID: pollID, Voter: msg.Info.Sender.User, VoterAlt: msg.Info.SenderAlt.User, Options: chosen, VotedAt: msg.Info.Timestamp,
	}); err != nil {
		ss.log.Warn("store poll vote", "tenant", ss.tenant, "err", fmt.Errorf("poll %s: %w", pollID, err))
	}
}
