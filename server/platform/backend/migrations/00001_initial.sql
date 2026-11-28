-- +goose NO TRANSACTION
-- +goose Up

CREATE TABLE IF NOT EXISTS operator_acl_templates (
    template_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    name VARCHAR(32) NOT NULL,
    description VARCHAR(256) NOT NULL,
    permissions JSON NOT NULL,
    revision CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    CHECK (JSON_TYPE(permissions) = 'ARRAY')
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS accounts (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    email VARCHAR(254) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    display_name VARCHAR(32) NOT NULL,
    password_hash VARBINARY(128) NOT NULL,
    operator_mfa_required BOOLEAN NOT NULL DEFAULT FALSE,
    operator_password_failures TINYINT UNSIGNED NOT NULL DEFAULT 0,
    operator_password_window DATETIME(6) NULL,
    operator_password_lock DATETIME(6) NULL,
    operator_acl_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NULL,
    role VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'player',
    banned_until DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX accounts_staff (role, id),
    FOREIGN KEY (operator_acl_key) REFERENCES operator_acl_templates(template_key),
    CHECK (role IN ('player', 'moderator', 'operator', 'admin'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS auth_sessions (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    scope VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'game',
    platform_key VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NULL,
    access_hash BINARY(32) NOT NULL UNIQUE,
    refresh_hash BINARY(32) NOT NULL UNIQUE,
    access_expires DATETIME(6) NOT NULL,
    refresh_expires DATETIME(6) NOT NULL,
    revoked_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX auth_sessions_expiry (refresh_expires),
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (scope IN ('game', 'operator'))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS platform_identities (
    provider_key VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    external_id VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    PRIMARY KEY (provider_key, external_id),
    UNIQUE KEY platform_account (provider_key, account_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS operator_factors (
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    seed VARBINARY(64) NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    last_counter BIGINT NOT NULL DEFAULT -1,
    failed_attempts TINYINT UNSIGNED NOT NULL DEFAULT 0,
    attempt_until DATETIME(6) NULL,
    challenge_hash BINARY(32) NULL UNIQUE,
    credential_hash BINARY(32) NULL,
    challenge_expires DATETIME(6) NULL,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS operator_recovery_codes (
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    code_hash BINARY(32) NOT NULL,
    PRIMARY KEY (account_id, code_hash),
    FOREIGN KEY (account_id) REFERENCES operator_factors(account_id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS password_resets (
    token_hash BINARY(32) PRIMARY KEY,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX password_resets_account (account_id, created_at),
    INDEX password_resets_expiry (expires_at),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS operator_password_resets (
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    token_hash BINARY(32) NOT NULL UNIQUE,
    expires_at DATETIME(6) NOT NULL,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS operator_invitations (
    email VARCHAR(254) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    id CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    inviter_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    display_name VARCHAR(32) NOT NULL,
    role VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    template_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    template_revision CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    mfa_required BOOLEAN NOT NULL,
    token_hash BINARY(32) NOT NULL UNIQUE,
    expires_at DATETIME(6) NOT NULL,
    INDEX operator_invitations_expiry (expires_at),
    FOREIGN KEY (inviter_id) REFERENCES accounts(id),
    CHECK (role IN ('moderator', 'operator'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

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

CREATE TABLE IF NOT EXISTS storage_objects (
    collection_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    owner_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    object_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    format_version INT UNSIGNED NOT NULL,
    revision CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    value_data JSON NOT NULL,
    read_access TINYINT UNSIGNED NOT NULL DEFAULT 0,
    server_write_only BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (collection_key, owner_id, object_key),
    FOREIGN KEY (owner_id) REFERENCES accounts(id) ON DELETE CASCADE,
    CHECK (read_access <= 2)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS storage_index_scopes (
    collection_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS storage_index_definitions (
    collection_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    index_name VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    json_path VARCHAR(192) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    value_kind ENUM('string','number') NOT NULL,
    PRIMARY KEY (collection_key, index_name),
    FOREIGN KEY (collection_key) REFERENCES storage_index_scopes(collection_key)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS storage_index_values (
    collection_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    index_name VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    owner_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    object_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    text_value VARBINARY(256) NULL,
    number_value DOUBLE NULL,
    PRIMARY KEY (collection_key, index_name, owner_id, object_key),
    INDEX storage_text_search (collection_key, index_name, text_value, owner_id, object_key),
    INDEX storage_number_search (collection_key, index_name, number_value, owner_id, object_key),
    FOREIGN KEY (collection_key, index_name) REFERENCES storage_index_definitions(collection_key, index_name) ON DELETE CASCADE,
    FOREIGN KEY (collection_key, owner_id, object_key) REFERENCES storage_objects(collection_key, owner_id, object_key) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS world_states (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    owner_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    format_version INT UNSIGNED NOT NULL,
    revision BIGINT UNSIGNED NOT NULL DEFAULT 1,
    state_data JSON NOT NULL,
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    UNIQUE KEY world_owner_mode (owner_id, mode_key),
    FOREIGN KEY (owner_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_hosts (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    incarnation CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    api_origin VARCHAR(512) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    udp_endpoint VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    direct_ip BOOLEAN NOT NULL,
    udp_identity VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
    accepts_rooms BOOLEAN NOT NULL DEFAULT TRUE,
    lease_until DATETIME(6) NOT NULL,
    INDEX room_hosts_expiry (lease_until)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS hosted_rooms (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    host_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    owner_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    parent_room_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    world_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    request_id VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NULL,
    create_request JSON NULL,
    unlisted BOOLEAN NOT NULL,
    snapshot JSON NOT NULL,
    UNIQUE KEY hosted_room_request (owner_id, request_id),
    INDEX hosted_rooms_mode (unlisted, mode_key, id),
    UNIQUE KEY hosted_rooms_passage (parent_room_id, mode_key),
    UNIQUE KEY hosted_rooms_world (world_id),
    FOREIGN KEY (host_id) REFERENCES room_hosts(id) ON DELETE CASCADE,
    FOREIGN KEY (owner_id) REFERENCES accounts(id),
    FOREIGN KEY (world_id) REFERENCES world_states(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS hosted_seats (
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    room_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    FOREIGN KEY (character_id) REFERENCES characters(id),
    FOREIGN KEY (room_id) REFERENCES hosted_rooms(id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_join_claims (
    filter_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    token VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    INDEX room_join_claims_expiry (expires_at)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS parties (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    leader_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    capacity TINYINT UNSIGNED NOT NULL,
    join_policy VARCHAR(8) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'invite',
    listed BOOLEAN NOT NULL DEFAULT FALSE,
    labels JSON NOT NULL DEFAULT (JSON_OBJECT()),
    relay_sequence BIGINT UNSIGNED NOT NULL DEFAULT 0,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX parties_listed (listed, id),
    FOREIGN KEY (leader_id) REFERENCES accounts(id),
    CHECK (capacity BETWEEN 2 AND 8),
    CHECK (join_policy IN ('invite', 'approval', 'open'))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS party_members (
    party_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    member_instance VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    ready BOOLEAN NOT NULL DEFAULT FALSE,
    joined_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (party_id, account_id),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE SET NULL
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS party_data_messages (
    party_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    sequence BIGINT UNSIGNED NOT NULL,
    sender_account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    sender_session_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    op_code BIGINT NOT NULL,
    payload VARBINARY(4096) NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (party_id, sequence),
    INDEX party_data_expiry (created_at),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE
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

CREATE TABLE IF NOT EXISTS party_join_requests (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    party_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    created_at DATETIME(6) NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    UNIQUE KEY party_join_request_member (party_id, account_id),
    INDEX party_join_request_account (account_id, expires_at),
    INDEX party_join_request_expiry (expires_at),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS match_tickets (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    party_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    batch_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    match_state VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    payload JSON NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    expires_at DATETIME(6) NOT NULL,
    retry_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    confirm_until DATETIME(6) NULL,
    INDEX match_queue (match_state, mode_key, created_at, id),
    INDEX match_batch (batch_id, match_state),
    INDEX match_party (party_id, match_state),
    INDEX match_expiry (expires_at),
    INDEX match_retry (match_state, retry_at),
    INDEX match_confirm_deadline (match_state, confirm_until, batch_id),
    CHECK (match_state IN ('queued', 'confirming', 'preparing', 'allocating', 'matched', 'failed'))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS match_ticket_members (
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    ticket_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    slot TINYINT UNSIGNED NOT NULL,
    confirmed_at DATETIME(6) NULL,
    UNIQUE KEY match_ticket_slot (ticket_id, slot),
    FOREIGN KEY (ticket_id) REFERENCES match_tickets(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (slot < 64)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS wallets (
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    gold BIGINT NOT NULL DEFAULT 0,
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (gold BETWEEN 0 AND 1000000000000)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS reward_outbox (
    result_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    count_win BOOLEAN NOT NULL,
    occurred_at DATETIME(6) NOT NULL,
    payload JSON NOT NULL,
    payload_hash BINARY(32) NOT NULL,
    retry_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX reward_outbox_ready (retry_at, result_id),
    INDEX reward_outbox_mode (mode_key, count_win, occurred_at)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS item_stacks (
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    PRIMARY KEY (character_id, item_key),
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (quantity BETWEEN 0 AND 1000000000000)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_reward_results (
    id VARCHAR(160) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    room_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    room_epoch BIGINT UNSIGNED NOT NULL,
    tick BIGINT UNSIGNED NOT NULL,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    digest BINARY(32) NOT NULL,
    committed_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS room_reward_receipts (
    result_id VARCHAR(160) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    gold BIGINT NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    PRIMARY KEY (result_id, character_id),
    INDEX room_reward_receipts_character (character_id, result_id),
    FOREIGN KEY (result_id) REFERENCES room_reward_results(id),
    FOREIGN KEY (character_id) REFERENCES characters(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS operator_grants (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    operator_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    gold BIGINT NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    reason VARCHAR(512) NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY operator_grants_request (character_id, request_key),
    FOREIGN KEY (character_id) REFERENCES characters(id),
    FOREIGN KEY (operator_id) REFERENCES accounts(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS asset_ledger (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    source VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    receipt_id VARCHAR(160) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    gold_delta BIGINT NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    item_delta BIGINT NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY asset_ledger_receipt (character_id, source, receipt_id),
    INDEX asset_ledger_character (character_id, id),
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (CHAR_LENGTH(source) > 0)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS multi_update_receipts (
    request_key VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    payload_hash BINARY(32) NOT NULL,
    response_data JSON NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS platform_purchases (
    provider_key VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    order_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    product_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    gold BIGINT NOT NULL,
    item_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL,
    amount BIGINT NOT NULL,
    currency CHAR(3) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    PRIMARY KEY (provider_key, order_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id),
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

CREATE TABLE IF NOT EXISTS friend_requests (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    sender_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    target_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY friend_request_pair (sender_id, target_id),
    INDEX friend_requests_incoming (target_id, created_at),
    FOREIGN KEY (sender_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS friendships (
    first_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    second_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    PRIMARY KEY (first_id, second_id),
    INDEX friendships_second (second_id, first_id),
    FOREIGN KEY (first_id) REFERENCES accounts(id),
    FOREIGN KEY (second_id) REFERENCES accounts(id),
    CHECK (first_id < second_id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS account_blocks (
    blocker_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    target_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    PRIMARY KEY (blocker_id, target_id),
    FOREIGN KEY (blocker_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS guilds (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    name VARCHAR(32) NOT NULL UNIQUE,
    owner_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    open_join BOOLEAN NOT NULL,
    FOREIGN KEY (owner_id) REFERENCES accounts(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS guild_members (
    guild_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    member_role VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    joined_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (guild_id, account_id),
    FOREIGN KEY (guild_id) REFERENCES guilds(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (member_role IN ('owner', 'officer', 'member'))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS guild_invites (
    guild_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    PRIMARY KEY (guild_id, account_id),
    FOREIGN KEY (guild_id) REFERENCES guilds(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS live_topics (
    topic VARCHAR(200) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    revision BIGINT UNSIGNED NOT NULL DEFAULT 1
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS notifications (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    event_key VARCHAR(190) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    kind VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    body JSON NOT NULL,
    read_at DATETIME(6) NULL,
    deleted_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY notifications_event (account_id, event_key),
    INDEX notifications_inbox (account_id, id),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS chat_messages (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    sender_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    scope VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    channel_key VARCHAR(160) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    client_id VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    body VARCHAR(512) NOT NULL,
    edited_body VARCHAR(512) NULL,
    edited_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    removed_at DATETIME(6) NULL,
    UNIQUE KEY chat_client_id (sender_id, client_id),
    INDEX chat_history (scope, channel_key, id),
    INDEX chat_sender_time (sender_id, created_at),
    FOREIGN KEY (sender_id) REFERENCES accounts(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS ranked_modes (
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS seasons (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    name VARCHAR(32) NOT NULL,
    starts_at DATETIME(6) NOT NULL,
    ends_at DATETIME(6) NOT NULL,
    INDEX seasons_schedule (mode_key, starts_at, ends_at),
    FOREIGN KEY (mode_key) REFERENCES ranked_modes(mode_key),
    CHECK (starts_at < ends_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS leaderboard_scores (
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    season_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    wins BIGINT UNSIGNED NOT NULL DEFAULT 0,
    PRIMARY KEY (mode_key, season_id, character_id),
    INDEX leaderboard_order (mode_key, season_id, wins DESC, character_id),
    FOREIGN KEY (character_id) REFERENCES characters(id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS tournament_series (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    series_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    name VARCHAR(32) NOT NULL,
    starts_at DATETIME(6) NOT NULL,
    ends_at DATETIME(6) NULL,
    duration_seconds INT UNSIGNED NOT NULL,
    reset_seconds INT UNSIGNED NOT NULL DEFAULT 0,
    reset_offset_seconds INT UNSIGNED NOT NULL DEFAULT 0,
    reset_cron VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
    max_entrants INT UNSIGNED NOT NULL DEFAULT 0,
    max_attempts INT UNSIGNED NOT NULL DEFAULT 0,
    reward_gold BIGINT NOT NULL,
    reward_item VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    reward_qty BIGINT NOT NULL,
    next_starts_at DATETIME(6) NULL,
    last_scan_at DATETIME(6) NULL,
    INDEX tournament_series_due (next_starts_at, id),
    CHECK (ends_at IS NULL OR starts_at < ends_at),
    CHECK (duration_seconds > 0),
    CHECK ((reset_cron <> '' AND reset_seconds = 0 AND reset_offset_seconds = 0) OR
        (reset_cron = '' AND reset_offset_seconds < reset_seconds))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS tournaments (
    id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    mode_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    name VARCHAR(32) NOT NULL,
    starts_at DATETIME(6) NOT NULL,
    ends_at DATETIME(6) NOT NULL,
    max_entrants INT UNSIGNED NOT NULL DEFAULT 0,
    max_attempts INT UNSIGNED NOT NULL DEFAULT 0,
    entrant_count BIGINT UNSIGNED NOT NULL DEFAULT 0,
    open_event_queued BOOLEAN NOT NULL DEFAULT FALSE,
    reward_gold BIGINT NOT NULL,
    reward_item VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    reward_qty BIGINT NOT NULL,
    winner_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    settled_at DATETIME(6) NULL,
    series_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    one_off_name VARCHAR(32) GENERATED ALWAYS AS (CASE WHEN series_id IS NULL THEN name END) STORED,
    UNIQUE KEY tournament_schedule (mode_key, starts_at, one_off_name),
    UNIQUE KEY tournament_series_start (series_id, starts_at),
    INDEX tournament_mode (mode_key, starts_at, ends_at),
    INDEX tournament_settlement (settled_at, ends_at),
    INDEX tournament_open_schedule (open_event_queued, starts_at, id),
    FOREIGN KEY (winner_id) REFERENCES characters(id),
    FOREIGN KEY (series_id) REFERENCES tournament_series(id),
    CHECK (starts_at < ends_at),
    CHECK (max_entrants = 0 OR entrant_count <= max_entrants)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS tournament_entries (
    tournament_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    joined_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    wins BIGINT UNSIGNED NOT NULL DEFAULT 0,
    attempts_used BIGINT UNSIGNED NOT NULL DEFAULT 0,
    extra_attempts INT UNSIGNED NOT NULL DEFAULT 0,
    PRIMARY KEY (tournament_id, character_id),
    INDEX tournament_rank (tournament_id, wins DESC, character_id),
    FOREIGN KEY (tournament_id) REFERENCES tournaments(id) ON DELETE CASCADE,
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (wins <= attempts_used)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS tournament_entry_operations (
    tournament_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_key VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    action ENUM('attempt', 'win', 'grant') NOT NULL,
    amount INT UNSIGNED NOT NULL,
    attempts_used BIGINT UNSIGNED NOT NULL,
    max_attempts BIGINT UNSIGNED NOT NULL,
    extra_attempts INT UNSIGNED NOT NULL,
    PRIMARY KEY (tournament_id, character_id, request_key),
    FOREIGN KEY (tournament_id, character_id) REFERENCES tournament_entries(tournament_id, character_id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS tournament_lifecycle_listeners (
    listener_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    registered_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    INDEX tournament_listener_boundary (registered_at, listener_key)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS tournament_lifecycle_deliveries (
    tournament_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    listener_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    phase ENUM('open', 'end') NOT NULL,
    next_at DATETIME(6) NOT NULL,
    completed_at DATETIME(6) NULL,
    PRIMARY KEY (tournament_id, listener_key, phase),
    INDEX tournament_lifecycle_due (listener_key, completed_at, next_at, tournament_id),
    FOREIGN KEY (tournament_id) REFERENCES tournaments(id) ON DELETE CASCADE,
    FOREIGN KEY (listener_key) REFERENCES tournament_lifecycle_listeners(listener_key)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS config_contracts (
    config_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    definition_hash BINARY(32) NULL,
    schema_data MEDIUMTEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
    default_data TEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
    CHECK ((definition_hash IS NULL AND schema_data IS NULL AND default_data IS NULL)
        OR (definition_hash IS NOT NULL AND schema_data IS NOT NULL AND JSON_TYPE(schema_data) = 'OBJECT'
            AND (default_data IS NULL OR JSON_TYPE(default_data) = 'OBJECT')))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS config_releases (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    config_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    operator_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_id VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_hash BINARY(32) NOT NULL,
    effective_at DATETIME(6) NOT NULL,
    rollout_percent TINYINT UNSIGNED NOT NULL,
    format_version INT UNSIGNED NOT NULL,
    value_data JSON NULL,
    is_reset BOOLEAN NOT NULL DEFAULT FALSE,
    notice_pending BOOLEAN NOT NULL DEFAULT FALSE,
    UNIQUE KEY config_request (operator_id, request_id),
    INDEX config_timeline (config_key, effective_at DESC, id DESC),
    INDEX config_reset (config_key, is_reset, id),
    INDEX config_notice_due (notice_pending, effective_at, id),
    FOREIGN KEY (operator_id) REFERENCES accounts(id),
    CHECK (rollout_percent BETWEEN 1 AND 100),
    CHECK ((is_reset = FALSE AND value_data IS NOT NULL) OR
           (is_reset = TRUE AND value_data IS NULL AND rollout_percent = 100 AND notice_pending = FALSE))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS audit_log (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    actor_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    action VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    target VARCHAR(160) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    outcome VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'pending',
    details JSON NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    completed_at DATETIME(6) NULL,
    INDEX audit_actor (actor_id, id),
    INDEX audit_action (action, id),
    INDEX audit_target (target, id),
    INDEX audit_time (created_at, id),
    FOREIGN KEY (actor_id) REFERENCES accounts(id),
    CHECK (outcome IN ('pending', 'success', 'failed'))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS account_notes (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    account_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    author_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_id VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    body VARCHAR(2048) NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    deleted_at DATETIME(6) NULL,
    UNIQUE KEY account_notes_request (author_id, request_id),
    INDEX account_notes_timeline (account_id, id),
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    FOREIGN KEY (author_id) REFERENCES accounts(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS scoreboards (
    id CHAR(26) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    board_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL UNIQUE,
    name VARCHAR(32) NOT NULL,
    sort_order ENUM('ascending', 'descending') NOT NULL,
    score_rule ENUM('replace', 'best', 'increment', 'decrement') NOT NULL,
    reset_seconds INT UNSIGNED NOT NULL DEFAULT 0,
    reset_offset_seconds INT UNSIGNED NOT NULL DEFAULT 0,
    reset_cron VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
    max_submissions INT UNSIGNED NOT NULL DEFAULT 0,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    CHECK ((reset_seconds = 0 AND reset_offset_seconds = 0) OR (reset_cron = '' AND reset_offset_seconds < reset_seconds))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS scoreboard_entries (
    board_id CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    window_id BIGINT UNSIGNED NOT NULL,
    character_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    score BIGINT NOT NULL,
    secondary_score BIGINT NOT NULL,
    submissions INT UNSIGNED NOT NULL,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    PRIMARY KEY (board_id, window_id, character_id),
    INDEX scoreboards_high (board_id, window_id, active, score DESC, secondary_score DESC, character_id),
    INDEX scoreboards_low (board_id, window_id, active, score, secondary_score, character_id),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE,
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE CASCADE,
    CHECK (score BETWEEN -9007199254740991 AND 9007199254740991),
    CHECK (secondary_score BETWEEN -9007199254740991 AND 9007199254740991)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS scoreboard_requests (
    board_id CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_key VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    payload_hash BINARY(32) NOT NULL,
    response_data JSON NULL,
    PRIMARY KEY (board_id, request_key),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS scoreboard_reset_listeners (
    board_id CHAR(26) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    listener_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    next_window_id BIGINT UNSIGNED NOT NULL,
    next_at DATETIME(6) NOT NULL,
    PRIMARY KEY (board_id, listener_key),
    INDEX scoreboard_resets_due (listener_key, next_at, board_id),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE,
    CHECK (next_window_id > 0)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS presence_follows (
    session_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    watcher_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    target_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    PRIMARY KEY (session_id, target_id),
    INDEX presence_follow_pair (watcher_id, target_id),
    FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE,
    FOREIGN KEY (watcher_id) REFERENCES accounts(id) ON DELETE CASCADE,
    FOREIGN KEY (target_id) REFERENCES accounts(id) ON DELETE CASCADE,
    CHECK (watcher_id <> target_id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS presence_statuses (
    session_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    status_text VARCHAR(160) NOT NULL,
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    FOREIGN KEY (session_id) REFERENCES account_presence(session_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
