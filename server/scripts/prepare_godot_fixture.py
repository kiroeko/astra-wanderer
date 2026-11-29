"""Prepare an isolated copy of the playable Godot scene for headless tests."""

from pathlib import Path
import shutil
import subprocess
import sys
from xml.sax.saxutils import escape


def prepare(godot: Path, work: Path, probe: Path | None = None) -> Path:
    client = Path(__file__).resolve().parents[2] / "client"
    project = work / "scene"
    shutil.copytree(client / "game", project, ignore=shutil.ignore_patterns(".godot", "obj", "bin"))
    if probe is not None:
        shutil.copyfile(probe, project / probe.name)
    csproj = project / "Astra.Game.csproj"
    network = client / "network" / "Astra.Network" / "Astra.Network.csproj"
    csproj.write_text(csproj.read_text(encoding="utf-8").replace(
        "../network/Astra.Network/Astra.Network.csproj", escape(network.as_posix())), encoding="utf-8")
    subprocess.run(["dotnet", "build", csproj, "--nologo"], check=True, timeout=30)
    imported = subprocess.run([godot, "--headless", "--path", project, "--editor", "--import"], timeout=25,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, encoding="utf-8", errors="replace")
    if imported.returncode != 0:
        raise RuntimeError(f"Godot fixture did not import.\n{imported.stdout}")
    return project


if __name__ == "__main__":
    prepare(Path(sys.argv[1]), Path(sys.argv[2]))
