CREATE TABLE mode_admission (
    mode_key VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (mode_key ~ '^[A-Za-z0-9_.-]+$'),
    paused BOOLEAN NOT NULL,
    changed_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp()
);
