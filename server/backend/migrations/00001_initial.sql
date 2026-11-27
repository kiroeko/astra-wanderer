-- +goose NO TRANSACTION
-- +goose Up

CREATE TABLE IF NOT EXISTS accounts (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    email VARCHAR(254) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    display_name VARCHAR(32) NOT NULL,
    password_hash VARBINARY(128) NOT NULL,
    role VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'player',
    banned_until DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    CHECK (role IN ('player', 'moderator', 'operator', 'admin'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS auth_sessions (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    access_hash BINARY(32) NOT NULL UNIQUE,
    refresh_hash BINARY(32) NOT NULL UNIQUE,
    access_expires DATETIME(6) NOT NULL,
    refresh_expires DATETIME(6) NOT NULL,
    revoked_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX auth_sessions_expiry (refresh_expires),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS characters (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    name VARCHAR(32) NOT NULL,
    template_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    save_data JSON NOT NULL,
    save_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    UNIQUE KEY characters_account_name (account_id, name),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS account_presence (
    session_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    INDEX presence_account_expiry (account_id, expires_at),
    INDEX presence_expiry (expires_at),
    FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS parties (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    leader_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    capacity TINYINT UNSIGNED NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    FOREIGN KEY (leader_id) REFERENCES accounts(id),
    CHECK (capacity BETWEEN 2 AND 8)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS party_members (
    party_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ready BOOLEAN NOT NULL DEFAULT FALSE,
    joined_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (party_id, account_id),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE SET NULL
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS party_invites (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    party_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    inviter_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    target_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    UNIQUE KEY party_invite_target (party_id, target_id),
    INDEX party_invites_inbox (target_id, expires_at),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE,
    FOREIGN KEY (inviter_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS wallets (
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    gold BIGINT NOT NULL DEFAULT 0,
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (gold BETWEEN 0 AND 1000000000000)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS item_stacks (
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    PRIMARY KEY (character_id, item_key),
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (quantity BETWEEN 0 AND 1000000000000)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS battle_results (
    id VARCHAR(160) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    room_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    room_epoch BIGINT UNSIGNED NOT NULL,
    tick BIGINT UNSIGNED NOT NULL,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    digest BINARY(32) NOT NULL,
    committed_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS battle_rewards (
    result_id VARCHAR(160) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    gold BIGINT NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    PRIMARY KEY (result_id, character_id),
    INDEX battle_rewards_character (character_id, result_id),
    FOREIGN KEY (result_id) REFERENCES battle_results(id),
    FOREIGN KEY (character_id) REFERENCES characters(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS trade_offers (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    seller_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    buyer_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    price BIGINT NOT NULL,
    status VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'open',
    request_id VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY trade_seller_request (seller_id, request_id),
    INDEX trades_for_buyer (buyer_id, created_at),
    INDEX trades_for_seller (seller_id, created_at),
    FOREIGN KEY (seller_id) REFERENCES characters(id),
    FOREIGN KEY (buyer_id) REFERENCES characters(id),
    CHECK (status IN ('open', 'accepted', 'cancelled')),
    CHECK (quantity > 0 AND price >= 0 AND seller_id <> buyer_id)
) ENGINE=InnoDB;
