"""Verify matchmaking-only and room-only process roles with live PostgreSQL and GNS."""

import json
from pathlib import Path
import secrets
import socket
import subprocess
import time
from urllib.parse import urlencode

from postgres_fault_tests import await_value, psql
from postgres_scenarios import SERVER, create_player, game_host, request


def check_match_roles(directory: Path, native: Path, env: dict[str, str], postgres) -> None:
    binary = directory / "match-roles.exe"
    env = dict(env, ASTRA_CLUSTER_KEY=secrets.token_hex(32))
    subprocess.run(["go", "build", "-o", binary, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=60)
    subprocess.run([binary, "migrate"], cwd=directory, env=env, check=True, timeout=20)
    email = f"match-roles-{secrets.token_hex(8)}@example.test"
    password = secrets.token_hex(24)
    subprocess.run([binary, "provision-admin", "-email", email, "-name", "Match role check"],
                   cwd=directory, env=dict(env, ASTRA_ADMIN_PASSWORD=password), check=True, timeout=20)

    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as occupied_udp:
        occupied_udp.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
        occupied_udp.bind(("127.0.0.1", 0))
        ignored_udp = f"127.0.0.1:{occupied_udp.getsockname()[1]}"
        matcher_env = _role_env(directory, env, "matchmaker", udp=ignored_udp, dll="missing-astra-native.dll")
        matcher_env.pop("ASTRA_NATIVE_DLL", None)
        east_env = _role_env(directory, env, "room", region="roles-east")
        west_env = _role_env(directory, env, "room", region="roles-west")
        with game_host(binary, native, directory, east_env, "roles-east") as east:
            with game_host(binary, native, directory, west_env, "roles-west") as west:
                operator = request(east, "/v1/admin/sessions", {"email": email, "password": password})["access_token"]
                _exercise_roles(binary, directory, env, matcher_env, postgres, east, west, operator)


def _role_env(directory, env, role, *, region=None, **host_settings):
    host = {"role": role, "cluster": True, **host_settings}
    if region is not None:
        host["placement"] = {"region": region}
    config = directory / f"match-role-{region or role}.json"
    config.write_text(json.dumps({"format_version": 1, "host": host,
                                  "matchmaking_confirmation_seconds": {"arena": 30}}), encoding="ascii")
    return dict(env, ASTRA_CONFIG=str(config))


def _exercise_roles(binary, directory, env, matcher_env, postgres, east, west, operator):
    def player(origin):
        return create_player(origin, "Role-" + secrets.token_hex(6))

    first = (player(east), player(west))
    queued = [_enqueue(origin, actor, "roles-east") for origin, actor in zip((east, west), first)]
    _require_queued((west, east), first, queued)
    _require_ticket_state(postgres, queued, "queued")
    _require_worker(east, west, "roles-west", operator)
    _require_worker(west, east, "roles-east", operator)

    with game_host(binary, None, directory, matcher_env, "roles-matcher", expose_process=True) as (matcher, process):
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
    with game_host(binary, None, directory, matcher_env, "roles-matcher-next") as successor:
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


def _require_matcher(entry, address, node, operator):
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
    if not {"roles-east", "roles-west"} <= advertised or node in advertised:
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
