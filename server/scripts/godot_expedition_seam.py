"""Drive two actual Godot exploration scenes in the isolated pursuit fixture."""

from contextlib import ExitStack
from pathlib import Path
import json
import os
import subprocess
import sys
import time

from postgres_scenarios import request
from prepare_godot_fixture import prepare


SERVER = Path(__file__).resolve().parents[1]
TESTDATA = SERVER / "game" / "native" / "testdata"


def run(godot: Path, host: str, work: Path) -> None:
    players = json.load(sys.stdin)
    project = prepare(godot, work, TESTDATA / "GodotSeamProbe.cs", TESTDATA / "GodotFixtureAdmission.cs")
    engine = [godot, "--headless", "--path", project]

    participants = []
    room = None
    for role, player in zip(("a", "b"), players, strict=True):
        username, password, name = player["username"], player["password"], player["name"]
        credentials = {"username": username, "password": password}
        session = request(host, "/v1/sessions", credentials)["access_token"]
        if role == "b":
            name += " outfitted"
            character = request(host, "/v1/characters", {"name": name, "template": "seam-bravo"}, session)
        else:
            character = request(host, "/v1/characters", token=session)[0]
        if room is None:
            room = request(host, "/v1/rooms", {"name": "Same-room Godot seam", "mode": "expedition"}, session)
        request(host, "/v1/sessions/current", token=session, method="DELETE")
        participants.append((role, username, password, character["id"], name))

    players = []
    try:
        with ExitStack() as files:
            for role, username, password, _, name in participants:
                log = work / f"godot-{role}.log"
                environment = dict(os.environ, ASTRA_SEAM_ROLE=role, ASTRA_SEAM_MARKS=str(work),
                                   ASTRA_SEAM_HOST=host, ASTRA_SEAM_USERNAME=username, ASTRA_SEAM_PASSWORD=password,
                                   ASTRA_SEAM_ROOM=room["id"], ASTRA_SEAM_CHARACTER=name)
                process = subprocess.Popen([*engine, "--script", TESTDATA / "godot-seam-player.gd"],
                                           env=environment, stdout=files.enter_context(log.open("wb")),
                                           stderr=subprocess.STDOUT, creationflags=subprocess.CREATE_NO_WINDOW)
                players.append((process, log))
            deadline = time.monotonic() + 30
            while any(process.poll() is None for process, _ in players):
                if time.monotonic() >= deadline or any(process.poll() not in (None, 0) for process, _ in players):
                    break
                time.sleep(0.05)
    finally:
        for process, _ in players:
            if process.poll() is None:
                process.kill()
            process.wait(timeout=5)

    observed = []
    for process, log in players:
        output = log.read_text(encoding="utf-8", errors="replace")
        print(output)
        proof = [line.split()[1:] for line in output.splitlines() if line.startswith("GODOT_SEAM_PASS ")]
        if process.returncode != 0 or len(proof) != 1 or len(proof[0]) != 4:
            raise RuntimeError(f"Godot seam process failed: {log.name}")
        observed.append(proof[0])
    first, second = observed
    if (first[0], second[0]) != ("a", "b") or first[1] == "0" or first[1] != second[1] \
            or not 0 < int(first[2]) < int(second[2]) or any(int(proof[3]) < 2 for proof in observed):
        raise RuntimeError(f"Godot participants did not cross sequentially in one epoch: {observed}")
    print("AOI_SEAM_PASS", room["id"], *(participant[3] for participant in participants))


if __name__ == "__main__":
    run(Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3]))
