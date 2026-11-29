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
