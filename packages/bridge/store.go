package main

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Database handler for storing message history
type MessageStore struct {
	db *sql.DB
}

// Initialize message store
func NewMessageStore() (*MessageStore, error) {
	// Create directory for database if it doesn't exist
	if err := os.MkdirAll("store", 0700); err != nil {
		return nil, fmt.Errorf("failed to create store directory: %w", err)
	}

	// WAL deixa o servidor MCP ler enquanto a ponte grava; sem ele uma leitura longa travava a escrita
	// além do busy_timeout e a mensagem recebida se perdia.
	db, err := sql.Open("sqlite3", "file:store/messages.db?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=10000")
	if err != nil {
		return nil, fmt.Errorf("failed to open message database: %w", err)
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
		return nil, fmt.Errorf("failed to create tables: %w", err)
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
		return nil, fmt.Errorf("failed to create poll tables: %w", err)
	}

	// Sem ele, as leituras por chat (mark_read, list_messages do MCP) varrem a tabela inteira.
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp)"); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create messages index: %w", err)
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
// sqlExecutor é o que *sql.DB e *sql.Tx têm em comum, para gravar dentro ou fora de uma transação.
type sqlExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func (store *MessageStore) StoreMessage(id, chatJID, sender, content string, timestamp time.Time, isFromMe bool,
	mediaType, filename, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) error {
	return storeMessage(store.db, id, chatJID, sender, content, timestamp, isFromMe, mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength)
}

func storeMessage(db sqlExecutor, id, chatJID, sender, content string, timestamp time.Time, isFromMe bool,
	mediaType, filename, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) error {
	// Only store if there's actual content or media
	if content == "" && mediaType == "" {
		return nil
	}

	_, err := db.Exec(
		`INSERT OR REPLACE INTO messages
		(id, chat_jid, sender, content, timestamp, is_from_me, media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, chatJID, sender, content, timestamp, isFromMe, mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength,
	)
	return err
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
