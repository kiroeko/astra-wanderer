CREATE TABLE account_email_verifications (
    account_id VARCHAR(64) COLLATE "C" PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    email VARCHAR(254) COLLATE "C" NOT NULL CHECK (email <> '' AND octet_length(email) = char_length(email)),
    token_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    verified_at TIMESTAMPTZ(6) NULL
);
CREATE INDEX account_email_verifications_expiry ON account_email_verifications (expires_at, account_id) WHERE verified_at IS NULL;

CREATE TABLE password_resets (
    token_hash BYTEA PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX password_resets_account ON password_resets (account_id, created_at);
CREATE INDEX password_resets_expiry ON password_resets (expires_at);

CREATE FUNCTION astra_clear_email_proofs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM account_email_verifications WHERE account_id = NEW.id;
    DELETE FROM password_resets WHERE account_id = NEW.id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER astra_account_email_changed AFTER UPDATE OF email ON accounts
    FOR EACH ROW WHEN (OLD.email IS DISTINCT FROM NEW.email) EXECUTE FUNCTION astra_clear_email_proofs();
