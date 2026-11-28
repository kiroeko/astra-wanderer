"""Exercise guild operations and immediate channel revocation on live hosts."""

import time
from urllib.parse import urlencode

from postgres_live_recovery import _LiveStream


def _wait_for_chat_revocation(stream):
    deadline = time.monotonic() + 5
    # A wake from a write before revocation can already be queued on the
    # connection. Observe EOF and check authorization through the player API.
    while stream.response.readline():
        if time.monotonic() >= deadline:
            raise RuntimeError("A revoked guild subscriber stayed connected")


def check_operator_guilds(entry, host, admin, players, *, request, expect_http):
    (creator, first), (successor, second), (invitee, third) = players
    owner, partner, guest = (record["account_id"] for record in (first, second, third))
    result = request(entry, "/v1/guilds", {"name": "Guild operation fixture", "open": False}, creator)
    guild = result["id"]
    player_path = f"/v1/guilds/{guild}"
    base = "/v1/admin/guilds"
    path = f"{base}/{guild}"
    chat = f"/v1/chat/guild/{guild}"
    live = f"/v1/live?scope=guild&channel={guild}"
    reason = "guild operations acceptance"
    expect_http(403, lambda: request(host, path, token=creator))
    page = request(host, f"{base}?{urlencode({'search': 'guild operation fixture'})}", token=admin)
    if len(page["guilds"]) != 1 or page["guilds"][0]["id"] != guild:
        raise RuntimeError("the other host did not find the new closed guild")
    revision = page["guilds"][0]["revision"]
    changes = {"revision": revision, "reason": reason, "name": "Moderated Guild", "description": "Guild profile fixture",
               "language": "zh-CN", "avatar_url": "https://example.test/guild", "max_members": 2,
               "metadata": {"moderation_case": 42}}
    request(entry, path, changes, admin, "PATCH", "guild-profile")
    request(host, path, changes, admin, "PATCH", "guild-profile")
    expect_http(409, lambda: request(host, path, dict(changes, name="Conflicting guild"), admin, "PATCH", "guild-profile"))
    public = request(host, "/v1/guilds/current", token=creator)["guild"]
    if (public["name"], public["description"], public["language"], public["max_members"]) != (
            changes["name"], changes["description"], changes["language"], 2) or "metadata" in public:
        raise RuntimeError("the player view did not reflect public guild profile fields")

    current = request(host, path, token=admin)
    addition = {"revision": current["revision"], "reason": reason, "accounts": [partner, guest]}
    expect_http(409, lambda: request(entry, path + "/members", addition, admin, request_key="guild-over-capacity"))
    if request(host, path, token=admin) != current:
        raise RuntimeError("an over-capacity operation added members or touched the revision")
    admission = dict(addition, accounts=[partner])
    receipt = request(entry, path + "/members", admission, admin, request_key="guild-admit-member")
    if receipt["added"] != 1 or request(host, path + "/members", admission, admin, request_key="guild-admit-member") != receipt:
        raise RuntimeError("adding members did not return an idempotent membership receipt")
    notices = request(host, "/v1/social/notifications", token=successor)
    joined = [item["data"]["data"] for item in notices if item["kind"] == "guild_joined"]
    if joined != [{"guild_id": guild, "name": changes["name"]}]:
        raise RuntimeError("the new member did not receive exactly one inbox notice")
    membership = request(entry, f"/v1/admin/accounts/{partner}/guild", token=admin)
    if membership["member"]["role"] != "member" or membership["guild"]["id"] != guild:
        raise RuntimeError("reverse guild lookup could not find the admitted account")

    owner_header = {"account_id": partner, "revision": receipt["revision"], "reason": reason}
    request(host, path + "/owner", owner_header, admin, request_key="guild-transfer-owner")
    expect_http(403, lambda: request(entry, player_path, token=creator, method="DELETE"))
    exported = request(entry, path + "/export", token=admin)
    roles = {member["account_id"]: member["role"] for member in exported["members"]}
    if (exported["format_version"] != 1 or exported["guild"]["owner_id"] != partner
            or roles != {owner: "officer", partner: "owner"}
            or any("email" in member for member in exported["members"])):
        raise RuntimeError("export mixed guild and membership revisions or included a private account field")

    request(host, chat, {"body": "Guild operations historical fixture"}, creator, request_key="guild-op-history")
    with _LiveStream(entry, live, creator) as stream:
        stream.read("ready")
        removal = {"revision": exported["guild"]["revision"], "reason": reason}
        request(host, f"{path}/members/{owner}", removal, admin, "DELETE", "guild-remove-member")
        _wait_for_chat_revocation(stream)
    expect_http(403, lambda: request(entry, chat, token=creator))
    expect_http(403, lambda: request(entry, chat, {"body": "Unpermitted"}, creator, request_key="guild-rejected-chat"))
    request(host, player_path + "/invites", {"account_id": guest}, successor)
    before_disband = request(entry, path, token=admin)
    disband = {"revision": before_disband["revision"], "reason": reason}
    with _LiveStream(host, live, successor) as stream:
        stream.read("ready")
        request(entry, path, disband, admin, "DELETE", "guild-disband")
        request(host, path, disband, admin, "DELETE", "guild-disband")
        _wait_for_chat_revocation(stream)
    expect_http(404, lambda: request(entry, path, token=admin))
    expect_http(404, lambda: request(host, player_path + "/join", token=invitee, method="POST"))
    expect_http(403, lambda: request(host, chat, token=successor))
    archived = request(entry, "/v1/admin/chat?" + urlencode({"scope": "guild", "channel": guild}), token=admin)
    if [message["body"] for message in archived["messages"]] != ["Guild operations historical fixture"]:
        raise RuntimeError("disband should preserve the channel history for moderation")
    audit = request(host, f"/v1/admin/audit?target={guild}&action=disband_guild", token=admin)
    if len(audit) != 1 or audit[0]["details"]["reason"] != reason:
        raise RuntimeError("disband did not leave exactly one cross-host audit record")
    print("Operator guild directory, capacity, membership, transfer, export and live revocation verified across both hosts.")
