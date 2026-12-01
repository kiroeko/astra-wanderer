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
    email VARCHAR(254) COLLATE "C" NOT NULL DEFAULT '' CHECK (octet_length(email) = char_length(email)),
    username VARCHAR(32) COLLATE "C" NOT NULL DEFAULT '' CHECK (username = '' OR username ~ '^[a-z0-9_.-]{3,32}$'),
    display_name VARCHAR(32) NOT NULL,
    profile_revision BIGINT NOT NULL DEFAULT 1 CHECK (profile_revision > 0),
    password_hash BYTEA NOT NULL CHECK (octet_length(password_hash) <= 128),
    guest_key_hash BYTEA UNIQUE CHECK (octet_length(guest_key_hash) = 32),
    guest BOOLEAN GENERATED ALWAYS AS (guest_key_hash IS NOT NULL AND username = '') STORED,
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
    CHECK (username <> '' OR guest OR deletion_requested_at IS NOT NULL),
    CHECK (NOT guest OR (role = 'player' AND email = '' AND octet_length(password_hash) = 0))
);
CREATE UNIQUE INDEX accounts_contact_email ON accounts (email) WHERE email <> '';
CREATE UNIQUE INDEX accounts_login_username ON accounts (username) WHERE username <> '';
CREATE INDEX accounts_staff ON accounts (role, id);
CREATE INDEX accounts_creation_order ON accounts (created_at, id);
CREATE INDEX accounts_operator_acl_key_fk_idx ON accounts (operator_acl_key);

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
    replaced_by VARCHAR(64) COLLATE "C",
    takeover_resume_hash BYTEA CHECK (octet_length(takeover_resume_hash) = 32),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (scope IN ('game', 'operator')),
    CHECK (replaced_by IS NULL OR scope = 'game' AND revoked_at IS NOT NULL AND room_access_revoked AND replaced_by <> id),
    CHECK (takeover_resume_hash IS NULL OR scope = 'game')
);
CREATE INDEX auth_sessions_expiry ON auth_sessions (refresh_expires);
CREATE INDEX auth_sessions_account_id_fk_idx ON auth_sessions (account_id);
