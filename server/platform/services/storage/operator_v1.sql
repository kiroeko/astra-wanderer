CREATE TABLE operator_storage_receipts (
    actor_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(actor_id) = char_length(actor_id)),
    request_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(request_key) BETWEEN 1 AND 64 AND octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    result_revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(result_revision) IN (0, 26) AND octet_length(result_revision) = char_length(result_revision)),
    PRIMARY KEY (actor_id, request_key),
    FOREIGN KEY (actor_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE operator_storage_collection_grants (
    actor_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    collection_key VARCHAR(48) COLLATE "C" NOT NULL REFERENCES storage_index_scopes(collection_key),
    PRIMARY KEY (actor_id, collection_key)
);
CREATE INDEX operator_storage_collection_grants_collection ON operator_storage_collection_grants (collection_key);
