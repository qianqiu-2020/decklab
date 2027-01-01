"""Refresh changed workstation components in a disposable build from a verified baseline."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time

from tools import build_desktop_worker as desktop
from tools import build_terminal_worker as terminal
from tools import build_visual_runner as visual

ROOT = Path(__file__).resolve().parents[1]
LINUX = 'linux-amd64'


def current(path, platform, **expected):
    """An incomplete or mismatched baseline is not an instruction to fetch build tools."""
    row = json.loads(path.read_bytes())
    if (not isinstance(row, dict) or row.get('platform') != platform
            or any(not row.get(key) or type(row[key]) is not type(value) for key, value in expected.items())):
        raise ValueError(f'Invalid {platform} component receipt in {path.name}')
    return all(row[key] == value for key, value in expected.items())


def xterm_input(work):
    repository = ROOT / 'build/xterm-go-input'
    if repository.is_dir():
        return repository
    repository = work / 'xterm-go'
    subprocess.run(['git', 'init', '--bare', '--quiet', repository], check=True)
    # The builder exports only the reviewed object, without checking out or running remote scripts.
    subprocess.run(['git', '-C', repository, 'fetch', '--no-tags', '--depth=1',
                    'https://github.com/gitpod-io/xterm-go.git', terminal.XTERM_GO_REVISION],
                   check=True, env=dict(os.environ, GIT_TERMINAL_PROMPT='0'), timeout=120)
    return repository


def ensure_terminal(bundle, work, platform):
    if current(bundle / 'source.json', platform, source=terminal.terminal_source_digests(),
               xterm_go_revision=terminal.XTERM_GO_REVISION):
        return bundle
    output = work / 'terminal'
    terminal.build(platform, xterm_input(work), output)
    return output


def ensure_desktop(bundle, work, platform, cc):
    if current(bundle / desktop.MANIFEST, platform, source_files=desktop.sources()):
        return bundle
    output = work / 'desktop'
    # build() revalidates the SDK, including its own sources, before using the existing runtime.
    desktop.build(output, platform, bundle / desktop.RESOURCE_PATH, cc=cc)
    return output


def ensure_visual(app, work):
    if current(app / visual.NOTICES / 'source.json', LINUX, sources=visual.source_digests(),
               rust=visual.RUST, target=visual.TARGETS[LINUX]):
        return app
    output = work / 'visual'
    env = dict(os.environ, CARGO_TARGET_DIR=str(work / 'target'))
    if shutil.which('rustup') is None:
        prefix = work / 'rust'
        subprocess.run(['bash', ROOT / 'tools/ci/linux-rust.sh', prefix, visual.RUST], check=True)
        env.update(PATH=str(prefix / 'bin') + os.pathsep + env['PATH'], CARGO_HOME=str(work / 'cargo'))
    subprocess.run([sys.executable, ROOT / 'tools/build_visual_runner.py',
                    '--platform', LINUX, '--output', output], env=env, check=True)
    return output


def linux_arguments(app, work):
    """Return a single set of worker flags for both development and release packages."""
    start = time.monotonic()
    scratch = work.resolve() / 'workers'
    scratch.mkdir()
    paths = {'--terminal-worker': ensure_terminal(app / 'terminal-worker', scratch, LINUX),
             '--runtime': ensure_desktop(app / 'desktop-worker', scratch, LINUX, 'gcc-11'),
             '--visual-runner': ensure_visual(app, scratch)}
    rebuilt = [path.name for path in paths.values() if path.parent == scratch]
    print(f'CI_TIME workers {time.monotonic()-start:.1f} s, rebuilt: {", ".join(rebuilt) or "none"}', flush=True)
    # build_deb verifies the complete selected bundles, including reused executables and notices.
    return [item for pair in paths.items() for item in pair]
