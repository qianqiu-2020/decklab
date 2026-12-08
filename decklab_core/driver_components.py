"""Install the station channel's optional board-control drivers on demand."""
import json
import os
from pathlib import Path
import stat
import tarfile
import tempfile
import threading
import zipfile

from . import updates
from .artifact_actions import body_limit
from .external_control import ExternalDriver
from .request_json import load_object
from .results import response
from .version import __version__


DRIVERS = {'esphome-board-driver': ('ESPHome 串口板控', 'esphome-board'),
           'modbus-driver': ('Modbus 继电器', 'modbus-relay')}
COMMON_FILES = ('README.md', 'LICENSE', 'NOTICE', 'licenses/Go-LICENSE', 'licenses/golang-x-sys-LICENSE')
MAX_FILE = 4 * 1024 * 1024
_guard = threading.Lock()
_states = {}


def driver_root(base, name):
    return Path(base).resolve() / 'board-drivers' / name / __version__


def _files(path, target, binary):
    expected = {*COMMON_FILES, 'manifest.example.json', binary}
    if target == 'windows':
        with zipfile.ZipFile(path) as archive:
            entries = archive.infolist()
            if ({entry.filename for entry in entries} != expected or len(entries) != len(expected)
                    or any(not 0 < entry.file_size <= MAX_FILE
                           or stat.S_IFMT(entry.external_attr >> 16) != stat.S_IFREG for entry in entries)):
                raise ValueError('invalid Windows board driver ZIP')
            return {entry.filename: archive.read(entry) for entry in entries}
    with tarfile.open(path, 'r:gz') as archive:
        entries = {}
        for member in archive:
            if (member.name not in expected or member.name in entries
                    or not member.isfile() or not 0 < member.size <= MAX_FILE):
                raise ValueError('invalid Linux board driver archive')
            entries[member.name] = archive.extractfile(member).read()
        if entries.keys() != expected:
            raise ValueError('incomplete Linux board driver archive')
        return entries


def _install(base, name, target, progress):
    channel = updates.packaged_update_base()
    release = updates.component_release(__version__, channel)
    package = updates.release_package(release, __version__, channel, target, target + '-' + name)
    if not package or package['size'] > MAX_FILE * 2:
        raise updates.UpdateError('当前发行渠道没有与本机版本匹配的插件')
    root = driver_root(base, name)
    root.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    binary = 'decklab-' + name + ('.exe' if target == 'windows' else '')
    with tempfile.TemporaryDirectory(dir=root.parent, prefix='.install-') as temporary:
        work = Path(temporary)
        archive = work / package['name']
        progress('downloading')
        updates.download_package(package, archive)
        progress('unpacking')
        entries = _files(archive, target, binary)
        manifest = json.loads(entries['manifest.example.json'])
        if manifest['id'] != DRIVERS[name][1] or manifest['platforms'] != [target]:
            raise ValueError('driver manifest does not match selected plugin')
        manifest['argv'][0] = str(root / binary)
        progress('installing')
        files = work / 'driver'
        files.mkdir()
        for file, data in entries.items():
            destination = files / file
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_bytes(data)
            if file == binary:
                destination.chmod(0o755)
        config = files / 'manifest.json'
        config.write_text(json.dumps(manifest, indent=2) + '\n', encoding='utf-8')
        from .board_control import CONTROL_ACTIONS
        ExternalDriver.load(str(config), CONTROL_ACTIONS + ('wake',))
        (files / 'receipt.json').write_text(json.dumps({
            'version': __version__, 'archive': package['name'], 'sha256': package['sha256'],
        }) + '\n', encoding='utf-8')
        files.rename(root)


def _status(base, name, label):
    root = driver_root(base, name)
    manifest = root / 'manifest.json'
    state, phase, error = _states.get((root, name), ('available', '', ''))
    if (root / 'receipt.json').is_file() and manifest.is_file():
        state, phase, error = 'installed', '', ''
    return {'id': name, 'label': label, 'state': state, 'phase': phase,
            'built_in': name == 'esphome-board-driver',
            'manifest': str(manifest) if state == 'installed' else '', 'error': error}


def status(base):
    with _guard:
        return [_status(base, name, values[0]) for name, values in DRIVERS.items()]


def market_request(base, headers, body=None):
    """Run the plugin market on the node that owns the controller."""
    target = updates.platform_name()
    available = target in ('linux', 'windows')
    if body is None:
        return response(200, {'available': available, 'plugins': status(base) if available else []})
    if not available:
        return response(409, {'error': '请在连接控制器的板卡后端安装插件'})
    if headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json':
        return response(400, {'error': '需要 application/json 请求'})
    try:
        length = int(headers.get('Content-Length') or 0)
        if headers.get('Transfer-Encoding') or not 0 < length <= body_limit('/api/plugins/board-control'):
            raise ValueError
        raw = body.read(length)
        if len(raw) != length:
            raise ValueError
        payload = load_object(raw)
        if payload.keys() != {'id'}:
            raise ValueError
        result = install(base, payload['id'], target)
    except (ValueError, UnicodeDecodeError):
        return response(400, {'error': '插件安装请求无效。请刷新页面后重试。'})
    except TimeoutError:
        return response(408, {'error': '读取板控插件请求超时'})
    return response(202, result)


def install(base, name, target):
    if not isinstance(name, str) or name not in DRIVERS or target not in ('linux', 'windows'):
        raise ValueError('未知或不支持的板控插件')
    root = driver_root(base, name)
    key = root, name

    def progress(phase):
        with _guard:
            _states[key] = 'installing', phase, ''

    def worker():
        try:
            _install(base, name, target, progress)
            state = 'installed', ''
        except updates.UpdateError as error:
            state = 'failed', str(error)
        except (OSError, ValueError, KeyError, TypeError, AttributeError, IndexError, tarfile.TarError,
                zipfile.BadZipFile):
            state = 'failed', '插件下载或校验失败，请检查发布渠道和本机目录'
        with _guard:
            _states[key] = state[0], '', state[1]

    with _guard:
        current = _status(base, name, DRIVERS[name][0])
        if current['state'] not in ('installed', 'installing'):
            _states[key] = 'installing', 'preparing', ''
            threading.Thread(target=worker, name='board-driver-install', daemon=True).start()
            return {**current, 'state': 'installing', 'phase': 'preparing', 'error': ''}
        return current
