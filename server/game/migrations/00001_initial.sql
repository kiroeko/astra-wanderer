-- +goose Up

CREATE TABLE player_main_worlds (
    world_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES world_states(id) ON DELETE CASCADE
);

CREATE TABLE player_world_safe_points (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_main_worlds(world_id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    x INTEGER NOT NULL,
    y INTEGER NOT NULL,
    z INTEGER NOT NULL,
    PRIMARY KEY (world_id,account_id)
);
CREATE INDEX player_world_safe_points_account ON player_world_safe_points (account_id);

CREATE TABLE player_home_worlds (
    world_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES world_states(id) ON DELETE CASCADE
);

CREATE TABLE player_saves (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    protagonist_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_main_worlds(world_id) ON DELETE CASCADE,
    world_level INTEGER NOT NULL DEFAULT 1 CHECK (world_level BETWEEN 1 AND 8),
    world_level_revision BIGINT NOT NULL DEFAULT 1 CHECK (world_level_revision > 0),
    unlocked_world_level INTEGER NOT NULL DEFAULT 1 CHECK (unlocked_world_level BETWEEN 1 AND 8),
    player_experience BIGINT NOT NULL DEFAULT 0 CHECK (player_experience BETWEEN 0 AND 1000000000000),
    overflow_experience BIGINT NOT NULL DEFAULT 0 CHECK (overflow_experience >= 0 AND overflow_experience < 1000000000000),
    world_change_after TIMESTAMPTZ(6),
    resume_character_id VARCHAR(64) COLLATE "C" REFERENCES characters(id) ON DELETE SET NULL,
    resume_map_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (resume_map_key <> ''),
    resume_home_world_id VARCHAR(64) COLLATE "C" REFERENCES player_home_worlds(world_id) ON DELETE SET NULL,
    away BOOLEAN NOT NULL DEFAULT FALSE,
    dungeon_room VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    quest_landing JSONB CHECK (quest_landing IS NULL OR jsonb_typeof(quest_landing)='object'),
    visit_origin JSONB CHECK (visit_origin IS NULL OR jsonb_typeof(visit_origin)='object'),
    home_landing JSONB CHECK (home_landing IS NULL OR jsonb_typeof(home_landing)='object'),
    quest_revision BIGINT NOT NULL DEFAULT 0 CHECK (quest_revision >= 0),
    formation_revision BIGINT NOT NULL DEFAULT 0 CHECK (formation_revision >= 0),
    CHECK (world_level<=unlocked_world_level AND world_level>=unlocked_world_level-1)
);
CREATE INDEX player_saves_protagonist_fk ON player_saves (protagonist_id);
CREATE INDEX player_saves_world_fk ON player_saves (world_id);
CREATE INDEX player_saves_resume_character_fk ON player_saves (resume_character_id);
CREATE INDEX player_saves_resume_home_fk ON player_saves (resume_home_world_id);

CREATE TABLE player_level_milestones (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    level INTEGER NOT NULL CHECK (level BETWEEN 2 AND 60),
    reached_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (account_id, level)
);

CREATE TABLE player_world_visit_moves (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES player_saves(account_id) ON DELETE CASCADE,
    id VARCHAR(64) COLLATE "C" NOT NULL UNIQUE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    source JSONB NOT NULL CHECK (jsonb_typeof(source)='object'),
    target_world VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    target_room VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    redirected_from VARCHAR(64) COLLATE "C",
    target JSONB NOT NULL CHECK (jsonb_typeof(target)='object'),
    own_return BOOLEAN NOT NULL DEFAULT FALSE,
    released BOOLEAN NOT NULL DEFAULT FALSE,
    arrived BOOLEAN NOT NULL DEFAULT FALSE,
    grant_data JSONB CHECK (grant_data IS NULL OR jsonb_typeof(grant_data)='object'),
    next_attempt TIMESTAMPTZ(6) NOT NULL DEFAULT clock_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL DEFAULT (clock_timestamp()+interval '90 seconds'),
    CHECK (redirected_from IS NULL OR (released AND own_return AND redirected_from<>target_world))
);
CREATE INDEX player_world_visit_moves_pending ON player_world_visit_moves(next_attempt) WHERE grant_data IS NULL AND NOT arrived;

CREATE TABLE player_profiles (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES player_saves(account_id) ON DELETE CASCADE,
    avatar VARCHAR(64) COLLATE "C" NOT NULL,
    background VARCHAR(64) COLLATE "C" NOT NULL,
    frame VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    title VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    signature VARCHAR(160) NOT NULL DEFAULT '',
    birth_month SMALLINT NOT NULL DEFAULT 0,
    birth_day SMALLINT NOT NULL DEFAULT 0,
    CHECK ((birth_month=0 AND birth_day=0) OR (birth_month BETWEEN 1 AND 12 AND birth_day BETWEEN 1 AND 31))
);

CREATE TABLE player_profile_unlocks (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_profiles(account_id) ON DELETE CASCADE,
    kind VARCHAR(12) COLLATE "C" NOT NULL CHECK (kind IN ('avatar','background','frame','title')),
    item_key VARCHAR(64) COLLATE "C" NOT NULL,
    PRIMARY KEY (account_id,kind,item_key)
);

CREATE TABLE player_showcase (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_profiles(account_id) ON DELETE CASCADE,
    slot SMALLINT NOT NULL CHECK (slot BETWEEN 1 AND 9),
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    PRIMARY KEY (account_id,slot)
);
CREATE INDEX player_showcase_character ON player_showcase(character_id);

CREATE TABLE player_profile_renames (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_profiles(account_id) ON DELETE CASCADE,
    request_id VARCHAR(96) COLLATE "C" NOT NULL,
    requested_name VARCHAR(32) COLLATE "C" NOT NULL,
    requested_revision VARCHAR(20) COLLATE "C" NOT NULL,
    result_revision VARCHAR(20) COLLATE "C" NOT NULL,
    PRIMARY KEY (account_id,request_id)
);

CREATE TABLE player_stamina (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES player_saves(account_id) ON DELETE CASCADE,
    balance BIGINT NOT NULL CHECK (balance >= 0),
    progress BIGINT NOT NULL CHECK (progress >= 0 AND progress < 86400000),
    settled_at TIMESTAMPTZ(3) NOT NULL
);

CREATE TABLE player_stamina_restorations (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_stamina(account_id) ON DELETE CASCADE,
    request_id VARCHAR(96) COLLATE "C" NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL,
    response JSONB NOT NULL CHECK (jsonb_typeof(response) = 'object'),
    PRIMARY KEY (account_id, request_id)
);

CREATE SEQUENCE player_formation_revision;

CREATE TABLE player_shop_exchanges (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    request_id VARCHAR(96) COLLATE "C" NOT NULL,
    offer_key VARCHAR(64) COLLATE "C" NOT NULL,
    response JSONB NOT NULL CHECK (jsonb_typeof(response) = 'object'),
    PRIMARY KEY (account_id, request_id)
);

CREATE TABLE player_formations (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    name VARCHAR(64) NOT NULL CHECK (length(name) > 0),
    first_character_id VARCHAR(64) COLLATE "C" REFERENCES characters(id) ON DELETE CASCADE,
    second_character_id VARCHAR(64) COLLATE "C" REFERENCES characters(id) ON DELETE CASCADE,
    third_character_id VARCHAR(64) COLLATE "C" REFERENCES characters(id) ON DELETE CASCADE,
    active BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK (first_character_id IS NOT NULL OR (NOT active AND second_character_id IS NULL)),
    CHECK (third_character_id IS NULL OR second_character_id IS NOT NULL),
    CHECK (first_character_id <> second_character_id AND first_character_id <> third_character_id AND second_character_id <> third_character_id)
);
CREATE INDEX player_formations_account ON player_formations (account_id,id);
CREATE UNIQUE INDEX player_formations_active ON player_formations (account_id) WHERE active;
CREATE INDEX player_formations_first_character ON player_formations (first_character_id);
CREATE INDEX player_formations_second_character ON player_formations (second_character_id) WHERE second_character_id IS NOT NULL;
CREATE INDEX player_formations_third_character ON player_formations (third_character_id) WHERE third_character_id IS NOT NULL;

CREATE TABLE player_character_vitals (
    character_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    health INTEGER NOT NULL CHECK (health BETWEEN 0 AND 1000000)
);

CREATE TABLE player_character_buffs (
    layer BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    buff_key VARCHAR(64) COLLATE "C" NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    rule JSONB NOT NULL CHECK (jsonb_typeof(rule)='object')
);
CREATE INDEX player_character_buffs_character_key ON player_character_buffs(character_id,buff_key,layer);

CREATE TABLE player_food_actions (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    request_id VARCHAR(96) COLLATE "C" NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    response JSONB NOT NULL CHECK (jsonb_typeof(response)='object'),
    PRIMARY KEY (account_id,request_id)
);

CREATE TABLE player_character_affinity (
    character_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES characters(id) ON DELETE CASCADE,
    experience BIGINT NOT NULL CHECK (experience BETWEEN 0 AND 1000000000000)
);

CREATE TABLE player_affinity_grants (
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    source VARCHAR(64) COLLATE "C" NOT NULL,
    PRIMARY KEY (character_id,source)
);

CREATE TABLE player_formation_room_projections (
    room_id VARCHAR(64) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL CHECK (revision > 0),
    signal VARCHAR(64) COLLATE "C" NOT NULL CHECK (signal IN ('character-growth', 'character-effect', 'formation-edit')),
    payload JSONB NOT NULL CHECK (jsonb_typeof(payload)='object'),
    applied_host VARCHAR(64) COLLATE "C",
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    retry_after TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (room_id,account_id)
);

CREATE TABLE player_affinity_device_use (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    device_key VARCHAR(64) COLLATE "C" NOT NULL,
    next_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (account_id,world_id,map_key,device_key)
);

CREATE TABLE dungeon_completions (
    room_id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    room_epoch CHAR(16) COLLATE "C" NOT NULL CHECK (room_epoch ~ '^[0-9a-f]{16}$'),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL,
    clear_tick BIGINT NOT NULL CHECK (clear_tick BETWEEN 1 AND 4503599627370495),
    cleared_at TIMESTAMPTZ(6) NOT NULL,
    claim_until TIMESTAMPTZ(6) NOT NULL CHECK (claim_until >= cleared_at),
    reward_policy JSONB NOT NULL CHECK (jsonb_typeof(reward_policy) = 'object'),
    delivery_digest BYTEA NOT NULL CHECK (octet_length(delivery_digest) = 32)
);

CREATE TABLE dungeon_reward_claims (
    room_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES dungeon_completions(room_id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    claimed_at TIMESTAMPTZ(6),
    delivery JSONB,
    PRIMARY KEY (room_id, character_id),
    CHECK ((claimed_at IS NULL) = (delivery IS NULL))
);

CREATE INDEX dungeon_reward_character ON dungeon_reward_claims (character_id, room_id);

CREATE TABLE dungeon_returns (
    source_room VARCHAR(64) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    world_id VARCHAR(64) COLLATE "C" NOT NULL,
    world_mode VARCHAR(64) COLLATE "C" NOT NULL,
    world_owner VARCHAR(64) COLLATE "C" NOT NULL,
    landing JSONB NOT NULL CHECK (jsonb_typeof(landing)='object'),
    target_room VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    next_attempt TIMESTAMPTZ(6) DEFAULT statement_timestamp(),
    completed_at TIMESTAMPTZ(6),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (source_room, character_id)
);
CREATE INDEX dungeon_returns_due ON dungeon_returns (next_attempt) WHERE completed_at IS NULL AND next_attempt IS NOT NULL;
CREATE INDEX dungeon_returns_account ON dungeon_returns (account_id);
CREATE INDEX dungeon_returns_character ON dungeon_returns (character_id);

CREATE TABLE dungeon_entry_worlds (
    activity_room VARCHAR(64) COLLATE "C" NOT NULL,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    source JSONB NOT NULL CHECK (jsonb_typeof(source)='object'),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (activity_room,character_id)
);
CREATE INDEX dungeon_entry_worlds_account ON dungeon_entry_worlds(account_id,created_at DESC);
CREATE INDEX dungeon_entry_worlds_character ON dungeon_entry_worlds(character_id);

CREATE TABLE dungeon_reward_usage (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    activity_key VARCHAR(64) COLLATE "C" NOT NULL,
    period TEXT COLLATE "C" NOT NULL,
    claims BIGINT NOT NULL CHECK (claims > 0),
    PRIMARY KEY (account_id, activity_key, period)
);

CREATE TABLE dungeon_unlocks (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    activity_key VARCHAR(64) COLLATE "C" NOT NULL,
    unlocked_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (account_id, activity_key)
);


CREATE TABLE dungeon_parties (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    owner_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    request_key VARCHAR(96) COLLATE "C" NOT NULL,
    requested_members JSONB NOT NULL CHECK (jsonb_typeof(requested_members) = 'array'),
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    source_room VARCHAR(64) COLLATE "C" NOT NULL,
    source_map VARCHAR(64) COLLATE "C" NOT NULL,
    source_epoch CHAR(16) COLLATE "C" NOT NULL,
    activity_key VARCHAR(64) COLLATE "C" NOT NULL,
    entrance_key VARCHAR(64) COLLATE "C" NOT NULL,
    invite_until TIMESTAMPTZ(6) NOT NULL,
    ready_until TIMESTAMPTZ(6) NOT NULL DEFAULT (statement_timestamp() + interval '90 seconds'),
    check_after TIMESTAMPTZ(6) NOT NULL DEFAULT (statement_timestamp() + interval '90 seconds'),
    started BOOLEAN NOT NULL DEFAULT FALSE,
    activity_room VARCHAR(64) COLLATE "C" UNIQUE,
    ended_at TIMESTAMPTZ(6),
    UNIQUE (owner_id,request_key),
    CHECK (activity_room IS NULL OR started)
);

CREATE INDEX dungeon_party_checks ON dungeon_parties (check_after, id) WHERE ended_at IS NULL;
CREATE INDEX dungeon_party_expiry ON dungeon_parties (ended_at, id) WHERE ended_at IS NOT NULL;
CREATE INDEX dungeon_party_world ON dungeon_parties (world_id);

CREATE TABLE dungeon_party_members (
    party_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES dungeon_parties(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    accepted_at TIMESTAMPTZ(6),
    character_id VARCHAR(64) COLLATE "C" REFERENCES characters(id) ON DELETE CASCADE,
    ready_formation JSONB CHECK (jsonb_typeof(ready_formation) = 'object'),
    return_landing JSONB CHECK (jsonb_typeof(return_landing)='object'),
    PRIMARY KEY (party_id, account_id),
    CHECK ((character_id IS NULL) = (ready_formation IS NULL)),
    CHECK (character_id IS NULL OR accepted_at IS NOT NULL)
);

CREATE INDEX dungeon_party_account ON dungeon_party_members (account_id, party_id);
CREATE INDEX dungeon_party_character ON dungeon_party_members (character_id) WHERE character_id IS NOT NULL;

CREATE TABLE dungeon_entry_reservations (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES player_saves(account_id) ON DELETE CASCADE,
    room_id VARCHAR(64) COLLATE "C" NOT NULL,
    token VARCHAR(64) COLLATE "C" NOT NULL,
    expires_at TIMESTAMPTZ(6) NOT NULL DEFAULT (clock_timestamp() + interval '1 minute')
);
CREATE INDEX dungeon_entry_reservations_expiry ON dungeon_entry_reservations (expires_at);

CREATE TABLE player_revival_visits (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_main_worlds(world_id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (map_key <> ''),
    point_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (point_key <> ''),
    visited_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (world_id, account_id, map_key, point_key)
);

CREATE INDEX player_revival_visits_latest ON player_revival_visits (world_id, account_id, visited_at DESC, map_key, point_key);
CREATE INDEX player_revival_visits_account ON player_revival_visits (account_id);

CREATE TABLE player_revival_passages (
    request_key VARCHAR(96) COLLATE "C" PRIMARY KEY,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL,
    host_id VARCHAR(64) COLLATE "C" NOT NULL,
    source_room VARCHAR(64) COLLATE "C" NOT NULL,
    target_room VARCHAR(64) COLLATE "C" NOT NULL DEFAULT '',
    destination JSONB NOT NULL CHECK (jsonb_typeof(destination) = 'object'),
    grant_data JSONB CHECK (jsonb_typeof(grant_data) = 'object'),
    expires_at TIMESTAMPTZ(6) NOT NULL
);

CREATE INDEX player_revival_passages_host ON player_revival_passages (host_id, expires_at) WHERE grant_data IS NULL;
CREATE INDEX player_revival_passages_account ON player_revival_passages (account_id, session_id, expires_at DESC);
CREATE INDEX player_revival_passages_character ON player_revival_passages (character_id);
CREATE INDEX player_revival_passages_expiry ON player_revival_passages (expires_at);

CREATE TABLE player_quests (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    quest_key VARCHAR(64) COLLATE "C" NOT NULL,
    attempt BIGINT GENERATED BY DEFAULT AS IDENTITY UNIQUE,
    step_key VARCHAR(64) COLLATE "C" NOT NULL,
    world_id VARCHAR(64) COLLATE "C" UNIQUE REFERENCES world_states(id) ON DELETE SET NULL,
    retry_room_id VARCHAR(64) COLLATE "C",
    entered BOOLEAN NOT NULL DEFAULT FALSE,
    entry_authorized BOOLEAN NOT NULL DEFAULT FALSE,
    completed BOOLEAN NOT NULL DEFAULT FALSE,
    playing BOOLEAN NOT NULL DEFAULT FALSE,
    objective_count INTEGER NOT NULL DEFAULT 0 CHECK (objective_count BETWEEN 0 AND 10000),
    reward_receipt JSONB CHECK (reward_receipt IS NULL OR (completed AND jsonb_typeof(reward_receipt) = 'object')),
    origin JSONB CHECK (origin IS NULL OR jsonb_typeof(origin)='object'),
    step_since TIMESTAMPTZ(6) NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (account_id, quest_key),
    CHECK (NOT (completed AND entered)),
    CHECK (NOT playing OR entered)
);
CREATE TABLE player_quest_participation (
    attempt BIGINT NOT NULL REFERENCES player_quests(attempt) ON DELETE CASCADE,
    world_id VARCHAR(64) COLLATE "C",
    started_at TIMESTAMPTZ(6) NOT NULL,
    ended_at TIMESTAMPTZ(6),
    PRIMARY KEY (attempt, started_at),
    CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE UNIQUE INDEX player_quest_participation_active ON player_quest_participation (attempt) WHERE ended_at IS NULL;

CREATE TABLE player_quest_room_projections (
    room_id VARCHAR(64) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    generation BIGINT GENERATED BY DEFAULT AS IDENTITY UNIQUE,
    activity JSONB,
    retire BOOLEAN NOT NULL,
    applied_host VARCHAR(64) COLLATE "C",
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT clock_timestamp(),
    retry_after TIMESTAMPTZ(6) NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (room_id, account_id),
    CHECK ((activity IS NULL) = retire)
);
CREATE INDEX player_quest_room_projections_by_age ON player_quest_room_projections (updated_at);

CREATE TABLE player_main_quest_runs (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    quest_key VARCHAR(64) COLLATE "C" NOT NULL,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_main_worlds(world_id) ON DELETE CASCADE,
    started_at TIMESTAMPTZ(6) NOT NULL,
    ended_at TIMESTAMPTZ(6),
    PRIMARY KEY (account_id, started_at),
    CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE UNIQUE INDEX player_main_quests_active ON player_main_quest_runs (account_id) WHERE ended_at IS NULL;
CREATE INDEX player_main_quest_runs_world ON player_main_quest_runs (world_id);

CREATE TABLE player_quest_defeats (
    account_id VARCHAR(64) COLLATE "C" NOT NULL,
    quest_key VARCHAR(64) COLLATE "C" NOT NULL,
    step_key VARCHAR(64) COLLATE "C" NOT NULL,
    event_key VARCHAR(64) COLLATE "C" NOT NULL,
    PRIMARY KEY (account_id, quest_key, step_key, event_key),
    FOREIGN KEY (account_id, quest_key) REFERENCES player_quests(account_id, quest_key) ON DELETE CASCADE
);

CREATE TABLE player_quest_item_deliveries (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    quest_key VARCHAR(64) COLLATE "C" NOT NULL,
    step_key VARCHAR(64) COLLATE "C" NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL,
    PRIMARY KEY (account_id, quest_key, step_key, item_key)
);

CREATE TABLE player_objective_progress (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    objective_key VARCHAR(64) COLLATE "C" NOT NULL,
    progress INT NOT NULL CHECK (progress BETWEEN 1 AND 10000),
    completed_at TIMESTAMPTZ(6),
    claim_receipt JSONB CHECK (claim_receipt IS NULL OR (completed_at IS NOT NULL AND jsonb_typeof(claim_receipt) = 'object')),
    PRIMARY KEY (account_id,objective_key)
);

CREATE TABLE player_stat_counts (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    event_kind VARCHAR(32) COLLATE "C" NOT NULL,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    source_key VARCHAR(64) COLLATE "C" NOT NULL,
    total BIGINT NOT NULL CHECK (total > 0),
    PRIMARY KEY (account_id,event_kind,map_key,source_key)
);

CREATE TABLE player_stat_events (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    event_kind VARCHAR(32) COLLATE "C" NOT NULL,
    event_digest BYTEA NOT NULL CHECK (octet_length(event_digest) = 32),
    PRIMARY KEY (account_id,event_kind,event_digest)
);

CREATE TABLE character_growth_actions (
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    request_id VARCHAR(96) COLLATE "C" NOT NULL,
    request_data JSONB NOT NULL,
    response_data JSONB NOT NULL,
    PRIMARY KEY (account_id, request_id)
);

CREATE TABLE exploration_drops (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    room_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(room_id) = char_length(room_id)),
    map_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(map_key) = char_length(map_key)),
    world_id VARCHAR(64) COLLATE "C" REFERENCES world_states(id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    position_x INT NOT NULL,
    position_z INT NOT NULL,
    position_y INT NOT NULL DEFAULT 0,
    space_id BIGINT NOT NULL DEFAULT 0 CHECK (space_id BETWEEN 0 AND 4294967295),
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    defeat_epoch NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (defeat_epoch BETWEEN 0 AND 18446744073709551615),
    defeat_tick NUMERIC(20, 0) NOT NULL DEFAULT 0 CHECK (defeat_tick BETWEEN 0 AND 18446744073709551615),
    guard_actor BIGINT NOT NULL DEFAULT 0 CHECK (guard_actor BETWEEN 0 AND 4294967295),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    claimed_at TIMESTAMPTZ(6) NULL,
    level_after INTEGER CHECK (level_after > 0),
    experience_after BIGINT CHECK (experience_after >= 0),
    CHECK ((claimed_at IS NULL AND level_after IS NULL AND experience_after IS NULL)
        OR (claimed_at IS NOT NULL AND level_after IS NOT NULL AND experience_after IS NOT NULL)),
    FOREIGN KEY (character_id) REFERENCES characters(id) ON DELETE CASCADE
);
CREATE INDEX exploration_room_drops ON exploration_drops (room_id, character_id, claimed_at, expires_at);
CREATE INDEX exploration_world_drops ON exploration_drops (world_id, map_key, character_id, claimed_at, expires_at)
    WHERE world_id IS NOT NULL;
CREATE INDEX exploration_unclaimed_expiry ON exploration_drops (expires_at,id) WHERE claimed_at IS NULL;

CREATE TABLE world_boss_rewards (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    room_id VARCHAR(64) COLLATE "C" NOT NULL,
    room_epoch CHAR(16) COLLATE "C" NOT NULL CHECK (room_epoch ~ '^[0-9a-f]{16}$'),
    x INTEGER NOT NULL,
    y INTEGER NOT NULL,
    z INTEGER NOT NULL,
    space_id BIGINT NOT NULL CHECK (space_id BETWEEN 0 AND 4294967295),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    reward JSONB NOT NULL CHECK (jsonb_typeof(reward)='object')
);
CREATE INDEX world_boss_rewards_world ON world_boss_rewards(world_id,map_key,expires_at);
CREATE INDEX world_boss_rewards_expiry ON world_boss_rewards(expires_at,id);

CREATE TABLE world_boss_reward_claims (
    reward_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_boss_rewards(id) ON DELETE CASCADE,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES player_saves(account_id) ON DELETE CASCADE,
    claimed_at TIMESTAMPTZ(6),
    delivery JSONB,
    PRIMARY KEY (reward_id,account_id),
    CHECK ((claimed_at IS NULL) = (delivery IS NULL))
);
CREATE INDEX world_boss_reward_claims_account ON world_boss_reward_claims(account_id);

CREATE TABLE exploration_collection_receipts (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    node_key VARCHAR(64) COLLATE "C" NOT NULL,
    generation BIGINT NOT NULL CHECK (generation > 0),
    id VARCHAR(64) COLLATE "C" NOT NULL UNIQUE,
    item_key VARCHAR(64) COLLATE "C" NOT NULL,
    quantity BIGINT NOT NULL CHECK (quantity > 0),
    level_after INT NOT NULL CHECK (level_after > 0),
    experience_after BIGINT NOT NULL CHECK (experience_after >= 0),
    claimed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    available_at TIMESTAMPTZ(6),
    delivery JSONB,
    PRIMARY KEY (world_id, map_key, node_key, generation),
    CHECK (available_at IS NULL OR available_at > claimed_at)
);
CREATE INDEX exploration_collection_character ON exploration_collection_receipts (character_id);

CREATE TABLE exploration_collection_states (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    node_key VARCHAR(64) COLLATE "C" NOT NULL,
    generation BIGINT NOT NULL CHECK (generation > 0),
    available_at TIMESTAMPTZ(6),
    PRIMARY KEY (world_id,map_key,node_key),
    CHECK (available_at IS NOT NULL OR generation = 1)
);

CREATE TABLE exploration_encounter_completions (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    encounter_key VARCHAR(64) COLLATE "C" NOT NULL,
    source_room_id VARCHAR(64) COLLATE "C" NOT NULL,
    source_epoch NUMERIC(20, 0) NOT NULL CHECK (source_epoch BETWEEN 1 AND 18446744073709551615),
    source_tick NUMERIC(20, 0) NOT NULL CHECK (source_tick BETWEEN 1 AND 18446744073709551615),
    completed_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (world_id, map_key, encounter_key)
);

CREATE TABLE exploration_guard_refreshes (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    spawn_key VARCHAR(64) COLLATE "C" NOT NULL,
    defeated_at TIMESTAMPTZ(6) NOT NULL,
    ready_at TIMESTAMPTZ(6) CHECK (ready_at > defeated_at),
    boss_reward_id VARCHAR(64) COLLATE "C",
    boss_defeat_room VARCHAR(64) COLLATE "C",
    boss_defeat_tick BIGINT CHECK (boss_defeat_tick BETWEEN 1 AND 4503599627370495),
    boss_ordinal INTEGER CHECK (boss_ordinal BETWEEN 1 AND 65535),
    CHECK (num_nonnulls(boss_reward_id,boss_defeat_room,boss_defeat_tick,boss_ordinal) IN (0,4)),
    PRIMARY KEY (world_id,map_key,spawn_key)
);

CREATE TABLE exploration_guard_activations (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    spawn_key VARCHAR(64) COLLATE "C" NOT NULL,
    ready_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (world_id,map_key,spawn_key)
);

CREATE TABLE exploration_encounter_awards (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    world_id VARCHAR(64) COLLATE "C" NOT NULL,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    encounter_key VARCHAR(64) COLLATE "C" NOT NULL,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    delivery JSONB NOT NULL CHECK (jsonb_typeof(delivery)='object'),
    FOREIGN KEY (world_id,map_key,encounter_key) REFERENCES exploration_encounter_completions(world_id,map_key,encounter_key) ON DELETE CASCADE,
    UNIQUE (world_id,map_key,encounter_key,character_id)
);
CREATE INDEX exploration_encounter_awards_character ON exploration_encounter_awards (character_id);

CREATE TABLE exploration_encounter_declines (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    source_room_id VARCHAR(64) COLLATE "C" NOT NULL,
    source_epoch NUMERIC(20, 0) NOT NULL,
    source_tick NUMERIC(20, 0) NOT NULL,
    guard_actor BIGINT NOT NULL CHECK (guard_actor BETWEEN 1 AND 4294967295),
    PRIMARY KEY (world_id, source_room_id, source_epoch, source_tick, guard_actor)
);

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

CREATE TABLE expedition_object_states (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    object_key VARCHAR(64) COLLATE "C" NOT NULL,
    revision NUMERIC(20,0) NOT NULL CHECK (revision > 0 AND revision <= 18446744073709551615),
    activated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    active BOOLEAN NOT NULL DEFAULT TRUE,
    PRIMARY KEY (world_id,map_key,object_key)
);

CREATE TABLE expedition_object_actions (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    request_id VARCHAR(96) COLLATE "C" NOT NULL,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    object_key VARCHAR(64) COLLATE "C" NOT NULL,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    revision NUMERIC(20, 0) NOT NULL CHECK (revision BETWEEN 1 AND 18446744073709551615),
    activated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT expedition_object_request UNIQUE (world_id, character_id, request_id)
);
CREATE INDEX expedition_object_actions_character_id_fk_idx ON expedition_object_actions (character_id);

CREATE TABLE home_furniture (
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    id VARCHAR(64) COLLATE "C" NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL,
    x INTEGER NOT NULL,
    z INTEGER NOT NULL,
    heading SMALLINT NOT NULL CHECK (heading BETWEEN 0 AND 359),
    visit_handle VARCHAR(64) COLLATE "C" REFERENCES personal_world_memberships(visit_handle)
        ON UPDATE SET NULL ON DELETE SET NULL,
    PRIMARY KEY (world_id,map_key,id),
    UNIQUE (world_id,map_key,x,z)
);
CREATE INDEX home_furniture_visit_handle ON home_furniture(visit_handle) WHERE visit_handle IS NOT NULL;

CREATE TABLE home_furniture_actions (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY,
    world_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES world_states(id) ON DELETE CASCADE,
    map_key VARCHAR(64) COLLATE "C" NOT NULL,
    character_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES characters(id) ON DELETE CASCADE,
    request_id VARCHAR(96) COLLATE "C" NOT NULL,
    operation VARCHAR(8) COLLATE "C" NOT NULL CHECK (operation IN ('place','reclaim')),
    request_data JSONB NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL,
    furniture_id VARCHAR(64) COLLATE "C" NOT NULL,
    x INTEGER NOT NULL,
    z INTEGER NOT NULL,
    heading SMALLINT NOT NULL CHECK (heading BETWEEN 0 AND 359),
    committed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    UNIQUE (world_id,character_id,request_id)
);
CREATE INDEX home_furniture_actions_character ON home_furniture_actions(character_id);
