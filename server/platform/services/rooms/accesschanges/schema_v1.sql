CREATE TABLE room_access_changes (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL UNIQUE CHECK (revision > 0)
);
