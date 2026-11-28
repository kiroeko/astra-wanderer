"""Verify matchmaking-only and room-only process roles with live PostgreSQL and GNS."""

from dataclasses import dataclass
import json
from pathlib import Path
import secrets
import socket
import subprocess
import time
from urllib.parse import urlencode

from postgres_fault_tests import await_value, psql
from postgres_scenarios import SERVER, create_player, expect_http, game_host, host_config, provision_admin, request


def check_match_roles(directory: Path, native: Path, env: dict[str, str], postgres) -> None:
    binary = directory / "match-roles.exe"
    subprocess.run(["go", "build", "-o", binary, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    subprocess.run([binary, "migrate", "-config", directory / "isolated.json"], cwd=directory, env=env, check=True, timeout=20)
    username = f"match-roles-{secrets.token_hex(8)}"
    password = secrets.token_hex(24)
    provision_admin(binary, directory, env, username, password, "Match role check")

    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as occupied_udp:
        occupied_udp.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
        occupied_udp.bind(("127.0.0.1", 0))
        ignored_udp = f"127.0.0.1:{occupied_udp.getsockname()[1]}"
        matcher_config = _role_config(directory, "matchmaker", udp=ignored_udp, dll="missing-astra-native.dll")
        _check_room_worker_supply(binary, native, directory, env, matcher_config, postgres, username, password)
        east_config = _role_config(directory, "room", region="roles-east")
        west_config = _role_config(directory, "room", region="roles-west")
        with game_host(binary, native, directory, env, "roles-east", config=east_config) as east:
            with game_host(binary, native, directory, env, "roles-west", config=west_config) as west:
                operator = request(east, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
                _exercise_roles(binary, directory, env, matcher_config, postgres, east, west, operator)


def _role_config(directory, role, *, region=None, **host_settings):
    host = {"role": role, "cluster": True, **host_settings}
    if region is not None:
        host["placement"] = {"region": region}
    return host_config(directory, f"match-role-{region or role}.json", host=host,
                       matchmaking_confirmation_seconds={"arena": 30})


@dataclass(frozen=True)
class _ConfirmedPair:
    players: tuple
    tickets: list
    proposals: list

    @property
    def batch(self):
        return self.proposals[0]["confirmation"]["id"]


def _check_room_worker_supply(binary, native, directory, env, matcher_config, postgres, username, password):
    matcher_node, farm_node, drained_node, fresh_node = (
        "roles-supply-matcher", "roles-supply-farm", "roles-supply-drained", "roles-supply-arena",
    )
    region = "roles-supply"
    drained_config = _role_config(directory, "room", region=drained_node)
    fresh_config = host_config(directory, "match-role-arena-only.json",
                               host={"role": "room", "cluster": True, "placement": {"region": region}},
                               gameplay={"enabled_modes": ["arena"]}, modes={},
                               matchmaking_confirmation_seconds={"arena": 30})
    farm_config = host_config(directory, "match-role-farm-only.json", host={"role": "room", "cluster": True},
                              gameplay={"enabled_modes": ["farm"]}, matchmaking_confirmation_seconds={})

    with (
        game_host(binary, None, directory, env, matcher_node, config=matcher_config) as matcher,
        game_host(binary, native, directory, env, farm_node, config=farm_config) as farm,
        game_host(binary, native, directory, env, drained_node, config=drained_config) as drained,
    ):
        operator = request(matcher, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
        request(matcher, "/v1/admin/node/drain?" + urlencode({"node": drained_node}), token=operator, method="POST")
        _require_matcher(matcher, matcher, matcher_node, operator, workers=(farm_node, drained_node))
        placement = request(matcher, "/v1/admin/host/placement", token=operator)
        hosts = {host["node"]["id"]: host for host in placement["hosts"]}
        if hosts[farm_node]["modes"] != ["farm"] or hosts[farm_node]["draining"] or (
            "arena" not in hosts[drained_node]["modes"] or not hosts[drained_node]["draining"]
        ):
            raise RuntimeError("Expected a live farm-only worker and a draining arena worker.")
        request(matcher, "/readyz")
        request(farm, "/readyz")
        request(drained, "/healthz")
        expect_http(503, lambda: request(drained, "/readyz"))
        # Other scenarios can run first and leave live leases behind when their
        # Windows processes are terminated. Wait for the actual placement gate.
        await_value(lambda: psql(postgres, """SELECT NOT EXISTS (
            SELECT 1 FROM room_hosts h
            WHERE h.role <> 'matchmaker' AND h.lease_until > statement_timestamp()
              AND 'arena' = ANY(h.mode_keys) AND h.accepts_rooms AND NOT h.placement_paused AND NOT h.load_high
              AND h.connections < h.max_connections
              AND (SELECT COUNT(*) FROM hosted_rooms r WHERE r.host_id = h.id) < h.max_rooms
            )""") == "t", 17, "An eligible arena lease remained before the room supply outage.")

        origins = (matcher, farm)
        pairs = []
        for _ in range(3):
            players = tuple(create_player(matcher, "Supply-" + secrets.token_hex(6)) for _ in origins)
            tickets = [_enqueue(matcher, player, region) for player in players]
            proposals = _wait_for_proposals(origins, players, tickets)
            for origin, player, proposal in zip(origins, players, proposals):
                _accept(origin, player, proposal)
            pairs.append(_ConfirmedPair(players, tickets, proposals))
        if len({pair.batch for pair in pairs}) != len(pairs):
            raise RuntimeError("The outage must exercise distinct confirmed batches in the same mode.")

        waiting_since = time.monotonic()
        pending = _read_worker_supply(postgres, pairs)
        _require_supply_pending(pairs, pending)
        baseline = {ticket["id"]: ticket for ticket in pending["tickets"]}

        def observed_retry():
            snapshot = _read_worker_supply(postgres, pairs)
            _require_supply_pending(pairs, snapshot)
            return all(current["retry_at"] > baseline[current["id"]]["retry_at"] for current in snapshot["tickets"])

        await_value(observed_retry, 12, "The matchmaker did not durably retry every batch without a room worker.")
        for pair in pairs:
            for current, player, ticket, proposal in zip(origins, pair.players, pair.tickets, pair.proposals):
                for status in (_match_status(current, player), _enqueue(matcher, player, region),
                               _accept(current, player, proposal)):
                    if (status["id"], status["state"], status["expires_at"], status.get("grant")) != (
                        ticket["id"], "queued", ticket["expires_at"], None
                    ):
                        raise RuntimeError("An in-flight replay changed a pending ticket or returned a grant.")
        durable = _read_worker_supply(postgres, pairs)
        _require_supply_pending(pairs, durable)
        if any((ticket["created_at"], ticket["expires_at"]) !=
               (baseline[ticket["id"]]["created_at"], baseline[ticket["id"]]["expires_at"])
               for ticket in durable["tickets"]):
            raise RuntimeError("Retries changed a pending ticket's creation time or expiration.")
        missing_seconds = time.monotonic() - waiting_since

        started = time.monotonic()
        with game_host(binary, native, directory, env, fresh_node, config=fresh_config) as fresh:
            ready = time.monotonic()
            grants_by_batch = {}
            observed = []
            for pair in pairs:
                grants = _wait_for_grants(origins, pair.players, pair.tickets, fresh, fresh_node, postgres)
                grants_by_batch[pair.batch] = grants
                observed.append(time.monotonic() - ready)
            _require_supply_recovered(postgres, pairs, baseline, grants_by_batch, fresh_node)
            for pair in pairs:
                grants = grants_by_batch[pair.batch]
                for current, player, ticket, proposal, grant in zip(
                    origins, pair.players, pair.tickets, pair.proposals, grants
                ):
                    for replay in (_enqueue(matcher, player, region), _accept(current, player, proposal)):
                        if (replay["id"], replay["state"], replay.get("grant")) != (ticket["id"], "matched", grant):
                            raise RuntimeError("Replaying a recovered match changed its original grant.")
                _play_grants(env, grants)
            # The existing role scenario starts next. Fence this fixture's
            # worker immediately even if process teardown leaves a live lease.
            request(matcher, "/v1/admin/node/drain?" + urlencode({"node": fresh_node}), token=operator, method="POST")
        print(f"Room worker supply: {len(pairs)} confirmed arena batches waited {missing_seconds:.3f}s without a "
              f"destination. The new worker became ready in {ready-started:.3f}s. All grants were visible by "
              f"{max(observed):.3f}s after readiness, and both GNS players entered each original batch's room.")


def _read_worker_supply(postgres, pairs):
    tickets = [ticket["id"] for pair in pairs for ticket in pair.tickets]
    characters = [player[1]["id"] for pair in pairs for player in pair.players]
    if not all(value.isascii() and value.isalnum() for value in (*tickets, *characters)):
        raise RuntimeError("Expected generated ticket and character IDs from the test cluster.")
    ticket_ids = ", ".join(f"'{value}'" for value in tickets)
    character_ids = ", ".join(f"'{value}'" for value in characters)
    return json.loads(psql(postgres, f"""WITH members AS (
        SELECT account_id, ticket_id, confirmed_at FROM match_ticket_members WHERE ticket_id IN ({ticket_ids})
    )
    SELECT json_build_object(
        'tickets', COALESCE((SELECT json_agg(json_build_object(
            'id', t.id, 'batch', t.batch_id, 'state', t.match_state, 'created_at', t.created_at, 'expires_at', t.expires_at,
            'retry_at', EXTRACT(EPOCH FROM t.retry_at), 'grants', COALESCE(jsonb_array_length(t.payload->'grants'), 0),
            'votes', (SELECT COUNT(*) FROM members m WHERE m.ticket_id = t.id AND m.confirmed_at IS NOT NULL)
        )) FROM match_tickets t WHERE t.id IN ({ticket_ids})), '[]'::json),
        'rooms', COALESCE((SELECT json_agg(json_build_object(
            'id', r.id, 'host', r.host_id, 'mode', r.mode_key, 'request_id', r.request_id, 'unlisted', r.unlisted
        )) FROM hosted_rooms r WHERE r.owner_id IN (SELECT account_id FROM members)), '[]'::json),
        'seats', (SELECT COUNT(*) FROM hosted_seats WHERE character_id IN ({character_ids}))
    )"""))


def _require_supply_pending(pairs, snapshot):
    expected = {ticket["id"]: (pair.batch, "allocating", 1, 0) for pair in pairs for ticket in pair.tickets}
    actual = {t["id"]: (t["batch"], t["state"], t["votes"], t["grants"]) for t in snapshot["tickets"]}
    if actual != expected or snapshot["rooms"] or snapshot["seats"]:
        raise RuntimeError("Without an eligible worker, all original batches should retain their votes and have no room or seat.")


def _require_supply_recovered(postgres, pairs, baseline, grants_by_batch, node):
    snapshot = _read_worker_supply(postgres, pairs)
    tickets = {t["id"]: (t["batch"], t["state"], t["votes"], t["grants"], t["created_at"]) for t in snapshot["tickets"]}
    expected = {ticket["id"]: (pair.batch, "matched", 1, 1, baseline[ticket["id"]]["created_at"])
                for pair in pairs for ticket in pair.tickets}
    rooms = {(r["id"], r["host"], r["mode"], r["request_id"], r["unlisted"]) for r in snapshot["rooms"]}
    expected_rooms = {(grants[0]["room"]["id"], node, "arena", f"match-{batch}", True)
                      for batch, grants in grants_by_batch.items()}
    if tickets != expected or rooms != expected_rooms or snapshot["seats"] != len(expected):
        raise RuntimeError("Restored supply did not produce one private room and two seats for each original batch.")


def _exercise_roles(binary, directory, env, matcher_config, postgres, east, west, operator):
    def player(origin):
        return create_player(origin, "Role-" + secrets.token_hex(6))

    first = (player(east), player(west))
    queued = [_enqueue(origin, actor, "roles-east") for origin, actor in zip((east, west), first)]
    _require_queued((west, east), first, queued)
    _require_ticket_state(postgres, queued, "queued")
    _require_worker(east, west, "roles-west", operator)
    _require_worker(west, east, "roles-east", operator)

    with game_host(binary, None, directory, env, "roles-matcher", config=matcher_config, expose_process=True) as (matcher, process):
        _require_matcher(east, matcher, "roles-matcher", operator)
        proposal = _wait_for_proposals((matcher, west), first, queued)
        _accept(east, first[0], proposal[0])
        _accept(west, first[1], proposal[1])
        completed = _wait_for_grants((matcher, west), first, queued, east, "roles-east", postgres)

        second = (player(west), player(east))
        pending = _enqueue(matcher, second[0], "roles-west")
        if pending["state"] != "queued":
            raise RuntimeError("An incomplete pair did not remain queued on the matchmaking process.")
        remaining = [pending, _enqueue(east, second[1], "roles-west")]
        interrupted = _wait_for_proposals((west, matcher), second, remaining)
        accepted = _accept(west, second[0], interrupted[0])
        if accepted["state"] != "confirming" or not accepted["confirmation"]["confirmed"]:
            raise RuntimeError("The room worker did not durably record its player's vote.")
        process.kill()
        process.wait(timeout=5)

    request(east, "/readyz")
    request(west, "/readyz")
    if _accept(east, second[1], interrupted[1])["state"] != "queued":
        raise RuntimeError("A room worker assigned the match after its last confirmation without a matcher.")
    _require_ticket_state(postgres, remaining, "allocating", interrupted[0]["confirmation"]["id"])
    if [_match_status(origin, member)["grant"] for origin, member in zip((west, east), first)] != completed:
        raise RuntimeError("Completed grants changed when only the matching process stopped.")
    _play_grants(env, completed)

    _require_queued((east, west), second, remaining)
    with game_host(binary, None, directory, env, "roles-matcher-next", config=matcher_config) as successor:
        _require_matcher(west, successor, "roles-matcher-next", operator)
        grants = _wait_for_grants((west, successor), second, remaining, west, "roles-west", postgres)
        _play_grants(env, grants)
        active = {node["id"]: node["role"] for node in _operator_nodes(east, operator)}
        if active.get("roles-matcher-next") != "matchmaker" or any(
            active.get(node) != "room" for node in ("roles-east", "roles-west")
        ):
            raise RuntimeError("The shared operator directory did not discover the surviving workers and replacement matcher.")
        await_value(lambda: all(node["id"] != "roles-matcher" for node in _operator_nodes(east, operator)),
                    15, "The expired matching process stayed visible in the operator directory.")
    print("Two room workers kept eligible tickets queued without a matcher. "
          "Two native players joined each placed room, and the replacement matcher completed the confirmed batch.")


def _operator_nodes(origin, operator):
    return request(origin, "/v1/admin/host/config/nodes", token=operator)


def _host_config(entry, node, operator):
    return request(entry, "/v1/admin/host/config?" + urlencode({"node": node}), token=operator)


def _require_worker(entry, worker, node, operator):
    config = _host_config(entry, node, operator)
    report = config["node"]
    if (report["id"], report["api"], report["role"]) != (node, worker, "room") or not report["udp"]:
        raise RuntimeError("The room worker's remotely inspected role or UDP address is wrong.")
    if config.get("udp_bind") != report["udp"] or not config.get("network"):
        raise RuntimeError("The room worker did not report active transport configuration.")


def _require_matcher(entry, address, node, operator, workers=("roles-east", "roles-west")):
    config = _host_config(entry, node, operator)
    report = config["node"]
    if (report["id"], report["api"], report["role"]) != (node, address, "matchmaker"):
        raise RuntimeError("The shared host configuration did not resolve the HTTP-only matchmaking process.")
    if report.get("udp") or config.get("udp_bind") or config.get("network") or config["features"]["effect_journal"]:
        raise RuntimeError("A matchmaking process advertised simulation or transport resources.")
    resource_view = request(entry, "/v1/admin/host/resources?" + urlencode({"node": node}), token=operator)
    if resource_view["node"]["role"] != "matchmaker" or resource_view["transport_connections"] != 0:
        raise RuntimeError("The matchmaker's operator resource report claimed active UDP connections.")
    placement = request(entry, "/v1/admin/host/placement", token=operator)
    advertised = {host["node"]["id"] for host in placement["hosts"]}
    if not set(workers) <= advertised or node in advertised:
        raise RuntimeError("The matchmaker was offered room placement or a live room host was hidden.")


def _enqueue(origin, player, region):
    token, character = player
    return request(origin, "/v1/matchmaking", {"mode": "arena", "character_id": character["id"], "region": region}, token)


def _match_status(origin, player):
    return request(origin, "/v1/matchmaking/current", token=player[0])


def _require_queued(origins, players, initial):
    # Observe several room maintenance ticks to distinguish the submission
    # path from the background worker path. Poll from both room nodes.
    until = time.monotonic() + 4.25
    while time.monotonic() < until:
        for origin, player, ticket in zip(origins, players, initial):
            state = _match_status(origin, player)
            if state.get("id") != ticket["id"] or state["state"] != "queued" or state.get("grant"):
                raise RuntimeError("A room worker changed the durable queue without a matchmaker.")
        time.sleep(0.2)


def _wait_for_states(origins, players, initial, state):
    def read():
        statuses = [_match_status(origin, player) for origin, player in zip(origins, players)]
        if any(status.get("id") != ticket["id"] for status, ticket in zip(statuses, initial)):
            raise RuntimeError("Scheduling replaced a queued ticket instead of completing it.")
        return statuses if all(status["state"] == state for status in statuses) else None

    return await_value(read, 17, f"The matchmaker did not advance the two existing tickets to {state}.")


def _wait_for_proposals(origins, players, initial):
    statuses = _wait_for_states(origins, players, initial, "confirming")
    if (statuses[0]["confirmation"]["id"] != statuses[1]["confirmation"]["id"] or
            any(item["confirmation"]["accepted"] != 0 or item["confirmation"]["players"] != 2 for item in statuses)):
        raise RuntimeError("The matcher did not create a single two-player confirmation.")
    return statuses


def _accept(origin, player, proposal):
    path = f"/v1/matchmaking/tickets/{proposal['id']}/confirmations/{proposal['confirmation']['id']}"
    return request(origin, path, {"accept": True}, player[0])


def _require_ticket_state(postgres, tickets, state, batch=None):
    ids = [ticket["id"] for ticket in tickets]
    if not all(value.isascii() and value.isalnum() for value in (state, batch or state, *ids)):
        raise RuntimeError("Expected generated IDs from the test cluster.")
    batch_filter = "batch_id IS NULL" if batch is None else f"batch_id = '{batch}'"
    actual = psql(postgres, f"""SELECT COUNT(*) FROM match_tickets
        WHERE id IN ('{ids[0]}', '{ids[1]}') AND {batch_filter} AND match_state = '{state}'""")
    if actual != "2":
        raise RuntimeError(f"Both original tickets should remain {state} in PostgreSQL.")


def _wait_for_grants(origins, players, initial, worker, expected_node, postgres):
    statuses = _wait_for_states(origins, players, initial, "matched")
    grants = [state["grant"] for state in statuses]
    room = grants[0]["room"]["id"]
    characters = [player[1]["id"] for player in players]
    for grant, character in zip(grants, characters):
        node = grant["room"]["node"]
        if (grant["room"]["id"] != room or grant["character_id"] != character or
                (node["id"], node["api"], node["role"]) != (expected_node, worker, "room") or not node["udp"]):
            raise RuntimeError("The matchmaker did not honor worker placement or minted conflicting grants.")
    if grants[0]["ticket"] == grants[1]["ticket"]:
        raise RuntimeError("Two players received one UDP ticket.")
    if not all(value.isascii() and value.isalnum() for value in (room, *characters)):
        raise RuntimeError("Expected generated IDs from the test cluster.")
    actual = psql(postgres, f"SELECT character_id FROM hosted_seats WHERE room_id = '{room}' ORDER BY character_id")
    if actual.splitlines() != sorted(characters):
        raise RuntimeError("The matched room did not own exactly two authoritative seats.")
    return grants


def _play_grants(env, grants):
    subprocess.run(["dotnet", env["ASTRA_CLIENT_TEST_DLL"], "shared-room-grants"],
                   input=json.dumps(grants) + "\n", text=True, check=True, timeout=15)
