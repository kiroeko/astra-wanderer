"""Measure one real Godot attack end to end over a controlled local UDP path."""

import argparse
from contextlib import ExitStack, contextmanager
from dataclasses import dataclass, field
import heapq
import itertools
import json
import math
import os
from pathlib import Path
import random
import secrets
import selectors
import socket
import statistics
import subprocess
import sys
import threading
import time

from postgres_scenarios import game_host, host_config, request
from test_postgresql import SERVER, docker_command, temporary_postgresql, temporary_workspace


LOOPBACK = "127.0.0.1"
MAX_SCHEDULED = 8_192
NS_PER_MS = 1_000_000
SEATS = ("observer", "attacker")
RESULT_APPLIED = 1  # network/astra/v1/network.proto


@dataclass(frozen=True)
class PathProfile:
    one_way_ms: int = 0
    jitter_ms: int = 0
    loss: float = 0


HEALTHY = PathProfile()
PROFILES = {
    "baseline": HEALTHY,
    "stable-120ms": PathProfile(one_way_ms=60),
    "jitter-loss": PathProfile(one_way_ms=60, jitter_ms=20, loss=0.03),
}


def measure(values):
    values = sorted(values)
    if not values:
        raise RuntimeError("No observations for a required timing interval.")
    return {
        "count": len(values),
        "min": round(values[0], 3),
        "median": round(statistics.median(values), 3),
        "p95": round(values[math.ceil(0.95 * len(values)) - 1], 3),
        "max": round(values[-1], 3),
    }


@dataclass
class Flow:
    received: int = 0
    dropped: int = 0
    forced_combat_drops: int = 0
    sent_bytes: int = 0
    delays_ms: list[float] = field(default_factory=list)

    def summary(self):
        return {
            "received": self.received, "dropped": self.dropped, "forced_combat_drops": self.forced_combat_drops, "sent": len(self.delays_ms),
            "pending_at_end": self.received - self.dropped - len(self.delays_ms),
            "sent_bytes": self.sent_bytes, "relay_delay_ms": measure(self.delays_ms),
        }


class LabUDPRelay:
    """One advertised loopback socket, one fixed upstream socket per client."""

    def __init__(self, stack, upstream, attacker, seed):
        if upstream[0] != LOOPBACK:
            raise ValueError("The measurement relay may target only the local test host.")
        self.stack = stack
        self.upstream = upstream
        self.attacker = attacker
        self.rng = random.Random(seed)
        self.selector = stack.enter_context(selectors.DefaultSelector())
        self.front = self.socket()
        self.selector.register(self.front, selectors.EVENT_READ)
        self.clients = {}
        self.flows = {(seat, direction): Flow() for seat in SEATS for direction in ("uplink", "downlink")}
        self.scheduled = []
        self.order = itertools.count()
        self.stop = threading.Event()
        self.combat_started = threading.Event()
        self.failure = None

    @property
    def address(self):
        return udp_string(self.front.getsockname())

    def socket(self):
        sock = self.stack.enter_context(socket.socket(socket.AF_INET, socket.SOCK_DGRAM))
        sock.bind((LOOPBACK, 0))
        sock.setblocking(False)
        return sock

    @contextmanager
    def running(self):
        thread = threading.Thread(target=self.run, name="astra-local-udp-fixture")
        thread.start()
        try:
            yield
        finally:
            self.stop.set()
            thread.join(timeout=1)
            if thread.is_alive():
                raise RuntimeError("The UDP measurement thread did not stop.")
            self.check()

    def check(self):
        if self.failure is not None:
            raise RuntimeError("The local UDP measurement relay failed.") from self.failure

    def run(self):
        try:
            while not self.stop.is_set():
                self.send_due()
                wait = 0.025
                if self.scheduled:
                    wait = max(0.0, min(wait, (self.scheduled[0][0] - time.monotonic_ns()) / 1_000_000_000))
                for key, _ in self.selector.select(wait):
                    self.receive(key.fileobj, key.data)
        except (OSError, RuntimeError) as exc:
            self.failure = exc

    def receive(self, sock, client):
        try:
            data, source = sock.recvfrom(65_535)
        except (BlockingIOError, ConnectionResetError):
            # Windows can surface a peer's ICMP port-unreachable on receive
            # while the test is shutting down.
            return
        received = time.monotonic_ns()
        if client is None:
            if source not in self.clients:
                if len(self.clients) == len(SEATS):
                    raise RuntimeError("Unexpected third client on a private two-seat relay.")
                seat = SEATS[len(self.clients)]
                upstream = self.socket()
                upstream.connect(self.upstream)
                self.clients[source] = (seat, upstream)
                self.selector.register(upstream, selectors.EVENT_READ, data=source)
            seat, dest = self.clients[source]
            direction, target = "uplink", None
        else:
            seat, _ = self.clients[client]
            direction, dest, target = "downlink", self.front, client

        profile = self.attacker if seat == "attacker" else HEALTHY
        flow = self.flows[seat, direction]
        flow.received += 1
        # Even a single short trial exercises a loss after both seats are ready.
        if profile.loss and direction == "downlink" and self.combat_started.is_set() and flow.forced_combat_drops == 0:
            flow.forced_combat_drops = 1
            flow.dropped += 1
            return
        if profile.loss and self.rng.random() < profile.loss:
            flow.dropped += 1
            return
        delay_ms = profile.one_way_ms
        if profile.jitter_ms:
            delay_ms += self.rng.uniform(-profile.jitter_ms, profile.jitter_ms)
        if len(self.scheduled) == MAX_SCHEDULED:
            raise RuntimeError("The local UDP fixture exceeded its queue limit.")
        deadline = received + int(delay_ms * NS_PER_MS)
        heapq.heappush(self.scheduled, (deadline, next(self.order), received, dest, target, data, flow))

    def send_due(self):
        while self.scheduled and self.scheduled[0][0] <= time.monotonic_ns():
            _, _, received, dest, target, data, flow = heapq.heappop(self.scheduled)
            try:
                flow.sent_bytes += dest.send(data) if target is None else dest.sendto(data, target)
            except BlockingIOError as error:
                raise RuntimeError("The local UDP fixture could not submit a due datagram.") from error
            flow.delays_ms.append((time.monotonic_ns() - received) / NS_PER_MS)

    def summary(self):
        return {seat: {direction: self.flows[seat, direction].summary()
                       for direction in ("uplink", "downlink")} for seat in SEATS}


def udp_string(address):
    return f"{address[0]}:{address[1]}"


def create_trace_seat(origin, seat):
    username = f"trace-{seat}-{secrets.token_hex(5)}"
    password = secrets.token_hex(24)
    login = {"username": username, "password": password}
    request(origin, "/v1/accounts", {**login, "display_name": f"Trace {seat}"})
    session = request(origin, "/v1/sessions", login)["access_token"]
    request(origin, "/v1/characters", {"name": f"Trace {seat}", "template": "vanguard"}, session)
    return (username, password), session


@contextmanager
def trace_client(godot, seat, trial, origin, room, credentials, env):
    game = SERVER.parent / "client/game"
    trace = trial / f"{seat}.jsonl"
    log = trial / f"{seat}.log"
    ready = trial / f"{seat}.ready"
    username, password = credentials
    config = dict(env, ASTRA_SMOKE_ORIGIN=origin, ASTRA_SMOKE_USERNAME=username, ASTRA_SMOKE_PASSWORD=password,
                  ASTRA_TRACE_SEAT=seat, ASTRA_TRACE_ROOM=room, ASTRA_TRACE_READY_FILE=str(ready),
                  ASTRA_TRACE_START_FILE=str(trial / "start"))
    with log.open("wb") as stream:
        process = subprocess.Popen([
            godot, "--headless", "--max-fps", "60", "--path", game,
            "--script", SERVER / "scripts/godot-attack-trace.gd",
            "--", f"--combat-trace={trace}",
        ], env=config, stdout=stream, stderr=stream, creationflags=subprocess.CREATE_NO_WINDOW)
        try:
            yield process, ready, trace, log
        finally:
            if process.poll() is None:
                process.terminate()
                process.wait(timeout=8)


def await_clients(relay, clients, predicate, timeout, message):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        relay.check()
        for process, ready, _, log in clients:
            if process.poll() not in (None, 0):
                raise RuntimeError(f"Godot {ready.stem} exited before completing the measured session:\n{read_log(log)}")
        if predicate():
            return
        time.sleep(0.015)
    logs = "\n".join(read_log(item[3]) for item in clients)
    raise RuntimeError(f"{message}\n{logs}")


def read_log(path):
    return path.read_text(encoding="utf-8", errors="replace")[-12_000:]


def read_trace(path):
    if not path.is_file():
        raise RuntimeError(f"Missing trace {path.name}.")
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]


def trace_key(event):
    return event["room"], event["epoch"], event["actor"], event["sequence"]


def events_for(rows, key, side):
    stages = {}
    for row in rows:
        if row.get("side") == side and row.get("room") == key[0] and trace_key(row) == key:
            stage = row["stage"]
            previous = stages.get(stage)
            if previous is None or int(row["time_ns"]) < int(previous["time_ns"]):
                stages[stage] = row
    return stages


def duration(events, begin, end):
    missing = [stage for stage in (begin, end) if stage not in events]
    if missing:
        raise RuntimeError("Missing trace stages: " + ", ".join(missing))
    value = (int(events[end]["time_ns"]) - int(events[begin]["time_ns"])) / NS_PER_MS
    if value < 0:
        raise RuntimeError(f"Trace stages {begin} and {end} are reversed in one process.")
    return value


def correlate(room, server_rows, attacker_rows, observer_rows):
    attacks = [row for row in attacker_rows if row.get("room") == room and row.get("stage") == "input"]
    if len(attacks) != 1:
        raise RuntimeError(f"Expected exactly one local attack, observed {len(attacks)}.")
    key = trace_key(attacks[0])
    actor = events_for(attacker_rows, key, "client")
    observer = events_for(observer_rows, key, "client")
    authority = events_for(server_rows, key, "server")
    if actor["input"].get("input_source") != "keyboard" or any(stage in observer for stage in ("input", "queued", "receipt")):
        raise RuntimeError("The matching action was not a keyboard input exclusive to the attacker.")
    if sum(row.get("stage") == "strike_presented" and trace_key(row) == key for row in attacker_rows) != 1:
        raise RuntimeError("Expected exactly one presented swing for the local action.")
    # The Godot script also requires damage to reach both seats before exit.
    for source in (actor, authority):
        if source.get("receipt", source.get("ruled", {})).get("code") != RESULT_APPLIED:
            raise RuntimeError("Expected the same accepted melee action on the authority and attacker.")
    durations = {
        "input_to_local_windup_requested_ms": duration(actor, "input", "windup_requested"),
        "local_windup_request_to_drawn_ms": duration(actor, "windup_requested", "windup_drawn"),
        "input_to_action_queued_ms": duration(actor, "input", "queued"),
        "action_queued_to_client_gns_ms": duration(actor, "queued", "transport_accepted"),
        "input_to_local_windup_drawn_ms": duration(actor, "input", "windup_drawn"),
        "input_to_strike_presented_ms": duration(actor, "input", "strike_presented"),
        "input_to_impact_authority_ms": duration(actor, "input", "impact_authority_received"),
        "input_to_client_gns_ms": duration(actor, "input", "transport_accepted"),
        "client_gns_to_receipt_ms": duration(actor, "transport_accepted", "receipt"),
        "input_to_receipt_ms": duration(actor, "input", "receipt"),
        "input_to_authority_cue_at_attacker_ms": duration(actor, "input", "windup_authority_received"),
        "server_receive_to_dequeue_ms": duration(authority, "received", "room_dequeued"),
        "server_dequeue_to_simulation_ms": duration(authority, "room_dequeued", "simulation_started"),
        "server_simulation_ms": duration(authority, "simulation_started", "simulation_finished"),
        "server_simulation_to_rule_ms": duration(authority, "simulation_finished", "ruled"),
        "server_rule_to_receipt_queue_ms": duration(authority, "ruled", "receipt_queued"),
        "server_queue_to_gns_ms": duration(authority, "receipt_queued", "receipt_transport_accepted"),
        "server_receive_to_gns_ms": duration(authority, "received", "receipt_transport_accepted"),
        "observer_cue_to_drawn_ms": duration(observer, "windup_authority_received", "windup_drawn"),
    }
    durations["unpartitioned_transport_ms"] = durations["client_gns_to_receipt_ms"] - durations["server_receive_to_gns_ms"]
    return {
        "key": dict(zip(("room", "epoch", "actor", "sequence"), key, strict=True)), "durations": durations,
        "attacker_smoothed_heartbeat_rtt_ms": actor["receipt"].get("round_trip_ms"),
        "windup_drawn_in_input_frame": actor["input"]["frame"] == actor["windup_drawn"]["frame"],
        "windup_drawn_before_gns": int(actor["windup_drawn"]["time_ns"]) < int(actor["transport_accepted"]["time_ns"]),
        "strike_predicted_before_impact": actor["strike_presented"].get("input_source") == "prediction" and
            int(actor["strike_presented"]["time_ns"]) < int(actor["impact_authority_received"]["time_ns"]),
        "events": {"attacker": actor, "observer": observer, "authority": authority},
    }


def check_trial(args, profile, seed, binary, work, env, label, index):
    trial = work / f"{label}-{index}"
    trial.mkdir()
    authority_trace = trial / "authority.jsonl"
    with ExitStack() as sockets:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as reservation:
            reservation.bind((LOOPBACK, 0))
            upstream = reservation.getsockname()
            relay = LabUDPRelay(sockets, upstream, profile, seed)
            cfg = host_config(work, f"{trial.name}.json", host={
                "public_udp": relay.address, "combat_trace_file": str(authority_trace),
                "effect_journal_directory": str(trial / "effects"), "record_directory": str(trial / "rooms"),
            })
        with game_host(binary, args.native, work, env, trial.name, config=cfg, udp_bind=udp_string(upstream)) as origin:
            observer, _ = create_trace_seat(origin, "observer")
            attacker, session = create_trace_seat(origin, "attacker")
            room = request(origin, "/v1/rooms", {"name": "Trace combat", "mode": "arena"}, session)
            with relay.running(), ExitStack() as clients:
                seen = []
                for seat, credentials in zip(SEATS, (observer, attacker), strict=True):
                    client = clients.enter_context(trace_client(args.godot, seat, trial, origin, room["id"], credentials, env))
                    seen.append(client)
                    await_clients(relay, seen, client[1].exists, 20, f"Godot {seat} did not become ready.")
                relay.combat_started.set()
                (trial / "start").touch()
                await_clients(relay, seen, lambda: all(item[0].poll() == 0 for item in seen), 35,
                              "The Godot seats did not both finish the authoritative attack.")
                sample = correlate(room["id"], read_trace(authority_trace), read_trace(seen[1][2]), read_trace(seen[0][2]))
        sample["path"] = relay.summary()
        if profile.one_way_ms and not sample["strike_predicted_before_impact"]:
            raise RuntimeError("The visible strike waited for authority on the delayed link.")
        if profile.loss and sample["path"]["attacker"]["downlink"]["forced_combat_drops"] != 1:
            raise RuntimeError("The jitter/loss trial did not exercise its scheduled loss during combat.")
        sample["seed"] = seed
        return sample


def run(args, report):
    with temporary_workspace() as work, temporary_postgresql(docker_command(args.wsl_distro), args.image) as database:
        env = dict(os.environ, ASTRA_NATIVE_DLL=str(args.native))
        binary = work / "astra.exe"
        subprocess.run(["go", "build", "-o", binary, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=120,
                       creationflags=subprocess.CREATE_NO_WINDOW)
        cfg = work / "isolated.json"
        cfg.write_text(json.dumps({"format_version": 1, "database": {"dsn": database.dsn},
                                   "host": {"cluster_key": secrets.token_hex(32)}}), encoding="utf-8")
        subprocess.run([binary, "migrate", "-config", cfg], cwd=SERVER, env=env, check=True, timeout=30,
                       creationflags=subprocess.CREATE_NO_WINDOW)
        game = SERVER.parent / "client/game"
        subprocess.run(["dotnet", "build", game / "Astra.Game.csproj", "--nologo"], env=env, check=True, timeout=90)
        imported = subprocess.run([args.godot, "--headless", "--path", game, "--editor", "--import"], env=env,
                                  timeout=60, capture_output=True, encoding="utf-8", errors="replace")
        if imported.returncode:
            raise RuntimeError("Godot import failed:\n" + imported.stdout + imported.stderr)
        for label in dict.fromkeys(args.case or PROFILES):
            profile = PROFILES[label]
            group = {
                "attacker": {"one_way_ms": profile.one_way_ms, "jitter_ms": profile.jitter_ms, "loss": profile.loss},
                "samples": [],
            }
            report["profiles"][label] = group
            for index in range(args.samples):
                sample = check_trial(args, profile, args.seed + index, binary, work, env, label, index)
                group["samples"].append(sample)
                delay = sample["durations"]["client_gns_to_receipt_ms"]
                print(f"{label} {index + 1}/{args.samples}: client GNS to receipt {delay:.1f} ms", flush=True)
            group["durations"] = {name: measure(sample["durations"][name] for sample in group["samples"])
                                  for name in group["samples"][0]["durations"]}
            group["windup_drawn_in_input_frame"] = sum(sample["windup_drawn_in_input_frame"] for sample in group["samples"])
            group["windup_drawn_before_gns"] = sum(sample["windup_drawn_before_gns"] for sample in group["samples"])
            attacker_flows = [sample["path"]["attacker"] for sample in group["samples"]]
            group["attacker_udp"] = {
                direction: {field: sum(flow[direction][field] for flow in attacker_flows)
                            for field in ("received", "dropped", "forced_combat_drops", "sent")}
                for direction in ("uplink", "downlink")
            }
            group["attacker_udp"]["sum_of_trial_median_one_way_delays_ms"] = measure(
                sum(flow[direction]["relay_delay_ms"]["median"] for direction in ("uplink", "downlink"))
                for flow in attacker_flows
            )
            heartbeat = [sample["attacker_smoothed_heartbeat_rtt_ms"] for sample in group["samples"]
                         if sample["attacker_smoothed_heartbeat_rtt_ms"]]
            if heartbeat:
                group["attacker_smoothed_heartbeat_rtt_ms"] = measure(heartbeat)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--godot", type=Path, required=True, help="Godot 4.7 .NET console executable")
    parser.add_argument("--native", type=Path, default=SERVER / "out/bridge/Release/astra_native.dll")
    parser.add_argument("--wsl-distro", help="run Docker in this WSL distribution")
    parser.add_argument("--image", default="postgres:17-bookworm")
    parser.add_argument("--output", type=Path, required=True, help="path to the JSON measurement report")
    parser.add_argument("--case", choices=PROFILES, action="append", help="repeatable profile selector; defaults to all")
    parser.add_argument("--samples", type=int, default=5, help="independent two-seat rooms per selected profile")
    parser.add_argument("--seed", type=int, default=1507, help="start value for repeatable loss/jitter decisions")
    args = parser.parse_args()
    if os.name != "nt" or args.samples < 1 or not args.godot.is_file() or not args.native.is_file():
        parser.error("Use Windows, a Godot .NET console executable, a built native library, and a positive sample count.")
    args.godot, args.native = args.godot.resolve(), args.native.resolve()
    report = {
        "complete": False,
        "headless_client_fps_limit": 60,
        "profiles": {},
        "method": "One attack per trial, matched on room, epoch, actor and sequence; no cross-process clock subtraction.",
        "transport_residual": "Client GNS-to-receipt minus server receive-to-GNS; includes both legs and GNS/OS polling.",
    }
    try:
        run(args, report)
        report["complete"] = True
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as error:
        report["failure"] = str(error)
        print(str(error), file=sys.stderr)
    args.output.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return 0 if report["complete"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
