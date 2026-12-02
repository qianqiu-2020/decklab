"""Install one verified Windows desktop runtime beside the packaged host."""
import hashlib
from importlib import import_module
import json
import os
from pathlib import Path, PureWindowsPath
import re
import stat
import sys
import tempfile
from zipfile import ZipFile

ROOTS = frozenset(('aardwolf', 'vncdotool', 'twisted', 'asysocks', 'asyauth', 'minikerberos',
                   'unicrypto', 'desktop-runtime', 'third-party'))
MANIFEST = 'component-manifest.json'
NOTICE_FILES = frozenset(('_internal/third-party/inventory.json', '_internal/third-party/desktop-codec/inventory.json'))
RDP_SOURCES = 'aardwolf/rdp-sources.zip'
RDP_SOURCE_PACKAGES = ('aardwolf.commons', 'aardwolf.extensions', 'aardwolf.protocol', 'aardwolf.keyboard.layouts')


def activate_windows_libraries(libraries):
    sys.path.insert(0, str(libraries))
    archive = libraries / RDP_SOURCES
    if archive.is_file():
        # Keep each original initializer and its filesystem search path. zipimport
        # supplies child modules including the layouts selected dynamically by RDP.
        for name in RDP_SOURCE_PACKAGES:
            package = import_module(name)
            package.__path__.append(str(archive.joinpath(*name.split('.'))))


def install_windows_archive(archive, install_root, *, version, edition, sha256):
    """Verify the caller's published digest and extract atomically on the install volume."""
    from .updates import MAX_PACKAGE, UpdateError, packaged_update_channel, version_key

    version_key(version)
    root = Path(install_root)
    installed_edition = 'internal' if packaged_update_channel(root / '_internal') else 'community'
    metadata = json.loads((root / 'installation.json').read_text(encoding='utf-8-sig'))
    if (edition != installed_edition or metadata.get('profile') != 'station'
            or (root / 'package-version.txt').read_text(encoding='ascii').strip() != version):
        raise UpdateError('桌面组件与已安装工位的类型、版本或渠道不符')
    destination = root / 'desktop-component'
    if os.path.lexists(destination):
        raise UpdateError('此工位已有桌面组件，请使用同渠道完整安装器修复')
    with Path(archive).open('rb') as source:
        if os.fstat(source.fileno()).st_size > MAX_PACKAGE:
            raise UpdateError('桌面组件超过安装包大小上限')
        digest = hashlib.sha256()
        while block := source.read(1024 * 1024):
            digest.update(block)
        if digest.hexdigest() != sha256:
            raise UpdateError('桌面组件 SHA-256 与发布记录不一致')
        source.seek(0)
        with ZipFile(source) as bundle, tempfile.TemporaryDirectory(prefix='.decklab-desktop-', dir=root) as temporary:
            entries = bundle.infolist()
            if (not 1 < len(entries) <= 20000 or sum(i.file_size for i in entries) > 1024 ** 3
                    or len({i.filename.casefold() for i in entries}) != len(entries)):
                raise UpdateError('桌面组件文件数量、大小或名称无效')
            if MANIFEST not in bundle.namelist() or bundle.getinfo(MANIFEST).file_size > 4 * 1024 * 1024:
                raise UpdateError('桌面组件清单缺失或超过大小限制')
            manifest = json.loads(bundle.read(MANIFEST))
            if not isinstance(manifest, dict):
                raise UpdateError('桌面组件清单无效')
            files = manifest.pop('files', None)
            if (manifest != dict(schema=1, component='desktop', platform='windows-amd64', version=version, edition=edition)
                    or not isinstance(files, dict) or set(files) != set(bundle.namelist()) - {MANIFEST}):
                raise UpdateError('桌面组件的版本、渠道或内容与工位不符')
            stage = Path(temporary) / 'desktop-component'
            stage.mkdir()
            roots = set()
            for entry in entries:
                name = entry.filename
                if name == MANIFEST:
                    continue
                parts = name.split('/')
                mode = stat.S_IFMT(entry.external_attr >> 16)
                if (mode not in (0, stat.S_IFREG) or len(parts) < 3 or parts[0] != '_internal'
                        or parts[1] not in ROOTS or parts[1] == 'desktop-runtime' and parts[2] != 'freerdp'
                        or any(not part or part[-1] in '. ' or re.search(r'[\x00-\x1f<>:"\\|?*]', part)
                               or PureWindowsPath(part).is_reserved() for part in parts)):
                    raise UpdateError('桌面组件含无效文件路径')
                roots.add(parts[1])
                path = stage.joinpath(*parts)
                path.parent.mkdir(parents=True, exist_ok=True)
                digest = hashlib.sha256()
                with bundle.open(entry) as incoming, path.open('xb') as outgoing:
                    while block := incoming.read(1024 * 1024):
                        digest.update(block)
                        outgoing.write(block)
                if digest.hexdigest() != files[name]:
                    raise UpdateError('桌面组件文件与清单摘要不一致')
            if roots != ROOTS or not NOTICE_FILES.issubset(files):
                raise UpdateError('桌面组件缺少协议运行库或许可清单')
            (stage / MANIFEST).write_bytes(bundle.read(MANIFEST))
            stage.rename(destination)
