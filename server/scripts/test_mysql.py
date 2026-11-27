"""Run Go tests against a disposable local MySQL server."""

import argparse
from contextlib import contextmanager
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time


SERVER = Path(__file__).resolve().parents[1]
DEFAULT_BIN = Path("C:/Program Files/MySQL/MySQL Server 8.0/bin")


def available_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind(("127.0.0.1", 0))
        return probe.getsockname()[1]


@contextmanager
def temporary_mysql(mysql_bin: Path, directory: Path):
    extension = ".exe" if os.name == "nt" else ""
    mysqld = mysql_bin / ("mysqld" + extension)
    mysql = mysql_bin / ("mysql" + extension)
    mysqladmin = mysql_bin / ("mysqladmin" + extension)
    hidden = subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0

    data = directory / "data"
    log = directory / "mysql.log"
    common = [mysqld, "--no-defaults", f"--basedir={mysql_bin.parent}", f"--datadir={data}", f"--log-error={log}"]
    subprocess.run([*common, "--initialize-insecure"], check=True, timeout=90, creationflags=hidden)

    port = available_port()
    password = secrets.token_hex(24)
    init = directory / "initialize.sql"
    init.write_text(
        f"ALTER USER 'root'@'localhost' IDENTIFIED BY '{password}';\n"
        "CREATE DATABASE astra_test CHARACTER SET utf8mb4;\n",
        encoding="ascii",
    )
    defaults = directory / "client.ini"
    defaults.write_text(
        f"[client]\nuser=root\npassword={password}\nprotocol=TCP\nhost=127.0.0.1\nport={port}\n",
        encoding="ascii",
    )
    client_options = [f"--defaults-file={defaults}", "--connect-timeout=1"]
    process = subprocess.Popen([
        *common, "--bind-address=127.0.0.1", f"--port={port}", "--mysqlx=OFF",
        "--performance_schema=OFF", "--innodb_buffer_pool_size=64M", f"--init-file={init}",
    ], creationflags=hidden)
    try:
        deadline = time.monotonic() + 45
        while process.poll() is None and time.monotonic() < deadline:
            ready = subprocess.run([mysql, *client_options, "astra_test", "-e", "SELECT 1"],
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, creationflags=hidden)
            if ready.returncode == 0:
                break
            time.sleep(0.25)
        else:
            raise RuntimeError("the temporary MySQL server did not become ready")

        yield f"root:{password}@tcp(127.0.0.1:{port})/astra_test"
    finally:
        if process.poll() is None:
            try:
                subprocess.run([mysqladmin, *client_options, "shutdown"], timeout=6, creationflags=hidden,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                process.wait(timeout=6)
            except (OSError, subprocess.TimeoutExpired):
                process.kill()
                process.wait()


def run_tests(mysql_bin: Path, packages: list[str], directory: Path, test_client: bool) -> int:
    with temporary_mysql(mysql_bin, directory) as dsn:
        env = dict(os.environ, ASTRA_TEST_MYSQL_DSN=dsn)
        native = SERVER / "out/bridge/Release/astra_native.dll"
        if native.is_file():
            env.setdefault("ASTRA_NATIVE_DLL", str(native))
        if test_client:
            if not native.is_file():
                raise RuntimeError("build astra_native.dll with server/scripts/setup.py to test the client")
            client = SERVER.parent / "client/network/Astra.Network.Tests"
            subprocess.run(["dotnet", "build", client, "-c", "Release", "--nologo", f"-p:AstraNativeDll={native}"],
                           check=True)
            env["ASTRA_CLIENT_TEST_DLL"] = str(client / "bin/Release/net8.0/Astra.Network.Tests.dll")
        return subprocess.run(["go", "test", "-count=1", *packages], cwd=SERVER, env=env).returncode


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mysql-bin", type=Path, default=DEFAULT_BIN)
    parser.add_argument("--client", action="store_true", help="also build and test the C# client")
    parser.add_argument("packages", nargs="*", default=["./..."])
    args = parser.parse_args()
    try:
        with tempfile.TemporaryDirectory(prefix="astra-mysql-test-") as temporary:
            directory = Path(temporary)
            try:
                return run_tests(args.mysql_bin.resolve(), args.packages, directory, args.client)
            except (OSError, RuntimeError, subprocess.SubprocessError):
                log = directory / "mysql.log"
                if log.is_file():
                    print("\n".join(log.read_text(encoding="utf-8", errors="replace").splitlines()[-14:]), file=sys.stderr)
                raise
    except (OSError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"MySQL test setup failed: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
