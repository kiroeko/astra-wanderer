CREATE TABLE account_save_slots (
    owner_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    slot SMALLINT NOT NULL CHECK (slot BETWEEN 0 AND 63),
    revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (revision ~ '^[A-Z2-7]{26}$'),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    value_data JSON NOT NULL CHECK (octet_length(value_data::text) <= 16384),
    PRIMARY KEY (owner_id, slot)
);
