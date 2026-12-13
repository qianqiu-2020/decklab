#!/usr/bin/env python3
"""Build a Web component for a specific installed station build."""
import argparse
import hashlib
import os
from pathlib import Path
import stat
import subprocess
import sys
from tempfile import TemporaryDirectory
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from decklab_core.control_server import ControlHandler
from decklab_core.updates import component_name, version_key
from decklab_core.web_assets import (MANIFEST, MAX_BYTES, MAX_FILES, MAX_MANIFEST, asset_name,
                                     compatibility, release_binding)
from decklab_core.web_settings import _atomic, _bytes
from tools.frontend_assets import prepare_frontend
from tools.native_web_assets import MAX_NATIVE, executable_name, native_payload, supports_native


def write_entry(bundle, name, data, *, executable=False):
    entry = ZipInfo(name)
    entry.create_system = 3
    entry.external_attr = (stat.S_IFREG | (0o755 if executable else 0o644)) << 16
    bundle.writestr(entry, data, compress_type=ZIP_DEFLATED)


def build(source, installation, version, output, required, *, include_runtime=True, metadata_output=None,
          platform='linux'):
    base = compatibility(installation, platform)
    names = set(required)
    if include_runtime and not supports_native(installation, base):
        raise ValueError('The installed predecessor cannot run a Go Web service. Upgrade the station package '
                         'first or use --static-only for a compatible browser-only update.')
    executable = executable_name(platform)
    maximum = MAX_NATIVE if include_runtime else MAX_BYTES
    if (version_key(version) < version_key(base['station_version']) or 'index.html' not in required
            or len(names) + 1 > MAX_FILES or not all(asset_name(name) for name in required)
            or any(Path(name).suffix.casefold().startswith('.py') for name in names)):
        raise ValueError('Invalid Web version or browser asset list')
    if metadata_output is not None and metadata_output.resolve() == output.resolve():
        raise ValueError('Web component metadata and archive need distinct output files')
    if (source / 'frontend/build.mjs').is_file():
        prepare_frontend(source)
    files = {}
    total = 0
    output.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=output.parent, prefix='.web-assets-') as stage:
        archive = Path(stage) / 'component.zip'
        paths = {name: source.joinpath(*name.split('/')) for name in names}
        if include_runtime:
            paths.update(native_payload(stage, platform))
        if len(paths) + 1 > MAX_FILES or len({name.casefold() for name in paths}) != len(paths):
            raise ValueError('Invalid Web component file count or repeated path')
        with ZipFile(archive, 'w') as bundle:
            static = 0
            for name, path in sorted(paths.items()):
                if (not stat.S_ISREG(path.lstat().st_mode)
                        or name in names and not path.resolve().is_relative_to(source.resolve())):
                    raise ValueError('Expected a regular browser asset: ' + name)
                with path.open('rb') as asset:
                    data = asset.read(maximum - total + 1)
                total += len(data)
                if name != executable:
                    static += len(data)
                if total > maximum or static > MAX_BYTES:
                    raise ValueError('Browser assets exceed the component size limit')
                files[name] = hashlib.sha256(data).hexdigest()
                write_entry(bundle, name, data, executable=name == executable)
            manifest = _bytes({'schema': 1, 'component': platform + '-web-assets', 'version': version,
                               **base, 'files': files})
            if (len(manifest) > MAX_MANIFEST - 128 or total + len(manifest) > maximum
                    or static + len(manifest) > MAX_BYTES):
                raise ValueError('Web component exceeds the size limit')
            write_entry(bundle, MANIFEST, manifest)
        size = archive.stat().st_size
        if size > maximum:
            raise ValueError('Web archive exceeds the size limit')
        digest = hashlib.sha256()
        with archive.open('rb') as contents:
            while block := contents.read(1024 * 1024):
                digest.update(block)
        archive.chmod(0o644)
        os.replace(archive, output)
    fingerprint = digest.hexdigest()
    if metadata_output is not None:
        binding = release_binding(version, base, {'sha256': fingerprint, 'size': size}, runtime=include_runtime,
                                  platform=platform)
        _atomic(metadata_output, _bytes(binding), mode=0o600 if os.name == 'nt' else 0o644)
    return fingerprint


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source', default=ROOT, type=Path, help='source tree holding index.html, static and vendor')
    parser.add_argument('--installation', required=True, type=Path,
                        help='extracted station package installation, usr/lib/decklab or the Windows install root')
    parser.add_argument('--platform', choices=('linux', 'windows'), default='linux')
    parser.add_argument('--version', required=True, help='component release version')
    parser.add_argument('--output', type=Path, help='output archive, defaults to a versioned file in dist')
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--include-runtime', action='store_true', help='include the verified Go Web service (default)')
    mode.add_argument('--static-only', action='store_true', help='update only the compatible browser files')
    args = parser.parse_args(argv)
    try:
        output = args.output or ROOT / 'dist' / component_name(args.platform + '-web-assets', args.version)
        required = {'index.html'} | {route[1:] for route in ControlHandler.allowed_static}
        digest = build(args.source, args.installation, args.version, output, required, include_runtime=not args.static_only,
                       metadata_output=output.with_suffix('.json'), platform=args.platform)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, str(error) + '\n')
    print(digest, output)


if __name__ == '__main__':
    main()
