"""Stage current Web resources and cache the frozen Windows Python runtime."""
import argparse
import hashlib
import os
from pathlib import Path
import shutil
import sys
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.bundle_manifest import create, verify
from tools.windows_app_sources import DISK_SOURCES, application_names, stage_archive
from tools.frontend_assets import prepare_frontend


STATIC_FILES = {
    name: name for name in (
        'index.html', 'static', 'vendor', 'decklab_core/ramboot-root.sh',
        'decklab_core/ramboot-buildroot-init.sh', *sorted(DISK_SOURCES),
    )
}
NODE_SCRIPTS = ('decklab_core/terminal_worker.js', 'decklab_core/terminal_snapshot.js')
NODE_FILES = ('runtime/node.exe', 'runtime/LICENSE', 'runtime/source.json', *NODE_SCRIPTS)
NATIVE_TERMINAL = 'terminal-worker'


def runtime_key(dependencies, desktop):
    inputs = [ROOT / 'packaging/decklab.ico', ROOT / 'tools/build_windows.ps1',
              ROOT / 'tools/windows_entrypoint.py', ROOT / 'tools/windows_hooks/hook-decklab_windows.py',
              Path(__file__), ROOT / 'tools/windows_app_sources.py', ROOT / 'tools/windows_crypto_sources.py']
    key = hashlib.sha256(dependencies.encode())
    if desktop:
        key.update(hashlib.sha256((desktop / 'runtime-manifest.json').read_bytes()).digest())
    for path in inputs + [ROOT / name for name in application_names(ROOT)]:
        relative = path.relative_to(ROOT).as_posix()
        key.update(relative.encode() + b"\0")
        key.update(hashlib.sha256(path.read_bytes()).digest())
    return key.hexdigest()


def restore(cache, bundle, key):
    if not cache.exists():
        return False
    try:
        if (cache / 'inputs.sha256').read_text().strip() != key:
            return False
        verify(cache / 'decklab')
    except (OSError, ValueError):
        return False
    if bundle.exists():
        shutil.rmtree(bundle)
    shutil.copytree(cache / 'decklab', bundle, ignore=shutil.ignore_patterns('bundle-manifest.json'))
    print('Reusing verified frozen Windows runtime.')
    return True


def save(cache, bundle, key):
    temporary = cache.with_name(cache.name + '.new')
    if temporary.exists():
        shutil.rmtree(temporary)
    shutil.copytree(bundle, temporary / 'decklab')
    create(temporary / 'decklab')
    (temporary / 'inputs.sha256').write_text(key + '\n')
    if cache.exists():
        shutil.rmtree(cache)
    temporary.rename(cache)


def stage_terminal(internal, terminal_worker=None):
    destination = internal / NATIVE_TERMINAL
    if terminal_worker is not None:
        from tools.build_terminal_worker import stage_worker

        # Freeze/cache only holds the Python runtime. Restage the selected
        # worker even when the underlying frozen runtime was restored.
        with TemporaryDirectory(dir=internal, prefix='.terminal-worker-') as temporary:
            snapshot = Path(temporary) / NATIVE_TERMINAL
            stage_worker(terminal_worker, snapshot, 'windows-amd64')
            for name in NODE_FILES:
                parent = (internal / name).parent
                if parent.is_symlink() or getattr(parent, 'is_junction', lambda: False)():
                    raise ValueError('Redirected Windows terminal runtime directory')
            if os.path.lexists(destination):
                shutil.rmtree(destination)
            for name in NODE_FILES:
                (internal / name).unlink(missing_ok=True)
            snapshot.rename(destination)
    else:
        if os.path.lexists(destination):
            shutil.rmtree(destination)
        shutil.copytree(ROOT / 'build/terminal-runtime', internal / 'runtime', dirs_exist_ok=True)
        for name in NODE_SCRIPTS:
            (internal / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / name, internal / name)


def terminal_worker_receipt(bundle):
    internal = Path(bundle) / '_internal'
    worker = internal / NATIVE_TERMINAL
    if not os.path.lexists(worker):
        return None
    from tools.build_terminal_worker import verify_worker

    manifest = verify_worker(worker, 'windows-amd64')
    if any(os.path.lexists(internal / name) for name in NODE_FILES):
        raise ValueError('Windows native terminal worker bundle still contains Node runtime files')
    return {'directory': '_internal/' + NATIVE_TERMINAL,
            'manifest_sha256': hashlib.sha256((worker / 'source.json').read_bytes()).hexdigest(),
            'xterm_go_revision': manifest['xterm_go_revision'],
            'files': manifest['sha256']}


def stage(bundle, terminal_worker=None):
    prepare_frontend(ROOT)
    internal = bundle / '_internal'
    stage_archive(ROOT, internal)
    for source, target in STATIC_FILES.items():
        source, target = ROOT / source, internal / target
        if source.is_dir():
            shutil.copytree(source, target, dirs_exist_ok=True)
        else:
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, target)
    stage_terminal(internal, terminal_worker)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=('key', 'restore', 'save', 'stage'))
    parser.add_argument('bundle', type=Path)
    parser.add_argument('--key')
    parser.add_argument('--desktop', type=Path)
    parser.add_argument('--terminal-worker', type=Path)
    args = parser.parse_args()
    cache = ROOT / 'build/windows-frozen-runtime'
    if args.action == 'key':
        print(runtime_key(args.key, args.desktop))
    elif args.action == 'restore':
        sys.exit(0 if restore(cache, args.bundle, args.key) else 2)
    elif args.action == 'save':
        save(cache, args.bundle, args.key)
    else:
        stage(args.bundle, args.terminal_worker)


if __name__ == '__main__':
    main()
