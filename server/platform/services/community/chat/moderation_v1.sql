CREATE TABLE operator_chat_removal_receipts (
    actor_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    request_key VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    removed INTEGER CHECK (removed BETWEEN 0 AND 100),
    more BOOLEAN,
    PRIMARY KEY (actor_id, request_key),
    CHECK ((removed IS NULL) = (more IS NULL))
);
