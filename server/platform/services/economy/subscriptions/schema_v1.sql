CREATE TABLE platform_subscriptions (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    subscription_id VARCHAR(64) COLLATE "C" NOT NULL,
    account_id VARCHAR(64) COLLATE "C" NOT NULL,
    product_key VARCHAR(64) COLLATE "C" NOT NULL,
    external_owner_hash BYTEA NOT NULL CHECK (octet_length(external_owner_hash) IN (0, 32)),
    currency VARCHAR(3) COLLATE "C" NOT NULL,
    amount BIGINT NOT NULL CHECK (amount > 0),
    entitlement VARCHAR(64) COLLATE "C" NOT NULL,
    period_unit TEXT NOT NULL CHECK (period_unit IN ('day', 'week', 'month', 'year')),
    period_count INTEGER NOT NULL CHECK (period_count > 0),
    billing_status TEXT NOT NULL DEFAULT 'unknown' CHECK (billing_status IN ('unknown', 'active', 'canceled', 'processing')),
    billing_updated_at TIMESTAMPTZ(6),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    agreement_check_due_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (provider_key, subscription_id)
);
CREATE INDEX platform_subscriptions_recent ON platform_subscriptions (created_at DESC, provider_key DESC, subscription_id DESC);
CREATE INDEX platform_subscriptions_account_recent ON platform_subscriptions (account_id, created_at DESC, provider_key DESC, subscription_id DESC);
CREATE INDEX platform_subscriptions_provider_recent ON platform_subscriptions (provider_key, created_at DESC, subscription_id DESC);
CREATE INDEX platform_subscription_agreement_due ON platform_subscriptions (provider_key, agreement_check_due_at) WHERE octet_length(external_owner_hash) = 32;

CREATE TABLE platform_subscription_payments (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    transaction_id VARCHAR(64) COLLATE "C" NOT NULL,
    subscription_id VARCHAR(64) COLLATE "C" NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('paid', 'refund', 'chargeback')),
    period_start TIMESTAMPTZ(6) NOT NULL,
    period_end TIMESTAMPTZ(6) NOT NULL CHECK (period_end > period_start),
    updated_at TIMESTAMPTZ(6) NOT NULL,
    PRIMARY KEY (provider_key, transaction_id),
    FOREIGN KEY (provider_key, subscription_id) REFERENCES platform_subscriptions (provider_key, subscription_id)
);
CREATE INDEX platform_subscription_payment_period ON platform_subscription_payments
    (provider_key, subscription_id, period_start DESC, period_end DESC, transaction_id DESC);
CREATE INDEX platform_subscription_paid_window ON platform_subscription_payments
    (provider_key, subscription_id, period_end, period_start) WHERE state = 'paid';
