CREATE TABLE tournament_series (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    series_key VARCHAR(64) COLLATE "C" NOT NULL UNIQUE CHECK (octet_length(series_key) = char_length(series_key)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    name VARCHAR(32) NOT NULL,
    starts_at TIMESTAMPTZ(6) NOT NULL,
    ends_at TIMESTAMPTZ(6) NULL,
    duration_seconds BIGINT NOT NULL CHECK (duration_seconds BETWEEN 0 AND 4294967295),
    reset_seconds BIGINT NOT NULL DEFAULT 0 CHECK (reset_seconds BETWEEN 0 AND 4294967295),
    reset_offset_seconds BIGINT NOT NULL DEFAULT 0 CHECK (reset_offset_seconds BETWEEN 0 AND 4294967295),
    reset_cron VARCHAR(128) COLLATE "C" NOT NULL DEFAULT '' CHECK (octet_length(reset_cron) = char_length(reset_cron)),
    max_entrants BIGINT NOT NULL DEFAULT 0 CHECK (max_entrants BETWEEN 0 AND 4294967295),
    max_attempts BIGINT NOT NULL DEFAULT 0 CHECK (max_attempts BETWEEN 0 AND 4294967295),
    scoring VARCHAR(5) COLLATE "C" NOT NULL DEFAULT 'wins' CHECK (scoring IN ('wins', 'score')),
    sort_order VARCHAR(10) COLLATE "C" NOT NULL DEFAULT 'descending' CHECK (sort_order IN ('ascending', 'descending')),
    score_rule VARCHAR(10) COLLATE "C" NOT NULL DEFAULT 'increment' CHECK (score_rule IN ('replace', 'best', 'increment', 'decrement')),
    reward_gold BIGINT NOT NULL,
    reward_item VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(reward_item) = char_length(reward_item)),
    reward_qty BIGINT NOT NULL,
    next_starts_at TIMESTAMPTZ(6) NULL,
    last_scan_at TIMESTAMPTZ(6) NULL,
    CHECK (ends_at IS NULL OR starts_at < ends_at),
    CHECK (duration_seconds > 0),
    CHECK (scoring = 'score' OR (sort_order = 'descending' AND score_rule = 'increment')),
    CHECK ((reset_cron <> '' AND reset_seconds = 0 AND reset_offset_seconds = 0) OR
        (reset_cron = '' AND reset_offset_seconds < reset_seconds))
);
CREATE INDEX tournament_series_due ON tournament_series (next_starts_at, id);

CREATE TABLE tournaments (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    name VARCHAR(32) NOT NULL,
    starts_at TIMESTAMPTZ(6) NOT NULL,
    ends_at TIMESTAMPTZ(6) NOT NULL,
    max_entrants BIGINT NOT NULL DEFAULT 0 CHECK (max_entrants BETWEEN 0 AND 4294967295),
    max_attempts BIGINT NOT NULL DEFAULT 0 CHECK (max_attempts BETWEEN 0 AND 4294967295),
    scoring VARCHAR(5) COLLATE "C" NOT NULL DEFAULT 'wins' CHECK (scoring IN ('wins', 'score')),
    sort_order VARCHAR(10) COLLATE "C" NOT NULL DEFAULT 'descending' CHECK (sort_order IN ('ascending', 'descending')),
    score_rule VARCHAR(10) COLLATE "C" NOT NULL DEFAULT 'increment' CHECK (score_rule IN ('replace', 'best', 'increment', 'decrement')),
    entrant_count NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (entrant_count BETWEEN 0 AND 18446744073709551615),
    open_event_queued BOOLEAN NOT NULL DEFAULT FALSE,
    reward_gold BIGINT NOT NULL,
    reward_item VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(reward_item) = char_length(reward_item)),
    reward_qty BIGINT NOT NULL,
    winner_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(winner_id) = char_length(winner_id)),
    settled_at TIMESTAMPTZ(6) NULL,
    canceled_at TIMESTAMPTZ(6) NULL,
    settlement_retry_at TIMESTAMPTZ(6) NULL,
    payout_completed_at TIMESTAMPTZ(6) NULL CHECK (payout_completed_at IS NULL OR settled_at IS NOT NULL),
    series_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(series_id) = char_length(series_id)),
    one_off_name VARCHAR(32) COLLATE astra_display_name GENERATED ALWAYS AS (CASE WHEN series_id IS NULL THEN name END) STORED,
    CONSTRAINT tournament_schedule UNIQUE (mode_key, starts_at, one_off_name),
    CONSTRAINT tournament_series_start UNIQUE (series_id, starts_at),
    FOREIGN KEY (winner_id) REFERENCES characters(id),
    FOREIGN KEY (series_id) REFERENCES tournament_series(id),
    UNIQUE (id, scoring, sort_order),
    CHECK (starts_at < ends_at),
    CHECK (scoring = 'score' OR (sort_order = 'descending' AND score_rule = 'increment')),
    CHECK (canceled_at IS NULL OR (settled_at IS NULL AND winner_id IS NULL)),
    CHECK (max_entrants = 0 OR entrant_count <= max_entrants)
);
CREATE INDEX tournament_mode ON tournaments (mode_key, starts_at, ends_at);
CREATE INDEX tournament_operator_directory ON tournaments (starts_at DESC, id DESC);
CREATE INDEX tournament_settlement ON tournaments ((COALESCE(settlement_retry_at, ends_at)), id)
    WHERE settled_at IS NULL AND canceled_at IS NULL;
CREATE INDEX tournament_open_schedule ON tournaments (starts_at, id) WHERE NOT open_event_queued AND canceled_at IS NULL;
CREATE INDEX tournaments_winner_id_fk_idx ON tournaments (winner_id);

CREATE TABLE tournament_entries (
    tournament_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(tournament_id) = char_length(tournament_id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    joined_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    scoring VARCHAR(5) COLLATE "C" NOT NULL DEFAULT 'wins',
    sort_order VARCHAR(10) COLLATE "C" NOT NULL DEFAULT 'descending',
    score BIGINT CHECK (score BETWEEN -9007199254740991 AND 9007199254740991),
    secondary_score BIGINT CHECK (secondary_score BETWEEN -9007199254740991 AND 9007199254740991),
    wins NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (wins BETWEEN 0 AND 18446744073709551615),
    attempts_used NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (attempts_used BETWEEN 0 AND 18446744073709551615),
    extra_attempts BIGINT NOT NULL DEFAULT 0 CHECK (extra_attempts BETWEEN 0 AND 4294967295),
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    disqualified BOOLEAN NOT NULL DEFAULT FALSE,
    historical_wins NUMERIC(20, 0) CHECK (historical_wins BETWEEN 0 AND attempts_used),
    historical_score BIGINT CHECK (historical_score BETWEEN -9007199254740991 AND 9007199254740991),
    historical_secondary_score BIGINT CHECK (historical_secondary_score BETWEEN -9007199254740991 AND 9007199254740991),
    historical_hidden BOOLEAN NOT NULL DEFAULT FALSE,
    historical_revision BIGINT CHECK (historical_revision > revision),
    published_wins NUMERIC(20, 0) GENERATED ALWAYS AS (COALESCE(historical_wins, wins)) STORED,
    published_hidden BOOLEAN GENERATED ALWAYS AS (disqualified OR historical_hidden) STORED,
    ranked BOOLEAN GENERATED ALWAYS AS (NOT disqualified AND (scoring = 'wins' OR score IS NOT NULL)) STORED,
    published_ranked BOOLEAN GENERATED ALWAYS AS (
        NOT disqualified AND NOT historical_hidden AND (scoring = 'wins' OR score IS NOT NULL)) STORED,
    rank_primary NUMERIC(20, 0) GENERATED ALWAYS AS (
        CASE WHEN scoring = 'wins' THEN -wins
            WHEN sort_order = 'ascending' THEN COALESCE(score, 0)
            ELSE -COALESCE(score, 0) END) STORED,
    rank_secondary BIGINT GENERATED ALWAYS AS (
        CASE WHEN sort_order = 'ascending' THEN COALESCE(secondary_score, 0) ELSE -COALESCE(secondary_score, 0) END) STORED,
    published_primary NUMERIC(20, 0) GENERATED ALWAYS AS (
        CASE WHEN scoring = 'wins' THEN -COALESCE(historical_wins, wins)
            WHEN sort_order = 'ascending' THEN COALESCE(historical_score, score, 0)
            ELSE -COALESCE(historical_score, score, 0) END) STORED,
    published_secondary BIGINT GENERATED ALWAYS AS (
        CASE WHEN sort_order = 'ascending' THEN COALESCE(historical_secondary_score, secondary_score, 0)
            ELSE -COALESCE(historical_secondary_score, secondary_score, 0) END) STORED,
    PRIMARY KEY (tournament_id, character_id),
    FOREIGN KEY (tournament_id, scoring, sort_order) REFERENCES tournaments(id, scoring, sort_order) ON DELETE CASCADE,
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK ((historical_revision IS NOT NULL) = (historical_wins IS NOT NULL OR historical_score IS NOT NULL OR historical_hidden)),
    CHECK ((score IS NULL) = (secondary_score IS NULL)),
    CHECK ((historical_score IS NULL) = (historical_secondary_score IS NULL)),
    CHECK (historical_score IS NULL OR score IS NOT NULL),
    CHECK ((scoring = 'wins' AND score IS NULL AND wins <= attempts_used)
        OR (scoring = 'score' AND wins = 0 AND historical_wins IS NULL))
);
CREATE INDEX tournament_rank ON tournament_entries (tournament_id, rank_primary, rank_secondary, character_id) WHERE ranked;
CREATE INDEX tournament_public_rank ON tournament_entries (tournament_id, published_primary, published_secondary, character_id) WHERE published_ranked;
CREATE INDEX tournament_operator_rank ON tournament_entries (tournament_id, (NOT published_ranked), published_primary, published_secondary, character_id);
CREATE INDEX tournament_entries_character_id_fk_idx ON tournament_entries (character_id);

CREATE TABLE tournament_entry_operations (
    tournament_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(tournament_id) = char_length(tournament_id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    request_key VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    response_data JSONB NOT NULL CHECK (jsonb_typeof(response_data) = 'object'),
    PRIMARY KEY (tournament_id, character_id, request_key),
    FOREIGN KEY (tournament_id, character_id) REFERENCES tournament_entries(tournament_id, character_id) ON DELETE CASCADE
);

CREATE TABLE tournament_lifecycle_listeners (
    listener_key VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(listener_key) = char_length(listener_key)),
    registered_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX tournament_listener_boundary ON tournament_lifecycle_listeners (registered_at, listener_key);

CREATE TABLE tournament_lifecycle_deliveries (
    tournament_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(tournament_id) = char_length(tournament_id)),
    listener_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(listener_key) = char_length(listener_key)),
    phase VARCHAR(16) COLLATE "C" NOT NULL CHECK (phase IN ('open', 'end')),
    next_at TIMESTAMPTZ(6) NOT NULL,
    completed_at TIMESTAMPTZ(6) NULL,
    PRIMARY KEY (tournament_id, listener_key, phase),
    FOREIGN KEY (tournament_id) REFERENCES tournaments(id) ON DELETE CASCADE,
    FOREIGN KEY (listener_key) REFERENCES tournament_lifecycle_listeners(listener_key)
);
CREATE INDEX tournament_lifecycle_due ON tournament_lifecycle_deliveries (listener_key, completed_at, next_at, tournament_id);
