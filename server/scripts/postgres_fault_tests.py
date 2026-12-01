"""Verify backup recovery and fault boundaries in the disposable PostgreSQL fixture."""

from contextlib import contextmanager
import json
from pathlib import Path
import secrets
import subprocess
import time
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

from postgresql_backup import backup, restore


SERVER = Path(__file__).resolve().parents[1]


def psql(database, query, *, name=None):
    options = [] if name is None else [f"--dbname={name}"]
    return database.exec(
        "--quiet", "--no-align", "--tuples-only", "--field-separator", " ", *options, "--command", query,
        capture_output=True, text=True, timeout=8,
    ).stdout.strip()


def seed_backup_probe(database):
    probe = "backup-" + secrets.token_hex(8)
    psql(database, f"""
        BEGIN;
        INSERT INTO accounts (id, username, display_name, password_hash)
        VALUES ('{probe}', '{probe}', '备份探针', decode('0001ff', 'hex'));
        INSERT INTO characters (id, account_id, name, template_key, save_data, save_version)
        VALUES ('{probe}', '{probe}', '角色备份', 'vanguard', '{{"score":9007199254740993}}', 9223372036854775825);
        INSERT INTO wallets (character_id, currency_key, balance) VALUES ('{probe}', 'gold', 140), ('{probe}', 'backup-credit', 8);
        INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ('{probe}', 'backup-item', 9);
        INSERT INTO room_reward_results (id, room_id, room_epoch, tick, mode_key, digest, committed_at)
        VALUES ('{probe}', '{probe}', 18446744073709551615, 45, 'arena', decode(repeat('a3', 32), 'hex'), statement_timestamp());
        INSERT INTO room_reward_receipts (result_id, character_id, gold, item_key, quantity)
        VALUES ('{probe}', '{probe}', 140, 'backup-item', 9);
        WITH event AS (
            INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
            VALUES ('{probe}', 'backup-probe', '{probe}', 2, 'backup-item', 9) RETURNING id
        ) INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
        SELECT id, key, amount FROM event CROSS JOIN (VALUES ('gold', 140), ('backup-credit', 8)) AS entry(key, amount);
        INSERT INTO chat_live_deliveries (scope, channel_key, sequence, sender_id, payload, recipients)
        VALUES ('room', '{probe}', 1, '{probe}', '{{"body":"backup should omit this live frame"}}',
                ARRAY[repeat('A', 26)]);
        INSERT INTO chat_temporary_receipts (sender_id, request_key, payload_hash, sequence)
        VALUES ('{probe}', '{probe}', decode(repeat('a3', 32), 'hex'), 1);
        COMMIT;
    """)
    return probe


def check_backup_restore(database, directory):
    # Keep this acceptance meaningful even without the cluster scenarios.
    probe = seed_backup_probe(database)
    path = directory / "astra.dump"
    restored_database = "astra_restored"
    damaged_database = "astra_damaged"
    backup(database.command, database.name, path)
    restore(database.command, restored_database, path)
    statements = """
        SELECT id, name, save_data, save_version FROM characters ORDER BY id;
        SELECT * FROM wallets ORDER BY character_id, currency_key;
        SELECT * FROM item_stacks ORDER BY character_id, item_key;
        SELECT * FROM room_reward_results ORDER BY id;
        SELECT * FROM room_reward_receipts ORDER BY result_id, character_id;
        SELECT * FROM reward_outbox ORDER BY result_id;
        SELECT * FROM exploration_drops ORDER BY id;
        SELECT * FROM world_states ORDER BY id;
        SELECT * FROM farm_actions ORDER BY id;
        SELECT * FROM storage_objects ORDER BY collection_key, owner_id, object_key;
        SELECT * FROM storage_index_scopes ORDER BY collection_key;
        SELECT * FROM storage_index_definitions ORDER BY collection_key, index_name;
        SELECT * FROM storage_index_values ORDER BY collection_key, index_name, owner_id, object_key;
        SELECT * FROM account_segments ORDER BY id;
        SELECT * FROM config_releases ORDER BY id;
        SELECT * FROM tournaments ORDER BY id;
        SELECT * FROM tournament_entries ORDER BY tournament_id, character_id;
        SELECT * FROM guilds ORDER BY id;
        SELECT * FROM guild_members ORDER BY guild_id, account_id;
        SELECT * FROM platform_purchases ORDER BY provider_key, order_id;
        SELECT * FROM asset_ledger ORDER BY id;
        SELECT * FROM asset_ledger_wallet_deltas ORDER BY ledger_id, currency_key;
        SELECT * FROM account_notes ORDER BY id;
        SELECT * FROM operator_grants ORDER BY id;
        SELECT last_value, is_called FROM asset_ledger_id_seq;
        SELECT version_id, is_applied FROM goose_db_version ORDER BY id;
        SELECT version_id, is_applied FROM game_schema_version ORDER BY id;
        SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname = 'public' ORDER BY tablename;
        SELECT tablename, indexname, indexdef FROM pg_catalog.pg_indexes WHERE schemaname = 'public' ORDER BY tablename, indexname;
        SELECT c.collname, c.collprovider, c.collisdeterministic FROM pg_catalog.pg_collation c
        JOIN pg_catalog.pg_namespace n ON n.oid = c.collnamespace WHERE n.nspname = 'public' ORDER BY c.collname;
        SELECT trigger_name, event_object_table, action_statement FROM information_schema.triggers
        WHERE trigger_schema = 'public' ORDER BY trigger_name, event_object_table;
    """
    if psql(database, "SELECT current_database()", name=restored_database) != restored_database:
        raise RuntimeError("Restore verification did not connect to the new database.")
    original = psql(database, statements)
    if "角色备份" not in original:
        raise RuntimeError("The backup fixture did not round-trip UTF-8 character names.")
    if psql(database, statements, name=restored_database) != original:
        raise RuntimeError("Restored PostgreSQL data or schema differs from the backup source.")
    live_chat_rows = f"""
        SELECT (SELECT count(*) FROM chat_live_deliveries WHERE sender_id = '{probe}'),
               (SELECT count(*) FROM chat_temporary_receipts WHERE sender_id = '{probe}');
    """
    if psql(database, live_chat_rows) != "1 1" or psql(database, live_chat_rows, name=restored_database) != "0 0":
        raise RuntimeError("The backup did not exclude temporary chat payloads and receipts.")
    try:
        restore(database.command, restored_database, path)
    except subprocess.CalledProcessError as error:
        if b"42P04" not in (error.stderr or b""):
            raise
    else:
        raise RuntimeError("Restore did not refuse the existing PostgreSQL database.")
    if psql(database, statements, name=restored_database) != original:
        raise RuntimeError("Repeated restore changed the existing destination database.")
    with path.open("ab") as output:
        output.write(b"damaged after backup\n")
    try:
        restore(database.command, damaged_database, path)
    except ValueError as error:
        if "checksum" not in str(error):
            raise
    else:
        raise RuntimeError("Restore accepted a damaged PostgreSQL archive.")
    if psql(database, f"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = '{damaged_database}')") != "f":
        raise RuntimeError("A checksum failure created a destination database.")
    print("PostgreSQL archive restored character, economy, game and schema state into a distinct database.")


def await_value(read, seconds, message):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = read()
        if value:
            return value
        time.sleep(0.05)
    raise RuntimeError(message)


@contextmanager
def hold_characters(database, ids):
    if len(ids) != 2 or len(set(ids)) != 2 or not all(value.isascii() and value.isalnum() for value in ids):
        raise RuntimeError("The SDK did not return two distinct character IDs.")
    application = "astra-drop-lock-" + secrets.token_hex(8)
    chars = f"'{ids[0]}','{ids[1]}'"
    if psql(database, f"SELECT COUNT(*) FROM characters WHERE id IN ({chars})") != "2":
        raise RuntimeError("Both locked character rows must exist.")
    query = (f"SET application_name = '{application}';\n"
             f"BEGIN;\nSELECT id FROM characters WHERE id IN ({chars}) ORDER BY id FOR UPDATE;\n")
    command = database.command("psql", "--no-psqlrc", "--no-password", "--set=ON_ERROR_STOP=1",
                               "--quiet", f"--dbname={database.name}")
    with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as lock:
        pid = None
        try:
            lock.stdin.write(query.encode("ascii"))
            lock.stdin.flush()

            def holder():
                if lock.poll() is not None:
                    diagnostic = lock.stderr.read().decode(errors="replace")
                    raise RuntimeError(f"The PostgreSQL lock holder exited early.\n{diagnostic}")
                return psql(database, f"""
                    SELECT DISTINCT activity.pid FROM pg_stat_activity AS activity
                    JOIN pg_locks AS held ON held.pid = activity.pid AND held.granted
                    WHERE activity.datname = current_database() AND activity.application_name = '{application}'
                      AND activity.state = 'idle in transaction' AND held.relation = 'public.characters'::regclass
                      AND held.mode = 'RowShareLock'
                """)
            pid = int(await_value(holder, 8, "PostgreSQL did not acquire the two character row locks."))
            yield pid
        finally:
            try:
                lock.stdin.close()  # EOF closes psql and rolls back its still-open transaction.
            except BrokenPipeError:
                pass
            try:
                lock.wait(timeout=6)
            except subprocess.TimeoutExpired:
                if pid is not None:
                    psql(database, f"SELECT pg_terminate_backend({pid}, 2000)")
                lock.kill()
                lock.wait(timeout=6)


def postgres_application(dsn, application):
    parsed = urlsplit(dsn)
    parameters = [(key, value) for key, value in parse_qsl(parsed.query) if key != "application_name"]
    parameters.append(("application_name", application))
    return urlunsplit(parsed._replace(query=urlencode(parameters)))


def check_drop_journal(database, directory, native, env, *, start_host):
    from postgres_scenarios import host_config, provision_explorers
    binary = directory / "drop-host.exe"
    subprocess.run(["go", "build", "-o", binary, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    application = "astra-drop-writer-" + secrets.token_hex(8)
    settings = {"record_directory": "drop-fixture-replays", "effect_journal_directory": "drop-fixture-effects",
                "reward_commit_timeout": "20s"}
    config = host_config(directory, "drop-fixture.json", host=settings,
                         database={"dsn": postgres_application(database.dsn, application)})
    restart = host_config(directory, "drop-restart.json", host=settings,
                          database={"dsn": postgres_application(database.dsn, application + "-restart")})
    subprocess.run([binary, "migrate", "-config", config], env=env, cwd=directory, check=True, timeout=20)

    def blocked_writers(holder):
        return psql(database, f"""
            SELECT activity.pid FROM pg_stat_activity AS activity
            WHERE activity.datname = current_database() AND activity.application_name = '{application}'
              AND activity.state = 'active' AND activity.wait_event_type = 'Lock'
              AND activity.query LIKE 'INSERT INTO exploration_drops%'
              AND {holder} = ANY(pg_blocking_pids(activity.pid))
              AND EXISTS (SELECT 1 FROM pg_locks WHERE pid = activity.pid AND NOT granted)
            ORDER BY activity.pid
        """)

    def cancel_host_sessions():
        # Kill only sessions of the already-stopped game process, while the
        # blocker still owns the row locks. An in-flight INSERT cannot escape.
        psql(database, f"""
            SELECT pg_terminate_backend(pid, 2000) FROM pg_stat_activity
            WHERE datname = current_database() AND application_name = '{application}'
        """)
        await_value(lambda: psql(database, f"""
            SELECT NOT EXISTS (SELECT 1 FROM pg_stat_activity
                               WHERE datname = current_database() AND application_name = '{application}')
        """) == "t", 8, "A crashed host still owns PostgreSQL sessions.")

    with start_host(binary, native, directory, env, "drop-recovery", cluster=False, config=config, expose_process=True) as (origin, host):
        explorers = provision_explorers(origin, database, ["探险者甲", "探险者乙"])
        output_path = directory / "drop-sdk.log"
        with output_path.open("wb") as output, subprocess.Popen(
                ["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "drop-journal", origin],
                stdin=subprocess.PIPE, stdout=output, stderr=subprocess.STDOUT) as sdk:
            def signal(value):
                sdk.stdin.write((value + "\n").encode("ascii"))
                sdk.stdin.flush()

            def marker(key):
                log = output_path.read_text(encoding="utf-8", errors="replace")
                if sdk.poll() is not None:
                    raise RuntimeError(f"SDK exited before the crash boundary.\n{log}")
                return next((line.split()[1:] for line in log.splitlines() if line.startswith(key + " ")), None)

            try:
                signal(json.dumps(explorers))
                ids = await_value(lambda: marker("DROP_JOURNAL_SEATS"), 20, "The SDK did not establish two UDP seats.")
                with hold_characters(database, ids) as holder:
                    signal("fight")
                    blocked = await_value(lambda: blocked_writers(holder), 15,
                                          "No PostgreSQL drop INSERT waited on the locked characters.")
                    started = time.monotonic()
                    signal("sql-blocked")
                    room, = await_value(lambda: marker("DROP_JOURNAL_CRASH"), 12,
                                        "The SDK did not witness defeat and subsequent movement during the PostgreSQL delay.")
                    if not room.isascii() or not room.isalnum():
                        raise RuntimeError(f"Unexpected generated room ID: {room}")
                    if psql(database, f"SELECT COUNT(*) FROM exploration_drops WHERE room_id = '{room}'") != "0":
                        raise RuntimeError("Drops were already committed before the host crash.")
                    if not blocked_writers(holder):
                        raise RuntimeError("The PostgreSQL drop INSERT was no longer blocked at the crash boundary.")
                    host.kill()
                    host.wait(timeout=6)
                    cancel_host_sessions()
                    print(f"PostgreSQL drop writer {blocked} was blocked for {time.monotonic() - started:.2f}s "
                          f"through process loss; room {room} had zero committed drops.")
                if psql(database, f"SELECT COUNT(*) FROM exploration_drops WHERE room_id = '{room}'") != "0":
                    raise RuntimeError("An orphaned PostgreSQL session materialized drops before recovery.")
                with start_host(binary, native, directory, env, "drop-recovery", cluster=False, config=restart) as restarted:
                    signal(restarted)
                    if sdk.wait(timeout=30) != 0:
                        raise RuntimeError("The SDK could not claim both rewards after process loss.")
                    counts = psql(database, f"""
                        SELECT COUNT(*), COUNT(DISTINCT character_id), COUNT(claimed_at)
                        FROM exploration_drops WHERE room_id = '{room}'
                    """)
                    if counts.split() != ["2", "2", "2"]:
                        raise RuntimeError(f"Unexpected recovered rows/beneficiaries/claimed counts: {counts}")
            finally:
                if sdk.poll() is None:
                    sdk.kill()
                    sdk.wait(timeout=6)
                print(output_path.read_text(encoding="utf-8", errors="replace"), flush=True)
