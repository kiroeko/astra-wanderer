"""Live account segment membership and targeted configuration across two hosts."""

from datetime import datetime
import hashlib
import secrets
from urllib.parse import urlencode


def check_segments(entry, host, admin, *, request, expect_http):
    suffix = secrets.token_hex(6)

    def register(origin, name):
        identity = {"email": f"{name}@example.test", "password": secrets.token_hex(24)}
        account = request(origin, "/v1/accounts", dict(identity, display_name=name))
        token = request(origin, "/v1/sessions", identity)["access_token"]
        return account, token

    first = register(entry, f"segment-a-{suffix}")
    second = register(host, f"segment-b-{suffix}")

    def rollout_bucket(key, account):
        digest = hashlib.sha256(f"{key}:{account['id']}".encode()).digest()
        return int.from_bytes(digest[:8], "big") % 100

    for index in range(100):
        key = f"segment-fixture-{suffix}-{index}"
        first_bucket, second_bucket = rollout_bucket(key, first[0]), rollout_bucket(key, second[0])
        if first_bucket != second_bucket:
            break
    else:
        raise RuntimeError("cannot select two distinct rollout buckets for the fixture")
    (eligible, eligible_token), (excluded, excluded_token) = (
        (first, second) if first_bucket < second_bucket else (second, first)
    )
    cutoff = min(first_bucket, second_bucket) + 1

    catalog_path = "/v1/admin/segments"
    config_catalog_path = "/v1/admin/config-segments"
    segment = "character-owners"
    count_path = f"{catalog_path}/{segment}/count"
    member_path = f"{catalog_path}/{segment}/members"
    catalog = request(entry, catalog_path, token=admin)
    if (catalog != request(host, config_catalog_path, token=admin) or
            {row["id"] for row in catalog["segments"]} != {segment, "guest-players", "recent-players"} or
            any(set(row) != {"id", "description"} or not row["description"] for row in catalog["segments"])):
        raise RuntimeError("game hosts did not register the same public segment metadata")
    for path in (catalog_path, config_catalog_path, member_path, count_path):
        expect_http(403, lambda: request(entry, path, token=eligible_token))
    expect_http(404, lambda: request(host, f"{catalog_path}/unknown-segment/count", token=admin))
    expect_http(400, lambda: request(host, f"{member_path}?limit=1&limit=2", token=admin))
    check_segment_permissions(entry, host, admin, suffix, count_path, member_path, catalog,
                              request=request, expect_http=expect_http)

    baseline = request(entry, count_path, token=admin)["count"]
    request(host, "/v1/characters", {"name": "Outside rollout", "template": "vanguard"}, excluded_token)

    def membership(origin):
        members = []
        after = ""
        for _ in range(100):
            query = urlencode({"after": after, "limit": 8})
            page = request(origin, f"{member_path}?{query}", token=admin)
            if datetime.fromisoformat(page["as_of"]).tzinfo is None:
                raise RuntimeError("segment pages must have an as-of time with an offset")
            for member in page["members"]:
                if set(member) != {"id", "display_name", "created_at"}:
                    raise RuntimeError("segment membership returned private account fields")
                members.append(member["id"])
            after = page.get("next")
            if not after:
                break
        else:
            raise RuntimeError("the operator segment directory did not terminate")
        if members != sorted(set(members)):
            raise RuntimeError("segment pages repeated or reordered accounts")
        return members

    before = membership(entry)
    if excluded["id"] not in before or eligible["id"] in before:
        raise RuntimeError("the operator directory disagreed with live character ownership")

    config_path = "/v1/admin/configs"
    game_path = f"/v1/configs/{key}"
    base = {"key": key, "effective_at": "2020-02-01T00:00:00Z", "rollout_percent": 100,
            "value": {"theme": "baseline"}}
    public_default = request(entry, config_path, base, admin, request_key=f"{suffix}-base")
    targeted = dict(base, effective_at="2021-02-01T00:00:00Z", rollout_percent=cutoff, segment_id=segment,
                    value={"theme": "segmented"})
    target_key = f"{suffix}-target"
    expect_http(400, lambda: request(host, config_path, dict(targeted, segment_id="unknown-segment"),
                                    admin, request_key=target_key))
    receipt = request(host, config_path, targeted, admin, request_key=target_key)
    if receipt["segment_id"] != segment or request(entry, config_path, targeted, admin, request_key=target_key) != receipt:
        raise RuntimeError("the operator release lost its audience or cross-host idempotency")
    expect_http(409, lambda: request(entry, config_path, dict(targeted, segment_id="recent-players"),
                                    admin, request_key=target_key))
    for server in (entry, host):
        for token in (eligible_token, excluded_token):
            if request(server, game_path, token=token) != public_default:
                raise RuntimeError("a nonmember or out-of-bucket account received the targeted release")

    request(entry, "/v1/characters", {"name": "Joined audience", "template": "vanguard"}, eligible_token)
    for server in (entry, host):
        count = request(server, count_path, token=admin)
        if count["count"] != baseline + 2 or datetime.fromisoformat(count["as_of"]).tzinfo is None:
            raise RuntimeError("segment count did not reflect committed character creation")
        if eligible["id"] not in membership(server):
            raise RuntimeError("new character owner was not listed on both hosts")
        public_release = {field: value for field, value in receipt.items() if field != "segment_id"}
        if (request(server, game_path, token=eligible_token) != public_release or
                request(server, game_path, token=excluded_token) != public_default):
            raise RuntimeError("live membership and the stable percentage did not select the expected release")
        if find_player_release(server, eligible_token, key, request=request) != public_release:
            raise RuntimeError("player config pagination exposed or failed to apply the targeted release")
    first_page = request(entry, f"{member_path}?limit=1", token=admin)
    next_query = urlencode({"after": first_page["next"], "limit": 1})
    next_page = request(host, f"{member_path}?{next_query}", token=admin)
    if (next_page["as_of"] != first_page["as_of"] or
            next_page["members"][0]["id"] <= first_page["members"][0]["id"]):
        raise RuntimeError("members cursor did not preserve its ordering and cutoff across hosts")
    expect_http(400, lambda: request(host, f"{catalog_path}/recent-players/members?{next_query}", token=admin))

    history = [row for row in request(entry, config_path, token=admin) if row["key"] == key]
    if history != [receipt, public_default]:
        raise RuntimeError("operator history lost the audience or duplicated publication")
    audits = [row["details"] for row in request(host, "/v1/admin/audit", token=admin)
              if row["target"] == key and row["action"] == "publish_config"]
    if (len(audits) != 2 or
            {"id": receipt["id"], "segment_id": segment, "rollout_percent": cutoff} not in audits):
        raise RuntimeError("the targeted release has no unique audience-specific audit record")
    print("Operator segments, live character ownership, private config audiences and cross-host rollout verified.")


def find_player_release(server, token, key, *, request):
    after = ""
    for _ in range(100):
        page = request(server, f"/v1/configs?{urlencode({'limit': 32, 'after': after})}", token=token)
        for item in page["items"]:
            if item["key"] == key:
                return item
        after = page.get("next")
        if not after:
            return None
    raise RuntimeError("the player config directory did not terminate")


def check_segment_permissions(entry, host, admin, suffix, count_path, member_path, catalog, *, request, expect_http):
    staff_path = "/v1/admin/staff/invitations"
    username = f"segments-{suffix}"
    password = secrets.token_hex(24)
    invitation = request(entry, staff_path, {"username": username, "display_name": "Segment reader",
                                              "role": "operator"}, admin)
    request(host, f"{staff_path}/redeem", {"code": invitation["code"], "password": password})
    staff = request(host, "/v1/admin/sessions", {"identifier": username, "password": password})
    staff_token = staff["access_token"]
    template_path = "/v1/admin/acl/templates"
    template = request(entry, template_path, {"key": username, "name": "Segment reader", "description": "Read fixture counts",
                                              "permissions": ["segments.read"]}, admin)
    request(entry, f"/v1/admin/accounts/{staff['id']}/access", {"previous": "", "template": username}, admin, "PATCH")
    if request(host, "/v1/admin/segments", token=staff_token) != catalog:
        raise RuntimeError("segment catalog denied the scoped reader")
    request(host, count_path, token=staff_token)
    expect_http(403, lambda: request(host, member_path, token=staff_token))
    expect_http(403, lambda: request(host, "/v1/admin/config-segments", token=staff_token))

    template["permissions"] = ["segments.read", "accounts.read"]
    template = request(entry, f"{template_path}/{username}", template, admin, "PUT")
    request(host, member_path, token=staff_token)
    template["permissions"] = ["configs.read"]
    request(entry, f"{template_path}/{username}", template, admin, "PUT")
    if request(host, "/v1/admin/config-segments", token=staff_token) != catalog:
        raise RuntimeError("the config catalog incorrectly required segment directory permission")
    expect_http(403, lambda: request(host, count_path, token=staff_token))
