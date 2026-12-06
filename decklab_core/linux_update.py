"""Bridge the local Web update request to an independent systemd installer."""
from contextlib import contextmanager
import http.client
import json
import logging
import os
from pathlib import Path
import socket
import stat
import struct
import subprocess
import time

from .settings_restart import idle_collector
from .updates import (UpdateError, check_update, desktop_installed, desktop_package, install_linux,
                      package_for_version, titanx_installed, titanx_package, version_key)
from .web_assets import SHA256, WebAssets
from .web_settings import SettingsError, _atomic, _bytes


COLLECTOR_SOCKET = '/run/decklab/collector.sock'
INSTALLER_SOCKET = '/run/decklab-update.sock'
STATUS_PATH = Path('/run/decklab-update/status.json')
LEASE_ROUTE = '/api/local-update-lease'
LOGGER = logging.getLogger(__name__)


def installer_available():
    try:
        info = os.stat(INSTALLER_SOCKET, follow_symlinks=False)
        return info.st_uid == 0 and stat.S_ISSOCK(info.st_mode) and os.access(INSTALLER_SOCKET, os.W_OK)
    except OSError:
        return False


def status():
    try:
        with STATUS_PATH.open('rb') as source:
            result = json.loads(source.read(4096))
        return result if isinstance(result, dict) else {}
    except (OSError, ValueError):
        return {}


def _record(version, state, **fields):
    _atomic(STATUS_PATH, _bytes({'version': version, 'state': state, 'updated': time.time(), **fields}), mode=0o644)


def request_install(version, *, desktop=False, titanx=False, web=False):
    version_key(version)
    component = 'desktop ' if desktop else 'titanx ' if titanx else 'web ' if web else ''
    return _request(component + version)


def web_rollback_offer(installation, required, active_digest):
    return WebAssets(installation).rollback_offer(required, active_digest)


def request_web_rollback(version, token):
    version_key(version)
    if not SHA256.fullmatch(token):
        raise UpdateError('无效的网页回滚请求')
    return _request(f'web-rollback {version} {token}')


def _request(command):
    if status().get('state') in ('downloading', 'installing'):
        raise UpdateError('已有更新正在下载或安装')
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
        connection.settimeout(5)
        connection.connect(INSTALLER_SOCKET)
        connection.sendall((command + '\n').encode('ascii'))
        with connection.makefile('rb') as reply:
            if reply.readline(32) != b'accepted\n':
                raise UpdateError('已有更新正在下载或安装')
    return 'install-started'


@contextmanager
def _collector_lease():
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
        connection.settimeout(5)
        connection.connect(COLLECTOR_SOCKET)
        connection.sendall(f'GET {LEASE_ROUTE} HTTP/1.0\r\n\r\n'.encode('ascii'))
        with http.client.HTTPResponse(connection) as reply:
            reply.begin()
            reply.read(4096)
            if reply.status != 200:
                raise UpdateError('采集器仍在使用，请结束任务或释放占用后重试')
        yield


def grant_collector_lease(handler):
    connection = handler.connection
    server = handler.server
    if (connection.family != socket.AF_UNIX
            or struct.unpack('3i', connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))[1] != 0
            or not getattr(server, 'configuration_gate', None)):
        return handler._json(403, {'error': 'local system updater required'})
    try:
        with idle_collector(server, task_message='后台任务仍在运行，请结束后再升级'):
            server.update_installing = True
            server.manager.tasks._closing = True
    except SettingsError as error:
        return handler._json(error.status, {'error': str(error)})
    try:
        handler._json(200, {'ok': True})
        connection.settimeout(25 * 60)
        connection.recv(1)
    except OSError:
        pass
    finally:
        with server.configuration_gate, server.manager.tasks._lock:
            server.update_installing = False
            if not server.manager.stopping.is_set():
                server.manager.tasks._closing = False


@contextmanager
def _install_context(version):
    _record(version, 'installing')
    with _collector_lease():
        agent = subprocess.check_output(['/usr/bin/systemctl', 'show', 'decklab-agent-runner.service',
                                         '-p', 'TasksCurrent', '--value'], text=True, timeout=5).strip()
        if agent.isdecimal() and int(agent) > 1:
            raise UpdateError('设备助手或图形用例仍在运行，请结束后再升级')
        yield


def serve():
    with socket.socket(fileno=os.dup(0)) as connection:
        # systemd passes the request on stdin. Keep that descriptor occupied
        # after the socket closes so dpkg inherits a valid, quiet stdin.
        with open(os.devnull, 'rb') as empty_input:
            os.dup2(empty_input.fileno(), 0)
        connection.settimeout(5)
        with connection.makefile('rb') as request:
            try:
                raw = request.readline(112)
                if not raw.endswith(b'\n'):
                    return
                command = raw[:-1].decode('ascii')
                token = None
                if command.startswith('web-rollback '):
                    component, version, token = command.split(' ')
                    if not SHA256.fullmatch(token):
                        raise ValueError('invalid rollback token')
                elif ' ' in command:
                    component, version = command.split(' ', 1)
                    if component not in ('desktop', 'titanx', 'web'):
                        raise ValueError('unknown component')
                else:
                    component, version = '', command
                version_key(version)
            except (OSError, ValueError):
                return
        # Persist the accepted version before replying. The installer is in
        # its own service and can outlive the Web and collector processes.
        fields = {'component': component} if component else {}
        _record(version, 'installing' if component == 'web-rollback' else 'downloading', **fields)
        try:
            connection.sendall(b'accepted\n')
        except OSError:
            pass
    try:
        if component == 'desktop':
            if desktop_installed('linux'):
                raise UpdateError('此工位已安装桌面组件')
            package = desktop_package(version, 'linux')
            install_linux(package, version, desktop_only=True)
        elif component == 'titanx':
            if titanx_installed():
                raise UpdateError('此工位已安装 TitanX 组件')
            package = titanx_package(version)
            install_linux(package, version, titanx_only=True)
        elif component == 'web':
            from .web_assets_update import install_web_version
            install_web_version(version, lambda: _record(version, 'installing', **fields))
        elif component == 'web-rollback':
            from .web_assets_update import rollback_web_version
            rollback_web_version(version, token)
        else:
            result = check_update()
            if result['platform'] != 'linux':
                raise UpdateError('当前平台暂无可校验的安装包')
            package = package_for_version(result, version)
            install_linux(package, version, install_context=_install_context(version))
    except UpdateError as error:
        LOGGER.error('DeckLab %s update failed: %s', version, error)
        _record(version, 'failed', exit_code=1, error=str(error), **fields)
    except (OSError, subprocess.SubprocessError, http.client.HTTPException):
        LOGGER.exception('DeckLab %s update failed', version)
        _record(version, 'failed', exit_code=1, error='无法完成更新，请查看系统更新日志', **fields)
    else:
        _record(version, 'installed', **fields)


def record_interruption():
    result = status()
    if result.get('state') in ('downloading', 'installing'):
        fields = {'component': result['component']} if result.get('component') else {}
        _record(result['version'], 'failed', exit_code=1, error='更新过程意外中断', **fields)
