"""Run Go integration tests against an isolated PostgreSQL container."""

import argparse
from contextlib import contextmanager
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import sys
import time


SERVER = Path(__file__).resolve().parents[1]
DEFAULT_PACKAGES = [
    "./cmd/astra",
    "github.com/kiroeko/astra-wanderer/server/platform/backend",
]


def docker_command(distro: str | None) -> list[str]:
    if distro:
        return ["wsl.exe", "--distribution", distro, "--exec", "docker"]
    candidates = []
    if shutil.which("docker"):
        candidates.append(["docker"])
    if os.name == "nt" and shutil.which("wsl.exe"):
        candidates.append(["wsl.exe", "--exec", "docker"])
    for command in candidates:
        try:
            status = subprocess.run([*command, "info", "--format", "{{.ServerVersion}}"],
                                    capture_output=True, timeout=8)
            if status.returncode == 0:
                return command
        except (OSError, subprocess.TimeoutExpired):
            continue
    raise RuntimeError("No running Docker engine found. Start Docker or specify a running WSL distro with --wsl-distro.")


@contextmanager
def temporary_postgresql(docker: list[str], image: str):
    name = f"astra-pg-test-{secrets.token_hex(6)}"
    user, database, password = "astra_test", "astra_test", secrets.token_hex(24)
    monitor = None
    try:
        subprocess.run([
            *docker, "run", "--detach", "--rm", "--name", name,
            "--publish", "127.0.0.1::5432",
            "--tmpfs", "/var/lib/postgresql/data",
            "--env", f"POSTGRES_USER={user}",
            "--env", f"POSTGRES_PASSWORD={password}",
            "--env", f"POSTGRES_DB={database}",
            "--env", "POSTGRES_INITDB_ARGS=--encoding=UTF8 --locale=C",
            image,
        ], stdout=subprocess.DEVNULL, check=True, timeout=120)
        # Keep the Docker CLI attached in WSL while Windows runs the tests.
        # Otherwise WSL can idle out and tear down the published port.
        monitor = subprocess.Popen([*docker, "wait", name], stdout=subprocess.DEVNULL)
        published = subprocess.check_output([*docker, "port", name, "5432/tcp"], text=True, timeout=10).strip()
        host, port_text = published.rsplit(":", 1)
        if host != "127.0.0.1":
            raise RuntimeError("Expected PostgreSQL to be published on the loopback address.")
        port = int(port_text)
        deadline = time.monotonic() + 35
        while time.monotonic() < deadline:
            if monitor.poll() is not None:
                raise RuntimeError("Temporary PostgreSQL stopped during startup.")
            ready = subprocess.run([*docker, "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", user, "-d", database],
                                   capture_output=True, timeout=5)
            if ready.returncode == 0:
                try:
                    with socket.create_connection((host, port), timeout=1):
                        break
                except OSError:
                    pass
            time.sleep(0.25)
        else:
            raise RuntimeError("Temporary PostgreSQL did not become reachable on the loopback address.")
        yield f"postgres://{user}:{password}@{host}:{port}/{database}?sslmode=disable"
    finally:
        if monitor is not None and monitor.poll() is not None:
            print("Temporary PostgreSQL stopped before cleanup.", file=sys.stderr)
        subprocess.run([*docker, "stop", "--time", "4", name], capture_output=True, timeout=15)
        if monitor is not None:
            monitor.wait(timeout=10)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", default="postgres:17-bookworm")
    parser.add_argument("--wsl-distro", help="run Docker from this WSL distribution")
    parser.add_argument("go_args", nargs=argparse.REMAINDER, help="Go packages and flags after --")
    args = parser.parse_args()
    packages = args.go_args[1:] if args.go_args[:1] == ["--"] else args.go_args
    try:
        with temporary_postgresql(docker_command(args.wsl_distro), args.image) as dsn:
            env = {key: value for key, value in os.environ.items()
                   if key not in {"ASTRA_MYSQL_DSN", "ASTRA_TEST_MYSQL_DSN"}}
            env.update(ASTRA_POSTGRES_DSN=dsn, ASTRA_TEST_POSTGRES_DSN=dsn)
            return subprocess.run(["go", "test", "-p=1", "-count=1", *(packages or DEFAULT_PACKAGES)],
                                  cwd=SERVER, env=env, check=False).returncode
    except subprocess.CalledProcessError as error:
        print(f"PostgreSQL test fixture command exited with status {error.returncode}.", file=sys.stderr)
    except subprocess.TimeoutExpired:
        print("Timed out while starting or stopping the PostgreSQL test fixture.", file=sys.stderr)
    except (OSError, RuntimeError) as error:
        print(f"PostgreSQL test setup failed: {error}", file=sys.stderr)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
