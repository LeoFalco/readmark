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

// toJID aceita um JID completo ou só o número de telefone.
func toJID(recipient string) (types.JID, error) {
	if strings.Contains(recipient, "@") {
		return types.ParseJID(recipient)
	}
	return types.JID{User: recipient, Server: types.DefaultUserServer}, nil
}

// senderJID devolve o JID completo de um remetente de messages.db, que guarda só o usuário:
// o servidor (@lid ou número) sai do mapa da sessão.
func senderJID(client *whatsmeow.Client, sender string, isFromMe bool) types.JID {
	if isFromMe {
		// Depois de um logout o ID some; o envio que vem depois falha com erro em vez de pânico aqui.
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

// buildContextInfo monta a citação (replyTo) e as menções de uma mensagem de texto.
func buildContextInfo(client *whatsmeow.Client, messageStore *MessageStore, replyTo string, mentions []string) (*waE2E.ContextInfo, error) {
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

// Maior arquivo que o WhatsApp aceita (documentos); também impede ler /dev/zero até estourar a memória.
const maxMediaSize = 2 << 30

// readMediaFile lê um arquivo para envio. O caminho vem do modelo, que pode ter sido induzido por uma
// mensagem recebida: recusa os arquivos da raiz de store/ (chaves da sessão, token, bancos) e qualquer caminho com
// componente oculto (~/.ssh, ~/.aws, .env), resolvendo links simbólicos antes de checar.
func readMediaFile(path string) ([]byte, error) {
	real, err := resolvePath(path)
	if err != nil {
		return nil, err
	}
	if store, err := resolvePath("store"); err == nil {
		// Bancos e token ficam na raiz de store/; as mídias baixadas, em subpastas, podem ser reenviadas.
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

// resolvePath devolve o caminho absoluto sem links simbólicos (no macOS, /var aponta para /private/var).
func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// Function to send a WhatsApp message
func sendWhatsAppMessage(client *whatsmeow.Client, messageStore *MessageStore, recipient string, message string, mediaPath string, replyTo string, mentions []string) (bool, string) {
	if !client.IsConnected() {
		return false, "Not connected to WhatsApp"
	}

	recipientJID, err := toJID(recipient)
	if err != nil {
		return false, fmt.Sprintf("Error parsing JID: %v", err)
	}

	msg := &waE2E.Message{}

	// Check if we have media to send
	if mediaPath != "" {
		mediaData, err := readMediaFile(mediaPath)
		if err != nil {
			return false, fmt.Sprintf("Error reading media file: %v", err)
		}

		// Determine media type and mime type based on file extension
		fileExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(mediaPath), "."))
		var mediaType whatsmeow.MediaType
		var mimeType string

		// Handle different media types
		switch fileExt {
		// Image types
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

		// Audio types
		case "ogg":
			mediaType = whatsmeow.MediaAudio
			mimeType = "audio/ogg; codecs=opus"

		// Video types
		case "mp4":
			mediaType = whatsmeow.MediaVideo
			mimeType = "video/mp4"
		case "avi":
			mediaType = whatsmeow.MediaVideo
			mimeType = "video/avi"
		case "mov":
			mediaType = whatsmeow.MediaVideo
			mimeType = "video/quicktime"

		// Document types (for any other file type)
		default:
			mediaType = whatsmeow.MediaDocument
			mimeType = "application/octet-stream"
		}

		// Upload media to WhatsApp servers
		resp, err := client.Upload(context.Background(), mediaData, mediaType)
		if err != nil {
			return false, fmt.Sprintf("Error uploading media: %v", err)
		}

		// Create the appropriate message type based on media type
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
			// Handle ogg audio files
			var seconds uint32 = 30 // Default fallback
			var waveform []byte = nil

			// Try to analyze the ogg file
			if strings.Contains(mimeType, "ogg") {
				analyzedSeconds, analyzedWaveform, err := analyzeOggOpus(mediaData)
				if err == nil {
					seconds = analyzedSeconds
					waveform = analyzedWaveform
				} else {
					return false, fmt.Sprintf("Failed to analyze Ogg Opus file: %v", err)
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
				Title:         proto.String(filepath.Base(mediaPath)),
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
	} else if replyTo != "" || len(mentions) > 0 {
		// shortcut: citação e menção só em texto; mídia segue sem ContextInfo até alguém precisar.
		ctxInfo, err := buildContextInfo(client, messageStore, replyTo, mentions)
		if err != nil {
			return false, err.Error()
		}
		msg.ExtendedTextMessage = &waE2E.ExtendedTextMessage{Text: proto.String(message), ContextInfo: ctxInfo}
	} else {
		msg.Conversation = proto.String(message)
	}

	// Send message
	_, err = client.SendMessage(context.Background(), recipientJID, msg)

	if err != nil {
		return false, fmt.Sprintf("Error sending message: %v", err)
	}

	return true, fmt.Sprintf("Message sent to %s", recipient)
}
