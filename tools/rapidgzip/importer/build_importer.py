"""Build the read-only host importer from an authorized executor source tree."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


HERE = Path(__file__).resolve().parent


def replace_one(source, old, new):
    if source.count(old) != 1:
        raise ValueError("Unexpected importer template: " + old)
    return source.replace(old, new)


def macos_module(source, work, env):
    # Let the same strict pgzip staging step used by the full executor
    # operate on a disposable module, including for a repeated build.
    module = work / "module"
    for folder in ("cmd", "internal"):
        shutil.copytree(source / folder, module / folder)
    for name in ("go.mod", "go.sum"):
        shutil.copyfile(source / name, module / name)
    # The host-only importer never opens a board. Compile the upstream
    # no-USB backend so a transport update cannot change its pinned digest.
    transport = module / "internal" / "transport"
    stub = transport / "usb_stub.go"
    stub.write_text(replace_one(stub.read_text(),
                               "//go:build !windows && !linux && !darwin && !libusb\n",
                               "//go:build !windows && !linux && !libusb\n"))
    (transport / "usb_decklab_darwin.go").unlink()
    subprocess.run([sys.executable, "-B", HERE.parents[1] / "prepare_pgzip.py"],
                   cwd=module, check=True, env=env, stdout=subprocess.DEVNULL)
    return module


def macos_overlay(work):
    # Preserve the reviewed x64 sources and binary pins. A short or entirely
    # sparse file may only be read after close, so report an overlapped
    # read only when an intermediate extent was actually consumed.
    readback = (HERE / "flashplan/readback.go").read_text()
    readback = replace_one(readback, 'ImportDecoder != "rapidgzip"', 'ImportDecoder != "pgzip"')
    readback = replace_one(readback, "count += n", "count += n" +
                           "\n\t\t\tif readErr == nil && n > 0 && offset < size { ParallelReadback = true }")
    (work / "readback.go").write_text(readback)
    main = replace_one((HERE / "main.go").read_text(), 'return emit(flashplan.Event{Event: "result",',
                       'if flashplan.ParallelReadback { result["parallel_readback"] = true }\n\t' +
                       'return emit(flashplan.Event{Event: "result",')
    (work / "main.go").write_text(main)
    return work / "readback.go", HERE / "flashplan/pipeline_darwin.go", work / "main.go"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", type=Path, help="authorized Go module root")
    parser.add_argument("directory", type=Path, help="output directory (with decoder for x64)")
    platform = parser.add_mutually_exclusive_group()
    platform.add_argument("--windows", action="store_true")
    platform.add_argument("--macos", action="store_true", help="Apple silicon pgzip with concurrent readback")
    args = parser.parse_args()
    tree = args.source.resolve()
    target = args.directory.resolve()
    suffix = ".exe" if args.windows else ""
    env = dict(os.environ, CGO_ENABLED="0", GOARCH="arm64" if args.macos else "amd64",
               GOOS="darwin" if args.macos else "windows" if args.windows else "linux", GOWORK="off", GOPROXY="off")
    flags = "-s -w"
    options = []
    with tempfile.TemporaryDirectory() as td:
        work = Path(td)
        if args.macos:
            tree = macos_module(tree, work, env)
            readback, reader, entry = macos_overlay(work)
            options.append("-modfile=.decklab-gzip/build.mod")
        else:
            digest = hashlib.sha256((target / ("decklab-rapidgzip" + suffix)).read_bytes()).hexdigest()
            flags += " -X goflash/internal/flashplan.DecoderSHA256=" + digest
            readback, reader, entry = HERE / "flashplan/readback.go", HERE / "flashplan/reader.go", HERE / "main.go"
        package = tree / "internal" / "flashplan"
        data = (package / "import.go").read_text()
        for old, new in (("pgzip.NewReaderN(input, 1024*1024, 4)", "localGzip(input, a)"),
                         ('"github.com/klauspost/pgzip"', "")):
            if data.count(old) != 1:
                parser.error("unexpected local importer source")
            data = data.replace(old, new)
        original = "n, copyErr := copySparseFile(f, io.LimitReader(r, e.remaining+1))\n\tcloseErr := f.Close()"
        if data.count(original) != 1:
            parser.error("unexpected member copy")
        (work / "import.go").write_text(data.replace(original,
            "n, copyErr, closeErr := copyCheckedMember(f, io.LimitReader(r, e.remaining+1), size)"))
        checks = (package / "image_preparation.go").read_text()
        init = "sum := sha256.New()"
        if checks.count(init) != 1:
            parser.error("unexpected verification loop")
        (work / "image_preparation.go").write_text(checks.replace(init, init +
            "\n\t\tsum, err = priorReadback(f, info, sum, &done, total, emit)\n\t\tif err != nil { f.Close(); return nil, err }"))

        overlay = work / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {
            str(package / "image_preparation.go"): str(work / "image_preparation.go"),
            str(package / "local_readback.go"): str(readback),
            str(package / "import.go"): str(work / "import.go"),
            str(package / "local_gzip.go"): str(reader),
            str(tree / "cmd/decklab-import/main.go"): str(entry),
        }}))
        subprocess.run(["go", "build", "-tags", "remote", "-mod=readonly", "-trimpath", "-buildvcs=false",
                        *options, "-overlay", overlay, "-ldflags", flags,
                        "-o", target / ("decklab-import" + suffix), "./cmd/decklab-import"],
                       cwd=tree, check=True, env=env)


if __name__ == "__main__":
    main()
