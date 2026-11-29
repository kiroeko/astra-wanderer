CREATE TABLE scoreboard_participants (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (id ~ '^[A-Za-z0-9_.-]{1,64}$'),
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    display_name VARCHAR(32),
    CHECK (display_name IS NOT NULL OR id = account_id)
);
CREATE INDEX scoreboard_participants_account ON scoreboard_participants (account_id);

CREATE VIEW scoreboard_participant_names AS
    SELECT p.id, COALESCE(p.display_name, a.display_name) AS name
    FROM scoreboard_participants p JOIN accounts a ON a.id = p.account_id;

CREATE TABLE scoreboards (
    id VARCHAR(26) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    board_key VARCHAR(64) COLLATE "C" NOT NULL UNIQUE CHECK (octet_length(board_key) = char_length(board_key)),
    name VARCHAR(32) NOT NULL,
    sort_order VARCHAR(16) COLLATE "C" NOT NULL CHECK (sort_order IN ('ascending', 'descending')),
    score_rule VARCHAR(16) COLLATE "C" NOT NULL CHECK (score_rule IN ('replace', 'best', 'increment', 'decrement')),
    reset_seconds BIGINT NOT NULL DEFAULT 0 CHECK (reset_seconds BETWEEN 0 AND 4294967295),
    reset_offset_seconds BIGINT NOT NULL DEFAULT 0 CHECK (reset_offset_seconds BETWEEN 0 AND 4294967295),
    reset_cron VARCHAR(128) COLLATE "C" NOT NULL DEFAULT '' CHECK (octet_length(reset_cron) = char_length(reset_cron)),
    max_submissions BIGINT NOT NULL DEFAULT 0 CHECK (max_submissions BETWEEN 0 AND 4294967295),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CHECK ((reset_seconds = 0 AND reset_offset_seconds = 0) OR (reset_cron = '' AND reset_offset_seconds < reset_seconds))
);

CREATE TABLE scoreboard_entries (
    board_id VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(board_id) = char_length(board_id)),
    window_id NUMERIC(20, 0) NOT NULL CHECK (window_id BETWEEN 0 AND 18446744073709551615),
    participant_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(participant_id) = char_length(participant_id)),
    score BIGINT NOT NULL,
    secondary_score BIGINT NOT NULL,
    submissions BIGINT NOT NULL CHECK (submissions BETWEEN 0 AND 4294967295),
    active BOOLEAN NOT NULL DEFAULT TRUE,
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    historical_score BIGINT CHECK (historical_score BETWEEN -9007199254740991 AND 9007199254740991),
    historical_secondary_score BIGINT CHECK (historical_secondary_score BETWEEN -9007199254740991 AND 9007199254740991),
    historical_hidden BOOLEAN NOT NULL DEFAULT FALSE,
    historical_revision BIGINT CHECK (historical_revision > revision),
    published_score BIGINT GENERATED ALWAYS AS (COALESCE(historical_score, score)) STORED,
    published_secondary_score BIGINT GENERATED ALWAYS AS (COALESCE(historical_secondary_score, secondary_score)) STORED,
    published_active BOOLEAN GENERATED ALWAYS AS (active AND NOT historical_hidden) STORED,
    PRIMARY KEY (board_id, window_id, participant_id),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE,
    FOREIGN KEY (participant_id) REFERENCES scoreboard_participants(id) ON DELETE CASCADE,
    CHECK (score BETWEEN -9007199254740991 AND 9007199254740991),
    CHECK (secondary_score BETWEEN -9007199254740991 AND 9007199254740991),
    CHECK ((historical_score IS NULL) = (historical_secondary_score IS NULL)),
    CHECK ((historical_revision IS NOT NULL) = (historical_score IS NOT NULL OR historical_hidden))
);
CREATE INDEX scoreboards_high ON scoreboard_entries (board_id, window_id, published_score DESC, published_secondary_score DESC, participant_id) WHERE published_active;
CREATE INDEX scoreboards_low ON scoreboard_entries (board_id, window_id, published_score, published_secondary_score, participant_id) WHERE published_active;
CREATE INDEX scoreboard_settlement_high ON scoreboard_entries (board_id, window_id, score DESC, secondary_score DESC, participant_id) WHERE active;
CREATE INDEX scoreboard_settlement_low ON scoreboard_entries (board_id, window_id, score, secondary_score, participant_id) WHERE active;
CREATE INDEX scoreboard_entries_participant_id_fk_idx ON scoreboard_entries (participant_id);

CREATE TABLE scoreboard_requests (
    board_id VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(board_id) = char_length(board_id)),
    request_key VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    participant_id VARCHAR(64) COLLATE "C" REFERENCES scoreboard_participants(id) ON DELETE SET NULL,
    response_data JSONB NULL,
    CHECK (participant_id IS NOT NULL OR response_data IS NULL),
    PRIMARY KEY (board_id, request_key),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE
);

CREATE INDEX scoreboard_requests_participant ON scoreboard_requests (participant_id);

-- Keep the digest and request key reserved while erasing the participant's response.
CREATE FUNCTION scoreboard_forget_participant_response() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.response_data := NULL;
    RETURN NEW;
END;
$$;
CREATE TRIGGER scoreboard_forget_participant_response BEFORE UPDATE OF participant_id ON scoreboard_requests
    FOR EACH ROW WHEN (NEW.participant_id IS NULL) EXECUTE FUNCTION scoreboard_forget_participant_response();

CREATE TABLE scoreboard_reset_listeners (
    board_id VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(board_id) = char_length(board_id)),
    listener_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(listener_key) = char_length(listener_key)),
    next_window_id NUMERIC(20, 0) NOT NULL CHECK (next_window_id BETWEEN 0 AND 18446744073709551615),
    next_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (board_id, listener_key),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE,
    CHECK (next_window_id > 0)
);
CREATE INDEX scoreboard_resets_due ON scoreboard_reset_listeners (listener_key, next_at, board_id);
