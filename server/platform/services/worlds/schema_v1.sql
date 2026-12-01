CREATE TABLE world_states (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    format_version BIGINT NOT NULL CHECK (format_version BETWEEN 0 AND 4294967295),
    revision NUMERIC(20, 0) NOT NULL DEFAULT 1 CHECK (revision BETWEEN 0 AND 18446744073709551615),
    state_data JSONB NOT NULL,
    personal BOOLEAN NOT NULL DEFAULT FALSE,
    visit_policy TEXT NOT NULL DEFAULT 'anyone_request' CHECK (visit_policy IN ('anyone_request','friends_request','closed')),
    visits_suspended BOOLEAN NOT NULL DEFAULT FALSE,
    visits_open BOOLEAN GENERATED ALWAYS AS (personal AND NOT temporary AND visit_policy <> 'closed' AND NOT visits_suspended) STORED NOT NULL,
    temporary BOOLEAN NOT NULL DEFAULT FALSE,
    retired_at TIMESTAMPTZ(6),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CHECK (NOT temporary OR personal),
    CHECK (retired_at IS NULL OR temporary),
    FOREIGN KEY (owner_id) REFERENCES accounts(id)
);
CREATE UNIQUE INDEX world_owner_mode ON world_states (owner_id,mode_key) WHERE retired_at IS NULL;
CREATE INDEX world_states_retired ON world_states (retired_at,id) WHERE retired_at IS NOT NULL;
CREATE TRIGGER world_states_updated_at BEFORE UPDATE ON world_states
    FOR EACH ROW EXECUTE FUNCTION astra_touch_updated_at();

CREATE TABLE personal_world_visitors (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    can_edit BOOLEAN NOT NULL,
    PRIMARY KEY (world_id, account_id)
);
CREATE INDEX personal_world_visitors_account ON personal_world_visitors (account_id, world_id);

CREATE TABLE personal_world_visit_requests (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    requested_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    approved_until TIMESTAMPTZ(6),
    PRIMARY KEY (world_id, account_id)
);
CREATE INDEX personal_world_visit_requests_account ON personal_world_visit_requests (account_id, world_id);

CREATE TABLE personal_world_memberships (
    character_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    token VARCHAR(64) COLLATE "C" NOT NULL,
    visit_approved_until TIMESTAMPTZ(6),
    room_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    previous_room_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    host_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    host_incarnation VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    recover_until TIMESTAMPTZ(6),
    ended_by_owner_offline BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX personal_world_memberships_world ON personal_world_memberships (world_id, character_id);
CREATE INDEX personal_world_visit_hosts ON personal_world_memberships (host_id, host_incarnation)
    WHERE token <> '' AND visit_approved_until IS NOT NULL;

CREATE TABLE personal_world_positions (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    mode_key VARCHAR(64) COLLATE "C" NOT NULL,
    x INTEGER NOT NULL,
    y INTEGER NOT NULL DEFAULT 0,
    z INTEGER NOT NULL,
    PRIMARY KEY (world_id, character_id, mode_key)
);
