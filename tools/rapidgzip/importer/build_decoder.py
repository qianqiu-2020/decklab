"""Build the native stdin filter using a verified rapidgzip source distribution."""

import argparse
import ast
import hashlib
from pathlib import Path
import subprocess
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parent
VERSION = "0.16.2"
SDIST_SHA256 = "6b16c1db72f97b548b36eb61c95aa2c0099a318609d41c1abc2110393d2dc505"


def build(source, output, windows):
    # Use the upstream lists without executing setup.py or building a Python extension.
    lists = {}
    for stmt in ast.parse((source / "setup.py").read_bytes()).body:
        if (isinstance(stmt, ast.Assign) and isinstance(stmt.targets[0], ast.Name)
                and stmt.targets[0].id in ("isal_sources", "isal_sources_by_architecture", "isal_includes")
                and isinstance(stmt.value, (ast.List, ast.Dict))):
            lists[stmt.targets[0].id] = ast.literal_eval(stmt.value)
    includes = ["-I" + item + "/" for item in lists["isal_includes"]]
    gcc = "x86_64-w64-mingw32-gcc-posix" if windows else "gcc"
    gxx = "x86_64-w64-mingw32-g++-posix" if windows else "g++"
    objects = []
    for item in lists["isal_sources"] + lists["isal_sources_by_architecture"]["x86_64"]:
        obj = item.replace("/", "-") + ".o"
        objects.append(obj)
        if item.endswith(".asm"):
            command = ["nasm", "-f", "win64", "-DWIN_ABI"] if windows else ["nasm", "-f", "elf64", "-DPIC"]
        else:
            command = [gcc, "-O3", "-fPIC", "-DNDEBUG", "-c"]
        subprocess.run([*command, *includes, "src/external/isa-l/" + item, "-o", obj], cwd=source, check=True)
    flags = (["-static", "-Wl,--no-insert-timestamp"] if windows else
             ["-D_FORTIFY_SOURCE=2", "-fstack-protector-strong", "-fstack-clash-protection",
              "-Wl,-z,noexecstack,-z,relro,-z,now"])
    subprocess.run([gxx, "-std=c++17", "-fconstexpr-ops-limit=99000100", "-DNDEBUG", "-D_GLIBCXX_ASSERTIONS",
                    "-D_LARGEFILE64_SOURCE=1", "-DLIBRAPIDARCHIVE_WITH_ISAL", "-O3", "-s", "-pthread",
                    "-Isrc", *includes, *flags, "-ffile-prefix-map=" + str(ROOT) + "=.",
                    ROOT / "decoder.cpp", *objects, "-lz", "-o", output], cwd=source, check=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("sdist", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--windows", action="store_true")
    args = parser.parse_args()
    if hashlib.sha256(args.sdist.read_bytes()).hexdigest() != SDIST_SHA256:
        parser.error("unexpected rapidgzip source digest")
    with tempfile.TemporaryDirectory() as temp:
        with tarfile.open(args.sdist, "r:gz") as package:
            package.extractall(temp, filter="data")
        build(Path(temp) / ("rapidgzip-" + VERSION), args.output.absolute(), args.windows)


if __name__ == "__main__":
    main()
