"""Build or stage the native terminal worker from reviewed inputs."""
import argparse
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.build_native_gateway import verify_binary

SOURCE = ROOT / 'native/terminal-worker'
XTERM_GO_REVISION = 'dae5128cb6b377a559b07d4a2d9eb1321f05e390'
PLATFORMS = ('linux-amd64', 'linux-arm64', 'linux-riscv64', 'windows-amd64', 'darwin-arm64')
NOTICES = frozenset({'xterm-go-LICENSE', 'Go-LICENSE', 'Go-PATENTS',
                     'xterm-headless-LICENSE', 'xterm-serialize-LICENSE'})


def worker_name(platform):
    return 'decklab-terminal-worker' + ('.exe' if platform == 'windows-amd64' else '')


def source_inputs(source=None):
    return {path.name: path.read_bytes().replace(b'\r\n', b'\n') for path in sorted((source or SOURCE).iterdir())
            if path.suffix == '.go' or path.name in ('go.mod', 'xterm-go.patch')}


def terminal_source_digests(source=None):
    inputs = source_inputs(source)
    if not {'go.mod', 'xterm-go.patch'} <= inputs.keys() or not any(name.endswith('.go') for name in inputs):
        raise ValueError('Missing terminal worker build inputs in the reviewed source')
    return {name: sha256(data).hexdigest() for name, data in inputs.items()}


def check_worker_provenance(manifest, platform, expected_sources):
    names = NOTICES | {worker_name(platform)}
    if (not isinstance(manifest, dict) or manifest.get('platform') != platform
            or manifest.get('worker') != worker_name(platform) or manifest.get('xterm_go_revision') != XTERM_GO_REVISION
            or not isinstance(manifest.get('go_version'), str) or not manifest['go_version'].strip()
            or not expected_sources or manifest.get('source') != expected_sources
            or not isinstance(manifest.get('sha256'), dict) or set(manifest['sha256']) != names
            or any(not isinstance(v, str) or not re.fullmatch('[0-9a-f]{64}', v) for v in manifest['sha256'].values())):
        raise ValueError('Terminal worker provenance differs from the reviewed source or payload')
    return manifest


def check_windows_worker_source(receipt_worker, expected_sources, manifest_path=None):
    """Bind installed-file evidence to the exact source.json bytes, including its original line endings."""
    if not isinstance(receipt_worker, dict):
        raise ValueError('Windows Go terminal worker receipt is missing')
    if 'manifest_json' in receipt_worker:
        raw = receipt_worker['manifest_json']
        if not isinstance(raw, str):
            raise ValueError('Invalid Windows terminal worker manifest in installed receipt')
        data = raw.encode('utf-8')
    elif manifest_path is not None:
        data = Path(manifest_path).read_bytes()
    else:
        raise ValueError('This Windows Go receipt requires its original terminal-worker/source.json')
    if sha256(data).hexdigest() != receipt_worker.get('manifest_sha256'):
        raise ValueError('Windows terminal worker manifest differs from the installed receipt')
    manifest = check_worker_provenance(json.loads(data), 'windows-amd64', expected_sources)
    if (receipt_worker.get('directory') != '_internal/terminal-worker'
            or receipt_worker.get('xterm_go_revision') != manifest['xterm_go_revision']
            or receipt_worker.get('files') != manifest['sha256']):
        raise ValueError('Windows terminal worker files differ from their installed receipt')
    return manifest


def verify_worker(bundle, platform, *, require_current_source=True):
    """Read back the whole bundle without executing its contents."""
    if platform not in PLATFORMS:
        raise ValueError('Unsupported terminal worker platform: ' + platform)
    bundle = Path(bundle)
    if bundle.is_symlink() or not bundle.is_dir():
        raise ValueError('Expected a native terminal worker directory')
    executable = worker_name(platform)
    names = NOTICES | {executable}
    entries = tuple(bundle.iterdir())
    if ({path.name for path in entries} != names | {'source.json'} or
            any(path.is_symlink() or not path.is_file() for path in entries)):
        raise ValueError('Native terminal worker files are missing or unexpected')
    manifest = json.loads((bundle / 'source.json').read_text(encoding='utf-8'))
    if (not isinstance(manifest, dict) or manifest.get('platform') != platform or manifest.get('worker') != executable
            or manifest.get('xterm_go_revision') != XTERM_GO_REVISION or not manifest.get('go_version')):
        raise ValueError('Invalid native terminal worker provenance')
    source = manifest.get('source')
    if (not isinstance(source, dict) or not source or
            any(not isinstance(value, str) or not re.fullmatch('[0-9a-f]{64}', value) for value in source.values())):
        raise ValueError('Invalid native terminal worker source inventory')
    if require_current_source and source != terminal_source_digests():
        raise ValueError('Native terminal worker source differs from this checkout')
    if manifest.get('sha256') != {name: sha256((bundle / name).read_bytes()).hexdigest() for name in names}:
        raise ValueError('Native terminal worker files differ from their inventory')
    try:
        verify_binary(bundle / executable, platform)
    except ValueError as error:
        raise ValueError('Native terminal worker architecture mismatch: ' + platform) from error
    if platform.startswith(('linux-', 'darwin-')) and not (bundle / executable).stat().st_mode & 0o111:
        raise ValueError('Native terminal worker is not executable')
    return manifest


def stage_worker(bundle, destination, platform):
    """Copy a verified same-source build and verify the installed copy again."""
    verify_worker(bundle, platform)
    destination = Path(destination)
    if destination.exists() or destination.is_symlink():
        raise FileExistsError(destination)
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=destination.parent) as folder:
        staged = Path(folder) / 'worker'
        shutil.copytree(bundle, staged, symlinks=True)
        manifest = verify_worker(staged, platform)
        staged.rename(destination)
    return manifest


def export_xterm(repository, destination, patch):
    # Read the pinned object without copying a user's checkout or local edits.
    git = ['git', '-C', str(repository)]
    env = {**os.environ, 'GIT_NO_REPLACE_OBJECTS': '1'}
    names = subprocess.check_output(
        [*git, 'ls-tree', '--name-only', '-z', XTERM_GO_REVISION], env=env).decode().split('\0')
    files = {name for name in names if name in ('go.mod', 'go.sum', 'LICENSE')
             or name.endswith('.go') and not name.endswith('_test.go')}
    archive = subprocess.check_output(
        [*git, 'archive', '--format=tar', XTERM_GO_REVISION, '--', *sorted(files)], env=env)
    with tarfile.open(fileobj=BytesIO(archive), mode='r:') as tree:
        members = tree.getmembers()
        if {item.name for item in members} != files or any(not item.isfile() for item in members):
            raise ValueError('Unexpected files in the pinned xterm-go source')
        destination.mkdir()
        for item in members:
            with tree.extractfile(item) as source:
                (destination / item.name).write_bytes(source.read())
    # A TMPDIR inside the source checkout must not make git silently skip
    # patches outside the current subdirectory of the enclosing repository.
    subprocess.run(['git', 'apply', '--whitespace=nowarn', str(patch)], cwd=destination,
                   env=dict(env, GIT_CEILING_DIRECTORIES=str(destination.resolve().parent)), check=True)


def build(platform, repository, output, go='go'):
    if platform not in PLATFORMS:
        raise ValueError('Unsupported terminal worker platform: ' + platform)
    output = Path(output).resolve()
    if output.exists():
        raise FileExistsError(output)
    output.parent.mkdir(parents=True, exist_ok=True)
    goos, arch = platform.split('-')
    env = {**os.environ, 'GOOS': goos, 'GOARCH': arch, 'CGO_ENABLED': '0',
           'GOTOOLCHAIN': 'local', 'GOPROXY': 'off', 'GOWORK': 'off'}
    with tempfile.TemporaryDirectory(dir=output.parent) as temporary:
        workspace = Path(temporary)
        application = workspace / 'worker'
        application.mkdir()
        inputs = source_inputs()
        for name, data in inputs.items():
            (application / name).write_bytes(data)
        upstream = application / 'upstream'
        export_xterm(repository, upstream, application / 'xterm-go.patch')
        bundle = workspace / 'bundle'
        bundle.mkdir()
        name = worker_name(platform)
        subprocess.run([go, 'build', '-trimpath', '-buildvcs=false', '-mod=readonly',
                        '-ldflags=-s -w', '-o', str(bundle / name), '.'],
                       cwd=application, env=env, check=True)
        version, go_root = subprocess.check_output([go, 'env', 'GOVERSION', 'GOROOT'],
                                                  cwd=application, env=env, text=True).splitlines()
        xterm_notices = SOURCE.parents[1] / 'vendor' / 'terminal'
        notices = {
            'xterm-go-LICENSE': upstream / 'LICENSE', 'Go-LICENSE': Path(go_root) / 'LICENSE',
            'Go-PATENTS': Path(go_root) / 'PATENTS', 'xterm-headless-LICENSE': xterm_notices / 'headless-LICENSE',
            'xterm-serialize-LICENSE': xterm_notices / 'addon-serialize-LICENSE',
        }
        for filename, origin in notices.items():
            shutil.copyfile(origin, bundle / filename)
        manifest = {
            'platform': platform, 'worker': name, 'go_version': version,
            'xterm_go_revision': XTERM_GO_REVISION,
            'source': {filename: sha256(data).hexdigest() for filename, data in inputs.items()},
            'sha256': {path.name:sha256(path.read_bytes()).hexdigest() for path in sorted(bundle.iterdir())},
        }
        (bundle / 'source.json').write_text(json.dumps(manifest, indent=2, sort_keys=True) + '\n',
                                           encoding='utf-8')
        verify_worker(bundle, platform)
        bundle.rename(output)
    return output / name


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument('--platform', choices=PLATFORMS, required=True)
    source = cli.add_mutually_exclusive_group(required=True)
    source.add_argument('--xterm-go', type=Path, help='local Git repository containing the pinned revision')
    source.add_argument('--stage', type=Path, help='verified worker bundle to stage into an installation')
    cli.add_argument('--output', type=Path, required=True, help='new output directory')
    cli.add_argument('--go', default='go')
    args = cli.parse_args()
    if args.stage:
        stage_worker(args.stage, args.output, args.platform)
        print(args.output / worker_name(args.platform))
    else:
        print(build(args.platform, args.xterm_go, args.output, args.go))


if __name__ == '__main__':
    main()
