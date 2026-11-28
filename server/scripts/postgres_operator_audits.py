"""Mode wins and asset reconciliation across two actual server processes."""

import json
import secrets
from urllib.error import HTTPError
from urllib.parse import urlencode


def check_operator_audits(entry, worker, admin, postgres, *, request, expect_http, create_player):
    player, first = create_player(entry, "ops-audit-first")
    _, second = create_player(worker, "ops-audit-second")
    check_mode_wins(entry, worker, admin, player, first, second, postgres, request, expect_http)
    check_asset_reconciliation(entry, worker, admin, player, first, postgres, request, expect_http)


def check_mode_wins(entry, worker, admin, player, first, second, postgres, request, expect_http):
    season, older = secrets.token_hex(16), secrets.token_hex(16)
    precise = "9007199254740993"
    postgres.exec("--quiet", "--set", f"season={season}", "--set", f"older={older}",
                  "--set", f"first={first['id']}", "--set", f"second={second['id']}", "--set", f"wins={precise}",
                  text=True, input="""
        INSERT INTO ranked_modes (mode_key) VALUES ('arena') ON CONFLICT DO NOTHING;
        INSERT INTO seasons (id, mode_key, name, starts_at, ends_at)
        VALUES (:'season', 'arena', 'Audit season', '2002-01-01 UTC', '2002-02-01 UTC'),
               (:'older', 'arena', 'Previous audit season', '2001-01-01 UTC', '2001-02-01 UTC');
        INSERT INTO leaderboard_scores (mode_key, season_id, character_id, wins)
        VALUES ('arena', '', :'first', :'wins'), ('arena', '', :'second', :'wins'),
               ('arena', :'season', :'first', 3), ('arena', :'season', :'second', 9);
        """)
    path = "/v1/admin/rankings/modes/arena"
    expect_http(403, lambda: request(entry, path + "/wins", token=player))
    expect_http(404, lambda: request(worker, "/v1/admin/rankings/modes/farm/wins", token=admin))
    first_page = request(entry, path + "/wins?limit=1", token=admin)
    cursor = first_page["next_cursor"]
    other_page = request(worker, path + "/wins?" + urlencode({"limit": 1, "after": cursor}), token=admin)
    rows = first_page["entries"] + other_page["entries"]
    if ([row["character_id"] for row in rows] != sorted([first["id"], second["id"]]) or
            [row["rank"] for row in rows] != [1, 2] or any(row["wins"] != precise for row in rows)):
        raise RuntimeError("operator mode wins rounded a score or changed the tie order across hosts")
    expect_http(400, lambda: request(worker, path + "/wins?" + urlencode({"season": season, "after": cursor}), token=admin))
    exact = request(worker, path + "/wins?" + urlencode({"season": season, "character_id": first["id"]}), token=admin)
    if exact["entries"] != [{"rank": 2, "character_id": first["id"], "name": first["name"], "wins": "3"}]:
        raise RuntimeError("the character's historical win total did not retain its absolute rank")
    if request(entry, path + "/wins?" + urlencode({"season": older, "character_id": first["id"]}), token=admin)["entries"]:
        raise RuntimeError("a character has a result on the wrong season")
    found = set()
    cursor = ""
    while True:
        history = request(worker, path + "/seasons?" + urlencode({"limit": 1, "after": cursor}), token=admin)
        for row in history["seasons"]:
            if row["id"] in found:
                raise RuntimeError("season paging repeated an earlier entry")
            found.add(row["id"])
        cursor = history.get("next_cursor")
        if not cursor:
            break
    if not {season, older} <= found:
        raise RuntimeError("operator mode wins could not discover both historical seasons")
    print("Operator mode wins preserved precise lifetime and historical scores, rank, and cross-host pagination.")


def check_asset_reconciliation(entry, worker, admin, player, character, postgres, request, expect_http):
    account_id, character_id = character["account_id"], character["id"]
    assets = f"/v1/admin/characters/{character_id}"
    path = assets + "/reconciliation"

    def grant(origin, currencies, item):
        request(origin, assets + "/grants", {"currencies": currencies, "item": item, "reason": "Audit asset fixture"},
                admin, request_key=secrets.token_hex(16))

    grant(entry, {"gold": 23, "audit-ore": 8}, {"key": "audit-ore", "quantity": 7})
    normal = request(worker, path, token=admin)
    if normal["status"] != "balanced" or normal["repairable"] or normal["differences"]:
        raise RuntimeError("a legitimate grant appears out of balance")
    postgres.exec("--quiet", "--set", f"id={character_id}", text=True, input="""
        UPDATE wallets SET balance = 33 WHERE character_id = :'id' AND currency_key = 'gold';
        DELETE FROM wallets WHERE character_id = :'id' AND currency_key = 'audit-ore';
        DELETE FROM item_stacks WHERE character_id = :'id' AND item_key = 'audit-ore';
        """)
    report = request(entry, path, token=admin)
    if (report["status"] != "drift" or not report["repairable"] or
            {(row["kind"], row["asset"]): (row["actual"], row["expected"]) for row in report["differences"]} !=
            {("currency", "gold"): ("33", "23"), ("currency", "audit-ore"): ("0", "8"), ("item", "audit-ore"): ("0", "7")}):
        raise RuntimeError("reconciliation did not detect both wallet-only and ledger-only differences")
    expect_http(403, lambda: request(entry, path, token=player))
    reason, key = "Rebuild known balances from intact grants", secrets.token_hex(16)
    stale = {"revision": report["revision"], "reason": reason}
    expect_http(403, lambda: request(worker, path, stale, player, request_key=key))

    grant(worker, {"gold": 5}, {"key": "", "quantity": 0})
    expect_http(409, lambda: request(worker, path, stale, admin, request_key=key))
    current = request(worker, path, token=admin)
    ledger = request(entry, assets + "/ledger", token=admin)
    command = {"revision": current["revision"], "reason": reason}
    receipt = request(worker, path, command, admin, request_key=key)
    if (receipt != {"account_id": account_id, "character_id": character_id, "adjusted": 3} or
            request(entry, path, command, admin, request_key=key) != receipt or
            request(worker, assets + "/ledger", token=admin) != ledger):
        raise RuntimeError("repair was not idempotent or changed the source ledger")
    summary = request(entry, f"/v1/admin/accounts/{account_id}/reconciliation", token=admin)["characters"]
    inventory = request(worker, f"/v1/characters/{character_id}/inventory", token=player)
    if ([row["status"] for row in summary] != ["balanced"] or
            inventory != {"currencies": {"gold": 28, "audit-ore": 8}, "items": [{"key": "audit-ore", "quantity": 7}]}):
        raise RuntimeError("repaired inventory did not match the reconciled account report")
    audits = request(entry, f"/v1/admin/audit?target={character_id}&action=reconcile_character_assets", token=admin)
    if len(audits) != 1 or audits[0]["details"]["reason"] != reason:
        raise RuntimeError("cross-host replay lost or duplicated the repair audit")

    postgres.exec("--quiet", "--set", f"id={character_id}", text=True, input="""
        DELETE FROM asset_ledger WHERE character_id = :'id' AND source = 'grant' AND item_key = 'audit-ore';
        """)
    unverified = request(worker, path, token=admin)
    if unverified["status"] != "unverified" or unverified["repairable"] or "grant_evidence" not in unverified["issues"]:
        raise RuntimeError("the report accepted an incomplete grant ledger")
    try:
        request(entry, path, {"revision": unverified["revision"], "reason": "Verify rejection"},
                admin, request_key=secrets.token_hex(16))
    except HTTPError as error:
        if error.code != 409 or json.load(error)["code"] != "asset_reconciliation_unavailable":
            raise
    else:
        raise RuntimeError("an unverifiable ledger was used to rebuild the wallet")
    print("Operator asset reconciliation verified stale-report protection, immutable ledger, durable audit and missing-evidence refusal.")
