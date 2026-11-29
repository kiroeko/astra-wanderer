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
