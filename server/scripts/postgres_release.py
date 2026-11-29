"""Exercise the independently exported PC package and pinned deployment."""

from hashlib import file_digest
import json
import secrets
import shutil
import subprocess
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from postgres_scenarios import SERVER, game_host, provision_admin, request


def sha256(path):
    with path.open("rb") as file:
        return file_digest(file, "sha256").hexdigest()


def call(origin, path, payload, digest, token=None):
    headers = {"Content-Type": "application/json"}
    if digest is not None:
        headers["Astra-Client-Release"] = digest
    if token is not None:
        headers["Authorization"] = "Bearer " + token
    data = None if payload is None else json.dumps(payload).encode()
    with urlopen(Request(origin + path, data, headers), timeout=6) as response:
        return json.load(response) if response.status != 204 else None


def require_mismatch(run):
    try:
        run()
    except HTTPError as error:
        if error.code == 409 and json.load(error)["code"] == "client_release_mismatch":
            return
        raise
    raise RuntimeError("The incompatible client was accepted.")


def probe(package, env, origin=None):
    command = [package / "AstraWanderer.console.exe", "--headless", "--", "--verify-release"]
    if origin is not None:
        command.append("--backend=" + origin)
    return subprocess.run(command, cwd=package, env=env, creationflags=subprocess.CREATE_NO_WINDOW,
                          capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=25)


def check_release(directory, native, env, database, package):
    if not (native.is_file() and (package / "astra-release.json").is_file()):
        raise RuntimeError("Use the independently exported Windows client directory and a built native library.")
    manifest = package / "astra-release.json"
    release = json.loads(manifest.read_bytes())["release"]
    digest = sha256(manifest)
    wrong = "0" * 64
    server = directory / "astra-release.exe"
    subprocess.run(["go", "build", "-o", server, "./cmd/astra"], cwd=SERVER, env=env, check=True, timeout=120)

    def config(name, clients, native_digest):
        path = directory / (name + ".json")
        host = {"release": release, "cluster_key": cluster_key, "dll": str(native), "effect_journal_directory": str(directory / "effects"),
                "release_artifacts": {"server_sha256": sha256(server), "native_sha256": native_digest, "client_manifests": clients}}
        path.write_text(json.dumps({"format_version": 1, "database": {"dsn": database.dsn}, "host": host}), encoding="utf-8")
        return path

    cluster_key = secrets.token_hex(32)
    native_digest = sha256(native)
    good = config("release-correct", [digest], native_digest)
    wrong_dll = config("release-wrong-native", [digest], wrong)
    mismatched_clients = config("release-other-clients", [wrong], native_digest)
    refusal = subprocess.run([server, "serve", "-config", wrong_dll], cwd=SERVER, capture_output=True, text=True, timeout=15)
    if refusal.returncode == 0 or "verify server release native library" not in refusal.stderr:
        raise RuntimeError("The server did not refuse the pinned native artifact mismatch.")

    subprocess.run([server, "migrate", "-config", good], cwd=SERVER, env=env, check=True, timeout=30)
    operator, operator_password = "release-observer", secrets.token_hex(20)
    provision_admin(server, directory, env, operator, operator_password, "Release observer")
    with game_host(server, native, directory, env, "release-authority", config=good) as authority:
        with game_host(server, native, directory, env, "release-entry", config=good) as entry:
            accepted = probe(package, env, entry)
            if accepted.returncode != 0 or f"Astra release SHA-256 {digest}" not in accepted.stdout:
                raise RuntimeError("The exported client could not verify itself and query its server: " + accepted.stdout + accepted.stderr)
            audit_token = request(entry, "/v1/admin/sessions", {"identifier": operator, "password": operator_password})["access_token"]
            report = request(entry, "/v1/admin/host/config?node=release-authority", token=audit_token)["release"]
            if (report["server_sha256"], report["native_sha256"], report["client_manifests"], report["release"]) != (
                    sha256(server), native_digest, [digest], release) or not report["mode_fingerprints"]:
                raise RuntimeError("Cross-host operator read lost the verified release inventory.")
            email, password = "release-fixture@example.test", secrets.token_hex(20)
            login = {"email": email, "password": password}
            call(entry, "/v1/accounts", {**login, "display_name": "Release tester"}, digest)
            require_mismatch(lambda: call(entry, "/v1/sessions", login, None))
            token = call(entry, "/v1/sessions", login, digest)["access_token"]
            template = call(entry, "/v1/templates", None, digest, token)[0]["key"]
            character = call(entry, "/v1/characters", {"name": "Release tester", "template": template}, digest, token)
            room = call(authority, "/v1/rooms", {"name": "Pinned release", "mode": "arena"}, digest, token)
            endpoint = f"/v1/rooms/{room['id']}/reservations"
            require_mismatch(lambda: call(entry, endpoint, {"character_id": character["id"]}, wrong, token))
            grant = call(entry, endpoint, {"character_id": character["id"]}, digest, token)
            if not grant.get("ticket") or grant["room"]["node"]["id"] != "release-authority":
                raise RuntimeError("An accepted release did not receive the remote authority's reservation.")

    with game_host(server, native, directory, env, "release-other", config=mismatched_clients) as other:
        mismatch = probe(package, env, other)
        if mismatch.returncode == 0 or "client_release_mismatch" not in mismatch.stderr:
            raise RuntimeError("The actual exported client accepted an incompatible deployment: " + mismatch.stdout + mismatch.stderr)

    changed = directory / "modified-client"
    shutil.copytree(package, changed)
    with (changed / "astra_native.dll").open("ab") as artifact:
        artifact.write(b"different binary")
    invalid = probe(changed, env)
    if invalid.returncode == 0 or "Client release file does not match its manifest: astra_native.dll" not in invalid.stderr:
        raise RuntimeError("The exported client accepted a mixed native binary: " + invalid.stdout + invalid.stderr)
    print("Independent Godot export, pinned native startup, client/server mismatch, and pre-ticket cross-host release verification passed.")
