"""Full Windows GNS, C# SDK and Godot integration scenarios."""

import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import ctypes
from datetime import datetime, timedelta
import hashlib
import json
import os
from pathlib import Path
import secrets
import ssl
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import unquote, urlsplit
from urllib.request import Request, urlopen

from postgres_live_recovery import check_cross_host_live_recovery


SERVER = Path(__file__).resolve().parents[1]


def host_config(directory: Path, name: str, **settings) -> Path:
    config = json.loads((directory / "isolated.json").read_text(encoding="utf-8"))
    if "host" in settings:
        settings["host"] = dict(config["host"], **settings["host"])
    if "gameplay" in settings:
        gameplay = dict(config.get("gameplay", {}), **settings["gameplay"])
        if "enabled_modes" in gameplay and "special_room_modes" in gameplay:
            gameplay["special_room_modes"] = [mode for mode in gameplay["special_room_modes"] if mode in gameplay["enabled_modes"]]
        settings["gameplay"] = gameplay
    config.update(settings)
    target = directory / name
    target.write_text(json.dumps(config), encoding="utf-8")
    return target


def provision_admin(binary: Path, directory: Path, env: dict[str, str], username: str, password: str, display_name: str):
    config = host_config(directory, f"{username}-provision.json", administrators=[{
        "username": username, "display_name": display_name, "password": password,
    }])
    subprocess.run([binary, "provision-admin", "-config", config], env=env, check=True, timeout=20,
                   creationflags=subprocess.CREATE_NO_WINDOW)


@contextmanager
def game_host(binary: Path, native: Path | None, directory: Path, env: dict[str, str], node: str,
              authority: Path | None = None, tls_paths: tuple[Path, Path] | None = None, cluster: bool = True,
              expose_process: bool = False, config: Path | None = None, *,
              http_bind: str = "127.0.0.1:0", udp_bind: str = "127.0.0.1:0", ready_origin: str | None = None):
    origin = None
    log = directory / f"{node}.log"
    udp_flags = ["-udp", udp_bind, "-dll", native] if native is not None else []
    credentials = ["-udp-ca", authority] if authority is not None else []
    trust = None
    if tls_paths is not None:
        certificate, key = tls_paths
        credentials += ["-tls-cert", certificate, "-tls-key", key]
        trust = ssl.create_default_context(cafile=str(certificate))
    with log.open("wb") as output:
        process = subprocess.Popen([
            binary, "serve", "-config", config or directory / "isolated.json", "-node", node, f"-cluster={str(cluster).lower()}",
            "-http", http_bind, *udp_flags, *credentials,
        ], cwd=directory if native is None else None,
            env=env, stdout=output, stderr=output, creationflags=subprocess.CREATE_NO_WINDOW)
        try:
            deadline = time.monotonic() + 10
            while process.poll() is None and time.monotonic() < deadline:
                if origin is None:
                    # Ask the OS to reserve the port for the host itself. Only
                    # parse complete log lines, since the process is writing it.
                    for line in log.read_bytes().splitlines(keepends=True):
                        if line.startswith(b"{") and line.endswith(b"\n"):
                            entry = json.loads(line)
                            if entry.get("msg") == "Astra ready":
                                origin = entry["http"]
                                break
                    if origin is None:
                        time.sleep(0.05)
                        continue
                try:
                    with urlopen(f"{ready_origin or origin}/readyz", timeout=0.5, context=trust) as response:
                        if response.status == 200:
                            break
                except (URLError, TimeoutError):
                    time.sleep(0.15)
            else:
                raise RuntimeError(f"game host {node} did not become ready")
            yield (origin, process) if expose_process else origin
        except (OSError, RuntimeError, subprocess.SubprocessError):
            print(log.read_text(encoding="utf-8", errors="replace"), file=sys.stderr)
            raise
        finally:
            if process.poll() is None:
                process.terminate()
                process.wait(timeout=6)


def check_cluster(directory: Path, native: Path, env: dict[str, str], godot: Path | None, certified: bool,
                  openssl: Path | None, postgres, *, redis=None) -> None:
    if os.name != "nt":
        raise RuntimeError("the bundled UDP bridge currently targets Windows x64")
    exe = directory / "astra.exe"
    subprocess.run(["go", "build", "-o", exe, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    database_now = postgres.now
    hidden = subprocess.CREATE_NO_WINDOW
    # Exercise discovery and explicit PostgreSQL fields on one node, JSON DSN on the others.
    (directory / "configs").mkdir()
    dsn = urlsplit(env["ASTRA_TEST_POSTGRES_DSN"])
    explicit_database = {"host": dsn.hostname, "port": dsn.port, "user": unquote(dsn.username),
                         "password": unquote(dsn.password), "name": unquote(dsn.path[1:]), "ssl_mode": "disable"}
    properties = {"arena": {"role": ["healer", "fighter", "scout"], "locale": []}}
    wait_stages = {"arena": [{"after_seconds": 0, "preferred_players": 2},
                             {"after_seconds": 8, "preferred_players": 0}]}
    config = host_config(directory, "configs/config.local.json", database=explicit_database,
                         matchmaking_string_properties=properties, matchmaking_wait_stages=wait_stages)
    operator_username = "cluster-check"
    operator_password = secrets.token_hex(24)
    provision_admin(exe, directory, env, operator_username, operator_password, "Cluster check")
    worker_config = host_config(directory, "worker.json", network={"max_rooms": 72}, matchmaking_string_properties=properties,
                                matchmaking_wait_stages=wait_stages,
                                modes={"farm": {"ticks_per_second": 30, "record_interval_ticks": 6,
                                                "record_projection_interval_ticks": 15}})
    cluster_key = json.loads(config.read_text(encoding="utf-8"))["host"]["cluster_key"]
    with game_host(exe, native, directory, env, "check-lobby", config=config, expose_process=True) as (lobby, lobby_process):
        with game_host(exe, native, directory, env, "check-arena", config=worker_config, expose_process=True) as (worker, worker_process):
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "backend", lobby, worker], check=True, timeout=30)
            # Wait for closed connections to clear from the next lease sample.
            # The expedition scenario checks the local tie-break on idle hosts.
            operator = request(lobby, "/v1/admin/sessions", {"identifier": operator_username,
                                                              "password": operator_password})["access_token"]
            deadline = time.monotonic() + 8
            while time.monotonic() < deadline:
                hosts = request(lobby, "/v1/admin/host/placement", token=operator)["hosts"]
                if len(hosts) == 2 and all(not host["rooms"] and not host["connections"] for host in hosts):
                    break
                time.sleep(0.15)
            else:
                raise RuntimeError("both hosts must return to an idle placement sample before the expedition")
            explorers = provision_explorers(lobby, postgres, ["探险者甲", "探险者乙", "探险者丙"])
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "exploration", lobby, worker],
                           input=json.dumps(explorers).encode("utf-8"), check=True, timeout=45)
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "live", lobby, worker], check=True, timeout=28)
            check_storage(lobby, worker)
            if godot is not None and not certified:
                check_godot(godot, lobby, native, env, operator_username, operator_password, postgres, directory)
            check_host_config(lobby, worker, operator, wait_stages["arena"], (
                str(config), str(worker_config), str(native), cluster_key, explicit_database["password"], explicit_database["name"],
            ))
            check_host_resources(lobby, operator, lobby_process.pid, worker_process.pid)
            check_operator_routing(lobby, worker, operator, postgres)
    # These independent clients share loopback. Give the account-heavy
    # scenarios their own host pairs so normal login limits still apply.
    with game_host(exe, native, directory, env, "operator-entry", config=config) as lobby:
        with game_host(exe, native, directory, env, "operator-worker", config=worker_config) as worker:
            operator = request(lobby, "/v1/admin/sessions", {"identifier": operator_username,
                                                              "password": operator_password})["access_token"]
            check_operator_social_and_rankings(lobby, worker, operator, postgres)
    with game_host(exe, native, directory, env, "membership-entry") as lobby:
        with game_host(exe, native, directory, env, "membership-worker") as worker:
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "room-membership", lobby, worker], check=True, timeout=26)
    profile_config = host_config(directory, "profile-fixture.json", gameplay={"profiles": {
        "default_avatar": "default-avatar", "default_background": "default-background", "rename_item": "rename-card",
        "distribute_rename_item": True, "cosmetics": {"avatar": ["default-avatar"], "background": ["default-background"]},
    }})
    with game_host(exe, native, directory, env, "profile-entry", config=profile_config) as lobby:
        with game_host(exe, native, directory, env, "profile-worker", config=profile_config) as worker:
            check_account_profile(lobby, worker, operator_username, operator_password, postgres, env)
    with game_host(exe, native, directory, env, "data-entry") as lobby:
        with game_host(exe, native, directory, env, "data-worker") as worker:
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "account-data", lobby, worker], check=True, timeout=45)
            from postgres_operator_accounts import check_operator_account_data
            token = request(lobby, "/v1/admin/sessions", {"identifier": operator_username,
                                                           "password": operator_password})["access_token"]
            check_operator_account_data(lobby, worker, token, request=request, expect_http=expect_http,
                                        create_player=create_player)
    with game_host(exe, native, directory, env, "import-entry") as lobby:
        with game_host(exe, native, directory, env, "import-worker") as worker:
            from postgres_operator_accounts import check_operator_account_import
            token = request(lobby, "/v1/admin/sessions", {"identifier": operator_username,
                                                           "password": operator_password})["access_token"]
            check_operator_account_import(lobby, worker, token, request=request, expect_http=expect_http,
                                          create_player=create_player)
    with game_host(exe, native, directory, env, "audit-entry") as lobby:
        with game_host(exe, native, directory, env, "audit-worker") as worker:
            from postgres_operator_audits import check_operator_audits
            token = request(lobby, "/v1/admin/sessions", {"identifier": operator_username,
                                                           "password": operator_password})["access_token"]
            check_operator_audits(lobby, worker, token, postgres, request=request, expect_http=expect_http,
                                  create_player=create_player)
    check_gameplay_rules(exe, native, directory, env)
    check_queue_recovery(exe, native, directory, env)
    check_match_confirmation(exe, native, directory, env)
    check_sdk_fixtures(exe, native, directory, env, operator_username, operator_password)
    from postgres_announcement_checks import check_announcements
    check_announcements(exe, native, directory, env, operator_username, operator_password,
                        start_host=game_host, request=request, expect_http=expect_http, create_player=create_player)
    check_cross_host_live_recovery(exe, native, directory, env, start_host=game_host, request=request, create_player=create_player)
    if redis is not None:
        from redis_live_recovery import check_redis_live_recovery
        check_redis_live_recovery(redis, postgres, exe, native, directory, env, operator_username, operator_password,
                                  start_host=game_host, request=request, create_player=create_player)
    check_lease_failover(directory, native, env, postgres, binary=exe)
    check_world_recovery(exe, native, directory, env)
    recordings = sorted((directory / "journals").glob("*.jsonl"), key=lambda path: path.stat().st_size, reverse=True)
    for recording in recordings:
        with recording.open(encoding="utf-8") as source:
            header = json.loads(source.readline())
        if header.get("Ruleset") == "farm/v1" and header["Config"]["TicksPerSecond"] == 30:
            break
    else:
        raise RuntimeError("no 30 Hz farm recording generated by the configured room hosts")
    replay = [exe, "replay", "-file", recording, "-allow-prefix"]
    report = json.loads(subprocess.check_output(replay, env=env, timeout=20))
    last = report["LastTick"]
    frames = subprocess.check_output([*replay, "-ticks", f"{last},0"], env=env, timeout=20)
    if last == 0 or [json.loads(line)["Tick"] for line in frames.splitlines()] != [last, 0]:
        raise RuntimeError("unable to seek the configured farm recording")
    print(f"Replayed a configured 30 Hz farm from its room journal and inspected ticks {last} and 0.")
    print("Dual-process HTTP routing and UDP room verified.")
    if certified:
        authority_a = directory / "authority-a.pem"
        authority_b = directory / "authority-b.pem"
        for path in [authority_a, authority_b]:
            subprocess.run([exe, "udp-keygen", "-out", path], env=env, check=True, timeout=10, creationflags=hidden)
        with game_host(exe, native, directory, env, "secure-entry", authority_a) as lobby:
            with game_host(exe, native, directory, env, "secure-room", authority_b) as worker:
                subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "certified", lobby, worker], check=True, timeout=40)
                if godot is not None:
                    check_godot(godot, lobby, native, env, operator_username, operator_password, postgres, directory)
        if openssl is not None:
            check_https_credentials(exe, native, directory, env, authority_b, openssl)
    if godot is not None:
        from godot_reconnect import check_godot_reconnect
        check_godot_reconnect(godot, native, directory, env, SERVER)
    check_host_diagnostics(exe, native, directory, env, postgres, operator_username, operator_password)


def check_host_diagnostics(binary, native, directory, env, postgres, username, password):
    from postgres_action_catalog import check_action_catalog
    from postgres_cpu_profiles import check_host_cpu_profiles
    # Use fresh processes so this fixture's extra account sessions do not
    # change the earlier operator scenarios' per-process authentication limit.
    entry_node, worker_node = "diagnostics-entry", "diagnostics-worker"
    enabled = host_config(directory, "diagnostics-worker.json", host={"cpu_profiling": True})
    with game_host(binary, native, directory, env, entry_node, expose_process=True) as (entry, entry_process):
        with game_host(binary, native, directory, env, worker_node, config=enabled, expose_process=True) as (worker, worker_process):
            token = request(entry, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
            check_host_cpu_profiles(entry, worker, token, entry_process.pid, worker_process.pid, directory, postgres,
                                    request=request, expect_http=expect_http, entry_node=entry_node, worker_node=worker_node)
            check_action_catalog(entry, worker, token, request=request, expect_http=expect_http, create_player=create_player)
            for node in (entry_node, worker_node):
                request(entry, f"/v1/admin/host/placement/{node}", {"paused": True}, token, "PUT")


def request(origin, path, data=None, token=None, method=None, request_key=None, tls=None):
    headers = {"Content-Type": "application/json"}
    if token is not None:
        headers["Authorization"] = f"Bearer {token}"
    if request_key is not None:
        headers["Idempotency-Key"] = request_key
    encoded = json.dumps(data).encode() if data is not None else None
    with urlopen(Request(origin + path, data=encoded, headers=headers, method=method), timeout=6, context=tls) as response:
        return json.load(response) if response.status != 204 else None


def expect_http(code, call):
    try:
        call()
    except HTTPError as error:
        if error.code == code:
            return
        raise
    raise RuntimeError(f"Expected HTTP {code}")


def check_account_profile(lobby, worker, operator_username, operator_password, postgres, env):
    login = {"username": secrets.token_hex(12), "password": secrets.token_hex(24)}
    account = request(lobby, "/v1/accounts", dict(login, display_name="Profile original"))
    complete_fixture_tutorial(postgres, account["id"])
    operator = request(worker, "/v1/admin/sessions", {"identifier": operator_username,
                       "password": operator_password})["access_token"]
    character, = request(worker, f"/v1/admin/accounts/{account['id']}/characters", token=operator)
    request(worker, f"/v1/admin/characters/{character['id']}/grants",
            {"item": {"key": "rename-card", "quantity": 2}, "reason": "Profile fixture"},
            operator, request_key="profile-rename-fixture")
    subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "account-profile", lobby, worker],
                   input=json.dumps(login).encode("utf-8"), check=True, timeout=30)


def check_storage(entry, host):
    owner, character = create_player(entry, "storage-owner")
    other, _ = create_player(host, "storage-reader")
    target = "/v1/storage/preferences/controls"
    created = request(entry, target, {"value": {"direction": "wasd"}}, owner, "PUT")
    expect_http(403, lambda: request(host, f"{target}?owner_id={character['account_id']}", token=other))
    attempt = {"revision": created["revision"], "value": {"direction": "arrows"}}

    def update(origin):
        try:
            return request(origin, target, attempt, owner, "PUT")
        except HTTPError as error:
            if error.code != 409:
                raise
            return None

    with ThreadPoolExecutor(max_workers=2) as writes:
        winners = [item for item in writes.map(update, (entry, host)) if item is not None]
    if len(winners) != 1 or winners[0]["revision"] == created["revision"]:
        raise RuntimeError("both hosts updated the same storage revision")
    request(host, f"{target}?revision={winners[0]['revision']}", token=owner, method="DELETE")
    recreated = request(entry, target, {"value": {"direction": "vim"}}, owner, "PUT")
    expect_http(409, lambda: request(host, target, attempt, owner, "PUT"))
    if request(host, target, token=owner) != recreated:
        raise RuntimeError("a stale revision changed a recreated object")
    profile = "/v1/storage/profile/about"
    saved = request(entry, profile, {"value": {"title": "Pathfinder"}}, owner, "PUT")
    if request(host, f"{profile}?owner_id={character['account_id']}", token=other) != saved:
        raise RuntimeError("registered public collection was not readable")
    expect_http(403, lambda: request(host, f"{profile}?owner_id={character['account_id']}", attempt, other, "PUT"))
    expect_http(403, lambda: request(host, "/v1/storage/progress/arena", {"value": {}}, owner, "PUT"))
    request(entry, "/v1/storage/preferences/sound", {"value": {"volume": 50}}, owner, "PUT")
    page = request(host, "/v1/storage/preferences?limit=1", token=owner)
    more = request(host, f"/v1/storage/preferences?limit=1&after={page['next_key']}", token=owner)
    if page["objects"] != [recreated] or [item["key"] for item in more["objects"]] != ["sound"]:
        raise RuntimeError("storage pagination lost an object")
    print("Storage permissions, cross-host revision conflicts and keyset pagination verified.")


def check_gameplay_rules(exe: Path, native: Path, directory: Path, env: dict[str, str]) -> None:
    config = host_config(directory, "gameplay.json", modes={}, gameplay={
        "enabled_modes": ["arena"],
        "starting_character": "pilot", "character_templates": [{"key": "pilot", "name": "Pilot", "initial": {
            "level": 3, "quests": ["dock"], "attributes": {
                "max_health": 427, "attack_damage": 500, "attack_range": 100000, "fishing_luck": 2.5,
            },
        }}],
        "growth": {"per_level": {"max_health": 7}},
        "arena_victory": {"gold": 41, "item": {"key": "pilot-medal", "quantity": 3}},
    })
    with game_host(exe, native, directory, env, "check-rules", cluster=False, config=config) as origin:
        subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "gameplay-config", origin], check=True, timeout=20)


def check_expedition_soak(directory: Path, native: Path, env: dict[str, str], seconds: int) -> None:
    exe = directory / "expedition-soak.exe"
    subprocess.run(["go", "build", "-o", exe, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    # A 50 HP guard must survive long enough for all eight players to contribute.
    config = host_config(directory, "soak.json", gameplay={"character_templates": [{"key": "vanguard", "name": "Soak vanguard", "initial": {
            "level": 1, "attributes": {"max_health": 8000, "move_units_per_tick": 80,
                                       "attack_damage": 1, "attack_range": 1000}}}]})
    username = "soak-operator"
    password = secrets.token_hex(24)
    provision_admin(exe, directory, env, username, password, "Soak observer")
    with game_host(exe, native, directory, env, "soak-entry", config=config) as entrance:
        with game_host(exe, native, directory, env, "soak-world", config=config) as peer:
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "expedition-soak", entrance, peer, str(seconds)],
                           check=True, timeout=seconds + 120)
            token = request(entrance, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
            for node in ("soak-entry", "soak-world"):
                req = Request(f"{entrance}/metrics?node={node}", headers={"Authorization": f"Bearer {token}"})
                histogram = {}
                with urlopen(req, timeout=5) as response:
                    for line in response.read().decode().splitlines():
                        if line.startswith("astra_room_tick_duration_seconds_"):
                            key, value = line.split()
                            histogram[key.removeprefix("astra_room_tick_duration_seconds_")] = float(value)
                count = int(histogram["count"])
                if count:
                    buckets = sorted((float(key.split('"')[1]) * 1000, total) for key, total in histogram.items()
                                     if key.startswith("bucket{"))
                    p95 = next(upper for upper, total in buckets if total >= count * 0.95)
                    p99 = next(upper for upper, total in buckets if total >= count * 0.99)
                    print(f"{node} server tick duration (all rooms, includes portal room): {count} samples, "
                          f"mean={1000*histogram['sum']/count:.3f} ms, p95<={p95:g} ms, p99<={p99:g} ms (bucket upper bounds).")
                dashboard = request(entrance, f"/v1/admin/dashboard?node={node}", token=token)
                for room in dashboard["rooms"]:
                    stats = room["metrics"]
                    print(f"{node} {room['mode']}: ticks={stats['tick']}, peak={stats['peak_step_ms']:.2f} ms, "
                          f"over-budget={stats['slow_steps']}, dropped inputs={stats['dropped_inputs']}, "
                          f"view samples={stats['view_samples']}, view fallbacks={stats['view_fallbacks']}.")


def check_https_credentials(exe: Path, native: Path, directory: Path, env: dict[str, str], authority: Path, openssl: Path) -> None:
    certificate, key = directory / "tls-cert.pem", directory / "tls-key.pem"
    subprocess.run([
        openssl, "req", "-x509", "-newkey", "rsa:2048", "-sha256", "-nodes", "-days", "1",
        "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1",
        "-out", certificate, "-keyout", key,
    ], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True, timeout=15)
    trust = ssl.create_default_context(cafile=str(certificate))
    with game_host(exe, native, directory, env, "secure-https", authority, tls_paths=(certificate, key)) as origin:
        try:
            request(origin, "/healthz")
            raise RuntimeError("an unknown HTTPS root was accepted")
        except URLError as error:
            if not isinstance(error.reason, ssl.SSLCertVerificationError):
                raise
        username, password = "tls-credentials", secrets.token_hex(24)
        request(origin, "/v1/accounts", {"username": username, "display_name": "TLS fixture", "password": password}, tls=trust)
        token = request(origin, "/v1/sessions", {"username": username, "password": password}, tls=trust)["access_token"]
        dll = ctypes.CDLL(str(native))
        dll.astra_net_certificate_request.argtypes = [ctypes.c_void_p, ctypes.c_uint32, ctypes.POINTER(ctypes.c_uint32)]
        dll.astra_net_set_certificate.argtypes = [ctypes.c_char_p, ctypes.c_void_p, ctypes.c_uint32]
        buffer, size = ctypes.create_string_buffer(4096), ctypes.c_uint32()
        try:
            if dll.astra_net_certificate_request(buffer, len(buffer), ctypes.byref(size)) != 1:
                raise RuntimeError("GNS failed to generate a certificate request")
            body = {"request": base64.b64encode(buffer.raw[:size.value]).decode("ascii")}
            path = "/v1/network/udp-certificate"
            try:
                request(origin, path, body, tls=trust)
                raise RuntimeError("the certificate endpoint accepted an anonymous request")
            except HTTPError as error:
                if error.code != 401:
                    raise
            bundle = request(origin, path, body, token, tls=trust)
            leaf = ctypes.create_string_buffer(base64.b64decode(bundle["certificate"], validate=True))
            if dll.astra_net_set_certificate(bundle["authority"].encode("ascii"), leaf, len(leaf) - 1) != 1:
                raise RuntimeError("GNS rejected the leaf issued over HTTPS")
        finally:
            dll.astra_net_clear_credentials()
    print("Verified HTTPS trust, authenticated certificate issuance and native installation.")


def create_player(origin, name, *, username=None):
    username = username or name
    password = secrets.token_hex(24)
    request(origin, "/v1/accounts", {"username": username, "password": password, "display_name": name})
    session = request(origin, "/v1/sessions", {"username": username, "password": password})["access_token"]
    return session, protagonist(origin, session)


def provision_explorers(origin, postgres, names):
    explorers = []
    for name in names:
        username, password = secrets.token_hex(12), secrets.token_hex(24)
        account = request(origin, "/v1/accounts", {"username": username, "password": password, "display_name": name})
        complete_fixture_tutorial(postgres, account["id"])
        explorers.append({"username": username, "password": password, "name": name})
    return explorers


def complete_fixture_tutorial(postgres, account):
    postgres.exec("--set", f"account={account}", input="""
        UPDATE player_quests SET step_key='waypoint', completed=TRUE, entered=FALSE, playing=FALSE
        WHERE account_id=:'account' AND quest_key='first-steps';
    """, text=True)


def protagonist(origin, session):
    save = request(origin, "/v1/player-save", token=session)
    characters = request(origin, "/v1/characters", token=session)
    return next(character for character in characters if character["id"] == save["protagonist_id"])


def check_queue_recovery(exe: Path, native: Path, directory: Path, env: dict[str, str]) -> None:
    def enqueue(origin, session, character, region):
        return request(origin, "/v1/matchmaking", {"mode": "arena", "character_id": character, "region": region}, session)

    with game_host(exe, native, directory, env, "queue-survivor") as survivor:
        with game_host(exe, native, directory, env, "queue-before-stop") as original:
            first_session, first_character = create_player(original, "queue-first")
            queued = enqueue(original, first_session, first_character["id"], "east")
            if queued["state"] != "queued":
                raise RuntimeError("the first player should wait in the queue")
        resumed = request(survivor, "/v1/matchmaking/current", token=first_session)
        if resumed["state"] != "queued" or resumed["id"] != queued["id"]:
            raise RuntimeError("the queue entry was lost when its entry node stopped")
        second_session, second_character = create_player(survivor, "queue-second")
        if enqueue(survivor, second_session, second_character["id"], "west")["state"] != "queued":
            raise RuntimeError("players in different matchmaking regions were grouped together")
        request(survivor, "/v1/matchmaking/current", token=second_session, method="DELETE")
        second = enqueue(survivor, second_session, second_character["id"], "east")
        first = request(survivor, "/v1/matchmaking/current", token=first_session)
        if first["state"] != "matched" or second["state"] != "matched":
            raise RuntimeError("the surviving process did not finish the match")
        if first["grant"]["room"]["id"] != second["grant"]["room"]["id"] or first["grant"]["ticket"] == second["grant"]["ticket"]:
            raise RuntimeError("match recovery produced inconsistent room grants")
    print("Queue and separate grants survived an abrupt entry-node stop.")


def check_match_confirmation(exe: Path, native: Path, directory: Path, env: dict[str, str]) -> None:
    config = host_config(directory, "match-confirmation.json", matchmaking_confirmation_seconds={"arena": 15})
    with game_host(exe, native, directory, env, "confirm-entry", config=config) as entry:
        with game_host(exe, native, directory, env, "confirm-worker", config=config) as worker:
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "match-confirmation", entry, worker],
                           check=True, timeout=18)


def check_sdk_fixtures(exe: Path, native: Path, directory: Path, env: dict[str, str], username: str, password: str) -> None:
    with game_host(exe, native, directory, env, "sdk-fixture-entry") as entry:
        with game_host(exe, native, directory, env, "sdk-fixture-worker") as worker:
            client = ["dotnet", env["ASTRA_CLIENT_TEST_DLL"]]
            subprocess.run([*client, "room-fixture", entry], check=True, timeout=45)
            subprocess.run([*client, "guild-applications", entry, worker], check=True, timeout=20)
            subprocess.run([*client, "social-directory", entry, worker], check=True, timeout=20)
            access = request(entry, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
            from postgres_operator_accounts import check_operator_accounts
            check_operator_accounts(entry, worker, access, request=request, expect_http=expect_http,
                                    create_player=create_player)
            subprocess.run([*client, "config-live", entry, worker], check=True, timeout=18,
                           env=dict(env, ASTRA_TEST_OPERATOR_ACCESS=access))


def check_world_recovery(exe: Path, native: Path, directory: Path, env: dict[str, str]) -> None:
    checkpoint = directory / "farm-test.json"
    client = ["dotnet", env["ASTRA_CLIENT_TEST_DLL"]]
    with game_host(exe, native, directory, env, "farm-survivor") as survivor:
        with game_host(exe, native, directory, env, "farm-before-stop") as original:
            subprocess.run([*client, "farm-plant", survivor, original, checkpoint], check=True, timeout=22)
        subprocess.run([*client, "farm-restore", survivor, checkpoint, "4"], check=True, timeout=35)


def check_lease_failover(directory: Path, native: Path, env: dict[str, str], postgres, *, binary: Path | None = None) -> None:
    if binary is None:
        binary = directory / "lease-failover.exe"
        subprocess.run(["go", "build", "-o", binary, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    from postgres_host_failover import check_host_failover
    check_host_failover(binary, native, directory, env, postgres,
                        start_host=game_host, request=request, create_player=create_player)


def check_godot(executable: Path, origin: str, native: Path, env: dict[str, str], admin_username: str,
                admin_password: str, postgres, directory: Path) -> None:
    smoke_username, smoke_password = "godot-smoke", secrets.token_hex(24)
    account = request(origin, "/v1/accounts", {"username": smoke_username, "password": smoke_password, "display_name": "Smoke Player"})
    complete_fixture_tutorial(postgres, account["id"])
    session = request(origin, "/v1/sessions", {"username": smoke_username, "password": smoke_password})["access_token"]
    character = protagonist(origin, session)
    peer, other = create_player(origin, "godot-peer")
    request(origin, f"/v1/social/friends/{account['id']}/request", token=peer, method="POST")
    admin = request(origin, "/v1/admin/sessions", {"identifier": admin_username, "password": admin_password})["access_token"]
    from postgres_announcement_checks import ANNOUNCEMENTS, wait_for_announcement
    notice = request(origin, ANNOUNCEMENTS, {
        "audience": "account", "account_id": account["id"], "title": "玩家公告验收",
        "body": "服务维护公告\n[测试] 正文按纯文本显示。",
    }, admin, request_key="godot-announcement")
    wait_for_announcement(origin, notice["id"], admin, request)
    now = postgres.now()
    request(origin, "/v1/admin/tournaments", {"mode": "arena", "name": "Smoke Tournament", "reward_gold": 1,
            "starts_at": now.isoformat(), "ends_at": (now + timedelta(minutes=2)).isoformat()}, admin)
    item = {"key": "smoke-pearl", "quantity": 1}
    for ident, currencies, stack in [
        (character["id"], {"gold": 12, "smoke-token": 4}, {"key": "smoke-kit", "quantity": 3}),
        (other["id"], {}, item),
    ]:
        request(origin, f"/v1/admin/characters/{ident}/grants",
                {"currencies": currencies, "item": stack, "reason": "Godot smoke setup"}, admin, request_key="godot-smoke")
    request(origin, f"/v1/characters/{other['id']}/trades",
            {"buyer_id": character["id"], "item": item, "price": 7}, peer, request_key="godot-incoming")

    farm = request(origin, "/v1/rooms", {"name": "Smoke Farm", "mode": "farm"}, session)
    from prepare_godot_fixture import prepare
    game = prepare(executable, directory / "godot-smoke", SERVER / "game/native/testdata/GodotFixtureAdmission.cs")
    env = dict(env, ASTRA_SMOKE_ORIGIN=origin, ASTRA_NATIVE_DLL=str(native),
               ASTRA_SMOKE_USERNAME=smoke_username, ASTRA_SMOKE_PASSWORD=smoke_password,
               ASTRA_SMOKE_FARM=farm["id"], ASTRA_SMOKE_CHARACTER=character["name"])
    result = subprocess.run([executable, "--headless", "--path", game, "--script", SERVER / "scripts/godot-lobby-smoke.gd"],
                            env=env, timeout=45, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, encoding="utf-8", errors="replace")
    summary = "Godot community, expedition and farm scenes passed."
    if result.returncode != 0 or summary not in result.stdout:
        raise RuntimeError(f"Godot lobby smoke test failed.\n{result.stdout}")
    print(summary)


def check_host_config(lobby: str, worker: str, token: str, wait_stages: list,
                      secrets_to_exclude: tuple[str, ...]) -> None:
    path = "/v1/admin/host/config"
    targets = [("", lobby, "check-lobby", 64, 1, 0), ("?node=check-arena", worker, "check-arena", 72, 6, 15)]
    for suffix, origin, node, max_rooms, record_interval, projection_interval in targets:
        report = request(lobby, path + suffix, token=token)
        arena = next((mode for mode in report["modes"] if mode["key"] == "arena"), None)
        farm = next((mode for mode in report["modes"] if mode["key"] == "farm"), None)
        if (report["source"] != "file" or report["format_version"] != 1 or report["node"]["id"] != node or report["node"]["api"] != origin or
                report["http"]["bind"] != origin.split("://", 1)[1] or report["udp_bind"] != report["node"]["udp"] or
                report["network"]["max_rooms"] != max_rooms or not report["features"]["cluster"] or
                not arena or arena.get("matchmaking_wait_stages") != wait_stages or
                not farm or farm["simulation_hz"] != 30 or not farm["recording"] or
                farm["record_interval_ticks"] != record_interval or farm["record_hz"] != 30 / record_interval or
                farm["record_projection_interval_ticks"] != projection_interval or
                farm["record_projection_hz"] != 30 / (projection_interval or record_interval)):
            raise RuntimeError("the effective host report did not reflect the selected running node")
        encoded_report = json.dumps(report)
        if any(secret in encoded_report or json.dumps(secret)[1:-1] in encoded_report for secret in secrets_to_exclude):
            raise RuntimeError("the host report disclosed private startup configuration")
    print("Effective startup configuration, remote host overrides and secret exclusion verified.")


def check_host_resources(lobby: str, token: str, lobby_pid: int, worker_pid: int) -> None:
    path = "/v1/admin/host/resources"
    nodes = request(lobby, path + "/nodes", token=token)
    if {node["id"] for node in nodes} != {"check-lobby", "check-arena"}:
        raise RuntimeError("resource selector is missing a serving host")
    targets = [("", "check-lobby", lobby_pid), ("?node=check-arena", "check-arena", worker_pid)]
    for suffix, _, _ in targets:
        request(lobby, path + suffix, token=token)
    time.sleep(0.6)
    for suffix, node_id, pid in targets:
        report = request(lobby, path + suffix, token=token)
        if report["node"]["id"] != node_id or report["process"]["pid"] != pid or not report["sampled_at"]:
            raise RuntimeError("resource report came from the wrong process")
        process, system = report["process"], report["system"]
        if (process["working_set_bytes"] <= 0 or process["cpu_seconds"] < 0 or report["logical_cpus"] < 1 or
                not (0 <= process["cpu_percent"] <= 100) or not (0 <= system["cpu_percent"] <= 100) or
                not (0 < system["memory"]["available_bytes"] <= system["memory"]["total_bytes"])):
            raise RuntimeError("Windows returned invalid process or system resource samples")
        metrics = Request(lobby + "/metrics" + suffix, headers={"Authorization": "Bearer " + token})
        with urlopen(metrics, timeout=5) as response:
            data = response.read()
            if f"astra_process_id {pid}\n".encode() not in data or b"astra_process_working_set_bytes " not in data:
                raise RuntimeError("Prometheus did not report the selected host's process")
    print("Resources and metrics reported the actual PID, CPU and resident memory of each host.")


def check_operator_routing(lobby: str, worker: str, token: str, postgres) -> None:
    headers = {"Authorization": "Bearer " + token}
    nodes = Request(lobby + "/v1/admin/nodes", headers=headers)
    with urlopen(nodes, timeout=5) as response:
        if {host["id"] for host in json.load(response)} != {"check-lobby", "check-arena"}:
            raise RuntimeError("the operator could not list both hosts")
    dashboard = Request(lobby + "/v1/admin/dashboard?node=check-arena", headers=headers)
    with urlopen(dashboard, timeout=5) as response:
        if json.load(response)["node"]["id"] != "check-arena":
            raise RuntimeError("the operator dashboard did not reach the room host")
    metrics = Request(lobby + "/metrics?node=check-arena", headers=headers)
    with urlopen(metrics, timeout=5) as response:
        samples = response.read()
        if not samples.startswith(b"astra_accounts ") or b"# TYPE astra_room_tick_duration_seconds histogram\n" not in samples:
            raise RuntimeError("the host did not return Prometheus metrics")
    check_operator_assets(lobby, worker, token)
    from postgres_operator_storage import check_operator_storage
    check_operator_storage(lobby, worker, token,
                           request=request, expect_http=expect_http, create_player=create_player)
    check_operator_configs(lobby, worker, token, postgres.now)
    from postgres_segments import check_segments
    check_segments(lobby, worker, token, request=request, expect_http=expect_http)
    drain = Request(lobby + "/v1/admin/node/drain?node=check-arena", headers=headers, method="POST")
    with urlopen(drain, timeout=5) as response:
        if response.status != 204:
            raise RuntimeError("the remote host did not accept drain")
    with urlopen(dashboard, timeout=5) as response:
        if not json.load(response)["draining"]:
            raise RuntimeError("the other host was not drained")
    try:
        with urlopen(worker + "/readyz", timeout=5):
            raise RuntimeError("a draining host still accepts traffic")
    except HTTPError as error:
        if error.code != 503:
            raise


def check_operator_social_and_rankings(lobby: str, worker: str, token: str, postgres) -> None:
    from postgres_operator_rankings import check_operator_rankings
    check_operator_rankings(lobby, worker, token, postgres,
                            request=request, expect_http=expect_http, create_player=create_player)
    from postgres_operator_chat import check_operator_chat
    check_operator_chat(lobby, worker, token,
                        request=request, expect_http=expect_http, create_player=create_player)
    players = check_guilds(lobby, worker)
    from postgres_operator_guilds import check_operator_guilds
    check_operator_guilds(lobby, worker, token, players,
                          request=request, expect_http=expect_http)
    from postgres_guild_applications import check_guild_applications
    check_guild_applications(lobby, worker, token, players,
                             request=request, expect_http=expect_http)
    from postgres_guild_moderation import check_guild_moderation
    check_guild_moderation(lobby, worker, token, players,
                           request=request, expect_http=expect_http)
    check_operator_notes(lobby, worker, token, players[0])
    check_party_management(lobby, worker, players)


def check_operator_assets(lobby: str, worker: str, operator: str) -> None:
    player, character = create_player(lobby, "asset-check")
    ident = character["id"]
    roster = request(worker, f"/v1/admin/accounts/{character['account_id']}/characters", token=operator)
    if roster != [character]:
        raise RuntimeError("the operator character listing changed the stored save")
    path = f"/v1/admin/characters/{ident}"
    balances = {"gold": 17, "compensation-credit": 9}
    grant = {"currencies": balances, "item": {"key": "test-compensation", "quantity": 3}, "reason": "fixture"}
    altered = dict(grant, currencies={**balances, "compensation-credit": 10})
    for token, data, status in [(player, grant, 403), (operator, grant, 200), (operator, altered, 409)]:
        try:
            receipt = request(lobby, path + "/grants", data, token, request_key="compensation-fixture")
            if status != 200:
                raise RuntimeError("the grant accepted an unauthorized or conflicting request")
        except HTTPError as error:
            if error.code != status:
                raise
    retry = request(worker, path + "/grants", grant, operator, request_key="compensation-fixture")
    assets = request(worker, path, token=operator)
    ledger = assets["ledger"]
    if (retry != receipt or receipt["currencies"] != balances or len(ledger) != 1 or
            ledger[0]["receipt_id"] != receipt["id"] or ledger[0]["currency_deltas"] != balances):
        raise RuntimeError("grant retries across nodes did not return the same receipt")
    if (assets["inventory"] != {"currencies": balances, "items": [grant["item"]]} or
            assets["character"]["save"] != character["save"]):
        raise RuntimeError("compensation did not preserve the stored character and exact granted balances")
    expect_http(404, lambda: request(lobby, f"/v1/characters/{ident}/inventory", token=create_player(worker, "wallet-other")[0]))
    audit = request(worker, "/v1/admin/audit", token=operator)
    if len([event for event in audit if event["action"] == "grant_assets" and event["target"] == ident]) != 1:
        raise RuntimeError("a compensation must produce exactly one successful audit record")
    print("Cross-node character, ledger and audited grant receipt verified.")


def check_operator_configs(entry, host, operator, database_now):
    player, character = create_player(entry, "config-recipient")
    path = "/v1/admin/configs"
    base = {"key": "festival", "effective_at": "2020-02-01T00:00:00Z", "rollout_percent": 100, "value": {"theme": "blue"}}
    expect_http(403, lambda: request(entry, path, base, player, request_key="config-base"))
    published = request(entry, path, base, operator, request_key="config-base")
    if request(host, path, base, operator, request_key="config-base") != published:
        raise RuntimeError("publishing the same config on another node created another version")
    expect_http(409, lambda: request(host, path, dict(base, value={"theme": "yellow"}), operator, request_key="config-base"))
    request(host, path, dict(base, effective_at="2099-12-31T00:00:00Z", value={"theme": "future"}), operator, request_key="config-future")
    bucket = int.from_bytes(hashlib.sha256(f"festival:{character['account_id']}".encode()).digest()[:8], "big") % 100
    rollout = request(host, path, dict(base, effective_at="2021-02-01T00:00:00Z", rollout_percent=50, value={"theme": "gold"}),
                      operator, request_key="config-rollout")
    expected = rollout if bucket < 50 else published
    for origin in (entry, host):
        if request(origin, "/v1/configs/festival", token=player) != expected:
            raise RuntimeError("the effective or audience-specific version changed between nodes")
    if len([row for row in request(host, "/v1/admin/audit", token=operator)
            if row["action"] == "publish_config" and row["target"] == base["key"]]) != 3:
        raise RuntimeError("version retries should produce only one audit event")
    print("Scheduled configuration, stable rollout and operator audit verified.")
    check_config_contracts(entry, host, operator, player, character["account_id"])
    check_runtime_settings(entry, host, operator, player, character["id"], database_now)


def check_config_contracts(entry, host, operator, player, account):
    definitions_path = "/v1/admin/config-definitions"
    path = "/v1/admin/configs"
    key = "farm-harvest"
    read_path = f"/v1/configs/{key}"
    expect_http(403, lambda: request(entry, definitions_path, token=player))
    definitions = request(entry, definitions_path, token=operator)
    if definitions != request(host, definitions_path, token=operator):
        raise RuntimeError("configuration contracts differ between nodes")
    farm = next(row for row in definitions if row["key"] == key)
    if farm["default_value"] != {"turnip_quantity": 1} or farm["schema"]["properties"]["turnip_quantity"]["maximum"] != 20:
        raise RuntimeError("the registered farm contract did not expose its constraints and default")
    for origin in (entry, host):
        result = request(origin, read_path, token=player)
        if not result["default"] or result["id"] or result["value"] != farm["default_value"]:
            raise RuntimeError("farm readers did not resolve the registered default before publication")

    base = {"key": key, "effective_at": "2020-01-01T00:00:00Z", "rollout_percent": 100}
    before = request(entry, path, token=operator)
    for index, invalid in enumerate(({}, {"turnip_quantity": "3"}, {"turnip_quantity": 21},
                                      {"turnip_quantity": 3, "unknown": 0})):
        try:
            request(host, path, dict(base, value=invalid), operator, request_key=f"farm-invalid-{index}")
        except HTTPError as error:
            detail = json.load(error)["message"]
            if error.code != 400 or ("unknown" if index == 3 else "turnip_quantity") not in detail:
                raise RuntimeError(f"typed publish omitted the exact invalid field: {detail}") from error
        else:
            raise RuntimeError("typed publish accepted a value outside the contract")
    if request(host, path, token=operator) != before:
        raise RuntimeError("a rejected config changed the release history")
    first = request(entry, path, dict(base, value={"turnip_quantity": 3}), operator, request_key="farm-invalid-0")
    rollout = request(host, path, dict(base, value={"turnip_quantity": 5}, effective_at="2021-01-01T00:00:00Z",
                                     rollout_percent=50), operator, request_key="farm-rollout")
    request(host, path, dict(base, value={"turnip_quantity": 20}, effective_at="2099-01-01T00:00:00Z"),
            operator, request_key="farm-future")
    bucket = int.from_bytes(hashlib.sha256(f"{key}:{account}".encode()).digest()[:8], "big") % 100
    for origin in (entry, host):
        if request(origin, read_path, token=player) != (rollout if bucket < 50 else first):
            raise RuntimeError("the typed release selected a different cohort on another host")
    reset_path = f"{path}/{key}"
    expect_http(403, lambda: request(entry, reset_path, token=player, method="DELETE", request_key="farm-reset-denied"))
    reset = request(entry, reset_path, token=operator, method="DELETE", request_key="farm-reset")
    if not reset["reset"] or request(host, reset_path, token=operator, method="DELETE", request_key="farm-reset") != reset:
        raise RuntimeError("reset on another host did not return the same receipt")
    for origin in (entry, host):
        fallback = request(origin, read_path, token=player)
        if not fallback["default"] or fallback["value"] != farm["default_value"]:
            raise RuntimeError("reset did not make all players see the registered default")
    audit = request(host, "/v1/admin/audit", token=operator)
    if sum(row["action"] == "reset_config" and row["target"] == key for row in audit) != 1:
        raise RuntimeError("the reset retry created another audit record")
    request(host, path, dict(base, value={"turnip_quantity": 4}, effective_at="2022-01-01T00:00:00Z"),
            operator, request_key="farm-playtest")
    print("Cross-host gameplay contract, field errors, default and stable scheduled rollout verified.")


def check_runtime_settings(entry, host, operator, player, character, database_now):
    path = "/v1/admin/runtime-settings"
    limit, ttl = "matchmaking.queue_limit", "matchmaking.ticket_seconds"
    catalog = request(host, path, token=operator)
    if catalog[limit]["value"] != 1024 or catalog[ttl]["default"] != 180:
        raise RuntimeError("runtime setting defaults are missing")

    def update(origin, key, value, request_key, token=operator):
        return request(origin, f"{path}/{key}", {"value": value}, token, method="PUT", request_key=request_key)

    expect_http(403, lambda: update(entry, limit, 0, "runtime-denied", player))
    expect_http(400, lambda: update(host, limit, -1, "runtime-invalid"))
    update(entry, ttl, 45, "runtime-short-ttl")
    match = {"mode": "arena", "character_id": character, "region": "runtime-a"}
    before = database_now()
    ticket = request(host, "/v1/matchmaking", match, player)
    issued = datetime.fromisoformat(ticket["expires_at"].replace("Z", "+00:00")) - timedelta(seconds=45)
    if ticket["state"] != "queued" or not before <= issued <= database_now():
        raise RuntimeError("new ticket did not use the configured TTL")
    receipt = update(entry, limit, 0, "runtime-pause")
    if update(host, limit, 0, "runtime-pause") != receipt or request(host, path, token=operator)[limit] != receipt:
        raise RuntimeError("runtime-setting retry or cross-host value differed")
    expect_http(409, lambda: update(entry, limit, 1, "runtime-pause"))
    second, member = create_player(host, "runtime-second")
    new_match = {"mode": "arena", "character_id": member["id"], "region": "runtime-b"}
    expect_http(429, lambda: request(host, "/v1/matchmaking", new_match, second))
    if request(entry, "/v1/matchmaking", match, player)["id"] != ticket["id"]:
        raise RuntimeError("pausing intake changed an existing ticket")
    if any(item["key"].startswith("/runtime/") for item in request(host, "/v1/admin/configs", token=operator)):
        raise RuntimeError("runtime settings leaked into the gameplay release list")
    audit = request(host, "/v1/admin/audit", token=operator)
    if len([item for item in audit if item["action"] == "set_runtime_setting" and item["target"] == "/runtime/"+limit]) != 1:
        raise RuntimeError("runtime-setting retry wrote duplicate audit events")
    update(host, limit, 1024, "runtime-resume")
    update(host, ttl, 180, "runtime-default-ttl")
    if request(entry, "/v1/matchmaking", new_match, second)["state"] != "queued":
        raise RuntimeError("the queue did not resume on other hosts")
    for origin, token in ((entry, player), (host, second)):
        request(origin, "/v1/matchmaking/current", token=token, method="DELETE")
    print("Admin runtime settings applied to new match tickets across both hosts; permissions, retries, audit and resume verified.")


def check_guilds(entry, host):
    owner, a = create_player(entry, "guild-owner")
    friend, b = create_player(host, "guild-invitee")
    guest, c = create_player(host, "guild-guest")
    guild = request(entry, "/v1/guilds", {"name": "Co-op Guild", "open": False}, owner)["id"]
    path = f"/v1/guilds/{guild}"
    chat = f"/v1/chat/guild/{guild}"
    expect_http(403, lambda: request(host, path + "/join", token=friend, method="POST"))
    expect_http(403, lambda: request(host, chat, token=friend))
    request(entry, path + "/invites", {"account_id": b["account_id"]}, owner)
    request(host, path + "/join", token=friend, method="POST")
    expect_http(403, lambda: request(host, path + "/invites", {"account_id": c["account_id"]}, friend))
    request(entry, path + f"/members/{b['account_id']}", {"role": "officer"}, owner, "PATCH")
    request(host, path + "/invites", {"account_id": c["account_id"]}, friend)
    request(entry, path + "/join", token=guest, method="POST")
    active = request(host, "/v1/guilds/current", token=friend)["guild"]
    if active["size"] != 3 or {member["role"] for member in active["members"]} != {"owner", "officer", "member"}:
        raise RuntimeError("guild membership or roles were not shared across hosts")
    empty = request(host, chat, token=friend)
    if empty["messages"] or not empty["newer"]:
        raise RuntimeError("empty guild history did not supply a resume cursor")
    messages = [request(entry, chat, {"body": f"Private guild chat {i}"}, guest, request_key=f"guild-invitee-chat-{i}")
                for i in range(3)]
    tail = request(host, chat + "?limit=1", token=friend)
    previous = request(entry, chat + "?limit=2&before=" + tail["older"], token=friend)
    resumed = request(host, chat + "?limit=2&after=" + previous["newer"], token=friend)
    first = request(host, chat + "?limit=1&after=" + empty["newer"], token=friend)
    idle = request(host, chat + "?after=" + tail["newer"], token=friend)
    if (tail["messages"] != messages[2:] or previous["messages"] != messages[:2] or resumed["messages"] != messages[2:]
            or first["messages"] != messages[:1] or idle != {"messages": [], "newer": tail["newer"]}):
        raise RuntimeError("cross-node guild history cursor drift, duplication or ordering mismatch")
    expect_http(400, lambda: request(host, "/v1/chat/world/global?after=" + tail["newer"], token=friend))
    expect_http(400, lambda: request(host, chat + "?before=" + tail["older"] + "&after=" + tail["newer"], token=friend))
    last_path = chat + f"/{messages[2]['id']}"
    expect_http(404, lambda: request(entry, last_path, {"body": "Not the author"}, friend, "PATCH"))
    expect_http(404, lambda: request(host, last_path, token=friend, method="DELETE"))
    amended = request(host, last_path, {"body": "edited on another host"}, guest, "PATCH")
    if amended["id"] != messages[2]["id"] or amended["edited_at"] is None:
        raise RuntimeError("editing changed the message ID or omitted its revision time")
    duplicate = request(entry, chat, {"body": "Private guild chat 2"}, guest, request_key="guild-invitee-chat-2")
    if duplicate != amended or request(entry, chat + "?limit=1", token=friend)["messages"] != [amended]:
        raise RuntimeError("editing broke the original send receipt or cross-node visibility")
    request(entry, last_path, token=guest, method="DELETE")
    request(host, last_path, token=guest, method="DELETE")
    if request(host, chat, token=friend)["messages"] != messages[:2]:
        raise RuntimeError("a withdrawn message remains visible or removed its neighbors")
    expect_http(404, lambda: request(entry, chat, {"body": "Private guild chat 2"}, guest, request_key="guild-invitee-chat-2"))
    request(host, path + f"/members/{c['account_id']}", token=guest, method="DELETE")
    expect_http(403, lambda: request(host, chat + "?after=" + tail["newer"], token=guest))
    expect_http(403, lambda: request(host, path, token=friend, method="DELETE"))
    request(entry, path, token=owner, method="DELETE")
    if request(host, "/v1/guilds/current", token=friend)["guild"] is not None:
        raise RuntimeError("disbanding the guild left memberships behind")
    print("Guild invitations, roles, channel access and disband verified across nodes.")
    return (owner, a), (friend, b), (guest, c)


def check_operator_notes(entry: str, host: str, operator: str, player) -> None:
    token, character = player
    account = character["account_id"]
    notes = f"/v1/admin/accounts/{account}/notes"
    expect_http(403, lambda: request(host, notes, token=token))
    first = request(entry, notes, {"body": "Follow-up scheduled"}, operator, request_key="case-follow-up")
    again = request(host, notes, {"body": "Follow-up scheduled"}, operator, request_key="case-follow-up")
    expect_http(409, lambda: request(host, notes, {"body": "Different content"}, operator, request_key="case-follow-up"))
    second = request(host, notes, {"body": "Closed the case"}, operator, request_key="case-closed")
    if again != first or request(entry, notes, token=operator) != [second, first]:
        raise RuntimeError("operator notes lost a duplicate receipt or cross-node order")
    if request(entry, notes + f"?before={second['id']}", token=operator) != [first]:
        raise RuntimeError("operator note cursor did not fetch the earlier note")
    item = f"{notes}/{first['id']}"
    request(entry, item, token=operator, method="DELETE")
    request(host, item, token=operator, method="DELETE")
    expect_http(409, lambda: request(host, notes, {"body": "Follow-up scheduled"}, operator, request_key="case-follow-up"))
    if request(host, notes, token=operator) != [second]:
        raise RuntimeError("deleting a note removed other notes or exposed the deleted one")
    audit = "/v1/admin/audit?actor_id=" + first["author_id"] + "&target=" + account + "&action=add_account_note"
    latest = request(host, audit + "&limit=1", token=operator)
    earlier = request(entry, audit + f"&before={latest[0]['id']}", token=operator)
    removed = request(host, "/v1/admin/audit?target=" + account + "&action=remove_account_note", token=operator)
    outside_dates = request(host, audit + "&from=2099-01-01T00:00:00Z", token=operator)
    if not isinstance(first["id"], str) or not isinstance(second["id"], str):
        raise RuntimeError("operator note IDs must be lossless strings for browser paging and deletion")
    if ([row["details"] for row in latest + earlier] != [{"note_id": int(second["id"])}, {"note_id": int(first["id"])}]
            or [row["details"] for row in removed] != [{"note_id": int(first["id"])}] or outside_dates):
        raise RuntimeError("filtered audit lost an operator note event or exposed its text")
    print("Private operator notes, durable deduplication and filtered audit verified across nodes.")


def check_party_management(entry: str, host: str, players) -> None:
    (original, a), (successor, b), (invitee, c) = players
    party = request(entry, "/v1/parties", {"capacity": 3}, original)["id"]
    path = "/v1/parties/" + party
    first_invite = request(entry, path + "/invites", {"account_id": b["account_id"]}, original)["id"]
    request(host, path + f"/invites/{first_invite}/accept", token=successor, method="POST")
    pending = request(host, path + "/invites", {"account_id": c["account_id"]}, original)["id"]
    for origin, token, character in [(entry, original, a), (host, successor, b)]:
        request(origin, "/v1/presence", token=token, method="POST")
        request(origin, path + "/members/me", {"character_id": character["id"], "ready": True}, token, "PATCH")
    search = {"mode": "expedition", "party_id": party, "labels": {"language": "party-leadership"}}
    ticket = request(entry, "/v1/matchmaking", search, original)
    if ticket["state"] != "queued":
        raise RuntimeError("party management needs an unallocated ticket")
    previous = "/v1/matchmaking/tickets/" + ticket["id"]
    expect_http(404, lambda: request(host, previous, token=invitee, method="DELETE"))
    request(host, previous, token=original, method="DELETE")
    current = request(host, "/v1/matchmaking", search, original)
    expect_http(404, lambda: request(entry, previous, token=original, method="DELETE"))
    if current["id"] == ticket["id"] or request(entry, "/v1/matchmaking/current", token=successor)["id"] != current["id"]:
        raise RuntimeError("stale ticket cancellation affected a different queued match")
    expect_http(403, lambda: request(host, path + "/leader", {"account_id": a["account_id"]}, successor, "PATCH"))
    expect_http(404, lambda: request(host, path + "/leader", {"account_id": c["account_id"]}, original, "PATCH"))
    request(host, path + "/leader", {"account_id": b["account_id"]}, original, "PATCH")
    state = request(entry, "/v1/parties/current", token=original)["party"]
    if state["leader_id"] != b["account_id"] or len(state["members"]) != 2:
        raise RuntimeError("new leader did not propagate across hosts")
    for origin, token in [(host, original), (entry, successor)]:
        if request(origin, "/v1/matchmaking/current", token=token)["state"] != "idle":
            raise RuntimeError("party leadership change left a stale matchmaking ticket")
    expect_http(403, lambda: request(entry, path, token=original, method="DELETE"))
    request(entry, path + f"/members/{a['account_id']}", token=successor, method="DELETE")
    if request(host, "/v1/parties/current", token=original)["party"] is not None:
        raise RuntimeError("removed party member retained membership")
    request(host, path, token=successor, method="DELETE")
    if request(entry, "/v1/parties/current", token=successor)["party"] is not None:
        raise RuntimeError("closed party retained its leader")
    expect_http(404, lambda: request(entry, path + f"/invites/{pending}/accept", token=invitee, method="POST"))
    print("Party leadership, expulsion, closure and atomic matchmaking invalidation verified across nodes.")
