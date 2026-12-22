-- Display name and picture of the login identity, shown in the panel's menu. Filled at each login.
ALTER TABLE identities ADD COLUMN name text, ADD COLUMN avatar_url text;
