"""Run and verify the mixed GNS expedition acceptance on a dedicated test deployment."""

import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import hashlib
import ipaddress
import json
import math
import os
from pathlib import Path
import platform
import shutil
import socket
import subprocess
import sys
from time import monotonic
from urllib.parse import urlsplit

from mixed_expedition_fixture import (
    DEFAULT_HOTSPOT_INTERVAL, DEFAULT_HOTSPOT_RECORDS, build_fixture_host, verify_rewards, write_fixture,
)
SERVER = Path(__file__).resolve().parents[1]
PREFIX = "MIXED_SOAK "
CLIENT_PROJECT = SERVER.parent / "client/network/Astra.Network.Tests"
DLL = SERVER / "out/bridge/Release/astra_native.dll"
EVENTS = {"start", "action", "reconnect", "round", "complete"}
PATH_KEYS = ("udp_ca", "dll", "tls_cert", "tls_key", "record_directory", "combat_trace_file")


def write_json(path, document, *, exclusive=False, private=False):
    if private:
        descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        stream = os.fdopen(descriptor, "w", encoding="utf-8")
    else:
        stream = path.open("x" if exclusive else "w", encoding="utf-8")
    with stream:
        json.dump(document, stream, ensure_ascii=False, indent=2, allow_nan=False)
        stream.write("\n")


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8-sig"))


def machine():
    return {"name": socket.gethostname(), "system": platform.system(), "architecture": platform.machine()}


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def prepare(directory, original, settings, records, interval, *, native=None):
    from test_postgresql import temporary_workspace

    directory.mkdir(parents=True, exist_ok=True)
    config = directory / "mixed-soak.json"
    map_path = directory / "mixed-soak-map.json"
    fixture = directory / "fixture.json"
    binary = directory / ("astra-mixed-soak.exe" if os.name == "nt" else "astra-mixed-soak")
    if any(path.exists() for path in (config, map_path, fixture, binary)):
        raise ValueError("choose a new preparation directory")
    host = settings.setdefault("host", {})
    if host.get("release_artifacts"):
        raise ValueError("use a dedicated test configuration for the hotspot authority")
    for key in PATH_KEYS:
        if host.get(key):
            host[key] = str((original / host[key]).resolve())
    with temporary_workspace() as work:
        build_fixture_host(binary, work, records, interval)
    templates = write_fixture(map_path)
    host.update(exploration_config=str(map_path), effect_journal_directory=str(directory / "effects"))
    host.setdefault("node", "mixed-soak")
    if native:
        host["dll"] = str(native)
    settings.setdefault("gameplay", {}).update(character_templates=templates, starting_character="seam-alpha")
    write_json(config, settings, private=True)
    write_json(fixture, {"node": host["node"], "host": machine(), "server_sha256": digest(binary),
                         "map_sha256": digest(map_path), "records": records, "interval_ticks": interval},
               exclusive=True)
    return binary, config


def origin(value):
    try:
        parsed = urlsplit(value)
        if (parsed.scheme not in ("http", "https") or not parsed.hostname or parsed.username is not None or
                parsed.path not in ("", "/") or parsed.query or parsed.fragment):
            raise ValueError
        if parsed.port is not None and parsed.port == 0:
            raise ValueError
    except ValueError as error:
        raise argparse.ArgumentTypeError("expected an HTTP or HTTPS origin, without credentials or a path") from error
    return value.rstrip("/")


def duration(values):
    values = sorted(values)
    if not values:
        return {"samples": 0}
    if any(type(value) not in (float, int) or not math.isfinite(value) or value < 0 for value in values):
        raise ValueError("invalid duration sample")
    return {"samples": len(values), "min_ms": round(values[0], 3), "max_ms": round(values[-1], 3),
            **{key: round(values[math.ceil(len(values) * q) - 1], 3)
               for key, q in (("p50_ms", .5), ("p95_ms", .95), ("p99_ms", .99))}}


def run_worker(sdk, args, url, readback, label):
    cmd = ["dotnet", str(sdk)] if sdk.suffix == ".dll" else [str(sdk)]
    cmd.extend(("expedition-mixed-soak", url, readback, str(args.seconds), str(args.offline_ms), label))
    if args.manifest_sha256:
        cmd.append(args.manifest_sha256)
    if args.tls_pin:
        cmd.extend(("--tls-pin", args.tls_pin))
    started = monotonic()
    result = subprocess.run(cmd, capture_output=True, encoding="utf-8", errors="replace",
                            timeout=args.seconds + 115)
    events = [json.loads(line[len(PREFIX):]) for line in result.stdout.splitlines() if line.startswith(PREFIX)]
    row = {"label": label, "process_elapsed_ms": round((monotonic() - started) * 1000, 3),
           "returncode": result.returncode, "events": events}
    if result.returncode:
        row["error"] = result.stderr[-4000:]
    return row


def validate_worker(worker, args, node):
    events = worker["events"]
    if (worker["returncode"] or len(events) < 3 or events[0].get("event") != "start" or
            events[-1].get("event") != "complete" or any(event.get("event") not in EVENTS for event in events)):
        raise ValueError(f"{worker['label']} failed to finish")
    by_type = {kind: [event for event in events if event["event"] == kind] for kind in EVENTS}
    start, end = by_type["start"], by_type["complete"]
    rounds, actions, reconnects = (by_type[kind] for kind in ("round", "action", "reconnect"))
    if (len(start) != 1 or len(end) != 1 or start[0]["label"] != worker["label"] or
            end[0]["label"] != worker["label"] or end[0]["elapsed_ms"] < args.seconds * 1000 or
            not rounds or len(rounds) != end[0]["rounds"] or len(reconnects) != len(rounds)):
        raise ValueError("measurement window or completed rounds are missing")
    rooms = {event["room"]: event for event in rounds}
    keys = {(event["room"], event["epoch"], event["sequence"], event["actor"]) for event in actions}
    applied = Counter(event["room"] for event in actions if event["result"] == "Applied")
    if len(keys) != len(actions) or len(rooms) != len(rounds) or any(event["room"] not in rooms for event in actions):
        raise ValueError("unexpected room or duplicate action receipt")
    for i, event in enumerate(rounds, 1):
        if (event["label"] != worker["label"] or event["round"] != i or
                node and event["node"] != node or
                event["hotspot_records"] != args.records or len(event["crossings"]) != 2 or
                not 0 < event["crossings"][0] < event["crossings"][1] or
                any(len(event[field]) != 2 or min(event[field]) <= 0
                    for field in ("snapshots", "hotspot_updates", "hotspot_during_combat")) or
                not event["action_count"] or applied[event["room"]] != event["action_count"]):
            raise ValueError("a round is missing ordered AOI, concurrent hotspot or combat evidence")
    actors_by_action = {}
    for room, epoch, sequence, actor in keys:
        actors_by_action.setdefault((room, epoch, sequence), set()).add(actor)
    if {event["room"] for event in reconnects} != rooms.keys():
        raise ValueError("a round is missing its reconnect")
    for event in reconnects:
        action_key = (event["room"], event["epoch"], event["peer_action"])
        if (event["outage_ms"] < args.offline_ms or
                min(event["peer_snapshots"], event["peer_ticks"], event["peer_hotspot_updates"]) <= 0 or
                not actors_by_action.get(action_key, set()).difference((event["actor"],))):
            raise ValueError("a reconnect is missing the other seat's concurrent activity")
    return rounds, actions, reconnects


def drive(args, url, readback, sdk, *, kind, node=None):
    now = datetime.now(timezone.utc)
    label = now.strftime("%H%M%S%f")
    report = {"format_version": 1, "kind": kind, "client_machine": machine(), "started_at": now.isoformat(),
              "entry": url, "readback": readback, "minimum_seconds": args.seconds, "records": args.records,
              "workers": [], "errors": [], "rounds": [], "completed": False}
    actions, reconnects = [], []
    with ThreadPoolExecutor(max_workers=args.workers) as group:
        runs = [group.submit(run_worker, sdk, args, url, readback, f"{label}-{i + 1}") for i in range(args.workers)]
        for run in runs:
            try:
                worker = run.result()
                report["workers"].append(worker)
                rounds, receipts, resumes = validate_worker(worker, args, node)
                report["rounds"].extend(rounds)
                actions.extend(receipts)
                reconnects.extend(resumes)
            except (OSError, subprocess.SubprocessError, KeyError, TypeError, ValueError) as error:
                report["errors"].append(str(error))
    report["action_confirmation"] = duration([event["duration_ms"] for event in actions])
    report["recovery"] = duration([event["recovery_ms"] for event in reconnects])
    report["outage_including_intentional_delay"] = duration([event["outage_ms"] for event in reconnects])
    report["hotspot_record_revisions"] = sum(sum(event["hotspot_updates"]) for event in report["rounds"])
    for key, maximum in (("action_confirmation", args.max_action_p99_ms), ("recovery", args.max_recovery_p99_ms)):
        if maximum is not None and report[key].get("p99_ms", math.inf) > maximum:
            report["errors"].append(f"{key} exceeded the configured P99 budget")
    report["completed"] = not report["errors"]
    return report


def sdk_build(work, native):
    if os.name != "nt":
        raise ValueError("the C# GNS driver currently requires Windows x64")
    sdk_dir = work / "sdk"
    subprocess.run(["dotnet", "build", CLIENT_PROJECT, "-c", "Release", "--nologo", "-o", sdk_dir,
                    f"-p:AstraNativeDll={native.resolve(strict=True)}"], timeout=120, check=True)
    return sdk_dir / "Astra.Network.Tests.dll"


def show(report, output):
    write_json(output, report)
    print(json.dumps({key: value for key, value in report.items() if key not in ("rounds", "workers")},
                     ensure_ascii=False), flush=True)


def verify(report, psql, fixture):
    if not report["completed"]:
        raise ValueError("client measurement did not complete")
    if fixture["records"] != report["records"] or {row["node"] for row in report["rounds"]} != {fixture["node"]}:
        raise ValueError("different hotspot fixture or authority node")
    if report["kind"] == "remote":
        if report["client_machine"]["name"].casefold() == fixture["host"]["name"].casefold():
            raise ValueError("the report and fixture name the same machine; classified as loopback")
        for row in report["rounds"]:
            address, separator, port = row["udp"].rpartition(":")
            if not separator or not 1 <= int(port) <= 65535:
                raise ValueError("the report is missing its advertised UDP address")
            ip = ipaddress.ip_address(address.strip("[]"))
            if ip.is_loopback or ip.is_unspecified:
                raise ValueError("remote acceptance requires a non-loopback UDP address")
    result = verify_rewards(psql, report["rounds"])
    return {"kind": report["kind"], "client_machine": report["client_machine"], "client_started_at": report["started_at"],
            "verification_machine": machine(), "fixture": fixture, "postgresql": result, "passed": result["passed"]}


def local(args):
    from postgres_scenarios import game_host
    from test_postgresql import docker_command, temporary_postgresql, temporary_workspace

    with temporary_workspace() as workspace, temporary_postgresql(docker_command(args.wsl_distro), args.image) as pg:
        native = args.native.resolve(strict=True)
        sdk = sdk_build(workspace, native)
        binary, config = prepare(workspace, workspace, {"format_version": 1, "database": {"dsn": pg.dsn}},
                                 args.records, args.interval_ticks, native=native)
        subprocess.run([binary, "migrate", "-config", config], check=True, timeout=45)
        with game_host(binary, native, workspace, dict(os.environ), "mixed-soak", config=config, cluster=False) as url:
            report = drive(args, url, url, sdk, kind="loopback", node="mixed-soak")
        if report["completed"]:
            report["settlement"] = verify(report, pg.command("psql", "--dbname", pg.name),
                                          read_json(workspace / "fixture.json"))
            report["completed"] = report["settlement"]["passed"]
        show(report, args.output)
        return 0 if report["completed"] else 1


def require_remote_https(url):
    location = urlsplit(url)
    if location.hostname == "localhost" or location.scheme != "https":
        raise ValueError("run requires the remote staging HTTPS origin")
    try:
        address = ipaddress.ip_address(location.hostname)
    except ValueError:
        address = None
    if address and (address.is_loopback or address.is_unspecified):
        raise ValueError("run requires a non-loopback staging host")


def remote(args):
    readback = args.readback or args.entry
    require_remote_https(args.entry)
    require_remote_https(readback)
    if args.sdk:
        report = drive(args, args.entry, readback, args.sdk.resolve(strict=True), kind="remote", node=args.node)
    else:
        from test_postgresql import temporary_workspace
        with temporary_workspace() as work:
            report = drive(args, args.entry, readback, sdk_build(work, args.native), kind="remote", node=args.node)
    show(report, args.output)
    return 0 if report["completed"] else 1


def fixture_args(parser):
    parser.add_argument("--records", type=int, default=DEFAULT_HOTSPOT_RECORDS)
    parser.add_argument("--interval-ticks", type=int, default=DEFAULT_HOTSPOT_INTERVAL)


def workload_args(parser, *, seconds):
    parser.add_argument("--seconds", type=int, default=seconds)
    parser.add_argument("--workers", type=int, default=2)
    parser.add_argument("--offline-ms", type=int, default=850)
    parser.add_argument("--max-action-p99-ms", type=float)
    parser.add_argument("--max-recovery-p99-ms", type=float)
    parser.add_argument("--manifest-sha256")
    parser.add_argument("--tls-pin", help="SHA-256 of the HTTPS server leaf certificate in DER")
    parser.add_argument("--native", type=Path, default=DLL)
    parser.add_argument("--output", type=Path, required=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    prepare_command = commands.add_parser("prepare", help="stage a load-only authority and map")
    prepare_command.add_argument("--config", type=Path, required=True)
    prepare_command.add_argument("--directory", type=Path, required=True)
    prepare_command.add_argument("--native", type=Path)
    fixture_args(prepare_command)
    run = commands.add_parser("run", help="run GNS drivers against a dedicated remote HTTPS deployment")
    run.add_argument("--entry", type=origin, required=True)
    run.add_argument("--readback", type=origin)
    run.add_argument("--node")
    run.add_argument("--sdk", type=Path, help="managed assembly or a self-contained acceptance-driver executable")
    run.add_argument("--records", type=int, default=DEFAULT_HOTSPOT_RECORDS)
    workload_args(run, seconds=1800)
    check = commands.add_parser("verify", help="independently check the reported outcomes in PostgreSQL")
    check.add_argument("--report", type=Path, required=True)
    check.add_argument("--fixture", type=Path, required=True)
    check.add_argument("--output", type=Path, required=True)
    check.add_argument("--psql", default="psql")
    check.add_argument("--database", help="psql database or libpq service; use pgpass for credentials")
    loopback = commands.add_parser("local", help="build, run and verify using disposable local PostgreSQL")
    loopback.add_argument("--wsl-distro")
    loopback.add_argument("--image", default="postgres:17-bookworm")
    fixture_args(loopback)
    workload_args(loopback, seconds=30)
    args = parser.parse_args()
    if args.command in ("local", "run"):
        if not 2 <= args.records <= 4094:
            parser.error("use 2–4,094 hotspot records")
        if not (1 <= args.seconds <= 86400 and 1 <= args.workers <= 5 and 300 <= args.offline_ms <= 5000):
            parser.error("use 1–86,400 seconds, 1–5 workers and 300–5,000 ms of intentional outage")
        for target in (args.max_action_p99_ms, args.max_recovery_p99_ms):
            if target is not None and (not math.isfinite(target) or target <= 0):
                parser.error("P99 budgets must be finite positive durations in milliseconds")
    try:
        if args.command == "prepare":
            binary, config = prepare(args.directory.resolve(), args.config.resolve().parent, read_json(args.config),
                                     args.records, args.interval_ticks, native=args.native.resolve() if args.native else None)
            print(f"{binary} migrate -config {config}\n{binary} serve -config {config}")
        elif args.command == "run":
            return remote(args)
        elif args.command == "local":
            return local(args)
        else:
            psql = [shutil.which(args.psql) or args.psql]
            if args.database:
                psql += ["--dbname", args.database]
            result = verify(read_json(args.report), psql, read_json(args.fixture))
            show(result, args.output)
            return 0 if result["passed"] else 1
    except (OSError, subprocess.SubprocessError, KeyError, TypeError, ValueError, RuntimeError) as error:
        print(f"Mixed expedition acceptance failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
