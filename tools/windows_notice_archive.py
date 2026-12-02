"""Build a standard ZIP of Windows native source notices and verify its logical paths."""
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import zipfile


ARCHIVE = 'native-source.zip'
INDEX = 'native-source-index.html'
TEMPLATE = Path(__file__).with_name('windows_notice_index.html')
HOST = 'native-source/inventory.json'
DESKTOP = 'native-source/desktop/inventory.json'
# The pinned upstream file set contains only ASCII paths.
SAFE_PATH = re.compile(r'native-source/(?:[a-zA-Z0-9_.+-]+/)*[a-zA-Z0-9_.+-]+\Z')


def checksum(data):
    return hashlib.sha256(data).hexdigest()


def regular(root, name):
    path = root / name
    if not path.is_file() or not path.resolve().is_relative_to(root.resolve()):
        raise ValueError('missing or redirected notice: ' + name)
    for candidate in (path, *path.parents):
        if candidate.is_symlink() or getattr(candidate, 'is_junction', lambda: False)():
            raise ValueError('redirected notice: ' + name)
        if candidate == root:
            return path
    raise ValueError('invalid notice root')


def expected_files(rows):
    names = {}
    for row in rows:
        name, digest = row['file'], row['sha256']
        if (not SAFE_PATH.fullmatch(name) or any(p in ('.', '..') for p in name.split('/'))
                or not re.fullmatch(r'[a-f0-9]{64}', digest) or name in names):
            raise ValueError('invalid or duplicate native notice entry')
        names[name] = digest
    if len(names) != len({name.casefold() for name in names}):
        raise ValueError('ambiguous native notice entry')
    return names


def index_bytes(archive_hash, size, members):
    table = json.dumps({'sha256': archive_hash, 'size': size, 'files': members}, separators=(',', ':'))
    return TEMPLATE.read_bytes().replace(b'__DECKLAB_NOTICE_TABLE__', table.encode('ascii'))


def inspect_zip(root, rows, pins):
    """Read each original member inside one open ZIP; retain only its two catalogs."""
    expected = expected_files(rows)
    archive_path = regular(root, ARCHIVE)
    data_hash = checksum(archive_path.read_bytes())
    catalogs, members = {}, []
    try:
        with zipfile.ZipFile(archive_path) as archive:
            entries = archive.infolist()
            if [entry.filename for entry in entries] != sorted(expected):
                raise ValueError('unexpected, missing, duplicated or unordered native notice ZIP member')
            for entry in entries:
                name = entry.filename
                # Our fixed ZipInfo writes a 30-byte header, ASCII path, then data.
                # Regenerating the index binds every offset to the expected archive.
                if (entry.orig_filename != name or entry.flag_bits or entry.extra
                        or entry.compress_type != zipfile.ZIP_STORED
                        or entry.external_attr != (0o100644 << 16)):
                    raise ValueError('unexpected native notice ZIP encoding: ' + name)
                data = archive.read(entry)
                if checksum(data) != expected[name]:
                    raise ValueError('native notice ZIP member checksum mismatch: ' + name)
                archive.fp.seek(entry.header_offset + 26)
                if archive.fp.read(4) != len(name).to_bytes(2, 'little') + b'\0\0':
                    raise ValueError('unexpected native notice ZIP local header: ' + name)
                offset = entry.header_offset + 30 + len(name)
                members.append([name, offset, len(data), expected[name]])
                if name in pins:
                    if expected[name] != pins[name]:
                        raise ValueError('native notice catalog checksum mismatch: ' + name)
                    catalogs[name] = json.loads(data)
    except (zipfile.BadZipFile, RuntimeError) as error:
        raise ValueError('unreadable native notice ZIP') from error
    if HOST not in catalogs:
        raise ValueError('missing reviewed native notice catalog')
    from_catalogs = {}
    for name, catalog in catalogs.items():
        prefix = str(PurePosixPath(name).parent) + '/'
        from_catalogs[name] = pins[name]
        for suffix, digest in catalog['files'].items():
            member = prefix + suffix
            if member in from_catalogs:
                raise ValueError('overlapping native notice catalogs')
            from_catalogs[member] = digest
    if from_catalogs != expected:
        raise ValueError('native notice ZIP membership differs from pinned catalogs')
    rendered = index_bytes(data_hash, archive_path.stat().st_size, members)
    descriptor = {'schema': 1, 'file': ARCHIVE, 'sha256': data_hash, 'index': INDEX,
                  'index_sha256': checksum(rendered), 'members': len(members)}
    return descriptor, rendered, catalogs


def build(root, rows, pins):
    """Called only on the collector's unpublished temporary directory."""
    root = Path(root)
    expected = expected_files(rows)
    source = root / 'native-source'
    if (root / INDEX).exists():
        raise ValueError('native notice index already exists')
    actual = {p.relative_to(root).as_posix() for p in source.rglob('*') if not p.is_dir()}
    if set(expected) != actual:
        raise ValueError('unlisted or missing native source notices')
    with zipfile.ZipFile(root / ARCHIVE, 'x') as archive:
        for name, digest in sorted(expected.items()):
            data = regular(root, name).read_bytes()
            if checksum(data) != digest:
                raise ValueError('native notice changed during packing: ' + name)
            member = zipfile.ZipInfo(name)
            member.create_system = 3
            member.external_attr = 0o100644 << 16
            archive.writestr(member, data)
    descriptor, rendered, _ = inspect_zip(root, rows, pins)
    (root / INDEX).write_bytes(rendered)
    # Unlink only reviewed files. Unexpected directories cause rmdir to fail closed.
    for name in expected:
        (root / name).unlink()
    for directory in sorted((p for p in source.rglob('*') if p.is_dir()), reverse=True):
        directory.rmdir()
    source.rmdir()
    return descriptor


def verify(root, rows, pins, descriptor):
    verified, rendered, catalogs = inspect_zip(root, rows, pins)
    if verified != descriptor or regular(root, INDEX).read_bytes() != rendered:
        raise ValueError('native notice ZIP descriptor or offline index changed')
    return catalogs
