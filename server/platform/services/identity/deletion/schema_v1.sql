CREATE TABLE account_deletions (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    request_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(request_hash) = 32),
    requested_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    retry_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    completed_at TIMESTAMPTZ(6) NULL
);
CREATE INDEX account_deletions_pending ON account_deletions (retry_at, account_id) WHERE completed_at IS NULL;
CREATE INDEX account_deletions_completed ON account_deletions (completed_at) WHERE completed_at IS NOT NULL;
