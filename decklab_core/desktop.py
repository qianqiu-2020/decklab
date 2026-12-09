"""Board-scoped graphical sessions; use existing grants, input leases and tasks."""
import base64
import hashlib
import json
import math
import os
from pathlib import Path
import re
import secrets
import struct
import threading
import time
from urllib.request import Request, build_opener, ProxyHandler
from urllib.parse import quote

from .request_client import request_client_id
from .desktop_actions import PUBLIC_INPUT_FIELDS, clipboard_result, clipboard_text
from .profiles import _unique_object
from .results import response
from .tasks import TaskError
from .transactions import TransactionError, transactions_for

MAX_IMAGE = 8 * 1024 ** 2
INPUT_FIELDS = {**PUBLIC_INPUT_FIELDS, 'secret': {'text'}}


class DesktopBook:
    def __init__(self, document=None):
        document = document or {}
        if not isinstance(document, dict) or set(document) - {'boards'} or not isinstance(document.get('boards', {}), dict):
            raise ValueError('desktop configuration requires boards')
        self.boards = document.get('boards', {})
        for serial, config in self.boards.items():
            if not isinstance(serial, str) or not serial or len(serial) > 100 or not isinstance(config, dict):
                raise ValueError('invalid desktop board')
            if set(config) - {'provider', 'argv', 'allow_agent', 'display', 'display_kind', 'scale', 'reservation', 'secret_url', 'width', 'height', 'text_input', 'engine', 'certificate_sha256', 'certificate_policy', 'transport'}:
                raise ValueError('unknown desktop setting')
            if config.get('provider') not in ('helper', 'vnc', 'rdp'):
                raise ValueError('unsupported desktop provider')
            if 'engine' in config and (config['provider'] != 'rdp' or config['engine'] not in ('aardwolf', 'freerdp')):
                raise ValueError('RDP engine must be aardwolf or freerdp')
            if 'certificate_sha256' in config and (config.get('engine') != 'freerdp'
                    or not isinstance(config['certificate_sha256'], str)
                    or not re.fullmatch(r'[0-9a-fA-F]{64}', config['certificate_sha256'])):
                raise ValueError('FreeRDP certificate_sha256 requires a complete DER SHA256 fingerprint')
            if 'certificate_policy' in config and (config.get('engine') != 'freerdp'
                    or config['certificate_policy'] != 'accept' or 'certificate_sha256' in config):
                raise ValueError('accepting new certificates requires FreeRDP and no fixed fingerprint')
            if 'text_input' in config and (config['provider'] != 'rdp' or config['text_input'] not in ('unicode', 'clipboard')):
                raise ValueError('RDP text_input must be unicode or clipboard')
            if config.get('display_kind') not in ('physical', 'virtual', 'unknown'):
                raise ValueError('desktop display_kind must be physical, virtual or unknown')
            if not isinstance(config.get('display'), str) or not config['display'] or len(config['display']) > 128:
                raise ValueError('desktop display must identify the configured monitor')
            if type(config.get('allow_agent', False)) is not bool:
                raise ValueError('desktop allow_agent must be boolean')
            scale = config.get('scale', 1)
            if isinstance(scale, bool) or not isinstance(scale, (int, float)) or not math.isfinite(scale) or not .25 <= scale <= 8:
                raise ValueError('invalid desktop scale')
            for key in ('width', 'height'):
                if key in config and (type(config[key]) is not int or not 64 <= config[key] <= 4096):
                    raise ValueError('invalid desktop dimensions')
            if config['provider'] == 'helper':
                argv = config.get('argv')
                if (not isinstance(argv, list) or not 1 <= len(argv) <= 32 or not os.path.isabs(argv[0])
                        or any(not isinstance(arg, str) or '\x00' in arg or len(arg) > 4096 for arg in argv)):
                    raise ValueError('desktop helper requires a fixed absolute argv')
            elif config.get('transport') == 'usb' and config['provider'] in ('vnc', 'rdp') and 'secret_url' not in config:
                pass
            elif 'transport' in config or not isinstance(config.get('secret_url'), str) or not config['secret_url'].startswith(config['provider'] + '+'):
                raise ValueError('desktop provider requires its server-side connection URL')
            reservation = config.get('reservation')
            if reservation is not None and (not isinstance(reservation, dict) or set(reservation) != {
                    'origin', 'credential_file', 'device_id', 'task', 'requester', 'lease_id'}
                    or any(not isinstance(v, str) or not v for v in reservation.values())
                    or not reservation['origin'].startswith(('http://', 'https://'))
                    or not os.path.isabs(reservation['credential_file'])):
                raise ValueError('reservation must reference the authoritative console and original owner/task/lease')

    @classmethod
    def from_env(cls):
        path = os.environ.get('DECKLAB_DESKTOP')
        if not path:
            return cls()
        with open(path, encoding='utf-8') as source:
            return cls(json.load(source, object_pairs_hook=_unique_object))


def check_reservation(config, for_input=False, expected_activity=None, timeout=8):
    """Read the original reservation. Never acquire/release or trust client claims."""
    expected = config.get('reservation')
    if expected is None:
        return {'source': 'local', 'cross_platform_exclusive': False}
    try:
        credential = json.loads(Path(expected['credential_file']).read_text())
        if (credential.get('origin') != expected['origin']
                or credential.get('username') != expected['requester']):
            raise ValueError()
        auth = base64.b64encode((credential['username'] + ':' + credential['password']).encode()).decode()
        opener = build_opener(ProxyHandler({}))
        request = Request(expected['origin'].rstrip('/') + '/api/ops/v1/devices',
                          headers={'Authorization': 'Basic ' + auth})
        with opener.open(request, timeout=timeout) as incoming:
            raw = incoming.read(1024 ** 2 + 1)
        if len(raw) > 1024 ** 2:
            raise ValueError()
        rows = [row for row in json.loads(raw)['data'] if row['id'] == expected['device_id']]
        lease = rows[0]['lease'] if len(rows) == 1 else None
        if (not lease or lease['id'] != expected['lease_id'] or lease['state'] != 'reserved'
                or lease['task'] != expected['task'] or lease['requester'] != expected['requester']
                or 'desktop' not in lease['actions']):
            raise ValueError()
        if for_input and lease.get('activity') != 'idle':
            raise ValueError()
        if expected_activity is not None and lease.get('activity') not in (
                (expected_activity,) if isinstance(expected_activity, str) else expected_activity):
            raise ValueError()
        return {'source': 'console', 'device_id': expected['device_id'], 'task': lease['task'],
                'lease_id': lease['id'], 'cross_platform_exclusive': False}
    except Exception:
        raise TaskError('无法核实原控制台桌面占用，未执行图形操作', 423) from None


def reservation_activity(config, activity, timeout=8):
    """Update the original lease, never a second device pool or a new request."""
    expected = config.get('reservation')
    if expected is None:
        return
    try:
        credential = json.loads(Path(expected['credential_file']).read_text())
        if credential.get('origin') != expected['origin'] or credential.get('username') != expected['requester']:
            raise ValueError()
        auth = base64.b64encode((credential['username'] + ':' + credential['password']).encode()).decode()
        url = expected['origin'].rstrip('/') + '/api/ops/v1/devices/' + quote(expected['device_id'], safe='')
        url += '/reservations/' + quote(expected['lease_id'], safe='')
        request = Request(url, data=json.dumps({'action': activity, 'note': 'DeckLab desktop input: ' + activity}).encode(),
            headers={'Authorization': 'Basic ' + auth, 'Content-Type': 'application/json'})
        with build_opener(ProxyHandler({})).open(request, timeout=timeout) as incoming:
            raw = incoming.read(65537)
        if len(raw) > 65536:
            raise ValueError()
        lease = json.loads(raw)['data']
        if (lease['id'] != expected['lease_id'] or lease['task'] != expected['task']
                or lease['requester'] != expected['requester'] or lease['activity'] != activity):
            raise ValueError()
    except Exception:
        # Do not retry a lost mutation. Original running/unknown activity blocks
        # further input until the manager reconciles it in the original console.
        raise TaskError('原控制台操作状态未确认，请核对原占用；未重放输入', 423) from None


def checked_image(result):
    try:
        raw = base64.b64decode(result['png_base64'], validate=True)
        if not 33 <= len(raw) <= MAX_IMAGE or raw[:16] != b'\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR':
            raise ValueError()
        width, height = struct.unpack('>II', raw[16:24])
        if not 1 <= width <= 8192 or not 1 <= height <= 8192 or width * height > 32 * 1024 ** 2:
            raise ValueError()
        if result.get('width', width) != width or result.get('height', height) != height:
            raise ValueError()
        return raw, width, height
    except (KeyError, ValueError, TypeError):
        raise TaskError('桌面截图不完整或尺寸不符', 502) from None


class DesktopSessions:
    def __init__(self, manager, book=None, provider_factory=None, settings=None):
        self.manager = manager
        self.book = book if book is not None else DesktopBook.from_env()
        self.lock, self.sessions = threading.RLock(), {}
        if provider_factory is None:
            from .desktop_providers import connect
            provider_factory = connect
        self.provider_factory = provider_factory
        from .desktop_setup import DesktopSetup
        if settings is None:
            from .config import SETTINGS
            settings = SETTINGS
        self.setup = DesktopSetup(self, settings)

    def _identity_conflict(self, serial):
        owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
        if owner is not None and owner.supports_desktop:
            return owner.desktop_identity_conflict(serial)
        return self.manager.store.has_conflict(serial)

    def config(self, device, actor):
        if not device or not device.serial:
            raise TaskError('图形操作需要已识别的板卡', 409)
        if self._identity_conflict(device.serial):
            raise TaskError('请先处理板卡身份冲突', 409)
        config = self.book.boards.get(device.serial)
        if config is None and actor == 'web':
            with self.lock:
                config = next((s['config'] for s in self.sessions.values() if s.get('login_stage')
                               and s['serial'] == device.serial and not s['closed']), None)
        if not config or actor != 'web' and not config.get('allow_agent', False):
            raise TaskError('此设备未配置可用的图形接入', 404)
        return config

    def get(self, device, sid, actor, client_id=''):
        self.config(device, actor)
        with self.lock:
            session = self.sessions.get(sid)
        if (session is None or session['serial'] != device.serial or session['closed']
                or actor != 'web' and session['actor'] != actor):
            raise TaskError('desktop session not found', 404)
        return session

    def public(self, session, *, maintainer=False):
        data = {key: session[key] for key in ('id', 'serial', 'connection_id', 'actor', 'client_id', 'display', 'login_stage',
            'display_kind', 'scale', 'created', 'needs_observation') if key in session}
        if session.get('collaborator'):
            data['collaborator'] = session['collaborator']
        config = session.get('config', {})
        if config.get('provider'):
            usb = 'usb_vnc_argv' in config or 'usb_rdp_endpoint' in config
            data.update(provider=config['provider'], transport='usb' if usb else 'helper'
                        if config['provider'] == 'helper' else 'network')
        clipboard = self._clipboard_capabilities(session, maintainer=maintainer)
        if clipboard:
            data['clipboard'] = clipboard
        return data

    def _clipboard_capabilities(self, session, *, maintainer=False):
        owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
        capabilities = getattr(session.get('provider'), 'capabilities', None)
        if (session.get('reserved') or (session['actor'] != 'web' and not maintainer) or not callable(capabilities)
                or owner is not None and not getattr(owner, 'supports_desktop_clipboard', False)):
            return {}
        clipboard = capabilities().get('clipboard', {})
        if not clipboard:
            return {}
        return {'read': clipboard.get('read') is True, 'write': clipboard.get('discrete_write') is True,
                'encoding': clipboard.get('encoding')}

    def list(self, device, actor, *, maintainer=False):
        try:
            config = self.config(device, actor)
        except TaskError as error:
            if error.status == 404:
                result = {'supported': False, 'reason': str(error), 'sessions': []}
                if actor == 'web':
                    result['setup'] = self.setup.public(device)
                return result
            raise
        with self.lock:
            sessions = [self.public(s, maintainer=maintainer) for s in self.sessions.values() if not s['closed']
                and s['serial'] == device.serial and (actor == 'web' or s['actor'] == actor)]
        result = {'supported': True, 'provider': config['provider'], 'display': config['display'],
                  'display_kind': config['display_kind'], 'sessions': sessions,
                  'reservation': 'console-check-required' if config.get('reservation') else 'local-only'}
        if actor == 'web':
            result['setup'] = self.setup.public(device)
        elif maintainer:
            from .desktop_setup import connection_fields
            result['quick_connect'] = self.setup.quick_eligible(device, connection_fields(config))
        return result

    def open(self, device, actor, client_id, quick=False, *, reserved_id='', system_login=False,
             initial_setup=False, expected_connection=None, collaborator=None, maintainer=False):
        if initial_setup and (not reserved_id or actor == 'web'):
            raise TaskError('首次设置检查需要设备助手的板卡执行占用', 403)
        stage = ''
        serial = device.serial
        saved = self.book.boards.get(serial) or {}
        usb = saved.get('transport') == 'usb'
        decision = '使用已配置的桌面入口'

        def record(detail):
            self.setup.log_activity(serial, actor, 'desktop-connection', decision + ' · ' + detail)

        if actor != 'web':
            from .desktop_setup import connection_fields
            approved = self.config(device, actor)
            fields = connection_fields(approved)
            quick = quick or usb or system_login or initial_setup or (approved.get('certificate_policy') == 'accept'
                     and fields.get('port') == 3389 and self.setup.quick_eligible(device, fields))
        from .updates import desktop_installed, platform_name, station_profile
        if (saved.get('provider') != 'helper' and station_profile() and not desktop_installed(platform_name())
                and not (os.name == 'posix' and os.environ.get('DECKLAB_MCP_PYTHON'))):
            error = TaskError('此工位尚未安装桌面组件', 409)
            error.code = 'desktop-component-missing'
            raise error
        quick = quick or usb
        if quick:
            self.setup.identified(device)
            previous = self.book.boards.get(device.serial)
            connection_id = device.connection_id
            if expected_connection and connection_id != expected_connection:
                raise TaskError('板卡接线已变化，请重新打开桌面', 409)
            check_reservation(previous or {})
            source = {'system_login': True} if system_login else {'initial_setup': True} if initial_setup else {}
            if usb and saved['provider'] == 'vnc' and not source:
                source['lxqt_only'] = True
            config, stage = self.setup.quick_config(device, previous, actor=actor, **source)
            if config is None and stage == 'usb-unavailable' and (usb or system_login or initial_setup):
                decision = '核验 USB 桌面入口'
                record('USB ADB 未就绪')
                error = TaskError('USB ADB 未就绪，无法核对板卡的桌面入口。请查看设备的 ADB 状态和操作记录。', 409)
                error.code = 'desktop-usb-unavailable'
                error.login_stage = stage
                raise error
            if system_login and (config is None or stage != 'login'):
                decision = '核验系统远程登录入口'
                record('系统登录尚未就绪' + (' · ' + stage if stage else ''))
                raise TaskError('未找到经过 USB 核验的系统远程登录入口', 409)
            if initial_setup and (config is None or stage != 'initial'):
                decision = '核验首次设置桌面入口'
                record('首次设置向导未就绪' + (' · ' + stage if stage else ''))
                raise TaskError('未找到经过 USB 核验的 GNOME 首次设置桌面', 409)
            if usb and not source.get('system_login') and not source.get('initial_setup') and config is None:
                entry = 'Debian GNOME RDP' if saved['provider'] == 'rdp' else 'Bianbu WayVNC'
                raise TaskError('未找到经过 USB 核验的 ' + entry + ' 桌面', 409)
            if config is None:
                if previous is None or stage in ('no-user', 'initial', 'finishing', 'lxqt-unavailable'):
                    decision = '自动检查后转到连接设置'
                    record('需要手动确认' + (' · ' + stage if stage else ''))
                    if actor != 'web':
                        raise TaskError('请先在设备页确认桌面服务已就绪', 409)
                    return {'manual': True, 'login_stage': stage}
                config = previous
                decision = '自动检查后使用已保存的桌面入口'
            else:
                decision = '使用 USB 检查获得的桌面入口'
        else:
            config = self.config(device, actor)
            previous = config
            check_reservation(config)
        with self.lock:
            if quick and (not device.present or device.connection_id != connection_id or device.board.connection is not device):
                raise TaskError('板卡接线已变化，请重新打开桌面', 409)
            current = self.book.boards.get(device.serial) if quick else self.config(device, actor)
            if previous != current:
                raise TaskError('桌面连接设置已改变，请重新连接', 409)
            if len(self.sessions) >= 32:
                raise TaskError('桌面会话数已达上限，请关闭不用的连接', 429)
            for session in self.sessions.values():
                if session['serial'] == device.serial and not session['closed']:
                    if (not reserved_id and not session.get('reserved') and session['actor'] == actor
                            and session['client_id'] == client_id
                            and (not system_login or session.get('login_stage') == 'login')):
                        if quick and session['connection_id'] != connection_id:
                            raise TaskError('板卡接线已变化，请关闭原会话后重新打开桌面', 409)
                        return {'session': self.public(session, maintainer=maintainer)}
                    creator = (session.get('collaborator') or {}).get('name')
                    message = '该设备已有桌面会话，请协调原操作者关闭'
                    raise TaskError(message + (' · ' + creator if creator else ''), 423)
            # Reserve before connecting; another request cannot create a competing session.
            session = dict(id=reserved_id or 'desktop-' + secrets.token_hex(12), serial=device.serial, actor=actor,
                connection_id=device.connection_id,
                client_id=client_id, display=config['display'], display_kind=config['display_kind'],
                scale=config.get('scale', 1), config=config, login_stage=stage, created=time.time(), needs_observation=True,
                closed=False, lock=threading.RLock(), provider=None, frames={}, mode=None, ownership=None,
                system_login=system_login, collaborator=collaborator,
                reserved=bool(reserved_id))
            self.sessions[session['id']] = session
        try:
            with session['lock']:
                if session['closed']:
                    raise TaskError('桌面连接已关闭', 409)
                session['provider'] = self.provider_factory(config)
        except Exception as error:
            if 'usb_rdp_endpoint' in config:
                self.setup.log_activity(serial, actor, 'desktop-adb', 'ADB TCP · RDP · USB 桌面连接失败')
            elif 'usb_vnc_argv' in config:
                self.setup.log_activity(serial, actor, 'desktop-adb', 'adb shell · wayvnc · USB 桌面连接失败')
            with self.lock:
                self.sessions.pop(session['id'], None)
            from .desktop_errors import connection_error
            failure = connection_error(config, 'connect', error)
            record(config['provider'].upper() + ' · 连接失败 · ' + failure.code)
            reported = TaskError(str(failure), 502)
            reported.code, reported.details = failure.code, failure.details
            if actor == 'web' and stage:
                reported.login_stage = stage
            raise reported from None
        if 'usb_rdp_endpoint' in config:
            self.setup.log_activity(serial, actor, 'desktop-adb', 'ADB TCP · RDP · USB 桌面已连接')
        elif 'usb_vnc_argv' in config:
            self.setup.log_activity(serial, actor, 'desktop-adb', 'adb shell · wayvnc · USB 桌面已连接')
        record(config['provider'].upper() + ' · 连接已建立' + (' · ' + stage if stage else ''))
        if collaborator:
            self.setup.log_activity(device.serial, actor, 'desktop-connection', collaborator['name'] + ' · ' + session['id'])
        return {'session': self.public(session, maintainer=maintainer)}

    def frame(self, device, sid, actor, client_id='', *, maintainer=False):
        session = self.get(device, sid, actor, client_id)
        with session['lock']:
            check_reservation(session['config'])
            result = session['provider'].screenshot()
            raw, width, height = checked_image(result)
            mode = self.mode(session, device, result, width, height)
            if mode != session['mode']:
                session['frames'].clear()
                session['mode'] = mode
            # Each caller may act only on its latest successful observation.
            for previous, observed in list(session['frames'].items()):
                if observed[1:3] == (actor, client_id):
                    del session['frames'][previous]
            frame_id = secrets.token_hex(12)
            session['frames'][frame_id] = (mode, actor, client_id, time.monotonic())
            while len(session['frames']) > 32:
                del session['frames'][next(iter(session['frames']))]
            session['needs_observation'] = False
            pixels = base64.b64encode(raw).decode()
            if 'reservation' not in session['config']:
                session['preview_frame'] = (time.monotonic(), pixels)
            return {'session': self.public(session, maintainer=maintainer), 'frame': {'id': frame_id, 'display': session['display'],
                'display_kind': session['display_kind'], 'width': width, 'height': height,
                'scale': session['scale'], 'captured_at': time.time(),
                'source_updated_at': result.get('source_updated_at'), 'mime_type': 'image/png'},
                'png_base64': pixels}

    def preview(self, device, connection_id):
        def current():
            return bool(connection_id and device.present and device.connection_id == connection_id
                        and device.board is not None and device.board.connection is device
                        and not self._identity_conflict(device.serial))

        if not device.serial or not current():
            raise TaskError('板卡连接已变化，请重新打开旁观窗口', 409)
        with self.lock:
            session = next((item for item in self.sessions.values() if not item['closed']
                            and item['serial'] == device.serial and item['connection_id'] == connection_id), None)
        if session is None:
            return {'state': 'waiting'}
        metadata = self.public(session)
        connection = {key: metadata[key] for key in ('provider', 'transport') if key in metadata}
        # Share recent local pixels with the viewer without making the agent
        # wait for another capture. Remote reservations still get a live check.
        frame = session.get('preview_frame')
        if frame and time.monotonic() - frame[0] < 1 and not session['closed'] and current():
            return {'state': 'watching', 'png_base64': frame[1], **connection}
        if not session['lock'].acquire(blocking=False):
            return {'state': 'busy'}
        try:
            if session['closed'] or session['provider'] is None:
                return {'state': 'waiting'}
            check_reservation(session['config'])
            raw, _, _ = checked_image(session['provider'].screenshot())
            if not current():
                raise TaskError('板卡连接已变化，请重新打开旁观窗口', 409)
            # A spectator receives pixels only. Frame authority and input
            # ownership stay with the actor that opened the desktop.
            pixels = base64.b64encode(raw).decode()
            if 'reservation' not in session['config']:
                session['preview_frame'] = (time.monotonic(), pixels)
            return {'state': 'watching', 'png_base64': pixels, **connection}
        finally:
            session['lock'].release()

    @staticmethod
    def mode(session, device, result, width, height):
        # Ownership belongs to the existing Device/connection. A serial
        # attachment change invalidates observations even if the desktop did
        # not resize. Fresh input must claim the replacement Device as well.
        return (width, height, result.get('generation'), session['display'], session['scale'],
                id(device), device.connection_id)

    @staticmethod
    def release_input(session):
        if session['ownership']:
            device, owner = session['ownership']
            transactions = transactions_for(device)
            with transactions.actor_scope(owner['actor'], owner.get('client_id', '')):
                try:
                    transactions.release(owner['id'], owner['actor'])
                except TransactionError as error:
                    if error.code != 'not-found':
                        raise
            session['ownership'] = None

    def _observed_frame(self, session, device, frame_id, actor, client_id, max_age=600):
        observed = session['frames'].get(frame_id)
        if (session['needs_observation'] or not observed or observed[1:3] != (actor, client_id)
                or time.monotonic() - observed[3] > max_age):
            raise TaskError('请先重新截图观察当前桌面', 409)
        current = session['provider'].screenshot()
        _, width, height = checked_image(current)
        if self.mode(session, device, current, width, height) != observed[0]:
            session['frames'].clear()
            session['needs_observation'] = True
            raise TaskError('显示模式已变化，请重新截图', 409)
        return width, height

    @staticmethod
    def _clipboard_attachment(session, device, connection_id):
        if (session['closed'] or not device.present or not device.board or device.board.connection is not device
                or device.serial != session['serial'] or device.connection_id != connection_id
                or session['connection_id'] != connection_id):
            raise TaskError('板卡连接已变化，请重新打开桌面', 409)
        if session.get('live_channel') is not None:
            raise TaskError('桌面已有实时会话，请在该会话操作剪贴板', 423)

    def clipboard(self, device, payload, actor, client_id, *, maintainer=False):
        action = payload.get('action')
        fields = {'key', 'serial', 'connection_id', 'sid', 'frame_id', 'client_id', 'action', 'actor'}
        if action == 'write':
            fields |= {'request_id', 'text'}
        if (action not in ('read', 'write') or set(payload) - fields
                or any(not isinstance(payload.get(k), str) or not payload[k]
                       for k in ('serial', 'connection_id', 'sid', 'frame_id'))):
            raise TaskError('剪贴板需要已确认的板卡、连接和截图')
        session = self.get(device, payload['sid'], actor, client_id)
        original_controller = client_id if actor == 'web' else maintainer
        if (not original_controller or session['actor'] != actor or session['client_id'] != client_id
                or session['reserved']):
            raise TaskError('剪贴板仅限原桌面的主操作者', 403)
        connection_id = payload['connection_id']
        with session['lock']:
            self._clipboard_attachment(session, device, connection_id)
            owner = getattr(self.manager.tasks, 'registry_owner', None)
            if owner is not None and not getattr(owner, 'supports_desktop_clipboard', False):
                raise TaskError('当前工位不支持单次剪贴板操作', 409)
            provider = session['provider']
            capabilities = self._clipboard_capabilities(session, maintainer=maintainer)
            if action == 'write':
                if not capabilities.get('write'):
                    raise TaskError('当前桌面组件不支持单次剪贴板写入', 409)
                try:
                    clipboard_text(payload.get('text'), capabilities.get('encoding'))
                except ValueError:
                    raise TaskError('剪贴板文本太长或不适用于当前桌面编码') from None
            else:
                if not capabilities.get('read'):
                    raise TaskError('当前桌面不支持读取文本剪贴板', 409)
                transactions = transactions_for(device)
                with transactions.actor_scope(actor, client_id):
                    with transactions.begin('desktop-input', 15, actor, expected_connection=connection_id,
                                            require_open=False) as lease:
                        check_reservation(session['config'], for_input=True)
                        self._observed_frame(session, device, payload['frame_id'], actor, client_id, max_age=30)
                        lease.check()
                        self._clipboard_attachment(session, device, connection_id)
                        result = clipboard_result(provider.clipboard_read())
                        lease.check()
                        self._clipboard_attachment(session, device, connection_id)
                self.setup.log_activity(device.serial, actor, 'desktop-clipboard-read', '读取桌面文本剪贴板')
                return response(200, result)
        # Admission deduplicates the private request before the worker checks
        # the observation or touches the provider.
        task_payload = {key: value for key, value in payload.items() if key != 'connection_id'}
        task_payload['action'] = 'clipboard'
        return response(202, self.input(device, task_payload, actor, client_id, clipboard_session=session))

    def input(self, device, payload, actor, client_id, *, reserved=False, clipboard_session=None):
        session = clipboard_session or self.get(device, payload.get('sid'), actor, client_id)
        serial, connection_id = (session['serial'], session['connection_id']) if clipboard_session is not None \
            else (device.serial, device.connection_id)
        action = payload.get('action')
        fields = {'text'} if clipboard_session is not None else INPUT_FIELDS.get(action)
        if fields is None or set(payload) - (fields | {'action', 'sid', 'frame_id', 'request_id', 'key', 'serial', 'actor', 'client_id'}):
            raise TaskError('invalid desktop input')
        points = [('x', 'y')] if action in ('click', 'scroll', 'drag') else []
        if action == 'drag':
            points.append(('end_x', 'end_y'))
        if points:
            if any(type(payload.get(k)) is not int for point in points for k in point):
                raise TaskError('desktop coordinates must be integers')
            if action != 'scroll' and payload.get('button') not in ('left', 'middle', 'right'):
                raise TaskError('invalid desktop button')
            if action == 'scroll' and (type(payload.get('steps')) is not int or not -20 <= payload['steps'] <= 20):
                raise TaskError('invalid desktop scroll steps')
        if action == 'key' and (not isinstance(payload.get('keys'), list) or not 1 <= len(payload['keys']) <= 4
                or any(not isinstance(k, str) or not re.fullmatch(r'[A-Za-z0-9_+.-]{1,40}', k) for k in payload['keys'])):
            raise TaskError('invalid desktop keys')
        if action == 'secret':
            original_web = actor == 'web' and client_id and session['client_id'] == client_id
            login_runner = reserved and session['reserved'] and session.get('system_login')
            if (not (original_web or login_runner) or session['actor'] != actor
                    or session.get('login_stage') != 'login' or session['config'].get('engine') != 'freerdp'
                    or not session['config'].get('certificate_sha256')
                    or session['connection_id'] != device.connection_id):
                raise TaskError('口令输入仅限原操作者的已核验系统登录桌面', 403)
            text = payload.get('text')
            if not isinstance(text, str) or not 1 <= len(text) <= 256 or not text.isprintable():
                raise TaskError('口令输入需要 1 至 256 个可显示字符')
        if action == 'text' and (not isinstance(payload.get('text'), str) or len(payload['text']) > 1024):
            raise TaskError('desktop text exceeds 1024 characters')
        # Do not persist typed text (which may be a password) or image bytes in task history.
        identity = dict(serial=serial, sid=session['id'], **{k: payload.get(k) for k in fields | {'action', 'frame_id'}})
        if clipboard_session is not None:
            identity.update(connection_id=session['connection_id'], client_id=client_id)
        digest = (self.manager.tasks.store.request_digest(identity) if action in ('secret', 'clipboard')
                  else hashlib.sha256(json.dumps(identity, sort_keys=True).encode()).hexdigest())
        from .flash_store import validate_request
        validate_request(payload.get('request_id'), digest)
        receipt = {'session_id': session['id'], 'action': action}
        connection = self.public(session)
        if connection.get('transport') in ('usb', 'network'):
            receipt['desktop_route'] = connection['provider'] + '-' + connection['transport']
        elif connection.get('transport') == 'helper':
            receipt['desktop_route'] = 'helper'
        def run(context):
            with session['lock']:
                context.check()
                if session['closed']:
                    raise TaskError('desktop session closed', 409)
                if device.connection_id != connection_id or device.serial != serial:
                    raise TaskError('设备连接已变化，请重新截图', 409)
                if clipboard_session is not None:
                    self._clipboard_attachment(session, device, connection_id)
                check_reservation(session['config'], for_input=True)
                width, height = self._observed_frame(session, device, payload.get('frame_id'), actor, client_id,
                                                     max_age=30 if clipboard_session is not None else 600)
                if any(not (0 <= payload[x] < width and 0 <= payload[y] < height) for x, y in points):
                    raise TaskError('输入坐标超出已观察画面', 409)
                transactions = transactions_for(device)
                with transactions.actor_scope(actor, client_id):
                    transactions.check_owner(actor)
                    if session['ownership'] and session['ownership'][0] is not device:
                        self.release_input(session)
                    session['ownership'] = (device, transactions.claim(actor))
                    with transactions.begin('desktop-input', 30, actor, expected_connection=connection_id,
                                            require_open=False) as lease:
                        context.check()
                        lease.check()
                        session['needs_observation'] = True
                        try:
                            reservation_activity(session['config'], 'running')
                            lease.check()
                            if clipboard_session is not None:
                                self._clipboard_attachment(session, device, connection_id)
                            context.issued(receipt)
                            if clipboard_session is not None:
                                result = session['provider'].clipboard_write(payload['text'])
                            else:
                                result = session['provider'].input(dict(action=action, **{k: payload[k] for k in fields}))
                            context.check()
                            lease.check()
                            if clipboard_session is not None:
                                self._clipboard_attachment(session, device, connection_id)
                            if result.get('ok') is not True:
                                raise ValueError()
                            reservation_activity(session['config'], 'idle')
                        except Exception:
                            # Another observer must not revive pre-input frames
                            # by clearing the shared needs_observation flag.
                            session['frames'].clear()
                            try:
                                reservation_activity(session['config'], 'unknown')
                            except TaskError:
                                pass
                            context.store.update(context.id, result=receipt)
                            raise TaskError('图形输入结果未知，请先截图核对，不要重放输入', 502) from None
                        session['needs_observation'] = False
                        context.mark_outcome('acknowledged')
                        return {**receipt, 'input_result': 'sent',
                                'application_result': 'clipboard-only' if clipboard_session is not None else 'observe-screen'}
        # Task lookups apply the caller's board connection scope. Keep the
        # desktop session identifier in the receipt, separate from that scope.
        task = self.manager.tasks.start('desktop-input', actor, client_id,
            [{'serial': serial, 'connection_id': connection_id}], run,
            request_id=payload.get('request_id'), input_digest=digest, tracks_outcome=True)
        return {'task': task}

    def close_session(self, session):
        with session['lock']:
            already_closed = session['closed']
            session['closed'] = True
            live = session.get('live_channel')
        if live is not None:
            # The live channel owns any held keys. Let it perform bounded UP
            # cleanup before the existing provider transport is closed.
            live.request_stop()
        with session['lock']:
            try:
                if session['provider'] is not None:
                    session['provider'].close()
                    if not already_closed and ('usb_vnc_argv' in session['config'] or 'usb_rdp_endpoint' in session['config']):
                        self.setup.log_activity(session['serial'], session['actor'], 'desktop-adb', 'USB 桌面通道已关闭')
            finally:
                self.release_input(session)
                with self.lock:
                    self.sessions.pop(session['id'], None)

    def close_reserved(self, serial, sid, actor):
        with self.lock:
            session = self.sessions.get(sid)
        if session and session['reserved'] and session['serial'] == serial and session['actor'] == actor:
            self.close_session(session)

    def close_actor(self, actor=None):
        with self.lock:
            rows = [s for s in self.sessions.values() if actor is None or s['actor'] == actor]
        for session in rows:
            self.close_session(session)
        return len(rows)

    def execute(self, route, device, actor, payload, *, collaborator=None, maintainer=False):
        try:
            client_id = request_client_id(payload) if actor == 'web' else ''
            if not isinstance(client_id, str) or not re.fullmatch(r'[A-Za-z0-9_-]{0,80}', client_id):
                raise TaskError('invalid desktop client')
            if route in ('quick-open', 'login-stage') and actor != 'web' and (
                    not maintainer or not payload.get('connection_id')):
                raise TaskError('自动连接需要单板维护授权和当前连接', 403)
            if route == 'sessions':
                result = self.list(device, actor, maintainer=maintainer)
            elif route == 'preview':
                if actor != 'web' and not maintainer:
                    raise TaskError('旁观桌面需要网页协作权限或单板维护授权', 403)
                if not payload.get('serial') or not payload.get('connection_id'):
                    raise TaskError('旁观桌面需要确认板号和当前连接')
                result = self.preview(device, payload.get('connection_id'))
            elif route == 'discover':
                endpoint = None
                if any(key in payload for key in ('host', 'port', 'provider')):
                    if actor != 'web':
                        raise TaskError('Agent 只能检测该设备已识别的 IP 和固定端口', 403)
                    from .desktop_setup import checked_host
                    port, provider = payload.get('port'), payload.get('provider')
                    if type(port) is not int or not 1 <= port <= 65535 or provider not in ('vnc', 'rdp'):
                        raise TaskError('请选择 VNC／RDP 并填写有效端口')
                    endpoint = (checked_host(payload.get('host')), port, provider)
                result = self.setup.discover(device, endpoint)
            elif route == 'configure':
                if actor != 'web':
                    raise TaskError('只有网页操作者可以配置桌面连接', 403)
                result = self.setup.configure(device, payload)
            elif route == 'login-stage':
                session = self.get(device, payload.get('sid'), actor, client_id)
                if (session['actor'] != actor or session['client_id'] != client_id
                        or session['login_stage'] not in ('initial', 'finishing')):
                    raise TaskError('仅首次设置的当前操作者可以查询登录状态', 403)
                if session['connection_id'] != device.connection_id:
                    raise TaskError('板卡接线已变化，请重新打开桌面', 409)
                source = {'actor': actor} if actor != 'web' else {}
                _, stage = self.setup.quick_config(device, self.book.boards.get(device.serial), stage_only=True, **source)
                if session['connection_id'] != device.connection_id:
                    raise TaskError('板卡接线已变化，请重新打开桌面', 409)
                result = {'login_stage': stage}
            elif route == 'quick-open':
                system_login = payload.get('system_login', False)
                if type(system_login) is not bool:
                    raise TaskError('system_login 必须为布尔值')
                options = {'collaborator':collaborator} if collaborator else {}
                result = self.open(device, actor, client_id, quick=True, system_login=system_login,
                                   expected_connection=payload.get('connection_id'), maintainer=maintainer, **options)
            elif route == 'open':
                options = {'collaborator':collaborator} if collaborator else {}
                result = self.open(device, actor, client_id, maintainer=maintainer, **options)
            elif route == 'reserved-open':
                initial_setup = payload.get('initial_setup', False)
                system_login = payload.get('system_login', False)
                if type(initial_setup) is not bool or type(system_login) is not bool or initial_setup and system_login:
                    raise TaskError('请选择一个有效的预留桌面阶段')
                result = self.open(device, actor, client_id, reserved_id=payload['sid'],
                                   initial_setup=initial_setup, system_login=system_login)
            elif route in ('frame', 'reserved-frame'):
                result = self.frame(device, payload.get('sid'), actor, client_id, maintainer=maintainer)
            elif route == 'clipboard':
                return self.clipboard(device, payload, actor, client_id, maintainer=maintainer)
            elif route in ('input', 'reserved-input'):
                return response(202, self.input(device, payload, actor, client_id, reserved=route == 'reserved-input'))
            elif route == 'close':
                session = self.get(device, payload.get('sid'), actor, client_id)
                expected = payload.get('connection_id')
                if expected and device.connection_id != expected:
                    raise TaskError('板卡接线已变化，请重新核对原桌面会话', 409)
                other_controller = actor == 'web' and (session['actor'] != actor or session['client_id'] != client_id)
                if other_controller and payload.get('takeover') is not True:
                    raise TaskError('其他页面或 Agent 的桌面连接需要人工明确断开', 403)
                self.close_session(session)
                if other_controller:
                    self.setup.log_activity(session['serial'], actor, 'desktop-disconnect-previous', session['id'])
                result = {'ok': True}
            else:
                raise TaskError('unknown desktop route', 404)
            return response(200, result)
        except (TaskError, TransactionError) as error:
            result = {'error': str(error), 'code': getattr(error, 'code', 'desktop-error')}
            if isinstance(getattr(error, 'details', None), dict):
                result['details'] = error.details
            if getattr(error, 'login_stage', ''):
                result['login_stage'] = error.login_stage
            return response(error.status, result)
        except Exception:
            return response(502, {'error': '远程桌面不可用，请检查服务端连接；输入结果不明时先截图核对'})
