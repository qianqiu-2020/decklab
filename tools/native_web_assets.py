"""Build and review native Web payloads without executing a candidate binary."""
from functools import lru_cache
import hashlib
import json
from pathlib import Path
import stat
from tempfile import TemporaryDirectory
from zipfile import ZIP_DEFLATED, ZIP_STORED

from decklab_core.updates import version_key
from decklab_core.web_assets import MANIFEST, MAX_BYTES, MAX_FILES, MAX_MANIFEST
from tools.build_native_gateway import build as build_gateway, gateway_source_inputs


LAST_PYTHON = (1, 19, 185)
MAX_NATIVE = 256 * 1024 * 1024
NOTICES = 'web-runtime/third-party/mcp-gateway'


class WebSources(dict):
    """Public browser hashes plus a separate source pin for executable verification."""
    native_gateway = None


def supports_native(installation, base):
    record = Path(installation) / 'installation.json'
    if version_key(base['station_version']) <= LAST_PYTHON or not record.is_file() or record.is_symlink():
        return False
    info = json.loads(record.read_text(encoding='utf-8-sig'))
    return isinstance(info, dict) and info.get('web_runtime') == 'go-v1'


def executable_name(platform):
    if platform not in ('linux', 'windows'):
        raise ValueError('Unsupported Web component target')
    return 'web-runtime/decklab-web' + ('.exe' if platform == 'windows' else '')


def native_payload(directory, platform):
    """The standard builder verifies linked modules, target, notices and current sources."""
    binary = executable_name(platform)
    root = Path(directory)
    notices = root / NOTICES
    build_gateway(platform + '-amd64', root / binary, notices, station_registry=True)
    files = {binary: root / binary}
    files.update({path.relative_to(root).as_posix(): path for path in notices.rglob('*') if path.is_file()})
    return files


def _digest(stream):
    result = hashlib.sha256()
    for block in iter(lambda: stream.read(1024 * 1024), b''):
        result.update(block)
    return result.hexdigest()


@lru_cache(maxsize=4)
def _rebuilt(platform, source):
    # Share the reviewed artifact hashes across both editions. Rebuild instead
    # of trusting a source fingerprint embedded by the candidate itself.
    with TemporaryDirectory(prefix='decklab-web-review-') as directory:
        files = native_payload(directory, platform)
        inventory = json.loads(files[NOTICES + '/inventory.json'].read_text(encoding='utf-8'))
        if inventory['source']['sha256'] != source:
            raise ValueError('Web runtime sources changed during review')
        result = {}
        for name, path in files.items():
            with path.open('rb') as stream:
                result[name] = _digest(stream)
        return result


def _unique(fields):
    result = dict(fields)
    if len(result) != len(fields):
        raise ValueError('Repeated Web manifest field')
    return result


def inspect_native(bundle, version, edition, platform, required, station, source_digests, checkout):
    entries = bundle.infolist()
    names = {item.filename for item in entries}
    executable = executable_name(platform)
    if (MANIFEST not in names or executable not in names or len(entries) != len(names) or len(entries) > MAX_FILES
            or len({name.casefold() for name in names}) != len(names)
            or bundle.getinfo(MANIFEST).file_size > MAX_MANIFEST - 128
            or sum(item.file_size for item in entries) > MAX_NATIVE
            or sum(item.file_size for item in entries if item.filename != executable) > MAX_BYTES
            or any(stat.S_IFMT(item.external_attr >> 16) not in (0, stat.S_IFREG) or item.flag_bits & 1
                   or item.compress_type not in (ZIP_STORED, ZIP_DEFLATED) for item in entries)):
        raise ValueError('Invalid native Web component inventory')
    manifest = json.loads(bundle.read(MANIFEST), object_pairs_hook=_unique)
    if not isinstance(manifest, dict) or type(manifest.get('schema')) is not int:
        raise ValueError('Invalid native Web component manifest')
    base = {name: manifest.get(name) for name in ('station_version', 'collector_build_id', 'agent_build_id')}
    base['edition'] = edition
    if (edition not in ('internal', 'community') or station is not None and station != base
            or version_key(base['station_version']) <= LAST_PYTHON
            or version_key(version) < version_key(base['station_version'])
            or any(not isinstance(value, str) or len(value) != 64 or set(value) - set('0123456789abcdef')
                   for value in (base['collector_build_id'], base['agent_build_id']))
            or platform == 'windows' and base['collector_build_id'] != base['agent_build_id']):
        raise ValueError('Native Web runtime is incompatible with the predecessor station')
    files = manifest.get('files')
    if (not isinstance(files, dict) or set(files) != names - {MANIFEST}
            or manifest != dict(schema=1, component=platform + '-web-assets', version=version, files=files, **base)
            or not required.issubset(files) or any(name != executable and not name.startswith(NOTICES + '/')
                                                   for name in files.keys() - required)):
        raise ValueError('Unexpected native Web component files or binding')
    source = gateway_source_inputs(station_registry=True)['sha256']
    if source_digests is not None and getattr(source_digests, 'native_gateway', None) != source:
        raise ValueError('Web service differs from the pinned public Go sources')
    rebuilt = _rebuilt(platform, source)
    if files.keys() - required != rebuilt.keys():
        raise ValueError('Web service notices differ from the verified Go build')
    for name, digest in files.items():
        if name in rebuilt:
            expected = rebuilt[name]
        elif source_digests is not None:
            expected = source_digests.get(name)
        else:
            with (checkout / name).open('rb') as reviewed:
                expected = _digest(reviewed)
        with bundle.open(name) as payload:
            if not expected or digest != expected or _digest(payload) != expected:
                raise ValueError('Web component differs from reviewed source or executable: ' + name)
    return manifest
