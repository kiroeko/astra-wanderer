"""Test recovery of revision-backed subscriptions through a real PostgreSQL disconnect."""

from contextlib import ExitStack, contextmanager
import http.client
import json
import secrets
import select
import socket
import socketserver
import threading
import time
from urllib.error import HTTPError
from urllib.parse import parse_qsl, urlencode, urlsplit
from urllib.request import Request, urlopen


class _ForwardedConnection(socketserver.BaseRequestHandler):
    def handle(self):
        proxy = self.server
        with proxy.lock:
            if not proxy.online:
                proxy.rejected += 1
                return
        try:
            with socket.create_connection(proxy.upstream, timeout=1) as upstream:
                peers = (self.request, upstream)
                with proxy.lock:
                    if not proxy.online:
                        proxy.rejected += 1
                        return
                    proxy.connections.add(peers)
                try:
                    while True:
                        sources, _, _ = select.select(peers, (), (), 1)
                        for source in sources:
                            data = source.recv(65536)
                            if not data:
                                return
                            target = upstream if source is self.request else self.request
                            target.sendall(data)
                finally:
                    with proxy.lock:
                        proxy.connections.discard(peers)
        except OSError:
            # Dropping the actual TCP sockets is the intended fault.
            return


class _TCPGate(socketserver.ThreadingTCPServer):
    daemon_threads = True

    def __init__(self, upstream_port):
        super().__init__(("127.0.0.1", 0), _ForwardedConnection)
        self.upstream = ("127.0.0.1", upstream_port)
        self.lock = threading.Lock()
        self.connections = set()
        self.online = True
        self.rejected = 0

    def disconnect(self):
        with self.lock:
            self.online = False
            pairs = tuple(self.connections)
        for peers in pairs:
            for peer in peers:
                try:
                    peer.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass
        return len(pairs)

    def reconnect(self):
        with self.lock:
            self.online = True
            return self.rejected


@contextmanager
def tcp_gate(upstream_port):
    with _TCPGate(upstream_port) as gate:
        runner = threading.Thread(target=gate.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        runner.start()
        try:
            yield gate
        finally:
            gate.disconnect()
            gate.shutdown()
            runner.join(timeout=1)


@contextmanager
def _database_gate(dsn):
    target = urlsplit(dsn)
    if (target.scheme not in {"postgres", "postgresql"} or target.hostname != "127.0.0.1"
            or target.path != "/astra_test" or target.port is None or target.fragment
            or any(key in {"host", "hostaddr", "port", "service", "dbname"}
                   for key, _ in parse_qsl(target.query, keep_blank_values=True))):
        raise RuntimeError("the recovery fixture requires its disposable loopback PostgreSQL DSN")
    # Keep the original encoded credentials and connection options. Only the
    # host socket changes; both nodes must still use the same disposable database.
    userinfo, separator, _ = target.netloc.rpartition("@")
    with tcp_gate(target.port) as gate:
        authority = f"{userinfo}{separator}127.0.0.1:{gate.server_address[1]}"
        yield gate, target._replace(netloc=authority).geturl()


class _LiveStream:
    def __init__(self, origin, path, token, *, timeout=6):
        host = urlsplit(origin)
        self.connection = http.client.HTTPConnection(host.hostname, host.port, timeout=timeout)
        try:
            self.connection.request("GET", path, headers={
                "Authorization": f"Bearer {token}",
                "Accept": "text/event-stream",
                "Last-Event-ID": "1",
            })
            self.response = self.connection.getresponse()
            if self.response.status != 200 or self.response.getheader("Content-Type") != "text/event-stream":
                raise RuntimeError(f"live subscription returned HTTP {self.response.status}")
        except BaseException:
            self.connection.close()
            raise

    def __enter__(self):
        return self

    def __exit__(self, *error):
        self.close()

    def close(self):
        self.response.close()
        self.connection.close()

    def read(self, *events):
        kind, payload = None, None
        while True:
            line = self.response.readline()
            if not line:
                raise RuntimeError(f"live subscription ended while waiting for {events}")
            line = line.rstrip(b"\r\n")
            if line.startswith(b"event: "):
                kind = line[7:].decode("ascii")
            elif line.startswith(b"data: "):
                payload = json.loads(line[6:])
            elif not line and kind is not None:
                if kind not in events or payload is None:
                    raise RuntimeError(f"expected live event {events}, got {kind}: {payload}")
                return kind, payload


def _expect_status(request, origin, path, expected, token=None):
    try:
        request(origin, path, token=token)
    except HTTPError as error:
        if error.code == expected:
            return
        raise
    raise RuntimeError(f"expected HTTP {expected} from {path}")


def check_cross_host_live_recovery(binary, native, directory, env, *, start_host, request, create_player):
    from postgres_scenarios import host_config
    with _database_gate(env["ASTRA_TEST_POSTGRES_DSN"]) as (gate, proxy_dsn):
        with start_host(binary, native, directory, env, "live-db-writer") as writer:
            scrape_token = secrets.token_hex(32)
            config = host_config(directory, "live-db-observer.json", database={"dsn": proxy_dsn},
                                 metrics={"scrape_token": scrape_token})
            with start_host(binary, native, directory, env, "live-db-observer", config=config, expose_process=True) as (observer, process):
                _check_projections(gate, writer, observer, process, request, create_player, scrape_token)


def _check_local_metrics(origin, token, pid, database_up):
    scrape = Request(origin + "/metrics", headers={"Authorization": f"Bearer {token}"})
    with urlopen(scrape, timeout=4) as response:
        if response.status != 200 or response.headers.get_content_type() != "text/plain":
            raise RuntimeError("local metrics returned the wrong status or media type")
        lines = response.read().decode("utf-8").splitlines()
    required = {f"astra_process_id {pid}", f"astra_metrics_database_up {int(database_up)}"}
    if not required.issubset(lines) or not any(line.startswith('astra_postgres_pool_connections{state="open"} ') for line in lines):
        raise RuntimeError("local host and PostgreSQL pool metrics were not available through the expected database state")
    if any(line.startswith("astra_accounts ") for line in lines) != database_up:
        raise RuntimeError("the database account gauge was not gated on database availability")
    failed_ready = 'astra_http_requests_total{method="GET",route="/readyz",status="503"} '
    if not database_up and not any(line.startswith(failed_ready) and int(line[len(failed_ready):]) > 0 for line in lines):
        raise RuntimeError("the local HTTP route metrics did not include the failed readiness probe")


def _check_projections(gate, writer, observer, process, request, create_player, scrape_token):
    watcher, spectator = create_player(writer, "recovery-watcher")
    publisher, publisher_actor = create_player(writer, "recovery-publisher")
    unfollowed, unfollowed_actor = create_player(writer, "recovery-unfollowed")
    visible_id, removed_id = publisher_actor["account_id"], unfollowed_actor["account_id"]

    def status(token, text):
        request(writer, "/v1/presence/status", {"text": text}, token, "PUT")

    def friends(target, token):
        request(writer, f"/v1/social/friends/{target}/request", token=watcher, method="POST")
        request(writer, f"/v1/social/friends/{spectator['account_id']}/accept", token=token, method="POST")
        request(writer, f"/v1/presence/follows/{target}", token=watcher, method="PUT")

    friends(visible_id, publisher)
    friends(removed_id, unfollowed)
    status(publisher, "initial visible")
    status(unfollowed, "initial followed")
    purpose = "recover-" + secrets.token_hex(10)
    original = request(writer, "/v1/rooms", {"name": "Recovery arena", "mode": "arena", "labels": {"purpose": purpose}}, publisher)
    if original["node"]["api"] != writer:
        raise RuntimeError("the isolated observer must not own the recovery room")
    lobby_path = "/v1/rooms/live?" + urlencode({"mode": "arena", "label.purpose": purpose})
    presence_path = "/v1/presence/live"
    listing = f"/v1/rooms/{original['id']}/listing"

    def roster(value):
        return {account["account_id"]: account.get("text") for account in value}

    def require_room(value):
        if [room["id"] for room in value["rooms"]] != [original["id"]]:
            raise RuntimeError(f"wrong room lobby projection: {value}")

    with ExitStack() as streams:
        lobby = streams.enter_context(_LiveStream(observer, lobby_path, watcher))
        cancelled = streams.enter_context(_LiveStream(observer, lobby_path, watcher))
        presence = streams.enter_context(_LiveStream(observer, presence_path, watcher))
        require_room(lobby.read("rooms_snapshot")[1])
        require_room(cancelled.read("rooms_snapshot")[1])
        initial = roster(presence.read("presence_snapshot")[1]["accounts"])
        if initial != {visible_id: "initial visible", removed_id: "initial followed"}:
            raise RuntimeError(f"wrong presence baseline: {initial}")
        _expect_status(request, observer, lobby_path, 429, watcher)
        _check_local_metrics(observer, scrape_token, process.pid, True)

        disconnected = time.monotonic()
        closed = gate.disconnect()
        if closed == 0:
            raise RuntimeError("the SQL fault did not sever any established connections")
        try:
            _expect_status(request, observer, "/readyz", 503)
            _check_local_metrics(observer, scrape_token, process.pid, False)
            request(writer, "/readyz")
            cancelled.close()
            request(writer, listing, {"labels": {"purpose": "changed-during-fault"}}, publisher, "PATCH")
            request(writer, listing, {"unlisted": True}, publisher, "PATCH")
            status(publisher, "committed during fault")
            request(writer, f"/v1/presence/follows/{removed_id}", token=watcher, method="DELETE")
            status(unfollowed, "never reintroduce this target")
            # At least two 750 ms polling opportunities must occur while down.
            time.sleep(max(0, 2 - (time.monotonic() - disconnected)))
        finally:
            rejected = gate.reconnect()
        restored = time.monotonic()
        if rejected == 0 or process.poll() is not None or restored - disconnected >= 7:
            raise RuntimeError("expected a short database reconnect on the original observer process")

        kind, room_state = lobby.read("rooms_patch", "rooms_snapshot")
        if kind == "rooms_patch":
            removed = room_state.get("remove") == [original["id"]] and not room_state.get("upsert")
        else:
            removed = not room_state["rooms"]
        if not removed:
            raise RuntimeError(f"the surviving lobby did not reconcile the missed removal: {room_state}")
        delta = presence.read("presence_delta")[1]
        if roster(delta.get("upsert", [])) != {visible_id: "committed during fault"} or delta.get("remove") != [removed_id]:
            raise RuntimeError(f"presence did not recover the update and unfollow: {delta}")
        reconciled = time.monotonic()

        # The original account was at its connection limit. A successful fresh
        # stream while the two survivors remain open proves cancellation freed it.
        # Change the page size so this stream reads a fresh filter projection.
        with _LiveStream(observer, lobby_path + "&limit=1", watcher) as clean_lobby:
            if clean_lobby.read("rooms_snapshot")[1]["rooms"]:
                raise RuntimeError("a fresh lobby replayed visibility revoked during the failure")
            request(writer, listing, {"labels": {"purpose": purpose}, "unlisted": False}, publisher, "PATCH")
            for stream in (lobby, clean_lobby):
                kind, latest = stream.read("rooms_patch", "rooms_snapshot")
                require_room(latest if kind == "rooms_snapshot" else {"rooms": latest.get("upsert", [])})

        with _LiveStream(observer, presence_path, watcher) as clean_presence:
            if roster(clean_presence.read("presence_snapshot")[1]["accounts"]) != {visible_id: "committed during fault"}:
                raise RuntimeError("a new presence stream brought back an unfollowed account")
            projected = time.monotonic()
            status(unfollowed, "still unfollowed after reconnect")
            status(publisher, "committed after recovery")
            for stream in (presence, clean_presence):
                change = stream.read("presence_delta")[1]
                if roster(change.get("upsert", [])) != {visible_id: "committed after recovery"} or change.get("remove"):
                    raise RuntimeError(f"live presence restored an unsubscribed target: {change}")
        request(observer, "/readyz")
        _check_local_metrics(observer, scrape_token, process.pid, True)
        print(f"Live PostgreSQL recovery: cut {closed} pooled TCP connections for {restored-disconnected:.3f}s; "
              f"open streams reconciled in {(reconciled-restored)*1000:.0f}ms, fresh baselines in {(projected-restored)*1000:.0f}ms. "
              "Cancelled stream slot freed, unfollow remained in effect and local metrics stayed available.")
