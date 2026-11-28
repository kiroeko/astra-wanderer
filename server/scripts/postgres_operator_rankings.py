"""Operator ranking workflows across two live hosts and the player API."""

from concurrent.futures import ThreadPoolExecutor
from datetime import timedelta
from urllib.parse import urlencode


def check_operator_rankings(entry, host, admin, postgres, *, request, expect_http, create_player):
    player, first = create_player(entry, "ranking-first")
    peer, second = create_player(host, "ranking-second")
    players = [first["id"], second["id"]]
    root = "/v1/admin/scoreboards"
    definition = {"key": "ops-score-test", "name": "Operator score test", "order": "descending", "rule": "best",
                  "reason": "set up preview rankings"}
    with ThreadPoolExecutor(max_workers=2) as pool:
        first_create = pool.submit(request, entry, root, definition, admin, request_key="rankings-smoke-create")
        second_create = pool.submit(request, host, root, definition, admin, request_key="rankings-smoke-create")
        board = first_create.result()
        if second_create.result()["id"] != board["id"]:
            raise RuntimeError("concurrent cross-host creation changed the board instance")
    expect_http(403, lambda: request(entry, root, token=player))
    if board["id"] not in {item["id"] for item in request(host, root, token=admin)["boards"]}:
        raise RuntimeError("the scoreboard directory could not find the newly created instance")

    # Trusted score submission is covered separately in Go. Establish fixture scores without exposing a player write route.
    postgres.exec("--quiet", "--set", f"board={board['id']}", "--set", f"first={players[0]}",
                  "--set", f"second={players[1]}", text=True, input="""
        INSERT INTO scoreboard_entries (board_id, window_id, character_id, score, secondary_score, submissions)
        VALUES (:'board', 0, :'first', 30, 0, 2), (:'board', 0, :'second', 10, 0, 1);
        """)
    read = f"{root}/{definition['key']}"
    full = request(host, read, token=admin)
    filtered = request(entry, f"{read}?character_id={players[1]}", token=admin)
    if [row["character_id"] for row in full["entries"]] != players or len(filtered["entries"]) != 1:
        raise RuntimeError("the operator scoreboard and its character filter disagreed")
    old = filtered["entries"][0]
    change = {"window_id": full["window"]["id"], "revision": old["revision"], "score": 50, "secondary_score": 2,
              "reason": "confirm timing from score log"}
    record = f"{root}/{board['id']}/entries/{players[1]}"
    request(entry, record, change, admin, "PUT", "rankings-smoke-correct")
    request(host, record, change, admin, "PUT", "rankings-smoke-correct")
    expect_http(409, lambda: request(host, record, dict(change, score=60), admin, "PUT", "rankings-smoke-correct"))
    expect_http(409, lambda: request(host, record, change, admin, "PUT", "rankings-smoke-stale"))
    public = f"/v1/scoreboards/{definition['key']}"
    rows = request(host, public, token=peer)["entries"]
    if rows[0]["character_id"] != players[1] or rows[0]["score"] != 50 or rows[0]["submissions"] != 1 or "revision" in rows[0]:
        raise RuntimeError("score correction did not preserve the submission count and rerank the public board")
    current = request(host, f"{read}?character_id={players[1]}", token=admin)["entries"][0]
    delete = {"window_id": change["window_id"], "revision": current["revision"], "reason": "remove rejected result"}
    request(host, record, delete, admin, "DELETE", "rankings-smoke-delete-entry")
    if [row["character_id"] for row in request(entry, public, token=player)["entries"]] != players[:1]:
        raise RuntimeError("deleted scoreboard record was still publicly ranked")
    removal = {"reason": "retire preview board"}
    request(host, f"{root}/{board['id']}", removal, admin, "DELETE", "rankings-smoke-delete")
    recreated = request(host, root, definition, admin, request_key="rankings-smoke-recreate")
    request(entry, f"{root}/{board['id']}", removal, admin, "DELETE", "rankings-smoke-delete")
    if recreated["id"] == board["id"] or request(entry, public, token=player)["board"]["id"] != recreated["id"]:
        raise RuntimeError("a deletion retry touched the recreated scoreboard")
    query = urlencode({"target": board["id"], "action": "correct_scoreboard_entry"})
    audit = request(host, f"/v1/admin/audit?{query}", token=admin)
    if len(audit) != 1 or audit[0]["details"]["reason"] != change["reason"]:
        raise RuntimeError("the second host did not see exactly one score correction audit")

    now = postgres.now()
    tournaments = "/v1/admin/tournaments"
    schedule = {"mode": "arena", "name": "Operator placement fixture", "starts_at": (now - timedelta(hours=1)).isoformat(),
                "ends_at": (now + timedelta(hours=1)).isoformat(), "reward_gold": 1, "reward_item": {"key": "", "quantity": 0},
                "max_entrants": 2, "max_attempts": 5}
    instance = request(entry, tournaments, schedule, admin)["id"]
    sibling = request(host, tournaments, dict(schedule, name="Operator catalog tie"), admin)["id"]
    catalog = "/v1/admin/rankings/tournaments"
    seen = set()
    after = ""
    while True:
        directory = request(host, f"{catalog}?{urlencode({'limit': 1, 'after': after})}", token=admin)
        for item in directory["tournaments"]:
            if item["id"] in seen:
                raise RuntimeError("tournament catalog repeated an entry across pages")
            seen.add(item["id"])
        after = directory.get("next_cursor")
        if not after:
            break
    if not {instance, sibling} <= seen:
        raise RuntimeError("tournament paging dropped instances with the same starting time")
    public = f"/v1/tournaments/{instance}"
    request(entry, f"{public}/entries", {"character_id": players[0]}, player)
    request(host, f"{public}/entries", {"character_id": players[1]}, peer)
    postgres.exec("--quiet", "--set", f"instance={instance}", "--set", f"first={players[0]}", text=True, input="""
        UPDATE tournament_entries SET wins = 2, attempts_used = 2
        WHERE tournament_id = :'instance' AND character_id = :'first';
        """)
    ranks = f"{tournaments}/{instance}/rankings"
    first_rank = request(entry, f"{ranks}?character_id={players[0]}", token=admin)["entries"][0]
    registered = f"{ranks}/{players[0]}"
    repair = {"wins": "1", "revision": first_rank["revision"], "reason": "remove duplicated win"}
    request(host, registered, repair, admin, "PUT", "rankings-smoke-win")
    request(entry, registered, repair, admin, "PUT", "rankings-smoke-win")
    repaired = request(entry, f"{ranks}?character_id={players[0]}", token=admin)["entries"][0]
    if repaired["wins"] != "1" or repaired["attempts_used"] != "2":
        raise RuntimeError("changing tournament wins changed the remaining attempt budget")
    disqualify = {"revision": repaired["revision"], "reason": "exclude invalid entry"}
    request(entry, registered, disqualify, admin, "DELETE", "rankings-smoke-disqualify")
    request(host, registered, disqualify, admin, "DELETE", "rankings-smoke-disqualify")
    visible = request(host, f"{public}/leaderboard", token=peer)
    rejected = request(host, f"{ranks}?character_id={players[0]}", token=admin)["entries"][0]
    own_entry = request(host, f"{public}/entries?character_id={players[0]}", token=player)
    if ([row["character_id"] for row in visible] != players[1:] or not rejected["disqualified"] or rejected.get("rank")
            or not own_entry["disqualified"] or own_entry["attempts_used"] != 2):
        raise RuntimeError("disqualification failed to separate the operator and player views")
    expect_http(409, lambda: request(host, f"{public}/entries", {"character_id": players[0]}, player))
    print("Verified operator scoreboard lifecycle and tournament rank moderation across two hosts.")
