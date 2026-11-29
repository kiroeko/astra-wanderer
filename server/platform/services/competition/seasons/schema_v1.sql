CREATE TABLE ranked_modes (
    mode_key VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(mode_key) = char_length(mode_key))
);

CREATE TABLE seasons (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    name VARCHAR(32) NOT NULL,
    starts_at TIMESTAMPTZ(6) NOT NULL,
    ends_at TIMESTAMPTZ(6) NOT NULL,
    FOREIGN KEY (mode_key) REFERENCES ranked_modes(mode_key),
    CHECK (starts_at < ends_at)
);
CREATE INDEX seasons_schedule ON seasons (mode_key, starts_at, ends_at);

CREATE TABLE leaderboard_scores (
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    season_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(season_id) = char_length(season_id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    wins NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (wins BETWEEN 0 AND 18446744073709551615),
    PRIMARY KEY (mode_key, season_id, character_id),
    FOREIGN KEY (character_id) REFERENCES characters(id)
);
CREATE INDEX leaderboard_order ON leaderboard_scores (mode_key, season_id, wins DESC, character_id);
CREATE INDEX leaderboard_scores_character_id_fk_idx ON leaderboard_scores (character_id);
