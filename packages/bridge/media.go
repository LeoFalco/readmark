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

// GetDirectPath implements the DownloadableMessage interface
func (d *MediaDownloader) GetDirectPath() string {
	return d.DirectPath
}

// GetURL implements the DownloadableMessage interface
func (d *MediaDownloader) GetURL() string {
	return d.URL
}

// GetMediaKey implements the DownloadableMessage interface
func (d *MediaDownloader) GetMediaKey() []byte {
	return d.MediaKey
}

// GetFileLength implements the DownloadableMessage interface
func (d *MediaDownloader) GetFileLength() uint64 {
	return d.FileLength
}

// GetFileSHA256 implements the DownloadableMessage interface
func (d *MediaDownloader) GetFileSHA256() []byte {
	return d.FileSHA256
}

// GetFileEncSHA256 implements the DownloadableMessage interface
func (d *MediaDownloader) GetFileEncSHA256() []byte {
	return d.FileEncSHA256
}

// GetMediaType implements the DownloadableMessage interface
func (d *MediaDownloader) GetMediaType() whatsmeow.MediaType {
	return d.MediaType
}

// mediaFileName monta o nome local da mídia. ID e nome do documento vêm do remetente: o Base impede
// que "../" ou "/" tirem o arquivo da pasta do chat.
func mediaFileName(messageID, filename string) string {
	return filepath.Base(messageID + "_" + filename)
}

// Function to download media from a message
func downloadMedia(ctx context.Context, client *whatsmeow.Client, messageStore *MessageStore, messageID, chatJID string) (bool, string, string, string, error) {
	// Query the database for the message
	var mediaType, filename, url string
	var mediaKey, fileSHA256, fileEncSHA256 []byte
	var fileLength uint64
	var err error

	// First, check if we already have this file
	chatDir := fmt.Sprintf("store/%s", strings.ReplaceAll(chatJID, ":", "_"))
	localPath := ""

	// Get media info from the database
	mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength, err = messageStore.GetMediaInfo(messageID, chatJID)

	if err != nil {
		// Try to get basic info if extended info isn't available
		err = messageStore.db.QueryRow(
			"SELECT media_type, filename FROM messages WHERE id = ? AND chat_jid = ?",
			messageID, chatJID,
		).Scan(&mediaType, &filename)

		if err != nil {
			return false, "", "", "", fmt.Errorf("failed to find message: %v", err)
		}
	}

	// Check if this is a media message
	if mediaType == "" {
		return false, "", "", "", fmt.Errorf("not a media message")
	}

	// Create directory for the chat if it doesn't exist
	if err := os.MkdirAll(chatDir, 0700); err != nil {
		return false, "", "", "", fmt.Errorf("failed to create chat directory: %v", err)
	}

	// O nome gravado tem resolução de segundo; o ID evita que mídias do mesmo segundo se sobrescrevam.
	filename = mediaFileName(messageID, filename)
	localPath = fmt.Sprintf("%s/%s", chatDir, filename)

	// Get absolute path
	absPath, err := filepath.Abs(localPath)
	if err != nil {
		return false, "", "", "", fmt.Errorf("failed to get absolute path: %v", err)
	}

	// Check if file already exists
	if _, err := os.Stat(localPath); err == nil {
		// File exists, return it
		return true, mediaType, filename, absPath, nil
	}

	// If we don't have all the media info we need, we can't download
	if url == "" || len(mediaKey) == 0 || len(fileSHA256) == 0 || len(fileEncSHA256) == 0 || fileLength == 0 {
		return false, "", "", "", fmt.Errorf("incomplete media information for download")
	}

	fmt.Printf("Attempting to download media for message %s in chat %s...\n", messageID, chatJID)

	// Extract direct path from URL
	directPath := extractDirectPathFromURL(url)

	// Create a downloader that implements DownloadableMessage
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

	// Download the media using whatsmeow client
	mediaData, err := client.Download(ctx, downloader)
	if errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
		// URL do CDN expirou: pede ao celular que reenvie a mídia e baixa pelo novo caminho.
		fmt.Printf("Media URL expired for %s (%v), requesting media retry from phone...\n", messageID, err)
		mediaData, err = retryMediaDownload(ctx, client, messageStore, downloader, messageID, chatJID)
	}
	if err != nil {
		return false, "", "", "", fmt.Errorf("failed to download media: %v", err)
	}

	// Grava num temporário e renomeia: um arquivo pela metade (queda, disco cheio) nunca vira o "já baixado" acima.
	if err := writeFileAtomic(localPath, mediaData); err != nil {
		return false, "", "", "", fmt.Errorf("failed to save media file: %v", err)
	}

	fmt.Printf("Successfully downloaded %s media to %s (%d bytes)\n", mediaType, absPath, len(mediaData))
	return true, mediaType, filename, absPath, nil
}

// writeFileAtomic grava em path só depois que o conteúdo inteiro está no disco.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // falha depois do rename quando deu certo, sem efeito
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// mediaRetryWaiters liga o ID da mensagem ao canal que espera o *events.MediaRetry do celular.
var mediaRetryWaiters sync.Map

const mediaRetryTimeout = 60 * time.Second

// retryMediaDownload segue o fluxo do SendMediaRetryReceipt do whatsmeow: pede o reenvio ao celular,
// espera a notificação, troca o direct path salvo da mensagem e baixa de novo.
func retryMediaDownload(ctx context.Context, client *whatsmeow.Client, messageStore *MessageStore, downloader *MediaDownloader, messageID, chatJID string) ([]byte, error) {
	var sender string
	var isFromMe bool
	if err := messageStore.db.QueryRow(
		"SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?", messageID, chatJID,
	).Scan(&sender, &isFromMe); err != nil {
		return nil, fmt.Errorf("failed to load message for media retry: %v", err)
	}
	chat, err := types.ParseJID(chatJID)
	if err != nil {
		return nil, fmt.Errorf("invalid chat JID: %v", err)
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

	// O prazo vale só para a resposta do celular; o download que vem depois usa o ctx da requisição inteiro.
	waitCtx, cancel := context.WithTimeout(ctx, mediaRetryTimeout)
	defer cancel()
	if err := client.SendMediaRetryReceipt(waitCtx, info, downloader.MediaKey); err != nil {
		return nil, fmt.Errorf("failed to send media retry receipt: %v", err)
	}

	var evt *events.MediaRetry
	select {
	case evt = <-ch:
	case <-waitCtx.Done():
		return nil, fmt.Errorf("phone did not answer media retry within %s (is it online?)", mediaRetryTimeout)
	}
	retryData, err := whatsmeow.DecryptMediaRetryNotification(evt, downloader.MediaKey)
	if err != nil {
		return nil, fmt.Errorf("media retry failed: %v", err)
	}
	if retryData.GetResult() != waMmsRetry.MediaRetryNotification_SUCCESS || retryData.GetDirectPath() == "" {
		return nil, fmt.Errorf("media retry failed: phone answered %s", retryData.GetResult())
	}

	// A coluna url guarda só o caminho útil: extractDirectPathFromURL recupera o direct path dela.
	newURL := "https://mmg.whatsapp.net" + retryData.GetDirectPath()
	if _, err := messageStore.db.Exec("UPDATE messages SET url = ? WHERE id = ? AND chat_jid = ?", newURL, messageID, chatJID); err != nil {
		fmt.Printf("Failed to store new media path for %s: %v\n", messageID, err)
	}
	downloader.URL = newURL
	downloader.DirectPath = retryData.GetDirectPath()
	return client.Download(ctx, downloader)
}

// Extract direct path from a WhatsApp media URL
func extractDirectPathFromURL(url string) string {
	// The direct path is typically in the URL, we need to extract it
	// Example URL: https://mmg.whatsapp.net/v/t62.7118-24/13812002_698058036224062_3424455886509161511_n.enc?ccb=11-4&oh=...

	// Find the path part after the domain
	parts := strings.SplitN(url, ".net/", 2)
	if len(parts) < 2 {
		return url // Return original URL if parsing fails
	}

	pathPart := parts[1]

	// Remove query parameters
	pathPart = strings.SplitN(pathPart, "?", 2)[0]

	// Create proper direct path format
	return "/" + pathPart
}
