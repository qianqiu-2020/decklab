"""Verify and install a versioned TitanX add-on on a Windows station."""
from contextlib import nullcontext
import hashlib
import json
import os
from pathlib import Path, PureWindowsPath
import re
import stat
from tempfile import TemporaryDirectory
from zipfile import ZipFile


DIRECTORY = 'titanx-component'
BUNDLED_DIRECTORY = 'titanx'
MANIFEST = 'component-manifest.json'
EDGE = 'edge.exe'
CLI = 'shell/usr/libexec/decklab/titanx/case-cli'
SHELL_PREFIXES = ('shell/usr/bin/', 'shell/etc/', 'shell/usr/share/licenses/')
SHELL_FILES = frozenset('shell/usr/bin/' + name for name in
                        ('sh.exe', 'msys-2.0.dll', 'ln.exe', 'tar.exe', 'gzip.exe', 'mktemp.exe', 'base64.exe'))


def archive_name(version):
    from .updates import version_key

    version_key(version)
    return f'decklab-{version}-titanx-windows-amd64.zip'


def package_header(version):
    return {'schema': 1, 'component': 'titanx', 'platform': 'windows-amd64', 'version': version, 'edition': 'internal'}


def validate_files(names):
    names = set(names)
    if not ({EDGE, CLI} | SHELL_FILES) <= names:
        raise ValueError('TitanX 组件缺少 Edge 或 PC Shell 运行文件')
    for name in names:
        if name not in (EDGE, CLI) and not name.startswith(SHELL_PREFIXES):
            raise ValueError('TitanX 组件包含运行目录以外的文件')
        if any(not part or part[-1] in '. ' or re.search(r'[\x00-\x1f<>:"\\|?*]', part)
               or PureWindowsPath(part).is_reserved() for part in name.split('/')):
            raise ValueError('TitanX 组件包含不支持的 Windows 路径')


def verify_windows_amd64(source):
    header = source.read(64)
    offset = int.from_bytes(header[60:64], 'little')
    if len(header) != 64 or header[:2] != b'MZ' or not 64 <= offset <= 16 * 1024 * 1024:
        raise ValueError('TitanX 组件包含无效的 Windows 可执行文件')
    source.seek(offset)
    if source.read(6) != b'PE\0\0\x64\x86':
        raise ValueError('TitanX 组件可执行文件需要 Windows x64')
    source.seek(0)


def inspect_archive(archive, version, *, sha256=None, stage=None):
    from .updates import MAX_PACKAGE, version_key

    version_key(version)
    with Path(archive).open('rb') as source:
        if not 0 < os.fstat(source.fileno()).st_size <= MAX_PACKAGE:
            raise ValueError('TitanX 组件超过安装包大小上限')
        if sha256 is not None:
            digest = hashlib.sha256()
            for block in iter(lambda: source.read(1024 * 1024), b''):
                digest.update(block)
            if digest.hexdigest() != sha256:
                raise ValueError('TitanX 组件 SHA-256 与发布记录不一致')
            source.seek(0)
        with ZipFile(source) as bundle:
            entries = bundle.infolist()
            names = {entry.filename for entry in entries}
            if (not 1 < len(entries) <= 8192 or sum(entry.file_size for entry in entries) > 512 * 1024 ** 2
                    or len({name.casefold() for name in names}) != len(entries) or MANIFEST not in names
                    or any(stat.S_IFMT(entry.external_attr >> 16) not in (0, stat.S_IFREG) for entry in entries)
                    or bundle.getinfo(MANIFEST).file_size > 2 * 1024 * 1024):
                raise ValueError('TitanX 组件文件数量、大小或名称无效')
            names.remove(MANIFEST)
            validate_files(names)
            raw = bundle.read(MANIFEST)
            manifest = json.loads(raw)
            if not isinstance(manifest, dict):
                raise ValueError('TitanX 组件清单无效')
            files = manifest.pop('files', None)
            if (type(manifest.get('schema')) is not int or manifest != package_header(version)
                    or not isinstance(files, dict) or set(files) != names):
                raise ValueError('TitanX 组件与工位的版本、渠道或平台不符')
            for name in sorted(names):
                destination = nullcontext()
                if stage is not None:
                    path = stage.joinpath(*name.split('/'))
                    path.parent.mkdir(parents=True, exist_ok=True)
                    destination = path.open('xb')
                digest = hashlib.sha256()
                with destination as output, bundle.open(name) as incoming:
                    if name in (EDGE, CLI, 'shell/usr/bin/sh.exe'):
                        verify_windows_amd64(incoming)
                    for block in iter(lambda: incoming.read(1024 * 1024), b''):
                        digest.update(block)
                        if output is not None:
                            output.write(block)
                if digest.hexdigest() != files[name]:
                    raise ValueError('TitanX 组件的文件摘要与清单不一致')
            if stage is not None:
                (stage / MANIFEST).write_bytes(raw)


def _internal_station(root, version, *, allow_complete=False):
    from .updates import packaged_update_channel

    metadata = json.loads((root / 'installation.json').read_text(encoding='utf-8-sig'))
    profiles = ('complete', 'station') if allow_complete else ('station',)
    return (isinstance(metadata, dict) and metadata.get('profile') in profiles
        and metadata.get('titanx_worker') is not True and bool(packaged_update_channel(root / '_internal'))
        and (root / 'package-version.txt').read_text(encoding='ascii').strip() == version)


def install_archive(archive, install_root, *, version, sha256):
    root = Path(install_root)
    if not _internal_station(root, version):
        raise ValueError('TitanX 组件需要同版本的内部工位')
    if not isinstance(sha256, str) or not re.fullmatch('[a-fA-F0-9]{64}', sha256):
        raise ValueError('TitanX 组件需要发布记录中的 SHA-256')
    target = root / DIRECTORY
    if os.path.lexists(target) or (root / BUNDLED_DIRECTORY / EDGE).exists():
        raise ValueError('此工位已安装 TitanX 组件')
    with TemporaryDirectory(prefix='.decklab-titanx-', dir=root) as temporary:
        stage = Path(temporary) / DIRECTORY
        stage.mkdir()
        inspect_archive(archive, version, sha256=sha256.lower(), stage=stage)
        stage.rename(target)


def _installed_worker(folder, version):
    from .updates import version_key

    manifest_file = folder / MANIFEST
    try:
        if (folder.is_symlink() or getattr(folder, 'is_junction', lambda: False)()
                or manifest_file.is_symlink() or manifest_file.stat().st_size > 2 * 1024 * 1024):
            return None
        manifest = json.loads(manifest_file.read_text(encoding='utf-8'))
        if not isinstance(manifest, dict):
            return None
        files = manifest.pop('files', None)
        component_version = manifest.get('version')
        edge = folder / EDGE
        if (type(manifest.get('schema')) is int and manifest == package_header(component_version)
                and version_key(component_version) <= version_key(version)
                and isinstance(files, dict) and isinstance(files.get(EDGE), str)
                and re.fullmatch('[0-9a-f]{64}', files[EDGE]) and edge.is_file() and not edge.is_symlink()):
            return edge
    except (OSError, ValueError):
        return None


def installed(root, version):
    root = Path(root)
    try:
        if _internal_station(root, version, allow_complete=True):
            return _installed_worker(root / BUNDLED_DIRECTORY, version) or _installed_worker(root / DIRECTORY, version)
    except (OSError, ValueError):
        return None
