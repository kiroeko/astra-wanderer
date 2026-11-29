CREATE TABLE multi_update_receipts (
    request_key VARCHAR(96) COLLATE "C" PRIMARY KEY CHECK (octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    response_data JSONB NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX multi_update_receipts_wallet_targets ON multi_update_receipts
    USING gin ((response_data #> '{result,wallets}') jsonb_path_ops);
CREATE INDEX multi_update_receipts_storage_targets ON multi_update_receipts
    USING gin ((response_data #> '{result,writes}') jsonb_path_ops);
