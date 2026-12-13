"""Stage a candidate with the Web verifier from an installed Windows predecessor."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from decklab_core.updates import version_key
from decklab_core.web_assets import MAX_BYTES, MAX_DESCRIPTOR, MAX_FILES, compatibility, release_binding
from tools.verify_release import release_file
from tools.native_web_assets import LAST_PYTHON, MAX_NATIVE, supports_native
from tools.windows_app_sources import ARCHIVE


NOVNC_MANIFEST = Path('vendor/novnc/source.json')


# Run the actual installed predecessor's code and route list. A temporary slot
# allows us to exercise validation on a hosted builder without a live station.
STAGE = '''
import json
import os
from pathlib import Path
import sys

sources, installation, archive, digest, version, scratch = sys.argv[1:]
sys.path.insert(0, sources)
from decklab_core.windows_web_update import required_assets
from decklab_core.web_assets import WebAssets, compatibility

required = required_assets()
assets = WebAssets(installation, Path(scratch) / 'web-cache', getattr(os, 'getuid', lambda: 0)(), platform='windows')
slot = assets.stage(Path(archive), digest, required, version)
print(json.dumps({'base': compatibility(installation, 'windows'), 'version': slot.version,
                  'sha256': slot.digest, 'runtime': bool(slot.runtime_sha256),
                  'required_browser_files': len(required)}))
'''


def verify(installation, archive, base_version, edition):
    installation, archive = installation.resolve(), archive.resolve()
    base = compatibility(installation, 'windows')
    if base['station_version'] != base_version or base['edition'] != edition:
        raise ValueError('Installed predecessor version or release channel differs from the approved input')
    sources = installation / '_internal' / ARCHIVE
    native = supports_native(installation, base)
    if not native and (not sources.is_file() or sources.is_symlink()):
        raise ValueError('Installed predecessor lacks its frozen application source archive')
    with archive.with_suffix('.json').open('rb') as metadata:
        raw = metadata.read(MAX_DESCRIPTOR + 1)
    if len(raw) > MAX_DESCRIPTOR:
        raise ValueError('Web compatibility metadata exceeds its size limit')
    binding = json.loads(raw)
    version = binding.get('version') if isinstance(binding, dict) else None
    if version_key(version) <= version_key(base_version):
        raise ValueError('Web component must be newer than its installed predecessor')
    if archive.stat().st_size > (MAX_NATIVE if native else MAX_BYTES):
        raise ValueError('Web component exceeds its size limit')
    item = release_file(archive)
    if (type(binding.get('runtime')) is not bool or type(binding.get('schema')) is not int
            or binding != release_binding(version, base, item, runtime=binding['runtime'], platform='windows')):
        raise ValueError('Web metadata does not match the installed predecessor and archive')

    with TemporaryDirectory(prefix='decklab-predecessor-') as temporary:
        scratch = Path(temporary)
        environ = {key: value for key, value in os.environ.items()
                   if not key.startswith(('DECKLAB_', 'SERIALD_'))}
        environ.update(DECKLAB_BASE=str(scratch / 'data'), DECKLAB_STATIC=str(sources.parent))
        if native:
            image = installation / 'decklab.exe'
            if image.is_symlink() or release_file(image)['sha256'] != base['collector_build_id']:
                raise ValueError('Installed predecessor executable changed before staging')
            command = [str(image), 'update-web', '--verify-archive', str(archive), '--sha256', item['sha256'],
                       '--installation', str(installation)]
        else:
            if binding['runtime'] and version_key(version) > LAST_PYTHON:
                raise ValueError('The Windows predecessor cannot run native Web code. Upgrade the station first.')
            source_root = scratch / 'sources'
            # The frozen route list reads the bundled noVNC inventory relative to
            # __file__. Recreate that layout so it includes those routes as installed.
            with ZipFile(sources) as bundle:
                entries = bundle.infolist()
                if (len(entries) > MAX_FILES or sum(entry.file_size for entry in entries) > MAX_BYTES
                        or len({entry.filename for entry in entries}) != len(entries)):
                    raise ValueError('Installed application source archive exceeds its file limits')
                bundle.extractall(source_root)
            manifest = source_root / NOVNC_MANIFEST
            manifest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(sources.parent / NOVNC_MANIFEST, manifest)
            command = [sys.executable, '-I', '-B', '-X', 'utf8', '-c', STAGE, str(source_root), str(installation),
                       str(archive), item['sha256'], version, temporary]
        result = subprocess.run(command, cwd=scratch, env=environ, capture_output=True, text=True,
                                encoding='utf-8', errors='replace', timeout=60)
        if result.returncode:
            detail = result.stderr.splitlines()
            reason = detail[-1] if detail else f'exit status {result.returncode}'
            raise ValueError(f'Installed predecessor refused to stage the Web component: {reason}')
        observed = json.loads(result.stdout)
    expected = {'base': base, 'version': version, 'sha256': item['sha256'], 'runtime': binding['runtime']}
    if (not isinstance(observed, dict) or any(observed.get(key) != value for key, value in expected.items())
            or type(observed.get('required_browser_files')) is not int or observed['required_browser_files'] < 1):
        raise ValueError('Installed predecessor returned inconsistent staging evidence')
    if native:
        return {**observed, 'predecessor_binary_sha256': base['collector_build_id'], 'scope': 'staging'}
    return {**observed, 'predecessor_sources_sha256': release_file(sources)['sha256'], 'scope': 'staging'}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('installation', type=Path)
    parser.add_argument('archive', type=Path)
    parser.add_argument('--base-version', required=True)
    parser.add_argument('--edition', choices=('community', 'internal'), default='community')
    args = parser.parse_args(argv)
    try:
        print(json.dumps(verify(args.installation, args.archive, args.base_version, args.edition), indent=2))
    except (BadZipFile, OSError, ValueError, subprocess.TimeoutExpired) as error:
        parser.exit(1, str(error) + '\n')


if __name__ == '__main__':
    main()
