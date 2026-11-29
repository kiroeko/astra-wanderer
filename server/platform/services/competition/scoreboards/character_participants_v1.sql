-- The Astra assembly binds its character identities to the shared boards.
CREATE FUNCTION astra_bind_character_to_scoreboards() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO scoreboard_participants (id, account_id, display_name)
            VALUES (NEW.id, NEW.account_id, NEW.name);
    ELSIF TG_OP = 'UPDATE' THEN
        UPDATE scoreboard_participants SET display_name = NEW.name WHERE id = NEW.id;
    ELSE
        DELETE FROM scoreboard_participants WHERE id = OLD.id;
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER astra_bind_character_to_scoreboards AFTER INSERT OR UPDATE OF name OR DELETE ON characters
    FOR EACH ROW EXECUTE FUNCTION astra_bind_character_to_scoreboards();
