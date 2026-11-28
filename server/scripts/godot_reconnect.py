"""Exercise the Godot recovery panel with a real GNS connection and UDP blackout."""

import socket
import subprocess
import time

from postgres_fault_tests import await_value


def check_godot_reconnect(godot, native, directory, env, server):
    arena = directory / "reconnect-arena.exe"
    subprocess.run(["go", "build", "-o", arena, "./cmd/arena"], cwd=server, env=env, check=True, timeout=45)
    arena_log = directory / "reconnect-arena.log"
    with arena_log.open("wb") as output:
        host = subprocess.Popen([arena, "-port", "0", "-dll", native], env=env, stdout=output, stderr=output,
                                creationflags=subprocess.CREATE_NO_WINDOW)
        try:
            def host_address():
                if host.poll() is not None:
                    raise RuntimeError(arena_log.read_text(encoding="utf-8", errors="replace"))
                for line in arena_log.read_text(encoding="utf-8").splitlines():
                    if line.startswith("Listening on ") and line.endswith(" (room arena)"):
                        address, port = line.split()[2].rsplit(":", 1)
                        return address, int(port)
                return None

            target = await_value(host_address, 8, "Local arena did not advertise its UDP address.")
            relay_godot(godot, native, directory, env, server, target)
        finally:
            if host.poll() is None:
                host.terminate()
                host.wait(timeout=6)


def relay_godot(godot, native, directory, env, server, target):
    block = directory / "reconnect-udp-block"
    godot_log = directory / "reconnect-godot.log"
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as relay, godot_log.open("wb") as output:
        relay.bind(("127.0.0.1", 0))
        relay.settimeout(0.05)
        address, port = relay.getsockname()
        game = server.parent / "client/game"
        process = subprocess.Popen([
            godot, "--headless", "--path", game, "--script", server / "scripts/godot-reconnect-smoke.gd",
            "--", f"--address={address}:{port}", "--ticket=local-player", "--join",
        ], env=dict(env, ASTRA_NATIVE_DLL=str(native), ASTRA_SMOKE_UDP_BLOCK=str(block)),
            stdout=output, stderr=output, creationflags=subprocess.CREATE_NO_WINDOW)
        client = None
        blocked = forwarded = 0
        deadline = time.monotonic() + 42
        try:
            while process.poll() is None and time.monotonic() < deadline:
                try:
                    data, source = relay.recvfrom(65_536)
                except (TimeoutError, ConnectionResetError):
                    # A closed UDP peer can send an ICMP port-unreachable
                    # response that Windows reports on the next receive.
                    continue
                if block.exists():
                    blocked += 1
                    continue
                if source == target:
                    if client is not None:
                        relay.sendto(data, client)
                else:
                    client = source
                    relay.sendto(data, target)
                forwarded += 1
            lines = godot_log.read_text(encoding="utf-8", errors="replace")
            success = "Godot automatically resumed after UDP loss and cancelled recovery on request."
            if process.poll() != 0 or success not in lines or not blocked or not forwarded:
                raise RuntimeError(f"Godot UDP blackout failed.\n{lines}")
            print(success)
        finally:
            if process.poll() is None:
                process.terminate()
                process.wait(timeout=6)
