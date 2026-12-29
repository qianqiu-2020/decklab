"""Assemble and verify Windows workstation files. Python runs only on the build host."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from tools.release_inputs.hermes_component import image_inputs
from tools.release_inputs.version import __version__
from tools import build_desktop_worker, build_native_gateway, build_terminal_worker, build_visual_runner
from tools import bundle_manifest, native_catalog, windows_desktop_component
from tools.build_third_party_notices import verify_installed_markdown
from tools.check_native_install import inventory
from tools.frontend_assets import prepare_frontend
from tools.native_station_assets import BROWSER, SCRIPTS, copy_assets, reject_legacy_clients

PLATFORM = 'windows-amd64'
HOST = 'decklab.exe'
NOTICES = 'third-party/mcp-gateway'
WORKER = windows_desktop_component.WORKER
INDEX = 'third-party/inventory.json'


def gateway(executable, notices):
    return build_native_gateway.verify_gateway(executable, PLATFORM, notices, require_current_source=True,
                                                station_registry=True)


def terminal_receipt(internal):
    worker = internal / 'terminal-worker'
    manifest = build_terminal_worker.verify_worker(worker, PLATFORM)
    raw = (worker / 'source.json').read_bytes()
    if json.loads(raw) != manifest:
        raise ValueError('Terminal manifest changed during verification')
    return {'directory': '_internal/terminal-worker', 'xterm_go_revision': manifest['xterm_go_revision'],
            'manifest_sha256': hashlib.sha256(raw).hexdigest(), 'files': manifest['sha256'],
            'manifest_json': raw.decode('utf-8')}


def stage(args):
    if args.profile == 'core' and (args.visual_runner or args.desktop_runtime or args.desktop_worker):
        raise ValueError('Core installations do not contain desktop or visual workers')
    if args.profile != 'core' and not (args.desktop_worker or args.desktop_runtime):
        raise ValueError('A verified Windows desktop worker or SDK is required')
    bundle = args.bundle
    bundle.mkdir(parents=True, exist_ok=False)
    internal = bundle / '_internal'
    internal.mkdir()
    prepare_frontend(ROOT)
    copy_assets(ROOT, internal)
    native_catalog.stage(internal)
    build_terminal_worker.stage_worker(args.terminal_worker, internal / 'terminal-worker', PLATFORM)
    if args.gateway:
        notices = args.gateway.parent / NOTICES
        gateway(args.gateway, notices)
        shutil.copy2(args.gateway, bundle / HOST)
        tray = build_native_gateway.WINDOWS_TRAY
        shutil.copy2(args.gateway.with_name(tray), bundle / tray)
        shutil.copytree(notices, bundle / NOTICES)
    else:
        build_native_gateway.build(PLATFORM, bundle / HOST, station_registry=True)
    gateway(bundle / HOST, bundle / NOTICES)
    if args.profile == 'core':
        return
    if args.visual_runner:
        build_visual_runner.stage(args.visual_runner, bundle, PLATFORM)
    else:
        build_visual_runner.build(PLATFORM, bundle)
    if args.desktop_worker:
        build_desktop_worker.verify(args.desktop_worker, PLATFORM)
        shutil.copytree(args.desktop_worker, bundle / WORKER)
    else:
        build_desktop_worker.build(bundle / WORKER, PLATFORM, args.desktop_runtime)
    if args.desktop_archive:
        windows_desktop_component.split(bundle, args.desktop_archive, args.edition)
    elif args.profile == 'station':
        raise ValueError('Station installation requires the desktop component ZIP')
    if args.profile == 'station':
        shutil.rmtree(bundle / WORKER)


def native_metadata():
    return dict(version=__version__, web_runtime='go-v1', process_model='split', terminal_engine='go',
                terminal_audit_default='per-board-fresh', registry_owner_default='go', web_runtime_mcp=True,
                hermes_image=image_inputs(ROOT)[0])


def notice_index(bundle):
    # All module-level notices stay with the components that own them.
    files = {}
    for folder in ('third-party', '_internal/terminal-worker', '_internal/vendor',
                   WORKER + '/third-party', WORKER + '/_internal/desktop-runtime/freerdp',
                   'flash-third-party', 'platform-tools'):
        root = bundle / folder
        if root.is_dir():
            for name, entry in bundle_manifest.files(root).items():
                relative = folder + '/' + name
                if relative != INDEX and not name.lower().endswith(('.exe', '.dll', '.js', '.css')):
                    files[relative] = entry['sha256']
    return dict(schema=1, platform=PLATFORM, version=__version__, files=files)


def write_json(path, data):
    path.write_text(json.dumps(data, indent=2, sort_keys=True) + '\n', encoding='utf-8')


def finalize(bundle):
    path = bundle / 'installation.json'
    info = json.loads(path.read_text(encoding='utf-8-sig'))
    info.update(native_metadata())
    write_json(path, info)
    (bundle / 'package-version.txt').write_text(__version__ + '\n', encoding='ascii')
    write_json(bundle / INDEX, notice_index(bundle))


def verify(bundle):
    info = json.loads((bundle / 'installation.json').read_text(encoding='utf-8'))
    profile = info.get('profile')
    if profile not in ('core', 'station', 'complete') or any(info.get(k) != v for k, v in native_metadata().items()):
        raise ValueError('Invalid native Windows installation metadata')
    if (bundle / 'package-version.txt').read_text(encoding='ascii').strip() != __version__:
        raise ValueError('Native Windows installation version mismatch')
    internal = bundle / '_internal'
    for obsolete in ('decklab-mcp-gateway.exe', '_internal/runtime', '_internal/vendor/python', 'desktop-component'):
        if os.path.lexists(bundle / obsolete):
            raise ValueError('Unexpected Windows installation file: ' + obsolete)
    reject_legacy_clients(bundle)
    reject_legacy_clients(internal)
    if (internal / 'mcp-catalog.json').read_bytes() != native_catalog.content():
        raise ValueError('Installed MCP catalogue differs from checkout')
    if json.loads((bundle / INDEX).read_text(encoding='utf-8')) != notice_index(bundle):
        raise ValueError('Windows component notices differ from inventory')
    receipts = dict(markdown=verify_installed_markdown(internal), gateway=gateway(bundle / HOST, bundle / NOTICES),
                    terminal_worker=terminal_receipt(internal))
    if profile != 'core':
        receipts['visual_runner'] = build_visual_runner.verify(bundle, PLATFORM)
    if profile == 'complete':
        receipts['desktop_worker'] = build_desktop_worker.verify(bundle / WORKER, PLATFORM)
    elif os.path.lexists(bundle / WORKER):
        raise ValueError('Lightweight installation contains an unexpected desktop worker')
    result = inventory(bundle)
    if result['findings']:
        raise ValueError('Python dependencies in native installation: ' + str(result['findings']))
    receipts['python_inventory'] = result
    return receipts


def verify_staging(bundle):
    """Bind the component and dependency checks to the exact files given to Inno Setup."""
    bundle_manifest.verify(bundle)
    return verify(bundle)


def publish(bundle, destination):
    """Replace only a previous, intact staging tree in the same build directory."""
    if destination.name != 'decklab' or bundle.parent.resolve() != destination.parent.resolve():
        raise ValueError('Invalid Windows staging destination')
    verify_staging(bundle)
    if not os.path.lexists(destination):
        bundle.rename(destination)
        return
    bundle_manifest.verify(destination)
    folder = Path(tempfile.mkdtemp(dir=destination.parent, prefix='.previous-'))
    previous = folder / 'decklab'
    try:
        destination.rename(previous)
        try:
            bundle.rename(destination)
        except BaseException:
            previous.rename(destination)
            raise
        shutil.rmtree(previous)
    finally:
        # A failed rollback leaves the previous verified tree available for recovery.
        if not previous.exists():
            folder.rmdir()


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='operation', required=True)
    create = commands.add_parser('stage')
    create.add_argument('bundle', type=Path)
    create.add_argument('--terminal-worker', type=Path, required=True)
    create.add_argument('--edition', choices=('community', 'internal'), required=True)
    create.add_argument('--profile', choices=('core', 'complete', 'station'), required=True)
    create.add_argument('--gateway', type=Path)
    create.add_argument('--visual-runner', type=Path)
    desktop = create.add_mutually_exclusive_group()
    desktop.add_argument('--desktop-worker', type=Path)
    desktop.add_argument('--desktop-runtime', type=Path)
    create.add_argument('--desktop-archive', type=Path)
    for operation in ('finalize', 'verify', 'publish'):
        command = commands.add_parser(operation)
        command.add_argument('bundle', type=Path)
        if operation == 'publish':
            command.add_argument('destination', type=Path)
    args = parser.parse_args()
    if args.operation == 'stage':
        stage(args)
    elif args.operation == 'finalize':
        finalize(args.bundle)
    elif args.operation == 'verify':
        print(json.dumps(verify_staging(args.bundle)['python_inventory']))
    else:
        publish(args.bundle, args.destination)
