"""Keep Cryptodome modules in the executable and their original sources in an offline ZIP."""
import argparse
import base64
import csv
import hashlib
import json
from pathlib import Path, PurePosixPath
from tempfile import NamedTemporaryFile
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo


ARCHIVE = 'pycryptodomex-sources.zip'


def wheel_files(directory):
    records = list(directory.glob('pycryptodomex-*.dist-info/RECORD'))
    if len(records) != 1:
        raise ValueError('Expected one bundled PyCryptodomex wheel RECORD')
    files = {}
    with records[0].open(encoding='utf-8', newline='') as source:
        for name, digest, size in csv.reader(source):
            if not name.startswith('Cryptodome/'):
                continue
            path = PurePosixPath(name)
            if (path.as_posix() != name or '..' in path.parts or '\\' in name or ':' in name
                    or name in files):
                raise ValueError('Invalid Cryptodome wheel member: ' + name)
            if path.suffix == '.pyc' and not digest and not size:
                continue  # pip may record local bytecode caches, which are not shipped.
            if not digest.startswith('sha256=') or not size.isdecimal():
                raise ValueError('Missing Cryptodome wheel checksum: ' + name)
            files[name] = (digest, int(size))
    sources = sorted(n for n in files if n.endswith(('.py', '.pyi')))
    natives = sorted(n for n in files if n.endswith(('.pyd', '.so')))
    if not sources or not natives or 'Cryptodome/py.typed' not in files:
        raise ValueError('Incomplete Cryptodome wheel inventory')
    return files, sources, natives


def check_bytes(name, data, expected):
    digest = base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b'=').decode('ascii')
    if expected != ('sha256=' + digest, len(data)):
        raise ValueError('Bundled Cryptodome file differs from its wheel RECORD: ' + name)


def check_code(archive, name, data):
    module = name[:-3].replace('/', '.').removesuffix('.__init__')
    if module not in archive.toc:
        raise ValueError('Missing Cryptodome PYZ module: ' + module)
    code = archive.extract(module)
    if (code.co_filename.replace('\\', '/') != name or
            code != compile(data, code.co_filename, 'exec', dont_inherit=True, optimize=0)):
        raise ValueError('Cryptodome PYZ code differs from its source: ' + name)


def package(bundle, *, pack=False, executable=None):
    from PyInstaller.archive.readers import CArchiveReader

    directory = bundle / '_internal'
    archive_path = directory / ARCHIVE
    if archive_path.is_symlink():
        raise ValueError('Redirected Cryptodome source archive')
    files, sources, natives = wheel_files(directory)
    frozen = CArchiveReader(str(executable or bundle / 'decklab.exe'))
    archives = [name for name, entry in frozen.toc.items() if entry[-1] == 'z']
    if len(archives) != 1:
        raise ValueError('Expected one embedded PyInstaller PYZ')
    pyz = frozen.open_embedded_archive(archives[0])
    loose = set()
    for path in (directory / 'Cryptodome').rglob('*'):
        if path.is_symlink():
            raise ValueError('Redirected Cryptodome wheel member: ' + str(path))
        if path.is_file():
            loose.add(path.relative_to(directory).as_posix())
    physical = files.keys() - set(sources)
    if not physical <= loose <= files.keys() or (not pack and loose != physical):
        raise ValueError('Installed loose Cryptodome membership differs from the wheel layout')
    for name in sorted(loose):
        check_bytes(name, (directory / name).read_bytes(), files[name])

    # Publish the complete, checked archive before retiring any old build file.
    # On a retry a partially retired build is recovered from the existing ZIP.
    temporary = None
    try:
        if pack and not archive_path.exists():
            if loose != files.keys():
                raise ValueError('Cannot pack an incomplete loose Cryptodome tree')
            with NamedTemporaryFile(dir=directory, delete=False) as tmp:
                temporary = Path(tmp.name)
            with ZipFile(temporary, 'w') as archive:
                for name in sources:
                    member = ZipInfo(name)
                    member.create_system = 3
                    member.external_attr = 0o100644 << 16
                    archive.writestr(member, (directory / name).read_bytes(),
                                     compress_type=ZIP_DEFLATED, compresslevel=6)
        with ZipFile(temporary or archive_path) as archive:
            if archive.namelist() != sources:
                raise ValueError('Cryptodome source archive differs from the wheel inventory')
            for name in sources:
                data = archive.read(name)
                check_bytes(name, data, files[name])
                if name.endswith('.py'):
                    check_code(pyz, name, data)
        if temporary:
            temporary.replace(archive_path)
            temporary = None
        if pack:
            for name in sorted(loose - physical):
                (directory / name).unlink()
    finally:
        if temporary:
            temporary.unlink(missing_ok=True)
    return dict(cryptodome_source_archive_sha256=hashlib.sha256(archive_path.read_bytes()).hexdigest(),
                cryptodome_source_archive_bytes=archive_path.stat().st_size,
                cryptodome_pyz_modules=sum(n.endswith('.py') for n in sources),
                cryptodome_type_stubs=sum(n.endswith('.pyi') for n in sources),
                cryptodome_native_files=len(natives), cryptodome_wheel_files=len(files))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=('pack', 'verify'))
    parser.add_argument('bundle', type=Path)
    parser.add_argument('--executable', type=Path)
    args = parser.parse_args()
    print(json.dumps(package(args.bundle, pack=args.action == 'pack', executable=args.executable), indent=2))
