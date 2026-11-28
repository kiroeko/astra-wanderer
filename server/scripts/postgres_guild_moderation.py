"""Verify atomic guild batch decisions and bans against two live hosts."""

from urllib.parse import urlencode

from postgres_fault_tests import await_value
from postgres_live_recovery import _LiveStream
from postgres_operator_guilds import _wait_for_chat_revocation


def check_guild_moderation(entry, worker, admin, players, *, request, expect_http):
    (owner, _), (member, member_character), (officer, officer_character) = players
    member_id, officer_id = member_character["account_id"], officer_character["account_id"]
    guild = request(entry, "/v1/guilds", {"name": "Guild moderation fixture", "open": False}, owner)["id"]
    path = f"/v1/guilds/{guild}"
    administrative = f"/v1/admin/guilds/{guild}"
    applications = path + "/applications"
    operator_batch = administrative + "/applications/batch"
    reason = "cross-host guild moderation"

    def revise_profile(**fields):
        read = request(entry, administrative, token=admin)
        request(worker, administrative, dict(fields, revision=read["revision"], reason=reason), admin, "PATCH",
                f"moderation-profile-{read['revision']}")

    revise_profile(max_members=2)
    form = {"account_ids": [member_id, officer_id], "reason": reason}
    submitted = request(entry, operator_batch, form, admin, request_key="moderation-submissions")["applications"]
    replay = request(worker, operator_batch, dict(form, account_ids=form["account_ids"][::-1]), admin,
                     request_key="moderation-submissions")["applications"]
    if submitted != replay or {item["account_id"] for item in submitted} != set(form["account_ids"]):
        raise RuntimeError("operator batch submission did not return the canonical applications on replay")
    decisions = {"application_ids": [item["id"] for item in submitted], "decision": "approve"}
    expect_http(409, lambda: request(worker, applications, decisions, owner, "PATCH"))
    queued = request(entry, applications, token=owner)["applications"]
    if len(queued) != 2 or request(entry, "/v1/guilds/current", token=member)["guild"] is not None:
        raise RuntimeError("a capacity failure partially admitted a batch")
    revise_profile(max_members=3)
    request(worker, applications, decisions, owner, "PATCH")
    request(entry, applications, dict(decisions, application_ids=decisions["application_ids"][::-1]), owner, "PATCH")
    if request(worker, applications, token=owner)["applications"]:
        raise RuntimeError("successful approval left a pending application")
    request(entry, f"{path}/members/{officer_id}", {"role": "officer"}, owner, "PATCH")

    bans, admin_bans = path + "/bans", administrative + "/bans"
    conversation = f"/v1/chat/guild/{guild}"
    timed = {"account_ids": [member_id], "duration_seconds": 300}
    request(worker, conversation, {"body": "before the guild ban"}, member, request_key="moderation-chat-state")
    with _LiveStream(entry, f"/v1/live?scope=guild&channel={guild}", member) as stream:
        stream.read("ready")
        request(worker, bans, timed, officer)
        _wait_for_chat_revocation(stream)
    active = request(entry, bans, token=owner)["bans"]
    request(entry, bans, timed, officer)
    if len(active) != 1 or not active[0].get("expires_at") or request(worker, admin_bans, token=admin)["bans"] != active:
        raise RuntimeError("a timed ban retry changed the cutoff or operator view")
    expect_http(403, lambda: request(worker, conversation, token=member))
    expect_http(403, lambda: request(worker, applications, token=member, method="POST"))
    expect_http(403, lambda: request(worker, path + "/invites", {"account_id": member_id}, owner))
    current = request(worker, administrative, token=admin)
    direct_add = {"accounts": [member_id], "revision": current["revision"], "reason": reason}
    expect_http(403, lambda: request(entry, administrative + "/members", direct_add, admin,
                                     request_key="moderation-denied-admission"))
    request(entry, f"{bans}/{member_id}", token=owner, method="DELETE")

    pending = request(entry, applications, token=member, method="POST")
    request(worker, path + "/invites", {"account_id": member_id}, owner)
    permanent = {"account_ids": [member_id], "reason": reason}
    request(entry, admin_bans, permanent, admin, request_key="moderation-ban-pending")
    request(worker, admin_bans, permanent, admin, request_key="moderation-ban-pending")
    if request(worker, applications, token=owner)["applications"]:
        raise RuntimeError("a banned applicant remained on the review queue")
    expect_http(409, lambda: request(worker, applications + "/" + pending["id"], {"decision": "approve"}, owner, "PATCH"))
    expect_http(403, lambda: request(entry, f"{bans}/{member_id}", token=owner, method="DELETE"))
    request(entry, f"{admin_bans}/{member_id}", {"reason": reason}, admin, "DELETE", "moderation-unban")
    expect_http(403, lambda: request(worker, path + "/join", token=member, method="POST"))
    audits = request(worker, "/v1/admin/audit?" + urlencode({"target": guild, "action": "ban_guild_members"}), token=admin)
    if len(audits) != 1 or audits[0]["details"]["reason"] != reason:
        raise RuntimeError("operator moderation did not leave exactly one audited receipt")

    revise_profile(open=True)
    request(entry, bans, dict(timed, duration_seconds=1), owner)
    await_value(lambda: not request(worker, bans, token=owner)["bans"], 5, "A timed guild ban did not expire.")
    if request(worker, path + "/join", token=member, method="POST")["id"] != guild:
        raise RuntimeError("expiry did not restore ordinary admission")
    request(entry, path, token=owner, method="DELETE")
    print("Guild batch decisions, operator receipts, ban authority, invite invalidation and expiry verified across hosts.")
