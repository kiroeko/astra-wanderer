CREATE TABLE account_deletions (
    request_hash BYTEA PRIMARY KEY CHECK (octet_length(request_hash) = 32),
    account_id VARCHAR(64) COLLATE "C" UNIQUE REFERENCES accounts(id) ON DELETE SET NULL,
    operator_receipt VARCHAR(32) COLLATE "C" UNIQUE,
    requested_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    purge_after TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    cancel_until TIMESTAMPTZ(6),
    retry_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    completed_at TIMESTAMPTZ(6),
    cancelled_at TIMESTAMPTZ(6),
    CHECK (cancel_until IS NULL OR cancel_until = purge_after),
    CHECK (completed_at IS NULL OR cancelled_at IS NULL)
);
CREATE INDEX account_deletions_pending ON account_deletions (purge_after, retry_at) WHERE account_id IS NOT NULL;
CREATE INDEX account_deletions_terminal ON account_deletions (COALESCE(completed_at, cancelled_at)) WHERE account_id IS NULL;
