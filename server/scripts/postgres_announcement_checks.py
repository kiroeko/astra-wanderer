"""Exercise operator announcements and player inboxes across real hosts."""

import json
import secrets
import time
from urllib.parse import urlencode

from postgres_live_recovery import _LiveStream


ANNOUNCEMENTS = "/v1/admin/announcements"
OPERATOR_INBOX = "/v1/admin/notifications"
PLAYER_INBOX = "/v1/social/notifications"


def wait_for_announcement(origin, item, operator, request):
    deadline = time.monotonic() + 8
    while time.monotonic() < deadline:
        state = request(origin, f"{ANNOUNCEMENTS}/{item}", token=operator)
        if state["status"] == "complete":
            return state
        time.sleep(0.05)
    raise RuntimeError("The announcement did not finish writing inbox entries.")


def _inbox_announcement(origin, token, announcement, request):
    return [item for item in request(origin, PLAYER_INBOX, token=token)
            if item["kind"] == "announcement" and item["data"]["data"]["announcement_id"] == announcement]


def _read_notice_signal(stream):
    for _ in range(8):
        kind, _ = stream.read("rooms", "notifications", "matchmaking")
        if kind == "notifications":
            return
    raise RuntimeError("The open player stream did not see the inbox change.")


def check_announcements(binary, native, directory, env, username, password, *,
                        start_host, request, expect_http, create_player):
    with start_host(binary, native, directory, env, "announcement-entry") as entry:
        with start_host(binary, native, directory, env, "announcement-worker") as worker:
            token = request(entry, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
            _exercise_announcements(entry, worker, token, request, expect_http, create_player)
    print("Operator announcements: cross-host live wake, targeted and all-account delivery, retry, removal, and player inbox verified.")


def _exercise_announcements(entry, worker, operator, request, expect_http, create_player):
    member, owner = create_player(entry, "announcement-member")
    peer, peer_character = create_player(worker, "announcement-peer")
    identity = owner["account_id"]
    key = "announcement-" + secrets.token_hex(7)
    target = {"audience": "account", "account_id": identity, "title": "收件箱验收", "body": key}
    with _LiveStream(entry, "/v1/live", member) as stream:
        stream.read("ready")
        expect_http(403, lambda: request(worker, ANNOUNCEMENTS, target, peer, request_key=key))
        created = request(worker, ANNOUNCEMENTS, target, operator, request_key=key)
        replay = request(entry, ANNOUNCEMENTS, target, operator, request_key=key)
        if replay["id"] != created["id"]:
            raise RuntimeError("The other node created a second announcement for the same request.")
        expect_http(409, lambda: request(entry, ANNOUNCEMENTS, dict(target, body="another text"),
                                         operator, request_key=key))
        _read_notice_signal(stream)
        if wait_for_announcement(entry, created["id"], operator, request)["delivered"] != 1:
            raise RuntimeError("A one-account announcement did not write exactly one inbox entry.")
        first = _inbox_announcement(entry, member, created["id"], request)
        if (len(first) != 1 or first[0]["data"] != {"format_version": 1, "data": {
                "announcement_id": created["id"], "title": target["title"], "body": key}}
                or _inbox_announcement(worker, peer, created["id"], request)):
            raise RuntimeError("The target payload or recipient boundary was incorrect.")

        lookup = urlencode({"account_id": identity, "limit": 1})
        notices = request(worker, f"{OPERATOR_INBOX}?{lookup}", token=operator)["notifications"]
        if len(notices) != 1 or notices[0]["id"] != str(first[0]["id"]) or notices[0]["kind"] != "announcement":
            raise RuntimeError("The operator could not locate the recipient's announcement.")
        notice_path = f"{OPERATOR_INBOX}/{notices[0]['id']}"
        request(worker, notice_path, {"reason": "双宿主验收"}, operator, "DELETE")
        request(entry, notice_path, {"reason": "重复验收"}, operator, "DELETE")
        _read_notice_signal(stream)
        tombstone = request(entry, notice_path, token=operator)
        if not tombstone.get("deleted_at") or _inbox_announcement(entry, member, created["id"], request):
            raise RuntimeError("Removal did not hide the player notice or preserve the operator tombstone.")
        audit = request(entry, "/v1/admin/audit?" + urlencode({"target": notices[0]["id"], "action": "delete_notification"}),
                        token=operator)
        if len(audit) != 1 or audit[0]["details"]["account_id"] != identity or key in json.dumps(audit):
            raise RuntimeError("Notification removal was not atomic, redacted and idempotent.")

    count = request(entry, "/v1/admin/dashboard", token=operator)["accounts"]
    broadcast = {"audience": "all", "title": "全服验收", "body": key + "-all"}
    sent = request(entry, ANNOUNCEMENTS, broadcast, operator, request_key=key + "-all")
    newcomer, _ = create_player(worker, "announcement-new")
    result = wait_for_announcement(worker, sent["id"], operator, request)
    recipients = [(entry, member), (worker, peer)]
    if (result["delivered"] != count
            or any(len(_inbox_announcement(origin, user, sent["id"], request)) != 1 for origin, user in recipients)
            or _inbox_announcement(worker, newcomer, sent["id"], request)):
        raise RuntimeError("The all-account announcement did not honor its publication cutoff.")
    page = request(worker, f"{ANNOUNCEMENTS}?limit=1", token=operator)
    following = request(entry, f"{ANNOUNCEMENTS}?limit=1&before={page['next']}", token=operator)
    if (page["announcements"][0]["id"], following["announcements"][0]["id"]) != (sent["id"], created["id"]):
        raise RuntimeError("Announcement history did not page consistently across hosts.")
    peer_notice = request(entry, f"{OPERATOR_INBOX}?" + urlencode({"account_id": peer_character["account_id"]}),
                          token=operator)["notifications"]
    if len(peer_notice) != 1 or peer_notice[0]["kind"] != "announcement":
        raise RuntimeError("The operator's recipient filter returned the wrong persisted inbox.")
