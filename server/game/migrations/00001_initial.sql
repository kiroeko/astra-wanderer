-- +goose Up

CREATE TABLE exploration_drops (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    room_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(room_id) = char_length(room_id)),
    map_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(map_key) = char_length(map_key)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    position_x INT NOT NULL,
    position_z INT NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    experience BIGINT NOT NULL,
    expires_at TIMESTAMPTZ(6) NOT NULL,
    claimed_at TIMESTAMPTZ(6) NULL,
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE CASCADE
);
CREATE INDEX exploration_room_drops ON exploration_drops (room_id, character_id, claimed_at, expires_at);
CREATE INDEX exploration_personal_map_drops ON exploration_drops (character_id, map_key, claimed_at, expires_at);

CREATE TABLE farm_actions (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    world_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(world_id) = char_length(world_id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    request_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_id) = char_length(request_id)),
    operation VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(operation) = char_length(operation)),
    plot VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(plot) = char_length(plot)),
    revision NUMERIC(20, 0) NOT NULL CHECK (revision BETWEEN 0 AND 18446744073709551615),
    delivered_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT farm_action_request UNIQUE (world_id, character_id, request_id),
    FOREIGN KEY (world_id) REFERENCES world_states(id) ON DELETE CASCADE,
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE CASCADE,
    CHECK (operation IN ('plant', 'harvest'))
);
CREATE INDEX farm_actions_character_id_fk_idx ON farm_actions (character_id);
