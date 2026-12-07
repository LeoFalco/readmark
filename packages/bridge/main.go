package main

import (
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/mdp/qrterminal"

	"bytes"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// dateLogger implementa o waLog.Logger com data no log (o waLog.Stdout só mostra a hora).
type dateLogger struct {
	module string
	out    *log.Logger
}

func (l dateLogger) logf(level, msg string, args ...any) {
	l.out.Printf("[%s %s] %s", l.module, level, fmt.Sprintf(msg, args...))
}
func (l dateLogger) Warnf(msg string, args ...any)  { l.logf("WARN", msg, args...) }
func (l dateLogger) Errorf(msg string, args ...any) { l.logf("ERROR", msg, args...) }
func (l dateLogger) Infof(msg string, args ...any)  { l.logf("INFO", msg, args...) }
func (l dateLogger) Debugf(msg string, args ...any) {} // mesmo nível INFO de antes
func (l dateLogger) Sub(module string) waLog.Logger {
	return dateLogger{module: l.module + "/" + module, out: l.out}
}

// Database handler for storing message history
type MessageStore struct {
	db *sql.DB
}

// Initialize message store
func NewMessageStore() (*MessageStore, error) {
	// Create directory for database if it doesn't exist
	if err := os.MkdirAll("store", 0700); err != nil {
		return nil, fmt.Errorf("failed to create store directory: %v", err)
	}

	// WAL deixa o servidor MCP ler enquanto a ponte grava; sem ele uma leitura longa travava a escrita
	// além do busy_timeout e a mensagem recebida se perdia.
	db, err := sql.Open("sqlite3", "file:store/messages.db?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=10000")
	if err != nil {
		return nil, fmt.Errorf("failed to open message database: %v", err)
	}

	// Create tables if they don't exist
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS chats (
			jid TEXT PRIMARY KEY,
			name TEXT,
			last_message_time TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS messages (
			id TEXT,
			chat_jid TEXT,
			sender TEXT,
			content TEXT,
			timestamp TIMESTAMP,
			is_from_me BOOLEAN,
			media_type TEXT,
			filename TEXT,
			url TEXT,
			media_key BLOB,
			file_sha256 BLOB,
			file_enc_sha256 BLOB,
			file_length INTEGER,
			PRIMARY KEY (id, chat_jid),
			FOREIGN KEY (chat_jid) REFERENCES chats(jid)
		);
	`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create tables: %v", err)
	}

	// Momento em que o dono leu o chat em outro aparelho. Na primeira subida com a coluna, o histórico
	// já existente conta como lido; nas seguintes o ALTER falha com "duplicate column" e nada muda.
	if _, err := db.Exec("ALTER TABLE chats ADD COLUMN last_read TIMESTAMP"); err == nil {
		db.Exec("UPDATE chats SET last_read = ?", time.Now())
	}

	// Enquetes enviadas pela ponte e o último voto de cada pessoa; o voto chega cifrado e só se lê com o segredo da enquete.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS polls (id TEXT PRIMARY KEY, chat_jid TEXT, question TEXT, options TEXT, created_at TIMESTAMP);
		CREATE TABLE IF NOT EXISTS poll_votes (poll_id TEXT, voter TEXT, voter_alt TEXT, options TEXT, voted_at TIMESTAMP, PRIMARY KEY (poll_id, voter));
	`); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create poll tables: %v", err)
	}

	// Sem ele, as leituras por chat (mark_read, list_messages do MCP) varrem a tabela inteira.
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp)"); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create messages index: %v", err)
	}

	return &MessageStore{db: db}, nil
}

// MarkChatRead avança o last_read do chat, sem nunca voltar no tempo.
func (store *MessageStore) MarkChatRead(chatJID string, readAt time.Time) error {
	_, err := store.db.Exec(
		"UPDATE chats SET last_read = ? WHERE jid = ? AND (last_read IS NULL OR last_read < ?)",
		readAt.Local(), chatJID, readAt.Local(),
	)
	return err
}

// unreadSince é o mesmo critério do list_unread_chats do MCP: recebidas depois da última leitura
// ou da última mensagem enviada pelo dono no chat, o que for mais recente.
const unreadSince = `COALESCE(MAX(
	COALESCE((SELECT last_read FROM chats WHERE jid = m.chat_jid), ''),
	COALESCE((SELECT MAX(timestamp) FROM messages WHERE chat_jid = m.chat_jid AND is_from_me = 1), '')
), '')`

// Close the database connection
func (store *MessageStore) Close() error {
	return store.db.Close()
}

// Store a chat in the database
func (store *MessageStore) StoreChat(jid, name string, lastMessageTime time.Time) error {
	_, err := store.db.Exec(
		// Upsert, não INSERT OR REPLACE: o REPLACE recria a linha e zeraria o last_read a cada mensagem.
		`INSERT INTO chats (jid, name, last_message_time) VALUES (?, ?, ?)
		 ON CONFLICT(jid) DO UPDATE SET name = excluded.name, last_message_time = excluded.last_message_time`,
		jid, name, lastMessageTime,
	)
	return err
}

// Store a message in the database
func (store *MessageStore) StoreMessage(id, chatJID, sender, content string, timestamp time.Time, isFromMe bool,
	mediaType, filename, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) error {
	// Only store if there's actual content or media
	if content == "" && mediaType == "" {
		return nil
	}

	_, err := store.db.Exec(
		`INSERT OR REPLACE INTO messages
		(id, chat_jid, sender, content, timestamp, is_from_me, media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, chatJID, sender, content, timestamp, isFromMe, mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength,
	)
	return err
}

// Extract text content from a message
func extractTextContent(msg *waE2E.Message) string {
	if msg == nil {
		return ""
	}

	// Try to get text content
	if text := msg.GetConversation(); text != "" {
		return text
	} else if extendedText := msg.GetExtendedTextMessage(); extendedText != nil {
		return extendedText.GetText()
	} else if img := msg.GetImageMessage(); img != nil {
		return img.GetCaption()
	} else if video := msg.GetVideoMessage(); video != nil {
		return video.GetCaption()
	} else if doc := msg.GetDocumentMessage(); doc != nil {
		return doc.GetCaption()
	}

	return ""
}

// SendMessageResponse represents the response for the send message API
type SendMessageResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

// SendMessageRequest represents the request body for the send message API
type SendMessageRequest struct {
	Recipient string `json:"recipient"`
	Message   string `json:"message"`
	MediaPath string `json:"media_path,omitempty"`
	// ID de uma mensagem já gravada em messages.db, para responder citando.
	ReplyTo string `json:"reply_to,omitempty"`
	// Números ou JIDs a mencionar; o texto precisa trazer "@<número>" para a menção aparecer.
	Mentions []string `json:"mentions,omitempty"`
}

// toJID aceita um JID completo ou só o número de telefone.
func toJID(recipient string) (types.JID, error) {
	if strings.Contains(recipient, "@") {
		return types.ParseJID(recipient)
	}
	return types.JID{User: recipient, Server: types.DefaultUserServer}, nil
}

// writeResult responde no mesmo formato do /api/send.
func writeResult(w http.ResponseWriter, success bool, message string) {
	w.Header().Set("Content-Type", "application/json")
	if !success {
		w.WriteHeader(http.StatusInternalServerError)
	}
	json.NewEncoder(w).Encode(SendMessageResponse{Success: success, Message: message})
}

// senderJID devolve o JID completo de um remetente de messages.db, que guarda só o usuário:
// o servidor (@lid ou número) sai do mapa da sessão.
func senderJID(client *whatsmeow.Client, sender string, isFromMe bool) types.JID {
	if isFromMe {
		return client.Store.ID.ToNonAD()
	}
	lid := types.JID{User: sender, Server: types.HiddenUserServer}
	if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), lid); err == nil && !pn.IsEmpty() {
		return lid
	}
	return types.JID{User: sender, Server: types.DefaultUserServer}
}

// requireToken recusa a chamada sem o token de store/api_token: sem ele, qualquer processo
// local (ou página web, por DNS rebinding) mandaria mensagem em nome do dono.
func requireToken(token string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// loadAPIToken lê store/api_token ou cria um novo, legível só pelo dono.
func loadAPIToken() (string, error) {
	const path = "store/api_token"
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 32)
	if _, err := crand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	return token, os.WriteFile(path, []byte(token), 0600)
}

// buildContextInfo monta a citação (replyTo) e as menções de uma mensagem de texto.
func buildContextInfo(client *whatsmeow.Client, messageStore *MessageStore, replyTo string, mentions []string) (*waE2E.ContextInfo, error) {
	info := &waE2E.ContextInfo{}
	for _, m := range mentions {
		jid, err := toJID(m)
		if err != nil {
			return nil, fmt.Errorf("invalid mention %q: %v", m, err)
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
	if err != nil {
		return nil, fmt.Errorf("message to reply not found: %s", replyTo)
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
		fileExt := strings.ToLower(mediaPath[strings.LastIndex(mediaPath, ".")+1:])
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
				fmt.Printf("Not an Ogg Opus file: %s\n", mimeType)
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
				Title:         proto.String(mediaPath[strings.LastIndex(mediaPath, "/")+1:]),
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

// Extract media info from a message
func extractMediaInfo(msg *waE2E.Message) (mediaType string, filename string, url string, mediaKey []byte, fileSHA256 []byte, fileEncSHA256 []byte, fileLength uint64) {
	if msg == nil {
		return "", "", "", nil, nil, nil, 0
	}

	// Check for image message
	if img := msg.GetImageMessage(); img != nil {
		return "image", "image_" + time.Now().Format("20060102_150405") + ".jpg",
			img.GetURL(), img.GetMediaKey(), img.GetFileSHA256(), img.GetFileEncSHA256(), img.GetFileLength()
	}

	// Check for video message
	if vid := msg.GetVideoMessage(); vid != nil {
		return "video", "video_" + time.Now().Format("20060102_150405") + ".mp4",
			vid.GetURL(), vid.GetMediaKey(), vid.GetFileSHA256(), vid.GetFileEncSHA256(), vid.GetFileLength()
	}

	// Check for audio message
	if aud := msg.GetAudioMessage(); aud != nil {
		return "audio", "audio_" + time.Now().Format("20060102_150405") + ".ogg",
			aud.GetURL(), aud.GetMediaKey(), aud.GetFileSHA256(), aud.GetFileEncSHA256(), aud.GetFileLength()
	}

	// Check for document message
	if doc := msg.GetDocumentMessage(); doc != nil {
		filename := doc.GetFileName()
		if filename == "" {
			filename = "document_" + time.Now().Format("20060102_150405")
		}
		return "document", filename,
			doc.GetURL(), doc.GetMediaKey(), doc.GetFileSHA256(), doc.GetFileEncSHA256(), doc.GetFileLength()
	}

	return "", "", "", nil, nil, nil, 0
}

// storePollVote grava o voto decifrado; cada voto novo traz a seleção inteira e substitui o anterior.
func storePollVote(client *whatsmeow.Client, messageStore *MessageStore, msg *events.Message, logger waLog.Logger) {
	vote, err := client.DecryptPollVote(context.Background(), msg)
	if err != nil {
		logger.Warnf("Failed to decrypt poll vote %s: %v", msg.Info.ID, err)
		return
	}
	pollID := msg.Message.GetPollUpdateMessage().GetPollCreationMessageKey().GetID()
	var options []string
	var raw string
	if messageStore.db.QueryRow("SELECT options FROM polls WHERE id = ?", pollID).Scan(&raw) == nil {
		var names []string
		json.Unmarshal([]byte(raw), &names)
		hashes := whatsmeow.HashPollOptions(names)
		for _, sel := range vote.GetSelectedOptions() {
			for i, h := range hashes {
				if bytes.Equal(sel, h) {
					options = append(options, names[i])
				}
			}
		}
	}
	chosen, _ := json.Marshal(options)
	_, err = messageStore.db.Exec(`INSERT INTO poll_votes (poll_id, voter, voter_alt, options, voted_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (poll_id, voter) DO UPDATE SET options = excluded.options, voted_at = excluded.voted_at WHERE excluded.voted_at >= poll_votes.voted_at`,
		pollID, msg.Info.Sender.User, msg.Info.SenderAlt.User, string(chosen), msg.Info.Timestamp)
	if err != nil {
		logger.Warnf("Failed to store poll vote: %v", err)
		return
	}
	fmt.Printf("[%s] poll vote %s by %s: %s\n", msg.Info.Timestamp.Format("2006-01-02 15:04:05"), pollID, msg.Info.Sender.User, chosen)
}

// Handle regular incoming messages with media support
func handleMessage(client *whatsmeow.Client, messageStore *MessageStore, msg *events.Message, logger waLog.Logger) {
	// Save message to database
	chatJID := msg.Info.Chat.String()
	sender := msg.Info.Sender.User

	// Get appropriate chat name (pass nil for conversation since we don't have one for regular messages)
	name := GetChatName(client, messageStore, msg.Info.Chat, chatJID, nil, sender, logger)

	// Update chat in database with the message timestamp (keeps last message time updated)
	err := messageStore.StoreChat(chatJID, name, msg.Info.Timestamp)
	if err != nil {
		logger.Warnf("Failed to store chat: %v", err)
	}

	if msg.Message.GetPollUpdateMessage() != nil {
		storePollVote(client, messageStore, msg, logger)
		return
	}

	// Extract text content
	content := extractTextContent(msg.Message)

	// Extract media info
	mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength := extractMediaInfo(msg.Message)

	// Skip if there's no content and no media
	if content == "" && mediaType == "" {
		return
	}

	// Store message in database
	err = messageStore.StoreMessage(
		msg.Info.ID,
		chatJID,
		sender,
		content,
		msg.Info.Timestamp,
		msg.Info.IsFromMe,
		mediaType,
		filename,
		url,
		mediaKey,
		fileSHA256,
		fileEncSHA256,
		fileLength,
	)

	if err != nil {
		logger.Warnf("Failed to store message: %v", err)
	} else {
		// Log message reception
		timestamp := msg.Info.Timestamp.Format("2006-01-02 15:04:05")
		direction := "←"
		if msg.Info.IsFromMe {
			direction = "→"
		}

		// Log based on message type
		if mediaType != "" {
			fmt.Printf("[%s] %s %s: [%s: %s] %d chars\n", timestamp, direction, sender, mediaType, filename, len(content))
		} else if content != "" {
			fmt.Printf("[%s] %s %s: %d chars\n", timestamp, direction, sender, len(content))
		}
	}
}

// DownloadMediaRequest represents the request body for the download media API
type DownloadMediaRequest struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

// DownloadMediaResponse represents the response for the download media API
type DownloadMediaResponse struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	Filename string `json:"filename,omitempty"`
	Path     string `json:"path,omitempty"`
}

// Get media info from the database
func (store *MessageStore) GetMediaInfo(id, chatJID string) (string, string, string, []byte, []byte, []byte, uint64, error) {
	var mediaType, filename, url string
	var mediaKey, fileSHA256, fileEncSHA256 []byte
	var fileLength uint64

	err := store.db.QueryRow(
		"SELECT media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length FROM messages WHERE id = ? AND chat_jid = ?",
		id, chatJID,
	).Scan(&mediaType, &filename, &url, &mediaKey, &fileSHA256, &fileEncSHA256, &fileLength)

	return mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength, err
}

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

// Start a REST API server to expose the WhatsApp client functionality
// startRESTServer só volta depois de ocupar a porta: se ela já estiver em uso, a ponte sai em vez de
// ficar no ar sem API. Erros do Serve depois disso chegam por serveErr.
func startRESTServer(client *whatsmeow.Client, messageStore *MessageStore, port int, serveErr chan<- error) (*http.Server, error) {
	// Porta e token antes de registrar as rotas: falhar aqui não deixa nada pela metade.
	serverAddr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", serverAddr)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on %s: %w", serverAddr, err)
	}
	token, err := loadAPIToken()
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("failed to load API token: %w", err)
	}
	fmt.Printf("REST API server listening on %s\n", serverAddr)

	// Handler for sending messages
	http.HandleFunc("/api/send", func(w http.ResponseWriter, r *http.Request) {
		// Only allow POST requests
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Parse the request body
		var req SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		// Validate request
		if req.Recipient == "" {
			http.Error(w, "Recipient is required", http.StatusBadRequest)
			return
		}

		if req.Message == "" && req.MediaPath == "" {
			http.Error(w, "Message or media path is required", http.StatusBadRequest)
			return
		}

		fmt.Println("Received request to send message to", req.Recipient)

		// Send the message
		success, message := sendWhatsAppMessage(client, messageStore, req.Recipient, req.Message, req.MediaPath, req.ReplyTo, req.Mentions)
		fmt.Println("Message sent", success, message)
		// Set response headers
		w.Header().Set("Content-Type", "application/json")

		// Set appropriate status code
		if !success {
			w.WriteHeader(http.StatusInternalServerError)
		}

		// Send response
		json.NewEncoder(w).Encode(SendMessageResponse{
			Success: success,
			Message: message,
		})
	})

	// Reage a uma mensagem gravada em messages.db; emoji vazio tira a reação.
	http.HandleFunc("/api/react", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID   string `json:"chat_jid"`
			MessageID string `json:"message_id"`
			Emoji     string `json:"emoji"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.MessageID == "" {
			http.Error(w, "POST with chat_jid and message_id is required", http.StatusBadRequest)
			return
		}
		var sender string
		var isFromMe bool
		if err := messageStore.db.QueryRow(
			"SELECT sender, is_from_me FROM messages WHERE id = ? AND chat_jid = ?", req.MessageID, req.ChatJID,
		).Scan(&sender, &isFromMe); err != nil {
			writeResult(w, false, fmt.Sprintf("message not found: %s", req.MessageID))
			return
		}
		chat, err := types.ParseJID(req.ChatJID)
		if err == nil && chat.User == "" {
			err = fmt.Errorf("missing user")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		msg := client.BuildReaction(chat, senderJID(client, sender, isFromMe), req.MessageID, req.Emoji)
		if _, err := client.SendMessage(context.Background(), chat, msg); err != nil {
			writeResult(w, false, fmt.Sprintf("error sending reaction: %v", err))
			return
		}
		writeResult(w, true, "reaction sent")
	})

	// Marca como lidas as mensagens recebidas ainda não lidas do chat (os outros veem o tique azul).
	http.HandleFunc("/api/mark_read", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" {
			http.Error(w, "POST with chat_jid is required", http.StatusBadRequest)
			return
		}
		chat, err := types.ParseJID(req.ChatJID)
		if err == nil && chat.User == "" {
			err = fmt.Errorf("missing user")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		rows, err := messageStore.db.Query(
			"SELECT m.id, m.sender FROM messages m WHERE m.chat_jid = ? AND m.is_from_me = 0 AND m.timestamp > "+unreadSince,
			req.ChatJID,
		)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("database error: %v", err))
			return
		}
		porRemetente := map[string][]types.MessageID{}
		for rows.Next() {
			var id, sender string
			if rows.Scan(&id, &sender) == nil {
				porRemetente[sender] = append(porRemetente[sender], id)
			}
		}
		rows.Close()

		total := 0
		for sender, ids := range porRemetente {
			// Em grupo o recibo precisa do remetente; em conversa direta vai vazio.
			remetente := types.EmptyJID
			if chat.Server == types.GroupServer {
				remetente = senderJID(client, sender, false)
			}
			if err := client.MarkRead(context.Background(), ids, time.Now(), chat, remetente); err != nil {
				writeResult(w, false, fmt.Sprintf("error marking as read: %v", err))
				return
			}
			total += len(ids)
		}
		messageStore.MarkChatRead(req.ChatJID, time.Now())
		writeResult(w, true, fmt.Sprintf("%d message(s) marked as read", total))
	})

	// Adiciona pessoas a um grupo; só funciona se o dono da sessão for admin do grupo.
	http.HandleFunc("/api/group_add", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			GroupJID     string   `json:"group_jid"`
			Participants []string `json:"participants"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.GroupJID == "" || len(req.Participants) == 0 {
			http.Error(w, "POST with group_jid and participants is required", http.StatusBadRequest)
			return
		}
		group, err := types.ParseJID(req.GroupJID)
		if err == nil && group.Server != types.GroupServer {
			err = fmt.Errorf("not a group JID")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid group_jid: %v", err))
			return
		}
		jids := make([]types.JID, 0, len(req.Participants))
		for _, p := range req.Participants {
			jid, err := toJID(p)
			if err != nil {
				writeResult(w, false, fmt.Sprintf("invalid participant %s: %v", p, err))
				return
			}
			jids = append(jids, jid)
		}
		result, err := client.UpdateGroupParticipants(context.Background(), group, jids, whatsmeow.ParticipantChangeAdd)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error adding participants: %v", err))
			return
		}
		// Error != 0 por participante: 403 = privacidade não deixa adicionar (precisa de convite), 409 = já está no grupo.
		var falhas []string
		for _, p := range result {
			if p.Error != 0 {
				falhas = append(falhas, fmt.Sprintf("%s (erro %d)", p.JID, p.Error))
			}
		}
		if len(falhas) > 0 {
			writeResult(w, false, "not added: "+strings.Join(falhas, ", "))
			return
		}
		writeResult(w, true, fmt.Sprintf("%d participant(s) added", len(result)))
	})

	// Cria uma enquete nativa; selectable_count 0 libera várias respostas, 1 deixa uma só.
	http.HandleFunc("/api/poll", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID         string   `json:"chat_jid"`
			Question        string   `json:"question"`
			Options         []string `json:"options"`
			SelectableCount int      `json:"selectable_count"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.ChatJID == "" || req.Question == "" || len(req.Options) < 2 || len(req.Options) > 12 {
			http.Error(w, "POST with chat_jid, question and 2 to 12 options is required", http.StatusBadRequest)
			return
		}
		chat, err := toJID(req.ChatJID)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid chat_jid: %v", err))
			return
		}
		resp, err := client.SendMessage(context.Background(), chat, client.BuildPollCreation(req.Question, req.Options, req.SelectableCount))
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error sending poll: %v", err))
			return
		}
		opts, _ := json.Marshal(req.Options)
		if _, err := messageStore.db.Exec("INSERT OR REPLACE INTO polls (id, chat_jid, question, options, created_at) VALUES (?, ?, ?, ?, ?)",
			resp.ID, chat.String(), req.Question, string(opts), resp.Timestamp); err != nil {
			writeResult(w, false, fmt.Sprintf("poll sent (id %s) but not saved, votes will not be readable: %v", resp.ID, err))
			return
		}
		writeResult(w, true, fmt.Sprintf("poll sent (id %s)", resp.ID))
	})

	// Votos de uma enquete enviada pela ponte (a última do chat se poll_id vier vazio) e, em grupo, quem ainda não votou.
	http.HandleFunc("/api/poll_votes", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatJID string `json:"chat_jid"`
			PollID  string `json:"poll_id"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || (req.ChatJID == "" && req.PollID == "") {
			http.Error(w, "POST with chat_jid or poll_id is required", http.StatusBadRequest)
			return
		}
		var pollID, chatJID, question string
		err := messageStore.db.QueryRow(`SELECT id, chat_jid, question FROM polls WHERE (? != '' AND id = ?) OR (? = '' AND chat_jid = ?) ORDER BY created_at DESC LIMIT 1`,
			req.PollID, req.PollID, req.PollID, req.ChatJID).Scan(&pollID, &chatJID, &question)
		if err != nil {
			writeResult(w, false, "no poll sent by the bridge was found")
			return
		}
		nomeDe := func(jid types.JID) string {
			if c, err := client.Store.Contacts.GetContact(context.Background(), jid); err == nil {
				if c.FullName != "" {
					return c.FullName
				}
				return c.PushName
			}
			return ""
		}
		rows, err := messageStore.db.Query("SELECT voter, voter_alt, options FROM poll_votes WHERE poll_id = ? ORDER BY voted_at", pollID)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error reading votes: %v", err))
			return
		}
		defer rows.Close()
		votaram := map[string]bool{}
		var linhas []string
		for rows.Next() {
			var voter, alt, opts string
			rows.Scan(&voter, &alt, &opts)
			votou := opts != "null"
			votaram[voter], votaram[alt] = votou, votou
			// Em grupo com endereçamento por LID o votante vem como LID; o nome da agenda está no número.
			if alt == "" {
				if pn, err := client.Store.LIDs.GetPNForLID(context.Background(), types.JID{User: voter, Server: types.HiddenUserServer}); err == nil && !pn.IsEmpty() {
					alt = pn.User
					votaram[alt] = opts != "null"
				}
			}
			numero := voter
			if alt != "" {
				numero = alt
			}
			nome := nomeDe(types.JID{User: numero, Server: types.DefaultUserServer})
			if opts == "null" {
				opts = "(tirou o voto)"
			}
			linhas = append(linhas, fmt.Sprintf("%s (%s): %s", nome, numero, opts))
		}
		saida := fmt.Sprintf("%s\npoll %s, %d vote(s)\n%s", question, pollID, len(linhas), strings.Join(linhas, "\n"))
		if group, err := types.ParseJID(chatJID); err == nil && group.Server == types.GroupServer {
			if info, err := client.GetGroupInfo(context.Background(), group); err == nil {
				var faltam []string
				for _, p := range info.Participants {
					if votaram[p.JID.User] || votaram[p.PhoneNumber.User] || p.JID.User == client.Store.GetLID().User || p.PhoneNumber.User == client.Store.GetJID().User {
						continue
					}
					jid := p.JID
					if !p.PhoneNumber.IsEmpty() {
						jid = p.PhoneNumber
					}
					faltam = append(faltam, fmt.Sprintf("%s (%s)", nomeDe(jid), jid.User))
				}
				saida += fmt.Sprintf("\n\nnot voted yet: %d\n%s", len(faltam), strings.Join(faltam, "\n"))
			}
		}
		writeResult(w, true, saida)
	})

	// Lista os membros de um grupo, um por linha, com o nome da agenda quando houver.
	http.HandleFunc("/api/group_info", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			GroupJID string `json:"group_jid"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.GroupJID == "" {
			http.Error(w, "POST with group_jid is required", http.StatusBadRequest)
			return
		}
		group, err := types.ParseJID(req.GroupJID)
		if err == nil && group.Server != types.GroupServer {
			err = fmt.Errorf("not a group JID")
		}
		if err != nil {
			writeResult(w, false, fmt.Sprintf("invalid group_jid: %v", err))
			return
		}
		info, err := client.GetGroupInfo(context.Background(), group)
		if err != nil {
			writeResult(w, false, fmt.Sprintf("error getting group info: %v", err))
			return
		}
		linhas := make([]string, 0, len(info.Participants))
		for _, p := range info.Participants {
			jid := p.JID
			if !p.PhoneNumber.IsEmpty() {
				jid = p.PhoneNumber
			}
			nome := ""
			if c, err := client.Store.Contacts.GetContact(context.Background(), jid); err == nil {
				nome = c.FullName
				if nome == "" {
					nome = c.PushName
				}
			}
			linhas = append(linhas, fmt.Sprintf("%s (%s)", nome, jid.User))
		}
		writeResult(w, true, fmt.Sprintf("%s: %d participant(s)\n%s", info.Name, len(linhas), strings.Join(linhas, "\n")))
	})

	// Estado da conexão, para o MCP e o LaunchAgent saberem se a ponte está de pé e logada.
	http.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{
			"connected": client.IsConnected(),
			"logged_in": client.IsLoggedIn(),
		})
	})

	// Handler for downloading media
	http.HandleFunc("/api/download", func(w http.ResponseWriter, r *http.Request) {
		// Only allow POST requests
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Parse the request body
		var req DownloadMediaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}

		// Validate request
		if req.MessageID == "" || req.ChatJID == "" {
			http.Error(w, "Message ID and Chat JID are required", http.StatusBadRequest)
			return
		}

		// Download the media
		// O cliente Python espera até 180 s; depois disso não adianta continuar baixando.
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		success, mediaType, filename, path, err := downloadMedia(ctx, client, messageStore, req.MessageID, req.ChatJID)

		// Set response headers
		w.Header().Set("Content-Type", "application/json")

		// Handle download result
		if !success || err != nil {
			errMsg := "Unknown error"
			if err != nil {
				errMsg = err.Error()
			}

			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(DownloadMediaResponse{
				Success: false,
				Message: fmt.Sprintf("Failed to download media: %s", errMsg),
			})
			return
		}

		// Send successful response
		json.NewEncoder(w).Encode(DownloadMediaResponse{
			Success:  true,
			Message:  fmt.Sprintf("Successfully downloaded %s media", mediaType),
			Filename: filename,
			Path:     path,
		})
	})

	// Tudo exige o token, menos o health (que não expõe nem envia nada).
	protegido := requireToken(token, http.DefaultServeMux.ServeHTTP)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Os pedidos são JSON pequenos (mídia vai por caminho de arquivo); 1 MiB sobra.
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if r.URL.Path == "/api/health" {
			http.DefaultServeMux.ServeHTTP(w, r)
			return
		}
		protegido(w, r)
	})

	// Sem WriteTimeout: envio e download de mídia podem levar minutos e já têm prazo próprio.
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	return srv, nil
}

func main() {
	// Log com data completa em stdout e em logs/bridge.log, para dar para medir as quedas depois.
	if err := os.MkdirAll("logs", 0700); err != nil {
		fmt.Printf("Failed to create logs directory: %v\n", err)
		return
	}
	logFile, err := os.OpenFile("logs/bridge.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Printf("Failed to open log file: %v\n", err)
		return
	}
	// O modo do OpenFile só vale na criação; corrige logs antigos criados com 0644.
	os.Chmod("logs/bridge.log", 0600)
	defer logFile.Close()
	out := log.New(io.MultiWriter(os.Stdout, logFile), "", log.LstdFlags)
	logger := dateLogger{module: "Client", out: out}
	logger.Infof("Starting WhatsApp client...")

	// Create database connection for storing session data
	dbLog := dateLogger{module: "Database", out: out}

	// Create directory for database if it doesn't exist
	if err := os.MkdirAll("store", 0700); err != nil {
		logger.Errorf("Failed to create store directory: %v", err)
		return
	}
	// O modo do MkdirAll só vale na criação; fecha instalações antigas (0755), que expunham chaves e mídias.
	if err := os.Chmod("store", 0700); err != nil {
		logger.Warnf("Failed to restrict store directory: %v", err)
	}

	container, err := sqlstore.New(context.Background(), "sqlite3", "file:store/whatsapp.db?_foreign_keys=on", dbLog)
	if err != nil {
		logger.Errorf("Failed to connect to database: %v", err)
		return
	}

	// Get device store - This contains session information
	deviceStore, err := container.GetFirstDevice(context.Background())
	if err != nil {
		if err == sql.ErrNoRows {
			// No device exists, create one
			deviceStore = container.NewDevice()
			logger.Infof("Created new device")
		} else {
			logger.Errorf("Failed to get device: %v", err)
			return
		}
	}

	// Create client instance
	client := whatsmeow.NewClient(deviceStore, logger)
	if client == nil {
		logger.Errorf("Failed to create WhatsApp client")
		return
	}

	// Initialize message store
	messageStore, err := NewMessageStore()
	if err != nil {
		logger.Errorf("Failed to initialize message store: %v", err)
		return
	}
	defer messageStore.Close()

	// Setup event handling for messages and history sync
	client.AddEventHandler(func(evt interface{}) {
		switch v := evt.(type) {
		case *events.Message:
			// Process regular messages
			handleMessage(client, messageStore, v, logger)

		case *events.MediaRetry:
			if ch, ok := mediaRetryWaiters.Load(v.MessageID); ok {
				select {
				case ch.(chan *events.MediaRetry) <- v:
				default:
				}
			}

		case *events.HistorySync:
			// Process history sync events
			handleHistorySync(client, messageStore, v, logger)

		case *events.GroupInfo:
			if v.Name != nil {
				if _, err := messageStore.db.Exec("UPDATE chats SET name = ? WHERE jid = ?", v.Name.Name, v.JID.String()); err != nil {
					logger.Warnf("Failed to update group name: %v", err)
				}
			}

		case *events.Connected:
			logger.Infof("Connected to WhatsApp")

		case *events.LoggedOut:
			logger.Warnf("Device logged out, please scan QR code to log in again")

		case *events.Disconnected:
			logger.Warnf("Disconnected from WhatsApp")

		case *events.KeepAliveTimeout:
			logger.Warnf("Keepalive timeout (errors: %d)", v.ErrorCount)

		case *events.Receipt:
			// Recibo de leitura do próprio dono = ele leu o chat no celular ou em outro aparelho.
			if v.IsFromMe && (v.Type == types.ReceiptTypeRead || v.Type == types.ReceiptTypeReadSelf) {
				if err := messageStore.MarkChatRead(v.Chat.String(), v.Timestamp); err != nil {
					logger.Warnf("Failed to store read receipt: %v", err)
				}
			}
		}
	})

	// Create channel to track connection success
	connected := make(chan bool, 1)

	// Connect to WhatsApp
	if client.Store.ID == nil {
		// No ID stored, this is a new client, need to pair with phone
		qrChan, _ := client.GetQRChannel(context.Background())
		err = client.Connect()
		if err != nil {
			logger.Errorf("Failed to connect: %v", err)
			return
		}

		// Print QR code for pairing with phone
		for evt := range qrChan {
			if evt.Event == "code" {
				fmt.Println("\nScan this QR code with your WhatsApp app:")
				qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stdout)
			} else if evt.Event == "success" {
				connected <- true
				break
			}
		}

		// Wait for connection
		select {
		case <-connected:
			fmt.Println("\nSuccessfully connected and authenticated!")
		case <-time.After(3 * time.Minute):
			logger.Errorf("Timeout waiting for QR code scan")
			return
		}
	} else {
		// Already logged in, just connect
		err = client.Connect()
		if err != nil {
			logger.Errorf("Failed to connect: %v", err)
			return
		}
		connected <- true
	}

	// Wait a moment for connection to stabilize
	time.Sleep(2 * time.Second)

	if !client.IsConnected() {
		logger.Errorf("Failed to establish stable connection")
		return
	}

	fmt.Println("\n✓ Connected to WhatsApp!")

	serveErr := make(chan error, 1)
	srv, err := startRESTServer(client, messageStore, 8080, serveErr)
	if err != nil {
		logger.Errorf("REST API server: %v", err)
		client.Disconnect()
		return
	}

	exitChan := make(chan os.Signal, 1)
	signal.Notify(exitChan, syscall.SIGINT, syscall.SIGTERM)

	fmt.Println("REST server is running. Press Ctrl+C to disconnect and exit.")

	select {
	case <-exitChan:
	case err := <-serveErr:
		logger.Errorf("REST API server stopped: %v", err)
	}

	// Termina as requisições em andamento antes de desconectar e fechar o banco (o defer acima).
	fmt.Println("Disconnecting...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Warnf("REST API server shutdown: %v", err)
	}
	client.Disconnect()
}

// GetChatName determines the appropriate name for a chat based on JID and other info
func GetChatName(client *whatsmeow.Client, messageStore *MessageStore, jid types.JID, chatJID string, conversation *waHistorySync.Conversation, sender string, logger waLog.Logger) string {
	// First, check if chat already exists in database with a name
	var existingName string
	err := messageStore.db.QueryRow("SELECT name FROM chats WHERE jid = ?", chatJID).Scan(&existingName)
	// Nomes de fallback (número ou "Group <id>") não são reaproveitados, para que o nome real entre quando aparecer.
	if err == nil && existingName != "" && existingName != jid.User && existingName != sender && existingName != "Group "+jid.User {
		// Chat exists with a name, use that
		logger.Infof("Using existing chat name for %s: %s", chatJID, existingName)
		return existingName
	}

	// Need to determine chat name
	var name string

	if jid.Server == "g.us" {
		// This is a group chat
		logger.Infof("Getting name for group: %s", chatJID)

		// Use conversation data if provided (from history sync)
		if name = conversation.GetDisplayName(); name == "" {
			name = conversation.GetName()
		}

		// If we didn't get a name, try group info
		if name == "" {
			groupInfo, err := client.GetGroupInfo(context.Background(), jid)
			if err == nil && groupInfo.Name != "" {
				name = groupInfo.Name
			} else {
				// Fallback name for groups
				name = fmt.Sprintf("Group %s", jid.User)
			}
		}

		logger.Infof("Using group name: %s", name)
	} else {
		// This is an individual contact
		logger.Infof("Getting name for contact: %s", chatJID)

		// Just use contact info (full name)
		contact, err := client.Store.Contacts.GetContact(context.Background(), jid)
		if err == nil && contact.FullName != "" {
			name = contact.FullName
		} else if sender != "" {
			// Fallback to sender
			name = sender
		} else {
			// Last fallback to JID
			name = jid.User
		}

		logger.Infof("Using contact name: %s", name)
	}

	return name
}

// Handle history sync events
func handleHistorySync(client *whatsmeow.Client, messageStore *MessageStore, historySync *events.HistorySync, logger waLog.Logger) {
	fmt.Printf("Received history sync event with %d conversations\n", len(historySync.Data.Conversations))

	syncedCount := 0
	for _, conversation := range historySync.Data.Conversations {
		// Parse JID from the conversation
		if conversation.ID == nil {
			continue
		}

		chatJID := *conversation.ID

		// Try to parse the JID
		jid, err := types.ParseJID(chatJID)
		if err != nil {
			logger.Warnf("Failed to parse JID %s: %v", chatJID, err)
			continue
		}

		// Get appropriate chat name by passing the history sync conversation directly
		name := GetChatName(client, messageStore, jid, chatJID, conversation, "", logger)

		// Process messages
		messages := conversation.Messages
		if len(messages) > 0 {
			// Update chat with latest message timestamp
			latestMsg := messages[0]
			if latestMsg == nil || latestMsg.Message == nil {
				continue
			}

			// Get timestamp from message info
			timestamp := time.Time{}
			if ts := latestMsg.Message.GetMessageTimestamp(); ts != 0 {
				timestamp = time.Unix(int64(ts), 0)
			} else {
				continue
			}

			messageStore.StoreChat(chatJID, name, timestamp)

			// Store messages
			for _, msg := range messages {
				if msg == nil || msg.Message == nil {
					continue
				}

				content := extractTextContent(msg.Message.Message)

				// Extract media info
				var mediaType, filename, url string
				var mediaKey, fileSHA256, fileEncSHA256 []byte
				var fileLength uint64

				if msg.Message.Message != nil {
					mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength = extractMediaInfo(msg.Message.Message)
				}

				// Skip messages with no content and no media
				if content == "" && mediaType == "" {
					continue
				}

				// Determine sender
				var sender string
				isFromMe := false
				if msg.Message.Key != nil {
					if msg.Message.Key.FromMe != nil {
						isFromMe = *msg.Message.Key.FromMe
					}
					if !isFromMe && msg.Message.Key.Participant != nil && *msg.Message.Key.Participant != "" {
						sender = *msg.Message.Key.Participant
					} else if isFromMe {
						sender = client.Store.ID.User
					} else {
						sender = jid.User
					}
				} else {
					sender = jid.User
				}

				// Store message
				msgID := ""
				if msg.Message.Key != nil && msg.Message.Key.ID != nil {
					msgID = *msg.Message.Key.ID
				}

				// Get message timestamp
				timestamp := time.Time{}
				if ts := msg.Message.GetMessageTimestamp(); ts != 0 {
					timestamp = time.Unix(int64(ts), 0)
				} else {
					continue
				}

				err = messageStore.StoreMessage(
					msgID,
					chatJID,
					sender,
					content,
					timestamp,
					isFromMe,
					mediaType,
					filename,
					url,
					mediaKey,
					fileSHA256,
					fileEncSHA256,
					fileLength,
				)
				if err != nil {
					logger.Warnf("Failed to store history message: %v", err)
				} else {
					syncedCount++
				}
			}
		}
	}

	fmt.Printf("History sync complete. Stored %d messages.\n", syncedCount)
}

// analyzeOggOpus tries to extract duration and generate a simple waveform from an Ogg Opus file
func analyzeOggOpus(data []byte) (duration uint32, waveform []byte, err error) {
	// Try to detect if this is a valid Ogg file by checking for the "OggS" signature
	// at the beginning of the file
	if len(data) < 4 || string(data[0:4]) != "OggS" {
		return 0, nil, fmt.Errorf("not a valid Ogg file (missing OggS signature)")
	}

	// Parse Ogg pages to find the last page with a valid granule position
	var lastGranule uint64
	const sampleRate = 48000 // granule do Opus é sempre em 48 kHz
	var preSkip uint16 = 0
	var foundOpusHead bool

	// Scan through the file looking for Ogg pages
	for i := 0; i < len(data); {
		// Check if we have enough data to read Ogg page header
		if i+27 >= len(data) {
			break
		}

		// Verify Ogg page signature
		if string(data[i:i+4]) != "OggS" {
			// Skip until next potential page
			i++
			continue
		}

		// Extract header fields
		granulePos := binary.LittleEndian.Uint64(data[i+6 : i+14])
		pageSeqNum := binary.LittleEndian.Uint32(data[i+18 : i+22])
		numSegments := int(data[i+26])

		// Extract segment table
		if i+27+numSegments >= len(data) {
			break
		}
		segmentTable := data[i+27 : i+27+numSegments]

		// Calculate page size
		pageSize := 27 + numSegments
		for _, segLen := range segmentTable {
			pageSize += int(segLen)
		}
		if i+pageSize > len(data) {
			break
		}

		// Check if we're looking at an OpusHead packet (should be in first few pages)
		if !foundOpusHead && pageSeqNum <= 1 {
			// Look for "OpusHead" marker in this page
			pageData := data[i : i+pageSize]
			headPos := bytes.Index(pageData, []byte("OpusHead"))
			if headPos >= 0 {
				// Found OpusHead, extract sample rate and pre-skip
				// OpusHead format: Magic(8) + Version(1) + Channels(1) + PreSkip(2) + SampleRate(4) + ...
				// PreSkip fica no offset 10 do "OpusHead". O SampleRate do cabeçalho é só a taxa original
				// da gravação: o granule do Ogg Opus é sempre em 48 kHz (RFC 7845), então não o usamos.
				if headPos+12 <= len(pageData) {
					preSkip = binary.LittleEndian.Uint16(pageData[headPos+10 : headPos+12])
					foundOpusHead = true
					fmt.Printf("Found OpusHead: sampleRate=%d, preSkip=%d\n", sampleRate, preSkip)
				}
			}
		}

		// Keep track of last valid granule position
		if granulePos != 0 {
			lastGranule = granulePos
		}

		// Move to next page
		i += pageSize
	}

	if !foundOpusHead {
		fmt.Println("Warning: OpusHead not found, using default values")
	}

	// Calculate duration based on granule position
	if lastGranule > uint64(preSkip) {
		// Formula for duration: (lastGranule - preSkip) / sampleRate
		durationSeconds := float64(lastGranule-uint64(preSkip)) / float64(sampleRate)
		duration = uint32(math.Ceil(durationSeconds))
		fmt.Printf("Calculated Opus duration from granule: %f seconds (lastGranule=%d)\n",
			durationSeconds, lastGranule)
	} else {
		// Fallback to rough estimation if granule position not found
		fmt.Println("Warning: No valid granule position found, using estimation")
		durationEstimate := float64(len(data)) / 2000.0 // Very rough approximation
		duration = uint32(durationEstimate)
	}

	// Make sure we have a reasonable duration (at least 1 second)
	if duration < 1 {
		duration = 1
	}

	// Generate waveform
	waveform = placeholderWaveform(duration)

	fmt.Printf("Ogg Opus analysis: size=%d bytes, calculated duration=%d sec, waveform=%d bytes\n",
		len(data), duration, len(waveform))

	return duration, waveform, nil
}

// placeholderWaveform generates a synthetic waveform for WhatsApp voice messages
// that appears natural with some variability based on the duration
func placeholderWaveform(duration uint32) []byte {
	// WhatsApp expects a 64-byte waveform for voice messages
	const waveformLength = 64
	waveform := make([]byte, waveformLength)

	// Gerador próprio com a duração como semente: mesma duração, mesma forma de onda (o rand.Seed global não tem efeito desde o Go 1.24).
	rng := rand.New(rand.NewSource(int64(duration)))

	// Create a more natural looking waveform with some patterns and variability
	// rather than completely random values

	// Base amplitude and frequency - longer messages get faster frequency
	baseAmplitude := 35.0
	frequencyFactor := float64(min(int(duration), 120)) / 30.0

	for i := range waveform {
		// Position in the waveform (normalized 0-1)
		pos := float64(i) / float64(waveformLength)

		// Create a wave pattern with some randomness
		// Use multiple sine waves of different frequencies for more natural look
		val := baseAmplitude * math.Sin(pos*math.Pi*frequencyFactor*8)
		val += (baseAmplitude / 2) * math.Sin(pos*math.Pi*frequencyFactor*16)

		// Add some randomness to make it look more natural
		val += (rng.Float64() - 0.5) * 15

		// Add some fade-in and fade-out effects
		fadeInOut := math.Sin(pos * math.Pi)
		val = val * (0.7 + 0.3*fadeInOut)

		// Center around 50 (typical voice baseline)
		val = val + 50

		// Ensure values stay within WhatsApp's expected range (0-100)
		if val < 0 {
			val = 0
		} else if val > 100 {
			val = 100
		}

		waveform[i] = byte(val)
	}

	return waveform
}
