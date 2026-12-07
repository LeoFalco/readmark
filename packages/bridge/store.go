package main

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type MessageStore struct {
	db *sql.DB
}

func NewMessageStore() (*MessageStore, error) {
	if err := os.MkdirAll("store", 0700); err != nil {
		return nil, fmt.Errorf("failed to create store directory: %w", err)
	}

	// The MCP server reads this file while the bridge writes to it. Without WAL, a long read blocks
	// writes past the busy_timeout, and the incoming message is not stored.
	db, err := sql.Open("sqlite3", "file:store/messages.db?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=10000")
	if err != nil {
		return nil, fmt.Errorf("failed to open message database: %w", err)
	}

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

	// When the owner read the chat on another device. On the first start with the column, the existing
	// history counts as read. On later starts the ALTER fails with "duplicate column" and nothing changes.
	if _, err := db.Exec("ALTER TABLE chats ADD COLUMN last_read TIMESTAMP"); err == nil {
		db.Exec("UPDATE chats SET last_read = ?", time.Now())
	}

	// Edits and deletes for everyone change a stored message. On later starts the ALTER fails with "duplicate column".
	for _, col := range []string{"edited_at", "deleted_at"} {
		if _, err := db.Exec("ALTER TABLE messages ADD COLUMN " + col + " TIMESTAMP"); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, fmt.Errorf("failed to add messages.%s: %w", col, err)
		}
	}
	// How many times a received message was already forwarded, so forwarding it again counts up.
	// On later starts the ALTER fails with "duplicate column" and nothing changes.
	db.Exec("ALTER TABLE messages ADD COLUMN forwarding_score INTEGER")

	// Polls sent by the bridge and the latest vote of each person. A vote arrives encrypted and can be read only with the poll secret.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS polls (id TEXT PRIMARY KEY, chat_jid TEXT, question TEXT, options TEXT, created_at TIMESTAMP);
		CREATE TABLE IF NOT EXISTS poll_votes (poll_id TEXT, voter TEXT, voter_alt TEXT, options TEXT, voted_at TIMESTAMP, PRIMARY KEY (poll_id, voter));
	`); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create poll tables: %w", err)
	}

	// Without it, the per-chat reads (mark_read, the MCP list_messages) scan the whole table.
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp)"); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create messages index: %w", err)
	}

	return &MessageStore{db: db}, nil
}

// MarkChatRead moves the chat's last_read forward and never back.
func (store *MessageStore) MarkChatRead(chatJID string, readAt time.Time) error {
	_, err := store.db.Exec(
		"UPDATE chats SET last_read = ? WHERE jid = ? AND (last_read IS NULL OR last_read < ?)",
		readAt.Local(), chatJID, readAt.Local(),
	)
	return err
}

// unreadSince is the same rule as the MCP list_unread_chats: messages received after the last read
// or after the owner's last message in the chat, whichever is more recent.
const unreadSince = `COALESCE(MAX(
	COALESCE((SELECT last_read FROM chats WHERE jid = m.chat_jid), ''),
	COALESCE((SELECT MAX(timestamp) FROM messages WHERE chat_jid = m.chat_jid AND is_from_me = 1), '')
), '')`

func (store *MessageStore) Close() error {
	return store.db.Close()
}

func (store *MessageStore) StoreChat(jid, name string, lastMessageTime time.Time) error {
	_, err := store.db.Exec(
		// Upsert, not INSERT OR REPLACE: REPLACE recreates the row and would clear last_read on every message.
		`INSERT INTO chats (jid, name, last_message_time) VALUES (?, ?, ?)
		 ON CONFLICT(jid) DO UPDATE SET name = excluded.name, last_message_time = excluded.last_message_time`,
		jid, name, lastMessageTime,
	)
	return err
}

// sqlExecutor is what *sql.DB and *sql.Tx have in common, so a write works inside or outside a transaction.
type sqlExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func (store *MessageStore) StoreMessage(id, chatJID, sender, content string, timestamp time.Time, isFromMe bool,
	mediaType, filename, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) error {
	return storeMessage(store.db, id, chatJID, sender, content, timestamp, isFromMe, mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength)
}

func storeMessage(db sqlExecutor, id, chatJID, sender, content string, timestamp time.Time, isFromMe bool,
	mediaType, filename, url string, mediaKey, fileSHA256, fileEncSHA256 []byte, fileLength uint64) error {
	if content == "" && mediaType == "" {
		return nil
	}

	// A message delivered again (history sync) keeps its edited text, and a deleted one stays deleted.
	_, err := db.Exec(
		`INSERT INTO messages
		(id, chat_jid, sender, content, timestamp, is_from_me, media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, chat_jid) DO UPDATE SET
			sender = excluded.sender,
			content = CASE WHEN messages.edited_at IS NULL THEN excluded.content ELSE messages.content END,
			timestamp = excluded.timestamp, is_from_me = excluded.is_from_me,
			media_type = excluded.media_type, filename = excluded.filename, url = excluded.url,
			media_key = excluded.media_key, file_sha256 = excluded.file_sha256,
			file_enc_sha256 = excluded.file_enc_sha256, file_length = excluded.file_length
		WHERE messages.deleted_at IS NULL`,
		id, chatJID, sender, content, timestamp, isFromMe, mediaType, filename, url, mediaKey, fileSHA256, fileEncSHA256, fileLength,
	)
	return err
}

// ApplyEdit replaces the text of a message, and ApplyRevoke empties a message deleted for everyone.
// Both change only a message by the same author, so someone else's edit or revoke (a group admin's
// delete included) is ignored. chats and authors list every JID or user the row may be stored under,
// since a contact can be keyed by phone number or by LID. fromMe matches the owner's messages instead
// of authors. They report whether a message changed.
func (store *MessageStore) ApplyEdit(chats []string, id string, fromMe bool, authors []string, content string, at time.Time) (bool, error) {
	return store.updateAuthored(chats, id, fromMe, authors, "content = ?, edited_at = ?", content, at)
}

func (store *MessageStore) ApplyRevoke(chats []string, id string, fromMe bool, authors []string, at time.Time) (bool, error) {
	return store.updateAuthored(chats, id, fromMe, authors,
		"content = '', deleted_at = ?, url = NULL, media_key = NULL, file_sha256 = NULL, file_enc_sha256 = NULL, file_length = NULL", at)
}

func (store *MessageStore) updateAuthored(chats []string, id string, fromMe bool, authors []string, set string, args ...any) (bool, error) {
	query := "UPDATE messages SET " + set + " WHERE id = ? AND deleted_at IS NULL AND chat_jid IN " + placeholders(len(chats))
	args = append(args, id)
	for _, c := range chats {
		args = append(args, c)
	}
	if fromMe {
		query += " AND is_from_me = 1"
	} else {
		query += " AND is_from_me = 0 AND sender IN " + placeholders(len(authors))
		for _, a := range authors {
			args = append(args, a)
		}
	}
	res, err := store.db.Exec(query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// placeholders returns "(?, ?, ...)" with n marks. With n = 0 it returns "(NULL)", which matches nothing.
func placeholders(n int) string {
	if n == 0 {
		return "(NULL)"
	}
	return "(?" + strings.Repeat(", ?", n-1) + ")"
}

// setForwardingScore runs after storeMessage, which does not write the column.
func setForwardingScore(db sqlExecutor, id, chatJID string, score uint32) error {
	if score == 0 {
		return nil
	}
	_, err := db.Exec("UPDATE messages SET forwarding_score = ? WHERE id = ? AND chat_jid = ?", score, id, chatJID)
	return err
}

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
