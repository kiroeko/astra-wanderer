CREATE TABLE live_topics (
    topic VARCHAR(200) COLLATE "C" PRIMARY KEY CHECK (octet_length(topic) BETWEEN 1 AND 200 AND topic !~ '[^!-~]'),
    revision NUMERIC(20, 0) NOT NULL DEFAULT 1 CHECK (revision BETWEEN 0 AND 18446744073709551615)
);

CREATE FUNCTION astra_notify_live_topic() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.revision = OLD.revision AND NEW.topic = OLD.topic THEN
            RETURN NULL;
        END IF;
    END IF;
    PERFORM pg_catalog.pg_notify('astra_live_v1', NEW.topic);
    RETURN NULL;
END;
$$;

-- PostgreSQL delivers the signal only after the publishing transaction commits.
CREATE TRIGGER astra_live_topic_wake AFTER INSERT OR UPDATE ON live_topics
    FOR EACH ROW EXECUTE FUNCTION astra_notify_live_topic();
