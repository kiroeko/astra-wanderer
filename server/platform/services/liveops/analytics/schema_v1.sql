CREATE TABLE analytics_event_kinds (
    kind VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (kind ~ '^[A-Za-z0-9_.-]+$')
);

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
