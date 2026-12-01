"""Exercise scene streaming, vault authority, and deferred reports with Godot."""

from contextlib import ExitStack
from pathlib import Path
import os
import secrets
import subprocess
import sys
import time

from postgres_scenarios import request
from prepare_godot_fixture import prepare


TESTDATA = Path(__file__).resolve().parents[1] / "game" / "native" / "testdata"


def launch_args(godot, project, host, work, room, role, credentials, data_scope):
    appdata = work / "appdata" / data_scope
    appdata.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ, APPDATA=str(appdata), ASTRA_SKYWAY_ROLE=role, ASTRA_SKYWAY_MARKS=str(work),
               ASTRA_SKYWAY_HOST=host, ASTRA_SKYWAY_ROOM=room,
               ASTRA_SKYWAY_USERNAME=credentials["username"], ASTRA_SKYWAY_PASSWORD=credentials["password"])
    env.pop("ASTRA_SKYWAY_OPERATOR_TOKEN", None)
    return [godot, "--headless", "--path", project, "--max-fps", "90", "--script", TESTDATA / "godot-skyway-player.gd"], env


def room_events(host, room, token, source, kind):
    return request(host, f"/v1/admin/analytics?room={room}&source={source}&kind={kind}", token=token)["events"]


def check_protection_analytics(host, room, upper, token):
    expires = time.monotonic() + 8
    while True:
        events = room_events(host, room, token, "server", "movement.protected_region_denied")
        if events or time.monotonic() >= expires:
            break
        time.sleep(0.05)
    _, epoch, actor, revision = upper
    before = {"x": 12200, "y": 0, "z": 0}
    proposed = {"x": 19500, "y": 0, "z": 0}
    expected = {"map": "skyway", "map_revision": revision, "reason": "vault_locked", "vault": 0,
                "before": before, "after": before, "proposed": proposed}
    if len(events) != 1:
        raise RuntimeError(f"Expected one authoritative vault rejection, got {events}")
    event = events[0]
    properties = event["properties"]
    if (event["source"] != "server" or event["room"] != room or event["mode"] != "skyway" or
            properties["epoch"] != epoch or properties["actor"] != int(actor) or int(properties["tick"]) <= 0 or
            properties["detail"] != expected):
        raise RuntimeError(f"Vault rejection evidence did not match the accepted and proposed poses: {event}")
    if room_events(host, room, token, "client", "movement.pose_corrected"):
        raise RuntimeError("The client uploaded a correction before returning to the lobby")
    return properties


def run(godot: Path, host: str, work: Path) -> None:
    project = prepare(godot, work, TESTDATA / "GodotSkywayProbe.cs")
    operator_token = os.environ["ASTRA_SKYWAY_OPERATOR_TOKEN"]
    participants = {}
    room = None
    for role in ("upper", "lower"):
        credentials = {"username": f"{secrets.token_hex(16)}", "password": secrets.token_hex(24)}
        name = f"Skyway {role}"
        created = request(host, "/v1/admin/accounts",
                          dict(credentials, display_name=name, starter_template="vanguard", reason="Skyway playtest"),
                          operator_token, request_key=secrets.token_hex(16))
        token = request(host, "/v1/sessions", credentials)["access_token"]
        characters = request(host, "/v1/characters", token=token)
        if [character["id"] for character in characters] != [created["character"]["id"]]:
            raise RuntimeError("The provisioned account could not load its starter character")
        if room is None:
            room = request(host, "/v1/rooms", {"name": "Skyway scene stream", "mode": "skyway"}, token)
        participants[role] = credentials

    children = []
    try:
        with ExitStack() as streams:
            for role, credentials in participants.items():
                log = work / f"godot-{role}.log"
                args, env = launch_args(godot, project, host, work, room["id"], role, credentials, role)
                process = subprocess.Popen(
                    args, env=env, stdout=streams.enter_context(log.open("wb")), stderr=subprocess.STDOUT,
                    creationflags=subprocess.CREATE_NO_WINDOW)
                children.append((role, process, log))
            expires = time.monotonic() + 38
            while any(process.poll() is None for _, process, _ in children) and time.monotonic() < expires:
                if any(process.returncode not in (None, 0) for _, process, _ in children):
                    break
                time.sleep(0.05)
    finally:
        for _, process, _ in children:
            if process.poll() is None:
                process.kill()
            process.wait(timeout=5)

    proofs = []
    for role, process, log in children:
        output = log.read_text(encoding="utf-8", errors="replace")
        print(output)
        proof = [line.split()[1:] for line in output.splitlines() if line.startswith("SKYWAY_GODOT_PASS ")]
        if process.returncode != 0 or len(proof) != 1 or len(proof[0]) != 4 or proof[0][0] != role:
            raise RuntimeError(f"Skyway {role} did not complete live 3D acceptance")
        proofs.append(proof[0])
    if proofs[0][1] == "0" or proofs[0][1] != proofs[1][1] or proofs[0][2] == proofs[1][2]:
        raise RuntimeError(f"Expected two different actors in one authority epoch: {proofs}")
    if len(proofs[0][3]) != 64 or proofs[0][3] != proofs[1][3]:
        raise RuntimeError(f"Expected one map revision for both clients: {proofs}")
    print("SKYWAY_TWO_GODOT_PASS", room["id"])

    authoritative = check_protection_analytics(host, room["id"], proofs[0], operator_token)
    args, env = launch_args(godot, project, host, work, room["id"], "upload", participants["upper"], "upper")
    uploaded = subprocess.run(args, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                              encoding="utf-8", errors="replace", timeout=15, creationflags=subprocess.CREATE_NO_WINDOW)
    print(uploaded.stdout)
    if uploaded.returncode != 0 or "SKYWAY_CORRECTION_REPORTED" not in uploaded.stdout:
        raise RuntimeError("The restarted client did not drain its persistent correction cache")
    events = room_events(host, room["id"], operator_token, "client", "movement.pose_corrected")
    if len(events) != 1 or events[0]["source"] != "client" or events[0]["room"] != room["id"]:
        raise RuntimeError(f"Expected one client observation after lobby upload, got {events}")
    report = events[0]["properties"]
    detail = authoritative["detail"]
    if (report["epoch"] != authoritative["epoch"] or report["actor"] != authoritative["actor"] or
            report["map_revision"] != detail["map_revision"] or report["proposed"] != detail["proposed"] or
            report["accepted"] != detail["after"] or int(report["snapshot_tick"]) < int(authoritative["tick"]) or
            int(report["move_sequence"]) <= 0):
        raise RuntimeError(f"Client correction did not match the vault observation: {report}")
    print("SKYWAY_PROTECTION_ANALYTICS_PASS", room["id"], authoritative["tick"], detail["map_revision"])


if __name__ == "__main__":
    run(Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3]))
