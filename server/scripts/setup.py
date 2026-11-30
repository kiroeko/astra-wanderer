"""Prepare the native Astra server build on Windows x64 or Linux amd64/arm64."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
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


def native_architecture() -> str:
    machine = platform.machine().lower()
    if sys.platform in ("win32", "linux") and machine in ("amd64", "x86_64"):
        return "amd64"
    if sys.platform == "linux" and machine in ("arm64", "aarch64"):
        return "arm64"
    raise RuntimeError("The Astra server build requires Windows x64 or Linux amd64/arm64.")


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


def prepare_gns(gns_source: Path | None) -> Path:
    if gns_source is None:
        gns_source = DEPENDENCIES / "GameNetworkingSockets"
        prepare_checkout(gns_source, "https://github.com/ValveSoftware/GameNetworkingSockets.git", GNS_REVISION)
    if not (gns_source / "src" / "CMakeLists.txt").is_file():
        raise RuntimeError(f"Expected GameNetworkingSockets source at {gns_source}.")
    return gns_source


def setup_windows(gns_source: Path, vcpkg_root: Path | None) -> None:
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


def setup_linux(gns_source: Path, architecture: str) -> None:
    platform_name = f"linux-{architecture}"
    build = BRIDGE_BUILD / platform_name
    bundle = SERVER / "out" / platform_name
    run(
        "cmake", "-S", SERVER / "bridge", "-B", build, "-G", "Ninja",
        "-DCMAKE_BUILD_TYPE=Release", f"-DASTRA_GNS_SOURCE={gns_source}",
        f"-DASTRA_DEP_SOURCE_CACHE={DEPENDENCIES / 'sources'}",
    )
    run("cmake", "--build", build, "--target", "astra_native", "--parallel", str(min(4, os.cpu_count() or 1)))
    bundle.mkdir(parents=True, exist_ok=True)
    run(
        "go", "build", "-o", bundle / "astra", "./cmd/astra",
        env=dict(os.environ, GOOS="linux", GOARCH=architecture, CGO_ENABLED="1"),
    )
    shutil.copyfile(build / "libastra_native.so", bundle / "libastra_native.so")
    print(f"\nServer ready. Linux server bundle: {bundle}", flush=True)


def lock_setup(lock) -> None:
    if sys.platform == "win32":
        import msvcrt

        lock.seek(0)
        msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
    else:
        import fcntl

        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--gns-source", type=Path, help="Reuse an existing GameNetworkingSockets source directory")
    parser.add_argument("--vcpkg-root", type=Path, help="Reuse an existing vcpkg checkout")
    args = parser.parse_args()

    try:
        architecture = native_architecture()
        windows = sys.platform == "win32"
        if not windows and args.vcpkg_root:
            raise RuntimeError("--vcpkg-root is only used by the Windows build.")
        tools = ("git", "go", "cmake") if windows else ("git", "go", "cmake", "ninja", "cc", "c++", "protoc")
        missing = [tool for tool in tools if not shutil.which(tool)]
        if missing:
            raise RuntimeError(f"Install and add to PATH: {', '.join(missing)}.")
        run(sys.executable, "-B", SERVER.parent / "network/generate_state_graphs.py", "--check")
        if windows:
            capabilities = json.loads(subprocess.check_output(["cmake", "-E", "capabilities"]))
            if not any(generator["name"] == GENERATOR for generator in capabilities["generators"]):
                raise RuntimeError(f"Install a CMake version that supports the {GENERATOR} generator.")

        DEPENDENCIES.mkdir(exist_ok=True)
        with (DEPENDENCIES / ".setup.lock").open("a+b") as lock:
            try:
                lock_setup(lock)
            except OSError as error:
                raise RuntimeError(f"Could not lock {DEPENDENCIES}. Check for another running setup.") from error
            # Keep package patterns such as go test ./... out of third-party source trees.
            dependency_module = DEPENDENCIES / "go.mod"
            if not dependency_module.exists():
                dependency_module.write_text("module github.com/kiroeko/astra-wanderer/server/deps\n", encoding="utf-8")
            gns_source = prepare_gns(args.gns_source.resolve() if args.gns_source else None)
            if windows:
                setup_windows(gns_source, args.vcpkg_root.resolve() if args.vcpkg_root else None)
            else:
                setup_linux(gns_source, architecture)
    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"\nSetup failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
