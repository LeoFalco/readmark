package bridge

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"path/filepath"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/store"
	"github.com/LeoFalco/whatsapp-mcp/packages/whatsapp"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// SendRequest is a text message. ReplyTo is the ID of a stored message to quote; Mentions are
// phone numbers or JIDs, each of which the text must name as "@<number>".
type SendRequest struct {
	Recipient string
	Message   string
	ReplyTo   string
	Mentions  []string
}

// SendMessage sends a text message and stores it.
func (s *Service) SendMessage(ctx context.Context, tenantID uuid.UUID, req SendRequest) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	to, err := whatsapp.ToJID(req.Recipient)
	if err != nil {
		return "", fmt.Errorf("invalid recipient: %w", err)
	}
	msg := &waE2E.Message{Conversation: proto.String(req.Message)}
	if req.ReplyTo != "" || len(req.Mentions) > 0 {
		info, err := ss.contextInfo(ctx, req.ReplyTo, req.Mentions)
		if err != nil {
			return "", err
		}
		msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(req.Message), ContextInfo: info}}
	}
	return ss.deliver(ctx, req.Recipient, to, msg)
}

func (ss *session) contextInfo(ctx context.Context, replyTo string, mentions []string) (*waE2E.ContextInfo, error) {
	info := &waE2E.ContextInfo{}
	for _, m := range mentions {
		jid, err := whatsapp.ToJID(m)
		if err != nil {
			return nil, fmt.Errorf("invalid mention %q: %w", m, err)
		}
		info.MentionedJID = append(info.MentionedJID, jid.String())
	}
	if replyTo == "" {
		return info, nil
	}
	quoted, err := ss.store.FindMessage(ctx, ss.tenant, replyTo, "")
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("message to reply not found: %s", replyTo)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load message to reply %s: %w", replyTo, err)
	}
	info.StanzaID = proto.String(replyTo)
	info.Participant = proto.String(senderJID(ctx, ss.wa, quoted.Sender, quoted.IsFromMe).String())
	info.QuotedMessage = &waE2E.Message{Conversation: proto.String(quoted.Content)}
	return info, nil
}

func (ss *session) deliver(ctx context.Context, recipient string, to types.JID, msg *waE2E.Message) (string, error) {
	resp, err := ss.wa.SendMessage(ctx, to, msg)
	if err != nil {
		return "", ss.explain(fmt.Errorf("error sending message: %w", err))
	}
	ss.storeSent(ctx, to, resp, msg)
	return fmt.Sprintf("Message sent to %s (ID: %s)", recipient, resp.ID), nil
}

// storeSent stores a message the hub sent. The sending device gets no copy of its own message, so
// without this it could not be listed, edited or deleted later.
func (ss *session) storeSent(ctx context.Context, chat types.JID, resp whatsmeow.SendResponse, msg *waE2E.Message) {
	sent, _ := newStoredMessage(resp.ID, chat.String(), ownJID(ss.wa).User, resp.Timestamp, true, msg)
	if err := ss.store.StoreChat(ctx, ss.tenant, store.Chat{JID: chat.String(), Name: ss.chatName(ctx, chat, ""), LastMessageTime: resp.Timestamp}); err != nil {
		ss.log.Warn("store chat of sent message", "tenant", ss.tenant, "err", err)
	} else if err := ss.store.StoreMessage(ctx, ss.tenant, sent); err != nil {
		ss.log.Warn("store sent message", "tenant", ss.tenant, "message", resp.ID, "err", err)
	}
}

// fileMedia is how a file is sent, by its extension. Any other extension is sent as a document.
var fileMedia = map[string]struct {
	kind whatsmeow.MediaType
	mime string
}{
	"jpg":  {whatsmeow.MediaImage, "image/jpeg"},
	"jpeg": {whatsmeow.MediaImage, "image/jpeg"},
	"png":  {whatsmeow.MediaImage, "image/png"},
	"gif":  {whatsmeow.MediaImage, "image/gif"},
	"webp": {whatsmeow.MediaImage, "image/webp"},
	"ogg":  {whatsmeow.MediaAudio, "audio/ogg; codecs=opus"},
	"opus": {whatsmeow.MediaAudio, "audio/ogg; codecs=opus"},
	"mp4":  {whatsmeow.MediaVideo, "video/mp4"},
	"avi":  {whatsmeow.MediaVideo, "video/avi"},
	"mov":  {whatsmeow.MediaVideo, "video/quicktime"},
}

func mediaForName(name string) (whatsmeow.MediaType, string) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if m, ok := fileMedia[ext]; ok {
		return m.kind, m.mime
	}
	if t := mime.TypeByExtension("." + ext); t != "" && ext != "" {
		return whatsmeow.MediaDocument, t
	}
	return whatsmeow.MediaDocument, "application/octet-stream"
}

var mediaTypes = map[string]whatsmeow.MediaType{
	"image":    whatsmeow.MediaImage,
	"video":    whatsmeow.MediaVideo,
	"audio":    whatsmeow.MediaAudio,
	"document": whatsmeow.MediaDocument,
}

// FileRequest is a file to send. Its kind (image, video, voice note for Ogg Opus, otherwise
// document) comes from the extension of Filename.
type FileRequest struct {
	Recipient string
	Filename  string
	Data      []byte
	Caption   string
}

// SendFile uploads a file and sends it.
func (s *Service) SendFile(ctx context.Context, tenantID uuid.UUID, req FileRequest) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	to, err := whatsapp.ToJID(req.Recipient)
	if err != nil {
		return "", fmt.Errorf("invalid recipient: %w", err)
	}
	kind, mimeType := mediaForName(req.Filename)
	msg, err := ss.buildMediaMessage(ctx, req.Data, kind, mimeType, filepath.Base(req.Filename), req.Caption)
	if err != nil {
		return "", err
	}
	return ss.deliver(ctx, req.Recipient, to, msg)
}

// buildMediaMessage uploads data and builds a message of the given kind, with the caption and,
// for a document, the title.
func (ss *session) buildMediaMessage(ctx context.Context, data []byte, kind whatsmeow.MediaType, mimeType, title, caption string) (*waE2E.Message, error) {
	switch {
	case len(data) == 0:
		return nil, errors.New("the file is empty")
	case len(data) > MaxFileSize:
		return nil, fmt.Errorf("file too large: %d bytes (at most %d)", len(data), MaxFileSize)
	}
	var seconds uint32
	var waveform []byte
	if kind == whatsmeow.MediaAudio {
		var err error
		if seconds, waveform, err = analyzeOggOpus(data); err != nil {
			return nil, fmt.Errorf("audio must be Ogg Opus: %w", err)
		}
	}
	resp, err := ss.wa.Upload(ctx, data, kind)
	if err != nil {
		return nil, ss.explain(fmt.Errorf("error uploading media: %w", err))
	}
	switch kind {
	case whatsmeow.MediaImage:
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Caption: proto.String(caption), Mimetype: proto.String(mimeType),
			URL: &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
		}}, nil
	case whatsmeow.MediaAudio:
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			Mimetype: proto.String(mimeType),
			URL:      &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
			Seconds: proto.Uint32(seconds), PTT: proto.Bool(true), Waveform: waveform,
		}}, nil
	case whatsmeow.MediaVideo:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Caption: proto.String(caption), Mimetype: proto.String(mimeType),
			URL: &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
		}}, nil
	}
	return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		Title: proto.String(title), FileName: proto.String(title), Caption: proto.String(caption), Mimetype: proto.String(mimeType),
		URL: &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
		FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
	}}, nil
}

// contextInfoField points at the ContextInfo of the content types the hub stores and can forward.
func contextInfoField(msg *waE2E.Message) **waE2E.ContextInfo {
	switch {
	case msg == nil:
		return nil
	case msg.ExtendedTextMessage != nil:
		return &msg.ExtendedTextMessage.ContextInfo
	case msg.ImageMessage != nil:
		return &msg.ImageMessage.ContextInfo
	case msg.VideoMessage != nil:
		return &msg.VideoMessage.ContextInfo
	case msg.AudioMessage != nil:
		return &msg.AudioMessage.ContextInfo
	case msg.DocumentMessage != nil:
		return &msg.DocumentMessage.ContextInfo
	}
	return nil
}

// forwardingScore is how many times the message was already forwarded.
func forwardingScore(msg *waE2E.Message) uint32 {
	if f := contextInfoField(msg); f != nil {
		return (*f).GetForwardingScore()
	}
	return 0
}

func (ss *session) storedInChat(ctx context.Context, chatJID, messageID string) (store.Message, types.JID, error) {
	chat, err := whatsapp.ParseChatJID(chatJID)
	if err != nil {
		return store.Message{}, chat, fmt.Errorf("invalid chat_jid: %w", err)
	}
	m, err := ss.store.GetMessage(ctx, ss.tenant, chatJID, messageID)
	if errors.Is(err, store.ErrNotFound) {
		return m, chat, fmt.Errorf("message not found: %s", messageID)
	}
	if err != nil {
		return m, chat, fmt.Errorf("failed to load message %s: %w", messageID, err)
	}
	return m, chat, nil
}

// Forward sends a stored message to recipient with WhatsApp's "Forwarded" label. Media is
// downloaded and uploaded again.
func (s *Service) Forward(ctx context.Context, tenantID uuid.UUID, chatJID, messageID, recipient string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	to, err := whatsapp.ToJID(recipient)
	if err != nil {
		return "", fmt.Errorf("invalid recipient: %w", err)
	}
	original, _, err := ss.storedInChat(ctx, chatJID, messageID)
	if err != nil {
		return "", err
	}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(original.Content)}}
	if original.MediaType != "" {
		data, err := ss.download(ctx, original)
		if err != nil {
			return "", fmt.Errorf("error downloading media to forward: %w", err)
		}
		_, mimeType := mediaForName(original.Filename)
		if msg, err = ss.buildMediaMessage(ctx, data, mediaTypes[original.MediaType], mimeType, original.Filename, original.Content); err != nil {
			return "", err
		}
	}
	*contextInfoField(msg) = &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(original.ForwardingScore + 1)}
	resp, err := ss.wa.SendMessage(ctx, to, msg)
	if err != nil {
		return "", ss.explain(fmt.Errorf("error sending message: %w", err))
	}
	ss.storeSent(ctx, to, resp, msg)
	return fmt.Sprintf("Message forwarded to %s", recipient), nil
}

// React reacts to a stored message; an empty emoji removes the reaction.
func (s *Service) React(ctx context.Context, tenantID uuid.UUID, chatJID, messageID, emoji string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	m, chat, err := ss.storedInChat(ctx, chatJID, messageID)
	if err != nil {
		return "", err
	}
	msg := ss.wa.BuildReaction(chat, senderJID(ctx, ss.wa, m.Sender, m.IsFromMe), messageID, emoji)
	if _, err := ss.wa.SendMessage(ctx, chat, msg); err != nil {
		return "", ss.explain(fmt.Errorf("error sending reaction: %w", err))
	}
	return "reaction sent", nil
}

// ownMessage loads a stored message for an edit or a delete for everyone, which WhatsApp applies
// only from the author.
func (ss *session) ownMessage(ctx context.Context, chatJID, messageID string) (store.Message, types.JID, error) {
	m, chat, err := ss.storedInChat(ctx, chatJID, messageID)
	switch {
	case err != nil:
		return m, chat, err
	case !m.IsFromMe:
		return m, chat, errors.New("only your own messages can be edited or deleted")
	case m.DeletedAt != nil:
		return m, chat, errors.New("message was already deleted")
	}
	return m, chat, nil
}

// Edit replaces the text of a text message the owner sent within EditWindow.
func (s *Service) Edit(ctx context.Context, tenantID uuid.UUID, chatJID, messageID, text string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	m, chat, err := ss.ownMessage(ctx, chatJID, messageID)
	switch {
	case err != nil:
		return "", err
	case m.MediaType != "":
		return "", errors.New("only text messages can be edited")
	case time.Since(m.Timestamp) > EditWindow:
		return "", fmt.Errorf("message is older than %.0f minutes and can no longer be edited", EditWindow.Minutes())
	}
	edit := ss.wa.BuildEdit(chat, messageID, &waE2E.Message{Conversation: proto.String(text)})
	if _, err := ss.wa.SendMessage(ctx, chat, edit); err != nil {
		return "", ss.explain(fmt.Errorf("error sending edit: %w", err))
	}
	if _, err := ss.store.ApplyEdit(ctx, ss.tenant, []string{chatJID}, messageID, store.Author{FromMe: true}, text, time.Now()); err != nil {
		return "", fmt.Errorf("edited on WhatsApp but failed to save the new text: %w", err)
	}
	return "message edited", nil
}

// Delete deletes for everyone a message the owner sent within DeleteWindow.
func (s *Service) Delete(ctx context.Context, tenantID uuid.UUID, chatJID, messageID string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	m, chat, err := ss.ownMessage(ctx, chatJID, messageID)
	switch {
	case err != nil:
		return "", err
	case time.Since(m.Timestamp) > DeleteWindow:
		// The other phones ignore a later revoke, so sending it would only erase the local copy.
		return "", fmt.Errorf("message is older than %.0f hours and can no longer be deleted for everyone", DeleteWindow.Hours())
	}
	if _, err := ss.wa.SendMessage(ctx, chat, ss.wa.BuildRevoke(chat, types.EmptyJID, messageID)); err != nil {
		return "", ss.explain(fmt.Errorf("error sending delete: %w", err))
	}
	if _, err := ss.store.ApplyRevoke(ctx, ss.tenant, []string{chatJID}, messageID, store.Author{FromMe: true}, time.Now()); err != nil {
		return "", fmt.Errorf("deleted on WhatsApp but failed to save the deletion: %w", err)
	}
	return "message deleted", nil
}

// MarkRead sends read receipts for the chat's unread incoming messages (the senders see the blue
// ticks) and moves the chat's read state up to the newest of them.
func (s *Service) MarkRead(ctx context.Context, tenantID uuid.UUID, chatJID string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	chat, err := whatsapp.ParseChatJID(chatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	unread, err := ss.store.UnreadMessages(ctx, tenantID, chatJID)
	if err != nil {
		return "", fmt.Errorf("database error: %w", err)
	}
	bySender := map[string][]types.MessageID{}
	var senders []string
	var newest time.Time
	for _, m := range unread {
		if _, ok := bySender[m.Sender]; !ok {
			senders = append(senders, m.Sender)
		}
		bySender[m.Sender] = append(bySender[m.Sender], m.ID)
		if m.Timestamp.After(newest) {
			newest = m.Timestamp
		}
	}
	for _, sender := range senders {
		// In a group the receipt needs the sender.
		receiptSender := types.EmptyJID
		if chat.Server == types.GroupServer {
			receiptSender = senderJID(ctx, ss.wa, sender, false)
		}
		if err := ss.wa.MarkRead(ctx, bySender[sender], time.Now(), chat, receiptSender); err != nil {
			return "", ss.explain(fmt.Errorf("error marking as read: %w", err))
		}
	}
	if len(unread) > 0 {
		// Up to the newest message marked, not now, so a message arriving meanwhile stays unread.
		if err := ss.store.MarkChatRead(ctx, tenantID, chatJID, newest); err != nil {
			return "", fmt.Errorf("marked %d message(s) on WhatsApp but failed to save read state: %w", len(unread), err)
		}
	}
	return fmt.Sprintf("%d message(s) marked as read", len(unread)), nil
}

// Media is a downloaded file.
type Media struct {
	Data      []byte
	MediaType string
	Filename  string
	Mimetype  string
}

// DownloadMedia downloads the media of a stored message. When the CDN URL expired, it asks the
// phone to upload the file again.
func (s *Service) DownloadMedia(ctx context.Context, tenantID uuid.UUID, chatJID, messageID string) (Media, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return Media{}, err
	}
	m, _, err := ss.storedInChat(ctx, chatJID, messageID)
	if err != nil {
		return Media{}, err
	}
	data, err := ss.download(ctx, m)
	if err != nil {
		return Media{}, err
	}
	_, mimeType := mediaForName(m.Filename)
	switch m.MediaType {
	case "image":
		mimeType = "image/jpeg"
	case "audio":
		mimeType = "audio/ogg"
	case "video":
		mimeType = "video/mp4"
	}
	return Media{Data: data, MediaType: m.MediaType, Filename: m.Filename, Mimetype: mimeType}, nil
}

// downloadable implements whatsmeow.DownloadableMessage for a stored message.
type downloadable struct{ store.Message }

func (d downloadable) GetDirectPath() string             { return directPathFromURL(d.URL) }
func (d downloadable) GetURL() string                    { return d.URL }
func (d downloadable) GetMediaKey() []byte               { return d.MediaKey }
func (d downloadable) GetFileLength() uint64             { return d.FileLength }
func (d downloadable) GetFileSHA256() []byte             { return d.FileSHA256 }
func (d downloadable) GetFileEncSHA256() []byte          { return d.FileEncSHA256 }
func (d downloadable) GetMediaType() whatsmeow.MediaType { return mediaTypes[d.MediaType] }

// directPathFromURL recovers the direct path from a CDN URL. The query stays: whatsmeow appends
// "&hash=..." to the direct path, and the CDN checks oh and oe.
func directPathFromURL(url string) string {
	_, pathPart, ok := strings.Cut(url, ".net/")
	if !ok {
		return url
	}
	return "/" + pathPart
}

func (ss *session) download(ctx context.Context, m store.Message) ([]byte, error) {
	switch {
	case m.MediaType == "":
		return nil, errors.New("not a media message")
	case m.DeletedAt != nil:
		return nil, errors.New("the message was deleted")
	case m.URL == "" || len(m.MediaKey) == 0 || len(m.FileSHA256) == 0 || len(m.FileEncSHA256) == 0 || m.FileLength == 0:
		return nil, errors.New("incomplete media information for download")
	case m.FileLength > MaxFileSize:
		return nil, fmt.Errorf("file too large: %d bytes (at most %d)", m.FileLength, MaxFileSize)
	}
	data, err := ss.wa.Download(ctx, downloadable{m})
	if errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
		// The CDN URL expired.
		data, err = ss.retryMediaDownload(ctx, m)
	}
	if err != nil {
		return nil, ss.explain(fmt.Errorf("failed to download media: %w", err))
	}
	return data, nil
}

// retryMediaDownload asks the phone to upload the media again, waits for the notification, stores
// the new path and downloads again.
func (ss *session) retryMediaDownload(ctx context.Context, m store.Message) ([]byte, error) {
	chat, err := types.ParseJID(m.ChatJID)
	if err != nil {
		return nil, fmt.Errorf("invalid chat JID: %w", err)
	}
	info := &types.MessageInfo{ID: m.ID, MessageSource: types.MessageSource{
		Chat: chat, Sender: senderJID(ctx, ss.wa, m.Sender, m.IsFromMe), IsFromMe: m.IsFromMe, IsGroup: chat.Server == types.GroupServer,
	}}
	ch := make(chan *events.MediaRetry, 1)
	ss.st.mediaRetryWaiters.Store(m.ID, ch)
	defer ss.st.mediaRetryWaiters.Delete(m.ID)

	waitCtx, cancel := context.WithTimeout(ctx, ss.mediaRetryTimeout)
	defer cancel()
	if err := ss.wa.SendMediaRetryReceipt(waitCtx, info, m.MediaKey); err != nil {
		return nil, fmt.Errorf("failed to send media retry receipt: %w", err)
	}
	var evt *events.MediaRetry
	select {
	case evt = <-ch:
	case <-waitCtx.Done():
		return nil, fmt.Errorf("phone did not answer media retry within %s (is it online?)", ss.mediaRetryTimeout)
	}
	retry, err := whatsmeow.DecryptMediaRetryNotification(evt, m.MediaKey)
	if err != nil {
		return nil, fmt.Errorf("media retry failed: %w", err)
	}
	if retry.GetResult() != waMmsRetry.MediaRetryNotification_SUCCESS || retry.GetDirectPath() == "" {
		return nil, fmt.Errorf("media retry failed: phone answered %s", retry.GetResult())
	}
	m.URL = "https://mmg.whatsapp.net" + retry.GetDirectPath()
	if err := ss.store.SetMediaURL(ctx, ss.tenant, m.ChatJID, m.ID, m.URL); err != nil {
		ss.log.Warn("store new media path", "tenant", ss.tenant, "message", m.ID, "err", err)
	}
	return ss.wa.Download(ctx, downloadable{m})
}

// RequestHistory asks the phone for up to count messages older than the oldest stored message of
// the chat and waits for the answer, which HandleEvent stores.
func (s *Service) RequestHistory(ctx context.Context, tenantID uuid.UUID, chatJID string, count int) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	chat, err := whatsapp.ParseChatJID(chatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	if count <= 0 {
		count = DefaultHistoryCount
	}
	chatJID = chat.String()
	oldest, err := ss.store.OldestMessage(ctx, tenantID, chatJID)
	if err != nil {
		return "", fmt.Errorf("no stored message in %s to request older ones from: %w", chatJID, err)
	}
	anchor := types.MessageInfo{MessageSource: types.MessageSource{Chat: chat, IsFromMe: oldest.IsFromMe}, ID: oldest.ID, Timestamp: oldest.Timestamp}
	// The phone does not answer requests that name a chat by its LID, so ask by the phone number.
	// The answer then comes under the phone number and is stored under the LID chat.
	if chat.Server == types.HiddenUserServer {
		if pn := ss.wa.Counterpart(ctx, chat); !pn.IsEmpty() {
			anchor.Chat = pn.ToNonAD()
		}
	}

	waiter := &historyWaiter{chatJID: chatJID, done: make(chan struct{}, 1)}
	key := anchor.Chat.String()
	if _, busy := ss.st.historyWaiters.LoadOrStore(key, waiter); busy {
		return "", fmt.Errorf("a history request for %s is already waiting for the phone", chatJID)
	}
	defer ss.st.historyWaiters.Delete(key)

	if _, err := ss.wa.SendPeerMessage(ctx, ss.wa.BuildHistorySyncRequest(&anchor, count)); err != nil {
		return "", ss.explain(fmt.Errorf("error sending history request: %w", err))
	}
	select {
	case <-waiter.done:
	case <-time.After(ss.historyTimeout):
		return fmt.Sprintf("history request sent, but the phone did not answer within %s (it must be online)", ss.historyTimeout), nil
	case <-ctx.Done():
		return "", errors.New("history request canceled before the phone answered")
	}
	older, err := ss.store.CountBefore(ctx, tenantID, chatJID, oldest.Timestamp)
	if err != nil {
		return "", fmt.Errorf("the phone answered, but counting the stored messages failed: %w", err)
	}
	return fmt.Sprintf("%d older message(s) stored", older), nil
}

var phoneFormatting = strings.NewReplacer("+", "", " ", "", "-", "", "(", "", ")", "")

// CheckNumbers reports, one line per number, whether it is on WhatsApp and the JID WhatsApp
// resolved for it, which can differ from the number given.
func (s *Service) CheckNumbers(ctx context.Context, tenantID uuid.UUID, phones []string) (string, error) {
	ss, err := s.session(tenantID)
	if err != nil {
		return "", err
	}
	queries := make([]string, len(phones))
	for i, phone := range phones {
		digits := phoneFormatting.Replace(phone)
		if digits == "" || strings.Trim(digits, "0123456789") != "" {
			return "", fmt.Errorf("invalid phone number %q: use digits with the country code", phone)
		}
		queries[i] = "+" + digits
	}
	resp, err := ss.wa.IsOnWhatsApp(ctx, queries)
	if err != nil {
		return "", ss.explain(fmt.Errorf("error checking numbers: %w", err))
	}
	byQuery := make(map[string]types.IsOnWhatsAppResponse, len(resp))
	for _, info := range resp {
		byQuery[strings.TrimPrefix(info.Query, "+")] = info
	}
	lines := make([]string, len(queries))
	for i, q := range queries {
		number := q[1:]
		info, ok := byQuery[number]
		if !ok || !info.IsIn {
			lines[i] = number + ": not on WhatsApp"
			continue
		}
		// With LID addressing the JID is the LID, and the phone number JID comes separately.
		jid := info.PhoneNumber
		if jid.IsEmpty() {
			jid = info.JID
		}
		lines[i] = fmt.Sprintf("%s: on WhatsApp as %s", number, jid)
		if v := info.VerifiedName; v != nil && v.Details.GetVerifiedName() != "" {
			lines[i] += fmt.Sprintf(", business %q (verified level: %s)", v.Details.GetVerifiedName(), v.VerifiedLevel)
		}
	}
	return strings.Join(lines, "\n"), nil
}
