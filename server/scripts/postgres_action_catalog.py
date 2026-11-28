"""Check action registrations from deployed, authoritative game rooms."""

import secrets


def check_action_catalog(entry, host, operator, *, request, expect_http, create_player):
    player, _ = create_player(host, "actions-" + secrets.token_hex(5))
    modes = {
        "arena": [(1, "melee", [0, 4]), (2, "attack-buff", [0, 4]), (3, "restart-round", [4])],
        "expedition": [(1, "melee", [8]), (2, "attack-buff", [4]), (3, "respawn", [4])],
        "farm": [],
    }
    for mode, expected in modes.items():
        room = request(host, "/v1/rooms", {"mode": mode, "name": f"Action catalog {mode}", "unlisted": True}, player)
        authority = room["node"]["api"]
        observer = entry if authority == host else host
        path = f"/v1/admin/rooms/{room['id']}/inspect"
        summary = request(observer, path, token=operator)
        if summary["room"]["node"]["id"] != room["node"]["id"] or "action_catalog" in summary:
            raise RuntimeError(f"{mode} room summary unexpectedly included actions or used the wrong authority")
        expand = f"{path}?actions=1&epoch={summary['epoch']}"
        expect_http(403, lambda: request(observer, expand, token=player))
        inspection = request(observer, expand, token=operator)
        catalog = {"restricted": True, "actions": [
            {"kind": kind, "name": name, "payload_bytes": sizes} for kind, name, sizes in expected
        ]}
        if inspection["action_catalog"] != catalog or "state" in inspection:
            raise RuntimeError(f"{mode} room did not report its registered action shapes")
        request(host, f"/v1/rooms/{room['id']}", token=player, method="DELETE")
    print("Inspected real arena, expedition and farm action registries through their remote hosts.")
