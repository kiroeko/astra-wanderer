CREATE TABLE platform_purchases (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL CHECK (octet_length(provider_key) = char_length(provider_key)),
    order_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(order_id) = char_length(order_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    character_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(character_id) = char_length(character_id)),
    product_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(product_key) = char_length(product_key)),
    gold BIGINT NOT NULL,
    item_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(item_key) = char_length(item_key)),
    quantity BIGINT NOT NULL,
    amount BIGINT NOT NULL,
    currency VARCHAR(3) COLLATE "C" NOT NULL CHECK (octet_length(currency) = char_length(currency)),
    external_owner_hash BYTEA NOT NULL DEFAULT ''::bytea CHECK (octet_length(external_owner_hash) IN (0, 32)),
    recorded_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (provider_key, order_id)
);
CREATE INDEX platform_purchases_recent ON platform_purchases (recorded_at DESC, provider_key DESC, order_id DESC);
CREATE INDEX platform_purchases_provider_recent ON platform_purchases (provider_key, recorded_at DESC, order_id DESC);
CREATE INDEX platform_purchases_account_recent ON platform_purchases (account_id, recorded_at DESC, provider_key DESC, order_id DESC);
CREATE INDEX platform_purchases_order ON platform_purchases (order_id);
CREATE INDEX platform_purchases_character_id_fk_idx ON platform_purchases (character_id);

CREATE TABLE platform_purchase_reversals (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    order_id VARCHAR(64) COLLATE "C" NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('refund', 'chargeback')),
    status TEXT NOT NULL CHECK (status IN ('recovered', 'insufficient_assets', 'owner_unavailable')),
    confirmed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    recovered_at TIMESTAMPTZ(6),
    PRIMARY KEY (provider_key, order_id),
    FOREIGN KEY (provider_key, order_id) REFERENCES platform_purchases (provider_key, order_id),
    CHECK ((status = 'recovered') = (recovered_at IS NOT NULL))
);

CREATE TABLE platform_unfulfilled_reversals (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    order_id VARCHAR(64) COLLATE "C" NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('refund', 'chargeback')),
    evidence_hash BYTEA NOT NULL CHECK (octet_length(evidence_hash) = 32),
    confirmed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (provider_key, order_id)
);

CREATE TABLE platform_refund_requests (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL,
    order_id VARCHAR(64) COLLATE "C" NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'confirmed', 'declined', 'evidence_mismatch')),
    requested_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    next_attempt_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    attempt_count INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count BETWEEN 0 AND 64),
    submitted_at TIMESTAMPTZ(6),
    lease_key TEXT,
    lease_until TIMESTAMPTZ(6),
    PRIMARY KEY (provider_key, order_id),
    FOREIGN KEY (provider_key, order_id) REFERENCES platform_purchases (provider_key, order_id),
    CHECK ((lease_key IS NULL) = (lease_until IS NULL)),
    CHECK (status = 'pending' OR lease_key IS NULL)
);
CREATE INDEX platform_refund_requests_pending ON platform_refund_requests (provider_key, next_attempt_at, order_id) WHERE status = 'pending';

CREATE TABLE platform_commerce_scopes (
    provider_key varchar(24) PRIMARY KEY,
    commerce_scope varchar(96) NOT NULL
);
