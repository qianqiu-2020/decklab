"""Root-owned, version-bound browser assets independently of the station."""
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import time
from tempfile import TemporaryDirectory, TemporaryFile
from zipfile import ZipFile

from .updates import UpdateError, version_key
from .version import installation_version
from .web_settings import _atomic, _bytes


ROOT = Path('/var/lib/decklab-web-assets')
MANIFEST = 'web-assets-manifest.json'
MAX_BYTES = 64 * 1024 * 1024
MAX_FILES = 2048
MAX_MANIFEST = 512 * 1024
MAX_DESCRIPTOR = 4096
SHA256 = re.compile(r'[a-f0-9]{64}')
PART = re.compile(r'[a-zA-Z0-9._-]+')
WEB_ENTRY = 'decklab_core/control_server.py'
WEB_MODULES = frozenset({WEB_ENTRY, 'decklab_core/static_assets.py', 'decklab_core/web_tls.py',
                         'decklab_core/desktop_proxy.py', 'decklab_core/fleet_web.py', 'decklab_core/mcp_host.py'})
WEB_MCP_MODULES = frozenset({
    'decklab_mcp.py', 'decklab_core/native_mcp.py', 'decklab_core/mcp_tools/__init__.py',
    'decklab_core/mcp_tools/archives.py', 'decklab_core/mcp_tools/artifact_download.py',
    'decklab_core/mcp_tools/board_information.py', 'decklab_core/mcp_tools/desktop.py',
    'decklab_core/mcp_tools/device_agent_model.py', 'decklab_core/mcp_tools/flashing.py',
    'decklab_core/mcp_tools/station.py', 'decklab_core/mcp_tools/terminal.py',
    'decklab_core/mcp_tools/titanx.py', 'decklab_core/mcp_tools/visual_cases.py',
})
WEB_RUNTIME_MODULES = WEB_MODULES | WEB_MCP_MODULES
COMPATIBILITY_FIELDS = ('station_version', 'edition', 'collector_build_id', 'agent_build_id')
WINDOWS_RESERVED = re.compile(r'(?:CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])', re.IGNORECASE)


@dataclass(frozen=True)
class AssetSet:
    root: Path
    version: str
    digest: str
    runtime_sha256: str | None = None
    runtime_files: frozenset[str] = frozenset()


def asset_name(value):
    parts = value.split('/')
    return value == 'index.html' or (len(parts) >= 2 and parts[0] in ('static', 'vendor')
                                    and all(PART.fullmatch(part) and part not in ('.', '..') for part in parts))


def compatibility(installation, platform='linux'):
    root = Path(installation)
    if platform == 'windows':
        version = (root / 'package-version.txt').read_text(encoding='ascii').strip()
        version_key(version)
        edition = (root / '_internal' / 'release-edition.txt').read_text(encoding='ascii').strip()
        # Both Windows roles start from this same frozen interpreter.
        digest = hashlib.sha256()
        with (root / 'decklab.exe').open('rb') as image:
            while block := image.read(1024 * 1024):
                digest.update(block)
        collector = agent = digest.hexdigest()
    else:
        version = installation_version(root)
        edition = (root / 'release-edition.txt').read_text(encoding='ascii').strip()
        collector = (root / '.collector-build-id').read_text(encoding='ascii').strip()
        agent = (root / '.agent-build-id').read_text(encoding='ascii').strip()
    if (not version or edition not in ('internal', 'community') or not SHA256.fullmatch(collector)
            or not SHA256.fullmatch(agent)):
        raise UpdateError('无法确认已安装工位的 Web 组件兼容信息')
    return {'station_version': version, 'edition': edition, 'collector_build_id': collector,
            'agent_build_id': agent}


def release_binding(version, base, package, *, runtime, platform='linux'):
    return {'schema': 1, 'component': platform + '-web-assets', 'version': version,
            **{name: base[name] for name in COMPATIBILITY_FIELDS},
            'sha256': package['sha256'], 'size': package['size'], 'runtime': runtime}


def _trusted(path, owner, kind, platform='linux'):
    info = path.lstat()
    if platform == 'windows' and os.name == 'nt':
        # Windows stat modes do not represent a DACL. The slot is in the
        # user's local app data and must never cross a reparse point.
        unsafe = getattr(info, 'st_file_attributes', 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT
    else:
        unsafe = info.st_uid != owner or info.st_mode & 0o022
    if unsafe or stat.S_IFMT(info.st_mode) != kind:
        raise UpdateError('Web 组件目录或记录权限不安全')


def _valid_digest(value):
    return isinstance(value, str) and SHA256.fullmatch(value) is not None


def _read_json(path, maximum):
    with path.open('rb') as source:
        data = source.read(maximum + 1)
    if len(data) > maximum:
        raise UpdateError('Web 组件记录超过大小限制')
    return json.loads(data)


def installation_supports_web_mcp(root):
    try:
        record = _read_json(Path(root) / 'installation.json', MAX_DESCRIPTOR)
    except (OSError, ValueError):
        return False
    return isinstance(record, dict) and record.get('web_runtime_mcp') is True


def archive_manifest(bundle, required):
    entries = bundle.infolist()
    names = {entry.filename for entry in entries}
    browser = names - WEB_RUNTIME_MODULES
    expected = set(required) | {MANIFEST}
    if (len(entries) != len(names) or len(entries) > MAX_FILES
            or not expected.issubset(browser) or (WEB_ENTRY not in names and browser != expected)
            or sum(entry.file_size for entry in entries) > MAX_BYTES
            or bundle.getinfo(MANIFEST).file_size > MAX_MANIFEST
            or any(stat.S_IFMT(entry.external_attr >> 16) not in (0, stat.S_IFREG) for entry in entries)):
        raise UpdateError('Web 组件归档文件列表无效')
    manifest = json.loads(bundle.read(MANIFEST))
    files = manifest.get('files') if isinstance(manifest, dict) else None
    if not isinstance(files, dict) or files.keys() != names - {MANIFEST}:
        raise UpdateError('Web 组件归档文件与清单不符')
    return manifest


def validate_manifest(manifest, required, base, platform='linux'):
    fields = {'schema': 1, 'component': platform + '-web-assets', **base}
    if (not isinstance(manifest, dict) or set(manifest) != set(fields) | {'version', 'files'}
            or type(manifest.get('schema')) is not int
            or any(manifest[key] != expected for key, expected in fields.items())
            or not _valid_digest(base.get('collector_build_id')) or not _valid_digest(base.get('agent_build_id'))):
        raise UpdateError('Web 组件与已安装工位的版本、渠道或后端不兼容')
    if version_key(manifest['version']) < version_key(base['station_version']):
        raise UpdateError('Web 组件版本早于工位版本')
    files = manifest['files']
    if not isinstance(files, dict):
        raise UpdateError('Web 组件文件清单不符')
    runtime = WEB_RUNTIME_MODULES.intersection(files)
    browser = files.keys() - runtime
    if platform == 'windows' and (len({name.casefold() for name in files}) != len(files)
            or any(part.endswith('.') or WINDOWS_RESERVED.fullmatch(part.split('.')[0])
                   for name in files for part in name.split('/'))):
        raise UpdateError('Web 组件归档文件列表无效')
    if (runtime and runtime not in (WEB_MODULES, WEB_RUNTIME_MODULES) or 'index.html' not in browser
            or required is not None and (not set(required).issubset(browser) or (not runtime and browser != set(required)))
            or any(not asset_name(name) for name in browser)
            or any(not _valid_digest(digest) for digest in files.values())):
        raise UpdateError('Web 组件文件与当前工位的浏览器资源清单不符')
    return manifest


class WebAssets:
    def __init__(self, installation, root=ROOT, owner=0, *, platform='linux'):
        self.installation, self.root, self.owner = Path(installation), Path(root), owner
        self.platform = platform
        self.slots = self.root / 'slots'
        self.state = self.root / 'selection.json'

    def _trusted(self, path, kind):
        _trusted(path, self.owner, kind, self.platform)

    def _write(self, path, value):
        mode = 0o600 if self.platform == 'windows' else 0o644
        for attempt in range(5):
            try:
                _atomic(path, _bytes(value), mode=mode)
                return
            except PermissionError:
                if self.platform != 'windows' or attempt == 4:
                    raise
                time.sleep(.05)

    def initialize(self):
        for directory in (self.root, self.slots):
            try:
                directory.mkdir(mode=0o755)
            except FileExistsError:
                pass
            else:
                directory.chmod(0o755)
            self._trusted(directory, stat.S_IFDIR)

    def selection(self):
        try:
            self._trusted(self.root, stat.S_IFDIR)
            self._trusted(self.state, stat.S_IFREG)
            record = _read_json(self.state, 1024)
        except FileNotFoundError:
            return {'active': None, 'previous': None}
        if (not isinstance(record, dict) or set(record) != {'active', 'previous'}
                or any(value is not None and not _valid_digest(value) for value in record.values())):
            raise UpdateError('Web 组件切换记录无效')
        return record

    def _validate_manifest(self, manifest, required):
        manifest = validate_manifest(manifest, required, compatibility(self.installation, self.platform), self.platform)
        if WEB_MCP_MODULES <= manifest['files'].keys() and not installation_supports_web_mcp(self.installation):
            raise UpdateError('已安装工位不支持独立更新 MCP 工具')
        return manifest

    def _read_slot(self, digest, required):
        if digest is None:
            return None
        if not _valid_digest(digest):
            raise UpdateError('Web 组件摘要无效')
        directory = self.slots / digest
        for parent in (self.root, self.slots, directory):
            self._trusted(parent, stat.S_IFDIR)
        manifest_path = directory / MANIFEST
        self._trusted(manifest_path, stat.S_IFREG)
        manifest = _read_json(manifest_path, MAX_MANIFEST)
        if not isinstance(manifest, dict) or manifest.pop('archive_sha256', None) != digest:
            raise UpdateError('Web 组件的已安装记录不匹配')
        return self._validate_manifest(manifest, required), directory

    def selected(self, required):
        return self._asset(self.selection()['active'], required)

    def _rollback_offer(self, state, required):
        current = self._read_slot(state['active'], required)
        if current is None:
            return None
        previous = self._read_slot(state['previous'], required)
        version = previous[0]['version'] if previous else current[0]['station_version']
        if version_key(version) >= version_key(current[0]['version']):
            return None
        return {'version': version, 'token': hashlib.sha256(_bytes(state)).hexdigest()}

    def rollback_offer(self, required, active_digest):
        state = self.selection()
        if state['active'] == active_digest:
            return self._rollback_offer(state, required)
        return None

    def rollback(self, restart, required, *, expected=None):
        state = self.selection()
        if expected is not None and self._rollback_offer(state, required) != expected:
            raise UpdateError('已选网页组件已变化，请刷新页面后重新检查')
        if state['active'] is None and state['previous'] is None:
            raise UpdateError('没有可回滚的 Web 组件')
        return self.change(state['previous'], restart, required)

    def _asset(self, digest, required):
        slot = self._read_slot(digest, required)
        if not slot:
            return None
        manifest, directory = slot
        runtime_hash = manifest['files'].get(WEB_ENTRY)
        runtime_files = WEB_RUNTIME_MODULES.intersection(manifest['files'])
        if runtime_hash:
            modules = directory / 'decklab_core'
            self._trusted(modules, stat.S_IFDIR)
            expected = {name for name in runtime_files if name.startswith('decklab_core/')}
            if WEB_MCP_MODULES <= runtime_files:
                expected.add('decklab_core/mcp_tools')
            if {path.relative_to(directory).as_posix() for path in modules.rglob('*')} != expected:
                raise UpdateError('Web 服务代码目录与清单不符')
        checked = manifest['files'] if self.platform == 'windows' else runtime_files
        for name in checked:
            path = directory / name
            parent = path.parent
            while parent != directory:
                self._trusted(parent, stat.S_IFDIR)
                parent = parent.parent
            self._trusted(path, stat.S_IFREG)
            hasher = hashlib.sha256()
            with path.open('rb') as source:
                if os.fstat(source.fileno()).st_size > MAX_BYTES:
                    raise UpdateError('Web 组件文件超过大小限制')
                while block := source.read(1024 * 1024):
                    hasher.update(block)
            if hasher.hexdigest() != manifest['files'][name]:
                message = 'Web 服务代码与清单摘要不一致' if name in runtime_files else 'Web 组件文件与清单摘要不一致'
                raise UpdateError(message)
        return AssetSet(directory, manifest['version'], digest, runtime_hash, runtime_files)

    def stage(self, archive, digest, required, expected_version=None):
        if not _valid_digest(digest):
            raise UpdateError('Web 组件需要发布清单中的 SHA-256')
        self.initialize()
        fd = os.open(archive, os.O_RDONLY | getattr(os, 'O_NONBLOCK', 0) | getattr(os, 'O_BINARY', 0))
        with os.fdopen(fd, 'rb') as source, TemporaryFile(dir=self.root) as verified:
            info = os.fstat(source.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_size > MAX_BYTES:
                raise UpdateError('Web 组件文件无效或过大')
            hasher = hashlib.sha256()
            size = 0
            while block := source.read(1024 * 1024):
                size += len(block)
                if size > MAX_BYTES:
                    raise UpdateError('Web 组件文件无效或过大')
                hasher.update(block)
                verified.write(block)
            if hasher.hexdigest() != digest:
                raise UpdateError('Web 组件与发布记录的 SHA-256 不一致')
            verified.seek(0)
            with ZipFile(verified) as bundle, TemporaryDirectory(prefix='.stage-', dir=self.slots) as stage_name:
                stage = Path(stage_name)
                manifest = self._validate_manifest(archive_manifest(bundle, required), required)
                if expected_version is not None and manifest['version'] != expected_version:
                    raise UpdateError('Web 组件版本与发布记录不符')
                for name, expected in manifest['files'].items():
                    target = stage.joinpath(*name.split('/'))
                    target.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
                    file_hash = hashlib.sha256()
                    with bundle.open(name) as incoming, target.open('xb') as outgoing:
                        while block := incoming.read(1024 * 1024):
                            file_hash.update(block)
                            outgoing.write(block)
                    if file_hash.hexdigest() != expected:
                        raise UpdateError('Web 组件文件与清单摘要不一致')
                    target.chmod(0o644)
                destination = self.slots / digest
                if not os.path.lexists(destination):
                    self._write(stage / MANIFEST, dict(manifest, archive_sha256=digest))
                    for directory, _, _ in os.walk(stage):
                        Path(directory).chmod(0o755)
                    stage.rename(destination)
                return self._asset(digest, required)

    def change(self, digest, restart, required):
        before = self.selection()
        target = self._asset(digest, required)
        if before['active'] == digest:
            restart(target)
            return target
        try:
            previous = self._asset(before['active'], required)
        except (OSError, ValueError):
            previous = None  # A full station upgrade may have invalidated the selected slot.
        self._write(self.state, {'active': digest, 'previous': previous.digest if previous else None})
        try:
            restart(target)
        except (OSError, ValueError) as error:
            self._write(self.state, before)
            try:
                restart(previous)
            except (OSError, ValueError) as restore_error:
                raise UpdateError('Web 组件启用失败，已还原选择，但原网页服务未通过就绪检查') from restore_error
            raise UpdateError('Web 组件启用失败，原网页已恢复') from error
        return target


def current_web_assets(installation, required):
    try:
        return WebAssets(installation).selected(required)
    except (OSError, ValueError):
        return None
