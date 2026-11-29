"""Drive two actual Godot exploration scenes in the isolated pursuit fixture."""

from contextlib import ExitStack
from pathlib import Path
import os
import secrets
import shutil
import subprocess
import sys
import time
from xml.sax.saxutils import escape

from postgres_scenarios import request


SERVER = Path(__file__).resolve().parents[1]
TESTDATA = SERVER / "game" / "native" / "testdata"


def run(godot: Path, host: str, work: Path) -> None:
    project = work / "scene"
    shutil.copytree(SERVER.parent / "client" / "game", project, ignore=shutil.ignore_patterns(".godot", "obj", "bin"))
    shutil.copyfile(TESTDATA / "GodotSeamProbe.cs", project / "GodotSeamProbe.cs")
    csproj = project / "Astra.Game.csproj"
    network = SERVER.parent / "client" / "network" / "Astra.Network" / "Astra.Network.csproj"
    csproj.write_text(csproj.read_text(encoding="utf-8").replace(
        "../network/Astra.Network/Astra.Network.csproj", escape(network.as_posix())), encoding="utf-8")
    subprocess.run(["dotnet", "build", csproj, "--nologo"], check=True, timeout=30)
    engine = [godot, "--headless", "--path", project]
    imported = subprocess.run([*engine, "--editor", "--import"], timeout=25, stdout=subprocess.PIPE,
                              stderr=subprocess.STDOUT, encoding="utf-8", errors="replace")
    if imported.returncode != 0:
        raise RuntimeError(f"Godot seam project did not import.\n{imported.stdout}")

    participants = []
    room = None
    for role, template in [("a", "seam-alpha"), ("b", "seam-bravo")]:
        email, password = f"{secrets.token_hex(16)}@example.test", secrets.token_hex(24)
        credentials = {"email": email, "password": password}
        name = f"Godot explorer {role.upper()}"
        request(host, "/v1/accounts", dict(credentials, display_name=name))
        session = request(host, "/v1/sessions", credentials)["access_token"]
        character = request(host, "/v1/characters", {"name": name, "template": template}, session)
        if room is None:
            room = request(host, "/v1/rooms", {"name": "Same-room Godot seam", "mode": "expedition"}, session)
        participants.append((role, email, password, character["id"]))

    players = []
    try:
        with ExitStack() as files:
            for role, email, password, _ in participants:
                log = work / f"godot-{role}.log"
                environment = dict(os.environ, ASTRA_SEAM_ROLE=role, ASTRA_SEAM_MARKS=str(work),
                                   ASTRA_SEAM_HOST=host, ASTRA_SEAM_EMAIL=email, ASTRA_SEAM_PASSWORD=password,
                                   ASTRA_SEAM_ROOM=room["id"])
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
