"""Retain the sources of the Windows application's frozen modules for offline inspection."""
import hashlib
from pathlib import Path
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

ARCHIVE = 'decklab-app-sources.zip'
INSTALLED_SOURCE_ROWS_SCHEMA = 1
ENTRY_MODULES = ('decklab_windows', 'decklab_demo', 'decklab_mcp', 'decklabctl')
# These files are also read as data: one HTTP download, four board-side programs, a PTY helper.
DISK_SOURCES = frozenset(('decklabctl.py', 'decklab_core/board_case_target.py',
                          'decklab_core/desktop_lxqt_target.py', 'decklab_core/desktop_gnome_target.py',
                          'decklab_core/onie_target.py', 'decklab_core/ssh_pty.py'))


def application_names(root):
    names = [name + '.py' for name in ENTRY_MODULES]
    names.extend(p.relative_to(root).as_posix() for p in (root / 'decklab_core').rglob('*.py'))
    return sorted(names)


def stage_archive(root, directory):
    with ZipFile(directory / ARCHIVE, 'w') as archive:
        for name in application_names(root):
            entry = ZipInfo(name)
            entry.create_system = 3
            entry.external_attr = 0o100644 << 16
            archive.writestr(entry, (root / name).read_bytes(), compress_type=ZIP_DEFLATED, compresslevel=6)


def check_archive(root, host, directory):
    from PyInstaller.archive.readers import CArchiveReader

    pkg = CArchiveReader(str(host))
    pyz_names = [name for name, entry in pkg.toc.items() if entry[-1] == 'z']
    if len(pyz_names) != 1:
        raise ValueError('Expected one embedded PyInstaller PYZ')
    pyz = pkg.open_embedded_archive(pyz_names[0])
    names = application_names(root)
    archive_path = directory / ARCHIVE
    source_digest = hashlib.sha256()
    sources = {}
    with ZipFile(archive_path) as archive:
        if archive.namelist() != names:
            raise ValueError('Installed application source archive has different members')
        for name in names:
            data = archive.read(name)
            digest = hashlib.sha256(data)
            source_digest.update(name.encode('utf-8') + b'\0' + digest.digest())
            if (root / name).read_bytes() != data:
                raise ValueError('Installed application source differs: ' + name)
            module = name[:-3].replace('/', '.').removesuffix('.__init__')
            code = pyz.extract(module)
            if (code.co_filename.replace('\\', '/') != name
                    or code != compile(data, code.co_filename, 'exec', dont_inherit=True, optimize=0)):
                raise ValueError('Executable PYZ differs from the installed source archive: ' + name)
            original_path = directory / name
            if name in DISK_SOURCES:
                if original_path.read_bytes() != data:
                    raise ValueError('Installed filesystem script differs: ' + name)
            elif original_path.exists():
                raise ValueError('Obsolete loose application module: ' + name)
            sources[name] = digest.hexdigest()
        adb = hashlib.sha256(archive.read('decklab_core/adb_protocol.py')).hexdigest()
    return {'application_source_archive_sha256': hashlib.sha256(archive_path.read_bytes()).hexdigest(),
            'application_sources_sha256': source_digest.hexdigest(),
            'application_source_files': sources,
            'application_pyz_modules': len(names), 'adb_protocol_sha256': adb}
