CREATE TABLE friend_requests (
    id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(id) = char_length(id)),
    sender_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(sender_id) = char_length(sender_id)),
    target_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(target_id) = char_length(target_id)),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    CONSTRAINT friend_request_pair UNIQUE (sender_id, target_id),
    FOREIGN KEY (sender_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
);
CREATE INDEX friend_requests_incoming ON friend_requests (target_id, created_at);
CREATE INDEX friend_requests_target_sender ON friend_requests (target_id, sender_id);

CREATE TABLE friendships (
    first_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(first_id) = char_length(first_id)),
    second_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(second_id) = char_length(second_id)),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    first_metadata JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(first_metadata) = 'object' AND octet_length(first_metadata::text) <= 4096),
    second_metadata JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(second_metadata) = 'object' AND octet_length(second_metadata::text) <= 4096),
    PRIMARY KEY (first_id, second_id),
    FOREIGN KEY (first_id) REFERENCES accounts(id),
    FOREIGN KEY (second_id) REFERENCES accounts(id),
    CHECK (first_id < second_id)
);
CREATE INDEX friendships_second ON friendships (second_id, first_id);

CREATE TABLE account_blocks (
    blocker_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(blocker_id) = char_length(blocker_id)),
    target_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(target_id) = char_length(target_id)),
    created_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (blocker_id, target_id),
    FOREIGN KEY (blocker_id) REFERENCES accounts(id),
    FOREIGN KEY (target_id) REFERENCES accounts(id)
);
CREATE INDEX account_blocks_target_id_fk_idx ON account_blocks (target_id);
