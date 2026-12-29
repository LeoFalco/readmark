-- Row level security on users, the polls a tenant sends with their votes, and a sequence number on
-- messages for the readers that follow new messages.

-- A user row is visible to its tenant, and to the login that authenticates it: the login sets
-- app.login_subject to '<provider>:<provider_user_id>' for one transaction to find the tenant of
-- that identity before it knows the tenant. Writes always need the tenant.
ALTER TABLE users ENABLE ROW LEVEL SECURITY;
ALTER TABLE users FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON users
	USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
		OR provider || ':' || provider_user_id = NULLIF(current_setting('app.login_subject', true), ''))
	WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- Polls sent through Readmark: a vote arrives encrypted and names its options by hash, so the
-- options are kept to decode the votes.
CREATE TABLE polls (
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	id text NOT NULL,
	chat_jid text NOT NULL,
	question text NOT NULL,
	options text[] NOT NULL,
	created_at timestamptz NOT NULL,
	PRIMARY KEY (tenant_id, id)
);

CREATE INDEX polls_chat ON polls (tenant_id, chat_jid, created_at);

-- The latest vote of each person. options NULL means the vote was withdrawn.
CREATE TABLE poll_votes (
	tenant_id uuid NOT NULL,
	poll_id text NOT NULL,
	-- The user part of the voter JID, and of its other address (phone number or LID) when known.
	voter text NOT NULL,
	voter_alt text,
	options text[],
	voted_at timestamptz NOT NULL,
	PRIMARY KEY (tenant_id, poll_id, voter),
	FOREIGN KEY (tenant_id, poll_id) REFERENCES polls (tenant_id, id) ON DELETE CASCADE
);

ALTER TABLE polls ENABLE ROW LEVEL SECURITY;
ALTER TABLE polls FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON polls
	USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
	WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

ALTER TABLE poll_votes ENABLE ROW LEVEL SECURITY;
ALTER TABLE poll_votes FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON poll_votes
	USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
	WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- Insertion order, so wait_for_messages resumes after the last message it returned.
ALTER TABLE messages ADD COLUMN seq bigint GENERATED ALWAYS AS IDENTITY;
CREATE INDEX messages_seq ON messages (tenant_id, seq);
