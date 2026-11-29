CREATE TABLE room_reward_results (
    id VARCHAR(160) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    room_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(room_id) = char_length(room_id)),
    room_epoch NUMERIC(20, 0) NOT NULL CHECK (room_epoch BETWEEN 0 AND 18446744073709551615),
    tick NUMERIC(20, 0) NOT NULL CHECK (tick BETWEEN 0 AND 18446744073709551615),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    digest BYTEA NOT NULL CHECK (octet_length(digest) = 32),
    committed_at TIMESTAMPTZ(6) NULL
);
CREATE INDEX room_reward_results_recovery_boundary ON room_reward_results (room_id, room_epoch, tick);
