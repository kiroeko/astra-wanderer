"""Exercise independently exported PC packages and pinned deployments."""

from contextlib import ExitStack
from dataclasses import dataclass
from hashlib import file_digest
import json
from pathlib import Path
import secrets
import shutil
import subprocess
from urllib.error import HTTPError
from urllib.request import Request, urlopen
from zipfile import BadZipFile, ZipFile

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


def require_mismatch(run, code="client_release_mismatch"):
    try:
        run()
    except HTTPError as error:
        failure = json.load(error)
        if error.code == 409 and failure["code"] == code:
            return
        raise RuntimeError(f"Expected {code}, received {error.code} {failure['code']} from {error.url}.") from error
    raise RuntimeError(f"The incompatible request was accepted, expected {code}.")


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


@dataclass(frozen=True)
class WindowsRelease:
    package: Path
    server: Path
    native: Path
    release: str
    manifest_digest: str
    server_digest: str
    native_digest: str

    @classmethod
    def extract(cls, destination, artifacts):
        archive, server, native = (item.resolve(strict=True) for item in artifacts)
        try:
            with ZipFile(archive) as package:
                package.extractall(destination)
        except BadZipFile as error:
            raise RuntimeError(f"Expected a Windows client release ZIP: {archive}") from error
        manifests = list(destination.glob("*/astra-release.json"))
        if len(manifests) != 1:
            raise RuntimeError(f"Expected one client manifest in {archive}.")
        manifest = manifests[0]
        data = json.loads(manifest.read_bytes())
        native_digest = sha256(native)
        if data["format_version"] != 1 or data["protocol_version"] != 1 or data["files"].get("astra_native.dll") != native_digest:
            raise RuntimeError(f"The client archive and native DLL must belong to the same v1 Windows release: {archive}.")
        return cls(manifest.parent, server, native, data["release"], sha256(manifest), sha256(server), native_digest)

    def config(self, directory, name, dsn, cluster_key, *, native_path=None):
        path = directory / f"{name}.json"
        host = {"release": self.release, "cluster_key": cluster_key, "dll": str(native_path or self.native),
                "effect_journal_directory": str(directory / "release-effects"),
                "release_artifacts": {"server_sha256": self.server_digest, "native_sha256": self.native_digest,
                                      "client_manifests": [self.manifest_digest]}}
        path.write_text(json.dumps({"format_version": 1, "database": {"dsn": dsn}, "host": host}), encoding="utf-8")
        return path


def check_release_matrix(directory, env, database, pairs):
    releases = [WindowsRelease.extract(directory / f"package-{label}", paths) for label, paths in zip("ab", pairs, strict=True)]
    left, right = releases
    if left.manifest_digest == right.manifest_digest or left.server_digest == right.server_digest or left.native_digest == right.native_digest:
        raise RuntimeError("The release matrix needs two distinct client manifests, Go programs and native DLLs.")

    cluster_key = secrets.token_hex(32)
    configs = []
    flipped = list(zip("ab", releases, reversed(releases), strict=True))
    for label, current, alternate in flipped:
        matching = current.config(directory, f"release-{label}", database.dsn, cluster_key)
        configs.append(matching)
        wrong_native = current.config(directory, f"release-{label}-mixed-native", database.dsn, cluster_key, native_path=alternate.native)
        for binary, config, artifact in ((alternate.server, matching, "executable"),
                                         (current.server, wrong_native, "native library")):
            refusal = subprocess.run([binary, "serve", "-config", config], cwd=directory, env=env,
                                     capture_output=True, text=True, timeout=15)
            if refusal.returncode == 0 or f"verify server release {artifact}" not in refusal.stderr:
                raise RuntimeError(f"Release {label} did not reject the swapped {artifact}: {refusal.stderr}")

        mixed_package = directory / f"mixed-client-{label}"
        shutil.copytree(current.package, mixed_package)
        shutil.copyfile(alternate.native, mixed_package / "astra_native.dll")
        refusal = probe(mixed_package, env)
        if refusal.returncode == 0 or "Client release file does not match its manifest: astra_native.dll" not in refusal.stderr:
            raise RuntimeError(f"The exported client {label} did not reject the swapped DLL: {refusal.stdout}{refusal.stderr}")

    subprocess.run([left.server, "migrate", "-config", configs[0]], cwd=directory, env=env, check=True, timeout=30)
    with ExitStack() as hosts:
        authorities = []
        entries = []
        for label, release, config in zip("ab", releases, configs, strict=True):
            authority_id = f"release-{label}-authority"
            authorities.append((authority_id, hosts.enter_context(game_host(release.server, release.native, directory, env,
                                                                           authority_id, config=config))))
            entries.append(hosts.enter_context(game_host(release.server, release.native, directory, env,
                                                         f"release-{label}-entry", config=config)))

        for (label, current, alternate), (authority_id, authority), entry, other_entry in zip(
                flipped, authorities, entries, reversed(entries), strict=True):
            accepted = probe(current.package, env, entry)
            if accepted.returncode != 0 or f"Astra release SHA-256 {current.manifest_digest}" not in accepted.stdout:
                raise RuntimeError(f"The exported client {label} could not verify its release: {accepted.stdout}{accepted.stderr}")
            rejected = probe(alternate.package, env, entry)
            if rejected.returncode == 0 or "client_release_mismatch" not in rejected.stderr:
                raise RuntimeError(f"Release {label} accepted the other actual client: {rejected.stdout}{rejected.stderr}")

            login = {"email": f"release-matrix-{label}-{secrets.token_hex(4)}@example.test", "password": secrets.token_hex(20)}
            name = f"Release matrix {label}"
            call(entry, "/v1/accounts", {**login, "display_name": name}, current.manifest_digest)
            require_mismatch(lambda: call(entry, "/v1/sessions", login, alternate.manifest_digest))
            token = call(entry, "/v1/sessions", login, current.manifest_digest)["access_token"]
            template = call(entry, "/v1/templates", None, current.manifest_digest, token)[0]["key"]
            character = call(entry, "/v1/characters", {"name": name, "template": template}, current.manifest_digest, token)
            labels = {"purpose": f"release-matrix-{label}"}
            room = call(authority, "/v1/rooms", {"name": name, "mode": "arena", "labels": labels}, current.manifest_digest, token)
            endpoint = f"/v1/rooms/{room['id']}/reservations"
            payload = {"character_id": character["id"]}
            require_mismatch(lambda: call(entry, endpoint, payload, alternate.manifest_digest, token))
            require_mismatch(lambda: call(other_entry, endpoint, payload, alternate.manifest_digest, token))
            lookup = {**payload, "mode": "arena", "labels": labels}
            require_mismatch(lambda: call(other_entry, "/v1/rooms/join", lookup, alternate.manifest_digest, token), "room_locked")
            count = database.exec("--tuples-only", "--no-align", f"--set=room={room['id']}",
                                  input="SELECT count(*) FROM hosted_seats WHERE room_id = :'room';",
                                  capture_output=True, text=True).stdout.strip()
            if count != "0":
                raise RuntimeError(f"Release {label} left a database seat after rejecting a mixed reservation.")
            grant = call(entry, endpoint, payload, current.manifest_digest, token)
            if not grant.get("ticket") or grant["room"]["node"]["id"] != authority_id:
                raise RuntimeError(f"Release {label} failed to issue a matching cross-host ticket.")
            print(f"{current.release}: actual client, Go executable and DLL swaps rejected; matching remote ticket issued.")
            print(f"  client={current.manifest_digest} go={current.server_digest} native={current.native_digest}")
