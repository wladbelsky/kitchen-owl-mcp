CREATE TABLE oauth_clients (
    id            TEXT PRIMARY KEY,
    secret_hash   TEXT NOT NULL DEFAULT '',
    name          TEXT NOT NULL DEFAULT '',
    redirect_uris TEXT NOT NULL,           -- JSON array
    created_at    INTEGER NOT NULL          -- unix milliseconds (all *_at columns)
);

CREATE TABLE oauth_grants (
    id                   TEXT PRIMARY KEY,
    client_id            TEXT NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
    kitchenowl_user_id   INTEGER NOT NULL,
    kitchenowl_username  TEXT NOT NULL,
    encrypted_token      BLOB NOT NULL,
    owns_token           INTEGER NOT NULL DEFAULT 1, -- 1: token was created by us and is revoked with the grant
    created_at           INTEGER NOT NULL,
    last_used_at         INTEGER NOT NULL
);
CREATE INDEX oauth_grants_client ON oauth_grants(client_id);

CREATE TABLE oauth_codes (
    hash           TEXT PRIMARY KEY,
    grant_id       TEXT NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
    client_id      TEXT NOT NULL,
    redirect_uri   TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    resource       TEXT NOT NULL DEFAULT '',
    scope          TEXT NOT NULL DEFAULT '',
    expires_at     INTEGER NOT NULL
);

CREATE TABLE oauth_tokens (
    hash       TEXT PRIMARY KEY,
    kind       TEXT NOT NULL CHECK (kind IN ('access', 'refresh')),
    grant_id   TEXT NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
    client_id  TEXT NOT NULL,
    resource   TEXT NOT NULL DEFAULT '',
    scope      TEXT NOT NULL DEFAULT '',
    expires_at INTEGER NOT NULL
);
CREATE INDEX oauth_tokens_grant ON oauth_tokens(grant_id);
CREATE INDEX oauth_tokens_expires ON oauth_tokens(expires_at);
