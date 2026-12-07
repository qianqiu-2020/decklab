"""Build and verify Ubuntu Jammy amd64 offline APT dependencies."""

import gzip
import hashlib
import io
import json
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import tarfile
import tempfile
from urllib.parse import unquote, urlsplit


MANIFEST = 'manifest.json'
VERSIONS = 'package-versions.txt'
BASELINE_STATUS = 'apt-baseline.status'
BASELINE = {
    'image': 'sha256:e8df6c74f650ad385efe2e20103eca9b0ad50690fb3c63d49fa00762412bbf55',
    'status_sha256': '0f5249dcd615988eca48f1f01f3db7c87546d3bb26d3c5a13f15717857664488',
}
PLATFORM = 'ubuntu-jammy-amd64'
DOCKER_BASE = 'https://download.docker.com/linux/ubuntu'
UBUNTU_BASE = 'https://archive.ubuntu.com/ubuntu'
UBUNTU_SECURITY_BASE = 'https://security.ubuntu.com/ubuntu'
DOCKER_KEYRING = 'keyrings/docker-archive-keyring.gpg'
UBUNTU_KEYRING = 'keyrings/ubuntu-archive-keyring.gpg'
KEYRINGS = {
    DOCKER_KEYRING: ('docker-keyring.gpg', '9DC858229FC7DD38854AE2D88D81803C0EBFCD88',
                     'a09e26b72228e330d55bf134b8eaca57365ef44bf70b8e27c5f55ea87a8b05e2'),
    UBUNTU_KEYRING: ('ubuntu-archive-keyring.gpg', 'F6ECB3762474EDA9D21B7022871920D1991BC93C',
                     '1a4dd63e5c76728960a2edddae22e2e0fc53df8e8b87806deb971030ac704eb0'),
}
ENGINE_PACKAGES = frozenset(('containerd.io', 'docker-ce', 'docker-ce-cli'))
PACKAGE_FIELDS = ('package', 'version', 'architecture', 'filename', 'index', 'upstream_path', 'sha256', 'bytes')
SHA256 = re.compile(r'[a-f0-9]{64}')
PACKAGE = re.compile(r'[a-z0-9][a-z0-9+.-]+')
VERSION = re.compile(r'[0-9A-Za-z][0-9A-Za-z:~+.-]*')
PATH = re.compile(r'[A-Za-z0-9][A-Za-z0-9/%_~+.-]*')
MAX_MANIFEST = 256 * 1024
MAX_METADATA = 2 * 1024 * 1024
MAX_PACKAGE = 128 * 1024 * 1024
MAX_TOTAL = 512 * 1024 * 1024


def _source(base, suite, keyring, components):
    root = 'indices/' + base.removeprefix('https://') + '/dists/' + suite
    return {'base': base, 'suite': suite, 'inrelease': root + '/InRelease', 'keyring': keyring,
            'indices': [f'{root}/{component}/binary-amd64/Packages' for component in components]}


SOURCES = (
    _source(DOCKER_BASE, 'jammy', DOCKER_KEYRING, ('stable',)),
    _source(UBUNTU_BASE, 'jammy', UBUNTU_KEYRING, ('main', 'universe')),
    _source(UBUNTU_BASE, 'jammy-updates', UBUNTU_KEYRING, ('main', 'universe')),
    _source(UBUNTU_SECURITY_BASE, 'jammy-security', UBUNTU_KEYRING, ('main', 'universe')),
)


def _unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f'duplicate offline manifest key: {key}')
        result[key] = value
    return result


def _json(data):
    return json.loads(data.decode('utf-8'), object_pairs_hook=_unique_object)


def _digest(path):
    digest = hashlib.sha256()
    size = 0
    with path.open('rb') as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b''):
            digest.update(chunk)
            size += len(chunk)
    return digest.hexdigest(), size


def _matches(value, pattern):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def _relative_path(value):
    return (_matches(value, PATH) and value == PurePosixPath(value).as_posix()
            and '..' not in PurePosixPath(value).parts)


def _deb_filename(row):
    version = row['version'].replace(':', '%3a')
    return f"{row['package']}_{version}_{row['architecture']}.deb"


def _versions(rows):
    return ''.join(f"{row['package']}={row['version']}\n" for row in rows).encode('ascii')


def _manifest(rows, sources=SOURCES):
    return {'schema': 1, 'platform': PLATFORM, 'sources': list(sources), 'baseline': BASELINE,
            'packages': sorted(rows, key=lambda row: row['package'])}


def _index_path(source, index):
    return index.removeprefix(source['inrelease'].removesuffix('InRelease'))


def _metadata_limits(sources=SOURCES):
    limits = {MANIFEST: MAX_MANIFEST, VERSIONS: MAX_METADATA, BASELINE_STATUS: MAX_METADATA}
    for source in sources:
        limits[source['keyring']] = MAX_METADATA
        limits[source['inrelease']] = MAX_METADATA
        limits.update({index: MAX_PACKAGE for index in source['indices']})
    return limits


def _validate_manifest(document):
    if (not isinstance(document, dict) or
            set(document) != {'schema', 'platform', 'sources', 'baseline', 'packages'} or
            type(document['schema']) is not int or document['schema'] != 1 or document['platform'] != PLATFORM or
            document['sources'] not in (list(SOURCES), list(SOURCES[1:])) or document['baseline'] != BASELINE):
        raise ValueError('invalid Ubuntu offline APT manifest')
    rows = document['packages']
    if not isinstance(rows, list) or not 1 <= len(rows) <= 512:
        raise ValueError('invalid Ubuntu offline package list')
    indices = {index for source in document['sources'] for index in source['indices']}
    docker_indices = set(SOURCES[0]['indices'])
    seen = {}
    for row in rows:
        if (not isinstance(row, dict) or set(row) != set(PACKAGE_FIELDS) or
                not _matches(row['package'], PACKAGE) or not _matches(row['version'], VERSION) or
                row['architecture'] not in ('amd64', 'all') or row['filename'] != _deb_filename(row) or
                not isinstance(row['index'], str) or row['index'] not in indices or
                not _relative_path(row['upstream_path']) or not row['upstream_path'].endswith('.deb') or
                not _matches(row['sha256'], SHA256) or type(row['bytes']) is not int or
                not 0 < row['bytes'] <= MAX_PACKAGE):
            raise ValueError('invalid Ubuntu offline package record')
        if row['package'] in seen:
            raise ValueError('duplicate Ubuntu offline package')
        if (row['package'] in ENGINE_PACKAGES) != (row['index'] in docker_indices):
            raise ValueError('unexpected Docker package source')
        seen[row['package']] = row
    if list(seen) != sorted(seen) or (len(document['sources']) == len(SOURCES) and not ENGINE_PACKAGES <= set(seen)):
        raise ValueError('incomplete or unsorted Ubuntu offline package list')


def _regular(parent, basename):
    if not _relative_path(basename) or '/' in basename:
        raise ValueError('invalid staged Ubuntu offline filename')
    path = parent / basename
    if path.is_symlink() or not path.is_file():
        raise ValueError('missing regular staged Ubuntu offline file')
    return path


def _control_rows(text, fields):
    row = {}
    for line in text:
        if not line.strip():
            if row:
                yield row
                row = {}
        elif not line[0].isspace():
            key, sep, value = line.partition(':')
            if sep and key in fields:
                if key in row:
                    raise ValueError(f'duplicate signed APT field: {key}')
                row[key] = value.strip()
    if row:
        yield row


def _verify_release(path, keyring, origin, suite, home):
    _, fingerprint, key_hash = KEYRINGS[keyring[0]]
    if _digest(keyring[1])[0] != key_hash:
        raise ValueError('unexpected Ubuntu offline archive keyring')
    result = subprocess.run(['gpgv', '--homedir', str(home.absolute()), '--keyring', str(keyring[1].absolute()),
                             '--status-fd', '2', '--output', '-', str(path.absolute())],
                            capture_output=True, check=False, timeout=30)
    signatures = [line.split() for line in result.stderr.decode('utf-8', errors='replace').splitlines()
                  if line.startswith('[GNUPG:] VALIDSIG ')]
    if result.returncode != 0 or len(signatures) != 1 or signatures[0][-1] != fingerprint:
        raise ValueError('Ubuntu offline Release signature is not from the expected archive key')
    payload = result.stdout.decode('utf-8')
    fields, = _control_rows(payload.splitlines(), ('Origin', 'Suite', 'Architectures'))
    if fields.get('Origin') != origin or fields.get('Suite') != suite or 'amd64' not in fields.get('Architectures', '').split():
        raise ValueError('unexpected Ubuntu offline Release origin, suite or architecture')
    matches = re.findall(r'^SHA256:\n((?:[ \t]+[^\n]*\n)+)', payload, re.MULTILINE)
    if len(matches) != 1:
        raise ValueError('missing or duplicated SHA256 in signed Release')
    hashes = {}
    for line in matches[0].splitlines():
        digest, size, name = line.split()
        if name in hashes or not _matches(digest, SHA256):
            raise ValueError('invalid or duplicated digest in signed Release')
        hashes[name] = (digest, int(size))
    return hashes


def _signed_records(paths, home, source, requests):
    origin = 'Docker' if source['base'] == DOCKER_BASE else 'Ubuntu'
    keyring = source['keyring']
    hashes = _verify_release(paths[source['inrelease']], (keyring, paths[keyring]), origin, source['suite'], home)
    records = {}
    for index in source['indices']:
        if _digest(paths[index]) != hashes.get(_index_path(source, index)):
            raise ValueError(f'Ubuntu offline index does not match signed Release: {index}')
        names = requests.get(index, set())
        with paths[index].open(encoding='utf-8') as rows:
            for row in _control_rows(rows, ('Filename', 'Package', 'Version', 'Architecture', 'SHA256', 'Size')):
                name = row.get('Filename')
                if name not in names:
                    continue
                key = index, name
                if key in records:
                    raise ValueError(f'duplicate package entry in signed APT index: {name}')
                records[key] = row
    return records


def _records(paths, home, rows, sources):
    requests = {}
    for row in rows:
        requests.setdefault(row['index'], set()).add(row['upstream_path'])
    records = {}
    for source in sources:
        records.update(_signed_records(paths, home, source, requests))
    return records


def _verify_packages(paths, rows, records):
    for row in rows:
        member = 'packages/' + row['filename']
        upstream = records.get((row['index'], row['upstream_path']), {})
        expected = (row['package'], row['version'], row['architecture'], row['sha256'], str(row['bytes']))
        proof = tuple(upstream.get(field) for field in ('Package', 'Version', 'Architecture', 'SHA256', 'Size'))
        if proof != expected or _digest(paths[member]) != (row['sha256'], row['bytes']):
            raise ValueError(f'Ubuntu offline package does not match signed index: {row["filename"]}')
        control = subprocess.run(['dpkg-deb', '-f', str(paths[member].absolute()), 'Package', 'Version', 'Architecture'],
                                 capture_output=True, check=False, timeout=30)
        fields = ('Package', 'Version', 'Architecture')
        values = list(_control_rows(control.stdout.decode('utf-8').splitlines(), fields))
        if control.returncode or len(values) != 1 or tuple(values[0].get(k) for k in fields) != expected[:3]:
            raise ValueError(f'Ubuntu offline Debian control does not match: {row["filename"]}')


def _verify(paths, document, home):
    if _digest(paths[BASELINE_STATUS])[0] != BASELINE['status_sha256']:
        raise ValueError('Ubuntu offline APT baseline status changed')
    rows = document['packages']
    _verify_packages(paths, rows, _records(paths, home, rows, document['sources']))


def _staged(staging, sources=SOURCES):
    indices = staging / 'indices'
    deps = staging / 'packages'
    if any(path.is_symlink() or not path.is_dir() for path in (staging, indices, deps)):
        raise ValueError('missing Ubuntu offline staging directories')
    paths = {name: _regular(indices, KEYRINGS[name][0]) for name in {source['keyring'] for source in sources}}
    paths[BASELINE_STATUS] = _regular(staging, 'stock-dpkg-status')
    releases = _json(_regular(staging, 'signed-index-receipt.json').read_bytes())
    staged_index_names = {}
    stage_sources = {}
    if not isinstance(releases, list):
        raise ValueError('invalid staged Ubuntu offline signed index receipt')
    for release in releases:
        components = release['packages']
        source = next((src for src in sources if src['suite'] == release['suite']
                       and set(components) == {_index_path(src, name) for name in src['indices']}), None)
        if source is None or source['inrelease'] in stage_sources:
            raise ValueError('invalid or duplicate staged Ubuntu offline index')
        stage_sources[source['inrelease']] = True
        paths[source['inrelease']] = _regular(indices, release['inrelease_input'])
        for member in source['indices']:
            name = components[_index_path(source, member)]['filename']
            if name in staged_index_names:
                raise ValueError('duplicate staged Ubuntu offline index filename')
            paths[member] = _regular(indices, name)
            staged_index_names[name] = member
    if len(stage_sources) != len(sources):
        raise ValueError('missing staged Ubuntu offline signed indexes')
    rows = []
    for record in _json(_regular(staging, 'apt-package-receipt.json').read_bytes()):
        # The acquisition URL is used only to recover the signed relative package name.
        # The receipt, mirror address and provenance comments never enter the archive.
        url = urlsplit(record['url'])
        upstream_path = unquote(url.path).lstrip('/')
        vendor_path = 'linux/ubuntu/'
        mirror_path = '/pool/'
        if upstream_path.startswith(vendor_path):
            upstream_path = upstream_path.removeprefix(vendor_path)
        elif mirror_path in upstream_path:
            upstream_path = 'pool/' + upstream_path.split(mirror_path, 1)[1]
        row = {field: record[field] for field in PACKAGE_FIELDS if field not in ('index', 'upstream_path')}
        row['index'] = staged_index_names[record['signed_index']]
        row['upstream_path'] = upstream_path
        paths['packages/' + row['filename']] = _regular(deps, row['filename'])
        rows.append(row)
    document = _manifest(rows, sources)
    _validate_manifest(document)
    staged_versions = _regular(staging, 'upstream-package-versions.txt').read_text(encoding='ascii').splitlines()
    if sorted(staged_versions) != sorted(_versions(document['packages']).decode('ascii').splitlines()):
        raise ValueError('staged Ubuntu offline package versions do not match the receipt')
    return paths, document


def _tar_info(name, size):
    info = tarfile.TarInfo(name)
    info.size = size
    info.mode = 0o644
    return info


def build_dependencies(staging: Path, output: Path, *, include_engine=True) -> dict:
    """Verify staged provenance and atomically write the deterministic dependency archive."""
    sources = SOURCES if include_engine else SOURCES[1:]
    paths, document = _staged(staging, sources)
    metadata = {MANIFEST: (json.dumps(document, sort_keys=True, indent=2) + '\n').encode(),
                VERSIONS: _versions(document['packages'])}
    sizes = {name: path.stat().st_size for name, path in paths.items()}
    sizes.update({name: len(payload) for name, payload in metadata.items()})
    limits = _metadata_limits(sources)
    limits.update({'packages/' + row['filename']: row['bytes'] for row in document['packages']})
    if (sum(sizes.values()) > MAX_TOTAL or
            any(not 0 < size <= limits[name] for name, size in sizes.items())):
        raise ValueError('invalid Ubuntu offline archive input size')
    names = [MANIFEST, VERSIONS, *sorted(paths)]
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(dir=output.parent, prefix='.ubuntu-offline-', delete=False) as handle:
            temporary = Path(handle.name)
            with gzip.GzipFile(filename='', mode='wb', fileobj=handle, mtime=0, compresslevel=6) as compressed:
                with tarfile.open(fileobj=compressed, mode='w|', format=tarfile.USTAR_FORMAT) as archive:
                    for name in names:
                        if name in metadata:
                            archive.addfile(_tar_info(name, sizes[name]), io.BytesIO(metadata[name]))
                        else:
                            path = paths[name]
                            with path.open('rb') as content:
                                archive.addfile(_tar_info(name, sizes[name]), content)
        verified = inspect_dependencies(temporary)
        temporary.chmod(0o644)
        temporary.replace(output)
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)
    return verified


def _read_member(handle, member, target=None):
    payload = bytearray()
    remaining = member.size
    while remaining:
        chunk = handle.read(min(remaining, 1024 * 1024))
        if not chunk:
            raise ValueError('truncated Ubuntu offline tar member')
        if target is None:
            payload.extend(chunk)
        else:
            target.write(chunk)
        remaining -= len(chunk)
    padding = -member.size % tarfile.BLOCKSIZE
    if handle.read(padding) != bytes(padding):
        raise ValueError('invalid Ubuntu offline tar padding')
    return bytes(payload)


def _extract_dependency_members(archive, work):
    manifest = None
    seen = {}
    offset = 0
    zero = bytes(tarfile.BLOCKSIZE)
    expected = _metadata_limits()
    with gzip.open(archive, 'rb') as handle:
        while True:
            header = handle.read(tarfile.BLOCKSIZE)
            offset += tarfile.BLOCKSIZE
            if header == zero:
                trailer = -(offset + tarfile.BLOCKSIZE) % tarfile.RECORDSIZE + tarfile.BLOCKSIZE
                if handle.read(trailer) != bytes(trailer) or handle.read(1):
                    raise ValueError('invalid Ubuntu offline tar trailer')
                break
            if len(header) != tarfile.BLOCKSIZE:
                raise ValueError('truncated Ubuntu offline tar header')
            member = tarfile.TarInfo.frombuf(header, 'utf-8', 'strict')
            name = member.name
            if (name not in expected or name in seen or (manifest is None and name != MANIFEST) or
                    member.type != tarfile.REGTYPE or not 0 < member.size <= expected[name] or
                    header != _tar_info(name, member.size).tobuf(tarfile.USTAR_FORMAT)):
                raise ValueError(f'invalid or unexpected Ubuntu offline tar member: {name!r}')
            offset += member.size + (-member.size % tarfile.BLOCKSIZE)
            if offset > MAX_TOTAL:
                raise ValueError('Ubuntu offline dependencies exceed size limit')
            target = work / name
            if name == MANIFEST:
                raw = _read_member(handle, member)
                manifest = _json(raw)
                _validate_manifest(manifest)
                expected = _metadata_limits(manifest['sources'])
                expected.update({'packages/' + row['filename']: row['bytes'] for row in manifest['packages']})
                target.write_bytes(raw)
            else:
                target.parent.mkdir(parents=True, exist_ok=True)
                with target.open('xb') as output:
                    _read_member(handle, member, output)
            seen[name] = target
    if manifest is None or seen.keys() != expected.keys():
        raise ValueError('missing Ubuntu offline dependency members')
    if seen[VERSIONS].read_bytes() != _versions(manifest['packages']):
        raise ValueError('Ubuntu offline package version list differs from the manifest')
    return seen, manifest


def inspect_dependencies(archive: Path, destination: Path | None = None) -> dict:
    """Verify a dependency archive without installing or contacting a repository."""
    if destination is not None and (destination.is_symlink() or
                                    destination.exists() and (not destination.is_dir() or any(destination.iterdir()))):
        raise ValueError('Ubuntu offline extraction destination must be empty and local')
    work = Path(tempfile.mkdtemp(prefix='decklab-apt-verified-', dir=destination.parent if destination else None))
    try:
        try:
            paths, document = _extract_dependency_members(archive, work)
        except (OSError, tarfile.TarError, EOFError) as error:
            raise ValueError('invalid Ubuntu offline dependency archive') from error
        _verify(paths, document, work)
        if destination is not None:
            work.rename(destination)
        return document
    finally:
        shutil.rmtree(work, ignore_errors=True)
