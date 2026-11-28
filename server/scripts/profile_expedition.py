"""Profile a Windows game host and a disposable PostgreSQL container with real SDK clients."""

import argparse
from contextlib import ExitStack, contextmanager
from dataclasses import dataclass
import json
import math
import os
from pathlib import Path
import re
import secrets
import subprocess
import tempfile
import time
from urllib.request import Request, urlopen

import psutil

from postgres_scenarios import SERVER, game_host, request
from test_postgresql import docker_command, temporary_postgresql


def cpu_list(text):
    return sorted({int(x) for x in text.split(",")})


@contextmanager
def profile_directory():
    temporary = tempfile.TemporaryDirectory(prefix="astra-host-profile-")
    try:
        yield Path(temporary.name)
    finally:
        # Windows error reporting can briefly keep a failed SDK's DLL open.
        for attempt in range(20):
            try:
                temporary.cleanup()
                break
            except PermissionError:
                if attempt == 19:
                    raise
                time.sleep(.5)


def reading(process):
    with process.oneshot():
        cpu = process.cpu_times()
        memory = process.memory_info()
        io = process.io_counters()
    return (cpu.user + cpu.system, memory.rss, memory.private, io.read_bytes, io.write_bytes)


def summarize(samples):
    seconds = samples[-1][0] - samples[0][0]
    first, last = samples[0][1], samples[-1][1]
    return {
        "average_cores": round((last[0] - first[0]) / seconds, 3),
        "peak_interval_cores": round(max((b[1][0] - a[1][0]) / (b[0] - a[0])
                                         for a, b in zip(samples, samples[1:])), 3),
        "peak_working_set_mib": round(max(v[1] for _, v in samples) / 2**20, 1),
        "peak_private_mib": round(max(v[2] for _, v in samples) / 2**20, 1),
        "process_io_read_mib": round((last[3] - first[3]) / 2**20, 2),
        "process_io_write_mib": round((last[4] - first[4]) / 2**20, 2),
    }


def histogram(origin, token):
    query = Request(origin + "/metrics", headers={"Authorization": "Bearer " + token})
    with urlopen(query, timeout=5) as response:
        return {k: float(v) for k, v in (line.split() for line in response.read().decode().splitlines()
                                         if line.startswith("astra_room_tick_duration_seconds_"))}


def tick_result(first, last):
    values = {key: last[key] - first[key] for key in first}
    prefix = "astra_room_tick_duration_seconds_"
    count = int(values[prefix+"count"])
    buckets = sorted((float(k.split('"')[1]) * 1000, v) for k, v in values.items() if "_bucket{" in k)
    return {"count": count, "mean_ms": round(values[prefix+"sum"] * 1000 / count, 3),
            **{f"p{p}_upper_ms": next(bound for bound, n in buckets if n >= math.ceil(count*p/100))
               for p in (95, 99)}}


def postgres_snapshot(database):
    # pg_stat_database is per database. pg_stat_wal includes the entire
    # disposable instance, including the checkpointer and other background work.
    query = """
        SELECT json_build_object(
            'transactions_committed', d.xact_commit, 'transactions_rolled_back', d.xact_rollback,
            'blocks_read', d.blks_read, 'buffer_hits', d.blks_hit, 'temp_bytes', d.temp_bytes,
            'instance_wal_bytes', w.wal_bytes, 'instance_wal_records', w.wal_records)
        FROM pg_stat_database d CROSS JOIN pg_stat_wal w WHERE d.datname = current_database()
    """
    output = database.exec("-At", "-c", query, capture_output=True, text=True).stdout
    return json.loads(output)


@dataclass(frozen=True)
class ContainerSample:
    timestamp: float
    cpu_seconds: float
    memory_bytes: int
    cpuset: str
    quota_period_us: str


def container_snapshot(database):
    # Two boundary samples keep the database cgroup's own monitoring work small.
    command = r"""
        cd /sys/fs/cgroup
        if [ -f cgroup.controllers ]; then
            awk '$1 == "usage_usec" {printf "%.9f\n", $2 * 1.0e-6}' cpu.stat
            cat memory.current cpuset.cpus.effective cpu.max
        else
            awk '{printf "%.9f\n", $1 * 1.0e-9}' cpuacct/cpuacct.usage
            cat memory/memory.usage_in_bytes cpuset/cpuset.cpus
            paste -d ' ' cpu/cpu.cfs_quota_us cpu/cpu.cfs_period_us
        fi
    """
    begin = time.monotonic()
    output = subprocess.check_output([*database.docker, "exec", database.container, "sh", "-ec", command],
                                     timeout=10, text=True)
    timestamp = (begin + time.monotonic()) / 2
    cpu_seconds, memory_bytes, cpus, quota = output.splitlines()
    return ContainerSample(timestamp, float(cpu_seconds), int(memory_bytes), cpus, quota)


def stop_process(process):
    if process.poll() is None:
        process.kill()
        process.wait(timeout=5)


def wait_for(process, path, marker, timeout):
    deadline = time.monotonic() + timeout
    while True:
        content = path.read_text(encoding="utf-8", errors="replace")
        if marker in content:
            return content
        if process.poll() is not None or time.monotonic() > deadline:
            raise RuntimeError(f"Timed out or SDK exited waiting for {marker}: " + content[-1600:])
        time.sleep(.05)


def measure(args, directory, exe, sdk, native, env, database):
    if args.cpus:
        env = dict(env, GOMAXPROCS=str(len(args.cpus)))
    email, password = "operator@example.test", secrets.token_hex(20)
    subprocess.run([exe, "migrate"], env=env, cwd=directory, check=True)
    subprocess.run([exe, "provision-admin", "-email", email, "-name", "Profiler"], cwd=directory,
                   env=dict(env, ASTRA_ADMIN_PASSWORD=password), check=True)
    with game_host(exe, native, directory, env, "profile", cluster=True, expose_process=True) as (origin, process), ExitStack() as stack:
        host = psutil.Process(process.pid)
        if args.cpus:
            host.cpu_affinity(args.cpus)
        token = request(origin, "/v1/admin/sessions", {"email": email, "password": password})["access_token"]
        clients, forest_rooms = [], set()
        for i in range(args.rooms):
            path = directory / f"sdk-{i}.log"
            output = stack.enter_context(path.open("wb"))
            p = subprocess.Popen(["dotnet", sdk, "expedition-profile", origin, origin, str(args.seconds)],
                                 stdin=subprocess.PIPE, stdout=output, stderr=subprocess.STDOUT,
                                 creationflags=subprocess.CREATE_NO_WINDOW)
            stack.callback(p.stdin.close)
            stack.callback(stop_process, p)
            if args.client_cpus:
                psutil.Process(p.pid).cpu_affinity(args.client_cpus)
            clients.append((p, path))
        # The live API allows 30 auth requests per IP/minute. Each fresh player
        # registers and logs in. Keep one call available for the operator login.
        for i in range(args.rooms * 8):
            if i % 14 == 0:
                if i:
                    time.sleep(max(0, next_window - time.monotonic()))
                next_window = time.monotonic() + 61
                print(f"Preparing players {i+1}..{min(i+14,args.rooms*8)} before measurement", flush=True)
            p, path = clients[i // 8]
            p.stdin.write(b"register\n")
            p.stdin.flush()
            wait_for(p, path, f"Profile registered {i % 8+1}.", 18)
        for p, _ in clients:
            p.stdin.write(b"join\n")
            p.stdin.flush()
        for i, (p, path) in enumerate(clients):
            log = wait_for(p, path, "Eight explorers active in room", 45)
            joined = re.search(r"Eight explorers active in room (\S+) on", log)
            forest_rooms.add(joined.group(1))
            print(f"{i+1}/{args.rooms} eight-player rooms joined", flush=True)
        if len(forest_rooms) != args.rooms:
            raise RuntimeError("Expected each eight-player group to join a distinct forest")

        def room_metrics():
            data = request(origin, "/v1/admin/dashboard", token=token)
            return {r["id"]: r["metrics"] for r in data["rooms"]}

        samples = []
        initial_io = postgres_snapshot(database)
        initial_db = container_snapshot(database)
        initial_metrics, initial_hist = room_metrics(), histogram(origin, token)
        start = time.monotonic()
        while True:
            now = time.monotonic()
            samples.append((now, reading(host)))
            if any(p.poll() is not None for p, _ in clients):
                break
            if now - start > args.seconds + 65:
                raise RuntimeError("SDKs did not finish within the profiling deadline")
            time.sleep(.5)
        duration = now - start
        final_hist, final_metrics = histogram(origin, token), room_metrics()
        final_db = container_snapshot(database)
        final_io = postgres_snapshot(database)
        if args.cpus and host.cpu_affinity() != args.cpus:
            raise RuntimeError("Windows host CPU affinity changed during sampling")
        if (final_db.cpuset, final_db.quota_period_us) != (initial_db.cpuset, initial_db.quota_period_us):
            raise RuntimeError("Database container CPU allocation changed during sampling")
        if len(samples) < 3:
            raise RuntimeError("No common measurement window; increase --seconds")
        snapshots = 0
        rtt_p95, snapshot_rates, failed = [], [], []
        for i, (p, path) in enumerate(clients):
            code = p.wait(timeout=args.seconds + 30)
            output = path.read_text(encoding="utf-8", errors="replace")
            result = re.search(r"8-player expedition PASS: ([\d.]+)s, snapshots (\d+)", output)
            if code or not result:
                failed.append(i + 1)
                print(f"Room {i+1} SDK failed: {output[-2300:]}", flush=True)
                continue
            group_snapshots = int(result.group(2))
            snapshots += group_snapshots
            snapshot_rates.append(round(group_snapshots / (8 * float(result.group(1))), 2))
            rtt_p95.append(float(re.search(r"RTT sampled at pong,.*?p95=([\d.]+) ms", output).group(1)))
        common = initial_metrics.keys() & final_metrics.keys()
        forest_rates = [(final_metrics[k]["tick"]-initial_metrics[k]["tick"]) / duration for k in common & forest_rooms]
        db_seconds = final_db.timestamp - initial_db.timestamp
        report = {
            "rooms": args.rooms, "players": args.rooms * 8, "failed_sdk_groups": failed,
            "host_pid": host.pid, "windows_host_logical_cpus": host.cpu_affinity(),
            "client_logical_cpus": args.client_cpus, "overlap_seconds": round(duration, 2),
            "all_scenario_snapshots": snapshots, "tick_window": tick_result(initial_hist, final_hist),
            "all_scenario_snapshot_hz_per_seat_range": [min(snapshot_rates), max(snapshot_rates)] if snapshot_rates else [],
            "surviving_forest_tick_hz_range": [round(min(forest_rates),2), round(max(forest_rates),2)] if forest_rates else [],
            "all_scenario_room_rtt_p95_ms_range": [min(rtt_p95), max(rtt_p95)] if rtt_p95 else [],
            "postgresql_counters_delta": {key: final_io[key] - value for key, value in initial_io.items()},
            "postgresql_container": {
                "image": args.image, "data_storage": "tmpfs", "linux_cpuset": final_db.cpuset,
                "cgroup_quota_and_period_us": final_db.quota_period_us, "sample_seconds": round(db_seconds, 3),
                "average_cores": round((final_db.cpu_seconds - initial_db.cpu_seconds) / db_seconds, 3),
                "memory_start_mib": round(initial_db.memory_bytes / 2**20, 1),
                "memory_end_mib": round(final_db.memory_bytes / 2**20, 1),
            },
            "lifetime_peak_tick_ms_of_surviving_rooms": max((m["peak_step_ms"] for m in final_metrics.values()), default=0),
            "slow_tick_delta_surviving_rooms": sum(m["slow_steps"] - initial_metrics.get(k, {}).get("slow_steps", 0)
                                                   for k, m in final_metrics.items()),
            "initial_rooms_still_observed": len(common),
            "windows_host": summarize(samples),
        }
        print(json.dumps(report, indent=2), flush=True)
        if args.output:
            args.output.write_text(json.dumps(report, indent=2)+"\n", encoding="utf-8")
        if failed:
            raise RuntimeError(f"{len(failed)} SDK groups failed end-to-end checks")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rooms", type=int, default=4)
    parser.add_argument("--seconds", type=int, default=45)
    parser.add_argument("--cpus", type=cpu_list, help="Windows logical CPUs for the game host, e.g. 4,6")
    parser.add_argument("--client-cpus", type=cpu_list, help="Separate CPU list for the SDK load generators")
    parser.add_argument("--wsl-distro", help="run Docker from this WSL distribution")
    parser.add_argument("--image", default="postgres:17-bookworm", help="PostgreSQL container image")
    parser.add_argument("--native", type=Path, default=SERVER / "out/bridge/Release/astra_native.dll",
                        help="path to an existing Windows astra_native.dll")
    parser.add_argument("--output", type=Path, help="Optional destination for the JSON summary")
    args = parser.parse_args()
    if os.name != "nt" or args.rooms < 1 or args.seconds < 30:
        parser.error("Use Windows, at least one room and at least 30 seconds")
    available = set(psutil.Process().cpu_affinity())
    if not set((args.cpus or []) + (args.client_cpus or [])) <= available:
        parser.error("The requested CPUs must be available to this process")
    if set(args.cpus or []) & set(args.client_cpus or []):
        parser.error("Choose separate Windows CPUs for the host and the SDKs")
    native = args.native.resolve(strict=True)
    with profile_directory() as directory:
        exe = directory / "astra-profile.exe"
        sdk = directory / "client/Astra.Network.Tests.dll"
        subprocess.run(["go", "build", "-o", exe, "./cmd/astra"], check=True, cwd=SERVER)
        subprocess.run(["dotnet", "build", SERVER.parent / "client/network/Astra.Network.Tests", "-c", "Release",
                        "--nologo", "-o", sdk.parent, f"-p:AstraNativeDll={native}"], check=True)
        config = directory / "profile.json"
        config.write_text(json.dumps({"format_version": 1, "host": {"record_directory": str(directory / "journals")},
            "smtp": {"enabled": False}, "steam": {"enabled": False},
            "gameplay": {"character_templates": [{"key": "vanguard", "name": "Explorer", "initial": {"level": 1,
                "attributes": {"max_health": 8000, "move_units_per_tick": 80, "attack_damage": 1, "attack_range": 1000}
            }}]}}), encoding="utf-8")
        with temporary_postgresql(docker_command(args.wsl_distro), args.image) as database:
            env = dict(os.environ, ASTRA_POSTGRES_DSN=database.dsn, ASTRA_CONFIG=str(config),
                       ASTRA_CLUSTER_KEY=secrets.token_hex(32))
            measure(args, directory, exe, sdk, native, env, database)


if __name__ == "__main__":
    main()
