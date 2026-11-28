"""Verify audited, node-scoped Go CPU profiles across actual host processes."""

from concurrent.futures import ThreadPoolExecutor
import json
import secrets
import subprocess
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


def check_host_cpu_profiles(entry, worker, admin, entry_pid, worker_pid, directory, postgres, *, request, expect_http,
                            entry_node="check-lobby", worker_node="check-arena"):
    local_path = f"/v1/admin/nodes/{entry_node}/cpu-profile"
    remote_path = f"/v1/admin/nodes/{worker_node}/cpu-profile"
    local = request(entry, local_path, token=admin)
    remote = request(entry, remote_path, token=admin)
    if (local != {"enabled": False, "node": entry_node, "pid": entry_pid} or
            remote != request(worker, remote_path, token=admin) or
            remote != {"enabled": True, "node": worker_node, "pid": worker_pid}):
        raise RuntimeError("CPU profiling status did not identify the correct processes")
    for origin, node, enabled in [(entry, entry_node, False), (worker, worker_node, True)]:
        settings = request(entry, f"/v1/admin/host/config?{urlencode({'node': node})}", token=admin)
        if settings["features"]["cpu_profiling"] is not enabled:
            raise RuntimeError(f"CPU profiling startup flag missing on {origin}")
    profile_request = {"duration_seconds": 8, "reason": "Verify local server diagnostics"}
    expect_http(404, lambda: request(worker, "/debug/pprof/", token=admin))
    expect_http(409, lambda: request(entry, local_path, profile_request, admin, request_key=secrets.token_hex(16)))
    expect_http(400, lambda: request(entry, remote_path, dict(profile_request, duration_seconds=16), admin,
                                     request_key=secrets.token_hex(16)))
    expect_http(400, lambda: request(entry, remote_path, profile_request, admin))
    postgres.exec("--quiet", text=True, input="""
        CREATE FUNCTION astra_test_refuse_profile_audit() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN
            IF NEW.action = 'start_host_cpu_profile' THEN
                RAISE EXCEPTION 'diagnostic fixture rejects the audit';
            END IF;
            RETURN NEW;
        END;
        $$;
        CREATE TRIGGER astra_test_refuse_profile_audit BEFORE INSERT ON audit_log
            FOR EACH ROW EXECUTE FUNCTION astra_test_refuse_profile_audit();
    """)
    try:
        expect_http(500, lambda: request(entry, remote_path, profile_request, admin, request_key=secrets.token_hex(16)))
        if request(entry, remote_path, token=admin) != remote:
            raise RuntimeError("a rejected audit started a CPU capture")
    finally:
        postgres.exec("--quiet", text=True, input="""
            DROP TRIGGER astra_test_refuse_profile_audit ON audit_log;
            DROP FUNCTION astra_test_refuse_profile_audit();
        """)

    username = "metrics-only-" + secrets.token_hex(5)
    password = secrets.token_hex(24)
    invitation = request(entry, "/v1/admin/staff/invitations",
                         {"username": username, "display_name": "Metrics reader", "role": "operator"}, admin)
    request(worker, "/v1/admin/staff/invitations/redeem", {"code": invitation["code"], "password": password})
    operator = request(worker, "/v1/admin/sessions", {"identifier": username, "password": password})["access_token"]
    request(entry, "/v1/admin/host/resources", token=operator)
    expect_http(403, lambda: request(entry, remote_path, token=operator))
    expect_http(403, lambda: request(entry, remote_path, profile_request, operator, request_key=secrets.token_hex(16)))

    def start(key):
        try:
            return key, request(entry, remote_path, profile_request, admin, request_key=key)
        except HTTPError as error:
            if error.code != 409 or json.load(error)["code"] != "cpu_profile_busy":
                raise
            return key, None

    keys = [secrets.token_hex(16), secrets.token_hex(16)]
    with ThreadPoolExecutor(max_workers=2) as pool:
        winners = [(key, result) for key, result in pool.map(start, keys) if result is not None]
    if len(winners) != 1:
        raise RuntimeError("CPU profiling did not enforce one active capture per process")
    start_key, started = winners[0]
    capture = started["capture"]["id"]
    if (started["node"] != worker_node or started["pid"] != worker_pid or
            started["capture"]["state"] != "starting" or
            request(worker, remote_path, profile_request, admin, request_key=start_key) != started):
        raise RuntimeError("CPU profile start was not bound to a process and stable receipt")
    expect_http(409, lambda: request(entry, remote_path, dict(profile_request, duration_seconds=5), admin,
                                     request_key=start_key))
    download = f"{remote_path}/{capture}/download"
    stop_path = f"{remote_path}/{capture}/stop"
    expect_http(409, lambda: request(entry, download, token=admin))
    expect_http(403, lambda: request(entry, download, token=operator))
    stop = {"reason": "Enough diagnostic samples"}
    missing = "Z" * 26
    expect_http(404, lambda: request(entry, f"{remote_path}/{missing}/stop", stop, admin,
                                     request_key=secrets.token_hex(16)))

    # Let the actual host handle several ordinary requests under sampling.
    sample_until = time.monotonic() + 0.75
    while time.monotonic() < sample_until:
        request(worker, "/v1/admin/host/resources", token=admin)
        time.sleep(0.03)
    stop_key = secrets.token_hex(16)
    stopped = request(entry, stop_path, stop, admin, request_key=stop_key)
    if stopped["capture"]["state"] != "stopping" or request(worker, stop_path, stop, admin, request_key=stop_key) != stopped:
        raise RuntimeError("CPU profile stop was not idempotent")
    for _ in range(40):
        ready = request(entry, remote_path, token=admin)
        status = ready.get("capture") or {}
        if status.get("state") == "ready":
            break
        if status.get("state") == "failed":
            raise RuntimeError(f"native CPU capture failed: {status.get('error')}")
        time.sleep(0.1)
    else:
        raise RuntimeError("CPU capture did not finish after stopping")
    if (status["id"] != capture or not status.get("expires_at") or not ready.get("next_start_at") or
            not (0 < status["size_bytes"] <= 4 * 1024 * 1024)):
        raise RuntimeError("CPU capture retention or size is outside the advertised bounds")
    try:
        request(entry, remote_path, profile_request, admin, request_key=secrets.token_hex(16))
    except HTTPError as error:
        if (error.code != 429 or json.load(error)["code"] != "cpu_profile_cooldown" or
                int(error.headers["Retry-After"]) < 1):
            raise
    else:
        raise RuntimeError("the node accepted a second CPU capture during cooldown")
    expect_http(404, lambda: request(worker, f"{remote_path}/{missing}/download", token=admin))

    headers = {"Authorization": "Bearer " + admin}
    with urlopen(Request(entry + download, headers=headers), timeout=6) as response:
        binary = response.read(4 * 1024 * 1024 + 1)
        if (response.headers.get_content_type() != "application/octet-stream" or
                response.headers.get("Cache-Control") != "no-store" or
                f"{worker_node}-{worker_pid}-{capture}.pprof" not in response.headers.get("Content-Disposition", "")):
            raise RuntimeError("the forwarded CPU profile lost its node identity or download policy")
    if len(binary) != status["size_bytes"] or binary[:2] != b"\x1f\x8b":
        raise RuntimeError("the forwarded CPU profile was truncated or was not a Go profile")
    profile = directory / "diagnostic-check.pprof"
    profile.write_bytes(binary)
    parsed = subprocess.run(["go", "tool", "pprof", "-top", profile], check=True, capture_output=True,
                            timeout=20, text=True)
    if "Type: cpu" not in parsed.stdout:
        raise RuntimeError("go tool pprof did not recognize the downloaded report")
    for action in ("start_host_cpu_profile", "stop_host_cpu_profile", "download_host_cpu_profile"):
        query = urlencode({"target": worker_node, "action": action})
        events = request(entry, f"/v1/admin/audit?{query}", token=admin)
        if len(events) != 1 or events[0]["outcome"] != "success":
            raise RuntimeError(f"missing or duplicated audit for {action}")
        details = events[0]["details"].get("change", events[0]["details"])
        if details["pid"] != worker_pid or details["capture_id"] != capture or "profile" in details:
            raise RuntimeError("CPU profiling audit lost node identity or included report bytes")
    print("Host CPU profile: real cross-process forwarding, one active capture, stop, permission and pprof download verified.")
