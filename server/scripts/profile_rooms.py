"""Measure real Windows room workloads against a disposable PostgreSQL instance."""

import argparse
from collections import Counter
from contextlib import ExitStack
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
import json
import math
import os
from pathlib import Path
import queue
import re
import secrets
import subprocess
import sys
import threading
import time

import psutil

from postgres_scenarios import SERVER, game_host, provision_admin, request
from postgres_live_recovery import tcp_gate
from profile_expedition import (
    container_snapshot, cpu_list, histogram, postgres_snapshot, reading,
    stop_process, summarize, tick_result,
)
from test_postgresql import docker_command, temporary_postgresql, temporary_workspace
from redis_live_recovery import temporary_redis


EVENT_PREFIX = "LOAD "
KEY = re.compile(r"[a-zA-Z0-9_.-]{1,96}\Z")
ATTEMPT_PHASES = ("join", "retry", "resume", "fresh")
TRAFFIC_KEYS = tuple(f"{direction}_{delivery}_{unit}"
                     for direction in ("sent", "received")
                     for delivery in ("reliable", "unreliable")
                     for unit in ("messages", "bytes"))
SEAT_COUNTERS = ("snapshots", "inputs", "movements", "record_changes")
TICK_COUNTER = "astra_room_tick_duration_seconds_count"
RUN_ERRORS = (OSError, subprocess.SubprocessError, RuntimeError, ValueError, KeyError, TypeError, ArithmeticError, psutil.Error)


class ProfileStopped(Exception):
    """The report already contains the failure details."""


def integer(value):
    if type(value) is not int or value < 0:
        raise ValueError("expected a nonnegative integer")
    return value


def milliseconds(value):
    if type(value) not in (int, float) or not math.isfinite(value) or value < 0:
        raise ValueError("expected a finite duration")
    return value


def key(value):
    if not isinstance(value, str) or not KEY.fullmatch(value):
        raise ValueError("expected an identifier")
    return value


def metrics_row(row, keys):
    if not isinstance(row, dict) or set(row) != set(keys):
        raise ValueError("invalid client counter schema")
    return {name: integer(row[name]) for name in keys}


def distribution(values):
    ordered = sorted(values)
    if not ordered:
        return {"count": 0}
    return dict(count=len(ordered), minimum=round(ordered[0], 3), maximum=round(ordered[-1], 3),
                p50=round(ordered[math.ceil(len(ordered) * .5) - 1], 3),
                p95=round(ordered[math.ceil(len(ordered) * .95) - 1], 3),
                p99=round(ordered[math.ceil(len(ordered) * .99) - 1], 3))


@dataclass
class Worker:
    index: int
    process: subprocess.Popen
    mode: str
    registered: int = 0
    ready: dict | None = None
    started: bool = False
    phases: set = field(default_factory=set)
    attempts: dict = field(default_factory=dict)
    failures: list = field(default_factory=list)
    result: dict | None = None
    left: bool = False
    eof: bool = False
    reader: threading.Thread | None = None

    def consume_attempt(self, raw, requested_seats):
        if not isinstance(raw, dict) or raw.get("phase") not in ATTEMPT_PHASES or type(raw.get("ok")) is not bool:
            raise ValueError("invalid attempt schema")
        code = raw.get("code")
        if not raw["ok"]:
            code = key(code)
        elif code not in (None, ""):
            raise ValueError("successful attempt has a failure code")
        attempt = dict(seat=integer(raw.get("seat")), phase=raw["phase"], started_ms=milliseconds(raw.get("started_ms")),
                       duration_ms=milliseconds(raw.get("duration_ms")), ok=raw["ok"], code=code)
        if not 1 <= attempt["seat"] <= requested_seats:
            raise ValueError("unexpected attempt seat")
        identity = (attempt["seat"], attempt["phase"], attempt["started_ms"])
        if self.attempts.setdefault(identity, attempt) != attempt:
            raise ValueError("conflicting copies of an attempt")


def read_events(worker, incoming):
    try:
        with worker.process.stdout as output:
            for line in output:
                if line.startswith(EVENT_PREFIX):
                    incoming.put((worker, line[len(EVENT_PREFIX):]))
    finally:
        incoming.put((worker, None))


def close_worker(worker):
    if worker.process.stdin:
        worker.process.stdin.close()
    stop_process(worker.process)
    worker.reader.join(timeout=2)


class LoadDriver:
    def __init__(self, args, report):
        self.args = args
        self.report = report
        self.workers = []
        self.incoming = queue.Queue()
        self.sample = lambda: None

    def fail(self, stage, code, worker=None, **extra):
        failure = {"stage": stage, "code": code, **extra}
        if worker is not None:
            failure["room_index"] = worker.index
            if failure not in worker.failures:
                worker.failures.append(failure)
        if failure not in self.report["failures"]:
            self.report["failures"].append(failure)

    def open_workers(self, origin, sdk, env, stack):
        for index in range(1, self.args.rooms + 1):
            mode = self.args.scenario if self.args.scenario != "mixed" else ("arena", "expedition", "farm")[(index - 1) % 3]
            process = subprocess.Popen(["dotnet", sdk, "room-load", origin, mode, str(self.args.seats),
                                        str(self.args.arrival_ms), str(int(self.args.fail_first)), str(index)], stdin=subprocess.PIPE,
                                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT, encoding="utf-8", errors="replace",
                                       creationflags=subprocess.CREATE_NO_WINDOW, env=env)
            worker = Worker(index, process, mode)
            worker.reader = threading.Thread(target=read_events, args=(worker, self.incoming), daemon=True)
            self.workers.append(worker)
            worker.reader.start()
            stack.callback(close_worker, worker)
            if self.args.client_cpus:
                psutil.Process(process.pid).cpu_affinity(self.args.client_cpus)

    def consume(self, worker, raw):
        if raw is None:
            worker.eof = True
            return
        try:
            event = json.loads(raw)
            if not isinstance(event, dict):
                raise ValueError("event must be an object")
            match event.get("event"):
                case "registered":
                    count = integer(event.get("count"))
                    if count != worker.registered + 1 or count > self.args.seats:
                        raise ValueError("unexpected registered count")
                    worker.registered = count
                case "attempt":
                    worker.consume_attempt(event.get("attempt"), self.args.seats)
                case "ready" | "phase" as name:
                    attempts = event.get("attempts")
                    if not isinstance(attempts, list):
                        raise ValueError("invalid attempt batch")
                    for attempt in attempts:
                        worker.consume_attempt(attempt, self.args.seats)
                    if name == "ready":
                        if worker.ready is not None:
                            raise ValueError("duplicate ready message")
                        worker.ready = dict(room_id=key(event.get("room_id")), capacity=integer(event.get("capacity")),
                                            seats_ready=integer(event.get("seats_ready")))
                        if worker.ready["capacity"] < self.args.seats or worker.ready["seats_ready"] != self.args.seats:
                            self.fail("join", "capacity_or_seat_count", worker)
                    else:
                        phase = event.get("phase")
                        if phase not in ("resume", "fresh") or phase in worker.phases:
                            raise ValueError("invalid rebuild phase")
                        worker.phases.add(phase)
                case "started":
                    if worker.started or worker.ready is None:
                        raise ValueError("unexpected start message")
                    worker.started = True
                case "result":
                    room = key(event.get("room_id"))
                    if worker.result is not None or worker.ready is None or room != worker.ready["room_id"]:
                        raise ValueError("result room mismatch")
                    seats = event.get("seats")
                    if not isinstance(seats, list):
                        raise ValueError("invalid result seats")
                    rows = []
                    for seat in seats:
                        keys = ("seat", *SEAT_COUNTERS)
                        if not isinstance(seat, dict) or not all(name in seat for name in keys):
                            raise ValueError("invalid seat counters")
                        samples = seat.get("confirmations")
                        if not isinstance(samples, list) or len(samples) > 1024 or not all(
                                sample["kind"] in ("input", "action") and integer(sample["actor"]) > 0
                                and (sample.get("authority") is None or key(sample["authority"]))
                                and integer(sample["sequence"]) > 0 and integer(sample["tick"]) > 0
                                and milliseconds(sample["started_ms"]) >= 0 and milliseconds(sample["duration_ms"]) >= 0
                                and (sample.get("result") is None or key(sample["result"])) for sample in samples):
                            raise ValueError("invalid confirmation timings")
                        rows.append({**{name: integer(seat[name]) for name in keys}, "traffic": metrics_row(seat.get("traffic"), TRAFFIC_KEYS),
                                     "confirmations": samples})
                    if len(rows) != self.args.seats or {row["seat"] for row in rows} != set(range(1, self.args.seats + 1)):
                        self.fail("stop", "result_seat_count", worker)
                    worker.result = dict(room_id=room, elapsed_ms=milliseconds(event.get("elapsed_ms")), seats=rows)
                case "left":
                    if worker.left or worker.result is None or key(event.get("room_id")) != worker.result["room_id"]:
                        raise ValueError("unexpected leave message")
                    worker.left = True
                case "failure":
                    extra = {} if event.get("seat") is None else {"seat": integer(event["seat"])}
                    self.fail(key(event.get("stage")), key(event.get("code")), worker, **extra)
                case _:
                    raise ValueError("unknown event")
        except (KeyError, ValueError, TypeError, OverflowError):
            self.fail("protocol", "invalid_sdk_event", worker)

    def poll(self, timeout=0):
        try:
            worker, raw = self.incoming.get(timeout=max(0, timeout))
            self.consume(worker, raw)
        except queue.Empty:
            pass
        while True:
            try:
                worker, raw = self.incoming.get_nowait()
            except queue.Empty:
                break
            self.consume(worker, raw)
        self.sample()

    def send(self, command, workers):
        for worker in workers:
            if worker.eof or worker.process.poll() is not None:
                self.fail(command, "worker_exit", worker)
                continue
            try:
                worker.process.stdin.write(command + "\n")
                worker.process.stdin.flush()
            except OSError:
                self.fail(command, "worker_input_closed", worker)

    def wait_for(self, workers, predicate, stage, timeout):
        deadline = time.monotonic() + timeout
        pending = workers
        while pending:
            remaining = deadline - time.monotonic()
            self.poll(min(.2, remaining))
            pending = [worker for worker in pending if not predicate(worker) and not worker.failures and not worker.eof]
            if remaining <= 0:
                break
        for worker in workers:
            if not predicate(worker) and not worker.failures:
                self.fail(stage, "worker_exit" if worker.eof else "timeout", worker)
        return all(predicate(worker) and not worker.failures for worker in workers)

    def phase(self, command, predicate, timeout, workers=None):
        workers = self.workers if workers is None else workers
        self.send(command, workers)
        return self.wait_for(workers, predicate, command, timeout)

    def warmup(self):
        # Use 28 of 30 permitted auth attempts per minute, leaving room for the observer login.
        batch_size = 28
        for index in range(self.args.rooms * self.args.seats):
            if index % batch_size == 0:
                if index:
                    self.wait_until(next_window, "register")
                next_window = time.monotonic() + 61
                upper = min(index + batch_size, self.args.rooms * self.args.seats)
                print(f"Preparing players {index + 1}-{upper} before measurement", file=sys.stderr, flush=True)
            worker = self.workers[index // self.args.seats]
            expected = index % self.args.seats + 1
            if not self.phase("register", lambda current: current.registered == expected, 20, [worker]):
                raise ProfileStopped()
            self.check_workers("register")

    def check_workers(self, stage):
        for worker in self.workers:
            if worker.eof and not worker.left and not worker.failures:
                self.fail(stage, "worker_exit", worker)
        if any(worker.failures for worker in self.workers):
            raise ProfileStopped()

    def wait_until(self, deadline, stage):
        while True:
            remaining = deadline - time.monotonic()
            self.poll(min(.2, remaining))
            self.check_workers(stage)
            if remaining <= 0:
                return

    def join(self):
        start = time.monotonic()
        # Room creation, each 12-second SDK attempt, and failure cleanup.
        timeout = 20 + 12 * (self.args.seats + self.args.fail_first) + (self.args.seats - 1) * self.args.arrival_ms / 1000
        all_ready = self.phase("join", lambda worker: worker.ready is not None, timeout)
        self.report["arrival"]["observed_seconds"] = round(time.monotonic() - start, 3)
        if not all_ready:
            raise ProfileStopped()
        rooms = {worker.ready["room_id"] for worker in self.workers}
        if len(rooms) != self.args.rooms:
            self.fail("join", "duplicate_room")
            raise ProfileStopped()

    def finish_report(self):
        self.poll()
        rooms = []
        for worker in self.workers:
            attempts = sorted(worker.attempts.values(), key=lambda row: (row["started_ms"], row["seat"], row["phase"]))
            rooms.append({"room_index": worker.index, "mode": worker.mode, "registered": worker.registered, "ready": worker.ready,
                          "started": worker.started, "completed_rebuilds": sorted(worker.phases), "attempts": attempts,
                          "result": worker.result, "left": worker.left, "failures": worker.failures,
                          "exit_code": worker.process.poll()})
        self.report["rooms"] = rooms
        phase_totals = {}
        for phase in ATTEMPT_PHASES:
            attempts = [row for room in rooms for row in room["attempts"] if row["phase"] == phase]
            phase_totals[phase] = {"attempted": len(attempts), "succeeded": sum(row["ok"] for row in attempts),
                                   "failed": sum(not row["ok"] for row in attempts),
                                   "failure_codes": dict(Counter(row["code"] for row in attempts if not row["ok"])),
                                   "duration_ms": distribution(row["duration_ms"] for row in attempts)}
        self.report["attempts_by_phase"] = phase_totals
        gaps, success_gaps = [], []
        for room in rooms:
            starts = sorted(row["started_ms"] for row in room["attempts"] if row["phase"] == "join")
            completed = sorted(row["started_ms"] + row["duration_ms"] for row in room["attempts"]
                               if row["phase"] in ("join", "retry") and row["ok"])
            gaps.extend(next_ - previous for previous, next_ in zip(starts, starts[1:]))
            success_gaps.extend(next_ - previous for previous, next_ in zip(completed, completed[1:]))
        arrival = self.report["arrival"]
        measured = arrival["observed_seconds"]
        arrival.update(registered_seats=sum(room["registered"] for room in rooms),
                       rooms_ready=sum(room["ready"] is not None and room["ready"]["seats_ready"] == self.args.seats for room in rooms),
                       seats_ready=sum(room["ready"]["seats_ready"] for room in rooms if room["ready"] is not None),
                       measured_join_start_gap_ms=distribution(gaps),
                       measured_successful_admission_gap_ms=distribution(success_gaps))
        arrival["ready_seats_per_second"] = round(arrival["seats_ready"] / measured, 3) if measured else None
        results = [worker.result for worker in self.workers if worker.result is not None]
        seats = [seat for result in results for seat in result["seats"]]
        self.report["sdk"] = {"reported_rooms": len(results), "reported_seats": len(seats),
                              "measurement_elapsed_ms": distribution(result["elapsed_ms"] for result in results),
                              **{name: sum(seat[name] for seat in seats) for name in SEAT_COUNTERS},
                              "application_traffic": {name: sum(seat["traffic"][name] for seat in seats) for name in TRAFFIC_KEYS}}
        for kind in ("input", "action"):
            latencies = {worker.mode: [] for worker in self.workers}
            for worker in self.workers:
                if worker.result:
                    latencies[worker.mode].extend(sample["duration_ms"] for seat in worker.result["seats"]
                                                   for sample in seat["confirmations"] if sample["kind"] == kind)
            self.report["sdk"][kind + "_confirmation_ms"] = {mode: distribution(values) for mode, values in sorted(latencies.items())}


def room_metrics(origin, token):
    return {room["id"]: room["metrics"] for room in request(origin, "/v1/admin/dashboard", token=token)["rooms"]}


def boundaries(driver, origin, observer_token, database, boundary):
    collected = {"sampled_at": {}}
    database_reads = [("postgresql", postgres_snapshot, (database,)), ("container", container_snapshot, (database,))]
    host_reads = []
    try:
        token = observer_token()
        host_reads = [("rooms", room_metrics, (origin, token)), ("histogram", histogram, (origin, token))]
    except RUN_ERRORS as error:
        driver.fail("measurement", type(error).__name__, boundary=boundary, metric="observer_session")
    # Keep realtime reads adjacent to the SDK barriers. Starting psql and
    # docker exec takes longer and needs a separately identified interval.
    metrics = database_reads + host_reads if boundary == "begin" else host_reads + database_reads
    for metric, read, args in metrics:
        started = time.perf_counter()
        try:
            collected[metric] = read(*args)
            collected["sampled_at"][metric] = (started + time.perf_counter()) / 2
        except RUN_ERRORS as error:
            driver.fail("measurement", type(error).__name__, boundary=boundary, metric=metric)
    return collected


def resource_report(driver, host, samples, begin, end):
    args = driver.args
    elapsed = samples[-1][0] - samples[0][0]
    if args.cpus and host.cpu_affinity() != args.cpus:
        driver.fail("measurement", "host_affinity_changed")
    resources = driver.report["resources"] = {
        "window_seconds": round(elapsed, 3),
        "windows_host": {"pid": host.pid, "logical_cpus": host.cpu_affinity(), "samples": len(samples),
                         **(summarize(samples) if elapsed > 0 and len(samples) >= 2 else {})},
    }
    if "rooms" in begin and "rooms" in end:
        room_seconds = end["sampled_at"]["rooms"] - begin["sampled_at"]["rooms"]
        wanted = {worker.ready["room_id"] for worker in driver.workers if worker.ready is not None}
        shared = wanted & begin["rooms"].keys() & end["rooms"].keys()
        resources["room_sample_seconds"] = round(room_seconds, 3)
        resources["rooms_missing_from_boundary"] = sorted(wanted - shared)
        if shared != wanted:
            driver.fail("measurement", "rooms_missing_from_boundary")
        resources["room_ticks"] = []
        for room in sorted(shared):
            first, last = begin["rooms"][room], end["rooms"][room]
            ticks = last["tick"] - first["tick"]
            resources["room_ticks"].append({"room_id": room, "tick_delta": ticks,
                                            "tick_hz": round(ticks / room_seconds, 3) if room_seconds > 0 else None,
                                            "slow_step_delta": last["slow_steps"] - first["slow_steps"],
                                            "lifetime_peak_step_ms": last["peak_step_ms"]})
    resources["tick_window"] = None
    if "histogram" in begin and "histogram" in end:
        resources["tick_histogram_sample_seconds"] = round(end["sampled_at"]["histogram"] - begin["sampled_at"]["histogram"], 3)
        first, last = begin["histogram"], end["histogram"]
        if last.get(TICK_COUNTER, 0) > first.get(TICK_COUNTER, 0):
            try:
                window = tick_result(first, last)
                resources["tick_window"] = {name: value if math.isfinite(value) else None for name, value in window.items()}
            except (KeyError, ValueError, OverflowError, StopIteration):
                driver.fail("measurement", "incomplete_tick_histogram")
        else:
            driver.fail("measurement", "no_room_tick_samples")
    if "container" in begin and "container" in end:
        before, after = begin["container"], end["container"]
        delta = after.timestamp - before.timestamp
        if (before.cpuset, before.quota_period_us) != (after.cpuset, after.quota_period_us):
            driver.fail("measurement", "postgres_cpu_allocation_changed")
        resources["postgresql_container"] = {
            "image": args.image, "data_storage": "tmpfs", "linux_cpuset": after.cpuset,
            "cgroup_quota_and_period_us": after.quota_period_us, "sample_seconds": round(delta, 3),
            "average_cores": round((after.cpu_seconds - before.cpu_seconds) / delta, 3) if delta > 0 else None,
            "memory_start_bytes": before.memory_bytes, "memory_end_bytes": after.memory_bytes,
        }
    if "postgresql" in begin and "postgresql" in end:
        resources["postgresql_activity_sample_seconds"] = round(end["sampled_at"]["postgresql"] - begin["sampled_at"]["postgresql"], 3)
        resources["postgresql_counters_delta"] = {name: end["postgresql"][name] - value for name, value in begin["postgresql"].items()}


def stop_measurement(driver, origin, host, observer_token, database, samples, begin):
    # Keep healthy workers in their rooms until all end counters have been sampled.
    active = [worker for worker in driver.workers if worker.started and not worker.failures and not worker.eof]
    try:
        if active:
            driver.phase("stop", lambda worker: worker.result is not None, 20, active)
        driver.sample = lambda: None
        final_sample = (time.perf_counter(), reading(host))
        if len(samples) > 1 and final_sample[0] - samples[-1][0] < .25:
            samples[-1] = final_sample
        else:
            samples.append(final_sample)
        end = boundaries(driver, origin, observer_token, database, "end")
        resource_report(driver, host, samples, begin, end)
    finally:
        driver.sample = lambda: None
        live = [worker for worker in active if worker.result is not None]
        driver.phase("leave", lambda worker: worker.left, 20, live)
        for worker in live:
            if worker.left:
                try:
                    if worker.process.wait(timeout=5) != 0:
                        driver.fail("leave", "worker_exit", worker)
                except subprocess.TimeoutExpired:
                    driver.fail("leave", "timeout", worker)


def measure(driver, origin, host, observer_token, database, redis_gate):
    args = driver.args
    begin = boundaries(driver, origin, observer_token, database, "begin")
    started = time.monotonic()
    samples = [(time.perf_counter(), reading(host))]
    next_sample = started + .5

    def sample_host():
        nonlocal next_sample
        now = time.monotonic()
        if now >= next_sample:
            samples.append((time.perf_counter(), reading(host)))
            next_sample = now + .5

    driver.sample = sample_host
    try:
        if not driver.phase("start", lambda worker: worker.started, 10):
            raise ProfileStopped()
        rebuilds = {"none": (), "resume": ("resume",), "fresh": ("fresh",), "both": ("resume", "fresh")}[args.rebuild]
        schedule = [(args.seconds * index / (len(rebuilds) + 1), phase) for index, phase in enumerate(rebuilds, 1)]
        if redis_gate is not None:
            schedule.append((args.seconds / 4, "redis_outage"))
        for offset, rebuild in sorted(schedule):
            driver.wait_until(started + offset, rebuild)
            if rebuild == "redis_outage":
                cut = time.monotonic()
                try:
                    closed = redis_gate.disconnect()
                    driver.wait_until(cut + args.redis_fault_seconds, rebuild)
                finally:
                    rejected = redis_gate.reconnect()
                driver.report["redis_outage"] = {"started_seconds": round(cut - started, 3), "elapsed_seconds": round(time.monotonic() - cut, 3),
                                                  "closed_connections": closed, "denied_dials": rejected}
                if closed == 0:
                    driver.fail(rebuild, "no_redis_connection")
                continue
            if not driver.phase(rebuild, lambda worker: rebuild in worker.phases, 35):
                raise ProfileStopped()
        driver.wait_until(started + args.seconds, "measurement")
    finally:
        stop_measurement(driver, origin, host, observer_token, database, samples, begin)


def run_profile(args, report):
    driver = LoadDriver(args, report)
    stage = "build"
    try:
        with temporary_workspace() as directory:
            exe = directory / "astra-profile.exe"
            sdk = directory / "client/Astra.Network.Tests.dll"
            subprocess.run(["go", "build", "-o", exe, "./cmd/astra"], cwd=SERVER, check=True, timeout=120, stdout=sys.stderr)
            subprocess.run(["dotnet", "build", SERVER.parent / "client/network/Astra.Network.Tests", "-c", "Release",
                            "--nologo", "-o", sdk.parent, f"-p:AstraNativeDll={args.native}"], check=True, timeout=120, stdout=sys.stderr)
            stage = "postgresql"
            with ExitStack() as infrastructure:
                docker = docker_command(args.wsl_distro)
                database = infrastructure.enter_context(temporary_postgresql(docker, args.image))
                redis = infrastructure.enter_context(temporary_redis(docker)) if args.redis_fault_seconds > 0 else None
                redis_gate = infrastructure.enter_context(tcp_gate(redis.port)) if redis is not None else None
                config = directory / "isolated.json"
                settings = {
                    "format_version": 1, "database": {"dsn": database.dsn},
                    "host": {"cluster_key": secrets.token_hex(32), "effect_journal_directory": str(directory / "effects")},
                    "guest_auth_enabled": True, "smtp": {"enabled": False}, "steam": {"enabled": False},
                    "gameplay": {"character_templates": [{"key": "vanguard", "name": "Load runner", "initial": {
                        "level": 1, "attributes": {"max_health": 8000, "move_units_per_tick": 80,
                                                  "attack_damage": 1, "attack_range": 1000}}}]},
                }
                if redis_gate is not None:
                    settings["redis"] = {"url": redis.url_for(redis_gate.server_address[1])}
                config.write_text(json.dumps(settings), encoding="utf-8")
                env = dict(os.environ)
                if args.cpus:
                    env["GOMAXPROCS"] = str(len(args.cpus))
                stage = "host"
                subprocess.run([exe, "migrate", "-config", config], cwd=directory, env=env, check=True, timeout=30, stdout=sys.stderr)
                username, password = "profile-rooms", secrets.token_hex(24)
                provision_admin(exe, directory, env, username, password, "Room Load Observer")
                with game_host(exe, args.native, directory, env, "profile-rooms", expose_process=True) as (origin, process), ExitStack() as stack:
                    host = psutil.Process(process.pid)
                    if args.cpus:
                        host.cpu_affinity(args.cpus)
                    stage = "launch_clients"
                    driver.open_workers(origin, sdk, env, stack)
                    stage = "register"
                    driver.warmup()
                    stage = "observer_login"
                    session = request(origin, "/v1/admin/sessions", {"identifier": username, "password": password})

                    def observer_token():
                        nonlocal session
                        if datetime.fromisoformat(session["access_expires"]) <= datetime.now(timezone.utc) + timedelta(seconds=15):
                            session = request(origin, "/v1/sessions/refresh", {"refresh_token": session["refresh_token"]})
                        return session["access_token"]

                    stage = "join"
                    driver.join()
                    stage = "measurement"
                    measure(driver, origin, host, observer_token, database, redis_gate)
    except ProfileStopped:
        pass
    except RUN_ERRORS as error:
        # The exception body may contain command arguments or temporary credentials.
        driver.fail(stage, type(error).__name__)
    finally:
        driver.sample = lambda: None
        driver.finish_report()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--scenario", choices=("expedition", "farm", "arena", "mixed"), required=True)
    parser.add_argument("--rooms", type=int, default=1)
    parser.add_argument("--seats", type=int, default=3, help="requested seats per room")
    parser.add_argument("--seconds", type=int, default=30)
    parser.add_argument("--arrival-ms", type=int, default=250, help="pause before each additional seat's first join, up to 60,000 ms")
    parser.add_argument("--fail-first", action="store_true", help="exercise one rejected first join and its retry per room")
    parser.add_argument("--rebuild", choices=("none", "resume", "fresh", "both"), default="none")
    parser.add_argument("--redis-fault-seconds", type=float, default=0, help="disconnect a disposable Redis during the measurement")
    parser.add_argument("--wsl-distro", help="run Docker from this WSL distribution")
    parser.add_argument("--native", type=Path, default=SERVER / "out/bridge/Release/astra_native.dll")
    parser.add_argument("--image", default="postgres:17-bookworm")
    parser.add_argument("--cpus", type=cpu_list, help="Windows logical CPUs for the game host")
    parser.add_argument("--client-cpus", type=cpu_list, help="separate Windows logical CPUs for the SDK processes")
    parser.add_argument("--output", type=Path, help="location for the v1 JSON report")
    args = parser.parse_args()
    if os.name != "nt":
        parser.error("the managed GNS load clients require Windows x64")
    if not (1 <= args.rooms <= 64 and 1 <= args.seats <= 64 and args.seconds > 0 and 0 <= args.arrival_ms <= 60_000):
        parser.error("use 1-64 rooms and seats, positive seconds, and an arrival delay of 0-60,000 milliseconds")
    if args.scenario == "mixed" and args.rooms < 3:
        parser.error("mixed load requires at least three rooms for arena, expedition and farm")
    if not 0 <= args.redis_fault_seconds <= args.seconds / 16:
        parser.error("Redis disruption must fit between workload phases")
    available = set(psutil.Process().cpu_affinity())
    host_cpus, client_cpus = set(args.cpus or []), set(args.client_cpus or [])
    if not (host_cpus | client_cpus) <= available or host_cpus & client_cpus:
        parser.error("host and SDK CPU lists must be available and disjoint")
    try:
        args.native = args.native.resolve(strict=True)
    except OSError:
        parser.error("an existing Windows astra_native.dll is required")
    if not args.native.is_file():
        parser.error("an existing Windows astra_native.dll is required")

    report = {
        "format_version": 1, "complete": False, "scenario": args.scenario,
        "requested": {"rooms": args.rooms, "seats_per_room": args.seats, "total_seats": args.rooms * args.seats,
                      "seconds": args.seconds, "arrival_ms": args.arrival_ms, "fail_first": args.fail_first, "rebuild": args.rebuild,
                      "redis_fault_seconds": args.redis_fault_seconds,
                      "client_logical_cpus": args.client_cpus, "recording": False},
        "measurement_scope": {
            "arrival": "join commands to ready barrier; excludes registration and login; attempt offsets use each worker's join command",
            "resources": "single host and disposable PostgreSQL; each counter uses its reported sample interval, with rooms retained at both boundaries",
            "sdk_traffic": "GNS-accepted sends and received complete Astra application messages, excluding HTTP, native headers and retransmissions",
            "sdk_duration": "per-room start to stop; resource sampling also includes time spent crossing those barriers",
            "confirmations": "up to 1,024 recent samples per seat; client queue to observed authority tick or action receipt",
            "postgresql_counters": "database activity plus instance WAL; container CPU and memory include background work and tmpfs",
        },
        "arrival": {"observed_seconds": None}, "resources": None, "failures": [],
    }
    try:
        run_profile(args, report)
    except KeyboardInterrupt:
        report["failures"].append({"stage": "run", "code": "interrupted"})
    report["complete"] = not report["failures"] and report["resources"] is not None and len(report["rooms"]) == args.rooms and all(
        room["left"] and room["exit_code"] == 0 for room in report["rooms"])
    text = json.dumps(report, indent=2, ensure_ascii=False, allow_nan=False) + "\n"
    print(text, end="", flush=True)
    if args.output:
        try:
            args.output.write_text(text, encoding="utf-8")
        except OSError as error:
            print(f"Could not write the requested report ({type(error).__name__})", file=sys.stderr)
            return 1
    return 0 if report["complete"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
