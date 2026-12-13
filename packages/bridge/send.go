package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// connectionProblem explains why nothing can be sent now, or returns nil when the bridge is connected.
func connectionProblem(client *bridgeClient) error {
	switch {
	case client.Store.ID == nil:
		return errors.New("the WhatsApp session was logged out: the QR code must be scanned again")
	case !client.IsConnected():
		return errors.New("not connected to WhatsApp right now (reconnecting)")
	}
	return nil
}

// buildContextInfo builds the quote (replyTo) and the mentions of a text message.
func buildContextInfo(client *bridgeClient, messageStore *MessageStore, replyTo string, mentions []string) (*waE2E.ContextInfo, error) {
	info := &waE2E.ContextInfo{}
	for _, m := range mentions {
		jid, err := toJID(m)
		if err != nil {
			return nil, fmt.Errorf("invalid mention %q: %w", m, err)
		}
		info.MentionedJID = append(info.MentionedJID, jid.String())
	}
	if replyTo == "" {
		return info, nil
	}

	quoted, err := messageStore.MessageByID(replyTo)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("message to reply not found: %s", replyTo)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load message to reply %s: %w", replyTo, err)
	}

	info.StanzaID = proto.String(replyTo)
	info.Participant = proto.String(senderJID(client, quoted.Sender, quoted.IsFromMe).String())
	info.QuotedMessage = &waE2E.Message{Conversation: proto.String(quoted.Content)}
	return info, nil
}

// The largest file WhatsApp accepts (documents). It also stops a read of /dev/zero from exhausting memory.
const maxMediaSize = 2 << 30

// readMediaFile reads a file to send. The path comes from the model, which an incoming message can
// manipulate. So it refuses the files at the root of store/ (session keys, token, databases) and any
// path with a hidden component (~/.ssh, ~/.aws, .env), and it resolves symbolic links before the check.
func readMediaFile(path string) ([]byte, error) {
	real, err := resolvePath(path)
	if err != nil {
		return nil, err
	}
	if store, err := resolvePath("store"); err == nil {
		// The databases and the token are at the root of store/. Downloaded media, in subdirectories, can be sent again.
		if rel, err := filepath.Rel(store, real); err == nil && filepath.IsLocal(rel) && filepath.Dir(rel) == "." {
			return nil, errors.New("bridge database and token files cannot be sent")
		}
	}
	for _, part := range strings.Split(real, string(filepath.Separator)) {
		if strings.HasPrefix(part, ".") {
			return nil, fmt.Errorf("hidden path component %q cannot be sent", part)
		}
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxMediaSize {
		return nil, fmt.Errorf("file too large: %d bytes", info.Size())
	}
	return os.ReadFile(real)
}

// resolvePath returns the absolute path without symbolic links (on macOS, /var points to /private/var).
func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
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
	"mp4":  {whatsmeow.MediaVideo, "video/mp4"},
	"avi":  {whatsmeow.MediaVideo, "video/avi"},
	"mov":  {whatsmeow.MediaVideo, "video/quicktime"},
}

// mediaForPath returns the kind and mimetype a file is sent with, by its extension.
func mediaForPath(path string) (whatsmeow.MediaType, string) {
	if m, ok := fileMedia[strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))]; ok {
		return m.kind, m.mime
	}
	return whatsmeow.MediaDocument, "application/octet-stream"
}

// buildMediaMessage uploads the file and builds a message of the given kind, with the caption and,
// for a document, the title.
func buildMediaMessage(ctx context.Context, client *bridgeClient, caption, path string, kind whatsmeow.MediaType, title string) (*waE2E.Message, error) {
	data, err := readMediaFile(path)
	if err != nil {
		return nil, fmt.Errorf("error reading media file: %v", err)
	}
	_, mime := mediaForPath(path)

	resp, err := client.Upload(ctx, data, kind)
	if err != nil {
		return nil, fmt.Errorf("error uploading media: %v", err)
	}

	switch kind {
	case whatsmeow.MediaImage:
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Caption: proto.String(caption), Mimetype: proto.String(mime),
			URL: &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
		}}, nil
	case whatsmeow.MediaAudio:
		seconds, waveform, err := analyzeOggOpus(data)
		if err != nil {
			return nil, fmt.Errorf("failed to analyze Ogg Opus file: %v", err)
		}
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			Mimetype: proto.String(mime),
			URL:      &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
			Seconds: proto.Uint32(seconds), PTT: proto.Bool(true), Waveform: waveform,
		}}, nil
	case whatsmeow.MediaVideo:
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Caption: proto.String(caption), Mimetype: proto.String(mime),
			URL: &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
		}}, nil
	}
	return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		Title: proto.String(title), Caption: proto.String(caption), Mimetype: proto.String(mime),
		URL: &resp.URL, DirectPath: &resp.DirectPath, MediaKey: resp.MediaKey,
		FileEncSHA256: resp.FileEncSHA256, FileSHA256: resp.FileSHA256, FileLength: &resp.FileLength,
	}}, nil
}

type sendRequest struct {
	Recipient string `json:"recipient"`
	Message   string `json:"message"`
	MediaPath string `json:"media_path,omitempty"`
	// ID of a message stored in messages.db, to reply with a quote.
	ReplyTo string `json:"reply_to,omitempty"`
	// Phone numbers or JIDs to mention. The text must contain "@<number>" for the mention to show.
	Mentions []string `json:"mentions,omitempty"`
}

func sendMessage(ctx context.Context, client *bridgeClient, messageStore *MessageStore, req sendRequest) (string, error) {
	if err := connectionProblem(client); err != nil {
		return "", err
	}
	recipientJID, err := toJID(req.Recipient)
	if err != nil {
		return "", fmt.Errorf("error parsing JID: %v", err)
	}

	msg := &waE2E.Message{}
	switch {
	case req.MediaPath != "":
		kind, _ := mediaForPath(req.MediaPath)
		if msg, err = buildMediaMessage(ctx, client, req.Message, req.MediaPath, kind, filepath.Base(req.MediaPath)); err != nil {
			return "", err
		}
	case req.ReplyTo != "" || len(req.Mentions) > 0:
		// shortcut: quotes and mentions only on text messages; media has no ContextInfo until someone needs it.
		ctxInfo, err := buildContextInfo(client, messageStore, req.ReplyTo, req.Mentions)
		if err != nil {
			return "", err
		}
		msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: proto.String(req.Message), ContextInfo: ctxInfo}
	default:
		msg.Conversation = proto.String(req.Message)
	}

	resp, err := client.SendMessage(ctx, recipientJID, msg)
	if err != nil {
		return "", fmt.Errorf("error sending message: %v", err)
	}
	appLog.Infof("Sent %s to %s", resp.ID, req.Recipient)
	storeSent(client, messageStore, recipientJID, resp, msg)
	return fmt.Sprintf("Message sent to %s (ID: %s)", req.Recipient, resp.ID), nil
}

// storeSent stores a message the bridge sent. The sending device gets no copy of its own message, so
// without this it could not be listed, edited or deleted later.
func storeSent(client *bridgeClient, messageStore *MessageStore, chat types.JID, resp whatsmeow.SendResponse, msg *waE2E.Message) {
	sent, _ := newStoredMessage(resp.ID, chat.String(), senderJID(client, "", true).User, resp.Timestamp, true, msg)
	if err := messageStore.StoreChat(chat.String(), chatName(client, messageStore, chat, ""), resp.Timestamp); err != nil {
		appLog.Warnf("Failed to store chat of sent message %s: %v", resp.ID, err)
	} else if err := putMessage(messageStore.db, sent); err != nil {
		appLog.Warnf("Failed to store sent message %s: %v", resp.ID, err)
	}
}

// contextInfoField points at the ContextInfo of the content types the bridge stores and can forward.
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

// forwardingScore is how many times the message was already forwarded. WhatsApp labels it "Forwarded many times" from 5.
func forwardingScore(msg *waE2E.Message) uint32 {
	if f := contextInfoField(msg); f != nil {
		return (*f).GetForwardingScore()
	}
	return 0
}

type forwardRequest struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
	Recipient string `json:"recipient"`
}

// forwardMessage sends a stored message to recipient with WhatsApp's "Forwarded" label. Media is downloaded
// and uploaded again: the store lacks the mimetype, duration and dimensions a reused upload needs, and the
// download asks the phone for a new copy when the stored one expired.
func forwardMessage(ctx context.Context, client *bridgeClient, messageStore *MessageStore, req forwardRequest) (string, error) {
	if err := connectionProblem(client); err != nil {
		return "", err
	}
	recipientJID, err := toJID(req.Recipient)
	if err != nil {
		return "", fmt.Errorf("error parsing JID: %v", err)
	}

	original, err := messageStore.Message(req.ChatJID, req.MessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("message to forward not found: %s", req.MessageID)
	}
	if err != nil {
		return "", fmt.Errorf("failed to load message to forward %s: %v", req.MessageID, err)
	}

	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(original.Content)}}
	if original.Type != "" {
		path, err := downloadMedia(ctx, client, messageStore, downloadRequest{MessageID: req.MessageID, ChatJID: req.ChatJID})
		if err != nil {
			return "", fmt.Errorf("error downloading media to forward: %v", err)
		}
		// The stored kind and name, not the downloaded copy's: its name starts with the message ID.
		if msg, err = buildMediaMessage(ctx, client, original.Content, path, mediaTypes[original.Type], original.Filename); err != nil {
			return "", err
		}
	}
	*contextInfoField(msg) = &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(original.ForwardingScore + 1)}

	resp, err := client.SendMessage(ctx, recipientJID, msg)
	if err != nil {
		return "", fmt.Errorf("error sending message: %v", err)
	}
	appLog.Infof("Forwarded %s to %s", req.MessageID, req.Recipient)
	storeSent(client, messageStore, recipientJID, resp, msg)
	return fmt.Sprintf("Message forwarded to %s", req.Recipient), nil
}
