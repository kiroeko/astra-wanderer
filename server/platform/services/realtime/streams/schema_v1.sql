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
