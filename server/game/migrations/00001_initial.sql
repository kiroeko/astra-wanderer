-- +goose NO TRANSACTION
-- +goose Up

CREATE TABLE IF NOT EXISTS exploration_drops (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    room_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    map_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    position_x INT NOT NULL,
    position_z INT NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    experience BIGINT NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    claimed_at DATETIME(6) NULL,
    INDEX exploration_room_drops (room_id, character_id, claimed_at, expires_at),
    INDEX exploration_personal_map_drops (character_id, map_key, claimed_at, expires_at),
    FOREIGN KEY (character_id) REFERENCES characters(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS farm_actions (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    world_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_id VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    operation VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    plot VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    revision BIGINT UNSIGNED NOT NULL,
    delivered_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY farm_action_request (world_id, character_id, request_id),
    FOREIGN KEY (world_id) REFERENCES world_states(id),
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (operation IN ('plant', 'harvest'))
) ENGINE=InnoDB;
