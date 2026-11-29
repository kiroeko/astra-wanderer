-- +goose Up

-- PostgreSQL stores timestamps as UTC instants. Statement time supplies
-- defaults so changes made later within one transaction still get their own time.
-- The database must use UTF8. Protocol identifiers retain bytewise C ordering
-- and accept only ASCII. Generated sequence IDs use native bigint identities.
CREATE COLLATION astra_display_name (
    provider = icu,
    locale = 'und-u-ks-level1',
    deterministic = false
);

-- +goose StatementBegin
CREATE FUNCTION astra_touch_updated_at() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.updated_at IS NOT DISTINCT FROM OLD.updated_at AND NEW IS DISTINCT FROM OLD THEN
        NEW.updated_at := statement_timestamp();
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TABLE operator_acl_templates (
    template_key VARCHAR(48) COLLATE "C" PRIMARY KEY CHECK (octet_length(template_key) = char_length(template_key)),
    name VARCHAR(32) NOT NULL,
    description VARCHAR(256) NOT NULL,
    permissions JSONB NOT NULL,
    revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(revision) = char_length(revision)),
    CHECK (jsonb_typeof(permissions) = 'array')
);

CREATE TABLE accounts (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    email VARCHAR(254) COLLATE "C" NOT NULL CHECK (octet_length(email) = char_length(email)),
    username VARCHAR(32) COLLATE "C" NOT NULL DEFAULT '' CHECK (username = '' OR username ~ '^[a-z0-9_.-]{3,32}$'),
    display_name VARCHAR(32) NOT NULL,
    profile_revision BIGINT NOT NULL DEFAULT 1 CHECK (profile_revision > 0),
    password_hash BYTEA NOT NULL CHECK (octet_length(password_hash) <= 128),
    guest_key_hash BYTEA UNIQUE CHECK (octet_length(guest_key_hash) = 32),
    guest BOOLEAN GENERATED ALWAYS AS (guest_key_hash IS NOT NULL AND email = '') STORED,
    operator_mfa_required BOOLEAN NOT NULL DEFAULT FALSE,
    operator_password_failures SMALLINT NOT NULL DEFAULT 0 CHECK (operator_password_failures BETWEEN 0 AND 255),
    operator_password_window TIMESTAMPTZ(6) NULL,
    operator_password_lock TIMESTAMPTZ(6) NULL,
    operator_acl_key VARCHAR(48) COLLATE "C" NULL CHECK (octet_length(operator_acl_key) = char_length(operator_acl_key)),
    role VARCHAR(16) COLLATE "C" NOT NULL DEFAULT 'player' CHECK (octet_length(role) = char_length(role)),
    banned_until TIMESTAMPTZ(6) NULL,
    room_access_generation BIGINT NOT NULL DEFAULT 0 CHECK (room_access_generation >= 0),
    deletion_requested_at TIMESTAMPTZ(6) NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (operator_acl_key) REFERENCES operator_acl_templates(template_key),
    CHECK (role IN ('player', 'moderator', 'operator', 'admin')),
    CHECK (email <> '' OR username <> '' OR guest OR deletion_requested_at IS NOT NULL),
    CHECK (NOT guest OR (role = 'player' AND username = '' AND octet_length(password_hash) = 0))
);
CREATE UNIQUE INDEX accounts_login_email ON accounts (email) WHERE email <> '';
CREATE UNIQUE INDEX accounts_login_username ON accounts (username) WHERE username <> '';
CREATE INDEX accounts_staff ON accounts (role, id);
CREATE INDEX accounts_creation_order ON accounts (created_at, id);
CREATE INDEX accounts_operator_acl_key_fk_idx ON accounts (operator_acl_key);

CREATE TABLE account_segments (
    id VARCHAR(48) COLLATE "C" PRIMARY KEY CHECK (id ~ '^[A-Za-z0-9_.-]{1,48}$'),
    description VARCHAR(240) NOT NULL,
    rule_hash BYTEA NOT NULL CHECK (octet_length(rule_hash) = 32)
);

CREATE TABLE account_deletions (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    request_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(request_hash) = 32),
    requested_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    retry_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    completed_at TIMESTAMPTZ(6) NULL
);
CREATE INDEX account_deletions_pending ON account_deletions (retry_at, account_id) WHERE completed_at IS NULL;
CREATE INDEX account_deletions_completed ON account_deletions (completed_at) WHERE completed_at IS NOT NULL;

CREATE TABLE deleted_characters (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id))
);

CREATE TABLE account_email_verifications (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    email VARCHAR(254) COLLATE "C" NOT NULL CHECK (email <> '' AND octet_length(email) = char_length(email)),
    token_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    verified_at TIMESTAMPTZ(6) NULL
);
CREATE INDEX account_email_verifications_expiry ON account_email_verifications (expires_at, account_id) WHERE verified_at IS NULL;

-- +goose StatementBegin
CREATE FUNCTION astra_clear_email_verification() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM account_email_verifications WHERE account_id = NEW.id;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER astra_account_email_changed AFTER UPDATE OF email ON accounts
    FOR EACH ROW WHEN (OLD.email IS DISTINCT FROM NEW.email) EXECUTE FUNCTION astra_clear_email_verification();

CREATE TABLE auth_sessions (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    scope VARCHAR(16) COLLATE "C" NOT NULL DEFAULT 'game' CHECK (octet_length(scope) = char_length(scope)),
    platform_key VARCHAR(24) COLLATE "C" NULL CHECK (octet_length(platform_key) = char_length(platform_key)),
    access_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(access_hash) = 32),
    refresh_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(refresh_hash) = 32),
    access_expires TIMESTAMPTZ(6) NOT NULL,
    refresh_expires TIMESTAMPTZ(6) NOT NULL,
    revoked_at TIMESTAMPTZ(6) NULL,
    room_access_revoked BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (scope IN ('game', 'operator'))
);
CREATE INDEX auth_sessions_expiry ON auth_sessions (refresh_expires);
CREATE INDEX auth_sessions_account_id_fk_idx ON auth_sessions (account_id);

CREATE TABLE chat_channel_presence (
    channel_scope VARCHAR(12) COLLATE "C" NOT NULL CHECK (channel_scope IN ('world', 'direct', 'guild', 'party', 'room')),
    channel_key VARCHAR(129) COLLATE "C" NOT NULL CHECK (octet_length(channel_key) = char_length(channel_key)),
    session_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES auth_sessions(id) ON DELETE CASCADE,
    presence_id VARCHAR(26) COLLATE "C" NOT NULL UNIQUE,
    owner_id VARCHAR(26) COLLATE "C" NOT NULL,
    access_hash BYTEA NOT NULL CHECK (octet_length(access_hash) = 32),
    binding TEXT NOT NULL,
    character_id VARCHAR(64) COLLATE "C" NOT NULL,
    hidden BOOLEAN NOT NULL,
    delivery VARCHAR(12) COLLATE "C" NOT NULL DEFAULT '' CHECK (delivery IN ('', 'persistent', 'temporary')),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (channel_scope, channel_key, session_id)
);
CREATE INDEX chat_channel_presence_session ON chat_channel_presence (session_id);
CREATE INDEX chat_channel_presence_expiry ON chat_channel_presence (expires_at);

CREATE TABLE platform_identities (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL CHECK (octet_length(provider_key) = char_length(provider_key)),
    external_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(external_id) = char_length(external_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(revision) = 26),
    PRIMARY KEY (provider_key, external_id),
    CONSTRAINT platform_account UNIQUE (provider_key, account_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX platform_identities_account_id_fk_idx ON platform_identities (account_id);

CREATE TABLE room_access_changes (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL UNIQUE CHECK (revision > 0)
);

CREATE TABLE operator_factors (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(account_id) = char_length(account_id)),
    seed BYTEA NOT NULL CHECK (octet_length(seed) <= 64),
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    last_counter BIGINT NOT NULL DEFAULT -1,
    failed_attempts SMALLINT NOT NULL DEFAULT 0 CHECK (failed_attempts BETWEEN 0 AND 255),
    attempt_until TIMESTAMPTZ(6) NULL,
    challenge_hash BYTEA NULL UNIQUE CHECK (octet_length(challenge_hash) = 32),
    credential_hash BYTEA NULL CHECK (octet_length(credential_hash) = 32),
    challenge_expires TIMESTAMPTZ(6) NULL,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE operator_recovery_codes (
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    code_hash BYTEA NOT NULL CHECK (octet_length(code_hash) = 32),
    PRIMARY KEY (account_id, code_hash),
    FOREIGN KEY (account_id) REFERENCES operator_factors(account_id) ON DELETE CASCADE
);

CREATE TABLE password_resets (
    token_hash BYTEA PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX password_resets_account ON password_resets (account_id, created_at);
CREATE INDEX password_resets_expiry ON password_resets (expires_at);

CREATE TABLE operator_password_resets (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(account_id) = char_length(account_id)),
    token_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE operator_invitations (
    username VARCHAR(32) COLLATE "C" PRIMARY KEY CHECK (username ~ '^[a-z0-9_.-]{3,32}$'),
    email VARCHAR(254) COLLATE "C" NOT NULL CHECK (octet_length(email) = char_length(email)),
    id VARCHAR(26) COLLATE "C" NOT NULL UNIQUE CHECK (octet_length(id) = char_length(id)),
    inviter_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(inviter_id) = char_length(inviter_id)),
    display_name VARCHAR(32) NOT NULL,
    role VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(role) = char_length(role)),
    template_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(template_key) = char_length(template_key)),
    template_revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(template_revision) = char_length(template_revision)),
    mfa_required BOOLEAN NOT NULL,
    token_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    FOREIGN KEY (inviter_id) REFERENCES accounts(id),
    CHECK (role IN ('moderator', 'operator'))
);
CREATE UNIQUE INDEX operator_invitations_email ON operator_invitations (email) WHERE email <> '';
CREATE INDEX operator_invitations_expiry ON operator_invitations (expires_at);
CREATE INDEX operator_invitations_inviter_id_fk_idx ON operator_invitations (inviter_id);

CREATE TABLE characters (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    name VARCHAR(32) COLLATE astra_display_name NOT NULL,
    template_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(template_key) = char_length(template_key)),
    save_data JSONB NOT NULL,
    save_version NUMERIC(20, 0) NOT NULL DEFAULT 1 CHECK (save_version BETWEEN 0 AND 18446744073709551615),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT characters_account_name UNIQUE (account_id, name),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE TRIGGER characters_updated_at BEFORE UPDATE ON characters
    FOR EACH ROW EXECUTE FUNCTION astra_touch_updated_at();

CREATE TABLE account_presence (
    session_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(session_id) = char_length(session_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX presence_account_expiry ON account_presence (account_id, expires_at);
CREATE INDEX presence_expiry ON account_presence (expires_at);

CREATE TABLE storage_objects (
    collection_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(collection_key) = char_length(collection_key)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    account_owner_id VARCHAR(64) COLLATE "C" GENERATED ALWAYS AS (NULLIF(owner_id, '@system')) STORED,
    object_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(object_key) = char_length(object_key)),
    format_version BIGINT NOT NULL CHECK (format_version BETWEEN 0 AND 4294967295),
    revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(revision) = char_length(revision)),
    value_data JSONB NOT NULL,
    read_access SMALLINT NOT NULL DEFAULT 0 CHECK (read_access BETWEEN 0 AND 255),
    server_write_only BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (collection_key, owner_id, object_key),
    FOREIGN KEY (account_owner_id) REFERENCES accounts(id) ON DELETE CASCADE,
    CHECK (read_access <= 2),
    CHECK (owner_id <> '@system' OR (read_access = 2 AND server_write_only))
);
CREATE INDEX storage_objects_account_owner_fk_idx ON storage_objects (account_owner_id) WHERE account_owner_id IS NOT NULL;
CREATE INDEX storage_objects_owner_lookup ON storage_objects (owner_id, collection_key, object_key);
CREATE INDEX storage_objects_key_lookup ON storage_objects (object_key, collection_key, owner_id);

CREATE TABLE account_save_slots (
    owner_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    slot SMALLINT NOT NULL CHECK (slot BETWEEN 0 AND 63),
    revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (revision ~ '^[A-Z2-7]{26}$'),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    value_data JSON NOT NULL CHECK (octet_length(value_data::text) <= 16384),
    PRIMARY KEY (owner_id, slot)
);

CREATE TABLE storage_index_scopes (
    collection_key VARCHAR(48) COLLATE "C" PRIMARY KEY CHECK (octet_length(collection_key) = char_length(collection_key))
);

CREATE TABLE storage_index_definitions (
    collection_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(collection_key) = char_length(collection_key)),
    index_name VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(index_name) = char_length(index_name)),
    json_path VARCHAR(192) COLLATE "C" NOT NULL CHECK (octet_length(json_path) = char_length(json_path)),
    value_kind VARCHAR(16) COLLATE "C" NOT NULL CHECK (value_kind IN ('string', 'number')),
    object_filter JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(object_filter) = 'array' AND jsonb_array_length(object_filter) <= 8),
    PRIMARY KEY (collection_key, index_name),
    FOREIGN KEY (collection_key) REFERENCES storage_index_scopes(collection_key)
);

CREATE TABLE storage_index_values (
    collection_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(collection_key) = char_length(collection_key)),
    index_name VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(index_name) = char_length(index_name)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    object_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(object_key) = char_length(object_key)),
    text_value BYTEA NULL CHECK (octet_length(text_value) <= 256),
    number_value NUMERIC NULL,
    PRIMARY KEY (collection_key, index_name, owner_id, object_key),
    FOREIGN KEY (collection_key, index_name) REFERENCES storage_index_definitions(collection_key, index_name) ON DELETE CASCADE,
    FOREIGN KEY (collection_key, owner_id, object_key) REFERENCES storage_objects(collection_key, owner_id, object_key) ON DELETE CASCADE
);
CREATE INDEX storage_text_search ON storage_index_values (collection_key, index_name, text_value, owner_id, object_key);
CREATE INDEX storage_number_search ON storage_index_values (collection_key, index_name, number_value, owner_id, object_key);
CREATE INDEX storage_index_values_collection_key_owner_id_object_key_fk_idx ON storage_index_values (collection_key, owner_id, object_key);

CREATE TABLE operator_storage_receipts (
    actor_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(actor_id) = char_length(actor_id)),
    request_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(request_key) BETWEEN 1 AND 64 AND octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    result_revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(result_revision) IN (0, 26) AND octet_length(result_revision) = char_length(result_revision)),
    PRIMARY KEY (actor_id, request_key),
    FOREIGN KEY (actor_id) REFERENCES accounts(id) ON DELETE CASCADE
);

CREATE TABLE operator_storage_collection_grants (
    actor_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    collection_key VARCHAR(48) COLLATE "C" NOT NULL REFERENCES storage_index_scopes(collection_key),
    PRIMARY KEY (actor_id, collection_key)
);
CREATE INDEX operator_storage_collection_grants_collection ON operator_storage_collection_grants (collection_key);

CREATE TABLE world_states (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    format_version BIGINT NOT NULL CHECK (format_version BETWEEN 0 AND 4294967295),
    revision NUMERIC(20, 0) NOT NULL DEFAULT 1 CHECK (revision BETWEEN 0 AND 18446744073709551615),
    state_data JSONB NOT NULL,
    personal BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT world_owner_mode UNIQUE (owner_id, mode_key),
    FOREIGN KEY (owner_id) REFERENCES accounts(id)
);
CREATE TRIGGER world_states_updated_at BEFORE UPDATE ON world_states
    FOR EACH ROW EXECUTE FUNCTION astra_touch_updated_at();

CREATE TABLE personal_world_visitors (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    can_edit BOOLEAN NOT NULL,
    PRIMARY KEY (world_id, account_id)
);
CREATE INDEX personal_world_visitors_account ON personal_world_visitors (account_id, world_id);

CREATE TABLE personal_world_memberships (
    character_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    token VARCHAR(64) COLLATE "C" NOT NULL,
    room_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    previous_room_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    host_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    host_incarnation VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX personal_world_memberships_world ON personal_world_memberships (world_id, character_id);

CREATE TABLE personal_world_positions (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    mode_key VARCHAR(64) COLLATE "C" NOT NULL,
    x INTEGER NOT NULL,
    z INTEGER NOT NULL,
    PRIMARY KEY (world_id, character_id, mode_key)
);

CREATE TABLE room_hosts (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    role TEXT NOT NULL DEFAULT 'combined' CHECK (role IN ('combined', 'room', 'matchmaker')),
    incarnation VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(incarnation) = char_length(incarnation)),
    api_origin VARCHAR(512) COLLATE "C" NOT NULL CHECK (octet_length(api_origin) = char_length(api_origin)),
    udp_endpoint VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(udp_endpoint) = char_length(udp_endpoint)),
    direct_ip BOOLEAN NOT NULL,
    udp_identity VARCHAR(32) COLLATE "C" NOT NULL DEFAULT '' CHECK (octet_length(udp_identity) = char_length(udp_identity)),
    accepts_rooms BOOLEAN NOT NULL DEFAULT TRUE,
    placement_paused BOOLEAN NOT NULL DEFAULT FALSE,
    region VARCHAR(24) COLLATE "C" NOT NULL DEFAULT '' CHECK (octet_length(region) = char_length(region)),
    mode_keys TEXT[] NOT NULL DEFAULT '{}',
    mode_fingerprints JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(mode_fingerprints) = 'object'),
    max_rooms INTEGER NOT NULL DEFAULT 64 CHECK (max_rooms BETWEEN 0 AND 4096),
    max_connections INTEGER NOT NULL DEFAULT 1024 CHECK (max_connections BETWEEN 0 AND 4096),
    connections INTEGER NOT NULL DEFAULT 0 CHECK (connections BETWEEN 0 AND max_connections),
    cpu_percent DOUBLE PRECISION CHECK (cpu_percent BETWEEN 0 AND 100),
    memory_percent DOUBLE PRECISION CHECK (memory_percent BETWEEN 0 AND 100),
    load_high BOOLEAN NOT NULL DEFAULT FALSE,
    lease_until TIMESTAMPTZ(6) NOT NULL,
    CHECK (
        (role = 'matchmaker' AND udp_endpoint = '' AND udp_identity = '' AND NOT direct_ip
            AND NOT accepts_rooms AND NOT placement_paused AND max_rooms = 0 AND max_connections = 0)
        OR (role <> 'matchmaker' AND udp_endpoint <> '' AND max_rooms > 0 AND max_connections > 0)
    )
);
CREATE INDEX room_hosts_expiry ON room_hosts (lease_until);

CREATE UNLOGGED TABLE realtime_disconnect_commands (
    host_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES room_hosts(id) ON DELETE CASCADE,
    incarnation VARCHAR(26) COLLATE "C" NOT NULL,
    id VARCHAR(26) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES auth_sessions(id) ON DELETE CASCADE,
    reason VARCHAR(32) COLLATE "C" NOT NULL CHECK (reason IN ('session_disconnected', 'session_maintenance')),
    targets JSONB NOT NULL CHECK (jsonb_typeof(targets) = 'object' AND octet_length(targets::text) <= 4096),
    issued_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp() + INTERVAL '30 seconds',
    PRIMARY KEY (host_id, incarnation, id)
);
CREATE INDEX realtime_disconnects_expiry ON realtime_disconnect_commands (expires_at);
CREATE INDEX realtime_disconnects_owner ON realtime_disconnect_commands (account_id);
CREATE INDEX realtime_disconnects_session ON realtime_disconnect_commands (session_id);

CREATE TABLE hosted_rooms (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    host_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(host_id) = char_length(host_id)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    parent_room_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(parent_room_id) = char_length(parent_room_id)),
    world_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(world_id) = char_length(world_id)),
    request_id VARCHAR(96) COLLATE "C" NULL CHECK (octet_length(request_id) = char_length(request_id)),
    create_request JSONB NULL,
    unlisted BOOLEAN NOT NULL,
    snapshot JSONB NOT NULL,
    checkpoint_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    checkpoint_min_tick BIGINT NOT NULL DEFAULT 0 CHECK (checkpoint_min_tick BETWEEN 0 AND 4503599627370495),
    match_room BOOLEAN NOT NULL DEFAULT FALSE,
    recovery_ready BOOLEAN NOT NULL DEFAULT TRUE,
    recovery_claim VARCHAR(26) COLLATE "C",
    recovery_claim_until TIMESTAMPTZ,
    labels JSONB GENERATED ALWAYS AS (COALESCE(snapshot->'labels', '{}'::jsonb)) STORED,
    room_name TEXT COLLATE "C" GENERATED ALWAYS AS (snapshot->>'name') STORED,
    CONSTRAINT hosted_room_request UNIQUE (owner_id, request_id),
    CONSTRAINT hosted_rooms_passage UNIQUE (parent_room_id, mode_key),
    CHECK (NOT checkpoint_enabled OR (parent_room_id IS NULL AND (world_id IS NULL OR unlisted))),
    CHECK (recovery_ready OR (checkpoint_enabled AND recovery_claim IS NOT NULL AND recovery_claim_until IS NOT NULL)),
    FOREIGN KEY (host_id) REFERENCES room_hosts(id) ON DELETE CASCADE,
    FOREIGN KEY (owner_id) REFERENCES accounts(id),
    FOREIGN KEY (world_id) REFERENCES world_states(id)
);
CREATE INDEX hosted_rooms_mode ON hosted_rooms (unlisted, mode_key, id);
CREATE INDEX hosted_rooms_name ON hosted_rooms (room_name, id) WHERE parent_room_id IS NULL AND recovery_ready;
CREATE UNIQUE INDEX hosted_rooms_world ON hosted_rooms (world_id) WHERE parent_room_id IS NULL;
CREATE INDEX hosted_rooms_host_id_fk_idx ON hosted_rooms (host_id);
CREATE INDEX hosted_rooms_labels ON hosted_rooms USING GIN (labels jsonb_path_ops) WHERE parent_room_id IS NULL;
CREATE INDEX hosted_rooms_public_match ON hosted_rooms (mode_key, host_id) WHERE NOT unlisted AND parent_room_id IS NULL;

CREATE TABLE hosted_room_checkpoints (
    room_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES hosted_rooms(id) ON DELETE CASCADE,
    holder_incarnation VARCHAR(26) COLLATE "C" NOT NULL,
    mode_fingerprint VARCHAR(64) COLLATE "C" NOT NULL CHECK (mode_fingerprint ~ '^([0-9a-f]{64})?$'),
    room_epoch NUMERIC(20, 0) NOT NULL CHECK (room_epoch BETWEEN 1 AND 18446744073709551615),
    tick BIGINT NOT NULL CHECK (tick BETWEEN 1 AND 4503599627370495),
    world_revision NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (world_revision BETWEEN 0 AND 18446744073709551615),
    principals VARCHAR(64)[] NOT NULL CHECK (cardinality(principals) > 0),
    digest BYTEA NOT NULL CHECK (octet_length(digest) = 32),
    checkpoint BYTEA NOT NULL CHECK (octet_length(checkpoint) BETWEEN 1 AND 2097152),
    recover_until TIMESTAMPTZ NOT NULL
);

-- Keep authorization for already-published effects of an explicitly retired
-- personal room. The old room identifier can never be assigned again.
CREATE TABLE room_result_retirements (
    room_id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    mode_key VARCHAR(64) COLLATE "C" NOT NULL,
    host_id VARCHAR(64) COLLATE "C" NOT NULL,
    holder_incarnation VARCHAR(26) COLLATE "C" NOT NULL,
    room_epoch NUMERIC(20,0) NOT NULL CHECK (room_epoch BETWEEN 1 AND 18446744073709551615),
    through_tick BIGINT NOT NULL CHECK (through_tick BETWEEN 1 AND 4503599627370495),
    pending_ordered_ticks BIGINT[] NOT NULL DEFAULT '{}',
    retry_until TIMESTAMPTZ NOT NULL DEFAULT (clock_timestamp() + INTERVAL '30 seconds'),
    abandoned_ordered_ticks BIGINT[] NOT NULL DEFAULT '{}',
    abandoned_at TIMESTAMPTZ,
    CHECK ((abandoned_at IS NULL) = (cardinality(abandoned_ordered_ticks) = 0))
);
CREATE INDEX room_result_retirements_world ON room_result_retirements (world_id);
CREATE INDEX room_result_retirements_pending ON room_result_retirements (world_id) WHERE cardinality(pending_ordered_ticks) > 0;

CREATE TABLE room_ordered_result_receipts (
    room_id VARCHAR(64) COLLATE "C" NOT NULL,
    holder_incarnation VARCHAR(26) COLLATE "C" NOT NULL,
    tick BIGINT NOT NULL CHECK (tick BETWEEN 1 AND 4503599627370495),
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    PRIMARY KEY (room_id, holder_incarnation, tick)
);
CREATE INDEX room_ordered_result_receipts_world ON room_ordered_result_receipts (world_id);

-- Discoverability has a rebuildable projection. Room and seat authority does not depend on it.
CREATE TABLE room_listings (
    room_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES hosted_rooms(id) ON DELETE CASCADE
);

-- +goose StatementBegin
CREATE FUNCTION astra_publish_room_listing() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO room_listings (room_id) VALUES (NEW.id);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER hosted_rooms_publish_listing AFTER INSERT ON hosted_rooms
    FOR EACH ROW WHEN (NEW.parent_room_id IS NULL) EXECUTE FUNCTION astra_publish_room_listing();

CREATE TABLE analytics_event_kinds (
    kind VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (kind ~ '^[A-Za-z0-9_.-]+$')
);
INSERT INTO analytics_event_kinds (kind) VALUES ('room.created'), ('room.removed'), ('seat.joined'), ('seat.resumed'), ('seat.left');

CREATE TABLE analytics_events (
    sequence BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind VARCHAR(64) COLLATE "C" NOT NULL REFERENCES analytics_event_kinds (kind),
    event_key VARCHAR(96) COLLATE "C" NOT NULL CHECK (event_key ~ '^[A-Za-z0-9_.-]+$'),
    mode_key VARCHAR(64) COLLATE "C" NULL,
    room_id VARCHAR(64) COLLATE "C" NULL,
    account_id VARCHAR(64) COLLATE "C" NULL REFERENCES accounts (id) ON DELETE SET NULL,
    properties JSONB NOT NULL CHECK (jsonb_typeof(properties) = 'object' AND octet_length(properties::text) <= 4096),
    recorded_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    UNIQUE (kind, event_key)
);
CREATE INDEX analytics_events_kind_sequence ON analytics_events (kind, sequence);
CREATE INDEX analytics_events_mode_sequence ON analytics_events (mode_key, sequence) WHERE mode_key IS NOT NULL;
CREATE INDEX analytics_events_room_sequence ON analytics_events (room_id, sequence) WHERE room_id IS NOT NULL;
CREATE INDEX analytics_events_account ON analytics_events (account_id) WHERE account_id IS NOT NULL;
CREATE INDEX analytics_events_retention ON analytics_events (recorded_at, sequence);

-- A directory transition and its record share one commit. Deleting a host
-- lease can remove many rooms through the existing foreign key cascade.
-- +goose StatementBegin
CREATE FUNCTION astra_capture_room_analytics() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    lifecycle_kind text;
    room_row record;
BEGIN
    IF TG_OP = 'INSERT' THEN
        lifecycle_kind := 'room.created';
        room_row := NEW;
    ELSE
        lifecycle_kind := 'room.removed';
        room_row := OLD;
    END IF;
    INSERT INTO public.analytics_events (kind, event_key, mode_key, room_id, properties)
    VALUES (lifecycle_kind, room_row.id, room_row.mode_key, room_row.id, jsonb_build_object(
        'host', room_row.host_id, 'source', 'directory', 'top_level', room_row.parent_room_id IS NULL))
    ON CONFLICT (kind, event_key) DO NOTHING;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER astra_room_analytics AFTER INSERT OR DELETE ON hosted_rooms
    FOR EACH ROW EXECUTE FUNCTION astra_capture_room_analytics();

CREATE TABLE hosted_seats (
    character_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(character_id) = char_length(character_id)),
    room_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(room_id) = char_length(room_id)),
    access_generation BIGINT NOT NULL DEFAULT 0 CHECK (access_generation >= 0),
    access_session_id VARCHAR(64) COLLATE "C",
    FOREIGN KEY (character_id) REFERENCES characters(id),
    FOREIGN KEY (room_id) REFERENCES hosted_rooms(id) ON DELETE CASCADE
);
CREATE INDEX hosted_seats_room_id_fk_idx ON hosted_seats (room_id);

CREATE TABLE room_passages (
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    request_key VARCHAR(96) COLLATE "C" NOT NULL,
    source_room VARCHAR(64) COLLATE "C" NOT NULL,
    source_epoch CHAR(16) COLLATE "C" NOT NULL,
    source_actor BIGINT NOT NULL CHECK (source_actor > 0 AND source_actor <= 4294967295),
    portal_key VARCHAR(64) COLLATE "C" NOT NULL,
    target_room VARCHAR(64) COLLATE "C" NOT NULL,
    target_epoch CHAR(16) COLLATE "C" NOT NULL,
    host_id VARCHAR(64) COLLATE "C" NOT NULL,
    host_incarnation VARCHAR(64) COLLATE "C" NOT NULL,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    access_generation BIGINT NOT NULL CHECK (access_generation >= 0),
    reservation_expires TIMESTAMPTZ(6) NOT NULL,
    retained_until TIMESTAMPTZ(6) NOT NULL DEFAULT (statement_timestamp() + INTERVAL '1 day'),
    committed_at TIMESTAMPTZ(6),
    PRIMARY KEY (character_id, request_key),
    CHECK (source_room <> target_room)
);
CREATE INDEX room_passages_expiry ON room_passages (retained_until);
CREATE INDEX room_passages_pending_source ON room_passages (source_room, reservation_expires) WHERE committed_at IS NULL;
CREATE INDEX room_passages_pending_target ON room_passages (target_room, reservation_expires) WHERE committed_at IS NULL;

CREATE TABLE room_join_claims (
    filter_key VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(filter_key) = char_length(filter_key)),
    token VARCHAR(32) COLLATE "C" NOT NULL CHECK (octet_length(token) = char_length(token)),
    expires_at TIMESTAMPTZ(6) NOT NULL
);
CREATE INDEX room_join_claims_expiry ON room_join_claims (expires_at);

CREATE TABLE parties (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    leader_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(leader_id) = char_length(leader_id)),
    capacity SMALLINT NOT NULL CHECK (capacity BETWEEN 0 AND 255),
    join_policy VARCHAR(8) COLLATE "C" NOT NULL DEFAULT 'invite' CHECK (octet_length(join_policy) = char_length(join_policy)),
    listed BOOLEAN NOT NULL DEFAULT FALSE,
    labels JSONB NOT NULL DEFAULT '{}'::jsonb,
    relay_sequence NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (relay_sequence BETWEEN 0 AND 18446744073709551615),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (leader_id) REFERENCES accounts(id),
    CHECK (capacity BETWEEN 2 AND 8),
    CHECK (join_policy IN ('invite', 'approval', 'open'))
);
CREATE INDEX parties_listed ON parties (listed, id);
CREATE INDEX parties_leader_id_fk_idx ON parties (leader_id);

CREATE TABLE party_members (
    party_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(party_id) = char_length(party_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL UNIQUE CHECK (octet_length(account_id) = char_length(account_id)),
    member_instance VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(member_instance) = char_length(member_instance)),
    character_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(character_id) = char_length(character_id)),
    ready BOOLEAN NOT NULL DEFAULT FALSE,
    joined_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (party_id, account_id),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE SET NULL
);
CREATE INDEX party_members_character_id_fk_idx ON party_members (character_id);

CREATE TABLE party_data_messages (
    party_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(party_id) = char_length(party_id)),
    sequence NUMERIC(20, 0) NOT NULL CHECK (sequence BETWEEN 0 AND 18446744073709551615),
    sender_account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(sender_account_id) = char_length(sender_account_id)),
    sender_session_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(sender_session_id) = char_length(sender_session_id)),
    op_code BIGINT NOT NULL,
    payload BYTEA NOT NULL CHECK (octet_length(payload) <= 4096),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (party_id, sequence),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE
);
CREATE INDEX party_data_expiry ON party_data_messages (created_at);
CREATE INDEX party_data_sender ON party_data_messages (sender_account_id, party_id, sequence);

CREATE TABLE party_invites (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    party_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(party_id) = char_length(party_id)),
    inviter_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(inviter_id) = char_length(inviter_id)),
    target_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(target_id) = char_length(target_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT party_invite_target UNIQUE (party_id, target_id),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE,
    FOREIGN KEY (inviter_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
);
CREATE INDEX party_invites_inbox ON party_invites (target_id, expires_at);
CREATE INDEX party_invites_inviter_id_fk_idx ON party_invites (inviter_id);

CREATE TABLE party_join_requests (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    party_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(party_id) = char_length(party_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    created_at TIMESTAMPTZ(6) NOT NULL,
    expires_at TIMESTAMPTZ(6) NOT NULL,
    CONSTRAINT party_join_request_member UNIQUE (party_id, account_id),
    FOREIGN KEY (party_id) REFERENCES parties(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
);
CREATE INDEX party_join_request_account ON party_join_requests (account_id, expires_at);
CREATE INDEX party_join_request_expiry ON party_join_requests (expires_at);

CREATE TABLE match_tickets (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    party_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(party_id) = char_length(party_id)),
    batch_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(batch_id) = char_length(batch_id)),
    match_state VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(match_state) = char_length(match_state)),
    payload JSONB NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    retry_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    confirm_until TIMESTAMPTZ(6) NULL,
    CHECK (match_state IN ('queued', 'confirming', 'preparing', 'allocating', 'matched', 'failed')),
    CHECK (match_state <> 'confirming' OR COALESCE(payload->>'confirmation_next_state', '') IN ('preparing', 'allocating'))
);
CREATE INDEX match_queue ON match_tickets (match_state, mode_key, created_at, id);
CREATE INDEX match_batch ON match_tickets (batch_id, match_state);
CREATE INDEX match_party ON match_tickets (party_id, match_state);
CREATE INDEX match_expiry ON match_tickets (expires_at);
CREATE INDEX match_retry ON match_tickets (match_state, retry_at);
CREATE INDEX match_confirm_deadline ON match_tickets (match_state, confirm_until, batch_id);

CREATE TABLE match_queue_positions (
    mode_key VARCHAR(64) COLLATE "C" PRIMARY KEY,
    next_created_at TIMESTAMPTZ(6) NOT NULL,
    next_ticket_id VARCHAR(64) COLLATE "C" NOT NULL
);

CREATE TABLE match_ticket_members (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(account_id) = char_length(account_id)),
    ticket_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(ticket_id) = char_length(ticket_id)),
    slot SMALLINT NOT NULL CHECK (slot BETWEEN 0 AND 255),
    confirmed_at TIMESTAMPTZ(6) NULL,
    CONSTRAINT match_ticket_slot UNIQUE (ticket_id, slot),
    FOREIGN KEY (ticket_id) REFERENCES match_tickets(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (slot < 64)
);

CREATE TABLE wallets (
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id),
    currency_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (currency_key ~ '^[A-Za-z0-9_.-]{1,64}$'),
    balance BIGINT NOT NULL CHECK (balance BETWEEN 1 AND 1000000000000),
    PRIMARY KEY (character_id, currency_key)
);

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

CREATE TABLE item_stacks (
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    PRIMARY KEY (character_id, item_key),
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (quantity BETWEEN 0 AND 1000000000000)
);

CREATE TABLE room_reward_results (
    id VARCHAR(160) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    room_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(room_id) = char_length(room_id)),
    room_epoch NUMERIC(20, 0) NOT NULL CHECK (room_epoch BETWEEN 0 AND 18446744073709551615),
    tick NUMERIC(20, 0) NOT NULL CHECK (tick BETWEEN 0 AND 18446744073709551615),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    digest BYTEA NOT NULL CHECK (octet_length(digest) = 32),
    score_committed_at TIMESTAMPTZ(6) NULL,
    committed_at TIMESTAMPTZ(6) NULL
);
CREATE INDEX room_reward_results_recovery_boundary ON room_reward_results (room_id, room_epoch, tick);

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

CREATE TABLE operator_grants (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    operator_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(operator_id) = char_length(operator_id)),
    request_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(request_key) = char_length(request_key)),
    currency_deltas JSONB NOT NULL CHECK (jsonb_typeof(currency_deltas) = 'object'),
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    reason VARCHAR(512) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT operator_grants_request UNIQUE (character_id, request_key),
    FOREIGN KEY (character_id) REFERENCES characters(id)
);
CREATE INDEX operator_grants_operator_id_fk_idx ON operator_grants (operator_id);

CREATE TABLE asset_ledger (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (id >= 0),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    source VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(source) = char_length(source)),
    receipt_id VARCHAR(160) COLLATE "C" NOT NULL CHECK (octet_length(receipt_id) = char_length(receipt_id)),
    wallet_delta_count SMALLINT NOT NULL CHECK (wallet_delta_count BETWEEN 0 AND 128),
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    item_delta BIGINT NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT asset_ledger_receipt UNIQUE (character_id, source, receipt_id),
    FOREIGN KEY (character_id) REFERENCES characters(id),
    CHECK (CHAR_LENGTH(source) > 0)
);
CREATE INDEX asset_ledger_character ON asset_ledger (character_id, id);
CREATE INDEX asset_ledger_character_time ON asset_ledger (character_id, created_at DESC, id DESC);

CREATE TABLE asset_ledger_wallet_deltas (
    ledger_id BIGINT NOT NULL REFERENCES asset_ledger(id) ON DELETE CASCADE,
    currency_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (currency_key ~ '^[A-Za-z0-9_.-]{1,64}$'),
    delta BIGINT NOT NULL CHECK (delta <> 0 AND delta BETWEEN -1000000000000 AND 1000000000000),
    PRIMARY KEY (ledger_id, currency_key)
);

CREATE TABLE asset_ledger_annotations (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY CHECK (id > 0),
    ledger_id BIGINT NOT NULL REFERENCES asset_ledger(id) ON DELETE CASCADE,
    author_kind VARCHAR(8) COLLATE "C" NOT NULL CHECK (author_kind IN ('runtime', 'operator')),
    author_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (author_key ~ '^[A-Za-z0-9_.-]{1,64}$'),
    request_key VARCHAR(96) COLLATE "C" NOT NULL CHECK (request_key ~ '^[A-Za-z0-9_.-]{1,96}$'),
    metadata JSONB NOT NULL,
    reason VARCHAR(160) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    UNIQUE (ledger_id, author_kind, author_key, request_key),
    CONSTRAINT asset_ledger_annotation_metadata CHECK (jsonb_typeof(metadata) = 'object' AND octet_length(metadata::text) <= 8192)
);
CREATE INDEX asset_ledger_annotations_page ON asset_ledger_annotations (ledger_id, id DESC);

CREATE TABLE multi_update_receipts (
    request_key VARCHAR(96) COLLATE "C" PRIMARY KEY CHECK (octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    response_data JSONB NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX multi_update_receipts_wallet_targets ON multi_update_receipts
    USING gin ((response_data #> '{result,wallets}') jsonb_path_ops);
CREATE INDEX multi_update_receipts_storage_targets ON multi_update_receipts
    USING gin ((response_data #> '{result,writes}') jsonb_path_ops);

CREATE TABLE platform_purchases (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL CHECK (octet_length(provider_key) = char_length(provider_key)),
    order_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(order_id) = char_length(order_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    product_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(product_key) = char_length(product_key)),
    gold BIGINT NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    amount BIGINT NOT NULL,
    currency VARCHAR(3) COLLATE "C" NOT NULL CHECK (octet_length(currency) = char_length(currency)),
    external_owner_hash BYTEA NOT NULL DEFAULT ''::bytea CHECK (octet_length(external_owner_hash) IN (0, 32)),
    recorded_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (provider_key, order_id)
);
CREATE INDEX platform_purchases_recent ON platform_purchases (recorded_at DESC, provider_key DESC, order_id DESC);
CREATE INDEX platform_purchases_provider_recent ON platform_purchases (provider_key, recorded_at DESC, order_id DESC);
CREATE INDEX platform_purchases_account_recent ON platform_purchases (account_id, recorded_at DESC, provider_key DESC, order_id DESC);
CREATE INDEX platform_purchases_order ON platform_purchases (order_id);
CREATE INDEX platform_purchases_character_id_fk_idx ON platform_purchases (character_id);

CREATE TABLE platform_purchase_reversals (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    order_id VARCHAR(64) COLLATE "C" NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('refund', 'chargeback')),
    status TEXT NOT NULL CHECK (status IN ('recovered', 'insufficient_assets', 'owner_unavailable')),
    confirmed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    recovered_at TIMESTAMPTZ(6),
    PRIMARY KEY (provider_key, order_id),
    FOREIGN KEY (provider_key, order_id) REFERENCES platform_purchases (provider_key, order_id),
    CHECK ((status = 'recovered') = (recovered_at IS NOT NULL))
);

CREATE TABLE platform_unfulfilled_reversals (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    order_id VARCHAR(64) COLLATE "C" NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('refund', 'chargeback')),
    evidence_hash BYTEA NOT NULL CHECK (octet_length(evidence_hash) = 32),
    confirmed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (provider_key, order_id)
);

CREATE TABLE platform_refund_requests (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    order_id VARCHAR(64) COLLATE "C" NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'confirmed', 'declined', 'evidence_mismatch')),
    requested_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    next_attempt_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    attempt_count INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count BETWEEN 0 AND 64),
    submitted_at TIMESTAMPTZ(6),
    lease_key TEXT,
    lease_until TIMESTAMPTZ(6),
    PRIMARY KEY (provider_key, order_id),
    FOREIGN KEY (provider_key, order_id) REFERENCES platform_purchases (provider_key, order_id),
    CHECK ((lease_key IS NULL) = (lease_until IS NULL)),
    CHECK (status = 'pending' OR lease_key IS NULL)
);
CREATE INDEX platform_refund_requests_pending ON platform_refund_requests (provider_key, next_attempt_at, order_id) WHERE status = 'pending';

CREATE TABLE platform_subscriptions (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    subscription_id VARCHAR(64) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NOT NULL,
    product_key VARCHAR(64) COLLATE "C" NOT NULL,
    external_owner_hash BYTEA NOT NULL CHECK (octet_length(external_owner_hash) IN (0, 32)),
    currency VARCHAR(3) COLLATE "C" NOT NULL,
    amount BIGINT NOT NULL CHECK (amount > 0),
    entitlement VARCHAR(64) COLLATE "C" NOT NULL,
    period_unit TEXT NOT NULL CHECK (period_unit IN ('day', 'week', 'month', 'year')),
    period_count INTEGER NOT NULL CHECK (period_count > 0),
    billing_status TEXT NOT NULL DEFAULT 'unknown' CHECK (billing_status IN ('unknown', 'active', 'canceled', 'processing')),
    billing_updated_at TIMESTAMPTZ(6),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    agreement_check_due_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (provider_key, subscription_id)
);
CREATE INDEX platform_subscriptions_recent ON platform_subscriptions (created_at DESC, provider_key DESC, subscription_id DESC);
CREATE INDEX platform_subscriptions_account_recent ON platform_subscriptions (account_id, created_at DESC, provider_key DESC, subscription_id DESC);
CREATE INDEX platform_subscriptions_provider_recent ON platform_subscriptions (provider_key, created_at DESC, subscription_id DESC);
CREATE INDEX platform_subscription_agreement_due ON platform_subscriptions (provider_key, agreement_check_due_at) WHERE octet_length(external_owner_hash) = 32;

CREATE TABLE platform_subscription_payments (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    transaction_id VARCHAR(64) COLLATE "C" NOT NULL,
    subscription_id VARCHAR(64) COLLATE "C" NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('paid', 'refund', 'chargeback')),
    period_start TIMESTAMPTZ(6) NOT NULL,
    period_end TIMESTAMPTZ(6) NOT NULL CHECK (period_end > period_start),
    updated_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (provider_key, transaction_id),
    FOREIGN KEY (provider_key, subscription_id) REFERENCES platform_subscriptions (provider_key, subscription_id)
);
CREATE INDEX platform_subscription_payment_period ON platform_subscription_payments
    (provider_key, subscription_id, period_start DESC, period_end DESC, transaction_id DESC);
CREATE INDEX platform_subscription_paid_window ON platform_subscription_payments
    (provider_key, subscription_id, period_end, period_start) WHERE state = 'paid';

CREATE TABLE trade_offers (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    seller_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(seller_id) = char_length(seller_id)),
    buyer_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(buyer_id) = char_length(buyer_id)),
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    price BIGINT NOT NULL,
    status VARCHAR(16) COLLATE "C" NOT NULL DEFAULT 'open' CHECK (octet_length(status) = char_length(status)),
    request_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_id) = char_length(request_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT trade_seller_request UNIQUE (seller_id, request_id),
    FOREIGN KEY (seller_id) REFERENCES characters(id),
    FOREIGN KEY (buyer_id) REFERENCES characters(id),
    CHECK (status IN ('open', 'accepted', 'cancelled')),
    CHECK (quantity > 0 AND price >= 0 AND seller_id <> buyer_id)
);
CREATE INDEX trades_for_buyer ON trade_offers (buyer_id, created_at);
CREATE INDEX trades_for_seller ON trade_offers (seller_id, created_at);

CREATE TABLE friend_requests (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    sender_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(sender_id) = char_length(sender_id)),
    target_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(target_id) = char_length(target_id)),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT friend_request_pair UNIQUE (sender_id, target_id),
    FOREIGN KEY (sender_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
);
CREATE INDEX friend_requests_incoming ON friend_requests (target_id, created_at);
CREATE INDEX friend_requests_target_sender ON friend_requests (target_id, sender_id);

CREATE TABLE friendships (
    first_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(first_id) = char_length(first_id)),
    second_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(second_id) = char_length(second_id)),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    first_metadata JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(first_metadata) = 'object' AND octet_length(first_metadata::text) <= 4096),
    second_metadata JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(second_metadata) = 'object' AND octet_length(second_metadata::text) <= 4096),
    PRIMARY KEY (first_id, second_id),
    FOREIGN KEY (first_id) REFERENCES accounts(id),
    FOREIGN KEY (second_id) REFERENCES accounts(id),
    CHECK (first_id < second_id)
);
CREATE INDEX friendships_second ON friendships (second_id, first_id);

CREATE TABLE account_blocks (
    blocker_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(blocker_id) = char_length(blocker_id)),
    target_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(target_id) = char_length(target_id)),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (blocker_id, target_id),
    FOREIGN KEY (blocker_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
);
CREATE INDEX account_blocks_target_id_fk_idx ON account_blocks (target_id);

CREATE TABLE guilds (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    name VARCHAR(32) COLLATE astra_display_name NOT NULL UNIQUE,
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    open_join BOOLEAN NOT NULL,
    description VARCHAR(512) NOT NULL DEFAULT '',
    language VARCHAR(35) NOT NULL DEFAULT '',
    avatar_url VARCHAR(2048) NOT NULL DEFAULT '',
    metadata JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(metadata) = 'object'),
    max_members SMALLINT NOT NULL DEFAULT 64 CHECK (max_members BETWEEN 1 AND 64),
    revision BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (owner_id) REFERENCES accounts(id)
);
CREATE INDEX guilds_owner_id_fk_idx ON guilds (owner_id);

CREATE TABLE guild_members (
    guild_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(guild_id) = char_length(guild_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL UNIQUE CHECK (octet_length(account_id) = char_length(account_id)),
    member_role VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(member_role) = char_length(member_role)),
    joined_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (guild_id, account_id),
    FOREIGN KEY (guild_id) REFERENCES guilds(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (member_role IN ('owner', 'officer', 'member'))
);
CREATE UNIQUE INDEX guild_members_single_owner ON guild_members (guild_id) WHERE member_role = 'owner';
ALTER TABLE guilds ADD CONSTRAINT guild_owner_membership FOREIGN KEY (id, owner_id)
    REFERENCES guild_members(guild_id, account_id) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE guild_invites (
    guild_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(guild_id) = char_length(guild_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (guild_id, account_id),
    FOREIGN KEY (guild_id) REFERENCES guilds(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX guild_invites_account_id_fk_idx ON guild_invites (account_id);

CREATE TABLE guild_applications (
    id VARCHAR(26) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = 26),
    guild_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES guilds(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id),
    state VARCHAR(16) COLLATE "C" NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'approved', 'rejected', 'withdrawn')),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    decided_at TIMESTAMPTZ(6),
    CHECK ((state = 'pending') = (decided_at IS NULL))
);
CREATE UNIQUE INDEX guild_applications_pending_pair ON guild_applications (guild_id, account_id) WHERE state = 'pending';
CREATE INDEX guild_applications_pending_guild ON guild_applications (guild_id, id) WHERE state = 'pending';
CREATE INDEX guild_applications_pending_account ON guild_applications (account_id, id) WHERE state = 'pending';
CREATE INDEX guild_applications_guild_id_fk_idx ON guild_applications (guild_id);
CREATE INDEX guild_applications_account_id_fk_idx ON guild_applications (account_id);

CREATE TABLE guild_bans (
    guild_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES guilds(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id),
    banned_by VARCHAR(64) COLLATE "C" NOT NULL,
    issuer_kind VARCHAR(16) COLLATE "C" NOT NULL CHECK (issuer_kind IN ('officer', 'owner', 'operator')),
    banned_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) CHECK (expires_at > banned_at),
    PRIMARY KEY (guild_id, account_id)
);
CREATE INDEX guild_bans_account_id_fk_idx ON guild_bans (account_id);
CREATE INDEX guild_bans_banned_by_fk_idx ON guild_bans (banned_by);

CREATE TABLE live_topics (
    topic VARCHAR(200) COLLATE "C" PRIMARY KEY CHECK (octet_length(topic) BETWEEN 1 AND 200 AND topic !~ '[^!-~]'),
    revision NUMERIC(20, 0) NOT NULL DEFAULT 1 CHECK (revision BETWEEN 0 AND 18446744073709551615)
);

-- +goose StatementBegin
CREATE FUNCTION astra_notify_live_topic() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.revision = OLD.revision AND NEW.topic = OLD.topic THEN
            RETURN NULL;
        END IF;
    END IF;
    PERFORM pg_catalog.pg_notify('astra_live_v1', NEW.topic);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- PostgreSQL delivers the signal only after the publishing transaction commits.
CREATE TRIGGER astra_live_topic_wake AFTER INSERT OR UPDATE ON live_topics
    FOR EACH ROW EXECUTE FUNCTION astra_notify_live_topic();

CREATE TABLE realtime_streams (
    id VARCHAR(26) COLLATE "C" PRIMARY KEY,
    kind VARCHAR(32) COLLATE "C" NOT NULL,
    stream_key VARCHAR(64) COLLATE "C" NOT NULL,
    expires_at TIMESTAMPTZ(6) NOT NULL,
    reliable_sequence BIGINT NOT NULL DEFAULT 0 CHECK (reliable_sequence >= 0),
    latest_sequence BIGINT NOT NULL DEFAULT 0 CHECK (latest_sequence >= 0),
    publish_second BIGINT NOT NULL DEFAULT 0,
    published_in_second SMALLINT NOT NULL DEFAULT 0 CHECK (published_in_second BETWEEN 0 AND 16),
    UNIQUE (kind, stream_key)
);
CREATE INDEX realtime_streams_expiry ON realtime_streams (expires_at);

CREATE TABLE realtime_stream_accounts (
    stream_id VARCHAR(26) COLLATE "C" NOT NULL REFERENCES realtime_streams(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    PRIMARY KEY (stream_id, account_id)
);
CREATE INDEX realtime_stream_accounts_account ON realtime_stream_accounts (account_id);

CREATE TABLE realtime_stream_members (
    stream_id VARCHAR(26) COLLATE "C" NOT NULL REFERENCES realtime_streams(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES auth_sessions(id) ON DELETE CASCADE,
    presence_id VARCHAR(26) COLLATE "C" NOT NULL UNIQUE,
    connection_id VARCHAR(26) COLLATE "C" NOT NULL,
    access_hash BYTEA NOT NULL CHECK (octet_length(access_hash) = 32),
    status TEXT NOT NULL CHECK (octet_length(status) <= 256),
    hidden BOOLEAN NOT NULL,
    joined_sequence BIGINT NOT NULL CHECK (joined_sequence >= 0),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (stream_id, session_id)
);
CREATE INDEX realtime_stream_members_session ON realtime_stream_members (session_id);
CREATE INDEX realtime_stream_members_expiry ON realtime_stream_members (expires_at);

CREATE TABLE realtime_stream_messages (
    stream_id VARCHAR(26) COLLATE "C" NOT NULL REFERENCES realtime_streams(id) ON DELETE CASCADE,
    reliable BOOLEAN NOT NULL,
    sequence BIGINT NOT NULL CHECK (sequence > 0),
    kind VARCHAR(32) COLLATE "C" NOT NULL,
    is_binary BOOLEAN NOT NULL,
    payload BYTEA NOT NULL CHECK (octet_length(payload) <= 4096),
    recipients VARCHAR(26)[] COLLATE "C" NOT NULL CHECK (cardinality(recipients) BETWEEN 1 AND 64),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (stream_id, reliable, sequence)
);
CREATE INDEX realtime_stream_messages_expiry ON realtime_stream_messages (expires_at);

CREATE TABLE notifications (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (id >= 0),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    event_key VARCHAR(190) COLLATE "C" NOT NULL CHECK (octet_length(event_key) = char_length(event_key)),
    kind VARCHAR(32) COLLATE "C" NOT NULL CHECK (octet_length(kind) = char_length(kind)),
    body JSONB NOT NULL,
    read_at TIMESTAMPTZ(6) NULL,
    deleted_at TIMESTAMPTZ(6) NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT notifications_event UNIQUE (account_id, event_key),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX notifications_inbox ON notifications (account_id, id) WHERE deleted_at IS NULL;
CREATE INDEX notifications_active ON notifications (id) WHERE deleted_at IS NULL;

CREATE TABLE business_notification_batches (
    source VARCHAR(32) COLLATE "C" NOT NULL,
    request_key VARCHAR(64) COLLATE "C" NOT NULL,
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    PRIMARY KEY (source, request_key)
);

CREATE UNLOGGED TABLE online_notification_subscriptions (
    id VARCHAR(26) COLLATE "C" PRIMARY KEY,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES auth_sessions(id) ON DELETE CASCADE,
    access_hash BYTEA NOT NULL CHECK (octet_length(access_hash) = 32),
    expires_at TIMESTAMPTZ(6) NOT NULL
);
CREATE INDEX online_notification_subscriptions_account ON online_notification_subscriptions (account_id, expires_at);
CREATE INDEX online_notification_subscriptions_session ON online_notification_subscriptions (session_id);
CREATE INDEX online_notification_subscriptions_expiry ON online_notification_subscriptions (expires_at);

CREATE UNLOGGED TABLE online_notification_deliveries (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subscription_id VARCHAR(26) COLLATE "C" NOT NULL REFERENCES online_notification_subscriptions(id) ON DELETE CASCADE,
    messages JSONB NOT NULL CHECK (jsonb_typeof(messages) = 'array' AND jsonb_array_length(messages) BETWEEN 1 AND 64),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp() + INTERVAL '10 seconds'
);
CREATE INDEX online_notification_deliveries_subscription ON online_notification_deliveries (subscription_id, id);
CREATE INDEX online_notification_deliveries_expiry ON online_notification_deliveries (expires_at);

CREATE TABLE announcements (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (id > 0),
    created_by VARCHAR(64) COLLATE "C" NOT NULL,
    request_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(request_key) = char_length(request_key)),
    audience VARCHAR(16) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NULL REFERENCES accounts(id),
    title VARCHAR(100) NOT NULL,
    body VARCHAR(2000) NOT NULL,
    delivered BIGINT NOT NULL DEFAULT 0 CHECK (delivered >= 0),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    cursor_at TIMESTAMPTZ(6) NULL,
    cursor_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '' CHECK (octet_length(cursor_id) = char_length(cursor_id)),
    completed_at TIMESTAMPTZ(6) NULL,
    UNIQUE (created_by, request_key),
    CHECK ((audience = 'all' AND account_id IS NULL) OR (audience = 'account' AND account_id IS NOT NULL)),
    CHECK ((cursor_at IS NULL) = (cursor_id = ''))
);
CREATE INDEX announcements_pending ON announcements (id) WHERE completed_at IS NULL;
CREATE INDEX announcements_account_id_fk_idx ON announcements (account_id) WHERE account_id IS NOT NULL;

CREATE TABLE chat_messages (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (id >= 0),
    sender_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(sender_id) = char_length(sender_id)),
    scope VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(scope) = char_length(scope)),
    channel_key VARCHAR(160) COLLATE "C" NOT NULL CHECK (octet_length(channel_key) = char_length(channel_key)),
    client_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(client_id) = char_length(client_id)),
    body VARCHAR(512) NOT NULL,
    edited_body VARCHAR(512) NULL,
    edited_at TIMESTAMPTZ(6) NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    removed_at TIMESTAMPTZ(6) NULL,
    CONSTRAINT chat_client_id UNIQUE (sender_id, client_id),
    FOREIGN KEY (sender_id) REFERENCES accounts(id)
);
CREATE INDEX chat_history ON chat_messages (scope, channel_key, id) WHERE removed_at IS NULL;
CREATE INDEX chat_sender_time ON chat_messages (sender_id, created_at);
CREATE INDEX chat_operator_recent ON chat_messages (id) WHERE removed_at IS NULL AND scope <> 'direct';
CREATE INDEX chat_operator_scope ON chat_messages (scope, id) WHERE removed_at IS NULL;
CREATE INDEX chat_operator_sender ON chat_messages (sender_id, id) WHERE removed_at IS NULL;
CREATE INDEX chat_operator_active_time ON chat_messages (scope, channel_key, created_at, id) WHERE removed_at IS NULL;

CREATE UNLOGGED TABLE chat_live_deliveries (
    scope VARCHAR(12) COLLATE "C" NOT NULL,
    channel_key VARCHAR(129) COLLATE "C" NOT NULL,
    sequence BIGINT NOT NULL CHECK (sequence > 0),
    sender_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    payload JSONB NOT NULL,
    recipients VARCHAR(26)[] COLLATE "C" NOT NULL CHECK (cardinality(recipients) BETWEEN 1 AND 4096),
    expires_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp() + INTERVAL '10 seconds',
    PRIMARY KEY (scope, channel_key, sequence)
);
CREATE INDEX chat_live_deliveries_expiry ON chat_live_deliveries (expires_at);
CREATE INDEX chat_live_deliveries_sender ON chat_live_deliveries (sender_id);

CREATE UNLOGGED TABLE chat_temporary_receipts (
    sender_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    request_key VARCHAR(96) COLLATE "C" NOT NULL,
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    sequence BIGINT NOT NULL CHECK (sequence > 0),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (sender_id, request_key)
);
CREATE INDEX chat_temporary_receipts_expiry ON chat_temporary_receipts (created_at);

CREATE TABLE operator_chat_removal_receipts (
    actor_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    request_key VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    removed INTEGER CHECK (removed BETWEEN 0 AND 100),
    more BOOLEAN,
    PRIMARY KEY (actor_id, request_key),
    CHECK ((removed IS NULL) = (more IS NULL))
);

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
ALTER TABLE reward_outbox ADD CONSTRAINT reward_outbox_tournament
    FOREIGN KEY (tournament_id) REFERENCES tournaments(id) ON DELETE CASCADE;
CREATE INDEX reward_outbox_tournament_idx ON reward_outbox (tournament_id) WHERE tournament_id IS NOT NULL;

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

CREATE TABLE config_contracts (
    config_key VARCHAR(48) COLLATE "C" PRIMARY KEY CHECK (octet_length(config_key) = char_length(config_key)),
    definition_hash BYTEA NULL CHECK (octet_length(definition_hash) = 32),
    schema_data TEXT COLLATE "C" NULL CHECK (octet_length(schema_data) <= 16777215),
    default_data TEXT COLLATE "C" NULL CHECK (octet_length(default_data) <= 65535),
    CHECK ((definition_hash IS NULL AND schema_data IS NULL AND default_data IS NULL)
        OR (definition_hash IS NOT NULL AND schema_data IS NOT NULL AND jsonb_typeof(schema_data::jsonb) = 'object'
            AND (default_data IS NULL OR jsonb_typeof(default_data::jsonb) = 'object')))
);

CREATE TABLE mode_admission (
    mode_key VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (mode_key ~ '^[A-Za-z0-9_.-]+$'),
    paused BOOLEAN NOT NULL,
    changed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp()
);

CREATE TABLE config_releases (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (id >= 0),
    config_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(config_key) = char_length(config_key)),
    operator_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(operator_id) = char_length(operator_id)),
    request_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_id) = char_length(request_id)),
    request_hash BYTEA NOT NULL CHECK (octet_length(request_hash) = 32),
    effective_at TIMESTAMPTZ(6) NOT NULL,
    rollout_percent SMALLINT NOT NULL CHECK (rollout_percent BETWEEN 0 AND 255),
    segment_id VARCHAR(48) COLLATE "C" REFERENCES account_segments(id),
    format_version BIGINT NOT NULL CHECK (format_version BETWEEN 0 AND 4294967295),
    value_data JSONB NULL,
    is_reset BOOLEAN NOT NULL DEFAULT FALSE,
    notice_pending BOOLEAN NOT NULL DEFAULT FALSE,
    CONSTRAINT config_request UNIQUE (operator_id, request_id),
    CHECK (rollout_percent BETWEEN 1 AND 100),
    CHECK ((is_reset = FALSE AND value_data IS NOT NULL) OR
           (is_reset = TRUE AND value_data IS NULL AND rollout_percent = 100 AND notice_pending = FALSE AND segment_id IS NULL)),
    CHECK (segment_id IS NULL OR config_key NOT LIKE '/runtime/%')
);
CREATE INDEX config_timeline ON config_releases (config_key, effective_at DESC, id DESC);
CREATE INDEX config_reset ON config_releases (config_key, is_reset, id);
CREATE INDEX config_notice_due ON config_releases (notice_pending, effective_at, id);
CREATE INDEX config_segments ON config_releases (segment_id) WHERE segment_id IS NOT NULL;

CREATE TABLE audit_log (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (id >= 0),
    actor_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(actor_id) = char_length(actor_id)),
    action VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(action) = char_length(action)),
    target VARCHAR(160) COLLATE "C" NOT NULL CHECK (octet_length(target) = char_length(target)),
    outcome VARCHAR(16) COLLATE "C" NOT NULL DEFAULT 'pending' CHECK (octet_length(outcome) = char_length(outcome)),
    details JSONB NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    completed_at TIMESTAMPTZ(6) NULL,
    CHECK (outcome IN ('pending', 'success', 'failed'))
);
CREATE INDEX audit_actor ON audit_log (actor_id, id);
CREATE INDEX audit_action ON audit_log (action, id);
CREATE INDEX audit_target ON audit_log (target, id);
CREATE INDEX audit_time ON audit_log (created_at, id);

CREATE TABLE operator_mutation_receipts (
    actor_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    request_key VARCHAR(96) COLLATE "C" NOT NULL,
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    response_data JSONB,
    PRIMARY KEY (actor_id, request_key)
);

CREATE TABLE room_control_operations (
    operation_id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    actor_id VARCHAR(64) COLLATE "C" NOT NULL,
    request_key VARCHAR(96) COLLATE "C" NOT NULL,
    room_id VARCHAR(64) COLLATE "C" NOT NULL,
    control_kind VARCHAR(16) NOT NULL CHECK (control_kind IN ('admission', 'listing', 'policy')),
    authority VARCHAR(64) COLLATE "C" NOT NULL,
    revision BIGINT NOT NULL CHECK (revision > 0),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    payload JSONB NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    previous_policy JSONB NOT NULL CHECK (jsonb_typeof(previous_policy) = 'object'),
    applied_room JSONB CHECK (jsonb_typeof(applied_room) = 'object'),
    cancelled BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK (NOT cancelled OR applied_room IS NULL),
    UNIQUE (actor_id, request_key),
    UNIQUE (room_id, authority, revision)
);
CREATE UNIQUE INDEX room_control_pending ON room_control_operations (room_id, authority) WHERE applied_room IS NULL AND NOT cancelled;

CREATE TABLE account_notes (
    id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY CHECK (id >= 0),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    author_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(author_id) = char_length(author_id)),
    request_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_id) = char_length(request_id)),
    body VARCHAR(2048) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    deleted_at TIMESTAMPTZ(6) NULL,
    CONSTRAINT account_notes_request UNIQUE (author_id, request_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    FOREIGN KEY (author_id) REFERENCES accounts(id)
);
CREATE INDEX account_notes_timeline ON account_notes (account_id, id);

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
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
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
    PRIMARY KEY (board_id, window_id, character_id),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE,
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE CASCADE,
    CHECK (score BETWEEN -9007199254740991 AND 9007199254740991),
    CHECK (secondary_score BETWEEN -9007199254740991 AND 9007199254740991),
    CHECK ((historical_score IS NULL) = (historical_secondary_score IS NULL)),
    CHECK ((historical_revision IS NOT NULL) = (historical_score IS NOT NULL OR historical_hidden))
);
CREATE INDEX scoreboards_high ON scoreboard_entries (board_id, window_id, published_score DESC, published_secondary_score DESC, character_id) WHERE published_active;
CREATE INDEX scoreboards_low ON scoreboard_entries (board_id, window_id, published_score, published_secondary_score, character_id) WHERE published_active;
CREATE INDEX scoreboard_settlement_high ON scoreboard_entries (board_id, window_id, score DESC, secondary_score DESC, character_id) WHERE active;
CREATE INDEX scoreboard_settlement_low ON scoreboard_entries (board_id, window_id, score, secondary_score, character_id) WHERE active;
CREATE INDEX scoreboard_entries_character_id_fk_idx ON scoreboard_entries (character_id);

CREATE TABLE scoreboard_requests (
    board_id VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(board_id) = char_length(board_id)),
    request_key VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(request_key) = char_length(request_key)),
    payload_hash BYTEA NOT NULL CHECK (octet_length(payload_hash) = 32),
    response_data JSONB NULL,
    PRIMARY KEY (board_id, request_key),
    FOREIGN KEY (board_id) REFERENCES scoreboards(id) ON DELETE CASCADE
);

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

CREATE TABLE presence_follows (
    session_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(session_id) = char_length(session_id)),
    watcher_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(watcher_id) = char_length(watcher_id)),
    target_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(target_id) = char_length(target_id)),
    PRIMARY KEY (session_id, target_id),
    FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE,
    FOREIGN KEY (watcher_id) REFERENCES accounts(id) ON DELETE CASCADE,
    FOREIGN KEY (target_id) REFERENCES accounts(id) ON DELETE CASCADE,
    CHECK (watcher_id <> target_id)
);
CREATE INDEX presence_follow_pair ON presence_follows (watcher_id, target_id);
CREATE INDEX presence_follows_target_id_fk_idx ON presence_follows (target_id);

CREATE TABLE presence_statuses (
    session_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(session_id) = char_length(session_id)),
    status_text VARCHAR(160) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (session_id) REFERENCES account_presence(session_id) ON DELETE CASCADE
);

-- Presence uses a shared wakeup without updating a shared revision row on
-- ordinary heartbeats. Authoritative snapshots still handle time-only expiry.
-- +goose StatementBegin
CREATE FUNCTION astra_notify_presence() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    CASE TG_TABLE_NAME
    WHEN 'account_presence' THEN
        IF TG_OP = 'INSERT' THEN
            IF NEW.expires_at <= statement_timestamp() THEN
                RETURN NULL;
            END IF;
        ELSIF TG_OP = 'DELETE' THEN
            IF OLD.expires_at <= statement_timestamp() THEN
                RETURN NULL;
            END IF;
        ELSIF NEW.account_id = OLD.account_id AND
              (NEW.expires_at > statement_timestamp()) = (OLD.expires_at > statement_timestamp()) THEN
            RETURN NULL;
        END IF;
    WHEN 'presence_statuses' THEN
        IF TG_OP = 'UPDATE' THEN
            IF NEW.status_text = OLD.status_text AND NEW.updated_at = OLD.updated_at AND NEW.session_id = OLD.session_id THEN
                RETURN NULL;
            END IF;
        END IF;
    WHEN 'presence_follows' THEN
        IF TG_OP = 'UPDATE' THEN
            IF NEW IS NOT DISTINCT FROM OLD THEN
                RETURN NULL;
            END IF;
        END IF;
    END CASE;
    PERFORM pg_catalog.pg_notify('astra_live_v1', 'presence');
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER astra_presence_wake AFTER INSERT OR UPDATE OR DELETE ON account_presence
    FOR EACH ROW EXECUTE FUNCTION astra_notify_presence();
CREATE TRIGGER astra_presence_wake AFTER INSERT OR UPDATE OR DELETE ON presence_statuses
    FOR EACH ROW EXECUTE FUNCTION astra_notify_presence();
CREATE TRIGGER astra_presence_wake AFTER INSERT OR UPDATE OR DELETE ON presence_follows
    FOR EACH ROW EXECUTE FUNCTION astra_notify_presence();

CREATE TABLE platform_commerce_scopes (
    provider_key varchar(24) PRIMARY KEY,
    commerce_scope varchar(96) NOT NULL
);

CREATE TABLE platform_report_sources (
    provider_key varchar(24) PRIMARY KEY,
    cursor_at timestamptz NOT NULL,
    claim text NOT NULL DEFAULT '',
    lease_until timestamptz NOT NULL DEFAULT '-infinity',
    next_poll_at timestamptz NOT NULL DEFAULT '-infinity',
    last_checked_at timestamptz,
    last_success_at timestamptz,
    last_error text NOT NULL DEFAULT ''
);

CREATE TABLE platform_report_entries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider_key varchar(24) NOT NULL REFERENCES platform_report_sources(provider_key),
    transaction_id varchar(64) NOT NULL,
    order_id varchar(64) NOT NULL,
    subscription_id varchar(64) NOT NULL,
    source_status varchar(64) NOT NULL,
    source_at timestamptz NOT NULL,
    evidence_hash bytea NOT NULL CHECK (octet_length(evidence_hash) = 32),
    evidence jsonb NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','open','resolved')),
    outcome varchar(64) NOT NULL DEFAULT 'pending',
    was_issue boolean NOT NULL DEFAULT false,
    attempts integer NOT NULL DEFAULT 0,
    retry_at timestamptz NOT NULL DEFAULT '-infinity',
    first_seen_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    UNIQUE(provider_key,transaction_id,source_at,source_status,evidence_hash)
);

CREATE INDEX platform_report_entries_retry ON platform_report_entries(provider_key,retry_at,id)
    WHERE state IN ('pending','open');
CREATE INDEX platform_report_entries_issues ON platform_report_entries(id DESC) WHERE was_issue;
CREATE INDEX platform_report_entries_open_issue ON platform_report_entries(provider_key,transaction_id,source_at)
    WHERE state = 'open';
