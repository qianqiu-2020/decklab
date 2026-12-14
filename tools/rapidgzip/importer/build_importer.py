"""Build the read-only host importer from an authorized executor source tree."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile


HERE = Path(__file__).resolve().parent


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", type=Path, help="authorized Go module root")
    parser.add_argument("directory", type=Path, help="output directory with the native decoder")
    parser.add_argument("--windows", action="store_true")
    args = parser.parse_args()
    tree = args.source.resolve()
    target = args.directory.resolve()
    suffix = ".exe" if args.windows else ""
    digest = hashlib.sha256((target / ("decklab-rapidgzip" + suffix)).read_bytes()).hexdigest()
    package = tree / "internal" / "flashplan"
    with tempfile.TemporaryDirectory() as td:
        work = Path(td)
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
            str(package / "local_readback.go"): str(HERE / "flashplan" / "readback.go"),
            str(package / "import.go"): str(work / "import.go"),
            str(package / "local_gzip.go"): str(HERE / "flashplan" / "reader.go"),
            str(tree / "cmd/decklab-import/main.go"): str(HERE / "main.go"),
        }}))
        subprocess.run(["go", "build", "-tags", "remote", "-mod=readonly", "-trimpath", "-buildvcs=false",
                        "-overlay", overlay, "-ldflags", "-s -w -X goflash/internal/flashplan.DecoderSHA256=" + digest,
                        "-o", target / ("decklab-import" + suffix), "./cmd/decklab-import"],
                       cwd=tree, check=True, env=dict(os.environ, CGO_ENABLED="0", GOARCH="amd64",
                                                     GOOS="windows" if args.windows else "linux",
                                                     GOWORK="off", GOPROXY="off"))


if __name__ == "__main__":
    main()
