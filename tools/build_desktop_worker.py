#!/usr/bin/env python3
"""Build the isolated desktop executable with the reviewed FreeRDP SDK."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))
from tools.build_native_gateway import macho_header
from tools.install_components import executor_metadata, tree_inventory
from tools.package_desktop_runtime import MANIFEST, RESOURCE_PATH, WRAPPERS, publish, validate

SOURCE = ROOT / 'native/desktop-worker'
DESKTOP_RUNTIME = Path(RESOURCE_PATH)
MACHINES = {'amd64': ('x86_64', 62), 'arm64': ('aarch64', 183),
            'riscv64': ('riscv64', 243)}
NOTICES = {
    'LICENSE': '911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad',
    'PATENTS': '96f408bfae65bf137fc2525d3ecb030271c50c1e90799f87abf8846d8dd505cc',
}
FIELDS = {'schema', 'role', 'platform', 'architecture', 'executable', 'go_version', 'source_files', 'files'}
EXECUTABLE = 'decklab-mcp-worker'
MACOS_MINIMUM = '13.0'


def sources():
    files = [p for p in SOURCE.iterdir() if p.name == 'go.mod' or
             p.suffix in ('.go', '.h', '.c') and not p.name.endswith('_test.go')]
    files.append(ROOT / 'native/freerdp/decklab_rdp.h')
    return {p.relative_to(ROOT).as_posix(): hashlib.sha256(p.read_bytes().replace(b'\r\n', b'\n')).hexdigest()
            for p in sorted(files)}


def binary_name(target):
    if target not in WRAPPERS:
        raise ValueError('unsupported desktop worker platform')
    return EXECUTABLE + ('.exe' if target.startswith('windows-') else '')


def go(*args, env=None):
    return subprocess.check_output(['go', *args], cwd=SOURCE, text=True,
                                   env={**os.environ, 'GOWORK': 'off', **(env or {})}).strip()


def verify(directory, target):
    """Verify architecture, build inputs, SDK and file set without running the worker."""
    directory = Path(directory)
    files = tree_inventory(directory)
    if MANIFEST not in files or files[MANIFEST]['size'] > 512 * 1024:
        raise ValueError('missing or oversized desktop worker inventory')
    del files[MANIFEST]
    inventory = json.loads((directory / MANIFEST).read_text(encoding='utf-8'))
    exe = binary_name(target)
    system, arch = target.split('-')
    if (not isinstance(inventory, dict) or inventory.keys() != FIELDS or inventory['schema'] != 3
            or inventory['platform'] != target or inventory['architecture'] != arch
            or inventory['role'] != 'desktop-worker' or inventory['executable'] != exe
            or inventory['source_files'] != sources() or inventory['files'] != files):
        raise ValueError('desktop worker sources, files or platform differ from the build inventory')
    sdk = validate(directory / RESOURCE_PATH, target)
    allowed = {f'{RESOURCE_PATH}/{name}' for name in [MANIFEST, *sdk['files']]}
    allowed.add(exe)
    for name in NOTICES:
        notice = 'third-party/Go-' + name
        if files.get(notice, {}).get('sha256') != NOTICES[name]:
            raise ValueError('missing or changed Go desktop worker notice')
        allowed.add(notice)
    if set(files) != allowed or any('python' in name.lower() or name.endswith(('.py', '.pyc', '.pyo', '.pyz'))
                                    for name in files):
        raise ValueError('unexpected desktop worker payload')
    worker = directory / exe
    if system == 'darwin':
        with worker.open('rb') as stream:
            if not macho_header(stream.read(64), target, 2) or worker.stat().st_size > 64 * 1024 ** 2:  # MH_EXECUTE
                raise ValueError('desktop executable architecture or type mismatch')
        if any(name != sdk['wrapper'] and not name.startswith('third-party/') for name in sdk['files']):
            raise ValueError('macOS requires a self-contained desktop SDK')
    else:
        executor_metadata(worker, target)
    if system != 'windows' and not worker.stat().st_mode & 0o111:
        raise ValueError('desktop worker is not executable')
    info = json.loads(go('version', '-m', '-json', str(worker.resolve())))
    settings = {v['Key']: v['Value'] for v in info['Settings']}
    required = {'GOOS': system, 'GOARCH': arch, 'CGO_ENABLED': '1', '-trimpath': 'true'}
    if (info.get('Path') != 'decklab/desktop-worker' or info.get('Deps')
            or info.get('GoVersion') != inventory['go_version']
            or any(settings.get(k) != v for k, v in required.items())):
        raise ValueError('desktop executable differs from the expected native Go build')
    return inventory


def build(output, target, sdk, cc=None):
    name = binary_name(target)
    system, arch = target.split('-')
    if system == 'darwin' and (platform.system() != 'Darwin' or platform.machine() != 'arm64'):
        raise ValueError('build the native macOS desktop worker on Apple silicon')
    if system == 'linux' and (platform.system() != 'Linux' or platform.machine() != 'x86_64'
                              or platform.libc_ver() != ('glibc', '2.35')):
        raise ValueError('build the native Linux desktop worker on the Ubuntu 22.04 baseline')
    if output.exists() or output.is_symlink():
        raise ValueError('desktop worker destination already exists')
    output.parent.mkdir(parents=True, exist_ok=True)
    env = {'GOOS': system, 'GOARCH': arch, 'CGO_ENABLED': '1'}
    if system == 'darwin':
        # The environment variable alone does not invalidate cached cgo
        # objects compiled against the build machine's deployment target.
        flags = '-O2 -g -mmacosx-version-min=' + MACOS_MINIMUM
        env.update(MACOSX_DEPLOYMENT_TARGET=MACOS_MINIMUM, CGO_CFLAGS=flags, CGO_LDFLAGS=flags)
    if cc:
        env['CC'] = cc
    with tempfile.TemporaryDirectory(prefix='.desktop-', dir=output.parent) as temp:
        stage = Path(temp).resolve() / 'worker'
        publish(sdk, stage / RESOURCE_PATH, target)
        snapshot = sources()
        go('build', '-trimpath', '-buildvcs=false', '-ldflags=-s -w', '-o', str(stage / name), '.', env=env)
        goroot = Path(go('env', 'GOROOT', env=env))
        (stage / 'third-party').mkdir()
        for notice in NOTICES:
            raw = (goroot / notice).read_bytes().replace(b'\r\n', b'\n')
            (stage / 'third-party' / ('Go-' + notice)).write_bytes(raw)
        manifest = {'schema': 3, 'platform': target, 'architecture': arch, 'role': 'desktop-worker',
                    'go_version': go('env', 'GOVERSION', env=env), 'executable': name,
                    'source_files': snapshot, 'files': tree_inventory(stage)}
        (stage / MANIFEST).write_text(json.dumps(manifest, indent=2, sort_keys=True) + '\n', encoding='utf-8')
        verify(stage, target)
        stage.rename(output)
    return manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--platform', required=True, choices=sorted(WRAPPERS))
    parser.add_argument('--sdk', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--cc', help='C compiler for this platform')
    args = parser.parse_args()
    result = build(args.output, args.platform, args.sdk, args.cc)
    print('Verified', result['executable'], result['platform'], result['go_version'],
          sum(v['size'] for v in result['files'].values()), 'bytes')


if __name__ == '__main__':
    main()
