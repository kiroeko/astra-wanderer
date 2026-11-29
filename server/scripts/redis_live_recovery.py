"""Supply an isolated Redis and verify the live projection across real hosts."""

from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, contextmanager
from dataclasses import dataclass, field
import secrets
import socket
import subprocess
import time
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from postgres_live_recovery import _LiveStream, tcp_gate


LIVE_CHANNEL = "astra:live:v1"
REDIS_POLLS = 'astra_live_polls_total{source="redis"}'
RECONCILE_POLLS = 'astra_live_polls_total{source="reconcile"}'
REDIS_CONNECTED = "astra_live_redis_connected"


@dataclass(frozen=True)
class RedisFixture:
    docker: list[str]
    container: str
    port: int
    password: str = field(repr=False)

    @property
    def url(self):
        return self.url_for(self.port)

    def url_for(self, port):
        return f"redis://:{self.password}@127.0.0.1:{port}/0"

    def command(self, *arguments):
        return subprocess.check_output([
            *self.docker, "exec", self.container, "redis-cli", "-e", "--raw", *arguments,
        ], text=True, encoding="utf-8", timeout=5).strip()

    def subscribers(self):
        channel, count = self.command("PUBSUB", "NUMSUB", LIVE_CHANNEL).splitlines()
        if channel != LIVE_CHANNEL:
            raise RuntimeError("Redis returned a different channel")
        return int(count)


@contextmanager
def temporary_redis(docker):
    name = f"astra-redis-test-{secrets.token_hex(6)}"
    password = secrets.token_hex(24)
    monitor = None
    try:
        subprocess.run([
            *docker, "run", "--detach", "--rm", "--name", name,
            "--publish", "127.0.0.1::6379",
            "--env", f"REDISCLI_AUTH={password}",
            "redis:8-bookworm", "redis-server", "--requirepass", password, "--save", "",
        ], stdout=subprocess.DEVNULL, check=True, timeout=120)
        # An active Docker command keeps WSL's published port alive.
        monitor = subprocess.Popen([*docker, "wait", name], stdout=subprocess.DEVNULL)
        published = subprocess.check_output([*docker, "port", name, "6379/tcp"], text=True, timeout=10).strip()
        host, port = published.rsplit(":", 1)
        if host != "127.0.0.1":
            raise RuntimeError("Expected Redis on a disposable loopback port.")
        fixture = RedisFixture(docker, name, int(port), password)

        def ready():
            if monitor.poll() is not None:
                raise RuntimeError("Temporary Redis stopped during startup.")
            try:
                with socket.create_connection((host, fixture.port), timeout=0.5):
                    return fixture.command("PING") == "PONG"
            except (OSError, subprocess.CalledProcessError):
                return False

        wait_for(ready, 15, "Temporary Redis did not become reachable.")
        yield fixture
    finally:
        subprocess.run([*docker, "stop", "--time", "3", name], capture_output=True, timeout=12)
        if monitor is not None:
            monitor.wait(timeout=8)


def wait_for(check, seconds, message):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        time.sleep(0.05)
    raise RuntimeError(message)


def metrics(origin, operator):
    query = Request(f"{origin}/metrics", headers={"Authorization": f"Bearer {operator}"})
    with urlopen(query, timeout=4) as response:
        counters = {}
        for line in response.read().decode("utf-8").splitlines():
            if line.startswith(("astra_live_", "astra_public_room_directory_cache_reads_total")):
                name, value = line.split()
                counters[name] = int(value)
    if not {REDIS_CONNECTED, REDIS_POLLS, RECONCILE_POLLS} <= counters.keys():
        raise RuntimeError(f"Missing live polling metrics: {counters}")
    return counters


def check_redis_live_recovery(redis, postgres, binary, native, directory, env, username, password, *,
                              start_host, request, create_player):
    from postgres_scenarios import host_config
    # Cut both application connections at once. Redis itself stays reachable by
    # the fixture for independent subscriber checks, and both PG pools stay open.
    with tcp_gate(redis.port) as gate:
        config = host_config(directory, "redis-proxy.json", redis={
            "url": redis.url_for(gate.server_address[1]), "public_room_directory": True})
        with start_host(binary, native, directory, env, "live-redis-writer", config=config) as writer:
            operator = request(writer, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
            watcher, watching_actor = create_player(writer, "redis-watcher")
            publisher, publishing_actor = create_player(writer, "redis-publisher")
            writer_id = publishing_actor["account_id"]
            request(writer, f"/v1/social/friends/{writer_id}/request", token=watcher, method="POST")
            request(writer, f"/v1/social/friends/{watching_actor['account_id']}/accept", token=publisher, method="POST")
            request(writer, f"/v1/presence/follows/{writer_id}", token=watcher, method="PUT")
            request(writer, "/v1/presence/status", {"text": "starting"}, publisher, "PUT")
            key = f"redis-{secrets.token_hex(8)}"
            room = request(writer, "/v1/rooms",
                           {"mode": "arena", "name": "Redis recovery", "labels": {"purpose": key}}, publisher)
            with start_host(binary, native, directory, env, "live-redis-observer", config=config) as observer:
                latest = _check_projections(redis, postgres, gate, writer, observer, operator, key, room["id"], watcher,
                                            publisher, writer_id, watching_actor["id"], publishing_actor["id"], request)
                gate.disconnect()
                with start_host(binary, native, directory, env, "live-redis-cold", config=config) as cold:
                    _check_cold_start(cold, operator, watcher, key, latest, room["id"], request)


def publish_config(origin, operator, key, step, request):
    result = request(origin, "/v1/admin/configs", {"key": key, "rollout_percent": 100, "value": {"step": step}},
                     operator, request_key=f"{key}-{step}")
    return result["id"]


def _check_cold_start(origin, operator, watcher, key, latest, room_id, request):
    before = metrics(origin, operator)
    if before[REDIS_CONNECTED] != 0:
        raise RuntimeError("The new host reported Redis connected through a closed gate.")
    rooms = request(origin, _public_rooms_path(key), token=watcher)
    if [room["id"] for room in rooms] != [room_id]:
        raise RuntimeError("The new host did not read the public directory from PostgreSQL while Redis was down.")
    with _LiveStream(origin, f"/v1/live/configs?key={key}", watcher) as stream:
        initial = stream.read("config")[1]
        if not initial["snapshot"] or initial["release"] is None or initial["release"]["id"] != latest:
            raise RuntimeError("The host starting without Redis did not load the durable config baseline.")
        committed = publish_config(origin, operator, key, 4, request)
        actual = stream.read("config")[1]
        if actual["snapshot"] or actual["release"] is None or actual["release"]["id"] != committed:
            raise RuntimeError("The host starting without Redis did not reconcile its own committed config.")
    after = metrics(origin, operator)
    if (after[REDIS_CONNECTED] != 0 or after[REDIS_POLLS] != before[REDIS_POLLS] or
            after[RECONCILE_POLLS] <= before[RECONCILE_POLLS]):
        raise RuntimeError(f"Cold start without Redis did not use PostgreSQL reconciliation: {before} -> {after}")
    print("A host starting during Redis outage became ready, read a baseline and streamed a new PostgreSQL commit.")


def _public_rooms_path(key):
    return "/v1/rooms?" + urlencode({"mode": "arena", "label.purpose": key, "public_only": "true"})


def _check_projections(redis, postgres, gate, writer, observer, operator, key, room_id, watcher, publisher,
                       writer_id, watcher_character, publisher_character, request):
    topic = f"config:{key}"
    config_path = f"/v1/live/configs?key={key}"
    rooms_path = "/v1/rooms/live?" + urlencode({"mode": "arena", "label.purpose": key})
    listing_path = f"/v1/rooms/{room_id}/listing"
    cache_hits = 'astra_public_room_directory_cache_reads_total{result="hit"}'
    cache_fallback = 'astra_public_room_directory_cache_reads_total{result="unavailable"}'

    def status():
        return metrics(observer, operator)

    def observe_full_reconciliation():
        initial_counter = status()[RECONCILE_POLLS]
        wait_for(lambda: status()[RECONCILE_POLLS] > initial_counter, 5, "No full live reconciliation observed.")

    def require_selective_poll(before, projection):
        def check():
            after = status()
            if after[RECONCILE_POLLS] != before[RECONCILE_POLLS]:
                raise RuntimeError(f"{projection} crossed a full reconciliation: {before} -> {after}")
            return after[REDIS_POLLS] > before[REDIS_POLLS]
        wait_for(check, 1, f"{projection} did not use the selective Redis path.")

    def revision():
        # The key is harness-generated lowercase ASCII and never from server/user input.
        result = postgres.exec("--tuples-only", "--no-align", "--command",
                               f"SELECT revision FROM live_topics WHERE topic = '{topic}'",
                               capture_output=True, text=True)
        return int(result.stdout.strip())

    def require_config(event, expected_id, value):
        release = event["release"]
        if (event["key"] != key or event["snapshot"] or release is None or
                release["id"] != expected_id or release["value"] != {"step": value}):
            raise RuntimeError(f"Expected the active PostgreSQL config {expected_id}: {event}")

    def require_room(stream, visible):
        _, delta = stream.read("rooms_patch")
        upsert = [room["id"] for room in delta.get("upsert", [])]
        if (upsert, delta.get("remove", [])) != (([room_id], []) if visible else ([], [room_id])):
            raise RuntimeError(f"Unexpected Redis room projection: {delta}")

    def require_presence(stream, text):
        delta = stream.read("presence_delta")[1]
        if {item["account_id"]: item.get("text") for item in delta.get("upsert", [])} != {writer_id: text} or delta.get("remove"):
            raise RuntimeError(f"Unexpected Redis presence projection: {delta}")

    def both_connected():
        return (redis.subscribers() == 2 and status()[REDIS_CONNECTED] == 1
                and metrics(writer, operator)[REDIS_CONNECTED] == 1)

    def read_public_directory(origin):
        rooms = request(origin, _public_rooms_path(key), token=watcher)
        if [room["id"] for room in rooms] != [room_id]:
            raise RuntimeError(f"Public directory lost its committed fixture: {rooms}")

    def require_shared_cache_hit():
        before = status().get(cache_hits, 0)

        def shared():
            read_public_directory(writer)
            read_public_directory(observer)
            return status().get(cache_hits, 0) > before

        wait_for(shared, 4, "The real hosts did not share a public room directory cache hit.")

    wait_for(both_connected, 7, "Both hosts must subscribe to the disposable Redis channel.")
    require_shared_cache_hit()
    with ExitStack() as streams:
        configs = streams.enter_context(_LiveStream(observer, config_path, watcher))
        lobby = streams.enter_context(_LiveStream(observer, rooms_path, watcher))
        presence = streams.enter_context(_LiveStream(observer, "/v1/presence/live", watcher))
        matching = streams.enter_context(_LiveStream(observer, "/v1/live", publisher))
        if configs.read("config")[1] != {"key": key, "release": None, "snapshot": True}:
            raise RuntimeError("A missing config did not open with an empty snapshot.")
        if [room["id"] for room in lobby.read("rooms_snapshot")[1]["rooms"]] != [room_id]:
            raise RuntimeError("The Redis-enabled lobby did not open with its committed room.")
        initial = presence.read("presence_snapshot")[1]["accounts"]
        if {item["account_id"]: item.get("text") for item in initial} != {writer_id: "starting"}:
            raise RuntimeError("The Redis-enabled presence baseline did not apply the follow scope.")
        matching.read("ready")

        # Cross an observed full poll first, then prove that the actual config
        # arrives by a selective Redis poll before the next full reconciliation.
        observe_full_reconciliation()
        before = status()
        started = time.monotonic()
        first = publish_config(writer, operator, key, 1, request)
        require_config(configs.read("config")[1], first, 1)
        healthy_time = time.monotonic() - started
        require_selective_poll(before, "Config")

        before = status()
        request(writer, listing_path, {"unlisted": True}, publisher, "PATCH")
        require_room(lobby, False)
        require_selective_poll(before, "Room lobby")

        before = status()
        request(writer, "/v1/presence/status", {"text": "redis online"}, publisher, "PUT")
        require_presence(presence, "redis online")
        require_selective_poll(before, "Presence")

        def enqueue(token, character):
            return request(writer, "/v1/matchmaking", {"mode": "arena", "character_id": character,
                                                       "region": key}, token)

        before = status()
        first_ticket = enqueue(publisher, publisher_character)
        if first_ticket["state"] != "queued":
            raise RuntimeError("The isolated matchmaking request was not queued.")
        _read_matchmaking(matching)
        require_selective_poll(before, "Queued matchmaking ticket")

        before = status()
        enqueue(watcher, watcher_character)
        _read_matchmaking(matching)
        require_selective_poll(before, "Matched ticket")
        queued = request(observer, "/v1/matchmaking/current", token=publisher)
        other = request(observer, "/v1/matchmaking/current", token=watcher)
        if (queued["state"] != "matched" or other["state"] != "matched" or
                queued["grant"]["room"]["id"] != other["grant"]["room"]["id"]):
            raise RuntimeError("Redis-enabled matchmaking projections did not resolve to one committed room.")
        first_revision = revision()

        closed = gate.disconnect()
        if closed < 2:
            raise RuntimeError("Redis fault did not sever both application connections.")
        try:
            wait_for(lambda: status()[REDIS_CONNECTED] == 0 and redis.subscribers() == 0,
                     6, "The real Redis application subscriptions survived the forced TCP cut.")
            request(observer, "/readyz")
            request(writer, "/readyz")
            offline_before = status()
            started = time.monotonic()
            second = publish_config(writer, operator, key, 2, request)
            request(writer, listing_path, {"unlisted": False}, publisher, "PATCH")
            request(writer, "/v1/presence/status", {"text": "redis offline"}, publisher, "PUT")
            read_public_directory(observer)
            if request(observer, f"/v1/configs/{key}", token=watcher)["id"] != second or revision() != first_revision + 1:
                raise RuntimeError("The app did not commit a new authoritative revision during Redis outage.")
            require_config(configs.read("config")[1], second, 2)
            require_room(lobby, True)
            require_presence(presence, "redis offline")
            fallback_time = time.monotonic() - started
            offline_after = status()
            if (offline_after[REDIS_POLLS] != offline_before[REDIS_POLLS] or
                    offline_after[RECONCILE_POLLS] <= offline_before[RECONCILE_POLLS] or
                    offline_after.get(cache_fallback, 0) <= offline_before.get(cache_fallback, 0)):
                raise RuntimeError(f"A Redis-disabled observer did not reconcile PostgreSQL: {offline_before} -> {offline_after}")
        finally:
            gate.reconnect()

        wait_for(both_connected, 8, "The original hosts did not re-subscribe to Redis.")
        require_shared_cache_hit()
        observe_full_reconciliation()
        before = status()
        # Re-deliver one real topic more than once. Without a new PG revision, the
        # already delivered release must stay absent from the observable SSE stream.
        with ThreadPoolExecutor(max_workers=1) as reader:
            pending = reader.submit(configs.read, "config")
            for _ in range(2):
                if redis.command("PUBLISH", LIVE_CHANNEL, topic) != "2":
                    raise RuntimeError("Duplicate topic hint did not reach both Redis subscribers.")
            try:
                wait_for(lambda: status()[REDIS_POLLS] > before[REDIS_POLLS], 3,
                         "The observer did not process the duplicate Redis topics.")
            except RuntimeError as error:
                raise RuntimeError(f"{error} Before {before}; after {status()}.") from error
            try:
                duplicate = pending.result(timeout=0.35)
            except TimeoutError:
                pass
            else:
                raise RuntimeError(f"Duplicate Redis hints emitted config state without a new revision: {duplicate}")
            if revision() != first_revision + 1:
                raise RuntimeError("A Redis hint modified the durable topic revision.")
            before = status()
            third = publish_config(writer, operator, key, 3, request)
            require_config(pending.result(timeout=4)[1], third, 3)
            require_selective_poll(before, "Config after Redis recovery")
        if revision() != first_revision + 2:
            raise RuntimeError("After re-subscription a config write did not advance the PostgreSQL authority exactly once.")
    print(f"Live Redis recovery: selective config wake in {healthy_time * 1000:.0f} ms, "
          f"offline PostgreSQL projections in {fallback_time * 1000:.0f} ms after cutting {closed} TCP connections. "
          "Verified public directory cache hits, PostgreSQL fallback, selective wakes and duplicate-hint suppression.")
    return third


def _read_matchmaking(stream):
    # The generic stream legitimately multiplexes room and inbox wakeups.
    for _ in range(8):
        kind, _ = stream.read("rooms", "notifications", "matchmaking")
        if kind == "matchmaking":
            return
    raise RuntimeError("No committed matchmaking change reached the observer stream.")
