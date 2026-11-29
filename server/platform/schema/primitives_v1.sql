-- PostgreSQL stores timestamps as UTC instants. Statement time supplies
-- defaults so changes made later within one transaction still get their own time.
-- The database must use UTF8. Protocol identifiers retain bytewise C ordering
-- and accept only ASCII. Generated sequence IDs use native bigint identities.
CREATE COLLATION astra_display_name (
    provider = icu,
    locale = 'und-u-ks-level1',
    deterministic = false
);

CREATE FUNCTION astra_touch_updated_at() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.updated_at IS NOT DISTINCT FROM OLD.updated_at AND NEW IS DISTINCT FROM OLD THEN
        NEW.updated_at := statement_timestamp();
    END IF;
    RETURN NEW;
END;
$$;
