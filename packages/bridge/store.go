package main

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow/types"
)

//go:embed schema.sql
var schema string

type MessageStore struct {
	db *sql.DB
}

// mediaInfo is what a media message needs to be downloaded again. Type is image, video, audio or document.
type mediaInfo struct {
	Type          string
	Filename      string
	URL           string
	MediaKey      []byte
	FileSHA256    []byte
	FileEncSHA256 []byte
	FileLength    uint64
}

// storedMessage is a row of the messages table. Sender is the user part of the sender JID.
type storedMessage struct {
	ID, ChatJID, Sender, Content string
	Timestamp                    time.Time
	IsFromMe                     bool
	mediaInfo
	ForwardingScore uint32
	Deleted         bool
}

// migrations add the columns that came after the first release to an older database. On a new
// database they fail with "no such table", and the schema then creates the tables with the columns.
const addLastRead = "ALTER TABLE chats ADD COLUMN last_read TIMESTAMP"

var migrations = []string{
	addLastRead,
	"ALTER TABLE messages ADD COLUMN edited_at TIMESTAMP",
	"ALTER TABLE messages ADD COLUMN deleted_at TIMESTAMP",
	"ALTER TABLE messages ADD COLUMN forwarding_score INTEGER",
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

	for _, m := range migrations {
		_, err := db.Exec(m)
		if err == nil && m == addLastRead {
			// History stored before read tracking existed counts as read.
			_, err = db.Exec("UPDATE chats SET last_read = ?", time.Now())
		}
		if err != nil && !strings.Contains(err.Error(), "duplicate column") && !strings.Contains(err.Error(), "no such table") {
			db.Close()
			return nil, fmt.Errorf("failed to migrate (%s): %w", m, err)
		}
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create schema: %w", err)
	}
	return &MessageStore{db: db}, nil
}

func (store *MessageStore) Close() error {
	return store.db.Close()
}

// MarkChatRead moves the chat's last_read forward and never back.
func (store *MessageStore) MarkChatRead(chatJID string, readAt time.Time) error {
	_, err := store.db.Exec(
		"UPDATE chats SET last_read = ? WHERE jid = ? AND (last_read IS NULL OR last_read < ?)",
		readAt.Local(), chatJID, readAt.Local(),
	)
	return err
}

func (store *MessageStore) StoreChat(jid, name string, lastMessageTime time.Time) error {
	_, err := store.db.Exec(
		// Upsert, not INSERT OR REPLACE: REPLACE recreates the row and would clear last_read on every message.
		`INSERT INTO chats (jid, name, last_message_time) VALUES (?, ?, ?)
		 ON CONFLICT(jid) DO UPDATE SET name = excluded.name, last_message_time = excluded.last_message_time`,
		jid, name, lastMessageTime.Local(),
	)
	return err
}

// sqlExecutor is what *sql.DB and *sql.Tx have in common, so a write works inside or outside a transaction.
type sqlExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// putMessage stores or updates a message. A message delivered again (history sync) keeps its edited
// text and its forwarding score, and a deleted one stays deleted.
func putMessage(db sqlExecutor, m storedMessage) error {
	_, err := db.Exec(
		`INSERT INTO messages
		(id, chat_jid, sender, content, timestamp, is_from_me, media_type, filename, url, media_key, file_sha256, file_enc_sha256, file_length, forwarding_score)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, 0))
		ON CONFLICT(id, chat_jid) DO UPDATE SET
			sender = excluded.sender,
			content = CASE WHEN messages.edited_at IS NULL THEN excluded.content ELSE messages.content END,
			timestamp = excluded.timestamp, is_from_me = excluded.is_from_me,
			media_type = excluded.media_type, filename = excluded.filename, url = excluded.url,
			media_key = excluded.media_key, file_sha256 = excluded.file_sha256,
			file_enc_sha256 = excluded.file_enc_sha256, file_length = excluded.file_length,
			forwarding_score = COALESCE(excluded.forwarding_score, messages.forwarding_score)
		WHERE messages.deleted_at IS NULL`,
		m.ID, m.ChatJID, m.Sender, m.Content, m.Timestamp.Local(), m.IsFromMe, m.Type, m.Filename, m.URL,
		m.MediaKey, m.FileSHA256, m.FileEncSHA256, m.FileLength, m.ForwardingScore,
	)
	return err
}

const messageColumns = `id, chat_jid, COALESCE(sender, ''), COALESCE(content, ''), timestamp, is_from_me,
	COALESCE(media_type, ''), COALESCE(filename, ''), COALESCE(url, ''), media_key, file_sha256, file_enc_sha256,
	COALESCE(file_length, 0), COALESCE(forwarding_score, 0), deleted_at IS NOT NULL`

func (store *MessageStore) queryMessage(where string, args ...any) (storedMessage, error) {
	var m storedMessage
	err := store.db.QueryRow("SELECT "+messageColumns+" FROM messages WHERE "+where+" LIMIT 1", args...).Scan(
		&m.ID, &m.ChatJID, &m.Sender, &m.Content, &m.Timestamp, &m.IsFromMe,
		&m.Type, &m.Filename, &m.URL, &m.MediaKey, &m.FileSHA256, &m.FileEncSHA256,
		&m.FileLength, &m.ForwardingScore, &m.Deleted)
	return m, err
}

// Message loads a stored message; the error is sql.ErrNoRows when there is none.
func (store *MessageStore) Message(chatJID, id string) (storedMessage, error) {
	return store.queryMessage("id = ? AND chat_jid = ?", id, chatJID)
}

type messageRef struct {
	ChatJID   string `json:"chat_jid"`
	MessageID string `json:"message_id"`
}

// storedInChat loads the message a request names, with its chat JID.
func storedInChat(messageStore *MessageStore, ref messageRef) (storedMessage, types.JID, error) {
	chat, err := parseChatJID(ref.ChatJID)
	if err != nil {
		return storedMessage{}, chat, fmt.Errorf("invalid chat_jid: %w", err)
	}
	m, err := messageStore.Message(ref.ChatJID, ref.MessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return m, chat, fmt.Errorf("message not found: %s", ref.MessageID)
	}
	if err != nil {
		return m, chat, fmt.Errorf("failed to load message %s: %w", ref.MessageID, err)
	}
	return m, chat, nil
}

// MessageByID loads a stored message by its ID alone, from whichever chat has it.
func (store *MessageStore) MessageByID(id string) (storedMessage, error) {
	return store.queryMessage("id = ?", id)
}

// ApplyEdit replaces the text of a message, and ApplyRevoke empties a message deleted for everyone.
// Both change only a message by the same author, so someone else's edit or revoke (a group admin's
// delete included) is ignored. chats and authors list every JID or user the row may be stored under,
// since a contact can be keyed by phone number or by LID. fromMe matches the owner's messages instead
// of authors. They report whether a message changed.
func (store *MessageStore) ApplyEdit(chats []string, id string, fromMe bool, authors []string, content string, at time.Time) (bool, error) {
	return store.updateAuthored(chats, id, fromMe, authors, "content = ?, edited_at = ?", content, at.Local())
}

func (store *MessageStore) ApplyRevoke(chats []string, id string, fromMe bool, authors []string, at time.Time) (bool, error) {
	return store.updateAuthored(chats, id, fromMe, authors,
		"content = '', deleted_at = ?, url = NULL, media_key = NULL, file_sha256 = NULL, file_enc_sha256 = NULL, file_length = NULL", at.Local())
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
