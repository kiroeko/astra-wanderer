"""Verify the operator account workflows against two live hosts."""

import hashlib
import json
import secrets
import time
from urllib.error import HTTPError
from urllib.parse import urlencode

from postgres_live_recovery import _LiveStream
from postgres_operator_guilds import _wait_for_chat_revocation


def check_operator_accounts(entry, worker, admin, *, request, expect_http, create_player):
    alice_username = "alice-login-fixture"
    alice, alice_character = create_player(entry, "account-parity-alice", username=alice_username)
    bob, bob_character = create_player(worker, "account-parity-bob")
    first, second = alice_character["account_id"], bob_character["account_id"]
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
    if result["account"]["username"] != alice_username or "email" in result["account"] or result["characters"] != [alice_character] or \
            "password_hash" in result["account"] or "access_token" in result["account"]:
        raise RuntimeError("account detail did not combine only the authorized identity and roster")

    moderator_username, password = "parity-readonly", secrets.token_hex(24)
    moderator = request(entry, "/v1/accounts", {"username": moderator_username, "password": password,
                                                  "display_name": "Parity read-only moderator"})
    moderator_id = moderator["id"]
    request(entry, f"{path}/{moderator_id}/role", {"role": "moderator"}, admin, "PATCH")
    moderator_session = request(worker, "/v1/admin/sessions", {"identifier": moderator_username,
                                                               "password": password})["access_token"]
    identity_search = path + "?" + urlencode({"search": alice_username.upper()})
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
    if len(findings) != 4 or len(writes) != 2 or alice_username in json.dumps(findings + writes) or \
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


def check_operator_account_import(entry, worker, admin, *, request, expect_http, create_player):
    accounts = "/v1/admin/accounts"
    source, character = create_player(entry, "operator-import-source")
    source_id, character_id = character["account_id"], character["id"]
    preferences = "/v1/storage/preferences/"
    portable_slot = "/v1/save-slots/12"
    extra_slot = "/v1/save-slots/59"
    portable = {"marker": "archive-only-private-payload"}
    slot_value = ["archive-only-slot-payload", None, 18446744073709551615]
    request(entry, preferences + "portable", {"value": portable}, source, "PUT")
    source_slot = request(entry, portable_slot, {"value": slot_value}, source, "PUT")
    farm = request(entry, "/v1/rooms", {"name": "Archive source farm", "mode": "farm", "unlisted": True}, source)
    request(worker, f"/v1/rooms/{farm['id']}", token=source, method="DELETE")

    def grant(origin, ident, currencies, item, quantity):
        request(origin, f"/v1/admin/characters/{ident}/grants",
                {"currencies": currencies, "item": {"key": item, "quantity": quantity}, "reason": "Archive fixture balance"},
                admin, request_key=secrets.token_hex(16))

    currencies = {"gold": 13, "portable-mint": 11}
    grant(worker, character_id, currencies, "portable-mint", 2)

    def export(origin, ident):
        return request(origin, f"{accounts}/{ident}/export", {"reason": "Verify archive import"}, admin)

    archive = export(worker, source_id)
    if archive["save_slots"] != [{"slot": 12, "value": slot_value}]:
        raise RuntimeError("archive did not preserve exact slot content or included its revision")
    if archive["wallets"] != [{"character_id": character_id, "currency": key, "balance": value} for key, value in currencies.items()]:
        raise RuntimeError("archive did not preserve named balances")
    original_farm = archive["game_data"]["farm_world"]
    if farm["world_id"] != original_farm["id"] or original_farm["plots"]:
        raise RuntimeError("the source archive did not include its persisted empty farm")
    preview_path = accounts + "/import/preview"
    expect_http(403, lambda: request(entry, preview_path, {"archive": archive}, source))
    preview = request(entry, preview_path, {"archive": archive}, admin)
    if (preview["source_account_id"] != source_id or
            [preview[field] for field in ("characters", "storage_objects", "save_slots", "wallets", "items")] != [1, 1, 1, 2, 1] or
            preview["game_sections"] != ["game_data.farm_world"] or
            not {"worlds", "asset_ledger", "notifications"}.issubset(preview["skipped"])):
        raise RuntimeError("archive preview lost restorable data or did not identify historical sections")

    username, password = "operator-import-target", secrets.token_hex(24)
    request(worker, "/v1/accounts", {"username": username, "password": password, "display_name": "Existing import target"})

    def login(origin, identity, phrase):
        return request(origin, "/v1/sessions", {"username": identity, "password": phrase})["access_token"]

    target = login(worker, username, password)
    original_account = request(entry, "/v1/accounts/me", token=target)
    target_id = original_account["id"]
    include = request(worker, "/v1/characters",
                      {"name": character["name"], "template": character["template"]}, target)
    keep = request(worker, "/v1/characters", {"name": "Unlisted character", "template": character["template"]}, target)
    grant(entry, include["id"], {"gold": 40, "retired-credit": 6}, "removed-stock", 6)
    old = request(worker, preferences + "portable", {"value": {"marker": "before"}}, target, "PUT")
    request(worker, preferences + "obsolete", {"value": {"marker": "old key"}}, target, "PUT")
    old_slot = request(worker, portable_slot, {"value": False}, target, "PUT")
    request(worker, extra_slot, {"value": None}, target, "PUT")

    active = request(worker, "/v1/rooms", {"name": "Archive target room", "mode": "arena", "unlisted": True}, target)
    restore_path = f"{accounts}/{target_id}/import"
    restore_key = secrets.token_hex(16)
    restore = {"archive": archive, "confirm_account_id": target_id, "reason": "Restore an existing player"}
    expect_http(403, lambda: request(entry, restore_path, restore, target, request_key=restore_key))
    try:
        request(entry, restore_path, restore, admin, request_key=restore_key)
    except HTTPError as error:
        if error.code != 409 or json.load(error)["code"] != "account_import_active":
            raise
    else:
        raise RuntimeError("an account owning an active room was overwritten")
    if request(entry, preferences + "portable", token=target) != old or request(entry, portable_slot, token=target) != old_slot:
        raise RuntimeError("a rejected import changed the target's storage")
    request(entry, f"/v1/rooms/{active['id']}", token=target, method="DELETE")

    restored = request(entry, restore_path, restore, admin, request_key=restore_key)
    if restored != {"account_id": target_id, "characters": {character_id: include["id"]}, "storage_objects": 1, "save_slots": 1}:
        raise RuntimeError("an existing import did not map its character to the target owner")
    if request(worker, restore_path, restore, admin, request_key=restore_key) != restored:
        raise RuntimeError("an existing import returned a different receipt on another host")
    renewed = login(entry, username, password)
    profile = request(worker, "/v1/accounts/me", token=renewed)
    if any(profile[field] != original_account[field] for field in ("id", "username", "display_name", "profile_revision")):
        raise RuntimeError("overwriting the archive changed the existing account login or profile")
    characters = {row["id"]: row for row in request(worker, "/v1/characters", token=target)}
    saved = characters[include["id"]]
    if (characters[keep["id"]] != keep or int(saved["revision"]) != int(include["revision"]) + 1 or
            saved["save"] != character["save"]):
        raise RuntimeError("overwrite changed the unlisted character or incorrectly advanced the restored save")
    current = request(entry, preferences + "portable", token=target)
    if current["value"] != portable or current["revision"] == old["revision"]:
        raise RuntimeError("overwrite failed to replace the target's storage with a fresh revision")
    expect_http(404, lambda: request(entry, preferences + "obsolete", token=target))
    saved_slot = request(entry, portable_slot, token=target)
    if saved_slot["value"] != slot_value or saved_slot["revision"] in (old_slot["revision"], source_slot["revision"]):
        raise RuntimeError("overwrite did not restore cloud save values with a fresh revision")
    expect_http(404, lambda: request(entry, extra_slot, token=target))
    expect_http(409, lambda: request(worker, portable_slot, {"value": False, "revision": old_slot["revision"]}, target, "PUT"))
    assets = request(worker, f"/v1/admin/characters/{include['id']}", token=admin)
    imported = [row for row in assets["ledger"] if row["source"] == "account-import"]
    wallet_deltas = [row["currency_deltas"] for row in imported if row["currency_deltas"]]
    item_deltas = {row["item"]["key"]: row["item"]["quantity"] for row in imported if row["item"]["key"]}
    if (assets["inventory"] != {"currencies": currencies, "items": [{"key": "portable-mint", "quantity": 2}]} or
            wallet_deltas != [{"gold": -27, "portable-mint": 11, "retired-credit": -6}] or
            item_deltas != {"portable-mint": 2, "removed-stock": -6}):
        raise RuntimeError("overwrite did not restore absolute balances and account for net deltas")

    fresh_username, fresh_password = "operator-new-from-archive", secrets.token_hex(24)
    fresh_email = "operator-new-from-archive@example.test"
    create = {"archive": archive, "username": fresh_username.upper(), "email": fresh_email, "password": fresh_password,
              "reason": "Create a player from an archive"}
    create_key = secrets.token_hex(16)
    created = request(worker, accounts + "/import", create, admin, request_key=create_key)
    if request(entry, accounts + "/import", create, admin, request_key=create_key) != created:
        raise RuntimeError("creating from an archive returned a different receipt on another host")
    expect_http(409, lambda: request(entry, accounts + "/import", {**create, "password": secrets.token_hex(24)},
                                     admin, request_key=create_key))
    expect_http(409, lambda: request(entry, accounts + "/import", create, admin, request_key=secrets.token_hex(16)))
    new_id, new_character = created["account_id"], created["characters"][character_id]
    if new_id in (source_id, target_id) or new_character in (character_id, include["id"]):
        raise RuntimeError("creating from an archive reused a source or destination identity")
    new_player = login(entry, fresh_username, fresh_password)
    new_profile = request(worker, "/v1/accounts/me", token=new_player)
    if (new_profile["id"] != new_id or new_profile["display_name"] != archive["account"]["display_name"] or
            request(worker, preferences + "portable", token=new_player)["value"] != portable or
            request(worker, portable_slot, token=new_player)["value"] != slot_value or
            request(worker, f"/v1/characters/{new_character}/inventory", token=new_player)["currencies"] != currencies):
        raise RuntimeError("the new account could not use the restored archive")
    for ident in (target_id, new_id):
        restored_farm = export(entry, ident)["game_data"]["farm_world"]
        if restored_farm["id"] == original_farm["id"] or restored_farm["plots"]:
            raise RuntimeError("farm state was missing, aliased to the archive owner or incorrectly populated")
    if export(worker, source_id)["wallets"] != archive["wallets"]:
        raise RuntimeError("import changed the source owner's balances")

    digest = hashlib.sha256(json.dumps(archive).encode()).hexdigest()
    for ident, action, key in [(target_id, "restore_player_account", restore_key),
                               (new_id, "create_player_from_archive", create_key)]:
        query = urlencode({"target": ident, "action": action})
        audit = request(worker, "/v1/admin/audit?" + query, token=admin)
        change = {"archive_sha256": digest, "characters": 1, "storage_objects": 1, "save_slots": 1}
        if (len(audit) != 1 or audit[0]["details"].get("change") != change or
                audit[0]["details"].get("request_key") != key or
                any(value in json.dumps(audit) for value in (fresh_password, fresh_email, portable["marker"], slot_value[0]))):
            raise RuntimeError("archive import audit duplicated an action, lost its digest or exposed private data")
    print("Operator archive preview, account overwrite, fresh login, owned farm, asset deltas and cross-host audit verified.")
