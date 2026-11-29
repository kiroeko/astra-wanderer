"""Temporary mixed-soak authority and independent PostgreSQL settlement checks."""

import json
from pathlib import Path
import re
import subprocess


SERVER = Path(__file__).resolve().parents[1]
MAP_NAME = "Mixed soak forest"
DEFAULT_HOTSPOT_RECORDS = 192
DEFAULT_HOTSPOT_INTERVAL = 3
CHARACTER_ID = re.compile(r"[a-zA-Z0-9_-]{1,64}")
DROP_ID = re.compile(r"[a-f0-9]{64}")


def point(x, z=0):
    return {"x": x, "z": z}


def write_fixture(path: Path) -> list[dict]:
    """Write the authored v1 seam catalog and return its character templates."""
    catalog = {"format_version": 1, "maps": [
        {
            "key": "expedition", "name": MAP_NAME, "capacity": 2,
            "record_grid": {"cell_size": 8000, "radius": 1, "idle_grace_ticks": 60},
            "bounds": {"min": point(-10000, -8000), "max": point(24000, 8000)},
            "camp": point(7400), "guards": [point(8600, 40)], "detection_range": 1100,
            "portals": [
                {"key": "west-marker", "name": "West marker", "position": point(-3000),
                 "arrival": point(0), "radius": 250, "destination": "forest-chamber"},
                {"key": "east-marker", "name": "East marker", "position": point(17000),
                 "arrival": point(0), "radius": 250, "destination": "forest-chamber"},
            ],
            "drop": {"item": "seam-mark", "quantity": 1, "experience": 100},
        },
        {
            "key": "forest-chamber", "name": "Marker chamber", "parent": "expedition", "capacity": 2,
            "bounds": {"min": point(-2200, -2200), "max": point(2200, 2200)},
            "camp": point(0), "guards": [point(1500)], "detection_range": 600,
            "portals": [{"key": "return", "name": "Return", "position": point(-800),
                         "arrival": point(7400), "radius": 250, "destination": "expedition"}],
        },
    ]}
    path.write_text(json.dumps(catalog, indent=2) + "\n", encoding="utf-8")
    return [{
        "key": key, "name": name,
        "initial": {
            "level": 1, "positions": {"expedition": spawn},
            "attributes": {"max_health": 5000, "move_units_per_tick": 22,
                           "attack_damage": 6, "attack_range": 1800},
        },
    } for key, name, spawn in [
        ("seam-alpha", "First explorer", point(7400)),
        ("seam-bravo", "Second explorer", point(7350, 80)),
    ]]


def build_fixture_host(output: Path, work: Path, hotspot_records: int = DEFAULT_HOTSPOT_RECORDS,
                       interval_ticks: int = DEFAULT_HOTSPOT_INTERVAL, *, env=None) -> None:
    """Build the normal Go entrypoint with only a temporary regional record source."""
    if not 2 <= hotspot_records <= 4094 or not 1 <= interval_ticks <= 600:
        raise ValueError("use 2–4,094 hotspot records and an interval of 1–600 ticks")
    original = SERVER / "game/native/expedition.go"
    source = original.read_text(encoding="utf-8")
    for anchor, call in [
        ("frame.RegionChanges, err = e.layout.PortalRecords()", "e.mixedSoakHotspot(&frame, 0)"),
        ("tagPlayerWindups(&frame, input.Commands)", "e.mixedSoakHotspot(&frame, input.Tick)"),
    ]:
        if source.count(anchor) != 1:
            raise RuntimeError(f"the hotspot fixture needs an updated seam in expedition.go: {anchor}")
        source = source.replace(anchor, f"{anchor}\n\t{call}")
    replacement = work / "expedition.go"
    replacement.write_text(source, encoding="utf-8")
    source = (SERVER / "scripts/testdata/mixed_soak_hotspot.go.txt").read_text(encoding="utf-8")
    virtual_name = original.with_name("mixed_soak_hotspot.go")
    if virtual_name.exists():
        raise RuntimeError("the fixture overlay would replace a production Go source file")
    added = work / virtual_name.name
    added.write_text(source + f"\nconst mixedSoakMapName = {json.dumps(MAP_NAME)}\n"
                     f"const mixedSoakRecords = {hotspot_records}\n"
                     f"const mixedSoakInterval = {interval_ticks}\n", encoding="utf-8")
    overlay = work / "mixed-soak-overlay.json"
    overlay.write_text(json.dumps({"Replace": {
        str(original): str(replacement.resolve()), str(virtual_name): str(added.resolve()),
    }}), encoding="utf-8")
    subprocess.run(["go", "build", "-overlay", str(overlay.resolve()), "-o", str(output.resolve()), "./cmd/astra"],
                   cwd=SERVER, env=env, check=True, timeout=150)


def verify_rewards(psql_command: list[str], rounds: list[dict]) -> dict:
    """Verify the observed drop IDs, their ledger receipts, inventory and XP in one read-only transaction."""
    if not rounds:
        raise ValueError("reward verification requires at least one completed round")
    expected = []
    rooms, drop_ids, participants = set(), set(), set()
    for record in rounds:
        room, characters, drops = record["room"], record["character_ids"], record["drop_ids"]
        if (not isinstance(room, str) or not CHARACTER_ID.fullmatch(room) or room in rooms or
                not isinstance(characters, list) or not isinstance(drops, list) or len(characters) != 2 or len(drops) != 2):
            raise ValueError("a round must identify one distinct room and two complete reward pairs")
        rooms.add(room)
        for character, drop in zip(characters, drops, strict=True):
            if (not isinstance(character, str) or not CHARACTER_ID.fullmatch(character) or
                    not isinstance(drop, str) or not DROP_ID.fullmatch(drop) or drop in drop_ids):
                raise ValueError("invalid character or duplicate/invalid drop ID in completed-round evidence")
            drop_ids.add(drop)
            participants.add(character)
            expected.append({"room_id": room, "character_id": character, "drop_id": drop})
        if characters[0] == characters[1]:
            raise ValueError("a round requires two distinct reward recipients")

    # Identifiers are restricted to alphanumerics, underscore and hyphen above.
    # The report contributes only data to this fixed read-only query.
    statement = f"""
BEGIN READ ONLY;
SET LOCAL statement_timeout = '20s';
WITH expected AS (
    SELECT * FROM jsonb_to_recordset('{json.dumps(expected, separators=(',', ':'))}'::jsonb)
        AS e(room_id text, character_id text, drop_id text)
), participants AS (
    SELECT character_id, count(*) AS rounds FROM expected GROUP BY character_id
), actual_drops AS (
    SELECT d.* FROM exploration_drops d JOIN (SELECT DISTINCT room_id FROM expected) r ON d.room_id = r.room_id
), actual_ledger AS (
    SELECT l.* FROM asset_ledger l JOIN participants p ON l.character_id = p.character_id WHERE l.source = 'loot'
)
SELECT json_build_object(
    'rooms', (SELECT count(DISTINCT room_id) FROM expected),
    'drops', (SELECT count(*) FROM actual_drops),
    'loot_ledger_rows', (SELECT count(*) FROM actual_ledger),
    'characters', (SELECT count(*) FROM participants),
    'incorrect_drops', ARRAY(
        SELECT e.drop_id FROM expected e LEFT JOIN actual_drops d ON d.id = e.drop_id
        WHERE d.id IS NULL OR d.room_id <> e.room_id OR d.character_id <> e.character_id
           OR d.map_key <> 'expedition' OR d.position_x < 8000 OR d.claimed_at IS NULL
           OR d.item_key <> 'seam-mark' OR d.quantity <> 1 OR d.experience <> 100
        ORDER BY e.drop_id
    ),
    'incorrect_ledger', ARRAY(
        SELECT e.drop_id FROM expected e LEFT JOIN actual_ledger l
          ON l.character_id = e.character_id AND l.receipt_id = e.drop_id
        WHERE l.id IS NULL OR l.item_key <> 'seam-mark' OR l.item_delta <> 1
        ORDER BY e.drop_id
    ),
    'incorrect_inventory_or_xp', ARRAY(
        SELECT p.character_id FROM participants p LEFT JOIN characters c ON c.id = p.character_id
          LEFT JOIN item_stacks i ON i.character_id = p.character_id AND i.item_key = 'seam-mark'
        WHERE i.quantity IS DISTINCT FROM p.rounds
           OR c.save_data#>>'{{data,experience}}' IS DISTINCT FROM (p.rounds * 100)::text
        ORDER BY p.character_id
    )
);
COMMIT;
"""
    result = subprocess.run([*psql_command, "-X", "-qAt", "-w", "-v", "ON_ERROR_STOP=1"],
                            input=statement, capture_output=True, encoding="utf-8", timeout=30)
    if result.returncode != 0:
        raise RuntimeError(f"PostgreSQL reward verification failed: {result.stderr.strip()}")
    report = json.loads(result.stdout)
    report["passed"] = (report["drops"] == report["loot_ledger_rows"] == len(expected) and
                        report["rooms"] == len(rooms) and report["characters"] == len(participants) and
                        not any(report[field] for field in ("incorrect_drops", "incorrect_ledger",
                                                            "incorrect_inventory_or_xp")))
    return report
