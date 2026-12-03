"""Build the optional terminal worker from pinned, local Go source."""
import argparse
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile


SOURCE = Path(__file__).resolve().parents[1] / 'native/terminal-worker'
XTERM_GO_REVISION = 'dae5128cb6b377a559b07d4a2d9eb1321f05e390'
PLATFORMS = ('linux-amd64', 'linux-arm64', 'linux-riscv64', 'windows-amd64')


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
    subprocess.run(['git', 'apply', '--whitespace=nowarn', str(patch)],
                   cwd=destination, env=env, check=True)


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
        inputs = sorted(path for path in SOURCE.iterdir()
                        if path.suffix == '.go' or path.name in ('go.mod', 'xterm-go.patch'))
        for path in inputs:
            (application / path.name).write_bytes(path.read_bytes().replace(b'\r\n', b'\n'))
        upstream = application / 'upstream'
        export_xterm(repository, upstream, application / 'xterm-go.patch')
        bundle = workspace / 'bundle'
        bundle.mkdir()
        name = 'decklab-terminal-worker' + ('.exe' if goos == 'windows' else '')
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
            'source': {path.name:sha256(path.read_bytes().replace(b'\r\n', b'\n')).hexdigest()
                       for path in inputs},
            'sha256': {path.name:sha256(path.read_bytes()).hexdigest() for path in sorted(bundle.iterdir())},
        }
        (bundle / 'source.json').write_text(json.dumps(manifest, indent=2, sort_keys=True) + '\n',
                                           encoding='utf-8')
        bundle.rename(output)
    return output / name


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument('--platform', choices=PLATFORMS, required=True)
    cli.add_argument('--xterm-go', type=Path, required=True, help='local Git repository containing the pinned revision')
    cli.add_argument('--output', type=Path, required=True, help='new output directory')
    cli.add_argument('--go', default='go')
    args = cli.parse_args()
    print(build(args.platform, args.xterm_go, args.output, args.go))


if __name__ == '__main__':
    main()
