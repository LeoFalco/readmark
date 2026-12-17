-- Tenants, their users and the per-tenant WhatsApp data. The data tables mirror the upstream
-- SQLite schema (internal/bridge/schema.sql) with tenant_id leading every key.

CREATE TABLE tenants (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	created_at timestamptz NOT NULL DEFAULT now(),
	-- The number being paired or paired, digits only.
	phone text,
	status text NOT NULL DEFAULT 'unpaired'
		CHECK (status IN ('unpaired', 'pairing', 'connected', 'disconnected', 'logged_out')),
	paired_at timestamptz,
	-- The whatsmeow device (whatsmeow_device.jid) of the tenant's session.
	device_jid text UNIQUE
);

CREATE TABLE users (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	provider text NOT NULL,
	provider_user_id text NOT NULL,
	email text,
	created_at timestamptz NOT NULL DEFAULT now(),
	UNIQUE (provider, provider_user_id)
);

CREATE INDEX users_tenant_id ON users (tenant_id);

CREATE TABLE chats (
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	jid text NOT NULL,
	-- A name of digits only is the number, stored until a real name is known.
	name text,
	last_message_time timestamptz,
	-- When the owner last read the chat, on the phone or another device.
	last_read timestamptz,
	PRIMARY KEY (tenant_id, jid)
);

CREATE TABLE messages (
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	id text NOT NULL,
	chat_jid text NOT NULL,
	-- The user part of the sender JID (phone number or LID), without the "@...".
	sender text,
	content text,
	timestamp timestamptz NOT NULL,
	is_from_me boolean NOT NULL DEFAULT false,
	media_type text,
	filename text,
	url text,
	media_key bytea,
	file_sha256 bytea,
	file_enc_sha256 bytea,
	file_length bigint,
	edited_at timestamptz,
	deleted_at timestamptz,
	-- How many times a received message was already forwarded, so forwarding it again counts up.
	forwarding_score integer,
	PRIMARY KEY (tenant_id, chat_jid, id),
	FOREIGN KEY (tenant_id, chat_jid) REFERENCES chats (tenant_id, jid) ON DELETE CASCADE
);

CREATE INDEX messages_chat_ts ON messages (tenant_id, chat_jid, timestamp);
-- The unread rule looks up the owner's last message in each chat.
CREATE INDEX messages_chat_mine_ts ON messages (tenant_id, chat_jid, is_from_me, timestamp);
-- Retention deletes by age.
CREATE INDEX messages_ts ON messages (timestamp);

-- The address book synced from the phone.
CREATE TABLE contacts (
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	jid text NOT NULL,
	first_name text,
	full_name text,
	push_name text,
	business_name text,
	updated_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (tenant_id, jid)
);

-- Row level security: a session sees only the rows of the tenant in app.tenant_id, which
-- db.WithTenant sets for one transaction. FORCE applies the policy to the table owner too
-- (superusers and BYPASSRLS roles still bypass it). NULLIF makes an unset or reset setting
-- match nothing instead of failing the uuid cast.
ALTER TABLE chats ENABLE ROW LEVEL SECURITY;
ALTER TABLE chats FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON chats
	USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
	WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

ALTER TABLE messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE messages FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON messages
	USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
	WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

ALTER TABLE contacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE contacts FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON contacts
	USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
	WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
