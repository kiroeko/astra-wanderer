"""Cross-host player and operator checks for guild admission requests."""

from urllib.parse import urlencode


def check_guild_applications(entry, worker, admin, players, *, request, expect_http):
    (owner, _), (applicant, character), (other_owner, _) = players
    identity = character["account_id"]
    guild = request(entry, "/v1/guilds", {"name": "Applications fixture", "open": False}, owner)["id"]
    other = request(worker, "/v1/guilds", {"name": "Other applications", "open": False}, other_owner)["id"]
    base = f"/v1/guilds/{guild}"
    queue = f"{base}/applications"
    other_queue = f"/v1/guilds/{other}/applications"
    mine = "/v1/guilds/applications"
    admin_guild = f"/v1/admin/guilds/{guild}"
    admin_queue = f"{admin_guild}/applications"
    chat = f"/v1/chat/guild/{guild}"

    def change_capacity(limit):
        revision = request(entry, admin_guild, token=admin)["revision"]
        request(worker, admin_guild, {"revision": revision, "reason": "application limits", "max_members": limit},
                admin, "PATCH", f"application-capacity-{limit}")

    change_capacity(1)
    pending = request(entry, queue, token=applicant, method="POST")
    if pending != request(worker, queue, token=applicant, method="POST") or pending["state"] != "pending":
        raise RuntimeError("cross-host retry did not find the original pending application")
    other_pending = request(worker, other_queue, token=applicant, method="POST")
    own_page = request(worker, mine + "?limit=1", token=applicant)
    own_rest = request(entry, mine + "?" + urlencode({"limit": 1, "after": own_page["next_cursor"]}), token=applicant)
    if {item["id"] for item in own_page["applications"] + own_rest["applications"]} != {pending["id"], other_pending["id"]}:
        raise RuntimeError("the applicant cursor did not paginate across guilds")
    expect_http(403, lambda: request(worker, queue, token=applicant))
    expect_http(403, lambda: request(worker, chat, token=applicant))
    expect_http(403, lambda: request(worker, base + "/join", token=applicant, method="POST"))
    item = f"{queue}/{pending['id']}"
    expect_http(403, lambda: request(worker, item, {"decision": "approve"}, other_owner, "PATCH"))
    expect_http(409, lambda: request(worker, item, {"decision": "approve"}, owner, "PATCH"))
    if request(entry, queue, token=owner)["applications"] != [pending]:
        raise RuntimeError("the capacity conflict did not preserve the pending application")

    notices = request(worker, "/v1/social/notifications", token=owner)
    recorded = [notice["data"]["data"] for notice in notices if notice["kind"] == "guild_application"]
    if len(recorded) != 1 or recorded[0]["application_id"] != pending["id"] or recorded[0]["account_id"] != identity:
        raise RuntimeError("the reviewer did not receive exactly one notification")
    request(worker, item, {"decision": "reject"}, owner, "PATCH")
    request(entry, item, {"decision": "reject"}, owner, "PATCH")
    expect_http(409, lambda: request(entry, item, {"decision": "approve"}, owner, "PATCH"))

    change_capacity(2)
    data = {"account_id": identity, "reason": "record supported application"}
    submitted = request(entry, admin_queue, data, admin, request_key="guild-submit-on-behalf")
    if submitted["id"] == pending["id"] or submitted != request(
            worker, admin_queue, data, admin, request_key="guild-submit-on-behalf"):
        raise RuntimeError("on-behalf submission did not create a fresh retriable application")
    if request(worker, admin_queue, token=admin)["applications"] != [submitted]:
        raise RuntimeError("the operator queue did not include the on-behalf application")
    decision_path = admin_queue + "/" + submitted["id"]
    decision = {"decision": "approve", "reason": "checked account request"}
    request(worker, decision_path, decision, admin, "PATCH", "guild-approved-on-behalf")
    request(entry, decision_path, decision, admin, "PATCH", "guild-approved-on-behalf")
    joined = request(entry, "/v1/guilds/current", token=applicant)["guild"]
    if joined["id"] != guild or joined["size"] != 2 or request(worker, mine, token=applicant)["applications"]:
        raise RuntimeError("approval did not create the membership and close the other pending requests")
    if request(worker, other_queue, token=other_owner)["applications"]:
        raise RuntimeError("the other guild still sees a request from an admitted member")
    request(worker, chat, {"body": "Approved member welcome"}, applicant, request_key="guild-application-chat")

    outcomes = request(worker, "/v1/social/notifications", token=applicant)
    states = [(notice["kind"], notice["data"]["data"]["application_id"]) for notice in outcomes
              if notice["kind"] in {"guild_application_rejected", "guild_application_approved"}]
    if states != [("guild_application_rejected", pending["id"]), ("guild_application_approved", submitted["id"])]:
        raise RuntimeError("the applicant's outcomes changed on retry or were delivered out of order")
    audit = request(entry, f"/v1/admin/audit?target={guild}&action=decide_guild_application", token=admin)
    if len(audit) != 1 or audit[0]["details"]["reason"] != decision["reason"]:
        raise RuntimeError("the operator decision was missing its single audited receipt")

    request(entry, base, token=owner, method="DELETE")
    request(worker, decision_path, decision, admin, "PATCH", "guild-approved-on-behalf")
    expect_http(404, lambda: request(worker, admin_queue, token=admin))

    pending = request(worker, other_queue, token=applicant, method="POST")
    admin_other = f"/v1/admin/guilds/{other}"
    current = request(entry, admin_other, token=admin)
    data = {"accounts": [identity], "revision": current["revision"], "reason": "validated direct admission"}
    request(entry, admin_other + "/members", data, admin, request_key="guild-application-direct-admission")
    if request(worker, mine, token=applicant)["applications"] or request(entry, other_queue, token=other_owner)["applications"]:
        raise RuntimeError("direct admission left a pending application in a queue")
    request(entry, f"{other_queue}/{pending['id']}", {"decision": "approve"}, other_owner, "PATCH")
    request(worker, f"/v1/guilds/{other}", token=other_owner, method="DELETE")
    print("Guild applications verified across hosts: cursors, capacity, private chat authorization, notices and audited replay.")
