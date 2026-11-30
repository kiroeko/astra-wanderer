"""Check action registrations from deployed, authoritative game rooms."""

import secrets


def check_action_catalog(entry, host, operator, *, request, expect_http, create_player):
    player, _ = create_player(host, "actions-" + secrets.token_hex(5))
    attack_buffer = {"buffer_time_ns": 150_000_000}
    modes = {
        "arena": [
            {"kind": 1, "name": "melee", "payload_bytes": [0, 4], **attack_buffer},
            {"kind": 2, "name": "attack-buff", "payload_bytes": [0, 4]},
            {"kind": 3, "name": "restart-round", "payload_bytes": [4]},
        ],
        "expedition": [
            {"kind": 1, "name": "melee", "payload_bytes": [8], **attack_buffer},
            {"kind": 2, "name": "attack-buff", "payload_bytes": [4]},
            {"kind": 3, "name": "respawn", "payload_bytes": [4]},
            {"kind": 8, "name": "ordinary-bow", "payload_bytes": [12], **attack_buffer},
            {"kind": 9, "name": "charged-bow", "payload_bytes": [12], **attack_buffer},
        ],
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
        catalog = {"restricted": True, "actions": expected}
        if inspection["action_catalog"] != catalog or "state" in inspection:
            raise RuntimeError(f"{mode} room reported {inspection['action_catalog']!r}, expected {catalog!r} without state")
        request(host, f"/v1/rooms/{room['id']}", token=player, method="DELETE")
    print("Inspected real arena, expedition and farm action registries through their remote hosts.")
