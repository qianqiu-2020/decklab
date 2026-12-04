"""Install or roll back a same-channel Ubuntu browser component as root."""
import argparse
from contextlib import contextmanager
import hashlib
import http.client
import ipaddress
import json
import os
from pathlib import Path
import socket
import stat
import struct
import subprocess
from tempfile import TemporaryDirectory
import time
from zipfile import BadZipFile

from .access_info import read_environment
from .updates import (UpdateError, check_update, component_release, download_package, installation_root,
                      packaged_update_base, release_package, version_key)
from .web_assets import MAX_BYTES, MAX_DESCRIPTOR, WebAssets, compatibility, release_binding
from .web_settings import WebSettings


UNITS = ('decklab.service', 'decklab-web.service')
SYSTEMCTL = '/usr/bin/systemctl'


def _local_address(bind):
    address = {'0.0.0.0': '127.0.0.1', '::': '::1', 'localhost': '127.0.0.1'}.get(bind, bind)
    ip = ipaddress.ip_address(address)
    with socket.socket(socket.AF_INET6 if ip.version == 6 else socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind((address, 0))
    return address


def _pid(unit):
    try:
        result = subprocess.check_output([SYSTEMCTL, 'show', '-p', 'MainPID', '--value', unit],
                                         text=True, timeout=5).strip()
    except subprocess.SubprocessError as error:
        raise UpdateError('无法读取网页服务的进程状态') from error
    return int(result) if result.isdecimal() else 0


def _proc_address(endpoint, version):
    ip = ipaddress.ip_address(endpoint[0])
    if version == 6 and ip.version == 4:
        ip = ipaddress.IPv6Address('::ffff:' + str(ip))
    if ip.version != version:
        return None
    address = ''.join(f'{word:08X}' for word, in struct.iter_unpack('=I', ip.packed))
    return f'{address}:{endpoint[1]:04X}'


def _verify_peer(connection, pid):
    """Check the accepted socket before sending the locally configured token."""
    process = Path('/proc') / str(pid)
    endpoints = connection.getpeername(), connection.getsockname()
    tables = []
    for protocol, version in (('tcp', 4), ('tcp6', 6)):
        addresses = [_proc_address(endpoint, version) for endpoint in endpoints]
        if None not in addresses:
            tables.append((process / 'net' / protocol, addresses))

    # The TCP handshake can finish while the socket is still queued for accept.
    # Refresh the table until the kernel assigns the socket an owned inode.
    deadline = time.monotonic() + .5
    while time.monotonic() < deadline:
        accepted = set()
        for path, addresses in tables:
            try:
                with path.open() as table:
                    for line in table:
                        fields = line.split()
                        if len(fields) > 9 and fields[1:3] == addresses and fields[3] == '01' and fields[9] != '0':
                            accepted.add('socket:[' + fields[9] + ']')
            except FileNotFoundError:
                continue
        if accepted:
            for fd in (process / 'fd').iterdir():
                try:
                    if os.readlink(fd) in accepted:
                        return
                except FileNotFoundError:
                    continue
        time.sleep(.02)
    raise UpdateError('本机网页端口未由预期的工位进程接收')


class LinuxWebService:
    def __init__(self, installation):
        units = [unit for unit in UNITS if _pid(unit)]
        if len(units) != 1:
            raise UpdateError('无法唯一确定运行中的 DeckLab 网页服务')
        self.unit = units[0]
        self.installation = Path(installation)
        self.base = compatibility(installation)
        env = read_environment('/etc/decklab/decklab.env')
        root = Path(env.get('DECKLAB_BASE', '/data/decklab-data'))
        active = WebSettings(root / 'web-settings.json', env).effective()['environment']
        self.host = _local_address(active['BIND'])
        self.port = int(active['PORT'])
        self.headers = {'Authorization': 'Bearer ' + active['AUTH_TOKEN']} if active.get('AUTH_TOKEN') else {}
        state = self._health(_pid(self.unit))
        if state.get('role') != 'control' or state.get('web_assets_supported') is not True:
            raise UpdateError('运行中的网页服务尚未支持独立组件安装')
        self.runtime_supported = state.get('web_runtime_supported') is True
        assets = state.get('web_assets')
        self.active_version = assets.get('version') if isinstance(assets, dict) else None

    def _get(self, route, maximum, pid):
        connection = http.client.HTTPConnection(self.host, self.port, timeout=1)
        try:
            connection.connect()
            _verify_peer(connection.sock, pid)
            connection.request('GET', route, headers=self.headers)
            reply = connection.getresponse()
            if reply.status != 200:
                return b''
            body = reply.read(maximum + 1)
            return body if len(body) <= maximum else b''
        finally:
            connection.close()

    def _health(self, pid):
        try:
            data = json.loads(self._get('/healthz', 16 * 1024, pid))
            if isinstance(data, dict) and data.get('pid') == pid and data.get('ok') is True:
                return data
        except (OSError, ValueError, http.client.HTTPException):
            pass
        return {}

    def _healthy(self, target, pid, digest):
        wanted = {'version': target.version, 'sha256': target.digest} if target else None
        state = self._health(pid)
        if state.get('role') != 'control' or state.get('web_assets', False) != wanted:
            return False
        if state.get('web_runtime') != (target.runtime_sha256 if target else None):
            return False
        try:
            page = self._get('/index.html', 2 * 1024 * 1024, pid)
        except (OSError, ValueError, http.client.HTTPException):
            return False
        return hashlib.sha256(page).digest() == digest

    def restart(self, target):
        if target and target.runtime_sha256 and not self.runtime_supported:
            raise UpdateError('运行中的网页服务尚未支持独立代码更新，请先升级工位包')
        if compatibility(self.installation) != self.base:
            raise UpdateError('工位安装在操作中发生变化，须重新核对 Web 组件')
        page = (target.root if target else self.installation) / 'index.html'
        with page.open('rb') as source:
            raw = source.read(2 * 1024 * 1024 + 1)
        if not raw or len(raw) > 2 * 1024 * 1024:
            raise UpdateError('Web 首页资源无效')
        digest = hashlib.sha256(raw).digest()
        old = _pid(self.unit)
        if old and self._healthy(target, old, digest):
            return
        try:
            subprocess.run([SYSTEMCTL, 'restart', self.unit], check=True, timeout=25)
        except subprocess.SubprocessError as error:
            raise UpdateError('网页服务重启失败') from error
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            new = _pid(self.unit)
            if new and new != old and self._healthy(target, new, digest):
                if compatibility(self.installation) == self.base:
                    return
                break
            time.sleep(.2)
        raise UpdateError('网页服务未就绪或未加载预期的组件')


@contextmanager
def _installation_lock(assets):
    import fcntl
    assets.initialize()
    fd = os.open(assets.root / 'installer.lock', os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_RDWR, 0o600)
    try:
        info = os.fstat(fd)
        if info.st_uid != assets.owner or not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077:
            raise UpdateError('Web 组件安装锁权限不安全')
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as error:
            raise UpdateError('另一个 Web 组件安装正在运行') from error
        yield
    finally:
        os.close(fd)


def online_package(version):
    version_key(version)
    base = packaged_update_base()
    manifest = component_release(version, base)
    package = release_package(manifest, version, base, 'linux', 'linux-web-assets')
    if package is None or package['size'] > MAX_BYTES:
        raise UpdateError('同渠道未提供可校验的 Web 组件')
    return package


def compatible_release(update, installation, *, active_version, runtime_supported, platform='linux'):
    """Read a small, digest-pinned offer for this installed Web and station build."""
    package, metadata = update.get('web_package'), update.get('web_metadata')
    if not package or not metadata or package['size'] > MAX_BYTES or metadata['size'] > MAX_DESCRIPTOR:
        return None
    base = compatibility(installation, platform)
    version = update['latest']
    if version_key(version) <= version_key(active_version or base['station_version']):
        return None
    with TemporaryDirectory(prefix='decklab-web-offer-') as temporary:
        path = Path(temporary) / 'binding.json'
        download_package(metadata, path)
        binding = json.loads(path.read_bytes())
    if (not isinstance(binding, dict) or type(binding.get('schema')) is not int
            or type(binding.get('runtime')) is not bool or binding['runtime'] and not runtime_supported):
        return None
    expected = release_binding(version, base, package, runtime=binding['runtime'], platform=platform)
    return expected if binding == expected else None


def _activate_online(assets, restart, required, package, version, *, before_activate=None, binding=None):
    try:
        with TemporaryDirectory(prefix='.download-', dir=assets.root) as temporary:
            path = Path(temporary) / package['name']
            download_package(package, path)
            staged = assets.stage(path, package['sha256'], required, version)
    except BadZipFile as error:
        raise UpdateError('发布的 Web 组件归档无效') from error
    if binding and binding['runtime'] != bool(staged.runtime_sha256):
        raise UpdateError('发布的 Web 组件类型与兼容信息不一致')
    if before_activate:
        before_activate()
    return assets.change(staged.digest, restart, required)


def install_web_version(version, before_activate):
    """Install the latest eligible Web release without taking a collector lease."""
    from .control_server import ControlHandler

    required = {'index.html'} | {path[1:] for path in ControlHandler.allowed_static}
    assets = WebAssets(installation_root())
    with _installation_lock(assets):
        service = LinuxWebService(assets.installation)
        release = check_update()
        if release['platform'] != 'linux' or release['latest'] != version:
            raise UpdateError('Web 组件版本已变化，请重新检查更新')
        binding = compatible_release(release, assets.installation, active_version=service.active_version,
                                     runtime_supported=service.runtime_supported)
        if binding is None:
            raise UpdateError('没有与当前工位匹配的新版 Web 组件，请重新检查更新')
        return _activate_online(assets, service.restart, required, release['web_package'], version,
                                before_activate=before_activate, binding=binding)


def rollback_web_version(version, token):
    from .control_server import ControlHandler

    required = {'index.html'} | {path[1:] for path in ControlHandler.allowed_static}
    assets = WebAssets(installation_root())
    with _installation_lock(assets):
        service = LinuxWebService(assets.installation)
        return assets.rollback(service.restart, required, expected={'version': version, 'token': token})


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--version', help='install this Web version from the local station’s release channel')
    mode.add_argument('--archive', type=Path, help='install a locally available Web component')
    mode.add_argument('--rollback', action='store_true', help='return to the previous browser resources')
    mode.add_argument('--status', action='store_true', help='show the currently selected Web component')
    parser.add_argument('--sha256', help='published digest for --archive')
    args = parser.parse_args(argv)
    if bool(args.archive) != (args.sha256 is not None):
        parser.error('--sha256 and --archive must be supplied together')
    if not args.status and os.geteuid():
        parser.error('installation and rollback require root on the local station')
    from .control_server import ControlHandler

    required = {'index.html'} | {path[1:] for path in ControlHandler.allowed_static}
    assets = WebAssets(installation_root())
    try:
        if args.status:
            print(json.dumps(assets.selection()))
            return 0
        with _installation_lock(assets):
            service = LinuxWebService(assets.installation)
            if args.rollback:
                selected = assets.rollback(service.restart, required)
            elif args.archive:
                staged = assets.stage(args.archive, args.sha256, required)
                selected = assets.change(staged.digest, service.restart, required)
            else:
                package = online_package(args.version)
                selected = _activate_online(assets, service.restart, required, package, args.version)
        print(json.dumps({'active': selected.digest, 'web_version': selected.version} if selected else {'active': None}))
    except (OSError, ValueError, BadZipFile, subprocess.SubprocessError, http.client.HTTPException) as error:
        parser.exit(1, 'decklab-web-update: ' + str(error) + '\n')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
