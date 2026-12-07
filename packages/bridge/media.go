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

// MediaDownloader implements the whatsmeow.DownloadableMessage interface
type MediaDownloader struct {
	URL           string
	DirectPath    string
	MediaKey      []byte
	FileLength    uint64
	FileSHA256    []byte
	FileEncSHA256 []byte
	MediaType     whatsmeow.MediaType
}

func (d *MediaDownloader) GetDirectPath() string {
	return d.DirectPath
}

func (d *MediaDownloader) GetURL() string {
	return d.URL
}

func (d *MediaDownloader) GetMediaKey() []byte {
	return d.MediaKey
}

func (d *MediaDownloader) GetFileLength() uint64 {
	return d.FileLength
}

func (d *MediaDownloader) GetFileSHA256() []byte {
	return d.FileSHA256
}

func (d *MediaDownloader) GetFileEncSHA256() []byte {
	return d.FileEncSHA256
}

func (d *MediaDownloader) GetMediaType() whatsmeow.MediaType {
	return d.MediaType
}

// mediaFileName builds the local media file name. The ID and the document name come from the sender,
// so filepath.Base stops "../" or "/" from moving the file out of the chat directory.
func mediaFileName(messageID, filename string) string {
	return filepath.Base(messageID + "_" + filename)
}

func downloadMedia(ctx context.Context, client *whatsmeow.Client, messageStore *MessageStore, messageID, chatJID string) (bool, string, string, string, error) {
	var mediaType, filename, url string
	var mediaKey, fileSHA256, fileEncSHA256 []byte
	var fileLength uint64
	var err error

	chatDir := fmt.Sprintf("store/%s", strings.ReplaceAll(chatJID, ":", "_"))
	localPath := ""

	mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength, err = messageStore.GetMediaInfo(messageID, chatJID)

	if err != nil {
		// Try to get basic info if extended info isn't available
		err = messageStore.db.QueryRow(
			"SELECT media_type, filename FROM messages WHERE id = ? AND chat_jid = ?",
			messageID, chatJID,
		).Scan(&mediaType, &filename)

		if err != nil {
			return false, "", "", "", fmt.Errorf("failed to find message: %w", err)
		}
	}

	if mediaType == "" {
		return false, "", "", "", errors.New("not a media message")
	}

	if err := os.MkdirAll(chatDir, 0700); err != nil {
		return false, "", "", "", fmt.Errorf("failed to create chat directory: %w", err)
	}

	// The stored name has a resolution of one second, so the ID stops media from the same second overwriting each other.
	filename = mediaFileName(messageID, filename)
	localPath = fmt.Sprintf("%s/%s", chatDir, filename)

	absPath, err := filepath.Abs(localPath)
	if err != nil {
		return false, "", "", "", fmt.Errorf("failed to get absolute path: %w", err)
	}

	if _, err := os.Stat(localPath); err == nil {
		return true, mediaType, filename, absPath, nil
	}

	// If we don't have all the media info we need, we can't download
	if url == "" || len(mediaKey) == 0 || len(fileSHA256) == 0 || len(fileEncSHA256) == 0 || fileLength == 0 {
		return false, "", "", "", errors.New("incomplete media information for download")
	}

	appLog.Infof("Downloading media for message %s in chat %s", messageID, chatJID)

	directPath := extractDirectPathFromURL(url)

	var waMediaType whatsmeow.MediaType
	switch mediaType {
	case "image":
		waMediaType = whatsmeow.MediaImage
	case "video":
		waMediaType = whatsmeow.MediaVideo
	case "audio":
		waMediaType = whatsmeow.MediaAudio
	case "document":
		waMediaType = whatsmeow.MediaDocument
	default:
		return false, "", "", "", fmt.Errorf("unsupported media type: %s", mediaType)
	}

	downloader := &MediaDownloader{
		URL:           url,
		DirectPath:    directPath,
		MediaKey:      mediaKey,
		FileLength:    fileLength,
		FileSHA256:    fileSHA256,
		FileEncSHA256: fileEncSHA256,
		MediaType:     waMediaType,
	}

	mediaData, err := client.Download(ctx, downloader)
	if errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
		// The CDN URL expired: ask the phone to upload the media again and download from the new path.
		appLog.Infof("Media URL expired for %s (%v), requesting media retry from phone", messageID, err)
		mediaData, err = retryMediaDownload(ctx, client, messageStore, downloader, messageID, chatJID)
	}
	if err != nil {
		return false, "", "", "", fmt.Errorf("failed to download media: %w", err)
	}

	// Write to a temporary file and rename it, so a partial file (crash, full disk) never passes the "already downloaded" check above.
	if err := writeFileAtomic(localPath, mediaData); err != nil {
		return false, "", "", "", fmt.Errorf("failed to save media file: %w", err)
	}

	appLog.Infof("Downloaded %s media to %s (%d bytes)", mediaType, absPath, len(mediaData))
	return true, mediaType, filename, absPath, nil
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

const mediaRetryTimeout = 60 * time.Second

// retryMediaDownload follows the whatsmeow SendMediaRetryReceipt flow: it asks the phone to upload the
// media again, waits for the notification, replaces the stored direct path and downloads again.
func retryMediaDownload(ctx context.Context, client *whatsmeow.Client, messageStore *MessageStore, downloader *MediaDownloader, messageID, chatJID string) ([]byte, error) {
	var sender string
	var isFromMe bool
	if err := messageStore.db.QueryRow(
		"SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?", messageID, chatJID,
	).Scan(&sender, &isFromMe); err != nil {
		return nil, fmt.Errorf("failed to load message for media retry: %w", err)
	}
	chat, err := types.ParseJID(chatJID)
	if err != nil {
		return nil, fmt.Errorf("invalid chat JID: %w", err)
	}
	info := &types.MessageInfo{
		ID: messageID,
		MessageSource: types.MessageSource{
			Chat:     chat,
			Sender:   senderJID(client, sender, isFromMe),
			IsFromMe: isFromMe,
			IsGroup:  chat.Server == types.GroupServer,
		},
	}

	ch := make(chan *events.MediaRetry, 1)
	mediaRetryWaiters.Store(messageID, ch)
	defer mediaRetryWaiters.Delete(messageID)

	// The deadline applies only to the phone's answer. The download after it uses the full request ctx.
	waitCtx, cancel := context.WithTimeout(ctx, mediaRetryTimeout)
	defer cancel()
	if err := client.SendMediaRetryReceipt(waitCtx, info, downloader.MediaKey); err != nil {
		return nil, fmt.Errorf("failed to send media retry receipt: %w", err)
	}

	var evt *events.MediaRetry
	select {
	case evt = <-ch:
	case <-waitCtx.Done():
		return nil, fmt.Errorf("phone did not answer media retry within %s (is it online?)", mediaRetryTimeout)
	}
	retryData, err := whatsmeow.DecryptMediaRetryNotification(evt, downloader.MediaKey)
	if err != nil {
		return nil, fmt.Errorf("media retry failed: %w", err)
	}
	if retryData.GetResult() != waMmsRetry.MediaRetryNotification_SUCCESS || retryData.GetDirectPath() == "" {
		return nil, fmt.Errorf("media retry failed: phone answered %s", retryData.GetResult())
	}

	// The url column needs only the path, because extractDirectPathFromURL recovers the direct path from it.
	newURL := "https://mmg.whatsapp.net" + retryData.GetDirectPath()
	if _, err := messageStore.db.Exec("UPDATE messages SET url = ? WHERE id = ? AND chat_jid = ?", newURL, messageID, chatJID); err != nil {
		appLog.Warnf("Failed to store new media path for %s: %v", messageID, err)
	}
	downloader.URL = newURL
	downloader.DirectPath = retryData.GetDirectPath()
	return client.Download(ctx, downloader)
}

func extractDirectPathFromURL(url string) string {
	// Example URL: https://mmg.whatsapp.net/v/t62.7118-24/13812002_698058036224062_3424455886509161511_n.enc?ccb=11-4&oh=...

	_, pathPart, ok := strings.Cut(url, ".net/")
	if !ok {
		return url
	}
	pathPart, _, _ = strings.Cut(pathPart, "?") // drop the query string
	return "/" + pathPart
}
