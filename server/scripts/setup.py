"""Prepare and build the Windows x64 server dependencies."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


SERVER = Path(__file__).resolve().parents[1]
DEPENDENCIES = SERVER / "deps"
BRIDGE_BUILD = SERVER / "out" / "bridge"
GENERATOR = "Visual Studio 18 2026"
TRIPLET = "x64-windows-static-md"
GNS_REVISION = "fb56c96a24aaf389cd712fbdcae6a3b7e5279987"
VCPKG_REVISION = "d87340acc46bdeda386037b38aca30136e667e47"


def run(*command: str | Path, cwd: Path = SERVER, env: dict[str, str] | None = None) -> None:
    arguments = [str(argument) for argument in command]
    print(f"\n> {subprocess.list2cmdline(arguments)}", flush=True)
    subprocess.run(arguments, cwd=cwd, env=env, check=True)


def prepare_checkout(directory: Path, repository: str, revision: str) -> bool:
    if not (directory / ".git").exists():
        if directory.exists() and any(directory.iterdir()):
            raise RuntimeError(f"Expected a Git checkout at {directory}. Use an explicit source path to reuse it.")
        run("git", "init", "--quiet", directory)

    head = subprocess.run(
        ["git", "rev-parse", "--verify", "HEAD"],
        cwd=directory,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        text=True,
    )
    if head.returncode == 0 and head.stdout.strip() == revision:
        print(f"Using {directory} at {revision}", flush=True)
        return False

    run("git", "fetch", "--no-tags", "--depth", "1", repository, revision, cwd=directory)
    run("git", "checkout", "--detach", revision, cwd=directory)
    return True


def setup(gns_source: Path | None, vcpkg_root: Path | None) -> None:
    if gns_source is None:
        gns_source = DEPENDENCIES / "GameNetworkingSockets"
        prepare_checkout(gns_source, "https://github.com/ValveSoftware/GameNetworkingSockets.git", GNS_REVISION)
    if not (gns_source / "src" / "CMakeLists.txt").is_file():
        raise RuntimeError(f"Expected GameNetworkingSockets source at {gns_source}.")

    vcpkg_changed = False
    if vcpkg_root is None:
        vcpkg_root = DEPENDENCIES / "vcpkg"
        vcpkg_changed = prepare_checkout(vcpkg_root, "https://github.com/microsoft/vcpkg.git", VCPKG_REVISION)
    toolchain = vcpkg_root / "scripts" / "buildsystems" / "vcpkg.cmake"
    if not toolchain.is_file():
        raise RuntimeError(f"Expected a vcpkg checkout at {vcpkg_root}.")

    vcpkg = vcpkg_root / "vcpkg.exe"
    environment = dict(os.environ, VCPKG_ROOT=str(vcpkg_root))
    if vcpkg_changed or not vcpkg.is_file():
        run("cmd.exe", "/d", "/c", r".\bootstrap-vcpkg.bat", cwd=vcpkg_root, env=environment)
    # Editors can open projects from vcpkg's extracted sources and lock them during the build.
    build_key = hashlib.sha256(os.fsencode(vcpkg_root)).hexdigest()[:12]
    buildtrees = Path(tempfile.gettempdir()) / f"astra-vcpkg-{build_key}"
    run(
        vcpkg, "install", f"protobuf:{TRIPLET}", "--classic", f"--host-triplet={TRIPLET}",
        f"--x-buildtrees-root={buildtrees}", "--clean-buildtrees-after-build",
        cwd=vcpkg_root, env=environment,
    )
    run("go", "mod", "download")

    # CMake keeps the toolchain and generator in its build cache.
    bridge_source = SERVER / "bridge"
    cache = BRIDGE_BUILD / "CMakeCache.txt"
    expected = {
        f"CMAKE_HOME_DIRECTORY:INTERNAL={bridge_source.as_posix()}",
        f"CMAKE_TOOLCHAIN_FILE:FILEPATH={toolchain.as_posix()}",
        f"CMAKE_GENERATOR:INTERNAL={GENERATOR}",
        "CMAKE_GENERATOR_PLATFORM:INTERNAL=x64",
    }
    refresh = cache.is_file() and not expected.issubset(cache.read_text(encoding="utf-8").splitlines())
    run(
        "cmake", *(("--fresh",) if refresh else ()),
        "-S", bridge_source, "-B", BRIDGE_BUILD, "-G", GENERATOR, "-A", "x64",
        f"-DASTRA_GNS_SOURCE={gns_source.as_posix()}",
        f"-DASTRA_DEP_SOURCE_CACHE={(DEPENDENCIES / 'sources').as_posix()}",
        f"-DCMAKE_TOOLCHAIN_FILE={toolchain.as_posix()}",
        f"-DVCPKG_TARGET_TRIPLET={TRIPLET}",
        f"-DVCPKG_HOST_TRIPLET={TRIPLET}",
        env=environment,
    )
    run("cmake", "--build", BRIDGE_BUILD, "--config", "Release", "--target", "astra_native", env=environment)
    dll = BRIDGE_BUILD / "Release" / "astra_native.dll"
    if not dll.is_file():
        raise RuntimeError(f"The native build did not produce {dll}.")
    run("go", "build", "./...", env=dict(os.environ, GOOS="windows", GOARCH="amd64"))
    print(f"\nServer ready. Native library: {dll}", flush=True)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--gns-source", type=Path, help="Reuse an existing GameNetworkingSockets source directory")
    parser.add_argument("--vcpkg-root", type=Path, help="Reuse an existing vcpkg checkout")
    args = parser.parse_args()

    try:
        if sys.platform != "win32":
            raise RuntimeError("The server's native bridge currently requires Windows x64.")
        import msvcrt

        missing = [tool for tool in ("git", "go", "cmake") if not shutil.which(tool)]
        if missing:
            raise RuntimeError(f"Install and add to PATH: {', '.join(missing)}.")
        capabilities = json.loads(subprocess.check_output(["cmake", "-E", "capabilities"]))
        if not any(generator["name"] == GENERATOR for generator in capabilities["generators"]):
            raise RuntimeError(f"Install a CMake version that supports the {GENERATOR} generator.")

        DEPENDENCIES.mkdir(exist_ok=True)
        with (DEPENDENCIES / ".setup.lock").open("a+b") as lock:
            lock.seek(0)
            try:
                msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
            except OSError as error:
                raise RuntimeError(f"Could not lock {DEPENDENCIES}. Check for another running setup.") from error
            # Keep package patterns such as go test ./... out of third-party source trees.
            dependency_module = DEPENDENCIES / "go.mod"
            if not dependency_module.exists():
                dependency_module.write_text("module github.com/kiroeko/astra-wanderer/server/deps\n", encoding="utf-8")
            setup(
                args.gns_source.resolve() if args.gns_source else None,
                args.vcpkg_root.resolve() if args.vcpkg_root else None,
            )
    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"\nSetup failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
