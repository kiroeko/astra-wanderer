"""Build deployment archives from a committed Astra Wanderer revision."""

import argparse
from io import BytesIO
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory


REPO = Path(__file__).resolve().parents[2]
DEFAULT_OUTPUT = REPO / "server" / "out" / "deploy"
PACKAGE_SUFFIXES = {
    "full": "ubuntu",
    "server": "server-ubuntu",
    "admin": "admin",
}
LINUX_ARCHITECTURES = ("amd64", "arm64")
COMPOSE_IMAGE_HEADER = b"x-astra-image: &astra-image\n"
SERVER_PATHS = (
    ".gitattributes", ".gitignore", "README.md", "docs", "compose.yaml",
    "server", "simulation", "network",
    ":(glob)client/network/Astra.Network/Gameplay/*.StateGraph.g.cs",
    ":(exclude)server/configs/compose.local",
    ":(exclude,glob)server/configs/*.local.json",
    ":(exclude)server/configs/state",
    ":(exclude)server/deps",
    ":(exclude)server/out",
    ":(exclude)server/state",
    ":(exclude)simulation/out",
)
SERVER_REQUIRED = {
    "compose.yaml",
    "server/Dockerfile",
    "server/Dockerfile.dockerignore",
    "server/configs/config.launch.json",
    "server/scripts/init_compose_postgres.sql",
    "server/scripts/prepare_compose.py",
    "server/scripts/setup.py",
}
ADMIN_PATHS = (
    "admin",
    ":(exclude,glob)admin/.env*",
    ":(exclude)admin/node_modules",
    ":(exclude)admin/dist",
)


def archive_source(commit: str, destination: Path, paths: tuple[str, ...]) -> None:
    with destination.open("wb") as output:
        subprocess.run(
            ["git", "archive", "--format=tar", commit, "--", *paths],
            cwd=REPO, stdout=output, check=True,
        )


def build_admin(commit: str, work: Path) -> Path:
    npm = shutil.which("npm")
    if npm is None:
        raise RuntimeError("Install Node.js and npm to build the operator console.")
    if not hasattr(tarfile, "data_filter"):
        raise RuntimeError("Update Python to a version with tarfile extraction filters.")

    source = work / "admin-source.tar"
    archive_source(commit, source, ADMIN_PATHS)
    with tarfile.open(source) as archive:
        archive.extractall(work, filter="data")
    admin = work / "admin"
    subprocess.run([npm, "ci", "--include=dev"], cwd=admin, check=True)
    # The console uses the same origin as its site's API for both IP and domain deployments.
    subprocess.run([npm, "run", "build"], cwd=admin, env=dict(os.environ, VITE_API_URL=""), check=True)
    dist = admin / "dist"
    if not (dist / "index.html").is_file():
        raise RuntimeError("The operator console build did not produce admin/dist/index.html.")
    return dist


def select_compose_platform(compose: bytes, architecture: str) -> bytes:
    compose = compose.replace(b"\r\n", b"\n")
    default_image = COMPOSE_IMAGE_HEADER + b"  image: astra-server:local\n"
    if compose.count(default_image) == 1:
        target = f"  image: astra-server:local-{architecture}\n  platform: linux/{architecture}\n"
        return compose.replace(default_image, COMPOSE_IMAGE_HEADER + target.encode("ascii"), 1)
    if architecture == "amd64" and COMPOSE_IMAGE_HEADER not in compose:
        # Existing x64-only revisions can still be packed by --ref.
        return compose
    raise RuntimeError(f"Selected revision has no Compose image mapping for linux/{architecture}.")


def write_package(destination: Path, server: Path | None, admin: Path | None, compose: bytes | None) -> None:
    with tarfile.open(destination, "w:gz") as archive:
        if server is not None:
            with tarfile.open(server) as source:
                for entry in source:
                    if entry.name == "compose.yaml" and compose is not None:
                        entry.size = len(compose)
                        archive.addfile(entry, BytesIO(compose))
                    elif entry.isfile():
                        with source.extractfile(entry) as contents:
                            archive.addfile(entry, contents)
                    else:
                        archive.addfile(entry)
        if admin is not None:
            archive.add(admin, arcname="admin/dist")


def package_deploy(ref: str, packages: list[str], architectures: list[str], output_dir: Path) -> None:
    commit = subprocess.check_output(
        ["git", "rev-parse", "--verify", "--end-of-options", f"{ref}^{{commit}}"],
        cwd=REPO, text=True,
    ).strip()
    print(f"Packaging commit {commit}", flush=True)

    with TemporaryDirectory(prefix="astra-deploy-") as temporary:
        work = Path(temporary)
        server = None
        compose_by_arch = {}
        if {"full", "server"}.intersection(packages):
            server = work / "server-source.tar"
            archive_source(commit, server, SERVER_PATHS)
            with tarfile.open(server) as archive:
                missing = SERVER_REQUIRED.difference(archive.getnames())
                if missing:
                    raise RuntimeError(f"Revision lacks deployment files: {', '.join(sorted(missing))}")
                with archive.extractfile("compose.yaml") as document:
                    compose = document.read()
                compose_by_arch = {
                    architecture: select_compose_platform(compose, architecture)
                    for architecture in architectures
                }
        admin = build_admin(commit, work) if {"full", "admin"}.intersection(packages) else None

        output_dir.mkdir(parents=True, exist_ok=True)
        with TemporaryDirectory(prefix=".astra-deploy-", dir=output_dir) as staging:
            archives = []
            for package in packages:
                for architecture in ([None] if package == "admin" else architectures):
                    suffix = PACKAGE_SUFFIXES[package]
                    if architecture:
                        suffix += f"-{architecture}"
                    path = Path(staging) / f"astra-wanderer-{commit[:12]}-{suffix}.tar.gz"
                    write_package(
                        path, server if architecture else None, admin if package != "server" else None,
                        compose_by_arch[architecture] if architecture else None,
                    )
                    archives.append(path)
            for path in archives:
                print(path.replace(output_dir / path.name))


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ref", default="HEAD", help="Git commit, branch or tag (default: HEAD)")
    parser.add_argument(
        "--package", action="append", choices=PACKAGE_SUFFIXES,
        help="archive type, repeat for several archives (default: full)",
    )
    parser.add_argument(
        "--arch", action="append", choices=LINUX_ARCHITECTURES,
        help="Linux server target, repeat for both architectures (default: amd64)",
    )
    parser.add_argument("--output-dir", type=Path, default=DEFAULT_OUTPUT, help="archive directory (default: server/out/deploy)")
    args = parser.parse_args()
    packages = list(dict.fromkeys(args.package or ["full"]))
    architectures = list(dict.fromkeys(args.arch or ["amd64"]))
    try:
        package_deploy(args.ref, packages, architectures, args.output_dir.resolve())
    except (OSError, RuntimeError, subprocess.CalledProcessError, tarfile.TarError) as error:
        print(f"Deployment packaging failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
