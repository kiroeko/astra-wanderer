"""Operator ranking workflows across two live hosts and the player API."""

import time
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
        INSERT INTO scoreboard_entries (board_id, window_id, participant_id, score, secondary_score, submissions)
        VALUES (:'board', 0, :'first', 30, 0, 2), (:'board', 0, :'second', 10, 0, 1);
        """)
    read = f"{root}/{definition['key']}"
    full = request(host, read, token=admin)
    filtered = request(entry, f"{read}?participant_id={players[1]}", token=admin)
    if [row["participant_id"] for row in full["entries"]] != players or len(filtered["entries"]) != 1:
        raise RuntimeError("the operator scoreboard and its participant filter disagreed")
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
    if rows[0]["participant_id"] != players[1] or rows[0]["score"] != 50 or rows[0]["submissions"] != 1 or "revision" in rows[0]:
        raise RuntimeError("score correction did not preserve the submission count and rerank the public board")
    current = request(host, f"{read}?participant_id={players[1]}", token=admin)["entries"][0]
    delete = {"window_id": change["window_id"], "revision": current["revision"], "reason": "remove rejected result"}
    request(host, record, delete, admin, "DELETE", "rankings-smoke-delete-entry")
    if [row["participant_id"] for row in request(entry, public, token=player)["entries"]] != players[:1]:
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
    visible = request(host, f"{public}/leaderboard", token=peer)["ranks"]
    rejected = request(host, f"{ranks}?character_id={players[0]}", token=admin)["entries"][0]
    own_entry = request(host, f"{public}/entries?character_id={players[0]}", token=player)
    if ([row["character_id"] for row in visible] != players[1:] or not rejected["disqualified"] or rejected.get("rank")
            or not own_entry["disqualified"] or own_entry["attempts_used"] != 2):
        raise RuntimeError("disqualification failed to separate the operator and player views")
    expect_http(409, lambda: request(host, f"{public}/entries", {"character_id": players[0]}, player))
    print("Verified operator scoreboard lifecycle and tournament rank moderation across two hosts.")

    check_historical_scoreboard(entry, host, admin, postgres, players, player, request, expect_http)
    check_historical_tournament(entry, host, admin, postgres, sibling, players, (player, peer), request, expect_http)
    print("Verified audited historical rank corrections, public reordering, and unchanged tournament settlement across two hosts.")


def check_historical_scoreboard(entry, host, admin, postgres, players, player, request, expect_http):
    root = "/v1/admin/scoreboards"
    key = "ops-historical-score"
    offset = (int(postgres.now().timestamp()) + 1800) % 3600
    board = request(entry, root, {"key": key, "name": "Closed score window", "order": "descending", "rule": "best",
                                 "reset_seconds": 3600, "reset_offset_seconds": offset, "reason": "set up archived rankings"}, admin,
                    request_key="rankings-smoke-create-history")
    postgres.exec("--quiet", "--set", f"board={board['id']}", text=True, input="""
        UPDATE scoreboards SET created_at = statement_timestamp() - INTERVAL '3 hours' WHERE id = :'board';
        """)
    windows = request(host, f"{root}/{key}/windows", token=admin)
    closed, adjacent = [window["id"] for window in windows["closed"][:2]]
    current = windows["current"]["id"]
    postgres.exec("--quiet", "--set", f"board={board['id']}", "--set", f"first={players[0]}",
                  "--set", f"second={players[1]}", "--set", f"closed={closed}",
                  "--set", f"adjacent={adjacent}", "--set", f"current={current}", text=True, input="""
        INSERT INTO scoreboard_entries (board_id, window_id, participant_id, score, secondary_score, submissions)
        VALUES (:'board', :closed, :'first', 30, 0, 2), (:'board', :closed, :'second', 10, 0, 1),
               (:'board', :adjacent, :'second', 42, 0, 1), (:'board', :current, :'second', 66, 0, 1);
        """)
    read = f"{root}/{key}?window={closed}&participant_id={players[1]}"
    original = request(entry, read, token=admin)["entries"][0]
    write = f"{root}/{board['id']}/entries/{players[1]}"
    change = {"historical": True, "window_id": closed, "revision": original["revision"], "score": 30,
              "secondary_score": 5, "reason": "verify historical tiebreak"}
    active_change = {k: v for k, v in change.items() if k != "historical"}
    expect_http(409, lambda: request(host, write, active_change, admin, "PUT", "history-score-normal"))
    expect_http(409, lambda: request(host, write, dict(change, window_id=current), admin, "PUT", "history-score-open"))
    expect_http(403, lambda: request(host, write, change, player, "PUT", "history-score-player"))
    with ThreadPoolExecutor(max_workers=2) as pool:
        writes = [pool.submit(request, node, write, change, admin, "PUT", "history-score-correct") for node in (entry, host)]
        for done in writes:
            done.result()
    expect_http(409, lambda: request(host, write, change, admin, "PUT", "history-score-stale"))

    public = f"/v1/scoreboards/{key}"
    page = request(host, f"{public}?window={closed}&limit=1", token=player)
    next_query = urlencode({"window": closed, "after": page["next_cursor"], "limit": 1})
    tail = request(entry, f"{public}?{next_query}", token=player)
    around = request(host, f"{public}/around/{players[1]}?window={closed}", token=player)
    corrected = request(host, read, token=admin)["entries"][0]
    if ((page["entries"][0]["participant_id"], page["entries"][0]["rank"], page["entries"][0]["secondary_score"])
            != (players[1], 1, 5) or (tail["entries"][0]["participant_id"], tail["entries"][0]["rank"]) != (players[0], 2)
            or [row["participant_id"] for row in around["entries"]] != players[::-1]
            or corrected["submissions"] != 1 or corrected["revision"] == original["revision"]):
        raise RuntimeError("historical score publication disagreed across rank, pagination, or around-character reads")
    hide = {"historical": True, "window_id": closed, "revision": corrected["revision"], "reason": "hide invalid result"}
    request(host, write, hide, admin, "DELETE", "history-score-hide")
    request(entry, write, hide, admin, "DELETE", "history-score-hide")
    visible = request(entry, f"{public}?window={closed}", token=player)["entries"]
    earlier = request(host, f"{public}?window={adjacent}", token=player)["entries"]
    live = request(entry, f"{public}?window={current}", token=player)["entries"]
    if [row["participant_id"] for row in visible] != players[:1] or earlier[0]["score"] != 42 or live[0]["score"] != 66:
        raise RuntimeError("historical score was not hidden or affected a different window")
    for action, body in (("correct_historical_scoreboard_entry", change), ("hide_historical_scoreboard_entry", hide)):
        check_historical_audit(host, admin, request, board["id"], action, players[1], body["reason"], subject_field="participant_id")


def check_historical_tournament(entry, host, admin, postgres, instance, players, tokens, request, expect_http):
    public = f"/v1/tournaments/{instance}"
    ranks = f"/v1/admin/tournaments/{instance}/rankings"
    for node, token, player in zip((entry, host), tokens, players, strict=True):
        request(node, f"{public}/entries", {"character_id": player}, token)
    postgres.exec("--quiet", "--set", f"instance={instance}", "--set", f"first={players[0]}", text=True, input="""
        UPDATE tournament_entries SET wins = CASE WHEN character_id = :'first' THEN 2 ELSE 1 END, attempts_used = 4
        WHERE tournament_id = :'instance';
        """)
    filter_entry = f"{ranks}?character_id={players[1]}"
    original = request(entry, filter_entry, token=admin)["entries"][0]
    path = f"{ranks}/{players[1]}"
    repair = {"historical": True, "wins": "3", "revision": original["revision"], "reason": "fix published placements"}
    expect_http(409, lambda: request(host, path, repair, admin, "PUT", "history-tournament-open"))
    postgres.exec("--quiet", "--set", f"instance={instance}", text=True, input="""
        UPDATE tournaments SET starts_at = statement_timestamp() - INTERVAL '2 days',
        ends_at = statement_timestamp() - INTERVAL '1 day' WHERE id = :'instance';
        """)
    deadline = time.monotonic() + 15
    while True:
        page = request(host, filter_entry, token=admin)
        if page["tournament"].get("settled_at"):
            break
        if time.monotonic() >= deadline:
            raise RuntimeError("the actual host did not settle the historical tournament")
        time.sleep(0.2)
    settlement = page["tournament"]
    if settlement["winner"] != players[0] or not page["historical_editable"] or page["editable"]:
        raise RuntimeError("settled tournament exposed the wrong winner or moderation mode")
    deadline = time.monotonic() + 10
    before = tournament_reward_rows(postgres, instance)
    while not before and time.monotonic() < deadline:
        time.sleep(0.2)
        before = tournament_reward_rows(postgres, instance)
    if before != [f"{players[0]}|1"]:
        raise RuntimeError("original tournament winner did not receive the real reward")
    expect_http(409, lambda: request(entry, path, {k: v for k, v in repair.items() if k != "historical"},
                                      admin, "PUT", "history-tournament-normal"))
    expect_http(400, lambda: request(entry, path, dict(repair, wins="5"), admin, "PUT", "history-tournament-over-attempts"))
    request(entry, path, repair, admin, "PUT", "history-tournament-correct")
    request(host, path, repair, admin, "PUT", "history-tournament-correct")
    expect_http(409, lambda: request(host, path, repair, admin, "PUT", "history-tournament-stale"))
    revised = request(host, filter_entry, token=admin)["entries"][0]
    board = request(entry, f"{public}/leaderboard", token=tokens[0])["ranks"]
    if ([row["character_id"] for row in board] != players[::-1] or board[0]["wins"] != 3
            or revised["rank"] != 1 or revised["attempts_used"] != "4"):
        raise RuntimeError("historical tournament correction did not change the published placement")

    first_path = f"{ranks}/{players[0]}"
    winner = request(entry, f"{ranks}?character_id={players[0]}", token=admin)["entries"][0]
    hide = {"historical": True, "revision": winner["revision"], "reason": "hide publication of past placement"}
    request(host, first_path, hide, admin, "DELETE", "history-tournament-hide")
    request(entry, first_path, hide, admin, "DELETE", "history-tournament-hide")
    public_board = request(host, f"{public}/leaderboard", token=tokens[1])["ranks"]
    operator_first = request(entry, f"{ranks}?limit=1", token=admin)
    operator_second = request(host, f"{ranks}?{urlencode({'after': operator_first['next_cursor'], 'limit': 1})}", token=admin)
    hidden = operator_second["entries"][0]
    official = request(entry, f"{public}/entries?character_id={players[0]}", token=tokens[0])
    raw_second = request(host, f"{public}/entries?character_id={players[1]}", token=tokens[1])
    if ([row["character_id"] for row in public_board] != players[1:] or operator_second["tournament"] != settlement
            or hidden["character_id"] != players[0] or not hidden["historical_hidden"] or hidden["disqualified"]
            or hidden.get("rank") or official["disqualified"] or official["attempts_used"] != 4
            or raw_second["wins"] != 1 or tournament_reward_rows(postgres, instance) != before):
        raise RuntimeError("hiding the settled placement affected official entry, tournament facts or reward")
    check_historical_audit(host, admin, request, instance, "correct_historical_tournament_rank", players[1], repair["reason"])
    check_historical_audit(entry, admin, request, instance, "hide_historical_tournament_entry", players[0], hide["reason"])


def tournament_reward_rows(postgres, instance):
    result = postgres.exec("--quiet", "--tuples-only", "--no-align", "--set", f"instance={instance}",
                           capture_output=True, text=True, input="""
        SELECT l.character_id, d.delta FROM asset_ledger l JOIN asset_ledger_wallet_deltas d ON d.ledger_id = l.id
        WHERE l.source = 'tournament' AND l.receipt_id = :'instance' AND d.currency_key = 'gold'
        ORDER BY l.character_id;
        """)
    return result.stdout.strip().splitlines()


def check_historical_audit(host, admin, request, target, action, player, reason, *, subject_field="character_id"):
    query = urlencode({"target": target, "action": action})
    audit = request(host, f"/v1/admin/audit?{query}", token=admin)
    if len(audit) != 1 or audit[0]["details"]["reason"] != reason or audit[0]["details"]["change"][subject_field] != player:
        raise RuntimeError(f"cross-host replay did not retain exactly one audit for {action}")
