"""Back up an Astra PostgreSQL database and restore it into a new database."""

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


def database_name(name):
    if not re.fullmatch(r"[A-Za-z0-9_]{1,63}", name):
        raise ValueError("use a database name with up to 63 ASCII letters, digits or underscores")
    return name


def backup(command, database, path, *, env=None):
    database = database_name(database)
    checksum = checksum_path(path)
    if checksum.exists():
        raise FileExistsError(f"Backup checksum already exists: {checksum}")
    with new_file(path) as output:
        subprocess.run(command("pg_dump", "--format=custom", "--no-password", "--no-unlogged-table-data",
                               f"--dbname={database}"),
                       stdout=output, env=env, check=True)
        output.flush()
        os.fsync(output.fileno())
        with path.open("rb") as source:
            digest = hashlib.file_digest(source, "sha256").hexdigest()
        with new_file(checksum) as marker:
            marker.write((digest + "\n").encode("ascii"))
            marker.flush()
            os.fsync(marker.fileno())
    print(f"PostgreSQL backup written to {path} and {checksum}.")


def restore(command, database, path, maintenance_database="postgres", *, env=None):
    database = database_name(database)
    maintenance_database = database_name(maintenance_database)
    expected = checksum_path(path).read_text(encoding="ascii").strip()
    with path.open("rb") as source:
        actual = hashlib.file_digest(source, "sha256").hexdigest()
        if not hmac.compare_digest(actual, expected):
            raise ValueError("The archive does not match its SHA-256 checksum.")
        source.seek(0)
        subprocess.run(command(
            "psql", "--no-psqlrc", "--no-password", "--set=ON_ERROR_STOP=1", "--set=VERBOSITY=verbose",
            f"--dbname={maintenance_database}", "--command",
            f"CREATE DATABASE \"{database}\" WITH TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C'",
        ), env=env, stderr=subprocess.PIPE, check=True)
        subprocess.run(command(
            "pg_restore", "--no-password", "--no-owner", "--no-privileges", "--single-transaction",
            "--exit-on-error", f"--dbname={database}",
        ), stdin=source, env=env, check=True)
    print(f"PostgreSQL backup restored into {database}.")


def client_environment(args):
    env = os.environ.copy()
    env.pop("PGPASSWORD", None)
    if args.service is not None:
        env["PGSERVICE"] = args.service
        if args.service_file is not None:
            env["PGSERVICEFILE"] = str(args.service_file.resolve(strict=True))
    else:
        env.pop("PGSERVICE", None)
        env["PGPASSFILE"] = str(args.passfile.resolve(strict=True))
        env["PGHOST"] = args.host
        env["PGPORT"] = str(args.port)
        env["PGUSER"] = args.user
    return env


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--pg-bin", type=Path, help="directory containing pg_dump, pg_restore and psql, or use PATH")
    credentials = parser.add_mutually_exclusive_group(required=True)
    credentials.add_argument("--service", help="libpq service name")
    credentials.add_argument("--passfile", type=Path, help="protected PostgreSQL password file")
    parser.add_argument("--service-file", type=Path, help="libpq service file used with --service")
    parser.add_argument("--host")
    parser.add_argument("--port", type=int)
    parser.add_argument("--user")
    parser.add_argument("--maintenance-database", default="postgres", help="connection database for creating a restore target")
    parser.add_argument("operation", choices=["backup", "restore"])
    parser.add_argument("database", help="source database or the name of a new destination database")
    parser.add_argument("file", type=Path, help="custom archive path with an adjacent SHA-256 checksum")
    args = parser.parse_args()
    if args.service is not None and any(value is not None for value in (args.host, args.port, args.user)):
        parser.error("--service supplies the address and user")
    if args.passfile is not None and (not args.host or not args.user or args.service_file is not None):
        parser.error("--passfile requires --host and --user and cannot use --service-file")
    if args.port is not None and not 1 <= args.port <= 65535:
        parser.error("--port must be between 1 and 65535")
    if args.port is None:
        args.port = 5432

    try:
        pg_bin = args.pg_bin.resolve(strict=True) if args.pg_bin is not None else None
        env = client_environment(args)
        suffix = ".exe" if os.name == "nt" else ""

        def command(program, *argv):
            executable = str(pg_bin / (program + suffix)) if pg_bin is not None else program
            # Keep authentication data in libpq's environment and files.
            return [executable, *argv]

        action = backup if args.operation == "backup" else restore
        options = () if args.operation == "backup" else (args.maintenance_database,)
        action(command, args.database, args.file, *options, env=env)
    except subprocess.CalledProcessError as error:
        if error.stderr:
            print(error.stderr.decode(errors="replace").strip(), file=sys.stderr)
        print(f"PostgreSQL {args.operation} failed: client exited with status {error.returncode}.", file=sys.stderr)
        return 1
    except (OSError, ValueError) as error:
        print(f"PostgreSQL {args.operation} failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
