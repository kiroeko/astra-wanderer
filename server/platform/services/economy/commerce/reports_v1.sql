CREATE TABLE platform_report_sources (
    provider_key varchar(24) PRIMARY KEY,
    cursor_at timestamptz NOT NULL,
    claim text NOT NULL DEFAULT '',
    lease_until timestamptz NOT NULL DEFAULT '-infinity',
    next_poll_at timestamptz NOT NULL DEFAULT '-infinity',
    last_checked_at timestamptz,
    last_success_at timestamptz,
    last_error text NOT NULL DEFAULT ''
);

CREATE TABLE platform_report_entries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider_key varchar(24) NOT NULL REFERENCES platform_report_sources(provider_key),
    transaction_id varchar(64) NOT NULL,
    order_id varchar(64) NOT NULL,
    subscription_id varchar(64) NOT NULL,
    source_status varchar(64) NOT NULL,
    source_at timestamptz NOT NULL,
    evidence_hash bytea NOT NULL CHECK (octet_length(evidence_hash) = 32),
    evidence jsonb NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','open','resolved')),
    outcome varchar(64) NOT NULL DEFAULT 'pending',
    was_issue boolean NOT NULL DEFAULT false,
    attempts integer NOT NULL DEFAULT 0,
    retry_at timestamptz NOT NULL DEFAULT '-infinity',
    first_seen_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    UNIQUE(provider_key,transaction_id,source_at,source_status,evidence_hash)
);

CREATE INDEX platform_report_entries_retry ON platform_report_entries(provider_key,retry_at,id)
    WHERE state IN ('pending','open');
CREATE INDEX platform_report_entries_issues ON platform_report_entries(id DESC) WHERE was_issue;
CREATE INDEX platform_report_entries_open_issue ON platform_report_entries(provider_key,transaction_id,source_at)
    WHERE state = 'open';
