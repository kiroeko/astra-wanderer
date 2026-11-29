CREATE TABLE platform_identities (
    provider_key VARCHAR(24) COLLATE "C" NOT NULL CHECK (octet_length(provider_key) = char_length(provider_key)),
    external_id VARCHAR(96) COLLATE "C" NOT NULL CHECK (octet_length(external_id) = char_length(external_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(revision) = 26),
    PRIMARY KEY (provider_key, external_id),
    CONSTRAINT platform_account UNIQUE (provider_key, account_id),
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX platform_identities_account_id_fk_idx ON platform_identities (account_id);
