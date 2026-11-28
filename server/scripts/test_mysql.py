"""Run Go tests against a disposable local MySQL server."""

import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import ctypes
from datetime import datetime, timedelta, timezone
import hashlib
import json
import os
from pathlib import Path
import secrets
import socket
import ssl
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

from mysql_live_recovery import check_cross_host_live_recovery


SERVER = Path(__file__).resolve().parents[1]
DEFAULT_BIN = Path("C:/Program Files/MySQL/MySQL Server 8.0/bin")


def available_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind(("127.0.0.1", 0))
        return probe.getsockname()[1]


@contextmanager
def temporary_mysql(mysql_bin: Path, directory: Path):
    extension = ".exe" if os.name == "nt" else ""
    mysqld = mysql_bin / ("mysqld" + extension)
    mysql = mysql_bin / ("mysql" + extension)
    mysqladmin = mysql_bin / ("mysqladmin" + extension)
    hidden = subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0

    data = directory / "data"
    log = directory / "mysql.log"
    common = [mysqld, "--no-defaults", f"--basedir={mysql_bin.parent}", f"--datadir={data}", f"--log-error={log}"]
    subprocess.run([*common, "--initialize-insecure"], check=True, timeout=90, creationflags=hidden)

    port = available_port()
    password = secrets.token_hex(24)
    init = directory / "initialize.sql"
    init.write_text(
        f"ALTER USER 'root'@'localhost' IDENTIFIED BY '{password}';\n"
        "CREATE DATABASE astra_test CHARACTER SET utf8mb4;\n",
        encoding="ascii",
    )
    defaults = directory / "client.ini"
    defaults.write_text(
        f"[client]\nuser=root\npassword={password}\nprotocol=TCP\nhost=127.0.0.1\nport={port}\n",
        encoding="ascii",
    )
    configs = directory / "configs"
    configs.mkdir()
    (configs / "config.local.json").write_text(json.dumps({
        "format_version": 1,
        "host": {"record_directory": "../journals", "cluster_key_env": "ASTRA_TEST_CLUSTER_KEY"},
        "smtp": {"enabled": False}, "steam": {"enabled": False},
        "matchmaking_string_properties": {"arena": {"role": ["healer", "fighter", "scout"], "locale": []}},
        "modes": {"farm": {"ticks_per_second": 30}},
        "database": {"host": "127.0.0.1", "port": port, "name": "astra_test", "user": "root", "password": password},
    }), encoding="ascii")
    client_options = [f"--defaults-file={defaults}", "--connect-timeout=1"]
    process = subprocess.Popen([
        *common, "--bind-address=127.0.0.1", f"--port={port}", "--mysqlx=OFF",
        "--performance_schema=OFF", "--innodb_buffer_pool_size=64M", f"--init-file={init}",
    ], creationflags=hidden)
    try:
        deadline = time.monotonic() + 45
        while process.poll() is None and time.monotonic() < deadline:
            ready = subprocess.run([mysql, *client_options, "astra_test", "-e", "SELECT 1"],
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, creationflags=hidden)
            if ready.returncode == 0:
                break
            time.sleep(0.25)
        else:
            raise RuntimeError("the temporary MySQL server did not become ready")

        yield f"root:{password}@tcp(127.0.0.1:{port})/astra_test"
    finally:
        if process.poll() is None:
            try:
                subprocess.run([mysqladmin, *client_options, "shutdown"], timeout=6, creationflags=hidden,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                process.wait(timeout=6)
            except (OSError, subprocess.TimeoutExpired):
                process.kill()
                process.wait()


@contextmanager
def game_host(binary: Path, native: Path, directory: Path, env: dict[str, str], node: str,
              authority: Path | None = None, tls_paths: tuple[Path, Path] | None = None, cluster: bool = True,
              expose_process: bool = False):
    origin = None
    log = directory / f"{node}.log"
    credentials = ["-udp-ca", authority] if authority is not None else []
    trust = None
    if tls_paths is not None:
        certificate, key = tls_paths
        credentials += ["-tls-cert", certificate, "-tls-key", key]
        trust = ssl.create_default_context(cafile=str(certificate))
    with log.open("wb") as output:
        process = subprocess.Popen([
            binary, "serve", "-node", node, f"-cluster={str(cluster).lower()}",
            "-http", "127.0.0.1:0", "-udp", "127.0.0.1:0", "-dll", native, *credentials,
        ], env=env, stdout=output, stderr=output, creationflags=subprocess.CREATE_NO_WINDOW)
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
                    with urlopen(f"{origin}/readyz", timeout=0.5, context=trust) as response:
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
                  openssl: Path | None) -> None:
    if os.name != "nt":
        raise RuntimeError("the bundled UDP bridge currently targets Windows x64")
    exe = directory / "astra.exe"
    subprocess.run(["go", "build", "-o", exe, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    env = dict(env, ASTRA_MYSQL_DSN=env["ASTRA_TEST_MYSQL_DSN"], ASTRA_CLUSTER_KEY=secrets.token_hex(32))
    hidden = subprocess.CREATE_NO_WINDOW
    # Exercise file-only discovery against this fixture; the other node uses the temporary DSN override.
    config = directory / "configs" / "config.local.json"
    file_env = {k: v for k, v in env.items() if k not in {"ASTRA_MYSQL_DSN", "ASTRA_CONFIG"}}
    file_env["ASTRA_TEST_CLUSTER_KEY"] = file_env.pop("ASTRA_CLUSTER_KEY")
    subprocess.run([exe, "migrate"], cwd=directory, env=file_env, check=True, timeout=10, creationflags=hidden)
    operator_email = "cluster-check@example.test"
    operator_password = secrets.token_hex(24)
    subprocess.run([exe, "provision-admin", "-config", config, "-email", operator_email, "-name", "Cluster check"],
                   env=dict(file_env, ASTRA_ADMIN_PASSWORD=operator_password), check=True, timeout=10, creationflags=hidden)
    worker_config = config.with_name("worker.json")
    worker_settings = json.loads(config.read_text(encoding="ascii"))
    worker_settings["host"].pop("cluster_key_env")
    worker_settings.setdefault("network", {}).update(max_rooms=72)
    worker_config.write_text(json.dumps(worker_settings), encoding="ascii")
    with game_host(exe, native, directory, dict(file_env, ASTRA_CONFIG=str(config)), "check-lobby",
                   expose_process=True) as (lobby, lobby_process):
        with game_host(exe, native, directory, dict(env, ASTRA_CONFIG=str(worker_config)), "check-arena",
                       expose_process=True) as (worker, worker_process):
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "backend", lobby, worker], check=True, timeout=30)
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "exploration", lobby, worker], check=True, timeout=45)
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "live", lobby, worker], check=True, timeout=28)
            check_storage(lobby, worker)
            if godot is not None and not certified:
                check_godot(godot, lobby, native, env, operator_email, operator_password)
            check_host_config(lobby, worker, operator_email, operator_password, (
                str(config), str(worker_config), str(native), env["ASTRA_CLUSTER_KEY"], worker_settings["database"]["password"],
                worker_settings["database"]["name"],
            ))
            check_host_resources(lobby, operator_email, operator_password, lobby_process.pid, worker_process.pid)
            check_operator_routing(lobby, worker, operator_email, operator_password)
    check_gameplay_rules(exe, native, directory, env)
    check_queue_recovery(exe, native, directory, env)
    check_match_confirmation(exe, native, directory, env)
    check_sdk_fixtures(exe, native, directory, env, operator_email, operator_password)
    check_cross_host_live_recovery(exe, native, directory, env, start_host=game_host, request=request, create_player=create_player)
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
                    check_godot(godot, lobby, native, env, operator_email, operator_password)
        if openssl is not None:
            check_https_credentials(exe, native, directory, env, authority_b, openssl)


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
    config = directory / "gameplay.json"
    config.write_text(json.dumps({"format_version": 1, "gameplay": {
        "enabled_modes": ["arena"],
        "character_templates": [{"key": "pilot", "name": "Pilot", "initial": {
            "level": 3, "quests": ["dock"], "attributes": {
                "max_health": 427, "attack_damage": 500, "attack_range": 100000, "fishing_luck": 2.5,
            },
        }}],
        "arena_victory": {"gold": 41, "item": {"key": "pilot-medal", "quantity": 3}},
    }}), encoding="utf-8")
    with game_host(exe, native, directory, dict(env, ASTRA_CONFIG=str(config)), "check-rules", cluster=False) as origin:
        subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "gameplay-config", origin], check=True, timeout=20)


def check_expedition_soak(directory: Path, native: Path, env: dict[str, str], seconds: int) -> None:
    exe = directory / "expedition-soak.exe"
    subprocess.run(["go", "build", "-o", exe, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    config = directory / "soak.json"
    # A 50 HP guard must survive long enough for all eight players to contribute.
    config.write_text(json.dumps({"format_version": 1, "smtp": {"enabled": False}, "steam": {"enabled": False},
        "gameplay": {"character_templates": [{"key": "vanguard", "name": "Soak vanguard", "initial": {
            "level": 1, "attributes": {"max_health": 8000, "move_units_per_tick": 80,
                                       "attack_damage": 1, "attack_range": 1000}}}]}}), encoding="utf-8")
    env = dict(env, ASTRA_CONFIG=str(config), ASTRA_CLUSTER_KEY=secrets.token_hex(32))
    subprocess.run([exe, "migrate"], env=env, check=True, timeout=20)
    email = "soak-operator@example.test"
    password = secrets.token_hex(24)
    subprocess.run([exe, "provision-admin", "-email", email, "-name", "Soak observer"],
                   env=dict(env, ASTRA_ADMIN_PASSWORD=password), check=True, timeout=10)
    with game_host(exe, native, directory, env, "soak-entry") as entrance:
        with game_host(exe, native, directory, env, "soak-world") as peer:
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "expedition-soak", entrance, peer, str(seconds)],
                           check=True, timeout=seconds + 120)
            token = request(entrance, "/v1/admin/sessions", {"email": email, "password": password})["access_token"]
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
        email, password = "tls-credentials@example.test", secrets.token_hex(24)
        request(origin, "/v1/accounts", {"email": email, "display_name": "TLS fixture", "password": password}, tls=trust)
        token = request(origin, "/v1/sessions", {"email": email, "password": password}, tls=trust)["access_token"]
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


def create_player(origin, name):
    email = f"{name}@example.test"
    password = secrets.token_hex(24)
    request(origin, "/v1/accounts", {"email": email, "password": password, "display_name": name})
    session = request(origin, "/v1/sessions", {"email": email, "password": password})["access_token"]
    return session, request(origin, "/v1/characters", {"name": name, "template": "vanguard"}, session)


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
    config = directory / "match-confirmation.json"
    config.write_text(json.dumps({"format_version": 1, "matchmaking_confirmation_seconds": {"arena": 15}}),
                      encoding="utf-8")
    settings = dict(env, ASTRA_CONFIG=str(config))
    with game_host(exe, native, directory, settings, "confirm-entry") as entry:
        with game_host(exe, native, directory, settings, "confirm-worker") as worker:
            subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "match-confirmation", entry, worker],
                           check=True, timeout=18)


def check_sdk_fixtures(exe: Path, native: Path, directory: Path, env: dict[str, str], email: str, password: str) -> None:
    with game_host(exe, native, directory, env, "sdk-fixture-entry") as entry:
        with game_host(exe, native, directory, env, "sdk-fixture-worker") as worker:
            client = ["dotnet", env["ASTRA_CLIENT_TEST_DLL"]]
            subprocess.run([*client, "room-fixture", entry], check=True, timeout=45)
            access = request(entry, "/v1/admin/sessions", {"email": email, "password": password})["access_token"]
            subprocess.run([*client, "config-live", entry, worker], check=True, timeout=18,
                           env=dict(env, ASTRA_TEST_OPERATOR_ACCESS=access))


def check_world_recovery(exe: Path, native: Path, directory: Path, env: dict[str, str]) -> None:
    checkpoint = directory / "farm-test.json"
    client = ["dotnet", env["ASTRA_CLIENT_TEST_DLL"]]
    with game_host(exe, native, directory, env, "farm-survivor") as survivor:
        with game_host(exe, native, directory, env, "farm-before-stop") as original:
            subprocess.run([*client, "farm-plant", survivor, original, checkpoint], check=True, timeout=22)
        subprocess.run([*client, "farm-restore", survivor, checkpoint, "4"], check=True, timeout=35)


def check_godot(executable: Path, origin: str, native: Path, env: dict[str, str], admin_email: str, admin_password: str) -> None:
    smoke_email, smoke_password = "godot-smoke@example.test", secrets.token_hex(24)
    account = request(origin, "/v1/accounts", {"email": smoke_email, "password": smoke_password, "display_name": "Smoke Player"})
    session = request(origin, "/v1/sessions", {"email": smoke_email, "password": smoke_password})["access_token"]
    character = request(origin, "/v1/characters", {"name": "Smoke Character", "template": "vanguard"}, session)
    peer, other = create_player(origin, "godot-peer")
    request(origin, f"/v1/social/friends/{account['id']}/request", token=peer, method="POST")
    admin = request(origin, "/v1/admin/sessions", {"email": admin_email, "password": admin_password})["access_token"]
    now = datetime.now(timezone.utc)
    request(origin, "/v1/admin/tournaments", {"mode": "arena", "name": "Smoke Tournament", "reward_gold": 1,
            "starts_at": now.isoformat(), "ends_at": (now + timedelta(minutes=2)).isoformat()}, admin)
    item = {"key": "smoke-pearl", "quantity": 1}
    for ident, gold, stack in [(character["id"], 12, {"key": "smoke-kit", "quantity": 3}), (other["id"], 0, item)]:
        request(origin, f"/v1/admin/characters/{ident}/grants",
                {"gold": gold, "item": stack, "reason": "Godot smoke setup"}, admin, request_key="godot-smoke")
    request(origin, f"/v1/characters/{other['id']}/trades",
            {"buyer_id": character["id"], "item": item, "price": 7}, peer, request_key="godot-incoming")

    game = SERVER.parent / "client/game"
    subprocess.run(["dotnet", "build", game / "Astra.Game.csproj", "--nologo"], check=True, timeout=45)
    env = dict(env, ASTRA_SMOKE_ORIGIN=origin, ASTRA_NATIVE_DLL=str(native),
               ASTRA_SMOKE_EMAIL=smoke_email, ASTRA_SMOKE_PASSWORD=smoke_password)
    subprocess.run([executable, "--headless", "--path", game, "--editor", "--import"],
                   check=True, timeout=45, capture_output=True)
    result = subprocess.run([executable, "--headless", "--path", game, "--script", SERVER / "scripts/godot-lobby-smoke.gd"],
                            env=env, timeout=45, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, encoding="utf-8", errors="replace")
    summary = "Godot community, expedition and farm scenes passed."
    if result.returncode != 0 or summary not in result.stdout:
        raise RuntimeError(f"Godot lobby smoke test failed.\n{result.stdout}")
    print(summary)


def check_host_config(lobby: str, worker: str, email: str, password: str, secrets_to_exclude: tuple[str, ...]) -> None:
    token = request(lobby, "/v1/admin/sessions", {"email": email, "password": password})["access_token"]
    path = "/v1/admin/host/config"
    for suffix, origin, node, max_rooms in [("", lobby, "check-lobby", 64), ("?node=check-arena", worker, "check-arena", 72)]:
        report = request(lobby, path + suffix, token=token)
        farm = next((mode for mode in report["modes"] if mode["key"] == "farm"), None)
        if (report["source"] != "file" or report["format_version"] != 1 or report["node"]["id"] != node or report["node"]["api"] != origin or
                report["http"]["bind"] != origin.split("://", 1)[1] or report["udp_bind"] != report["node"]["udp"] or
                report["network"]["max_rooms"] != max_rooms or not report["features"]["cluster"] or
                not farm or farm["simulation_hz"] != 30 or not farm["recording"]):
            raise RuntimeError("the effective host report did not reflect the selected running node")
        encoded_report = json.dumps(report)
        if any(secret in encoded_report or json.dumps(secret)[1:-1] in encoded_report for secret in secrets_to_exclude):
            raise RuntimeError("the host report disclosed private startup configuration")
    print("Effective startup configuration, remote host overrides and secret exclusion verified.")


def check_host_resources(lobby: str, email: str, password: str, lobby_pid: int, worker_pid: int) -> None:
    token = request(lobby, "/v1/admin/sessions", {"email": email, "password": password})["access_token"]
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


def check_operator_routing(lobby: str, worker: str, email: str, password: str) -> None:
    login = Request(lobby + "/v1/admin/sessions", data=json.dumps({"email": email, "password": password}).encode(),
                    headers={"Content-Type": "application/json"})
    with urlopen(login, timeout=5) as response:
        headers = {"Authorization": "Bearer " + json.load(response)["access_token"]}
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
    check_operator_assets(lobby, worker, headers["Authorization"].removeprefix("Bearer "))
    check_operator_configs(lobby, worker, headers["Authorization"].removeprefix("Bearer "))
    players = check_guilds(lobby, worker)
    check_operator_notes(lobby, worker, headers["Authorization"].removeprefix("Bearer "), players[0])
    check_party_management(lobby, worker, players)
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


def check_operator_assets(lobby: str, worker: str, operator: str) -> None:
    player, character = create_player(lobby, "asset-check")
    ident = character["id"]
    roster = request(worker, f"/v1/admin/accounts/{character['account_id']}/characters", token=operator)
    if roster != [character]:
        raise RuntimeError("the operator character listing changed the stored save")
    path = f"/v1/admin/characters/{ident}"
    grant = {"gold": 17, "item": {"key": "test-compensation", "quantity": 3}, "reason": "fixture"}
    for token, data, status in [(player, grant, 403), (operator, grant, 200), (operator, dict(grant, gold=18), 409)]:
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
    if retry != receipt or len(ledger) != 1 or ledger[0]["receipt_id"] != receipt["id"] or ledger[0]["gold_delta"] != 17:
        raise RuntimeError("grant retries across nodes did not return the same receipt")
    if assets["inventory"] != {"gold": 17, "items": [grant["item"]]} or assets["character"]["save"] != character["save"]:
        raise RuntimeError("compensation did not preserve the stored character and exact granted balances")
    audit = request(worker, "/v1/admin/audit", token=operator)
    if len([event for event in audit if event["action"] == "grant_assets" and event["target"] == ident]) != 1:
        raise RuntimeError("a compensation must produce exactly one successful audit record")
    print("Cross-node character, ledger and audited grant receipt verified.")


def check_operator_configs(entry, host, operator):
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
    check_runtime_settings(entry, host, operator, player, character["id"])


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


def check_runtime_settings(entry, host, operator, player, character):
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
    before = datetime.now(timezone.utc)
    ticket = request(host, "/v1/matchmaking", match, player)
    issued = datetime.fromisoformat(ticket["expires_at"].replace("Z", "+00:00")) - timedelta(seconds=45)
    if ticket["state"] != "queued" or not before-timedelta(seconds=1) <= issued <= datetime.now(timezone.utc)+timedelta(seconds=1):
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
    if ([row["details"] for row in latest + earlier] != [{"note_id": second["id"]}, {"note_id": first["id"]}]
            or [row["details"] for row in removed] != [{"note_id": first["id"]}] or outside_dates):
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


def check_backup_restore(mysql_bin: Path, directory: Path) -> None:
    option_file = directory / "client.ini"
    path = directory / "astra.sql"
    backup = [sys.executable, SERVER / "scripts/mysql_backup.py", "--mysql-bin", mysql_bin, "--defaults-file", option_file]
    subprocess.run([*backup, "backup", "astra_test", path], check=True, timeout=30)
    subprocess.run([*backup, "restore", "astra_restored", path], check=True, timeout=30)
    mysql = mysql_bin / ("mysql.exe" if os.name == "nt" else "mysql")
    options = [mysql, f"--defaults-file={option_file}", "--batch", "--skip-column-names", "--default-character-set=utf8mb4"]
    statements = ("SELECT id, name, save_data, save_version FROM characters ORDER BY id;"
                  "SELECT * FROM wallets ORDER BY character_id;"
                  "SELECT * FROM item_stacks ORDER BY character_id, item_key;"
                  "SELECT * FROM room_reward_results ORDER BY id;"
                  "SELECT * FROM room_reward_receipts ORDER BY result_id, character_id;"
                  "SELECT * FROM reward_outbox ORDER BY result_id;"
                  "SELECT * FROM exploration_drops ORDER BY id;"
                  "SELECT * FROM world_states ORDER BY id;"
                  "SELECT * FROM farm_actions ORDER BY id;"
                  "SELECT * FROM storage_objects ORDER BY collection_key, owner_id, object_key;"
                  "SELECT * FROM storage_index_scopes ORDER BY collection_key;"
                  "SELECT * FROM storage_index_definitions ORDER BY collection_key, index_name;"
                  "SELECT * FROM storage_index_values ORDER BY collection_key, index_name, owner_id, object_key;"
                  "SELECT * FROM config_releases ORDER BY id;"
                  "SELECT * FROM tournaments ORDER BY id;"
                  "SELECT * FROM tournament_entries ORDER BY tournament_id, character_id;"
                  "SELECT * FROM guilds ORDER BY id;"
                  "SELECT * FROM guild_members ORDER BY guild_id, account_id;"
                  "SELECT * FROM platform_purchases ORDER BY provider_key, order_id;"
                  "SELECT * FROM asset_ledger ORDER BY id;"
                  "SELECT * FROM account_notes ORDER BY id;"
                  "SELECT * FROM operator_grants ORDER BY id;"
                  "SELECT version_id, is_applied FROM goose_db_version ORDER BY id;"
                  "SELECT version_id, is_applied FROM game_schema_version ORDER BY id;")
    original = subprocess.check_output([*options, "astra_test", "--execute", statements], timeout=10)
    restored = subprocess.check_output([*options, "astra_restored", "--execute", statements], timeout=10)
    if restored != original:
        raise RuntimeError("restored MySQL data differs from the backup source")
    repeated = subprocess.run([*backup, "restore", "astra_restored", path], timeout=15, capture_output=True)
    if repeated.returncode == 0 or b"1007" not in repeated.stderr:
        raise RuntimeError("restore did not refuse an already existing database")
    with path.open("ab") as output:
        output.write(b"-- damaged after backup\n")
    damaged = subprocess.run([*backup, "restore", "astra_damaged", path], timeout=15, capture_output=True)
    if damaged.returncode == 0 or b"checksum" not in damaged.stderr:
        raise RuntimeError("restore accepted a damaged SQL dump")
    print("MySQL backup restored identical character, economy and schema data into a new database.")


def check_drop_journal(mysql_bin: Path, directory: Path, native: Path, env: dict[str, str]) -> None:
    binary = directory / "drop-host.exe"
    subprocess.run(["go", "build", "-o", binary, "./cmd/astra"], cwd=SERVER, check=True)
    subprocess.run([binary, "migrate"], env=env, cwd=directory, check=True, timeout=15)
    sql_client = [mysql_bin / "mysql.exe", f"--defaults-file={directory / 'client.ini'}",
                  "--batch", "--skip-column-names", "astra_test", "-e"]

    def sql(query):
        return subprocess.check_output([*sql_client, query], text=True, timeout=5).strip()

    def await_value(read, seconds, message):
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            value = read()
            if value:
                return value
            time.sleep(0.05)
        raise RuntimeError(message)

    @contextmanager
    def hold_characters(ids):
        if len(ids) != 2 or not all(value.isascii() and value.isalnum() for value in ids):
            raise RuntimeError("SDK did not return two character IDs")
        sleep_query = f"SELECT SLEEP(70) AS drop_lock_{secrets.token_hex(6)}"
        query = (f"START TRANSACTION; SELECT id FROM characters WHERE id IN ('{ids[0]}','{ids[1]}') "
                 f"ORDER BY id FOR UPDATE; {sleep_query}")
        with subprocess.Popen([*sql_client, query], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL):
            lock_id = await_value(lambda: sql(f"SELECT ID FROM information_schema.PROCESSLIST WHERE INFO='{sleep_query}'"),
                                  6, "MySQL did not acquire the two character locks")
            try:
                yield
            finally:
                sql(f"KILL CONNECTION {int(lock_id)}")

    with game_host(binary, native, directory, env, "drop-recovery", cluster=False, expose_process=True) as (origin, host):
        output_path = directory / "drop-sdk.log"
        with output_path.open("wb") as output, subprocess.Popen(
                ["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "drop-journal", origin],
                stdin=subprocess.PIPE, stdout=output, stderr=subprocess.STDOUT) as sdk:
            def signal(value):
                sdk.stdin.write((value + "\n").encode())
                sdk.stdin.flush()

            def marker(key):
                log = output_path.read_text(encoding="utf-8", errors="replace")
                if sdk.poll() is not None:
                    raise RuntimeError(f"SDK exited before the crash boundary.\n{log}")
                return next((line.split()[1:] for line in log.splitlines() if line.startswith(key + " ")), None)

            try:
                ids = await_value(lambda: marker("DROP_JOURNAL_SEATS"), 20, "SDK did not establish two UDP seats")
                with hold_characters(ids):
                    signal("fight")
                    # The INSERT's foreign-key checks must wait on our parent-row locks.
                    blocked_query = ("SELECT ID FROM information_schema.PROCESSLIST WHERE "
                                     "INFO LIKE 'INSERT INTO exploration_drops%'")
                    blocked = await_value(lambda: sql(blocked_query), 15, "No MySQL drop writer reached the locked characters")
                    started = time.monotonic()
                    signal("sql-blocked")
                    room, = await_value(lambda: marker("DROP_JOURNAL_CRASH"), 12,
                                        "SDK did not observe defeat and subsequent movement during the MySQL delay")
                    if not room.isascii() or not room.isalnum():
                        raise RuntimeError(f"Unexpected generated room ID: {room}")
                    if sql(f"SELECT COUNT(*) FROM exploration_drops WHERE room_id='{room}'") != "0":
                        raise RuntimeError("Drops were already committed before the host crash")
                    host.kill()
                    host.wait(timeout=6)
                    # Fence any orphaned SQL statement until its session has rolled back.
                    for ident in sql(blocked_query).splitlines():
                        sql(f"KILL CONNECTION {int(ident)}")
                    print(f"Blocked MySQL writer {blocked} for {time.monotonic()-started:.2f}s through host kill; "
                          f"room {room} had zero committed drops.")
                if sql(f"SELECT COUNT(*) FROM exploration_drops WHERE room_id='{room}'") != "0":
                    raise RuntimeError("An orphan SQL session materialized drops before recovery")
                with game_host(binary, native, directory, env, "drop-recovery", cluster=False) as restarted:
                    signal(restarted)
                    if sdk.wait(timeout=30) != 0:
                        raise RuntimeError("The SDK could not claim both rewards after process loss")
                    counts = sql(f"SELECT COUNT(*), COUNT(DISTINCT character_id), COUNT(claimed_at) "
                                 f"FROM exploration_drops WHERE room_id='{room}'")
                    if counts.split() != ["2", "2", "2"]:
                        raise RuntimeError(f"Unexpected recovered rows/beneficiaries/claimed counts: {counts}")
            finally:
                if sdk.poll() is None:
                    sdk.kill()
                print(output_path.read_text(encoding="utf-8", errors="replace"), flush=True)


def run_tests(mysql_bin: Path, packages: list[str], directory: Path, test_client: bool, cluster: bool, godot: Path | None,
              backup: bool, certified: bool, openssl: Path | None, soak: int = 0, drop_journal: bool = False) -> int:
    with temporary_mysql(mysql_bin, directory) as dsn:
        config = directory / "isolated.json"
        config.write_text(json.dumps({"format_version": 1, "host": {"record_directory": "journals"},
                                      "smtp": {"enabled": False}, "steam": {"enabled": False},
                                      "modes": {"farm": {"ticks_per_second": 30}}}), encoding="utf-8")
        env = dict(os.environ, ASTRA_TEST_MYSQL_DSN=dsn, ASTRA_MYSQL_DSN=dsn, ASTRA_CONFIG=str(config))
        native = SERVER / "out/bridge/Release/astra_native.dll"
        if native.is_file():
            env.setdefault("ASTRA_NATIVE_DLL", str(native))
        if test_client:
            if not native.is_file():
                raise RuntimeError("build astra_native.dll with server/scripts/setup.py to test the client")
            client = SERVER.parent / "client/network/Astra.Network.Tests"
            client_out = directory / "managed-client"
            subprocess.run(["dotnet", "build", client, "-c", "Release", "--nologo", "-o", client_out,
                            f"-p:AstraNativeDll={native}"],
                           check=True)
            env["ASTRA_CLIENT_TEST_DLL"] = str(client_out / "Astra.Network.Tests.dll")
        # Suites share the directory, outbox and test DSN. Do not let another
        # package's real host change their fixtures while a test is running.
        result = subprocess.run(["go", "test", "-p=1", "-count=1", *packages], cwd=SERVER, env=env).returncode
        if result == 0 and cluster:
            check_cluster(directory, native, env, godot, certified, openssl)
        if result == 0 and soak:
            check_expedition_soak(directory, native, env, soak)
        if result == 0 and drop_journal:
            check_drop_journal(mysql_bin, directory, native, env)
        if result == 0 and backup:
            check_backup_restore(mysql_bin, directory)
        return result


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mysql-bin", type=Path, default=DEFAULT_BIN)
    parser.add_argument("--client", action="store_true", help="also build and test the C# client")
    parser.add_argument("--cluster", action="store_true", help="also test the C# client across two game processes")
    parser.add_argument("--godot", type=Path, help="also run the Godot lobby against the two-process test")
    parser.add_argument("--backup", action="store_true", help="also verify backup and restore into a new test schema")
    parser.add_argument("--certified", action="store_true", help="also verify the signed GNS handshake across two hosts")
    parser.add_argument("--tls-openssl", type=Path, help="OpenSSL executable for the optional HTTPS certificate fixture")
    parser.add_argument("--expedition-soak", type=int, metavar="SECONDS", help="run the eight-player UDP expedition for at least 30 seconds")
    parser.add_argument("--drop-journal", action="store_true", help="block personal drop writes, kill the game process, and recover through real SDK sessions")
    parser.add_argument("packages", nargs="*", default=["./...", "github.com/kiroeko/astra-wanderer/server/platform/..."])
    args = parser.parse_args()
    if args.expedition_soak is not None and args.expedition_soak < 30:
        parser.error("--expedition-soak requires at least 30 seconds")
    try:
        with tempfile.TemporaryDirectory(prefix="astra-mysql-test-") as temporary:
            directory = Path(temporary)
            try:
                certified = args.certified or args.tls_openssl is not None
                cluster = args.cluster or args.godot is not None or certified
                godot = args.godot.resolve(strict=True) if args.godot is not None else None
                openssl = args.tls_openssl.resolve(strict=True) if args.tls_openssl is not None else None
                return run_tests(args.mysql_bin.resolve(), args.packages, directory, args.client or cluster or bool(args.expedition_soak) or args.drop_journal,
                                 cluster, godot, args.backup, certified, openssl, args.expedition_soak or 0, args.drop_journal)
            except (OSError, RuntimeError, subprocess.SubprocessError):
                log = directory / "mysql.log"
                if log.is_file():
                    print("\n".join(log.read_text(encoding="utf-8", errors="replace").splitlines()[-14:]), file=sys.stderr)
                raise
    except (OSError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"MySQL test setup failed: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
