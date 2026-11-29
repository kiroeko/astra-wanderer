CREATE TABLE storage_objects (
    collection_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(collection_key) = char_length(collection_key)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    account_owner_id VARCHAR(64) COLLATE "C" GENERATED ALWAYS AS (NULLIF(owner_id, '@system')) STORED,
    object_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(object_key) = char_length(object_key)),
    format_version BIGINT NOT NULL CHECK (format_version BETWEEN 0 AND 4294967295),
    revision VARCHAR(26) COLLATE "C" NOT NULL CHECK (octet_length(revision) = char_length(revision)),
    value_data JSONB NOT NULL,
    read_access SMALLINT NOT NULL DEFAULT 0 CHECK (read_access BETWEEN 0 AND 255),
    server_write_only BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (collection_key, owner_id, object_key),
    FOREIGN KEY (account_owner_id) REFERENCES accounts(id) ON DELETE CASCADE,
    CHECK (read_access <= 2),
    CHECK (owner_id <> '@system' OR (read_access = 2 AND server_write_only))
);
CREATE INDEX storage_objects_account_owner_fk_idx ON storage_objects (account_owner_id) WHERE account_owner_id IS NOT NULL;
CREATE INDEX storage_objects_owner_lookup ON storage_objects (owner_id, collection_key, object_key);
CREATE INDEX storage_objects_key_lookup ON storage_objects (object_key, collection_key, owner_id);

CREATE TABLE storage_index_scopes (
    collection_key VARCHAR(48) COLLATE "C" PRIMARY KEY CHECK (octet_length(collection_key) = char_length(collection_key))
);

CREATE TABLE storage_index_definitions (
    collection_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(collection_key) = char_length(collection_key)),
    index_name VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(index_name) = char_length(index_name)),
    json_path VARCHAR(192) COLLATE "C" NOT NULL CHECK (octet_length(json_path) = char_length(json_path)),
    value_kind VARCHAR(16) COLLATE "C" NOT NULL CHECK (value_kind IN ('string', 'number')),
    object_filter JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(object_filter) = 'array' AND jsonb_array_length(object_filter) <= 8),
    PRIMARY KEY (collection_key, index_name),
    FOREIGN KEY (collection_key) REFERENCES storage_index_scopes(collection_key)
);

CREATE TABLE storage_index_values (
    collection_key VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(collection_key) = char_length(collection_key)),
    index_name VARCHAR(48) COLLATE "C" NOT NULL CHECK (octet_length(index_name) = char_length(index_name)),
    owner_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(owner_id) = char_length(owner_id)),
    object_key VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(object_key) = char_length(object_key)),
    text_value BYTEA NULL CHECK (octet_length(text_value) <= 256),
    number_value NUMERIC NULL,
    PRIMARY KEY (collection_key, index_name, owner_id, object_key),
    FOREIGN KEY (collection_key, index_name) REFERENCES storage_index_definitions(collection_key, index_name) ON DELETE CASCADE,
    FOREIGN KEY (collection_key, owner_id, object_key) REFERENCES storage_objects(collection_key, owner_id, object_key) ON DELETE CASCADE
);
CREATE INDEX storage_text_search ON storage_index_values (collection_key, index_name, text_value, owner_id, object_key);
CREATE INDEX storage_number_search ON storage_index_values (collection_key, index_name, number_value, owner_id, object_key);
CREATE INDEX storage_index_values_collection_key_owner_id_object_key_fk_idx ON storage_index_values (collection_key, owner_id, object_key);
