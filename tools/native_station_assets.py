"""Assets shared by installed Linux and Windows stations."""
import hashlib
import json
import shutil

from tools import bundle_manifest


BROWSER = ('index.html', 'static', 'vendor/ace', 'vendor/addon-fit.js', 'vendor/markdown-it',
           'vendor/novnc', 'vendor/preact', 'vendor/terminal', 'vendor/xterm.css', 'vendor/xterm.js')
SCRIPTS = ('decklab_core/ramboot-root.sh', 'decklab_core/ramboot-buildroot-init.sh')
STATION_RESOURCES = (*SCRIPTS, 'client-downloads.json', 'mcp-catalog.json')


def resource_digests(root):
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
            bundle_manifest.files(path)
            shutil.copytree(path, target)
        elif path.is_file() and name in SCRIPTS:
            target.write_bytes(path.read_bytes().replace(b'\r\n', b'\n'))
        elif path.is_file():
            shutil.copyfile(path, target)
        else:
            raise ValueError('Missing station asset: ' + name)
    (internal / 'client-downloads.json').write_bytes(client_download(source))


def client_download(root):
    """Preserve the HTTP download used by remote clients. Never run it on the station."""
    path = root / 'decklabctl.py'
    if not path.is_file() or path.is_symlink():
        raise ValueError('Missing command-line client source')
    return client_source(path.read_text(encoding='utf-8'))


def client_source(source):
    return json.dumps({'decklabctl.py': source},
                      ensure_ascii=False, separators=(',', ':')).encode('utf-8')
