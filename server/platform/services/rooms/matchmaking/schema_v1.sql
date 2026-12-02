CREATE TABLE match_tickets (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    mode_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(mode_key) = char_length(mode_key)),
    party_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(party_id) = char_length(party_id)),
    batch_id VARCHAR(64) COLLATE "C" NULL CHECK (octet_length(batch_id) = char_length(batch_id)),
    match_state VARCHAR(16) COLLATE "C" NOT NULL CHECK (octet_length(match_state) = char_length(match_state)),
    payload JSONB NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    retry_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    confirm_until TIMESTAMPTZ(6) NULL,
    CHECK (match_state IN ('queued', 'confirming', 'preparing', 'allocating', 'matched', 'failed')),
    CHECK (match_state <> 'confirming' OR COALESCE(payload->>'confirmation_next_state', '') IN ('preparing', 'allocating'))
);
CREATE INDEX match_queue ON match_tickets (match_state, mode_key, created_at, id);
CREATE INDEX match_batch ON match_tickets (batch_id, match_state);
CREATE INDEX match_party ON match_tickets (party_id, match_state);
CREATE INDEX match_expiry ON match_tickets (expires_at);
CREATE INDEX match_retry ON match_tickets (match_state, retry_at);
CREATE INDEX match_confirm_deadline ON match_tickets (match_state, confirm_until, batch_id);

CREATE TABLE match_queue_positions (
    mode_key VARCHAR(64) COLLATE "C" PRIMARY KEY,
    next_created_at TIMESTAMPTZ(6) NOT NULL,
    next_ticket_id VARCHAR(64) COLLATE "C" NOT NULL
);

CREATE TABLE match_ticket_members (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(account_id) = char_length(account_id)),
    ticket_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(ticket_id) = char_length(ticket_id)),
    slot SMALLINT NOT NULL CHECK (slot BETWEEN 0 AND 255),
    confirmed_at TIMESTAMPTZ(6) NULL,
    confirmed_admission JSONB,
    CONSTRAINT match_ticket_slot UNIQUE (ticket_id, slot),
    FOREIGN KEY (ticket_id) REFERENCES match_tickets(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id),
    CHECK (slot < 64),
    CHECK (confirmed_admission IS NULL OR (confirmed_at IS NOT NULL AND jsonb_typeof(confirmed_admission) = 'object'))
);
