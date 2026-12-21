"""Assets shared by installed Linux and Windows stations."""
import hashlib
import shutil

from tools import bundle_manifest


BROWSER = ('index.html', 'static', 'vendor/ace', 'vendor/addon-fit.js', 'vendor/markdown-it',
           'vendor/novnc', 'vendor/preact', 'vendor/terminal', 'vendor/xterm.css', 'vendor/xterm.js')
SCRIPTS = ('ramboot/ramboot-root.sh', 'ramboot/ramboot-buildroot-init.sh')
STATION_RESOURCES = (*SCRIPTS, 'mcp-catalog.json')
# Both installers copy the whole static directory. Match the Web allowlist
# so an extra design file cannot be bundled even if HTTP would reject it.
WIRING_ASSETS = frozenset({
    'com260-header.png', 'controller-slots.png', 'muse-pi-pro.jpg',
    'pico-overview.png', 'pico-uart.png', 'u4-rack.glb', 'u4f-assembly.jpg',
    'u4f-lite-assembly.jpg', 'u4f-lite-k1.jpg', 'u4f-ports.jpg', 'u4f-rack.jpg',
    'u4f-kit.3mf', 'u4f-lite.3mf', 'u4f-tray.3mf',
    'u4f-left.3mf', 'u4f-lite-left.3mf',
})


def reject_legacy_clients(root):
    for name in ('client-downloads.json', 'decklabctl.py', 'serialctl.py'):
        path = root / name
        if path.exists() or path.is_symlink():
            raise ValueError('Retired Python client resource: ' + name)


def resource_digests(root):
    reject_legacy_clients(root)
    files = {}
    for name in STATION_RESOURCES:
        path = root / name
        if path.is_symlink() or not path.is_file():
            raise ValueError('Missing station resource: ' + name)
        files[name] = hashlib.sha256(path.read_bytes()).hexdigest()
    return files


def copy_assets(source, internal):
    for name in BROWSER + SCRIPTS:
        path = source / name
        target = internal / name
        target.parent.mkdir(parents=True, exist_ok=True)
        if path.is_symlink() or getattr(path, 'is_junction', lambda: False)():
            raise ValueError('Redirected station asset: ' + name)
        if path.is_dir():
            # Check nested reparse points before recursively copying.
            files = bundle_manifest.files(path)
            if name == 'static':
                for entry in files:
                    if entry.startswith('wiring/') and entry.removeprefix('wiring/') not in WIRING_ASSETS:
                        raise ValueError('Unapproved wiring asset: ' + entry)
            shutil.copytree(path, target)
        elif path.is_file() and name in SCRIPTS:
            target.write_bytes(path.read_bytes().replace(b'\r\n', b'\n'))
        elif path.is_file():
            shutil.copyfile(path, target)
        else:
            raise ValueError('Missing station asset: ' + name)
