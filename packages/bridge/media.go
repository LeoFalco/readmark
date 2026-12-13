package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// mediaTypes maps the stored media_type to the whatsmeow kind.
var mediaTypes = map[string]whatsmeow.MediaType{
	"image":    whatsmeow.MediaImage,
	"video":    whatsmeow.MediaVideo,
	"audio":    whatsmeow.MediaAudio,
	"document": whatsmeow.MediaDocument,
}

// mediaInfo implements whatsmeow.DownloadableMessage.
func (m mediaInfo) GetDirectPath() string             { return directPathFromURL(m.URL) }
func (m mediaInfo) GetURL() string                    { return m.URL }
func (m mediaInfo) GetMediaKey() []byte               { return m.MediaKey }
func (m mediaInfo) GetFileLength() uint64             { return m.FileLength }
func (m mediaInfo) GetFileSHA256() []byte             { return m.FileSHA256 }
func (m mediaInfo) GetFileEncSHA256() []byte          { return m.FileEncSHA256 }
func (m mediaInfo) GetMediaType() whatsmeow.MediaType { return mediaTypes[m.Type] }

// directPathFromURL recovers the direct path from a CDN URL such as
// https://mmg.whatsapp.net/v/t62.7118-24/13812002_698058036224062_3424455886509161511_n.enc?ccb=11-4&oh=...
// The query stays: whatsmeow appends "&hash=..." to the direct path, and the CDN checks oh and oe.
func directPathFromURL(url string) string {
	_, pathPart, ok := strings.Cut(url, ".net/")
	if !ok {
		return url
	}
	return "/" + pathPart
}

// mediaFileName builds the local media file name. The ID and the document name come from the sender,
// so filepath.Base stops "../" or "/" from moving the file out of the chat directory.
func mediaFileName(messageID, filename string) string {
	return filepath.Base(messageID + "_" + filename)
}

type downloadRequest struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

// downloadMedia saves the media of a stored message under store/<chat>/ and returns its absolute path.
// A file already downloaded is not fetched again.
func downloadMedia(ctx context.Context, client *bridgeClient, messageStore *MessageStore, req downloadRequest) (string, error) {
	m, err := messageStore.Message(req.ChatJID, req.MessageID)
	if err != nil {
		return "", fmt.Errorf("failed to find message: %w", err)
	}
	if m.Type == "" {
		return "", errors.New("not a media message")
	}

	chatDir := "store/" + strings.ReplaceAll(req.ChatJID, ":", "_")
	if err := os.MkdirAll(chatDir, 0700); err != nil {
		return "", fmt.Errorf("failed to create chat directory: %w", err)
	}
	// The stored name has a resolution of one second, so the ID stops media from the same second overwriting each other.
	localPath, err := filepath.Abs(filepath.Join(chatDir, mediaFileName(req.MessageID, m.Filename)))
	if err != nil {
		return "", fmt.Errorf("failed to get absolute path: %w", err)
	}
	if _, err := os.Stat(localPath); err == nil {
		return localPath, nil
	}

	if m.URL == "" || len(m.MediaKey) == 0 || len(m.FileSHA256) == 0 || len(m.FileEncSHA256) == 0 || m.FileLength == 0 {
		return "", errors.New("incomplete media information for download")
	}

	appLog.Infof("Downloading media for message %s in chat %s", req.MessageID, req.ChatJID)
	data, err := client.Download(ctx, m.mediaInfo)
	if errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
		// The CDN URL expired: ask the phone to upload the media again and download from the new path.
		appLog.Infof("Media URL expired for %s (%v), requesting media retry from phone", req.MessageID, err)
		data, err = retryMediaDownload(ctx, client, messageStore, m)
	}
	if err != nil {
		return "", fmt.Errorf("failed to download media: %w", err)
	}

	// Write to a temporary file and rename it, so a partial file (crash, full disk) never passes the "already downloaded" check above.
	if err := writeFileAtomic(localPath, data); err != nil {
		return "", fmt.Errorf("failed to save media file: %w", err)
	}
	appLog.Infof("Downloaded %s media to %s (%d bytes)", m.Type, localPath, len(data))
	return localPath, nil
}

// writeFileAtomic puts the file at path only after the whole content is on disk.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after a successful rename this fails and has no effect
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// mediaRetryWaiters maps a message ID to the channel that waits for the phone's *events.MediaRetry.
var mediaRetryWaiters sync.Map

// deliverMediaRetry hands the phone's answer to the download waiting for it, if any.
func deliverMediaRetry(evt *events.MediaRetry) {
	if ch, ok := mediaRetryWaiters.Load(evt.MessageID); ok {
		select {
		case ch.(chan *events.MediaRetry) <- evt:
		default:
		}
	}
}

const mediaRetryTimeout = 60 * time.Second

// retryMediaDownload follows the whatsmeow SendMediaRetryReceipt flow: it asks the phone to upload the
// media again, waits for the notification, replaces the stored direct path and downloads again.
func retryMediaDownload(ctx context.Context, client *bridgeClient, messageStore *MessageStore, m storedMessage) ([]byte, error) {
	chat, err := types.ParseJID(m.ChatJID)
	if err != nil {
		return nil, fmt.Errorf("invalid chat JID: %w", err)
	}
	info := &types.MessageInfo{
		ID: m.ID,
		MessageSource: types.MessageSource{
			Chat:     chat,
			Sender:   senderJID(client, m.Sender, m.IsFromMe),
			IsFromMe: m.IsFromMe,
			IsGroup:  chat.Server == types.GroupServer,
		},
	}

	ch := make(chan *events.MediaRetry, 1)
	mediaRetryWaiters.Store(m.ID, ch)
	defer mediaRetryWaiters.Delete(m.ID)

	// The deadline applies only to the phone's answer. The download after it uses the full request ctx.
	waitCtx, cancel := context.WithTimeout(ctx, mediaRetryTimeout)
	defer cancel()
	if err := client.SendMediaRetryReceipt(waitCtx, info, m.MediaKey); err != nil {
		return nil, fmt.Errorf("failed to send media retry receipt: %w", err)
	}

	var evt *events.MediaRetry
	select {
	case evt = <-ch:
	case <-waitCtx.Done():
		return nil, fmt.Errorf("phone did not answer media retry within %s (is it online?)", mediaRetryTimeout)
	}
	retryData, err := whatsmeow.DecryptMediaRetryNotification(evt, m.MediaKey)
	if err != nil {
		return nil, fmt.Errorf("media retry failed: %w", err)
	}
	if retryData.GetResult() != waMmsRetry.MediaRetryNotification_SUCCESS || retryData.GetDirectPath() == "" {
		return nil, fmt.Errorf("media retry failed: phone answered %s", retryData.GetResult())
	}

	m.URL = "https://mmg.whatsapp.net" + retryData.GetDirectPath()
	if _, err := messageStore.db.Exec("UPDATE messages SET url = ? WHERE id = ? AND chat_jid = ?", m.URL, m.ID, m.ChatJID); err != nil {
		appLog.Warnf("Failed to store new media path for %s: %v", m.ID, err)
	}
	return client.Download(ctx, m.mediaInfo)
}
