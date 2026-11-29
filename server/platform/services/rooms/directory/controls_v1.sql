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
