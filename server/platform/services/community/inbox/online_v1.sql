CREATE UNLOGGED TABLE online_notification_subscriptions (
    id VARCHAR(26) COLLATE "C" PRIMARY KEY,
    account_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    session_id VARCHAR(64) COLLATE "C" NOT NULL REFERENCES auth_sessions(id) ON DELETE CASCADE,
    access_hash BYTEA NOT NULL CHECK (octet_length(access_hash) = 32),
    expires_at TIMESTAMPTZ(6) NOT NULL
);
CREATE INDEX online_notification_subscriptions_account ON online_notification_subscriptions (account_id, expires_at);
CREATE INDEX online_notification_subscriptions_session ON online_notification_subscriptions (session_id);
CREATE INDEX online_notification_subscriptions_expiry ON online_notification_subscriptions (expires_at);

CREATE UNLOGGED TABLE online_notification_deliveries (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subscription_id VARCHAR(26) COLLATE "C" NOT NULL REFERENCES online_notification_subscriptions(id) ON DELETE CASCADE,
    messages JSONB NOT NULL CHECK (jsonb_typeof(messages) = 'array' AND jsonb_array_length(messages) BETWEEN 1 AND 64),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp() + INTERVAL '10 seconds'
);
CREATE INDEX online_notification_deliveries_subscription ON online_notification_deliveries (subscription_id, id);
CREATE INDEX online_notification_deliveries_expiry ON online_notification_deliveries (expires_at);
