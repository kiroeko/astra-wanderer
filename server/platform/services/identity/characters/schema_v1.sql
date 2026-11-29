CREATE TABLE deleted_characters (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id))
);

CREATE TABLE characters (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    name VARCHAR(32) COLLATE astra_display_name NOT NULL,
    template_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(template_key) = char_length(template_key)),
    save_data JSONB NOT NULL,
    save_version NUMERIC(20, 0) NOT NULL DEFAULT 1 CHECK (save_version BETWEEN 0 AND 18446744073709551615),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT characters_account_name UNIQUE (account_id, name),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE TRIGGER characters_updated_at BEFORE UPDATE ON characters
    FOR EACH ROW EXECUTE FUNCTION astra_touch_updated_at();
