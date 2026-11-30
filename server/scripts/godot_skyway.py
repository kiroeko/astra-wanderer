"""Exercise local capsule motion and scene streaming using two Godot clients."""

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


def run(godot: Path, host: str, work: Path) -> None:
    project = prepare(godot, work, TESTDATA / "GodotSkywayProbe.cs")
    participants = []
    room = None
    for role in ("upper", "lower"):
        credentials = {"email": f"{secrets.token_hex(16)}@example.test", "password": secrets.token_hex(24)}
        name = f"Skyway {role}"
        request(host, "/v1/accounts", dict(credentials, display_name=name))
        token = request(host, "/v1/sessions", credentials)["access_token"]
        request(host, "/v1/characters", {"name": name, "template": "vanguard"}, token)
        if room is None:
            room = request(host, "/v1/rooms", {"name": "Skyway scene stream", "mode": "skyway"}, token)
        participants.append((role, credentials))

    children = []
    try:
        with ExitStack() as streams:
            for role, credentials in participants:
                log = work / f"godot-{role}.log"
                env = dict(os.environ, ASTRA_SKYWAY_ROLE=role, ASTRA_SKYWAY_MARKS=str(work),
                           ASTRA_SKYWAY_HOST=host, ASTRA_SKYWAY_ROOM=room["id"],
                           ASTRA_SKYWAY_EMAIL=credentials["email"], ASTRA_SKYWAY_PASSWORD=credentials["password"])
                process = subprocess.Popen(
                    [godot, "--headless", "--path", project, "--max-fps", "90", "--script", TESTDATA / "godot-skyway-player.gd"],
                    env=env, stdout=streams.enter_context(log.open("wb")), stderr=subprocess.STDOUT,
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
        if process.returncode != 0 or len(proof) != 1 or len(proof[0]) != 3 or proof[0][0] != role:
            raise RuntimeError(f"Skyway {role} did not complete live 3D acceptance")
        proofs.append(proof[0])
    if proofs[0][1] == "0" or proofs[0][1] != proofs[1][1] or proofs[0][2] == proofs[1][2]:
        raise RuntimeError(f"Expected two different actors in one authority epoch: {proofs}")
    print("SKYWAY_TWO_GODOT_PASS", room["id"])


if __name__ == "__main__":
    run(Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3]))
