"""Collector API served only on the local Unix socket."""
import base64
from contextlib import nullcontext
import http.server
import json
import os
import re
import shutil
import sqlite3
import threading
import sys
import time
from urllib.parse import urlparse, parse_qs, quote

from . import platform_tools
from .compat import LegacyRequest
from .collaboration import identification_batch
from .config import BASE, BY_PATH, LOG_ROOT, RESCUE_BIN
from .transport import try_rescue
from .log_archive import read_epoch, search_epochs
from .boot_compare import compare_boots
from .adb_native import guarded_com_write_enabled
from .actions import DeviceActions, capabilities
from .queries import ArchiveQueries, ArchiveDownload, SessionQueries, open_archive
from . import __version__
from .results import response as api_response
from .transactions import transactions_for, TransactionError
from .maintenance import disk_status, diagnostic_summary, usb_serial_warnings
from .task_actions import TaskActions
from .board_links import task_handler
from .artifact_actions import ArtifactActions, body_limit
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError
from .flash_tasks import FlashActions
from .httpd import TERMINAL_STREAM_LIMIT, admit_terminal_stream
from .request_json import load_object
from .request_client import client_scope, read_client_id, request_client_id
from .station_queries import DEVICE_MAINTAINER_HEADER
from .collaboration import BOARD_METADATA_WRITES
from .terminal_backend import screen_for, terminal_payload
from .port_history import HISTORY_DENIED, HISTORY_UNAVAILABLE, parse_limit, resolve_alias, single

# Worded like the owner-route refusal of the control plane.
IDENTIFY_BATCH_DENIED = '只有主访问凭证可以批量识别槽位'

MGR = None  # Direct-handler fixtures may inject a manager; production uses server.manager.
STARTED = time.time()

class Handler(LegacyRequest, http.server.BaseHTTPRequestHandler):
    server_version = 'decklab-collector/' + __version__

    @property
    def manager(self):
        server = getattr(self, 'server', None)
        if server is not None and hasattr(server, 'manager'):
            return server.manager
        return MGR

    def _session_events(self, q):
        """Stream one session's byte offsets; reconnect resumes via Last-Event-ID."""
        d = self._dev(q)
        if not d:
            return self._json(404, {'error': 'no such device'})
        sid = (q.get('sid') or ['serial'])[0]
        stream = d if sid == 'serial' else d.get_session(sid)
        if not stream:
            return self._json(404, {'error': 'no such session'})
        try:
            off = int(self.headers.get('Last-Event-ID') or (q.get('off') or ['0'])[0])
            terminal_revision = int((q.get('terminal_rev') or ['0'])[0])
            if off < 0 or terminal_revision < 0:
                raise ValueError
        except ValueError:
            return self._json(400, {'error': 'bad offset'})
        expected_key = d.key
        expected_connection = self._read_guard[1]
        if not self._read_current():
            return self._json(404, {'error': 'device connection changed'})
        if not admit_terminal_stream(self):
            return self._json(503, TERMINAL_STREAM_LIMIT)
        self.close_connection = True
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream; charset=utf-8')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Accel-Buffering', 'no')
        self.send_header('Connection', 'close')
        self.end_headers()
        self.wfile.flush()
        initial = last_owner = object()
        unavailable = object()
        last_terminal = object()
        keepalive = time.monotonic()
        try:
            while d.key == expected_key and d.connection_id == expected_connection:
                terminal = screen_for(stream)
                if sid == 'serial':
                    # read() returns queued bytes immediately. Read ownership
                    # once after each byte or quiet-state poll.
                    wait = 0 if last_owner is initial else 1
                else:
                    state = terminal.metadata() if hasattr(terminal, 'metadata') else None
                    wait = 0 if last_owner is initial or state != last_terminal else 1
                new_off, data, alive = stream.read(off, wait=wait)
                if d.connection_id != expected_connection or d.key != expected_key:
                    break
                try:
                    owner = transactions_for(d).ownership() if sid == 'serial' else None
                except TransactionError as error:
                    if error.status != 503 or error.code != 'lease-worker-unavailable':
                        raise
                    # Ownership is optional metadata. Keep the byte stream live
                    # and resend the next confirmed owner, even if unchanged.
                    owner = unavailable
                if d.connection_id != expected_connection or d.key != expected_key:
                    break
                state = terminal.metadata() if hasattr(terminal, 'metadata') else None
                if data or not alive or owner != last_owner or state != last_terminal:
                    payload = {'sid': sid, 'key': d.key, 'off': new_off, 'alive': alive,
                               'data_b64': base64.b64encode(data).decode('ascii')}
                    if sid == 'serial':
                        payload['dev'] = d.dev
                        terminal = getattr(d, 'terminal', None)
                        payload['terminal_geometry'] = getattr(terminal, 'geometry', None)
                        payload['terminal_initial_geometry'] = terminal.geometry_at(new_off - len(data)) if terminal else None
                        if owner is not unavailable:
                            payload['input_owner'] = owner
                    else:
                        payload['ip'] = stream.ip
                    terminal_payload(stream, payload, off, screen=(q.get('screen') or [''])[0] == '1',
                                     revision=terminal_revision, actor=self.headers.get('X-DeckLab-Actor') or 'web',
                                     client_id=(q.get('client_id') or [''])[0])
                    new_off = payload['off']
                    last_terminal = state
                    terminal_revision = (last_terminal or {}).get('revision', 0)
                    last_owner = owner
                    body = json.dumps(payload, ensure_ascii=False).encode('utf-8')
                    if d.connection_id != expected_connection or d.key != expected_key:
                        break
                    self.wfile.write(b'id: %d\ndata: ' % new_off + body + b'\n\n')
                    self.wfile.flush()
                    off = new_off
                    if not alive:
                        break
                else:
                    # read(0) intentionally returns immediately for snapshots;
                    # wait on the producer condition to avoid a busy SSE loop.
                    if off == 0:
                        with stream.cv:
                            if stream.fd is not None and not stream.buf:
                                stream.cv.wait(1 if sid == 'serial' else 10)
                    if time.monotonic() - keepalive >= 10:
                        self.wfile.write(b': keepalive\n\n')
                        self.wfile.flush()
                        keepalive = time.monotonic()
        except (BrokenPipeError, ConnectionResetError, OSError):
            pass

    def _read_current(self):
        guard = getattr(self, '_read_guard', None)
        return guard is None or guard[0].connection_id == guard[1]

    def _json(self, code, payload):
        if not self._read_current():
            code, payload = 404, {'error': 'device connection changed', 'code': 'not-found'}
        payload = api_response(code, payload).payload
        if getattr(self, 'response_key', None):
            payload = dict(payload, key=self.response_key)
        body = json.dumps(payload, ensure_ascii=False).encode('utf-8')
        self.send_response(code)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Cache-Control', 'no-store')
        if 'tasks' in payload or 'task' in payload or 'events' in payload and 'details' in payload:
            self.send_header('X-DeckLab-Task-Scope', '2')
        self.end_headers()
        self.wfile.write(body)

    def _dev(self, q):
        key = (q.get('key') or [''])[0]
        self.response_key = key
        device = self.manager.resolve(key)
        generation = device.connection_id if device else None
        if device and q.get('serial') and q['serial'][0] != device.serial:
            return None
        expected = self.headers.get('X-DeckLab-Connection') or (q.get('connection_id') or [''])[0]
        if device and expected and generation != expected:
            return None
        if device and self.headers.get('X-DeckLab-Connection') and (
                not device.present or device.fd is None or device.stop.is_set()):
            return None
        if device and getattr(self, '_reading', False):
            self._read_guard = (device, generation)
        return device

    def _archives(self):
        return ArchiveQueries(self.manager, log_root=LOG_ROOT, reader=read_epoch,
                              searcher=search_epochs, comparator=compare_boots, batch_owner=self._batch_owner())

    def _download_log(self, path, name):
        """Stream one validated regular archive file without loading it into RAM."""
        try:
            source = open_archive(path)
        except OSError:
            return self._json(404, {'error': 'log unavailable'})
        with source:
            if not self._read_current():
                return self._json(404, {'error': 'device connection changed'})
            size = os.fstat(source.fileno()).st_size
            ascii_name = ''.join(char if 32 <= ord(char) < 127 and char not in '"\\'
                                 else '_' for char in name)
            self.send_response(200)
            self.send_header('Content-Type', 'text/plain; charset=utf-8')
            self.send_header('Content-Disposition', 'attachment; filename="%s"; filename*=UTF-8\'\'%s'
                             % (ascii_name, quote(name)))
            self.send_header('Content-Length', str(size))
            self.send_header('Cache-Control', 'no-store')
            self.end_headers()
            while self._read_current():
                chunk = source.read(65536)
                if not chunk or not self._read_current():
                    break
                self.wfile.write(chunk)

    def _board_driver_components(self, write=False):
        if self.headers.get('X-DeckLab-Actor', 'web') != 'web':
            return self._json(403, {'error': '需要主访问凭证才能管理板控插件'})
        try:
            from .driver_components import market_request
        except ModuleNotFoundError as error:
            if error.name != 'decklab_core.driver_components':
                raise
            reason = '当前工位版本尚未提供板控插件在线安装，请升级工位安装包。'
            if write:
                return self._json(409, {'error': reason})
            return self._json(200, {'available': False, 'plugins': [], 'unavailable_reason': reason})
        result = market_request(BASE, self.headers, self.rfile if write else None)
        return self._json(result.status, result.payload)

    def _port_history(self, q):
        try:
            port, serial, alias = single(q, 'port'), single(q, 'serial'), single(q, 'alias')
            limit = parse_limit(q.get('limit'))
        except ValueError:
            return self._json(400, {'error': '接口历史查询参数无效'})
        if bool(port) + bool(serial) + bool(alias) != 1:
            return self._json(400, {'error': '请指定接口别名、接口或序列号之一'})
        # Other owner-only collector routes treat a missing X-DeckLab-Owner as
        # primary access, because every control plane that knows them sends
        # the header. This route is new: an older control plane forwards a
        # share-link request here without X-DeckLab-Owner or X-DeckLab-Actor.
        # Only the control plane that knows this route sends the header, so a
        # request without it is never primary access.
        owner = self.headers.get('X-DeckLab-Owner')
        connection = self.headers.get('X-DeckLab-Connection') or ''
        if owner not in ('0', '1'):
            return self._json(403, {'error': HISTORY_DENIED})
        if connection:
            # Connection-scope grants may name only the serial of their live
            # attachment; the port and alias forms reveal station layout.
            if owner != '0' or port or alias or not serial:
                return self._json(403, {'error': HISTORY_DENIED})
            own = next((device.serial for device in self.manager.all_devices()
                        if device.connection_id == connection and device.serial), '')
            if own != serial:
                return self._json(403, {'error': HISTORY_DENIED})
        elif self.headers.get('X-DeckLab-Actor', 'web') != 'web':
            if owner != '0' or port or alias or not serial:
                return self._json(403, {'error': HISTORY_DENIED})
        elif owner != '1':
            return self._json(403, {'error': HISTORY_DENIED})
        registry = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
        if registry is None or getattr(registry, 'supports_board', False) is not True:
            return self._json(409, {'error': HISTORY_UNAVAILABLE})
        if alias:
            from .port_aliases import PortAliases
            try:
                port = resolve_alias(PortAliases(BASE).mapping(), alias)
            except (OSError, ValueError):
                return self._json(503, {'error': '接口别名读取失败'})
            if not port:
                return self._json(200, {'intervals': []})
        try:
            intervals = registry.port_history(port=port, serial=serial, limit=limit)
        except RegistryUnavailable:
            return self._json(409, {'error': HISTORY_UNAVAILABLE})
        except TaskError as error:
            return self._json(getattr(error, 'status', 503), {'error': str(error)})
        return self._json(200, {'intervals': intervals})

    def do_GET(self):
        self.response_key = None
        self._reading, self._read_guard = True, None
        u = urlparse(self.path)
        route, q = u.path, parse_qs(u.query)

        if route == '/api/local-update-lease' and getattr(self.server, 'local_package_updates', False):
            from .linux_update import grant_collector_lease
            return grant_collector_lease(self)

        if route == '/api/settings-health':
            return self._json(200, {'revision': getattr(self.server, 'settings_revision', None),
                                    'wiring_revision': getattr(getattr(self.manager, 'control_slots', None), 'active_revision', None),
                                    'restarting': getattr(self.server, 'restart_requested', False)})

        if route == '/api/plugins/board-control':
            return self._board_driver_components()

        if route == '/api/capabilities':
            result = capabilities()
            registry = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
            if sys.platform.startswith('linux') and getattr(registry, 'supports_board', False) is True:
                result.payload['features']['serial_reconnect_task'] = True
            # A USB-only download is only usable when the Go owner advertises
            # its ready flag; an older owner rejects the request field after
            # the collector already admitted it. The page hides the entry.
            if getattr(registry, 'supports_board', False) is True:
                from .native_usb_download import available as usb_only_download
                result.payload['features']['usb_only_download'] = usb_only_download(self.manager.tasks)
            return self._json(result.status, result.payload)

        if self.manager is None:
            return self._json(503, {'error': 'collector manager unavailable'})

        if route == '/api/desktop/stream':
            device = self._dev(q)
            if device is None:
                return self._json(404, {'error': 'no such device'})
            from .desktop_stream import serve
            from .websocket_io import WSHandshakeError
            try:
                return serve(self, device, (q.get('sid') or [''])[0],
                             self.headers.get('X-DeckLab-Actor', 'web'), (q.get('client_id') or [''])[0])
            except (TaskError, TransactionError, WSHandshakeError) as error:
                code = getattr(error, 'code', 'desktop-stream-rejected')
                return self._json(getattr(error, 'status', 400), {'error': str(error),
                    'code': code if isinstance(code, str) else 'desktop-stream-rejected'})

        if route in ('/api/image-catalog', '/api/image-library'):
            try:
                from .image_catalog import catalog, library, mark_downloads
                actor = self.headers.get('X-DeckLab-Actor', 'web')
                if route == '/api/image-library':
                    grouped = q.get('group') == ['fastboot-sequences']
                    result = library(self.manager, actor, (q.get('serial') or [None])[0],
                                     history=q.get('history') == ['1'], group_sequences=grouped,
                                     sequence_owner=self._flash_actions(actor).sequence_owner if grouped else None)
                else:
                    result = catalog((q.get('source') or ['public'])[0], (q.get('path') or [''])[0],
                                     (q.get('refresh') or [''])[0] == '1')
                    mark_downloads(self.manager, result, actor, (q.get('serial') or [''])[0])
                return self._json(200, result)
            except (TaskError, OSError, ValueError) as error:
                return self._json(getattr(error, 'status', 503), {'error': str(error) if isinstance(error, TaskError) else '镜像商店暂不可用'})

        if route == '/api/team-test-cases':
            agent = self.headers.get('X-DeckLab-Actor', 'web') != 'web'
            from .team_cases import TeamCases
            try:
                platform = TeamCases.configured()
                if (q.get('view') or [''])[0] == 'round':
                    from .team_run import round_evidence
                    device = self._dev(q)
                    if not device or not device.serial or q.get('serial') != [device.serial]:
                        raise TaskError('请选择原任务的板卡', 404)
                    evidence = round_evidence(self.manager.tasks.store, device, platform,
                        (q.get('task_id') or [''])[0], TeamCases.number((q.get('round') or [''])[0]),
                        self.headers.get('X-DeckLab-Actor', 'web'))
                    return self._json(200, evidence)
                if not platform:
                    return self._json(200, {'configured': False})
                view = (q.get('view') or [''])[0]
                if agent and view not in ('cases', 'detail'):
                    raise TaskError('Agent 可查询团队用例列表和详情', 403)
                scoped_list = view == 'cases' and q.get('key') and q.get('connection_id')
                if agent or view == 'retry' or (view == 'detail' and q.get('key')) or scoped_list:
                    from .team_run import board_mapping, retry_context
                    device = self._dev(q)
                    needs_serial = agent or view in ('retry', 'detail')
                    if (not device or not device.present or q.get('connection_id') != [device.connection_id]
                            or (needs_serial and not device.serial)):
                        raise TaskError('当前板卡连接已变化', 409)
                    mapped = None
                    if needs_serial:
                        mapped = board_mapping(platform, device.serial) is not None
                        if agent and not mapped:
                            raise TaskError('当前板卡尚未接入 TitanX 工位', 403)
                    if view == 'retry':
                        ref = {key: (q.get(key) or [''])[0] for key in ('plan_id', 'job_id', 'record_id')}
                        origin = retry_context(platform, device.serial, ref)
                        result = platform.browse({'view': ['detail'], 'id': [str(origin['case_id'])]})
                        result['retry_of'] = origin
                        result['adb_receipts'] = self.manager.tasks.store.titanx_case_receipts(
                            device.serial, origin['job_id'], result['case']['code'], origin['round'])
                        result['ssh_receipts'] = self.manager.tasks.store.titanx_case_receipts(
                            device.serial, origin['job_id'], result['case']['code'], origin['round'], 'ssh-command')
                        result['serial_receipts'] = self.manager.tasks.store.titanx_case_receipts(
                            device.serial, origin['job_id'], result['case']['code'], origin['round'], 'serial-command')
                    else:
                        result = platform.browse(q)
                    if mapped is not None:
                        result['mapped'] = mapped
                else:
                    result = platform.browse(q)
                return self._json(200, result)
            except TaskError as error:
                return self._json(error.status, {'error': str(error)})

        if route == '/api/board-test-cases':
            actor = self.headers.get('X-DeckLab-Actor', 'web')
            scoped = actor != 'web'
            if scoped and self.headers.get_all(DEVICE_MAINTAINER_HEADER) != ['1']:
                return self._json(403, {'error': '读取本地用例需要工位管理员或单板维护授权'})
            try:
                if q.get('view') == ['round']:
                    from .board_case_rounds import local_round_evidence
                    device = self._dev(q)
                    if not device or not device.serial or q.get('serial') != [device.serial]:
                        raise TaskError('请选择原任务的板卡', 404)
                    evidence = local_round_evidence(self.manager, device.serial,
                        (q.get('task_id') or [''])[0], (q.get('round') or [''])[0], actor=actor)
                    return self._json(200, evidence)
                from .board_cases import case_availability, library
                owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
                if not scoped:
                    return self._json(200, library(self.manager.store, registry_owner=owner))
                device = self._dev(q)
                if not device or not device.serial or not device.present or q.get('connection_id') != [device.connection_id]:
                    raise TaskError('请选择授权板卡的当前连接', 409)
                if owner is None or not owner.supports_board:
                    raise TaskError('单板维护者运行本地用例需要 Go 工位后端', 409)
                result = library(self.manager.store, registry_owner=owner, include_definitions=False)
                result.update(case_availability(self.manager, device))
                return self._json(200, result)
            except TaskError as error:
                return self._json(error.status, {'error': str(error)})
            except (OSError, sqlite3.Error):
                return self._json(503, {'error': '读取用例或轮次归档失败'})

        if route == '/api/port-aliases':
            if not self._web_owner():
                return self._json(403, {'error': '接口别名仅限主访问身份'})
            try:
                from .port_aliases import PortAliases
                return self._json(200, PortAliases(BASE).snapshot())
            except (ValueError, OSError):
                return self._json(503, {'error': '接口别名读取失败'})

        if route == '/api/port-history':
            return self._port_history(q)

        if route == '/api/device-preferences':
            if self.headers.get('X-DeckLab-Actor', 'web') != 'web':
                return self._json(403, {'error': '设备偏好仅限主访问身份'})
            try:
                from .device_preferences import snapshot
                return self._json(200, snapshot(self.manager))
            except (ValueError, sqlite3.Error, OSError):
                return self._json(503, {'error': '设备偏好读取失败'})

        if route == '/api/diagnostics':
            return self._json(200, diagnostic_summary(self.manager, LOG_ROOT, STARTED))

        if route in ('/api/artifact', '/api/artifact-download'):
            actions = ArtifactActions(self.manager)
            artifact_id = (q.get('id') or [''])[0]
            actor, serial = self.headers.get('X-DeckLab-Actor', 'web'), (q.get('serial') or [None])[0]
            if route == '/api/artifact':
                result = actions.metadata(artifact_id, actor, serial)
                return self._json(result.status, result.payload)
            try:
                row, source = actions.download(artifact_id, actor, serial)
            except (TaskError, OSError) as error:
                return self._json(getattr(error, 'status', 503), {'error': str(error)})
            with source:
                start, length = 0, row['size']
                requested_range = self.headers.get('Range')
                if requested_range is not None:
                    bounds = re.fullmatch(r'bytes=([0-9]{1,18})-([0-9]{1,18})', requested_range)
                    if not bounds:
                        return self._json(416, {'error': 'invalid artifact byte range'})
                    start, last = map(int, bounds.groups())
                    last = min(last, row['size'] - 1)
                    if start > last:
                        return self._json(416, {'error': 'artifact byte range is outside the file'})
                    length = last - start + 1
                name = row['name']
                fallback = ''.join(char if 32 <= ord(char) < 127 and char not in '"\\' else '_' for char in name)
                self.send_response(206 if requested_range is not None else 200)
                self.send_header('Content-Type', 'application/octet-stream')
                self.send_header('Content-Disposition', 'attachment; filename="%s"; filename*=UTF-8\'\'%s'
                                 % (fallback, quote(name)))
                self.send_header('Content-Length', str(length))
                if requested_range is not None:
                    self.send_header('Content-Range', f"bytes {start}-{last}/{row['size']}")
                else:
                    self.send_header('X-Checksum-SHA256', row['sha256'])
                self.send_header('Cache-Control', 'no-store')
                self.end_headers()
                if requested_range is None:
                    shutil.copyfileobj(source, self.wfile, length=65536)
                else:
                    source.seek(start)
                    while length and (chunk := source.read(min(65536, length))):
                        self.wfile.write(chunk)
                        length -= len(chunk)
            return

        if route in ('/api/tasks', '/api/task'):
            try:
                limit = int((q.get('limit') or ['20'])[0])
                offset = int((q.get('offset') or ['0'])[0])
            except ValueError:
                return self._json(400, {'error': 'invalid task pagination'})
            task_id = (q.get('id') or [None])[0] if route == '/api/task' else None
            request_id = (q.get('request_id') or [None])[0] if route == '/api/task' else None
            if route == '/api/task' and (bool(task_id) == bool(request_id)):
                return self._json(400, {'error': 'specify one task id or request_id'})
            actor = self.headers.get('X-DeckLab-Actor', 'web')
            if request_id and actor == 'web':
                actor = (q.get('lookup_actor') or ['web'])[0]
                if not actor or len(actor) > 80:
                    return self._json(400, {'error': 'invalid lookup_actor'})
            connection_scope = self.headers.get('X-DeckLab-Connection')
            serial = (q.get('serial') or [None])[0]
            principal = None
            if task_id and not connection_scope:
                from . import maintainer_recovery as recovery
                try:
                    principal = recovery.principal_from(self.headers, actor)
                except TaskError as error:
                    return self._json(error.status, {'error': str(error)})

            actions = TaskActions(self.manager, batch_owner=self._batch_owner())

            def query(reader):
                return actions.query(task_id, reader, serial, limit, offset,
                                     connection_scope or (q.get('connection_id') or [None])[0],
                                     (q.get('target_serial') or [None])[0],
                                     (q.get('target_id') or [None])[0], request_id=request_id,
                                     flash_history=q.get('category') == ['flashing'],
                                     file_transfer_history=q.get('category') == ['file-transfer'],
                                     connection_scope=bool(connection_scope))
            result = query(actor)
            if (result.status == 404 and principal is not None and principal['serial'] in ('', serial)
                    and actor != 'web'):
                # A maintainer reviews another actor's task on its boards only
                # while that task still waits for recovery.
                owned = query('web')
                task = owned.payload.get('task') if owned.status == 200 else None
                if task and recovery.task_serials(task) and recovery.awaits_recovery(task) and (
                        not principal['serial'] or recovery.task_serials(task) == [principal['serial']]):
                    result = owned
            return self._json(result.status, result.payload)

        if route == '/api/input-owner':
            device = self._dev(q)
            if not device:
                return self._json(404, {'error': 'no such device'})
            if q.get('scope') == ['serial']:
                return self._json(200, {'input_owner': transactions_for(device).ownership()})
            from .board_ownership import ownership_for
            ownership = ownership_for(self.manager)
            return self._json(200, {'input_owner': ownership.current(device.serial) if ownership else None,
                                   'execution_scope': 'collector', 'cross_platform_exclusive': False})

        if route == '/api/health':
            registry = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
            health = registry.health() if callable(getattr(registry, 'health', None)) else {'state': 'ok'}
            if registry is not None and not registry.available():
                return self._json(503, {'ok': False, 'role': 'collector', 'registry_owner': 'go',
                                        'registry': dict(health, state='degraded'),
                                        'error': 'station registry unavailable'})
            storage = disk_status(LOG_ROOT, self.manager.maintenance.policy)
            devices = self.manager.all_devices()
            log_errors = []
            for device in devices:
                if isinstance(getattr(device, 'log_error', ''), str) and device.log_error:
                    log_errors.append({'key': device.key, 'kind': 'serial', 'error': device.log_error})
                with device.sessions_lock:
                    sessions = device.ssh_sessions
                    sessions = list(sessions.values()) if isinstance(sessions, dict) else []
                for session in sessions:
                    if getattr(session, 'log_error', ''):
                        log_errors.append({'key': device.key, 'kind': 'ssh',
                                           'sid': session.sid, 'error': session.log_error})
            return self._json(200, {'ok': True, 'role': 'collector', 'pid': os.getpid(),
                                    'registry_owner': 'go' if registry is not None else 'python', 'registry': health,
                                    'version': __version__,
                                    'started': STARTED, 'uptime': time.time() - STARTED,
                                    'devices': len(devices),
                                    'online': sum(bool(d.serial and d.present) for d in devices),
                                    'pending': sum(bool(not d.serial and d.present) for d in devices),
                                    'offline': sum(not d.present for d in devices),
                                    'disk_total': storage.get('total', 0), 'disk_free': storage.get('free', 0),
                                    'storage': storage,
                                    'retention': self.manager.maintenance.snapshot(),
                                    'logging_ok': not log_errors, 'log_errors': log_errors})

        if route == '/api/usb-topology':
            from .usb_topology import usb_tree
            return self._json(200, usb_tree(self.manager))

        if route == '/api/usb-throughput':
            from .usb_throughput import usb_throughput
            return self._json(200, usb_throughput(self.manager))

        if route == '/api/board-usage-history':
            from .board_usage import USAGE_WINDOWS
            if self.headers.get('X-DeckLab-Connection'):
                return self._json(403, {'error': 'Performance history requires board access'})
            device = self._dev(q)
            serial = device.serial if device else None
            if not serial or q.get('serial', [serial])[0] != serial:
                return self._json(404, {'error': 'no such board'})
            window = q.get('range', ['hour'])[0]
            if window not in USAGE_WINDOWS:
                return self._json(400, {'error': 'invalid performance history range'})
            try:
                end = float(q['end'][0]) if 'end' in q else None
                return self._json(200, self.manager.board_usage.history_window(serial, window, end=end))
            except ValueError:
                return self._json(400, {'error': 'invalid performance history end time'})
            except (TaskError, sqlite3.Error):
                return self._json(503, {'error': '性能历史暂不可读取', 'code': 'board-usage-unavailable'})

        if route == '/api/devices':
            from .board_links import board_links_many
            from .flash_discovery import historical_serial_evidence
            from .flash_tasks import configured_flash_book
            from .port_aliases import PortAliases, annotate_devices
            from .uart_native import UartDiscoveryError
            from .usb_topology import device_wiring
            devices = self.manager.all_devices()
            # A damaged alias file must not take the device list down.
            try:
                aliases = PortAliases(BASE).mapping()
            except (ValueError, OSError):
                aliases = {}
            devs = []
            observations = []
            actor = self.headers.get('X-DeckLab-Actor') or 'web'
            connection_only = bool(self.headers.get('X-DeckLab-Connection'))
            try:
                book = configured_flash_book(self.manager) if not connection_only else None
            except (OSError, ValueError):
                book = None
            browser_archive = actor == 'web' and not connection_only
            owner = (browser_archive and self.headers.get('X-DeckLab-Owner') == '1'
                     and not self.headers.get('X-DeckLab-Grant-Generation'))
            candidate = getattr(self.manager, 'port_candidate', None)
            registry = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
            inventory = getattr(registry, 'inventory_reads', None)
            with inventory() if inventory else nullcontext():
                for device in devices:
                    snapshot = device.snapshot()
                    proof = getattr(device, 'flash_serial_evidence', None)
                    if (not connection_only and isinstance(proof, dict) and proof.get('serial')
                            and proof['serial'] == snapshot.get('serial')):
                        snapshot['serial_evidence'] = proof
                    snapshot.pop('port_candidate', None)
                    if owner and candidate and snapshot.get('state') == 'pending':
                        hint = candidate(device)
                        if hint:
                            snapshot['port_candidate'] = hint
                    if browser_archive and snapshot.get('serial') and snapshot.get('recent_output') == []:
                        snapshot['recent_output'] = device.archived_output(snapshot['serial'])
                    snapshot['usb_wiring'] = device_wiring(self.manager, device, snapshot)
                    devs.append(snapshot)
                    observations.append((device, snapshot))
                try:
                    links = board_links_many(self.manager, observations, actor, book, connection_only=connection_only)
                except UartDiscoveryError as error:
                    return self._json(503, {'error': str(error)})
            # An empty inventory has no row to signal a slow or lost owner.
            # These checks use local state and never dispatch a registry request.
            degraded = any(row.get('registry_degraded') for row in devs)
            if callable(getattr(registry, 'health', None)):
                degraded = degraded or registry.health()['state'] == 'degraded' or not registry.available()
            for snapshot, board in zip(devs, links):
                snapshot['links'] = board
                # The cached probe may outlive its USB observation. Downgrade only
                # this response, never the shared proof or an archived receipt.
                proof = snapshot.get('serial_evidence')
                if proof and proof.get('verified') and (degraded or not snapshot.get('flash_mode_current')):
                    snapshot['serial_evidence'] = historical_serial_evidence(proof)
                if degraded:
                    snapshot.update(registry_degraded=True, input_owner=None, operation=None)
                    for link in board.values():
                        link['capabilities'] = []
            annotate_devices(devs, aliases)
            devs.sort(key=lambda x: x['key'])
            return self._json(200, {'devices': devs, 'registry_degraded': degraded, 'by_path': BY_PATH,
                                    'storage': disk_status(LOG_ROOT, self.manager.maintenance.policy),
                                    'usb_serial_warnings': usb_serial_warnings(),
                                    'server_time': time.time()})

        if route in ('/api/desktop/sessions', '/api/desktop/frame', '/api/desktop/preview'):
            device = self._dev(q)
            if not device:
                return self._json(404, {'error': 'no such device'})
            # The authenticated Web proxy sets this only for a single-board maintainer.
            maintainer = self.headers.get_all('X-DeckLab-Desktop-Maintainer') == ['1']
            result = self.manager.desktop.execute(route.rsplit('/', 1)[1], device,
                self.headers.get('X-DeckLab-Actor') or 'web', {k: v[0] for k, v in q.items()},
                maintainer=maintainer)
            return self._json(result.status, result.payload)
        if route == '/api/hardware':
            device = self._dev(q)
            if not device:
                return self._json(404, {'error': 'no such device'})
            actor = self.headers.get('X-DeckLab-Actor') or 'web'
            hardware = self.manager.hardware
            if q.get('adb_binding') == ['1'] or q.get('adb_discovery') == ['start']:
                if not q.get('serial', [''])[0] or not q.get('connection_id', [''])[0]:
                    return self._json(400, {'error': 'USB 接线查询需要确认板号和当前连接'})
                from .board_cases import adb_binding
                try:
                    if q.get('adb_discovery') == ['start']:
                        return self._json(200, {'adb_scan': self.manager.adb_discovery.start()})
                    if 'adb_scan' in q:
                        scan = self.manager.adb_discovery.get(q['adb_scan'][0])
                        return self._json(200, {'adb_binding': adb_binding(self.manager, device, scan)})
                    return self._json(200, {'adb_binding': adb_binding(self.manager, device)})
                except TaskError as error:
                    return self._json(error.status, {'error': str(error)})
            from .board_links import control_capabilities
            result = control_capabilities(self.manager, device.serial, actor)
            # Agents pin hardware tasks to this revision, as the Web power panel does.
            # It is a digest of the slot binding and carries no controller credential.
            result['wiring'] = hardware.wiring(device.serial)
            if actor == 'web':
                cases = getattr(hardware, 'board_tests', {}).get(device.serial)
                if cases:
                    result['test_cases'] = cases['cases'] if platform_tools.adb_executable() else []
                    result['test_cases_configured'] = True
                if q.get('test_cases') == ['1']:
                    from .board_cases import case_availability
                    result.update(case_availability(self.manager, device))
            if actor == 'web' and device.by_path:
                result['slot_handoff'] = any(slot.get('suspended_on') == device.by_path
                    for cfg in getattr(hardware, 'document', {}).get('home_assistant', {}).values()
                    for slot in cfg['slots'].values())
            return self._json(200, result)

        if route == '/api/flash-discover':
            actor = self.headers.get('X-DeckLab-Actor') or 'web'
            result = self._flash_actions(actor).discover(actor)
            return self._json(result.status, result.payload)

        if route == '/api/flash-capabilities':
            target_id = (q.get('target_id') or [None])[0]
            resolve_target = not target_id and q.get('resolve_target') == ['1']
            if resolve_target and self.headers.get('X-DeckLab-Connection'):
                return self._json(403, {'error': '刷机目标查询需要已登记板卡范围的授权'})
            device = self._dev(q) if not target_id else None
            # Flashing belongs to the registered board across UART generations.
            # Connection-scoped grants still fail _dev's explicit generation check.
            self._read_guard = None
            actor = self.headers.get('X-DeckLab-Actor') or 'web'
            result = self._flash_actions(actor).capabilities(
                device, actor, target_id,
                (q.get('target_generation') or [None])[0], (q.get('serial') or [None])[0],
                resolve_target=resolve_target)
            return self._json(result.status, result.payload)

        if route == '/api/flash-events':
            result = FlashActions(self.manager).events(
                (q.get('id') or [''])[0], (q.get('after') or ['0'])[0],
                self.headers.get('X-DeckLab-Actor') or 'web',
                (q.get('serial') or [None])[0],
                self.headers.get('X-DeckLab-Connection'), (q.get('target_id') or [None])[0],
                batch_owner=self._batch_owner())
            return self._json(result.status, result.payload)

        if route == '/api/operation':
            device = self._dev(q)
            if not device:
                return self._json(404, {'error': 'no such device'})
            result = DeviceActions(self.manager).operation(device)
            return self._json(result.status, result.payload)

        if route == '/api/probe-settings':
            device = self._dev(q)
            if not device:
                return self._json(404, {'error': 'no such device'})
            result = DeviceActions(self.manager).execute('probe-settings', {'read': True}, device,
                                                       self.headers.get('X-DeckLab-Actor') or 'web')
            return self._json(result.status, result.payload)

        if route == '/api/boot-compare':
            result = self._archives().compare({key: values[0] for key, values in q.items()})
            return self._json(result.status, result.payload)

        if route in ('/api/serial', '/api/session', '/api/sessions'):
            device = self._dev(q)
            if not device:
                return self._json(404, {'error': 'no such device'})
            params = {key: values[0] for key, values in q.items()}
            params['actor'] = self.headers.get('X-DeckLab-Actor') or 'web'
            result = SessionQueries().execute(route.removeprefix('/api/'), params, device)
            if (route == '/api/session' and params.get('sid', 'serial') == 'serial'
                    and (params.get('screen') == '1' or params.get('include_owner') == '1')
                    and result.status == 200 and self._read_current()):
                result.payload['input_owner'] = transactions_for(device).ownership()
            return self._json(result.status, result.payload)

        if route == '/api/session-events':
            return self._session_events(q)

        if route in ('/api/logs', '/api/log', '/api/boot-log', '/api/boot-search', '/api/activity', '/api/commands'):
            device = self._dev(q)
            if not device:
                return self._json(404, {'error': 'no such device'})
            result = self._archives().execute(route.removeprefix('/api/'),
                {key: values[0] for key, values in q.items()}, device,
                allow_connection_history=not bool(self.headers.get('X-DeckLab-Connection')),
                actor=self.headers.get('X-DeckLab-Actor', 'web'))
            if isinstance(result, ArchiveDownload):
                return self._download_log(result.path, result.name)
            return self._json(result.status, result.payload)

        return self._json(404, {'error': 'not found'})

    def do_POST(self):
        server = getattr(self, 'server', None)
        gate = getattr(server, 'configuration_gate', None)
        if gate is None:
            return self._do_POST()
        with gate:
            if getattr(server, 'restart_requested', False):
                return self._json(503, {'error': '采集器正在重启'})
            if getattr(server, 'update_installing', False):
                return self._json(503, {'error': 'DeckLab 正在安装更新'})
            server.configuration_posts += 1
        try:
            return self._do_POST()
        finally:
            with gate:
                server.configuration_posts -= 1

    def _do_POST(self):
        if urlparse(self.path).path == '/api/settings-activate':
            try:
                from .web_settings import SettingsError
                activate = getattr(self.server, 'activate_settings', None)
                if not callable(activate):
                    raise SettingsError('当前运行方式不支持重启', 409)
                if self.headers.get('Transfer-Encoding'):
                    raise SettingsError('transfer encoding unsupported')
                length = int(self.headers.get('Content-Length') or 0)
                if not 0 < length <= 4096:
                    raise SettingsError('invalid body length')
                payload = load_object(self.rfile.read(length))
                result = activate(payload.get('revision'))
                try:
                    self._json(202, result)
                    self.wfile.flush()
                finally:
                    self.server.activation_reply.set()
                return
            except (ValueError, OSError) as error:
                return self._json(getattr(error, 'status', 400), {'error': str(error)})
        self.response_key = None
        self._reading, self._read_guard = False, None
        route = urlparse(self.path).path
        if route == '/api/plugins/board-control':
            return self._board_driver_components(write=True)
        try:
            n = int(self.headers.get('Content-Length') or 0)
            limit = body_limit(route)
            if n < 0 or n > limit:
                return self._json(413, {'error': 'body must be at most %d bytes' % limit})
            if self.headers.get('Transfer-Encoding'):
                return self._json(400, {'error': 'transfer encoding unsupported'})
            raw = self.rfile.read(n)
            if len(raw) != n:
                return self._json(400, {'error': 'incomplete body'})
            payload = load_object(raw)
        except (ValueError, UnicodeDecodeError) as error:
            message = str(error)
            if message not in ('JSON object required', 'duplicate JSON field',
                               'JSON nesting too deep', 'non-finite JSON number'):
                message = 'bad json'
            return self._json(400, {'error': message})
        except TimeoutError:
            return self._json(408, {'error': 'request body timed out'})
        if self.manager is None:
            return self._json(503, {'error': 'collector manager unavailable'})
        try:
            tab = read_client_id(self.headers)
        except ValueError as error:
            return self._json(400, {'error': str(error)})
        registry_owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
        if registry_owner is not None and registry_owner.supports_board:
            board_lease = route in ('/api/input-claim', '/api/input-release') and payload.get('scope') == 'board'
            desktop = registry_owner.supports_desktop and route in (
                '/api/desktop/open', '/api/desktop/input', '/api/desktop/close',
                '/api/desktop/quick-open', '/api/desktop/login-stage',
                '/api/desktop/configure', '/api/desktop/discover', '/api/desktop/clipboard',
                '/api/desktop/reserved-open', '/api/desktop/reserved-frame',
                '/api/desktop/reserved-input', '/api/desktop/reserved-close')
            staging = (route in ('/api/artifact-append', '/api/artifact-seal', '/api/artifact-delete')
                       or route == '/api/artifact-create')
            flash_probe = (route == '/api/flash-target' and ('action' not in payload
                           or payload.get('action') in ('eeprom-read', 'eeprom-save', 'sequence-list', 'sequence-save',
                                                        'sequence-delete', 'sequence-run'))
                           or route == '/api/flash-recovery' and (payload.get('target_id') or payload.get('attempt_id')))
            if (route == '/api/flash-plan' or route == '/api/task-start' and payload.get('kind') == 'flash'
                    ) and not payload.get('target_id'):
                return self._json(409, {'code': 'usb-target-required', 'error':
                    '普通刷机需要当前 USB 目标编号与连接代次。请使用已核实的 target_id 和 target_generation。'})
            flash_review = (bool(payload.get('target_id')) and route in
                            ('/api/flash-plan', '/api/flash-stream', '/api/flash-selection', '/api/flash-calibrate'))
            host_image = route in ('/api/image-download', '/api/image-prepare', '/api/image-workspace')
            terminal = route in ('/api/ssh-connect', '/api/adb-connect', '/api/session-result',
                                 '/api/session-close', '/api/session-takeover', '/api/session-release',
                                 '/api/session-resize', '/api/input-claim', '/api/input-release',
                                 '/api/operation-cancel', '/api/session-send', '/api/send', '/api/probe')
            identify = route == '/api/identify'
            if not (board_lease or desktop or staging or flash_probe or host_image or flash_review or terminal
                    or identify) and route not in (
                    '/api/task-start', '/api/task-cancel', '/api/task-recovery', '/api/input-renew', '/api/agent-revoke',
                    '/api/log-alias', '/api/label', '/api/board-test-cases',
                    '/api/device-preferences', '/api/probe-settings', '/api/control-slots', '/api/port-aliases',
                    '/api/identify-batch', '/api/switch-mode', '/api/rescue', '/api/usb-download-resolve'):
                return self._json(503, {'error': 'operation is unavailable with this registry owner'})
        if route == '/api/agent-revoke':
            from .agent_grants import revoke_backend_actor
            try:
                return self._json(200, revoke_backend_actor(self.manager, payload.get('actor'),
                                                           payload.get('revocation_generation', 1)))
            except (ValueError, TransactionError, TaskError) as error:
                return self._json(getattr(error, 'status', 400), {'error': str(error)})
        actor = str(payload.get('actor') or 'web')[:80]
        if route == '/api/identify' and registry_owner is not None and registry_owner.supports_board:
            if (self.headers.get('X-DeckLab-Actor', 'web') != 'web'
                    or self.headers.get('X-DeckLab-Owner', '1') != '1'):
                error = ('创建 /boot 标记需要主访问身份' if payload.get('init_boot_marker') is True
                         else '识别串口需要主访问身份')
                return self._json(403, {'ok': False, 'error': error})
            actor = 'web'
        from .agent_grants import actor_request, GrantRevoked
        from .board_ownership import ownership_for
        from contextlib import nullcontext
        ownership = ownership_for(self.manager)
        try:
            proof = payload.get('execution_lease')
            if isinstance(proof, dict) and 'delegate' in proof and (
                    self.headers.get_all('X-DeckLab-Fleet-Delegate') != ['1'] or proof.get('delegate') != actor
                    or self.headers.get('X-DeckLab-Actor') != actor):
                return self._json(403, {'error': '需要工位核对中心租约', 'code': 'maintenance-lease-unavailable'})
            generation = self.headers.get('X-DeckLab-Grant-Generation')
            if generation is not None:
                if not generation.isascii() or not generation.isdecimal() or len(generation) > 18:
                    return self._json(400, {'error': 'invalid grant generation'})
                grants = getattr(self.manager, 'agent_grants', None)
                if grants is not None:
                    grants.check_actor(actor, int(generation))
            with (client_scope(tab if actor == 'web' else None), actor_request(self.manager, actor),
                  ownership.scope(actor, request_client_id(payload), proof)
                  if ownership else nullcontext()):
                request = dict(payload)
                if route not in ('/api/input-claim', '/api/input-renew', '/api/input-release'):
                    request.pop('execution_lease', None)
                return self._post_payload(route, request)
        except (TransactionError, GrantRevoked) as error:
            failure = {'ok': False, 'error': str(error), 'code': error.code}
            if getattr(error, 'blocking_task_id', None):
                failure['blocking_task_id'] = error.blocking_task_id
            return self._json(error.status, failure)
        except RegistryUnavailable as error:
            return self._json(error.status, {'ok': False, 'code': 'registry-unavailable', 'error': str(error)})

    def _web_owner(self):
        return (self.headers.get('X-DeckLab-Owner') == '1'
                and self.headers.get('X-DeckLab-Actor', 'web') == 'web'
                and not self.headers.get('X-DeckLab-Connection')
                and not self.headers.get('X-DeckLab-Grant-Generation')
                and not self.headers.get('X-DeckLab-Collaborator'))

    def _batch_owner(self):
        # Older proxies forwarded shared requests without an explicit actor.
        return self._web_owner() and self.headers.get('X-DeckLab-Actor') == 'web'

    def _identify_batch(self, payload):
        """Start a batch identification of one Home Assistant controller's slots.

        The task is then read with /api/task and cancelled with
        /api/task-cancel like any other task.
        """
        # This route is new. A control plane that knows it sends both
        # headers; an older one forwards a share-link or collaborator request
        # without them, so a missing header is never primary access.
        if not self._batch_owner() or payload.get('actor', 'web') != 'web':
            return self._json(403, {'error': IDENTIFY_BATCH_DENIED})
        from .native_batch_identify import BATCH_UNAVAILABLE, available, start
        if not available(self.manager.tasks):
            return self._json(409, {'error': BATCH_UNAVAILABLE})
        try:
            # One entry point only: this route. /api/control-slots does not
            # start a batch and would skip the owner check above.
            return self._json(200, start(self.manager.control_slots, dict(payload)))
        except (TaskError, ValueError) as error:
            if isinstance(error, RegistryUnavailable):
                raise
            failure = {'error': str(error)}
            if getattr(error, 'blocking_task_id', None):
                failure['blocking_task_id'] = error.blocking_task_id
            return self._json(getattr(error, 'status', 400), failure)
        except OSError:
            return self._json(503, {'error': '无法读取工位接线，请重新打开核对'})

    def _usb_download_resolve(self, payload):
        """Resolve one-click download for a bound board, and start USB-only.

        A live serial console keeps the existing controlled download, so this
        route only answers "console" and starts nothing. Otherwise the Go
        owner's USB-only download is started with the board's verified USB
        port and its slot controller.
        """
        # This route is new. A control plane that knows it sends both headers;
        # a share-link or collaborator request does not, and is never owner.
        if (self.headers.get('X-DeckLab-Owner') != '1' or self.headers.get('X-DeckLab-Actor') != 'web'
                or self.headers.get('X-DeckLab-Connection') or payload.get('actor', 'web') != 'web'):
            return self._json(403, {'error': '只有主访问身份可以一键进入下载模式'})
        from .native_usb_download import USB_ONLY_UNAVAILABLE, available, resolve
        if not available(self.manager.tasks):
            return self._json(409, {'ok': False, 'available': False, 'mode': 'unavailable',
                                    'error': USB_ONLY_UNAVAILABLE, 'reason': USB_ONLY_UNAVAILABLE})
        try:
            result = resolve(self.manager, dict(payload))
        except RegistryUnavailable:
            raise
        except TaskError as error:
            failure = {'ok': False, 'available': False, 'mode': 'unavailable',
                       'error': str(error), 'reason': str(error)}
            if getattr(error, 'code', None):
                failure['code'] = error.code
            if getattr(error, 'blocking_task_id', None):
                failure['blocking_task_id'] = error.blocking_task_id
            return self._json(getattr(error, 'status', 400), failure)
        return self._json(result['status'], result['payload'])

    def _flash_actions(self, actor):
        # This header comes from the authenticated Web-to-collector transport,
        # never from browser input or a tool argument.
        maintainer = (re.fullmatch(r'shared-agent/[a-f0-9]{16}', actor)
                      and self.headers.get('X-DeckLab-Grant-Generation') == '0'
                      and self.headers.get_all('X-DeckLab-Flash-Maintainer') == ['1']
                      and not self.headers.get('X-DeckLab-Connection'))
        sequence_owner = actor if maintainer else None
        if actor == 'web':
            if self.headers.get('X-DeckLab-Owner', '1') == '1':
                sequence_owner = ''
            elif self.headers.get_all('X-DeckLab-Flash-Maintainer') == ['1']:
                from .collaboration import collaborator_receipt
                member = collaborator_receipt(self.headers.get('X-DeckLab-Collaborator'))
                if member:
                    sequence_owner = 'collaborator/' + member['id']
        return FlashActions(self.manager, maintainer=bool(maintainer), sequence_owner=sequence_owner)

    def _post_payload(self, route, payload):
        kind = payload.get('kind')
        if route.removeprefix('/api/') in BOARD_METADATA_WRITES:
            actor = payload.get('actor', 'web')
            if (actor != self.headers.get('X-DeckLab-Actor', 'web') or actor != 'web' and (
                    self.headers.get_all(DEVICE_MAINTAINER_HEADER) != ['1'] or not payload.get('serial'))):
                return self._json(403, {'error': '修改设备标签或日志别名需要单板维护授权'})
            if actor != 'web' and route == '/api/label' and not payload.get('connection_id'):
                return self._json(400, {'error': '需要当前板卡连接编号'})
        if route == '/api/identify':
            owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
            if owner is not None and owner.supports_board:
                try:
                    result = TaskActions(self.manager).start_legacy_identify(payload)
                except RegistryUnavailable:
                    raise
                except TaskError as error:
                    return self._json(error.status, {'ok': False, 'error': str(error)})
                return self._json(result.status, result.payload)
        if route == '/api/task-start' and (kind == 'identify' or
                                         kind == 'ssh-connect' and payload.get('serial') in ('', None)):
            registry_owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
            if registry_owner is not None and registry_owner.supports_board:
                actor = payload.get('actor') or 'web'
                if (actor != 'web' or self.headers.get('X-DeckLab-Actor', 'web') != 'web'
                        or self.headers.get('X-DeckLab-Owner', '1') != '1'):
                    return self._json(403, {'error': '待识别串口需要主访问身份'})
                replayed = TaskActions(self.manager).pending_attachment_replay(payload, actor)
                if replayed is not None:
                    return self._json(replayed.status, replayed.payload)
        if route == '/api/rescue':
            registry_owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
            if registry_owner is not None and registry_owner.supports_board:
                if (payload.get('actor', 'web') != 'web' or self.headers.get('X-DeckLab-Actor', 'web') != 'web'
                        or self.headers.get('X-DeckLab-Owner', '1') != '1'):
                    return self._json(403, {'error': '重新连接串口需要主访问身份'})
                from .native_serial_rescue import start
                try:
                    result = start(self.manager, payload)
                except RegistryUnavailable:
                    raise
                except TaskError as error:
                    return self._json(error.status, {'ok': False, 'error': str(error)})
                return self._json(result.status, result.payload)
        if route == '/api/switch-mode' and (self.headers.get('X-DeckLab-Actor', 'web') != 'web'
                                             or payload.get('actor', 'web') != 'web'):
            return self._json(403, {'error': '只有主访问身份可以准备换板'})
        if route == '/api/port-aliases':
            if not self._web_owner() or payload.get('actor', 'web') != 'web':
                return self._json(403, {'error': '接口别名仅限主访问身份'})
            from .port_aliases import PortAliases
            from .web_settings import SettingsError
            try:
                return self._json(200, PortAliases(BASE).update(self.manager, payload))
            except RegistryUnavailable:
                raise
            except SettingsError as error:
                return self._json(error.status, {'error': str(error)})
            except (ValueError, OSError):
                return self._json(503, {'error': '接口别名保存失败'})
        if route == '/api/identify-batch':
            return self._identify_batch(payload)
        if route == '/api/usb-download-resolve':
            return self._usb_download_resolve(payload)
        if route == '/api/control-slots':
            if (self.headers.get('X-DeckLab-Actor', 'web') != 'web'
                    or payload.get('actor', 'web') != 'web'):
                return self._json(403, {'error': '只有管理员可以修改工位接线'})
            try:
                return self._json(200, self.manager.control_slots.execute(payload))
            except (TaskError, ValueError) as error:
                failure = {'error': str(error)}
                if getattr(error, 'blocking_task_id', None):
                    failure['blocking_task_id'] = error.blocking_task_id
                return self._json(getattr(error, 'status', 400), failure)
            except OSError:
                return self._json(503, {'error': '无法保存或读取工位接线，请重新打开核对'})
        if route == '/api/image-workspace':
            actor = payload.get('actor') or 'web'
            if (actor != self.headers.get('X-DeckLab-Actor', 'web') or actor != 'web'
                    and self.headers.get_all(DEVICE_MAINTAINER_HEADER) != ['1']):
                return self._json(403, {'error': '镜像工作目录需要工位管理员或单板维护授权'})
            from .image_workspaces import ImageWorkspaces
            result = ImageWorkspaces(self.manager).request(payload, actor)
            return self._json(result.status, result.payload)
        if route == '/api/image-prepare':
            from .image_preparation import for_manager
            from . import maintainer_recovery as recovery
            actor = payload.get('actor') or 'web'
            principal = None
            if payload.get('action') == 'recover':
                try:
                    principal = recovery.principal_from(self.headers, actor)
                    if principal is not None:
                        original = self.manager.tasks.store.get(payload.get('task_id'))
                        if original.get('kind') != 'image-prepare':
                            raise TaskError('select the original image preparation task', 409)
                        serials = recovery.authorize(self.manager, principal, recovery.task_serials(original),
                                                     task=original)
                        actor = 'web'
                except TaskError as error:
                    return self._json(error.status, {'ok': False, 'error': str(error)})
            result = for_manager(self.manager).request(payload, actor)
            if principal is not None and result.status == 200:
                recovery.audit(self.manager, principal, serials, 'image-prepare', payload.get('task_id'),
                               payload.get('reason'))
                return self._json(200, dict(result.payload, recovered_by=principal['actor']))
            return self._json(result.status, result.payload)
        if route == '/api/task-recovery':
            from .board_maintenance import maintenance_for
            from . import maintainer_recovery as recovery
            tasks = self.manager.tasks
            try:
                actor = payload.get('actor') or 'web'
                force = payload.get('force', False)
                if type(force) is not bool:
                    raise TaskError('invalid force flag', 400)
                principal = recovery.principal_from(self.headers, actor)
                if principal is not None or not self._batch_owner():
                    original = tasks.store.get(payload.get('id'))
                    if identification_batch(original):
                        raise TaskError('task not found', 404)
                if principal is not None:
                    serials = recovery.authorize(self.manager, principal, recovery.task_serials(original),
                                                 task=original)
                    actor = 'web'
                if force:
                    task = tasks.force_terminate(payload.get('id'), actor, payload.get('expected_updated'),
                                                 payload.get('reason'))
                else:
                    recover = (tasks.recover_native_operation if getattr(tasks, 'registry_owner', None) is not None
                               else maintenance_for(self.manager).recover_operation)
                    task = recover(payload.get('id'), actor, payload.get('expected_updated'),
                                   payload.get('process_stopped_confirmed'), payload.get('reason'))
                if principal is not None:
                    recovery.audit(self.manager, principal, serials, 'task', task['id'], payload.get('reason'))
                    return self._json(200, {'ok': True, 'task': task, 'recovered_by': principal['actor']})
                return self._json(200, {'ok': True, 'task': task})
            except TaskError as error:
                return self._json(error.status, {'ok': False, 'error': str(error)})
        if route == '/api/board-test-cases':
            from .board_cases import delete_case, save_case
            if self.headers.get('X-DeckLab-Actor', 'web') != 'web':
                return self._json(403, {'error': '用例库仅限主访问身份'})
            # The adapter's actor belongs to the request envelope.
            definition = {key: value for key, value in payload.items() if key != 'actor'}
            removing = payload.get('action') == 'delete'
            try:
                owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
                if removing:
                    return self._json(200, {'deleted': delete_case(self.manager.store, definition, registry_owner=owner)})
                return self._json(200, {'case': save_case(self.manager.store, definition, registry_owner=owner)})
            except RegistryOutcomeUnknown:
                return self._json(503, {'error': '无法确认用例是否删除，请重新打开用例库核对' if removing
                                                else '无法确认用例是否保存，请重新打开用例库核对'})
            except (TaskError, UnicodeError) as error:
                return self._json(getattr(error, 'status', 400), {'error': str(error)})
            except sqlite3.Error:
                return self._json(503, {'error': '删除用例失败' if removing else '保存用例失败'})
        if route in ('/api/device-preferences', '/api/probe-settings') and (
                self.headers.get('X-DeckLab-Actor', 'web') != 'web' or payload.get('actor', 'web') != 'web'):
            return self._json(403, {'error': '设备偏好仅限主访问身份'})
        if route == '/api/device-preferences':
            try:
                from .device_preferences import apply
                from .web_settings import SettingsError
                if payload.get('action') not in ('preview', 'save'):
                    raise SettingsError('未知设备偏好操作')
                result = apply(self.manager, payload.get('configuration'), payload.get('revision'),
                               preview=payload['action'] == 'preview', client_id=request_client_id(payload))
                return self._json(200, result)
            except RegistryOutcomeUnknown:
                return self._json(503, {'error': '设备偏好保存结果未确认，请重新读取后核对'})
            except (ValueError, TransactionError) as error:
                return self._json(getattr(error, 'status', 400), {'error': str(error)})
            except (sqlite3.Error, OSError):
                return self._json(503, {'error': '设备偏好保存失败，事务已回滚'})
        if route == '/api/task-cancel':
            actions = TaskActions(self.manager, batch_owner=self._batch_owner())
            result = actions.cancel(str(payload.get('id') or ''), str(payload.get('actor') or 'web'),
                                    payload.get('serial'), self.headers.get('X-DeckLab-Connection'))
            return self._json(result.status, result.payload)
        if route in ('/api/artifact-append', '/api/artifact-seal', '/api/artifact-delete'):
            result = ArtifactActions(self.manager).execute(route.removeprefix('/api/artifact-'), payload,
                                                 payload.get('actor') or 'web')
            return self._json(result.status, result.payload)
        actor = str(payload.get('actor') or 'web')[:80]
        if route == '/api/image-download':
            from .image_download import ImageDownloads
            device = None if payload.get('target_id') or not payload.get('key') else self._dev({'key': [str(payload.get('key') or '')],
                'serial': [str(payload.get('serial') or '')]})
            result = ImageDownloads(self.manager).start(payload, device, actor)
            return self._json(result.status, result.payload)
        if route == '/api/flash-target':
            if 'expected_serial' in payload and self.headers.get('X-DeckLab-Owner', '1') != '1':
                return self._json(403, {'error': '自动核对板载身份需要工位管理员身份'})
            result = self._flash_actions(actor).probe(payload, actor)
            return self._json(result.status, result.payload)
        if route == '/api/flash-calibrate' and (self.headers.get('X-DeckLab-Actor', 'web') != 'web'
                                               or self.headers.get('X-DeckLab-Owner', '1') != '1'):
            return self._json(403, {'error': 'USB calibration requires the web owner'})
        if payload.get('target_id'):
            flash = self._flash_actions(actor)
            if route == '/api/artifact-create':
                result = flash.artifact_create(payload, actor)
            elif route == '/api/flash-plan':
                result = flash.plan(payload, None, actor)
            elif route == '/api/flash-selection':
                result = flash.selection(payload, None, actor)
            elif route == '/api/flash-recovery':
                result = self._flash_recovery(payload, None, actor, flash)
            elif route == '/api/flash-stream':
                result = flash.stream(payload, None, actor)
            elif route == '/api/flash-calibrate':
                result = flash.calibrate(payload, None, actor)
            elif route == '/api/task-start' and payload.get('kind') == 'ram-boot':
                result = task_handler('ram-boot')(self.manager, None, payload, actor)
            elif route == '/api/task-start' and payload.get('kind') == 'flash':
                result = flash.start(payload, None, actor)
            elif route == '/api/task-start' and payload.get('kind') == 'nor-backup':
                if flash.maintainer and getattr(self.manager.tasks, 'registry_owner', None) is not None:
                    self.manager.tasks._check_actor(actor)
                    result = flash.backup(payload, None, actor)
                else:
                    result = TaskActions(self.manager).start(payload, None, actor)
            else:
                return self._json(400, {'error': 'USB flash targets are not serial connections'})
            return self._json(result.status, result.payload)
        reserved_desktop = route.startswith('/api/desktop/reserved-')
        if reserved_desktop:
            actor = str(payload.get('actor') or 'web')[:80]
            sid = payload.get('sid')
            if (actor == 'web' or actor != self.headers.get('X-DeckLab-Actor')
                    or not isinstance(sid, str) or not re.fullmatch(r'desktop-reserved-[a-f0-9]{32}', sid)):
                return self._json(403, {'error': 'invalid reserved desktop session'})
            if route == '/api/desktop/reserved-close':
                self.manager.desktop.close_reserved(payload.get('serial'), sid, actor)
                return self._json(200, {'ok': True})
        q = {'key': [str(payload.get('key') or '')]}
        if payload.get('serial'):
            q['serial'] = [str(payload['serial'])]
        if payload.get('connection_id'):
            q['connection_id'] = [str(payload['connection_id'])]
        d = self._dev(q)
        if not d:
            return self._json(404, {'error': 'no such device'})

        actor = str(payload.get('actor') or 'web')[:80]
        if route == '/api/log-alias':
            try:
                # Serialize the existence check and saving the mark with log deletion.
                with self.manager.lock:
                    if self._dev(q) is not d:
                        return self._json(404, {'error': 'device connection changed'})
                    result = self._archives().set_alias(d, payload, actor=actor)
                return self._json(result.status, result.payload)
            except RegistryOutcomeUnknown:
                return self._json(503, {'error': '日志别名保存结果未知，请先刷新日志列表核对',
                                        'code': 'log-alias-outcome-unknown'})
            except TaskError as error:
                return self._json(error.status, {'error': str(error)})
            except sqlite3.Error:
                return self._json(503, {'error': '保存日志别名失败'})
        if (route in ('/api/input-claim', '/api/input-release') and payload.get('scope') == 'board'
                or route == '/api/input-renew'):
            return self._input_lease_post(route, payload, d, actor)
        if reserved_desktop:
            from .board_ownership import ownership_for
            ownership = ownership_for(self.manager)
            if (ownership is None or not self.headers.get('X-DeckLab-Connection')
                    or not d.serial or payload.get('serial') != d.serial):
                return self._json(403, {'error': '需要板卡身份和执行占用'})
            ownership.check(d.serial, actor, required=True)
        collaborator_options = {}
        if route in ('/api/task-start', '/api/desktop/open', '/api/desktop/quick-open'):
            from .collaboration import collaborator_receipt
            try:
                collaborator = collaborator_receipt(self.headers.get('X-DeckLab-Collaborator'))
            except (TypeError, ValueError):
                return self._json(400, {'error':'invalid collaborator'})
            if collaborator:
                collaborator_options['collaborator'] = collaborator
        if route.startswith('/api/desktop/'):
            if self.headers.get_all('X-DeckLab-Desktop-Maintainer') == ['1']:
                collaborator_options['maintainer'] = True
            result = self.manager.desktop.execute(route.rsplit('/', 1)[1], d, actor, payload, **collaborator_options)
            return self._json(result.status, result.payload)
        if route == '/api/artifact-create':
            result = ArtifactActions(self.manager).execute('create', payload, actor, d)
            return self._json(result.status, result.payload)
        if route == '/api/flash-plan':
            result = task_handler('flash-preview')(self.manager, d, payload, actor)
            return self._json(result.status, result.payload)
        if route == '/api/flash-selection':
            result = self._flash_actions(actor).selection(payload, d, actor)
            return self._json(result.status, result.payload)
        if route == '/api/flash-recovery':
            result = self._flash_recovery(payload, d, actor, FlashActions(self.manager))
            return self._json(result.status, result.payload)
        if route == '/api/task-start':
            creator = self.headers.get('X-DeckLab-ADB-Share-Creator')
            options = {'adb_share_creator': creator} if creator else {}
            if payload.get('resolve_flash_target') is True:
                options['maintainer'] = self._flash_actions(actor).maintainer
            if payload.get('kind') == 'board-test' and payload.get('source') is None:
                options['maintainer'] = self.headers.get_all(DEVICE_MAINTAINER_HEADER) == ['1']
            result = TaskActions(self.manager).start(payload, d, actor, **options, **collaborator_options)
            return self._json(result.status, result.payload)
        return self._device_post(route, payload, d, actor)

    def _flash_recovery(self, payload, device, actor, flash):
        """A maintainer may recover another actor's flash, case or team hold on a board in scope."""
        from . import maintainer_recovery as recovery
        try:
            principal = recovery.principal_from(self.headers, actor)
            if principal is not None or actor == 'web' and not self._batch_owner():
                task = self.manager.tasks.store.get(payload.get('id'))
                if identification_batch(task):
                    raise TaskError('flash task not found', 404)
            if principal is None:
                return flash.recovery(payload, device, actor)
            if task.get('actor') == actor != 'web':
                # The caller's own task keeps the scoped maintainer path.
                return flash.recovery(payload, device, actor)
            target, generation = payload.get('target_id'), payload.get('target_generation')
            if target:
                details = task.get('flash') if isinstance(task.get('flash'), dict) else {}
                known = {row.get('generation') for row in task.get('flash_targets') or []
                         if isinstance(row, dict) and row.get('target_id') == target}
                if not known:
                    raise TaskError('flash task not found', 404)
                known |= {details.get('target_generation'), details.get('prepared_target_generation')}
                if generation is None and actor != 'web' or generation is not None and generation not in known - {None}:
                    raise TaskError('USB flash recovery requires the original attachment', 409)
            serials = recovery.authorize(self.manager, principal, recovery.task_serials(task), task=task)
            if payload.get('serial') not in (None, '') and payload['serial'] not in serials:
                raise TaskError('select the original board for recovery', 409)
        except TaskError as error:
            return api_response(error.status, {'ok': False, 'error': str(error)})
        result = FlashActions(self.manager).recovery(dict(payload, actor='web'), device, 'web')
        if result.status != 200:
            return result
        recovery.audit(self.manager, principal, serials, 'flash', task['id'], payload.get('reason'))
        return api_response(200, dict(result.payload, recovered_by=principal['actor']))

    def _input_lease_post(self, route, payload, device, actor):
        from .board_ownership import ownership_for
        ownership = ownership_for(self.manager)
        if ownership is None:
            return self._json(503, {'error': 'persistent input ownership unavailable'})
        client = request_client_id(payload) if actor == 'web' else ''
        try:
            if not isinstance(client, str) or len(client) > 80:
                raise TransactionError('invalid-lease', 'invalid client_id', 400)
            if route == '/api/input-claim':
                if 'request_id' in payload:
                    raise TransactionError('invalid-lease', 'claim is not replayable; query input-owner after timeout', 400)
                if 'fleet_claim' in payload:
                    expected_serial = payload.get('serial')
                    expected_connection = payload.get('connection_id')
                    if (self.headers.get('X-DeckLab-Fleet') != '1' or not actor.startswith('fleet/')
                            or not expected_serial or expected_serial != device.serial
                            or not expected_connection or expected_connection != device.connection_id):
                        raise TransactionError('forbidden', '需要工位分配授权', 403)
                    result = ownership.claim(expected_serial, actor, client, payload.get('ttl', 300),
                                             fleet_claim=payload['fleet_claim'], connection_id=expected_connection)
                else:
                    serial = payload.get('serial') or device.serial
                    connection = (self.headers.get('X-DeckLab-Connection') or payload.get('connection_id')
                                  or device.connection_id)
                    if serial != device.serial or connection != device.connection_id:
                        raise TransactionError('stale-lease', '板卡连接已变化', 409)
                    result = ownership.claim(serial, actor, client, payload.get('ttl', 300), connection_id=connection)
            elif route == '/api/input-renew':
                result = ownership.renew(device.serial, actor, client, payload.get('execution_lease'), payload.get('ttl', 300))
            elif payload.get('execution_lease') is not None:
                result = ownership.release(device.serial, actor, client, payload['execution_lease'],
                    stopped=payload.get('process_stopped_confirmed', False), reason=payload.get('reason', ''))
            else:
                from . import maintainer_recovery as recovery
                try:
                    principal = recovery.principal_from(self.headers, actor)
                    if principal is not None:
                        serials = recovery.authorize(self.manager, principal, [device.serial] if device.serial else [],
                                                     lease=ownership.current(device.serial))
                except TaskError as error:
                    return self._json(error.status, {'ok': False, 'error': str(error)})
                result = ownership.recover(device.serial, 'web' if principal else actor,
                    payload.get('expected_generation'),
                    stopped=payload.get('process_stopped_confirmed', False), reason=payload.get('reason', ''))
                if principal is not None:
                    recovery.audit(self.manager, principal, serials, 'board-lease',
                                   str(payload.get('expected_generation')), payload.get('reason'))
                    result = dict(result, recovered_by=principal['actor'])
            return self._json(200, result)
        except TransactionError as error:
            failure = {'ok': False, 'error': str(error), 'code': error.code}
            # A refused release names the task whose hold still blocks it, so
            # the caller can read or cancel that task instead of retrying blind.
            if getattr(error, 'blocking_task_id', None):
                failure['blocking_task_id'] = error.blocking_task_id
            return self._json(error.status, failure)

    def _device_post(self, route, payload, d, actor):
        creator = self.headers.get('X-DeckLab-ADB-Share-Creator')
        if creator:
            sid = str(payload.get('sid') or '')
            session = d.get_session(sid) if sid.startswith('adb') else None
            if session is None or getattr(session, 'share_creator', '') != creator:
                return self._json(403, {'error': '分享访客只能控制自己创建的 ADB 会话。可以旁观其他会话。'})
        maintain_label = route == '/api/label' and self.headers.get(DEVICE_MAINTAINER_HEADER) == '1'
        actions = DeviceActions(self.manager, recover=try_rescue, recovery_binary=RESCUE_BIN,
                                maintainer_metadata=maintain_label)
        expected = self.headers.get('X-DeckLab-Connection') or payload.get('connection_id')
        web_serial_input = actor == 'web' and route == '/api/session-send' and payload.get('sid') == 'serial'
        if expected:
            try:
                transactions = transactions_for(d)
                with transactions.task_scope(threading.Event(), expected, d.stop):
                    # Explicit Web UART input checks the lease and holds in
                    # board admission, then rechecks them before writing.
                    local_com_cancel = (actor == 'web' and route == '/api/operation-cancel'
                                        and sys.platform == 'win32' and guarded_com_write_enabled())
                    if web_serial_input or local_com_cancel:
                        # Cancellation verifies the exact local lease before the
                        # audit may wait for an outstanding registry request.
                        transactions.check_task_attachment()
                    elif route == '/api/session-send' and str(payload.get('sid') or 'serial') == 'serial':
                        transactions.check_context(registry_wait_outside_maintenance=True)
                    else:
                        transactions.check_context()
                    result = actions.execute(route.removeprefix('/api/'), payload, d, actor,
                                             registry_wait_outside_maintenance=web_serial_input)
            except TransactionError as error:
                return self._json(error.status, {'error': str(error), 'code': error.code})
        elif web_serial_input:
            # Ordinary browser UART input has no explicit attachment generation.
            result = actions.execute('session-send', payload, d, actor, registry_wait_outside_maintenance=True)
        else:
            result = actions.execute(route.removeprefix('/api/'), payload, d, actor)
        return self._json(result.status, result.payload)

    def log_message(self, fmt, *args):
        pass
