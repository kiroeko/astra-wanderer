"""Check the operator storage workflow across two actual Windows hosts."""

import json
import secrets
from urllib.parse import urlencode


def check_operator_storage(entry, worker, operator, *, request, expect_http, create_player):
    owner_token, owner = create_player(entry, "operator-storage-owner")
    peer_token, peer = create_player(worker, "operator-storage-peer")
    owner_id, peer_id = owner["account_id"], peer["account_id"]
    key = "ops-storage-" + secrets.token_hex(5)
    base = "/v1/admin/storage"
    target = f"{base}/objects/preferences/{owner_id}/{key}"
    player_path = f"/v1/storage/preferences/{key}"
    private_policy = {"read_access": 2, "server_write_only": True}
    indexed = f"{base}/preferences/query"

    collections = request(entry, f"{base}/collections", token=operator)["collections"]
    preferences = next((item for item in collections if item["key"] == "preferences"), None)
    if preferences is None or {"name": "volume", "path": "audio.volume", "kind": "number"} not in preferences["indexes"]:
        raise RuntimeError("The operator could not discover the committed volume index.")

    marker = "private-value-" + secrets.token_hex(6)
    initial = {"audio": {"volume": 38}, "serial": 9007199254740993, "marker": marker}
    create = {"revision": "", "value": initial, "reason": "修正玩家设置", "policy": private_policy}
    written = request(entry, target, create, operator, "PUT", request_key=key + "-create")
    if request(worker, target, create, operator, "PUT", request_key=key + "-create") != written:
        raise RuntimeError("The second host did not return the original storage receipt.")
    request(worker, player_path, {"value": {"audio": {"volume": 38}}}, peer_token, "PUT")
    detail = request(worker, target, token=operator)
    if (detail["value"] != initial or detail["revision"] != written["revision"] or detail["policy"] != private_policy
            or "9007199254740993" not in detail["value_json"]):
        raise RuntimeError("The other host lost the exact private value, policy, or revision.")
    expect_http(404, lambda: request(entry, player_path, token=owner_token))
    expect_http(403, lambda: request(worker, target, token=owner_token))

    page_path = f"{base}/objects?" + urlencode({"collection": "preferences", "key": key, "limit": 1})
    first = request(entry, page_path, token=operator)
    second = request(worker, page_path + "&" + urlencode({"after": first["next"]}), token=operator)
    hits = first["objects"] + second["objects"]
    if len(hits) != 2 or {hit["owner_id"] for hit in hits} != {owner_id, peer_id} or second.get("next"):
        raise RuntimeError("The operator cursor did not visit each owner exactly once.")
    expect_http(400, lambda: request(
        worker, page_path + "&" + urlencode({"owner_id": owner_id, "after": first["next"]}), token=operator))

    reader_email, reader_password = f"{key}@example.test", secrets.token_hex(20)
    reader = request(entry, "/v1/accounts", {"email": reader_email, "password": reader_password,
                                             "display_name": "Storage reviewer"})
    request(entry, f"/v1/admin/accounts/{reader['id']}/role", {"role": "operator"}, operator, "PATCH")
    reviewer = request(worker, "/v1/admin/sessions", {"identifier": reader_email, "password": reader_password})["access_token"]
    if request(entry, target, token=reviewer)["revision"] != written["revision"]:
        raise RuntimeError("A read-only operator could not inspect the stored revision.")
    edit = {"revision": written["revision"], "value": {"audio": {"volume": 64}, "marker": marker}, "reason": "修正音量"}
    expect_http(403, lambda: request(worker, target, edit, reviewer, "PUT", request_key=key + "-denied"))
    delete = {"revision": written["revision"], "reason": "清理测试存档"}
    expect_http(403, lambda: request(worker, target, delete, reviewer, "DELETE", request_key=key + "-denied"))

    revised = request(worker, target, edit, operator, "PUT", request_key=key + "-update")
    expect_http(409, lambda: request(entry, target, edit, operator, "PUT", request_key=key + "-stale"))
    expect_http(409, lambda: request(entry, target, delete, operator, "DELETE", request_key=key + "-stale-delete"))
    index_query = {"index": "volume", "min": 63, "max": 65}
    result = request(entry, indexed + f"?owner_id={owner_id}", index_query, reviewer, "POST")
    if ([item["key"] for item in result["objects"]] != [key]
            or result["objects"][0]["policy"] != private_policy
            or result["objects"][0]["revision"] != revised["revision"]):
        raise RuntimeError("A write through the other host did not atomically update the private index or preserve policy.")
    delete["revision"] = revised["revision"]
    request(entry, target, delete, operator, "DELETE", request_key=key + "-delete")
    request(worker, target, delete, operator, "DELETE", request_key=key + "-delete")
    expect_http(404, lambda: request(entry, target, token=reviewer))
    if request(worker, indexed + f"?owner_id={owner_id}", index_query, reviewer, "POST")["objects"]:
        raise RuntimeError("The deleted storage object was still indexed.")
    if request(entry, player_path, token=peer_token)["value"] != {"audio": {"volume": 38}}:
        raise RuntimeError("Deleting one owner's object affected another owner with the same key.")

    audit_filter = urlencode({"target": owner_id, "limit": 20})
    audit = request(worker, f"/v1/admin/audit?{audit_filter}", token=operator)
    written_events = [row for row in audit if row["action"] in {"write_storage_object", "delete_storage_object"}]
    if ([row["action"] for row in written_events] != ["delete_storage_object", "write_storage_object", "write_storage_object"]
            or any(row["outcome"] != "success" or row["details"]["key"] != key for row in written_events)
            or marker in json.dumps(written_events)):
        raise RuntimeError("Storage audit replayed an operation, lost its target, or exposed the private value.")
    print("Operator storage: two hosts verified private reads, catalog and search, role checks, CAS, index refresh, and redacted audits.")
