CREATE TABLE reward_outbox (
    result_id VARCHAR(128) COLLATE "C" PRIMARY KEY CHECK (octet_length(result_id) = char_length(result_id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    count_win BOOLEAN NOT NULL,
    tournament_id VARCHAR(64) COLLATE "C" NULL CHECK (tournament_id IS NULL OR NOT count_win),
    occurred_at TIMESTAMPTZ(6) NOT NULL,
    payload JSONB NOT NULL,
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    retry_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    attempt_count BIGINT NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    attempted_at TIMESTAMPTZ(6) NULL,
    failure_code VARCHAR(32) COLLATE "C" NULL,
    blocked_at TIMESTAMPTZ(6) NULL
);
CREATE INDEX reward_outbox_ready ON reward_outbox (retry_at, result_id) WHERE blocked_at IS NULL;
CREATE INDEX reward_outbox_mode ON reward_outbox (mode_key, count_win, occurred_at);

CREATE TABLE room_reward_receipts (
    result_id VARCHAR(160) COLLATE "C" NOT NULL CHECK (octet_length(result_id) = char_length(result_id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    gold BIGINT NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    PRIMARY KEY (result_id, character_id),
    FOREIGN KEY (result_id) REFERENCES room_reward_results(id),
    FOREIGN KEY (character_id) REFERENCES characters(id)
);
CREATE INDEX room_reward_receipts_character ON room_reward_receipts (character_id, result_id);
