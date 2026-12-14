"""Compare pgzip and a pinned native helper with the Go executor's host paths."""
import argparse
import fcntl
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent

# This runs only in a new disposable, delegated user unit. No pre-existing
# service, cgroup, network interface or device is used.
ISOLATE = r"""
set -euo pipefail
top=/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)
mapfile -t pids <"$top/cgroup.procs"
test "${#pids[@]}" = 1 && test "${pids[0]}" = "$$" || exit 1
test "$(<"$top/memory.max")" = 2147483648
test "$(<"$top/memory.swap.max")" = 0
mkdir "$top/host" "$top/decoder"
echo "$$" >"$top/host/cgroup.procs"
echo +memory >"$top/cgroup.subtree_control"
echo 805306368 >"$top/decoder/memory.max"
echo 0 >"$top/decoder/memory.swap.max"
export GZIP_GROUP="$top/decoder"
exec unshare --map-current-user --keep-caps --net bash -ec '
    ip link set lo up
    test "$(ip -o link | wc -l)" = 1
    exec "$@"
' _ "$@"
"""


def isolated(work, directory, command):
    # No shell interpolation of user arguments. The isolated process receives
    # neither proxy settings nor station credentials.
    args = [
        "systemd-run", "--user", "--quiet", "--wait", "--pipe", "--collect",
        "--working-directory", str(directory), "-p", "Delegate=memory",
        "-p", "MemoryMax=2048M", "-p", "MemorySwapMax=0", "-p", "LimitCORE=0",
        "-p", "TasksMax=160", "-p", "CPUQuota=610%", "-p", "RuntimeMaxSec=900",
        "-p", "NoNewPrivileges=true", "/usr/bin/env", "-i",
        "PATH=" + os.environ["PATH"], "HOME=" + str(Path.home()),
        "TMPDIR=" + str(work), "GOMAXPROCS=4", "GOPROXY=off", "GOWORK=off",
        "GOTOOLCHAIN=local", "CGO_ENABLED=0", "LC_ALL=C.UTF-8",
    ]
    for name in ("GOCACHE", "GOMODCACHE", "GOPATH"):
        if name in os.environ:
            args.append(name + "=" + os.environ[name])
    args += ["bash", str(work / "isolate.sh"), *command]
    result = subprocess.run(args, stdout=subprocess.PIPE, text=True, check=False)
    if result.returncode:
        raise SystemExit(result.stdout[-2000:] or f"isolated run failed ({result.returncode})")
    return result.stdout


def replace_once(data, old, new):
    if data.count(old) != 1:
        raise SystemExit(f"unexpected executor source, expected one occurrence of {old}")
    return data.replace(old, new)


def build(source, work):
    package = source / "internal/flashplan"
    # Construct a dedicated replay program from production code plus the
    # benchmark's tests. Do not modify the checkout or compile its CLI.
    files = {str(p): "" for p in package.glob("*_test.go")}
    stream = (package / "stream_flash.go").read_text()
    legacy = "func openStream(ctx context.Context, sourceURL," in stream
    sha = "archiveSHA" if legacy else "s.request.ArchiveSHA256"
    for name, old, new in (
        ("import.go", "pgzip.NewReaderN(input, 1024*1024, 4)", "openImportReader(input, a)"),
        ("stream_flash.go", "pgzip.NewReaderN(counted, 4<<20, 8)", f"s.openURLReader(counted, {sha})"),
    ):
        data = replace_once((package / name).read_text(), old, new)
        data = replace_once(data, '"github.com/klauspost/pgzip"', "")
        (work / name).write_text(data)
        files[str(package / name)] = str(work / name)
    for path in HERE.glob("*.go"):
        files[str(package / ("gzip_replay_" + path.name))] = str(path)
    overlay = work / "overlay.json"
    overlay.write_text(json.dumps({"Replace": files}))
    isolated(work, source, [
        "go", "test", "-c", "-trimpath", "-buildvcs=false", "-p=1", "-mod=readonly",
        "-tags", "remote,replay_legacy" if legacy else "remote",
        "-overlay", str(overlay), "-o", str(work / "replay.test"), "./internal/flashplan",
    ])


def replay(args, work, mode, *, check=False):
    config = {"Mode": mode, "Source": str(args.image), "Rate": args.sink_mib_s,
              "InputRate": args.input_mib_s,
              "ArchiveSHA": args.image_sha256, "BinarySHA": args.decoder_sha256,
              "Binary": str(args.decoder)}
    # Keep user-provided filenames out of systemd's command expansion.
    (work / "input.json").write_text(json.dumps(config))
    if check:
        isolated(work, work, ["./replay.test", "-test.v", "-test.run=^TestDecoderGuards$",
                              "-test.timeout=40s"])
        return
    output = isolated(work, work, [
        "./replay.test", "-test.v", "-test.run=^TestHostReplay$", "-test.timeout=14m",
    ])
    record, = [json.loads(line[7:]) for line in output.splitlines() if line.startswith("REPLAY ")]
    if record["native"] != (mode != "pgzip"):
        raise SystemExit("native admission failed, refusing to report a fallback as rapidgzip")
    print(json.dumps(record, sort_keys=True), flush=True)
    return record["sha256"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, required=True, help="trusted executor Go module")
    parser.add_argument("--image", type=Path, required=True, help="single-member .tar.gz")
    parser.add_argument("--image-sha256", required=True)
    parser.add_argument("--decoder", type=Path, required=True, help="reviewed native rapidgzip")
    parser.add_argument("--decoder-sha256", required=True)
    parser.add_argument("--scratch", type=Path, required=True, help="parent directory for temporary data")
    parser.add_argument("--sink-mib-s", type=int, default=-1,
                        help="omit to import, 0 for loopback HTTP, positive to pace the sink")
    parser.add_argument("--input-mib-s", type=int, default=0,
                        help="pace compressed bytes over loopback HTTP (requires --sink-mib-s)")
    parser.add_argument("--reverse", action="store_true")
    args = parser.parse_args()
    for digest in (args.image_sha256, args.decoder_sha256):
        if not re.fullmatch("[0-9a-f]{64}", digest):
            parser.error("expected a lowercase SHA-256")
    if not -1 <= args.sink_mib_s <= 65536:
        parser.error("invalid sink rate")
    if not 0 <= args.input_mib_s <= 65536 or (args.input_mib_s and args.sink_mib_s < 0):
        parser.error("use an input rate of 0 to 65536 MiB/s with --sink-mib-s")
    for key in ("source", "image", "decoder", "scratch"):
        setattr(args, key, getattr(args, key).resolve(strict=True))
    if not args.image.is_file() or not args.image.name.lower().endswith(".tar.gz"):
        parser.error("expected a regular .tar.gz file")
    if not args.decoder.is_file() or not os.access(args.decoder, os.X_OK):
        parser.error("expected an executable file")
    modes = ["pgzip", "pipe"] if args.sink_mib_s >= 0 else ["pgzip", "pipe", "file"]
    if args.reverse:
        modes.reverse()
    with open(__file__, "rb") as lock, tempfile.TemporaryDirectory(dir=args.scratch) as root:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        work = Path(root)
        (work / "isolate.sh").write_text(ISOLATE)
        build(args.source, work)
        replay(args, work, "pipe", check=True)
        receipts = [replay(args, work, mode) for mode in modes]
        if any(row != receipts[0] for row in receipts):
            raise SystemExit("payload digests differ")


if __name__ == "__main__":
    main()
