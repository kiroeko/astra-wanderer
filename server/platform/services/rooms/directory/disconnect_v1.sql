CREATE UNLOGGED TABLE realtime_disconnect_commands (
    host_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES room_hosts(id) ON DELETE CASCADE,
    incarnation VARCHAR(26) COLLATE "C" NOT NULL,
    id VARCHAR(26) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES auth_sessions(id) ON DELETE CASCADE,
    reason VARCHAR(32) COLLATE "C" NOT NULL CHECK (reason IN ('session_disconnected', 'session_maintenance')),
    targets JSONB NOT NULL CHECK (jsonb_typeof(targets) = 'object' AND octet_length(targets::text) <= 4096),
    issued_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp() + INTERVAL '30 seconds',
    PRIMARY KEY (host_id, incarnation, id)
);
CREATE INDEX realtime_disconnects_expiry ON realtime_disconnect_commands (expires_at);
CREATE INDEX realtime_disconnects_owner ON realtime_disconnect_commands (account_id);
CREATE INDEX realtime_disconnects_session ON realtime_disconnect_commands (session_id);
