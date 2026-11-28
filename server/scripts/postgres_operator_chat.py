"""Exercise operator chat actions and player live visibility across actual hosts."""

import json
from urllib.parse import urlencode

from postgres_live_recovery import _LiveStream


def check_operator_chat(entry, host, admin, *, request, expect_http, create_player):
    player, author = create_player(entry, "moderation-author")
    viewer, reader = create_player(host, "moderation-reader")
    first, second = author["account_id"], reader["account_id"]
    request(entry, f"/v1/social/friends/{second}/request", token=player, method="POST")
    request(host, f"/v1/social/friends/{first}/accept", token=viewer, method="POST")
    world = "/v1/chat/world/global"
    direct = f"/v1/chat/direct/{second}"
    public_records = [request(entry, world, {"body": f"moderation test message {index}"},
                              player, request_key=f"moderation-world-{index}") for index in range(3)]
    private_body = "moderation smoke private content"
    direct_record = request(entry, direct, {"body": private_body}, player, request_key="moderation-direct")
    admin_path = "/v1/admin/chat"
    root = f"{admin_path}?{urlencode({'sender_id': first, 'limit': 2})}"
    page = request(host, root, token=admin)
    if [row["id"] for row in page["messages"]] != [str(row["id"]) for row in reversed(public_records[1:])]:
        raise RuntimeError("operator chat feed leaked a direct message or missed public messages")
    older = request(entry, root + "&" + urlencode({"before": page["older"]}), token=admin)
    newer = request(host, root + "&" + urlencode({"after": older["newer"]}), token=admin)
    if len(older["messages"]) != 1 or page["messages"] != newer["messages"]:
        raise RuntimeError("operator chat could not page in both directions")
    channel = "/".join(sorted([first, second]))
    private = f"{admin_path}?{urlencode({'scope': 'direct', 'channel': channel})}"
    expect_http(403, lambda: request(host, private, token=viewer))
    records = request(host, private, token=admin)["messages"]
    if len(records) != 1 or records[0]["id"] != str(direct_record["id"]) or records[0]["body"] != private_body:
        raise RuntimeError("operator could not find the specified private conversation")

    ids = [str(row["id"]) for row in public_records]
    mutation = {"scope": "world", "channel": "global", "ids": ids[1:], "reason": "remove fixture spam"}
    remove_path = admin_path + "/removals"
    crossed = dict(mutation, ids=[ids[1], str(direct_record["id"])])
    expect_http(404, lambda: request(entry, remove_path, crossed, admin, request_key="moderation-wrong-channel"))
    if request(host, root, token=admin)["messages"] != page["messages"]:
        raise RuntimeError("a rejected cross-channel batch removed some public messages")
    with _LiveStream(entry, "/v1/live?scope=world&channel=global", viewer) as stream:
        stream.read("ready")
        receipt = request(host, remove_path, mutation, admin, request_key="moderation-remove")
        replay = request(entry, remove_path, mutation, admin, request_key="moderation-remove")
        if receipt != {"removed": 2, "more": False} or receipt != replay:
            raise RuntimeError("chat removal did not return its original cross-host receipt")
        for _ in range(8):
            kind, _ = stream.read("chat", "rooms", "notifications", "matchmaking")
            if kind == "chat":
                break
        else:
            raise RuntimeError("the player connected to the other host did not receive a chat wake")
        visible = request(entry, world, token=viewer)["messages"]
        if not any(str(row["id"]) == ids[0] for row in visible) or any(str(row["id"]) in ids[1:] for row in visible):
            raise RuntimeError("player chat history did not reflect the channel removal")
    query = urlencode({"target": "chat:world:global", "action": "remove_chat_batch"})
    audit = [event for event in request(entry, f"/v1/admin/audit?{query}", token=admin)
             if event["details"].get("request_key") == "moderation-remove"]
    details = json.dumps(audit, ensure_ascii=False)
    if len(audit) != 1 or mutation["reason"] not in details or public_records[1]["body"] in details or private_body in details:
        raise RuntimeError("chat removal audit was duplicated or included message content")
    print("Operator chat pagination, private lookup, cross-host removal and player SSE verified.")
