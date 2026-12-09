"""Build the legacy Python resource center for compatibility tests."""
import argparse
import os
import sys
import tempfile
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.frontend_assets import prepare_frontend

MODULES = ('__init__.py', '__main__.py', 'certificates.py', 'frontend.py', 'http.py', 'mcp.py', 'store.py')
UI = ('index.html', 'app.js', 'style.css')


def build(output):
    if (ROOT / 'frontend/build.mjs').is_file():
        prepare_frontend(ROOT)
    output = Path(output)
    output.parent.mkdir(parents=True, exist_ok=True)
    name = None
    try:
        with tempfile.NamedTemporaryFile(dir=output.parent, delete=False) as target:
            name = Path(target.name)
            target.write(b'#!/usr/bin/env python3\n')
            with zipfile.ZipFile(target, 'w') as archive:
                content = {'__main__.py': b'from decklab_fleet.__main__ import main\nmain()\n'}
                # The center uses the shared version and tool dispatch without a collector.
                content['decklab_core/__init__.py'] = b''
                for shared in ('decklab_core/version.py', 'decklab_core/tool_dispatch.py',
                               'LICENSE', 'NOTICE', 'vendor/preact/preact.umd.js',
                               'vendor/preact/LICENSE', 'vendor/preact/source.json'):
                    content[shared] = (ROOT / shared).read_bytes()
                for item in MODULES:
                    content['decklab_fleet/' + item] = (ROOT / 'decklab_fleet' / item).read_bytes()
                for item in UI:
                    content['decklab_fleet/ui/' + item] = (ROOT / 'native/fleet-center/ui' / item).read_bytes()
                for path, data in content.items():
                    member = zipfile.ZipInfo(path)
                    member.external_attr = 0o644 << 16
                    archive.writestr(member, data, compress_type=zipfile.ZIP_DEFLATED)
        name.chmod(0o755)
        os.replace(name, output)
    finally:
        if name is not None:
            name.unlink(missing_ok=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path)
    build(parser.parse_args().output)
