-- Authentication: login identities, web sessions, the OAuth 2.1 authorization server for MCP
-- clients and personal API tokens.
--
-- These tables are looked up by provider id or by token hash before the tenant is known, so they
-- have no row level security. Every secret (session, code, access, refresh and API token) is stored
-- only as the SHA-256 of its plaintext, and every lookup checks expiry and revocation.

-- The login identities (GitHub or Google account) and the user and tenant each one maps to. Login
-- reads this table to find the user without a tenant context, so it works whether or not users has
-- row level security; the users row itself is written inside db.WithTenant.
CREATE TABLE identities (
	provider text NOT NULL,
	provider_user_id text NOT NULL,
	user_id uuid NOT NULL UNIQUE REFERENCES users ON DELETE CASCADE,
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	email text,
	created_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (provider, provider_user_id)
);

CREATE INDEX identities_tenant_id ON identities (tenant_id);

-- Browser sessions of the panel and the consent screen. The cookie carries the token, signed.
CREATE TABLE web_sessions (
	hash bytea PRIMARY KEY,
	user_id uuid NOT NULL REFERENCES users ON DELETE CASCADE,
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	created_at timestamptz NOT NULL DEFAULT now(),
	expires_at timestamptz NOT NULL,
	revoked_at timestamptz
);

CREATE INDEX web_sessions_expires_at ON web_sessions (expires_at);

-- Clients registered with dynamic client registration (RFC 7591). Public clients only: they
-- authenticate with PKCE, never with a secret (token_endpoint_auth_method none).
CREATE TABLE oauth_clients (
	client_id text PRIMARY KEY,
	name text NOT NULL,
	redirect_uris text[] NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now()
);

-- Authorization codes: single use, short lived. family_id records the tokens issued from the code,
-- so a replayed code revokes them.
CREATE TABLE oauth_codes (
	hash bytea PRIMARY KEY,
	client_id text NOT NULL REFERENCES oauth_clients ON DELETE CASCADE,
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	user_id uuid NOT NULL REFERENCES users ON DELETE CASCADE,
	redirect_uri text NOT NULL,
	code_challenge text NOT NULL,
	scopes text[] NOT NULL,
	resource text,
	created_at timestamptz NOT NULL DEFAULT now(),
	expires_at timestamptz NOT NULL,
	used boolean NOT NULL DEFAULT false,
	family_id uuid
);

CREATE INDEX oauth_codes_expires_at ON oauth_codes (expires_at);

-- Access and refresh token pairs. Refreshing marks the old pair's refresh token used and issues a
-- new pair in the same family; presenting a used refresh token revokes the whole family. A family
-- is one grant: what the panel lists and revokes.
CREATE TABLE oauth_tokens (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	family_id uuid NOT NULL,
	access_hash bytea NOT NULL UNIQUE,
	refresh_hash bytea NOT NULL UNIQUE,
	client_id text NOT NULL REFERENCES oauth_clients ON DELETE CASCADE,
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	user_id uuid NOT NULL REFERENCES users ON DELETE CASCADE,
	scopes text[] NOT NULL,
	-- When the user consented: carried over on every refresh.
	granted_at timestamptz NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	expires_at timestamptz NOT NULL,
	refresh_expires_at timestamptz NOT NULL,
	refresh_used_at timestamptz,
	revoked_at timestamptz
);

CREATE INDEX oauth_tokens_family_id ON oauth_tokens (family_id);
CREATE INDEX oauth_tokens_tenant_id ON oauth_tokens (tenant_id);

-- Personal API tokens created in the panel. They do not expire; they are revoked.
CREATE TABLE api_tokens (
	id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	hash bytea NOT NULL UNIQUE,
	tenant_id uuid NOT NULL REFERENCES tenants ON DELETE CASCADE,
	user_id uuid REFERENCES users ON DELETE SET NULL,
	name text NOT NULL,
	scopes text[] NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	last_used_at timestamptz,
	revoked_at timestamptz
);

CREATE INDEX api_tokens_tenant_id ON api_tokens (tenant_id);
