-- messages.db: written by the bridge, read by the MCP server (packages/mcp) and its tests.
-- Times are stored as text in local time with the offset, and SQL compares them as text.

CREATE TABLE IF NOT EXISTS chats (
	jid TEXT PRIMARY KEY,
	-- A name of digits only is the number, stored until a real name is known; readers replace it with the address book name.
	name TEXT,
	last_message_time TIMESTAMP,
	-- When the owner last read the chat, on the phone or another device.
	last_read TIMESTAMP
);

CREATE TABLE IF NOT EXISTS messages (
	id TEXT,
	chat_jid TEXT,
	-- The user part of the sender JID (phone number or LID), without the "@...".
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
	edited_at TIMESTAMP,
	deleted_at TIMESTAMP,
	-- How many times a received message was already forwarded, so forwarding it again counts up.
	forwarding_score INTEGER,
	PRIMARY KEY (id, chat_jid),
	FOREIGN KEY (chat_jid) REFERENCES chats(jid)
);

CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, timestamp);
-- The unread rule looks up the owner's last message in each chat.
CREATE INDEX IF NOT EXISTS idx_messages_chat_mine_ts ON messages(chat_jid, is_from_me, timestamp);

-- Polls sent by the bridge and the latest vote of each person. A vote arrives encrypted and can be read only with the poll secret.
CREATE TABLE IF NOT EXISTS polls (id TEXT PRIMARY KEY, chat_jid TEXT, question TEXT, options TEXT, created_at TIMESTAMP);
CREATE TABLE IF NOT EXISTS poll_votes (poll_id TEXT, voter TEXT, voter_alt TEXT, options TEXT, voted_at TIMESTAMP, PRIMARY KEY (poll_id, voter));

-- Incoming messages received after the owner's last read or the owner's last message in the chat, whichever is later.
DROP VIEW IF EXISTS unread_messages;
CREATE VIEW unread_messages AS
SELECT m.* FROM messages m JOIN chats c ON c.jid = m.chat_jid
WHERE m.is_from_me = 0
  AND m.timestamp > COALESCE(MAX(
        COALESCE(c.last_read, ''),
        COALESCE((SELECT MAX(timestamp) FROM messages WHERE chat_jid = m.chat_jid AND is_from_me = 1), '')
      ), '');
