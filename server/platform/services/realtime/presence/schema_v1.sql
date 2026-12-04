CREATE TABLE account_presence (
    session_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(session_id) = char_length(session_id)),
    account_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(account_id) = char_length(account_id)),
    expires_at TIMESTAMPTZ(6) NOT NULL,
    play_until TIMESTAMPTZ(6),
    FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE,
    FOREIGN KEY (account_id) REFERENCES accounts(id)
);
CREATE INDEX presence_account_expiry ON account_presence (account_id, expires_at);
CREATE INDEX presence_expiry ON account_presence (expires_at);

CREATE VIEW online_game_presence AS
    SELECT p.account_id, p.session_id, COALESCE(p.play_until > statement_timestamp(), FALSE) AS in_game
    FROM account_presence p
    JOIN auth_sessions s ON s.id = p.session_id AND s.account_id = p.account_id
    JOIN accounts a ON a.id = p.account_id
    WHERE p.expires_at > statement_timestamp() AND s.scope = 'game'
        AND s.revoked_at IS NULL AND s.access_expires > statement_timestamp()
        AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp());

CREATE TABLE presence_follows (
    session_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(session_id) = char_length(session_id)),
    watcher_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(watcher_id) = char_length(watcher_id)),
    target_id VARCHAR(64) COLLATE "C" NOT NULL CHECK (octet_length(target_id) = char_length(target_id)),
    PRIMARY KEY (session_id, target_id),
    FOREIGN KEY (session_id) REFERENCES auth_sessions(id) ON DELETE CASCADE,
    FOREIGN KEY (watcher_id) REFERENCES accounts(id) ON DELETE CASCADE,
    FOREIGN KEY (target_id) REFERENCES accounts(id) ON DELETE CASCADE,
    CHECK (watcher_id <> target_id)
);
CREATE INDEX presence_follow_pair ON presence_follows (watcher_id, target_id);
CREATE INDEX presence_follows_target_id_fk_idx ON presence_follows (target_id);

CREATE TABLE presence_statuses (
    session_id VARCHAR(64) COLLATE "C" PRIMARY KEY CHECK (octet_length(session_id) = char_length(session_id)),
    status_text VARCHAR(160) NOT NULL,
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT statement_timestamp(),
    FOREIGN KEY (session_id) REFERENCES account_presence(session_id) ON DELETE CASCADE
);

-- Presence uses a shared wakeup without updating a shared revision row on
-- ordinary heartbeats. Authoritative snapshots still handle time-only expiry.
CREATE FUNCTION astra_notify_presence() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    CASE TG_TABLE_NAME
    WHEN 'account_presence' THEN
        IF TG_OP = 'INSERT' THEN
            IF NEW.expires_at <= statement_timestamp() THEN
                RETURN NULL;
            END IF;
        ELSIF TG_OP = 'DELETE' THEN
            IF OLD.expires_at <= statement_timestamp() THEN
                RETURN NULL;
            END IF;
        ELSIF NEW.account_id = OLD.account_id AND
              (NEW.expires_at > statement_timestamp()) = (OLD.expires_at > statement_timestamp()) AND
              COALESCE(NEW.play_until > statement_timestamp(), FALSE) =
              COALESCE(OLD.play_until > statement_timestamp(), FALSE) THEN
            RETURN NULL;
        END IF;
    WHEN 'presence_statuses' THEN
        IF TG_OP = 'UPDATE' THEN
            IF NEW.status_text = OLD.status_text AND NEW.updated_at = OLD.updated_at AND NEW.session_id = OLD.session_id THEN
                RETURN NULL;
            END IF;
        END IF;
    WHEN 'presence_follows' THEN
        IF TG_OP = 'UPDATE' THEN
            IF NEW IS NOT DISTINCT FROM OLD THEN
                RETURN NULL;
            END IF;
        END IF;
    END CASE;
    PERFORM pg_catalog.pg_notify('astra_live_v1', 'presence');
    RETURN NULL;
END;
$$;

CREATE TRIGGER astra_presence_wake AFTER INSERT OR UPDATE OR DELETE ON account_presence
    FOR EACH ROW EXECUTE FUNCTION astra_notify_presence();
CREATE TRIGGER astra_presence_wake AFTER INSERT OR UPDATE OR DELETE ON presence_statuses
    FOR EACH ROW EXECUTE FUNCTION astra_notify_presence();
CREATE TRIGGER astra_presence_wake AFTER INSERT OR UPDATE OR DELETE ON presence_follows
    FOR EACH ROW EXECUTE FUNCTION astra_notify_presence();
