"""Verify the operator account workflows against two live hosts."""

import json
import secrets
import time
from urllib.parse import urlencode

from postgres_live_recovery import _LiveStream
from postgres_operator_guilds import _wait_for_chat_revocation


def check_operator_accounts(entry, worker, admin, *, request, expect_http, create_player):
    alice, alice_character = create_player(entry, "account-parity-alice")
    bob, bob_character = create_player(worker, "account-parity-bob")
    first, second = alice_character["account_id"], bob_character["account_id"]
    alice_email = "account-parity-alice@example.test"
    path = "/v1/admin/accounts"
    detail = f"{path}/{first}"
    filtered = path + "?" + urlencode({"search": "ACCOUNT-PARITY-", "limit": 1})
    page = request(entry, filtered, token=admin)
    continuation = urlencode({"after": page["next_cursor"]})
    next_page = request(worker, filtered + "&" + continuation, token=admin)
    listed = page["accounts"] + next_page["accounts"]
    if [row["id"] for row in listed] != sorted([first, second]) or "next_cursor" in next_page or any(
            "email" in row or "username" in row or "password_hash" in row for row in listed):
        raise RuntimeError("account directory pagination missed, repeated or exposed a private field")
    expect_http(400, lambda: request(worker, path + "?search=other&" + continuation, token=admin))
    expect_http(400, lambda: request(worker, path + "?limit=0", token=admin))
    expect_http(404, lambda: request(worker, f"{path}/missing-account-parity", token=admin))
    expect_http(403, lambda: request(worker, detail, token=alice))
    result = request(worker, detail, token=admin)
    if result["account"]["email"] != alice_email or result["characters"] != [alice_character] or \
            "password_hash" in result["account"] or "access_token" in result["account"]:
        raise RuntimeError("account detail did not combine only the authorized identity and roster")

    moderator_email, password = "parity-readonly@example.test", secrets.token_hex(24)
    moderator = request(entry, "/v1/accounts", {"email": moderator_email, "password": password,
                                                  "display_name": "Parity read-only moderator"})
    moderator_id = moderator["id"]
    request(entry, f"{path}/{moderator_id}/role", {"role": "moderator"}, admin, "PATCH")
    moderator_session = request(worker, "/v1/admin/sessions", {"identifier": moderator_email,
                                                               "password": password})["access_token"]
    identity_search = path + "?" + urlencode({"search": alice_email.upper()})
    if [row["id"] for row in request(entry, identity_search, token=admin)["accounts"]] != [first] or \
            request(entry, identity_search, token=moderator_session)["accounts"]:
        raise RuntimeError("search by login identity ignored the independent permission")
    limited = request(entry, detail, token=moderator_session)
    if limited["account"]["id"] != first or "email" in limited["account"] or "username" in limited["account"] or \
            "characters" in limited:
        raise RuntimeError("directory access exposed private detail or characters")
    expect_http(400, lambda: request(entry, filtered + "&" + continuation, token=moderator_session))

    social = "/v1/social/friends"
    relations = detail + "/relations"
    removal = relations + "/" + second
    friend_list = relations + "?state=friend"
    reason = {"reason": "cross-host social moderation fixture"}
    request(entry, social + "/requests", {"account_ids": [second]}, alice)
    pending = request(worker, relations + "?state=outgoing", token=admin)["relations"]
    if len(pending) != 1 or pending[0]["account"]["id"] != second or not pending[0].get("request_id"):
        raise RuntimeError("operator could not see an outgoing request on the other host")
    request(worker, f"{social}/{first}/accept", token=bob, method="POST")
    request(entry, f"/v1/presence/follows/{second}", token=alice, method="PUT")
    request(worker, f"/v1/presence/follows/{first}", token=bob, method="PUT")
    expect_http(403, lambda: request(entry, friend_list, token=moderator_session))
    expect_http(403, lambda: request(worker, removal, reason, moderator_session, "DELETE", "account-remove-denied"))
    friends = request(worker, friend_list, token=admin)["relations"]
    if len(friends) != 1 or friends[0]["account"]["id"] != second or friends[0].get("request_id"):
        raise RuntimeError("operator friendship view did not reflect acceptance")

    with _LiveStream(entry, f"/v1/live?scope=direct&channel={second}", alice) as stream:
        stream.read("ready")
        # Consume the earlier acceptance wake before removing the friendship.
        while stream.read("rooms", "notifications")[0] != "notifications":
            pass
        request(worker, removal, reason, admin, "DELETE", "account-relation-moderation")
        _wait_for_chat_revocation(stream)
    if request(worker, "/v1/presence/follows", token=bob) or request(entry, "/v1/presence/follows", token=alice):
        raise RuntimeError("operation left live follows between former friends")
    expect_http(403, lambda: request(entry, f"/v1/chat/direct/{second}", token=alice))
    request(worker, f"{social}/{first}/request", token=bob, method="POST")
    request(entry, f"{social}/{second}/accept", token=alice, method="POST")
    request(entry, removal, reason, admin, "DELETE", "account-relation-moderation")
    if len(request(worker, friend_list, token=admin)["relations"]) != 1:
        raise RuntimeError("a retry removed a friendship made after the original moderation")
    expect_http(409, lambda: request(entry, removal, {"reason": "changed reason"}, admin,
                                     "DELETE", "account-relation-moderation"))

    request(entry, f"/v1/social/blocks/{second}", token=alice, method="POST")
    request(worker, removal, reason, admin, "DELETE", "account-remove-preserve-block")
    blocks = request(entry, relations + "?state=blocked", token=admin)["relations"]
    if len(blocks) != 1 or blocks[0]["account"]["id"] != second:
        raise RuntimeError("relationship removal also changed a player's block")

    def audits(action):
        query = urlencode({"target": first, "action": action})
        return request(worker, "/v1/admin/audit?" + query, token=admin)

    findings = audits("inspect_account_relations")
    writes = audits("remove_account_relation")
    if len(findings) != 4 or len(writes) != 2 or alice_email in json.dumps(findings + writes) or \
            {event["details"]["request_key"] for event in writes} != {"account-relation-moderation", "account-remove-preserve-block"}:
        raise RuntimeError("audit contained private fields, duplicate receipts or missing reads")
    print("Operator account pagination, identity separation, relation audit and live revocation verified across hosts.")


def check_operator_account_data(entry, worker, admin, *, request, expect_http, create_player):
    player, character = create_player(entry, "operator-archive-owner")
    peer, peer_character = create_player(worker, "operator-archive-peer")
    account = character["account_id"]
    path = f"/v1/admin/accounts/{account}"
    archive = request(worker, path + "/export", {"reason": "Verify account portability"}, admin)
    if archive["format_version"] != 1 or archive["account"]["id"] != account or \
            [record["id"] for record in archive["characters"]] != [character["id"]] or \
            peer_character["id"] in json.dumps(archive) or player in json.dumps(archive):
        raise RuntimeError("operator export returned an incorrect account archive")
    audit = request(entry, f"/v1/admin/audit?target={account}&action=export_player_account", token=admin)
    if len(audit) != 1 or audit[0]["details"] != {"reason": "Verify account portability", "format_version": 1}:
        raise RuntimeError("operator export did not record its scoped audit")

    key = secrets.token_hex(16)
    command = {"reason": "Verify durable player deletion", "confirm_account_id": account}
    accepted = request(worker, path, command, admin, "DELETE", key)
    expect_http(401, lambda: request(entry, "/v1/accounts/me", token=player))
    expect_http(404, lambda: request(entry, path, token=admin))
    expect_http(404, lambda: request(worker, path + "/export", {"reason": "Check account deletion"}, admin))
    deadline = time.monotonic() + 24
    while time.monotonic() < deadline:
        status = request(entry, path + "/deletion", token=admin)
        if status["requested_at"] != accepted["requested_at"]:
            raise RuntimeError("the other host did not read the original deletion")
        if status["state"] == "complete" and status.get("completed_at"):
            break
        time.sleep(0.6)
    else:
        raise RuntimeError("operator deletion did not complete on the running cluster")

    if request(entry, path, command, admin, "DELETE", key) != status:
        raise RuntimeError("cross-host retry did not return the completed deletion")
    expect_http(409, lambda: request(entry, path, {**command, "reason": "Changed request"}, admin, "DELETE", key))
    audit = request(worker, f"/v1/admin/audit?target={account}&action=delete_player_account", token=admin)
    if len(audit) != 1 or audit[0]["details"]["reason"] != command["reason"] or audit[0]["details"]["request_key"] != key:
        raise RuntimeError("deletion lost or duplicated its audit after the account was erased")
    if request(worker, "/v1/accounts/me", token=peer)["id"] != peer_character["account_id"]:
        raise RuntimeError("operator deletion affected another player's login")
    print("Operator player archive, live account revocation, durable deletion and audited cross-host retry verified.")
