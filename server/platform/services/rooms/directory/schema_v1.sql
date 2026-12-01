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

CREATE FUNCTION astra_publish_room_listing() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO room_listings (room_id) VALUES (NEW.id);
    RETURN NEW;
END;
$$;
CREATE TRIGGER hosted_rooms_publish_listing AFTER INSERT ON hosted_rooms
    FOR EACH ROW WHEN (NEW.parent_room_id IS NULL) EXECUTE FUNCTION astra_publish_room_listing();

CREATE TABLE hosted_seats (
    character_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(character_id) = char_length(character_id)),
    room_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(room_id) = char_length(room_id)),
    access_generation BIGINT NOT NULL DEFAULT 0 CHECK (access_generation >= 0),
    access_session_id VARCHAR(64) COLLATE "C",
    takeover_resume_hash BYTEA CHECK (takeover_resume_hash IS NULL OR (octet_length(takeover_resume_hash) = 32 AND access_session_id IS NOT NULL)),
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
