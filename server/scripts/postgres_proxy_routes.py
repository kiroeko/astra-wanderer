"""Exercise the public HTTP edge and independent GNS endpoints with Traefik."""

from contextlib import ExitStack, contextmanager
from dataclasses import dataclass
from http.client import HTTPConnection
import json
import secrets
import socket
import subprocess
import sys
import time
from urllib.error import URLError
from urllib.parse import urlencode, urlsplit

from postgres_fault_tests import await_value, psql
from postgres_host_failover import (
    _SDKClients, _assert_seats, _expect, _missing_room, _require_grants, _watch_lobby_removal,
)
from postgres_live_recovery import _LiveStream
from postgres_scenarios import SERVER, create_player, expect_http, game_host, host_config, provision_admin, request


@dataclass(frozen=True)
class _HostRoute:
    node: str
    http_bind: str
    public_api: str
    public_udp: str


@contextmanager
def _reserve_ports():
    with ExitStack() as stack:
        sockets = {}
        selected = set()
        for name in ("lobby", "worker", "survivor", "worker_http", "survivor_http", "worker_udp", "survivor_udp"):
            kind = socket.SOCK_DGRAM if name.endswith("_udp") else socket.SOCK_STREAM
            while True:
                reservation = stack.enter_context(socket.socket(socket.AF_INET, kind))
                reservation.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
                reservation.bind(("127.0.0.1", 0))
                if reservation.getsockname()[1] not in selected:
                    break
                reservation.close()
            selected.add(reservation.getsockname()[1])
            sockets[name] = reservation
        yield sockets


def _address(reservation):
    ip, port = reservation.getsockname()
    return f"{ip}:{port}"


def _write_proxy_config(work, binds, upstreams):
    dynamic = work / "routes.toml"
    static = work / "traefik.toml"
    static.write_text("\n".join([
        "[providers.file]",
        f"filename = {json.dumps(dynamic.as_posix())}",
        "watch = false",
        *[f'\n[entryPoints.{name}]\naddress = "{bind}"' for name, bind in binds.items()],
    ]) + "\n", encoding="utf-8")
    all_paths = "PathPrefix(`/`)"
    public_paths = all_paths + " && !PathPrefix(`/internal/`)"
    dynamic.write_text("\n".join([
        # Only readiness affects selection by the shared router. The pinned
        # origins keep routing to their live host during drain.
        *[f'''
[http.routers.{name}]
entryPoints = ["{name}"]
rule = "{public_paths if name == 'lobby' else all_paths}"
service = "{name}"
''' for name in binds],
        '''
[http.services.lobby.loadBalancer.healthCheck]
path = "/readyz"
interval = "500ms"
timeout = "350ms"
''',
        *[f'''
[[http.services.lobby.loadBalancer.servers]]
url = "http://{bind}"

[[http.services.{name}.loadBalancer.servers]]
url = "http://{bind}"
''' for name, bind in upstreams.items()],
    ]) + "\n", encoding="utf-8")
    return static


@contextmanager
def _traefik_proxy(binary, work, config, entrypoints):
    log = work / "traefik.log"
    with log.open("wb") as output:
        process = subprocess.Popen([binary, f"--configFile={config}"], cwd=work, stdout=output, stderr=output,
                                   creationflags=subprocess.CREATE_NO_WINDOW)
    try:
        def listening():
            if process.poll() is not None:
                raise RuntimeError(f"Traefik exited with status {process.returncode}.")
            try:
                for entrypoint in entrypoints:
                    with socket.create_connection(("127.0.0.1", int(entrypoint.rsplit(":", 1)[1])), timeout=0.2):
                        pass
                return True
            except OSError:
                return False

        await_value(listening, 8, "Not all Traefik entrypoints became reachable.")
        yield
    except BaseException:
        print(log.read_text(encoding="utf-8", errors="replace"), file=sys.stderr)
        raise
    finally:
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)


def check_proxy_routes(directory, native, env, postgres, traefik):
    work = directory / "proxy-acceptance"
    work.mkdir()
    binary = work / "astra-proxy.exe"
    subprocess.run(["go", "build", "-o", binary, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    subprocess.run([binary, "migrate", "-config", directory / "isolated.json"], cwd=work, env=env, check=True, timeout=20)
    username, password = "proxy-" + secrets.token_hex(8), secrets.token_hex(24)
    provision_admin(binary, directory, env, username, password, "Public proxy check")

    # Earlier scenarios may have terminated real Windows hosts without
    # releasing their leases. Isolate initial placement from those rows.
    await_value(lambda: psql(postgres, """SELECT NOT EXISTS (
        SELECT 1 FROM room_hosts WHERE role <> 'matchmaker' AND accepts_rooms
        AND 'arena' = ANY(mode_keys) AND lease_until > statement_timestamp()
    )""") == "t", 17, "An earlier room host still owns an arena placement lease.")

    with _reserve_ports() as ports:
        proxy_binds = {name: _address(ports[name]) for name in ("lobby", "worker", "survivor")}
        routes = {
            name: _HostRoute(f"proxy-{name}", _address(ports[f"{name}_http"]),
                             "http://" + proxy_binds[name], _address(ports[f"{name}_udp"]))
            for name in ("worker", "survivor")
        }
        proxy_config = _write_proxy_config(work, proxy_binds, {name: route.http_bind for name, route in routes.items()})

        @contextmanager
        def launch(name):
            route = routes[name]
            config = host_config(directory, f"proxy-acceptance/{name}.json",
                                 host={"public_api": route.public_api, "public_udp": route.public_udp,
                                       "trusted_proxy_cidrs": ["127.0.0.1/32"]},
                                 gameplay={"enabled_modes": ["arena"]}, modes={})
            ports[f"{name}_http"].close()
            ports[f"{name}_udp"].close()
            with game_host(binary, native, work, env, route.node, config=config, expose_process=True,
                           http_bind=route.http_bind, udp_bind=route.public_udp,
                           ready_origin="http://" + route.http_bind) as (origin, process):
                if origin != route.public_api:
                    raise RuntimeError("A host advertised an origin outside its fixed proxy entrypoint.")
                await_value(lambda: _is_ready(origin), 6, "The fixed public node origin never reached the host.")
                yield process

        for name in proxy_binds:
            ports[name].close()
        shared = "http://" + proxy_binds["lobby"]
        with _traefik_proxy(traefik, work, proxy_config, proxy_binds.values()):
            with launch("worker") as process:
                await_value(lambda: all(_is_ready(shared) for _ in range(4)), 6,
                            "The shared readiness pool did not settle on the first worker.")
                actors = tuple(create_player(shared, "Proxy-" + secrets.token_hex(6)) for _ in range(2))
                admin = request(shared, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
                fixture = _create_worker_rooms(shared, actors[0][0], routes["worker"])
                with launch("survivor"):
                    _exercise_proxy(work, env, postgres, shared, routes["worker"], routes["survivor"],
                                    process, actors, admin, fixture)


def _is_ready(origin):
    try:
        return request(origin, "/readyz") == {"status": "ready"}
    except (URLError, TimeoutError):
        return False


def _create_worker_rooms(origin, owner, worker):
    request_key = "proxy-room-" + secrets.token_hex(8)
    original_request = {"name": "Proxy authority test", "mode": "arena", "labels": {"purpose": request_key}}
    original = request(origin, "/v1/rooms", original_request, owner, request_key=request_key)
    offer_label = "proxy-drain-" + secrets.token_hex(8)
    offer_request = {"name": "Proxy open room", "mode": "arena", "labels": {"purpose": offer_label}}
    offer = request(origin, "/v1/rooms", offer_request, owner)
    private = request(origin, "/v1/rooms", dict(offer_request, name="Proxy private room", unlisted=True), owner)
    for room in (original, offer, private):
        _require_route(room["node"], worker)
    return original, offer, private, original_request, request_key, offer_label


def _require_route(node, route):
    if (node["id"], node["api"], node["udp"]) != (route.node, route.public_api, route.public_udp):
        raise RuntimeError("A request or ticket used a private HTTP bind or the wrong authority's UDP address.")


def _pool_node(origin, operator):
    return request(origin, "/v1/admin/host/config", token=operator)["node"]["id"]


def _sse_snapshot(lobby, expected_ids):
    _, snapshot = lobby.read("rooms_snapshot")
    if [item["id"] for item in snapshot["rooms"]] != expected_ids:
        raise RuntimeError("The public SSE snapshot does not match its expected room listing.")


def _sse_replacement(lobby, replacement):
    connection = lobby.connection.sock
    if connection is None:
        raise RuntimeError("Expected the original SSE connection to remain open.")
    connection.settimeout(7)  # Shorter than Astra's 12s SSE keepalive interval.
    kind, projection = lobby.read("rooms_snapshot", "rooms_patch")
    rooms = projection["rooms"] if kind == "rooms_snapshot" else projection.get("upsert", [])
    if [room["id"] for room in rooms] != [replacement]:
        raise RuntimeError("The original public lobby connection did not show the replacement room.")
    return time.monotonic()


def _exercise_proxy(work, env, postgres, shared, worker, survivor, process, actors, operator, fixture):
    original, offer, private, original_request, request_key, offer_label = fixture
    (owner, first), (peer, second) = actors
    initial_backends = set()

    def both_ready():
        initial_backends.add(_pool_node(shared, operator))
        return initial_backends == {worker.node, survivor.node}

    await_value(both_ready, 6, "The shared HTTP router did not send requests to both ready workers.")
    for route in (worker, survivor):
        report = request(route.public_api, "/v1/admin/host/config", token=operator)
        _require_route(report["node"], route)
        if report["http"]["bind"] != route.http_bind or report["udp_bind"] != route.public_udp:
            raise RuntimeError("The proxy and the native listeners were not using the expected independent binds.")
    if request(survivor.public_api, "/v1/rooms", original_request, owner, request_key=request_key)["id"] != original["id"]:
        raise RuntimeError("A repeat create request crossing the public routers changed the authoritative room.")

    def reserve(entry, room, actor):
        token, character = actor
        return request(entry, f"/v1/rooms/{room}/reservations", {"character_id": character["id"]}, token)

    # Both reservations enter B's public listener and must be forwarded
    # through A's fixed public origin to reach the room.
    initial = [reserve(survivor.public_api, original["id"], actor) for actor in actors]
    _require_grants(initial, original)
    _assert_seats(postgres, original["id"], first["id"], second["id"])

    open_rooms = "?" + urlencode({"mode": "arena", "label.purpose": offer_label, "min_seats": 1})
    with _LiveStream(survivor.public_api, "/v1/rooms/live" + open_rooms, peer, timeout=10) as lobby:
        _sse_snapshot(lobby, [offer["id"]])
        with _watch_lobby_removal(lobby, offer["id"], private["id"]) as removed:
            draining = time.monotonic()
            request(survivor.public_api, "/v1/admin/node/drain?" + urlencode({"node": worker.node}),
                    token=operator, method="POST")
            request(worker.public_api, "/healthz")
            expect_http(503, lambda: request(worker.public_api, "/readyz"))
            await_value(lambda: all(_pool_node(shared, operator) == survivor.node for _ in range(6)),
                        6, "The shared readiness pool kept routing requests to the draining host.")
            ready_moved = time.monotonic()
            no_open_room = removed.result(timeout=8)
    if request(shared, "/v1/rooms" + open_rooms, token=peer):
        raise RuntimeError("Shared room discovery advertised a draining or private room as available.")
    _expect(409, "room_locked", lambda: reserve(survivor.public_api, offer["id"], actors[0]))

    active_rooms = "?" + urlencode({"mode": "arena", "label.purpose": request_key})
    with _LiveStream(shared, "/v1/rooms/live" + active_rooms, peer, timeout=19) as lobby:
        _sse_snapshot(lobby, [original["id"]])
        with _SDKClients(work, env, initial) as clients:
            await_value(clients.active, 10, "Tickets issued before draining could not reach their original GNS authority.")
            if psql(postgres, "SELECT lease_until > clock_timestamp() FROM room_hosts WHERE id = 'proxy-worker'") != "t":
                raise RuntimeError("The original worker's lease must still be live at the crash.")
            with _watch_lobby_removal(lobby, original["id"], private["id"]) as removed:
                crash = time.monotonic()
                process.kill()
                process.wait(timeout=5)
                if not _is_ready(shared) or _pool_node(shared, operator) != survivor.node:
                    raise RuntimeError("The shared public entrypoint lost its surviving host after the hard crash.")
                # The fixed worker router has lost its upstream while the
                # shared router still works through the survivor.
                expect_http(502, lambda: request(worker.public_api, "/healthz"))
                expect_http(502, lambda: reserve(shared, original["id"], actors[0]))
                absent = await_value(lambda: _missing_room(request, shared, original["id"], peer),
                                     16, "The shared route did not hide the crashed room after lease expiration.")
                removed_at = removed.result(timeout=6)
            replacement = request(shared, "/v1/rooms", original_request, owner, request_key=request_key)
            if replacement["id"] == original["id"]:
                raise RuntimeError("Recovery reused the expired room ID.")
            _require_route(replacement["node"], survivor)
            replaced_at = _sse_replacement(lobby, replacement["id"])
            with _LiveStream(shared, "/v1/rooms/live" + active_rooms, peer) as new_lobby:
                _sse_snapshot(new_lobby, [replacement["id"]])
            _expect(404, "not_found", lambda: reserve(shared, original["id"], actors[0]))
            recovered = [reserve(shared, replacement["id"], actor) for actor in actors]
            _require_grants(recovered, replacement)
            if {grant["ticket"] for grant in initial} & {grant["ticket"] for grant in recovered}:
                raise RuntimeError("The replacement room reused an old UDP ticket.")
            _assert_seats(postgres, replacement["id"], first["id"], second["id"])
            clients.send(recovered)
            if clients.process.wait(timeout=12) != 0:
                raise RuntimeError("The SDK failed to reject the old ticket or join the two seats to the new authority.")
            joined = time.monotonic()

    _require_proxy_auth_budgets(shared)
    print(f"Traefik public routes: drain to shared readiness exclusion {ready_moved-draining:.3f}s, "
          f"open-room SSE removal {no_open_room-draining:.3f}s. Crash to shared expired-room lookup "
          f"{absent-crash:.3f}s, SSE removal {removed_at-crash:.3f}s, SSE replacement {replaced_at-crash:.3f}s, "
          f"and two players active on the replacement's advertised UDP endpoint {joined-crash:.3f}s.")


def _require_proxy_auth_budgets(origin):
    entry = urlsplit(origin)

    def status(source, forwarded=None):
        connection = HTTPConnection(entry.hostname, entry.port, timeout=3, source_address=(source, 0))
        headers = {"Content-Type": "application/json"}
        if forwarded is not None:
            headers["X-Forwarded-For"] = forwarded
        try:
            connection.request("POST", "/v1/sessions", b"{", headers)
            with connection.getresponse() as response:
                response.read()
                return response.status
        finally:
            connection.close()

    if any(status("127.0.0.2") != 400 for _ in range(30)) or (
        status("127.0.0.2", "127.0.0.3") != 429 or status("127.0.0.3") != 400
    ):
        raise RuntimeError("Authentication failed to isolate two clients behind the proxy or accepted a forged address.")
