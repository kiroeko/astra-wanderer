INSERT INTO analytics_event_kinds (kind) VALUES ('room.created'), ('room.removed'), ('seat.joined'), ('seat.resumed'), ('seat.left');

-- A directory transition and its record share one commit. Deleting a host
-- lease can remove many rooms through the existing foreign key cascade.
CREATE FUNCTION astra_capture_room_analytics() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    lifecycle_kind text;
    room_row record;
BEGIN
    IF TG_OP = 'INSERT' THEN
        lifecycle_kind := 'room.created';
        room_row := NEW;
    ELSE
        lifecycle_kind := 'room.removed';
        room_row := OLD;
    END IF;
    INSERT INTO public.analytics_events (kind, event_key, mode_key, room_id, properties)
    VALUES (lifecycle_kind, room_row.id, room_row.mode_key, room_row.id, jsonb_build_object(
        'host', room_row.host_id, 'source', 'directory', 'top_level', room_row.parent_room_id IS NULL))
    ON CONFLICT (kind, event_key) WHERE source = 'server' DO NOTHING;
    RETURN NULL;
END;
$$;
CREATE TRIGGER astra_room_analytics AFTER INSERT OR DELETE ON hosted_rooms
    FOR EACH ROW EXECUTE FUNCTION astra_capture_room_analytics();
