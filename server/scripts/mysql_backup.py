"""Back up an Astra MySQL schema and restore it into a newly created schema."""

import argparse
from contextlib import contextmanager
import hashlib
import hmac
import os
from pathlib import Path
import re
import subprocess
import sys


@contextmanager
def new_file(path):
    fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY | getattr(os, "O_BINARY", 0), 0o600)
    try:
        with os.fdopen(fd, "wb") as stream:
            yield stream
    except BaseException:
        path.unlink(missing_ok=True)
        raise


def checksum_path(path):
    return path.with_name(path.name + ".sha256")


def backup(dump_command, database, path):
    checksum = checksum_path(path)
    if checksum.exists():
        raise FileExistsError(f"Backup checksum already exists: {checksum}")
    with new_file(path) as output:
        subprocess.run([
            *dump_command, "--single-transaction", "--quick", "--hex-blob",
            "--set-gtid-purged=OFF", "--no-tablespaces", "--skip-add-drop-table", "--skip-add-locks",
            "--default-character-set=utf8mb4", database,
        ], stdout=output, check=True)
        output.flush()
        os.fsync(output.fileno())
        with path.open("rb") as source:
            digest = hashlib.file_digest(source, "sha256").hexdigest()
        with new_file(checksum) as marker:
            marker.write((digest + "\n").encode("ascii"))
            marker.flush()
            os.fsync(marker.fileno())
    print(f"MySQL backup written to {path} and {checksum}.")


def restore(mysql_command, database, path):
    expected = checksum_path(path).read_text(encoding="ascii").strip()
    with path.open("rb") as source:
        actual = hashlib.file_digest(source, "sha256").hexdigest()
        if not hmac.compare_digest(actual, expected):
            raise ValueError("The dump does not match its SHA-256 checksum.")
        source.seek(0)
        subprocess.run([
            *mysql_command, "--skip-reconnect", "--execute", f"CREATE DATABASE `{database}` CHARACTER SET utf8mb4",
        ], check=True)
        subprocess.run([
            *mysql_command, "--skip-reconnect", "--binary-mode", "--local-infile=0",
            "--default-character-set=utf8mb4", f"--database={database}",
        ], stdin=source, check=True)
    print(f"MySQL backup restored into {database}.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mysql-bin", type=Path, help="directory containing mysql and mysqldump, or use PATH")
    credentials = parser.add_mutually_exclusive_group(required=True)
    credentials.add_argument("--login-path", help="MySQL login path selected with mysql_config_editor")
    credentials.add_argument("--defaults-file", type=Path, help="protected MySQL client option file")
    parser.add_argument("operation", choices=["backup", "restore"])
    parser.add_argument("database", help="source schema or the name of a new destination schema")
    parser.add_argument("file", type=Path, help="SQL dump path with an adjacent SHA-256 checksum")
    args = parser.parse_args()
    if not re.fullmatch(r"[A-Za-z0-9_]{1,64}", args.database):
        parser.error("use a schema name with letters, digits or underscores")

    try:
        program = "mysqldump" if args.operation == "backup" else "mysql"
        if args.mysql_bin is not None:
            suffix = ".exe" if os.name == "nt" else ""
            program = str(args.mysql_bin.resolve(strict=True) / (program + suffix))
        credentials = f"--login-path={args.login_path}" if args.defaults_file is None else (
            f"--defaults-file={args.defaults_file.resolve(strict=True)}")
        action = backup if args.operation == "backup" else restore
        action([program, credentials], args.database, args.file)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"MySQL {args.operation} failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
