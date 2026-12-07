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

// toJID accepts a full JID or only a phone number.
func toJID(recipient string) (types.JID, error) {
	if strings.Contains(recipient, "@") {
		return types.ParseJID(recipient)
	}
	return types.JID{User: recipient, Server: types.DefaultUserServer}, nil
}

// senderJID returns the full JID of a sender from messages.db, which stores only the user part.
// The server (@lid or phone number) comes from the session's LID map.
func senderJID(client *bridgeClient, sender string, isFromMe bool) types.JID {
	if isFromMe {
		// After a logout the ID is nil. The send that follows fails with an error instead of a panic here.
		if id := client.Store.ID; id != nil {
			return id.ToNonAD()
		}
		return types.EmptyJID
	}
	lid := types.JID{User: sender, Server: types.HiddenUserServer}
	if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), lid); err == nil && !pn.IsEmpty() {
		return lid
	}
	return types.JID{User: sender, Server: types.DefaultUserServer}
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

	var sender, content string
	var isFromMe bool
	err := messageStore.db.QueryRow(
		"SELECT sender, content, is_from_me FROM messages WHERE id = ? LIMIT 1", replyTo,
	).Scan(&sender, &content, &isFromMe)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("message to reply not found: %s", replyTo)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load message to reply %s: %w", replyTo, err)
	}

	participant := senderJID(client, sender, isFromMe)

	info.StanzaID = proto.String(replyTo)
	info.Participant = proto.String(participant.String())
	info.QuotedMessage = &waE2E.Message{Conversation: proto.String(content)}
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

// buildMediaMessage uploads the file and builds the message for its type, with the text as caption.
// A docTitle sends the file as a document with that name, whatever its extension.
func buildMediaMessage(client *bridgeClient, message, mediaPath, docTitle string) (*waE2E.Message, error) {
	msg := &waE2E.Message{}
	mediaData, err := readMediaFile(mediaPath)
	if err != nil {
		return nil, fmt.Errorf("error reading media file: %v", err)
	}

	fileExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(mediaPath), "."))
	if docTitle != "" {
		fileExt = "" // the document case below
	} else {
		docTitle = filepath.Base(mediaPath)
	}
	var mediaType whatsmeow.MediaType
	var mimeType string

	switch fileExt {
	// Images
	case "jpg", "jpeg":
		mediaType = whatsmeow.MediaImage
		mimeType = "image/jpeg"
	case "png":
		mediaType = whatsmeow.MediaImage
		mimeType = "image/png"
	case "gif":
		mediaType = whatsmeow.MediaImage
		mimeType = "image/gif"
	case "webp":
		mediaType = whatsmeow.MediaImage
		mimeType = "image/webp"

	// Audio
	case "ogg":
		mediaType = whatsmeow.MediaAudio
		mimeType = "audio/ogg; codecs=opus"

	// Video
	case "mp4":
		mediaType = whatsmeow.MediaVideo
		mimeType = "video/mp4"
	case "avi":
		mediaType = whatsmeow.MediaVideo
		mimeType = "video/avi"
	case "mov":
		mediaType = whatsmeow.MediaVideo
		mimeType = "video/quicktime"

	// Any other extension is sent as a document.
	default:
		mediaType = whatsmeow.MediaDocument
		mimeType = "application/octet-stream"
	}

	resp, err := client.Upload(context.Background(), mediaData, mediaType)
	if err != nil {
		return nil, fmt.Errorf("error uploading media: %v", err)
	}

	switch mediaType {
	case whatsmeow.MediaImage:
		msg.ImageMessage = &waE2E.ImageMessage{
			Caption:       proto.String(message),
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}
	case whatsmeow.MediaAudio:
		var seconds uint32 = 30 // used when the OGG analysis fails
		var waveform []byte = nil

		if strings.Contains(mimeType, "ogg") {
			analyzedSeconds, analyzedWaveform, err := analyzeOggOpus(mediaData)
			if err == nil {
				seconds = analyzedSeconds
				waveform = analyzedWaveform
			} else {
				return nil, fmt.Errorf("failed to analyze Ogg Opus file: %v", err)
			}
		} else {
			appLog.Warnf("Not an Ogg Opus file: %s", mimeType)
		}

		msg.AudioMessage = &waE2E.AudioMessage{
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
			Seconds:       proto.Uint32(seconds),
			PTT:           proto.Bool(true),
			Waveform:      waveform,
		}
	case whatsmeow.MediaVideo:
		msg.VideoMessage = &waE2E.VideoMessage{
			Caption:       proto.String(message),
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}
	case whatsmeow.MediaDocument:
		msg.DocumentMessage = &waE2E.DocumentMessage{
			Title:         proto.String(docTitle),
			Caption:       proto.String(message),
			Mimetype:      proto.String(mimeType),
			URL:           &resp.URL,
			DirectPath:    &resp.DirectPath,
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			FileLength:    &resp.FileLength,
		}
	}
	return msg, nil
}

func sendWhatsAppMessage(client *bridgeClient, messageStore *MessageStore, recipient string, message string, mediaPath string, replyTo string, mentions []string) (bool, string) {
	if !client.IsConnected() {
		return false, "Not connected to WhatsApp"
	}

	recipientJID, err := toJID(recipient)
	if err != nil {
		return false, fmt.Sprintf("Error parsing JID: %v", err)
	}

	msg := &waE2E.Message{}

	if mediaPath != "" {
		msg, err = buildMediaMessage(client, message, mediaPath, "")
		if err != nil {
			return false, err.Error()
		}
	} else if replyTo != "" || len(mentions) > 0 {
		// shortcut: quotes and mentions only on text messages; media has no ContextInfo until someone needs it.
		ctxInfo, err := buildContextInfo(client, messageStore, replyTo, mentions)
		if err != nil {
			return false, err.Error()
		}
		msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: proto.String(message), ContextInfo: ctxInfo}
	} else {
		msg.Conversation = proto.String(message)
	}

	resp, err := client.SendMessage(context.Background(), recipientJID, msg)

	if err != nil {
		return false, fmt.Sprintf("Error sending message: %v", err)
	}

	// The sending device gets no copy of its own message, so it is stored here to be listed, edited and deleted later.
	chatJID := recipientJID.String()
	mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength := extractMediaInfo(msg)
	if err := messageStore.StoreChat(chatJID, GetChatName(client, messageStore, recipientJID, chatJID, nil, "", appLog), resp.Timestamp); err != nil {
		appLog.Warnf("Failed to store chat of sent message %s: %v", resp.ID, err)
	} else if err := messageStore.StoreMessage(resp.ID, chatJID, senderJID(client, "", true).User, extractTextContent(msg), resp.Timestamp, true,
		mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength); err != nil {
		appLog.Warnf("Failed to store sent message %s: %v", resp.ID, err)
	}

	return true, fmt.Sprintf("Message sent to %s (ID: %s)", recipient, resp.ID)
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

// forwardMessage sends a stored message to recipient with WhatsApp's "Forwarded" label. Media is downloaded
// and uploaded again: the store lacks the mimetype, duration and dimensions a reused upload needs, and the
// download asks the phone for a new copy when the stored one expired.
func forwardMessage(ctx context.Context, client *bridgeClient, messageStore *MessageStore, messageID, chatJID, recipient string) (bool, string) {
	if !client.IsConnected() {
		return false, "Not connected to WhatsApp"
	}
	recipientJID, err := toJID(recipient)
	if err != nil {
		return false, fmt.Sprintf("Error parsing JID: %v", err)
	}

	var content, mediaType, filename string
	var score uint32
	err = messageStore.db.QueryRow(
		"SELECT content, media_type, filename, COALESCE(forwarding_score, 0) FROM messages WHERE id = ? AND chat_jid = ?", messageID, chatJID,
	).Scan(&content, &mediaType, &filename, &score)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Sprintf("message to forward not found: %s", messageID)
	}
	if err != nil {
		return false, fmt.Sprintf("failed to load message to forward %s: %v", messageID, err)
	}

	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(content)}}
	if mediaType != "" {
		_, _, _, path, err := downloadMedia(ctx, client, messageStore, messageID, chatJID)
		if err != nil {
			return false, fmt.Sprintf("Error downloading media to forward: %v", err)
		}
		// A document keeps its type and its name: the downloaded copy's name starts with the message ID.
		docTitle := ""
		if mediaType == "document" {
			docTitle = filename
		}
		if msg, err = buildMediaMessage(client, content, path, docTitle); err != nil {
			return false, err.Error()
		}
	}
	*contextInfoField(msg) = &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(score + 1)}

	if _, err := client.SendMessage(ctx, recipientJID, msg); err != nil {
		return false, fmt.Sprintf("Error sending message: %v", err)
	}
	return true, fmt.Sprintf("Message forwarded to %s", recipient)
}
