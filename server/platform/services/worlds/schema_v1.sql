CREATE TABLE world_states (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    format_version BIGINT NOT NULL CHECK (format_version BETWEEN 0 AND 4294967295),
    revision NUMERIC(20, 0) NOT NULL DEFAULT 1 CHECK (revision BETWEEN 0 AND 18446744073709551615),
    state_data JSONB NOT NULL,
    personal BOOLEAN NOT NULL DEFAULT FALSE,
    visit_policy TEXT NOT NULL DEFAULT 'anyone_request' CHECK (visit_policy IN ('anyone_request','friends_request','friends_open','closed')),
    visits_locked BOOLEAN NOT NULL DEFAULT FALSE,
    visits_suspended BOOLEAN NOT NULL DEFAULT FALSE,
    visits_open BOOLEAN GENERATED ALWAYS AS (personal AND NOT temporary AND visit_policy <> 'closed' AND NOT visits_locked AND NOT visits_suspended) STORED NOT NULL,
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

CREATE TABLE personal_world_map_visits (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (map_key <> ''),
    visit_policy TEXT NOT NULL CHECK (visit_policy IN ('friends_open','friends_request','closed')),
    PRIMARY KEY (world_id, map_key)
);

CREATE TABLE personal_world_map_editors (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (map_key <> ''),
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    PRIMARY KEY (world_id, map_key, account_id)
);
CREATE INDEX personal_world_map_editors_account ON personal_world_map_editors (account_id);

CREATE VIEW personal_world_visit_policies AS
    SELECT w.id AS world_id, ''::varchar(64) COLLATE "C" AS map_key, w.visit_policy, w.visits_open
    FROM world_states w
    UNION ALL
    SELECT p.world_id, p.map_key, p.visit_policy, (p.visit_policy <> 'closed') AS visits_open
    FROM personal_world_map_visits p;

CREATE TABLE personal_world_visit_requests (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    requested_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    approval_deadline TIMESTAMPTZ(6),
    approved_until TIMESTAMPTZ(6),
    applicant_session VARCHAR(64) COLLATE "C",
    PRIMARY KEY (world_id, account_id, map_key)
);
CREATE INDEX personal_world_visit_requests_account ON personal_world_visit_requests (account_id, world_id);

CREATE TABLE personal_world_memberships (
    character_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    token VARCHAR(64) COLLATE "C" NOT NULL,
    visit_map VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    visit_handle VARCHAR(64) COLLATE "C" GENERATED ALWAYS AS
        (CASE WHEN visit_map <> '' THEN NULLIF(token,'') END) STORED UNIQUE,
    visit_approved_until TIMESTAMPTZ(6),
    direct_visit BOOLEAN NOT NULL DEFAULT FALSE,
    temporary_visit BOOLEAN GENERATED ALWAYS AS (direct_visit OR visit_approved_until IS NOT NULL OR visit_map <> '') STORED NOT NULL,
    room_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    previous_room_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    host_id VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    host_incarnation VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    recover_until TIMESTAMPTZ(6),
    entered_at TIMESTAMPTZ(6),
    entered_room VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    entered_mode VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    ended_by_owner_offline BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CHECK (NOT direct_visit OR visit_approved_until IS NULL)
);
CREATE INDEX personal_world_memberships_world ON personal_world_memberships (world_id, character_id);
CREATE INDEX personal_world_visit_hosts ON personal_world_memberships (host_id, host_incarnation)
    WHERE token <> '' AND temporary_visit;

CREATE VIEW authorized_personal_world_memberships AS
    SELECT m.* FROM personal_world_memberships m
    JOIN world_states w ON w.id=m.world_id
    JOIN accounts o ON o.id=w.owner_id
    JOIN characters c ON c.id=m.character_id
    LEFT JOIN personal_world_visit_policies p ON p.world_id=m.world_id AND p.map_key=m.visit_map
    WHERE m.token<>'' AND w.personal AND w.retired_at IS NULL AND o.deletion_requested_at IS NULL AND
        (c.account_id=w.owner_id OR m.entered_at IS NOT NULL AND (m.visit_map<>'' OR NOT w.visits_suspended) OR p.visits_open AND (
            m.direct_visit AND p.visit_policy='friends_open'
            OR m.visit_approved_until IS NOT NULL AND (m.room_id<>'' OR m.visit_approved_until>statement_timestamp())
            OR m.visit_map='' AND EXISTS (SELECT 1 FROM personal_world_visitors v
                WHERE v.world_id=m.world_id AND v.account_id=c.account_id)
        ));

CREATE TABLE personal_world_positions (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    mode_key VARCHAR(64) COLLATE "C" NOT NULL,
    x INTEGER NOT NULL,
    y INTEGER NOT NULL DEFAULT 0,
    z INTEGER NOT NULL,
    PRIMARY KEY (world_id, character_id, mode_key)
);
