"""Observe listing repair, lease fencing and replacement play through a surviving entry."""

from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import json
import secrets
import socket
import subprocess
import time
from urllib.error import HTTPError
from urllib.parse import urlencode

from postgres_fault_tests import await_value, psql
from postgres_live_recovery import _LiveStream


def check_host_failover(binary, native, directory, env, postgres, *, start_host, request, create_player):
    worker_id, survivor_id = "lease-worker", "lease-survivor"
    purpose = "lease-" + secrets.token_hex(8)
    public_request = {"name": "Lease recovery", "mode": "arena", "labels": {"purpose": purpose}}
    with start_host(binary, native, directory, env, worker_id, expose_process=True) as (worker, process):
        owner, first = create_player(worker, "lease-owner")
        peer, second = create_player(worker, "lease-peer")
        original = request(worker, "/v1/rooms", public_request, owner, request_key=purpose)
        private = request(worker, "/v1/rooms", dict(public_request, name="Hidden lease room", unlisted=True), owner)
        if original["node"]["api"] != worker or private["node"]["api"] != worker:
            raise RuntimeError("The killed host must own both test rooms.")

        with start_host(binary, native, directory, env, survivor_id) as entry:
            standby = request(entry, "/v1/rooms", {"mode": "arena", "name": "Placement guard", "unlisted": True}, peer)
            if standby["node"]["id"] != survivor_id:
                raise RuntimeError("The alternate room must belong to the surviving host.")
            if request(entry, "/v1/rooms", public_request, owner, request_key=purpose)["id"] != original["id"]:
                raise RuntimeError("Retrying a live request key did not return the authoritative original room.")

            def reserve(room, token, actor):
                return request(entry, f"/v1/rooms/{room}/reservations", {"character_id": actor["id"]}, token)

            filter_query = "?" + urlencode({"mode": "arena", "label.purpose": purpose})

            def public_ids():
                return [room["id"] for room in request(entry, "/v1/rooms" + filter_query, token=peer)]

            if public_ids() != [original["id"]]:
                raise RuntimeError("The HTTP directory exposed the private room or omitted the original public room.")
            grants = [reserve(original["id"], owner, first), reserve(original["id"], peer, second)]
            last_issued = time.monotonic()
            _require_grants(grants, original)
            characters = first["id"], second["id"]
            _assert_seats(postgres, original["id"], *characters)

            with _SDKClients(directory, env, grants, check_listing=True) as clients:
                await_value(clients.active, 10,
                            "No client observed both active authority actors on the original host.")
                _check_listing_recovery(postgres, clients, original["id"], characters, public_ids,
                                        lambda: reserve(standby["id"], owner, first))
                if psql(postgres, f"SELECT lease_until > clock_timestamp() FROM room_hosts WHERE id = '{worker_id}'") != "t":
                    raise RuntimeError("The process must have a live PostgreSQL lease when killed.")

                # Start the crash watcher from a new baseline after repair. A
                # temporary earlier removal is not the crash under test.
                with _LiveStream(entry, "/v1/rooms/live" + filter_query, peer, timeout=20) as lobby:
                    if [room["id"] for room in lobby.read("rooms_snapshot")[1]["rooms"]] != [original["id"]]:
                        raise RuntimeError("The live baseline did not separate public and private listings.")
                    with _watch_lobby_removal(lobby, original["id"], private["id"]) as removed:
                        crash = time.monotonic()
                        process.kill()
                        process.wait(timeout=5)
                        request(entry, "/readyz")
                        _expect(503, "host_unavailable", lambda: reserve(original["id"], owner, first))
                        _expect(409, "conflict", lambda: reserve(standby["id"], owner, first))
                        absent = await_value(lambda: _missing_room(request, entry, original["id"], peer),
                                             16, "The dead host still appeared after its natural lease deadline.")

                        replacement = request(entry, "/v1/rooms", public_request, owner, request_key=purpose)
                        if replacement["id"] == original["id"] or replacement["node"]["api"] != entry:
                            raise RuntimeError("The original request key did not create a fresh room on the surviving host.")
                        next_grants = [reserve(replacement["id"], owner, first), reserve(replacement["id"], peer, second)]
                        _require_grants(next_grants, replacement)
                        if {grant["ticket"] for grant in grants} & {grant["ticket"] for grant in next_grants}:
                            raise RuntimeError("The replacement reused an old UDP ticket.")
                        _expect(404, "not_found", lambda: reserve(original["id"], owner, first))
                        _expect(409, "conflict", lambda: reserve(standby["id"], owner, first))
                        _assert_seats(postgres, replacement["id"], first["id"], second["id"])
                        if public_ids() != [replacement["id"]]:
                            raise RuntimeError("The surviving entry still listed an expired room or hid its replacement.")
                        clients.send(next_grants)
                        if clients.process.wait(timeout=12) != 0:
                            raise RuntimeError("The SDK could not join both players to the replacement room.")
                        joined = time.monotonic()
                        no_longer_listed = removed.result(timeout=6)

            print(f"Host failover: last grant -> crash {(crash - last_issued) * 1000:.0f} ms; "
                  f"crash -> lease hidden {(absent - crash) * 1000:.0f} ms, "
                  f"live lobby removal {(no_longer_listed - crash) * 1000:.0f} ms, "
                  f"both players in a new UDP room {(joined - crash) * 1000:.0f} ms.")


def _check_listing_recovery(postgres, clients, room, characters, public_ids, claim_elsewhere):
    if not room.isascii() or not room.isalnum():
        raise RuntimeError("Unexpected generated room ID.")
    if psql(postgres, f"DELETE FROM room_listings WHERE room_id = '{room}' RETURNING room_id") != room:
        raise RuntimeError("The fixture did not remove the original public listing.")
    deleted = time.monotonic()
    clients.probe_listing()
    _assert_seats(postgres, room, *characters)
    _expect(409, "conflict", claim_elsewhere)
    await_value(lambda: clients.saw("HOST_FAILOVER_LISTING_ACTIVE"), 6,
                "Both original GNS sessions should advance snapshots after removing the listing.")
    await_value(lambda: public_ids() == [room], 8,
                "The surviving HTTP entry did not rediscover the original room after maintenance.")
    _assert_seats(postgres, room, *characters)
    print(f"Listing repair: same room and both authority seats after {(time.monotonic() - deleted) * 1000:.0f} ms.")


def _require_grants(grants, room):
    if any(grant["room"]["id"] != room["id"] or grant["room"]["node"] != room["node"] for grant in grants):
        raise RuntimeError("An admission grant advertised the wrong authoritative endpoint.")
    if len({grant["ticket"] for grant in grants}) != len(grants):
        raise RuntimeError("Different characters shared a UDP ticket.")


def _assert_seats(postgres, room, *characters):
    if not all(value.isascii() and value.isalnum() for value in (room, *characters)):
        raise RuntimeError("Unexpected generated room or character ID.")
    ids = ",".join(f"'{value}'" for value in characters)
    actual = psql(postgres, f"SELECT character_id, room_id FROM hosted_seats WHERE character_id IN ({ids}) ORDER BY character_id")
    expected = "\n".join(f"{value} {room}" for value in sorted(characters))
    if actual != expected:
        raise RuntimeError("Original characters do not each own exactly one authoritative seat in the expected room.")


def _expect(status, code, operation):
    try:
        operation()
    except HTTPError as error:
        with error:
            if error.code == status and json.load(error)["code"] == code:
                return
        raise RuntimeError(f"Expected HTTP {status}/{code}, got {error.code}.") from error
    raise RuntimeError(f"Expected HTTP {status}/{code}, but the request succeeded.")


def _missing_room(request, origin, room, token):
    try:
        request(origin, f"/v1/rooms/{room}", token=token)
    except HTTPError as error:
        with error:
            if error.code == 404 and json.load(error)["code"] == "not_found":
                return time.monotonic()
        raise
    return None


def _await_lobby_removal(lobby, room, private):
    present = {room}
    while room in present:
        kind, projection = lobby.read("rooms_snapshot", "rooms_patch")
        if kind == "rooms_snapshot":
            present = {item["id"] for item in projection["rooms"]}
        else:
            present.difference_update(projection.get("remove", []))
            present.update(item["id"] for item in projection.get("upsert", []))
        if private in present:
            raise RuntimeError("The public live room stream exposed the private room.")
    return time.monotonic()


@contextmanager
def _watch_lobby_removal(lobby, room, private):
    connection = lobby.connection.sock
    if connection is None:
        raise RuntimeError("Expected a persistent lobby connection.")
    with ThreadPoolExecutor(max_workers=1) as listener:
        removed = listener.submit(_await_lobby_removal, lobby, room, private)
        try:
            yield removed
        finally:
            if not removed.done():
                # Unblock the read even if a broken SSE stream emits keepalives indefinitely.
                try:
                    connection.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass


class _SDKClients:
    def __init__(self, directory, env, initial, *, check_listing=False):
        self.path = directory / "host-failover-sdk.log"
        fixture = "host-failover-listing" if check_listing else "host-failover"
        self.command = ["dotnet", env["ASTRA_CLIENT_TEST_DLL"], fixture]
        self.initial = initial

    def __enter__(self):
        with self.path.open("wb") as log:
            self.process = subprocess.Popen(self.command, stdin=subprocess.PIPE, stdout=log,
                                            stderr=subprocess.STDOUT, creationflags=subprocess.CREATE_NO_WINDOW)
        try:
            self.send(self.initial)
        except OSError:
            self.__exit__()
            raise
        return self

    def __exit__(self, *_):
        if self.process.poll() is None:
            self.process.kill()
            self.process.wait(timeout=5)
        self.process.stdin.close()
        print(self.path.read_text(encoding="utf-8", errors="replace"), end="", flush=True)

    def send(self, grants):
        self._send_line(json.dumps(grants))

    def probe_listing(self):
        self._send_line("listing-check")

    def _send_line(self, line):
        self.process.stdin.write((line + "\n").encode("ascii"))
        self.process.stdin.flush()

    def active(self):
        return self.saw("HOST_FAILOVER_ACTIVE")

    def saw(self, marker):
        if self.process.poll() is not None:
            raise RuntimeError("The SDK stopped before the crash boundary.")
        return marker + "\n" in self.path.read_text(encoding="utf-8", errors="replace")
