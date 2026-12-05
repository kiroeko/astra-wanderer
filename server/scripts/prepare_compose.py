"""Create the private configuration and TLS files for the Astra Compose stack."""

import argparse
import csv
from ipaddress import IPv4Address
import json
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile


LOCAL = Path(__file__).resolve().parents[1] / "configs" / "compose.local"
LAUNCH = LOCAL.with_name("config.launch.json")
LOOPBACK = IPv4Address("127.0.0.1")
FILES = ("config.json", "astra.password", "postgres.password", "tls.crt", "tls.key")


def prepare(bind_ip: IPv4Address | None) -> None:
    if LOCAL.exists():
        missing = [name for name in (*FILES, "ports.yaml") if not (LOCAL / name).is_file()]
        if missing:
            raise RuntimeError(f"Incomplete Compose configuration in {LOCAL}: missing {', '.join(missing)}")
        if bind_ip is not None:
            settings = json.loads((LOCAL / "config.json").read_text(encoding="utf-8"))
            if settings["host"]["public_udp"] != f"{bind_ip}:17000":
                raise RuntimeError(f"Existing configuration in {LOCAL} publishes a different address")
        print(f"Using existing Compose configuration in {LOCAL}")
        return

    bind_ip = bind_ip or LOOPBACK
    with tempfile.TemporaryDirectory(dir=LOCAL.parent) as temporary:
        staged = Path(temporary) / LOCAL.name
        staged.mkdir(mode=0o700)
        restrict_host_access(staged)
        password = secrets.token_urlsafe(32)
        api_host = "localhost" if bind_ip == LOOPBACK else str(bind_ip)
        settings = json.loads(LAUNCH.read_text(encoding="utf-8"))
        settings.update({
            "database": {
                "host": "postgres",
                "port": 5432,
                "name": "astra",
                "user": "astra",
                "password": password,
                "ssl_mode": "disable",
            },
            "host": {
                "http": "0.0.0.0:7443",
                "udp": "0.0.0.0:7000",
                "public_api": f"https://{api_host}:17443",
                "public_udp": f"{bind_ip}:17000",
                "node": "compose-local",
                "role": "combined",
                "direct_ip": True,
                "tls_cert": "/run/secrets/astra_tls_cert",
                "tls_key": "/run/secrets/astra_tls_key",
                "effect_journal_directory": "/var/lib/astra/effects",
            },
        })
        (staged / "config.json").write_text(json.dumps(settings, indent=2) + "\n", encoding="utf-8")
        (staged / "astra.password").write_text(password + "\n", encoding="ascii")
        (staged / "postgres.password").write_text(secrets.token_urlsafe(32) + "\n", encoding="ascii")

        alternatives = ["DNS:localhost", f"IP:{LOOPBACK}"]
        if bind_ip != LOOPBACK:
            alternatives.append(f"IP:{bind_ip}")
        (staged / "ports.yaml").write_text(
            "services:\n  astra-ports:\n    ports:\n"
            f'      - "{bind_ip}:17443:7443/tcp"\n'
            f'      - "{bind_ip}:17000:7000/udp"\n',
            encoding="ascii",
        )
        subprocess.run(
            [
                "openssl", "req", "-x509", "-newkey", "rsa:2048", "-sha256", "-noenc", "-days", "365",
                "-subj", f"/CN={api_host}", "-addext", "subjectAltName=" + ",".join(alternatives),
                "-out", "tls.crt", "-keyout", "tls.key",
            ],
            cwd=staged,
            check=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
        )
        # Compose mounts the individual files for non-root container users.
        # The parent directory restricts access on the host.
        for name in FILES:
            (staged / name).chmod(0o644)
        staged.rename(LOCAL)
    print(f"Created Compose configuration in {LOCAL}")


def restrict_host_access(directory: Path) -> None:
    if sys.platform == "win32":
        windows_path = str(directory)
    elif directory.stat().st_mode & 0o077:
        # Windows drive mounts in WSL can ignore the POSIX mkdir mode.
        windows_path = subprocess.check_output(["wslpath", "-w", directory], text=True).strip()
    else:
        return

    user = subprocess.check_output(["whoami.exe", "/user", "/fo", "csv", "/nh"],
                                   encoding="utf-8", errors="replace")
    _, sid = next(csv.reader(user.strip().splitlines()))
    subprocess.run([
        "icacls.exe", windows_path, "/grant:r", f"*{sid}:(OI)(CI)F",
        "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F", "/inheritance:r",
    ], check=True, stdout=subprocess.DEVNULL)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--bind-ip", type=IPv4Address,
        help="Docker host IPv4 address reachable by clients (defaults to loopback)",
    )
    args = parser.parse_args()
    bind_ip = args.bind_ip or LOOPBACK
    if bind_ip.is_unspecified or bind_ip.is_multicast or str(bind_ip) == "255.255.255.255":
        parser.error("--bind-ip requires a single unicast IPv4 address")
    try:
        prepare(args.bind_ip)
    except subprocess.CalledProcessError as error:
        print(f"Compose setup failed: {error.stderr or error}", file=sys.stderr)
        return 1
    except (OSError, RuntimeError, ValueError, KeyError) as error:
        print(f"Compose setup failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
