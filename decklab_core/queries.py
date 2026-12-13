"""Archive queries independent of HTTP parsing and global manager state."""
import base64
from dataclasses import dataclass
from datetime import datetime, timedelta
import os
import re
import sqlite3
import time

from .results import response
from .api_contract import TERMINAL_WAIT_MAX_SECONDS
from .archive_io import open_archive
from .command_archive import frequent_commands, group_consecutive_commands, reusable_command
from .config import LOG_ROOT
from .log_archive import boot_ids, boot_parts, read_complete_preview, read_epoch, read_line_context, read_preview_page, search_epochs
from .serial_log import serial_archive
from .boot_compare import MAX_BOOT_BYTES, compare_boots
from .terminal_backend import terminal_payload
from .terminal_access import TerminalWindow
from .native_terminal_journal import terminal_journal
from .collaboration import identification_batch
from .tasks import RegistryUnavailable


@dataclass(frozen=True)
class ArchiveDownload:
    path: str
    name: str


def search_time(value):
    if not re.fullmatch(r'[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}(?::[0-9]{2})?', value):
        raise ValueError('expected a local date and time')
    return datetime.fromisoformat(value).isoformat(sep=' ', timespec='seconds')


def parameters(values):
    if not isinstance(values, dict) or any(
            not isinstance(key, str) or isinstance(value, bool) or not isinstance(value, (str, int))
            for key, value in values.items()):
        return None
    return {key: str(value) for key, value in values.items()}


class SessionQueries:
    """Read cursors are caller-owned; this service never consumes another reader's output."""
    def execute(self, action, values, device):
        params = parameters(values)
        if params is None:
            return response(400, {'error': 'invalid query parameters'})
        if action == 'sessions':
            sessions = [{'sid': 'serial', 'kind': 'serial', 'dev': device.dev,
                         'alive': device.fd is not None}] + device.list_sessions()
            return response(200, {'sessions': sessions, 'label': device.label})
        if action not in ('serial', 'session'):
            return response(404, {'error': 'not found'})
        try:
            offset = int(params.get('off', '0') or 0)
            revision = int(params.get('terminal_rev', '0'))
            mode = params.get('window', '')
            limit = int(params['max_bytes']) if 'max_bytes' in params and (action == 'serial' or mode) else None
            if (offset < 0 or revision < 0 or
                    limit is not None and (not 1 <= limit <= 65536 or params.get('screen') == '1')):
                raise ValueError
            if mode and (action != 'session' or mode not in ('tail', 'page') or limit is None):
                raise ValueError
        except ValueError:
            return response(400, {'error': 'bad offset'})
        wait = 0
        if 'wait_seconds' in params:
            try:
                wait = int(params['wait_seconds'])
                if (not mode or not 0 <= wait <= TERMINAL_WAIT_MAX_SECONDS
                        or wait and not params.get('connection_id')):
                    raise ValueError
            except ValueError:
                return response(400, {'error': 'Invalid terminal wait or missing connection_id'})
        sid = 'serial' if action == 'serial' else params.get('sid', 'serial')
        stream = device if sid == 'serial' else device.get_session(sid)
        if not stream:
            return response(404, {'error': 'no such session'})
        window_fields = {}
        if mode:
            window_fields, data, alive = stream.read(offset, wait=wait, window=TerminalWindow(mode, limit))
            offset = window_fields['off']
        elif params.get('wait') == '0':
            offset, data, alive = stream.read(offset, wait=0)
        else:
            offset, data, alive = stream.read(offset, wait=1) if params.get('screen') == '1' else stream.read(offset)
        more = not mode and limit is not None and len(data) > limit
        if more:
            offset -= len(data) - limit
            data = data[:limit]
        result = {'off': offset, 'alive': alive,
                  'data_b64': base64.b64encode(data).decode('ascii'),
                  'data': data.decode('utf-8', 'replace')}
        if mode:
            result.update(window_fields)
        elif limit is not None:
            result['more'] = more
        if sid == 'serial':
            result['dev'] = device.dev
            terminal = getattr(device, 'terminal', None)
            result['terminal_geometry'] = getattr(terminal, 'geometry', None)
            result['terminal_initial_geometry'] = terminal.geometry_at(offset - len(data)) if terminal else None
        else:
            result['ip'] = stream.ip
        terminal_payload(stream, result, int(params.get('off', '0') or 0),
                         screen=params.get('screen') == '1', revision=revision,
                         actor=params.get('actor', 'web'), client_id=params.get('client_id', ''))
        if action == 'serial':
            result['key'] = device.key
        else:
            result['sid'] = sid
        return response(200, result)


def _boot_metadata(boot):
    return {k: v for k, v in boot.items() if k not in ('parts', '_legacy_ids')}


def _boot_alias_key(boot, aliases):
    return next((key for key in boot_ids(boot) if ('boot', key) in aliases), boot['id'])


class ArchiveQueries:
    def __init__(self, manager, log_root=LOG_ROOT, reader=None, searcher=None, comparator=None, *, batch_owner=False):
        self.batch_owner = batch_owner
        self.manager, self.log_root = manager, log_root
        self.read_epoch = reader if reader is not None else read_epoch
        self.search_epochs = searcher if searcher is not None else search_epochs
        self.compare_boots = comparator if comparator is not None else compare_boots

    def execute(self, action, values, device, allow_connection_history=True, actor='web'):
        params = parameters(values)
        if params is None:
            return response(400, {'error': 'invalid query parameters'})
        if action not in ('activity', 'commands', 'logs', 'boot-search', 'boot-log', 'log'):
            return response(404, {'error': 'not found'})
        try:
            return self._query(action, params, device, allow_connection_history, actor)
        except RegistryUnavailable as error:
            return response(error.status, {'error': str(error), 'code': 'registry-unavailable'})
        except sqlite3.Error:
            if action != 'commands':
                raise
            return response(503, {'error': '终端命令记录暂不可读取', 'code': 'command-history-unavailable'})
        except OSError:
            return response(404, {'error': 'log unavailable'})

    def set_alias(self, device, payload, *, actor='web'):
        serial = payload.get('serial')
        if not serial or device.serial != serial:
            return response(409, {'error': '需要选定已识别的设备'})
        kind, name, alias = (payload.get(field) for field in ('kind', 'name', 'alias'))
        if (kind not in ('file', 'boot') or not isinstance(name, str) or not isinstance(alias, str)
                or len(alias) > 80 or any(ord(c) < 32 or 127 <= ord(c) <= 159 for c in alias)):
            return response(400, {'error': '日志别名最多 80 个字符，请填写单行文字'})
        registry = getattr(self.manager, 'board_registry', None) or self.manager.store
        try:
            files = device.log_files()
            if kind == 'boot':
                boot = next((row for row in device.boot_epochs(files) if name in boot_ids(row)), None)
                known = boot is not None
                if known and name == boot['id'] and boot.get('_legacy_ids'):
                    # Edit the key that supplied the displayed alias, including when clearing it.
                    name = _boot_alias_key(boot, registry.log_aliases(serial))
            else:
                known = any(row['name'] == name and row['kind'] == 'serial' for row in files)
        except OSError:
            known = False
        if not known or device.serial != serial:
            return response(404, {'error': '找不到该日志'})
        alias = alias.strip()
        registry.set_log_alias(serial, kind, name, alias, actor=actor)
        return response(200, {'alias': alias})

    def _query(self, action, params, d, allow_connection_history=True, actor='web'):
        if action == 'activity':
            journal = terminal_journal(self.manager)
            if params.get('capture') == '1':
                saved = (journal.serial_capture_events(d.serial)
                         if d.serial and allow_connection_history else [])
                with d.capture_lock:
                    current = [event for event in d.capture_events if allow_connection_history
                               or event['connection_id'] == d.connection_id]
                events = {(event['at'], event['connection_id'], event['event']): event for event in saved + current}
                return response(200, {'capture_events': sorted(
                    events.values(), key=lambda event: event['at'], reverse=True)[:24]})
            try:
                legacy_offset = params.get('offset', '0')
                session_offset = int(params.get('session_offset', legacy_offset))
                event_offset = int(params.get('event_offset', '0'))
                limit = int(params.get('limit', '50'))
                if session_offset < 0 or event_offset < 0 or not 1 <= limit <= 50:
                    raise ValueError
            except ValueError:
                return response(400, {'error': 'bad offset'})
            kind = params.get('session_kind') or None
            if kind not in (None, 'adb', 'ssh'):
                return response(400, {'error': 'invalid session kind'})
            if not d.serial:
                page = dict(sessions=[], session_total=0, events=[], event_total=0)
            elif self.manager.store is None:
                page = journal.history(d.serial, session_offset, event_offset, limit, kind)
            else:
                page = dict(sessions=journal.sessions(d.serial, session_offset, limit, kind),
                            session_total=journal.session_count(d.serial, kind),
                            events=journal.visible_events(d.serial, event_offset, limit),
                            event_total=journal.visible_event_count(d.serial))
            # Keep old clients useful while they migrate to independent pagers.
            return response(200, dict(page, session_offset=session_offset, event_offset=event_offset,
                                      next_offset=session_offset + len(page['sessions'])))
        command_view = params.get('view', '') if action == 'commands' else ''
        if action == 'commands' and not command_view:
            commands = terminal_journal(self.manager).commands(d.serial, 20) if d.serial else []
            return response(200, {'commands': [row for row in commands if reusable_command(row['command'])]})
        if action == 'logs' and params.get('task_window'):
            return self._task_window(d, params['task_window'], allow_connection_history, actor)
        if action == 'log' and params.get('view') == 'live':
            if not d.serial or not allow_connection_history:
                return response(403, {'error': '实时可分享日志需要已识别的板卡授权'})
            return self._live_preview(d)
        connection = params.get('archive_connection', '')
        if connection and (d.serial or not allow_connection_history):
            return response(403, {'error': '此授权不能读取其他串口连接的归档'})
        connections = d.archive_connections() if not d.serial and allow_connection_history else []
        root = d.stable_dir()
        if connection:
            if not any(item['id'] == connection for item in connections):
                return response(404, {'error': 'no such archived connection'})
            root = os.path.join(os.path.dirname(root), connection)
            if os.path.realpath(root) != os.path.abspath(root):
                return response(404, {'error': 'log unavailable'})
            files = d.log_files(directory=root)
            boots = lambda: d.boot_epochs(files, directory=root)
        else:
            files = d.log_files()
            boots = lambda: d.boot_epochs(files)
        online = bool(not connection and getattr(d, 'present', False) and getattr(d, 'fd', None) is not None)
        if action == 'commands':
            try:
                offset = int(params.get('offset', '0'))
                limit = int(params.get('limit', '20'))
                if command_view not in ('history', 'frequent') or offset < 0 or not 1 <= limit <= 50:
                    raise ValueError
            except ValueError:
                return response(400, {'error': 'invalid command history parameters'})
            entries = d.command_archive.read(root, files)
            if command_view == 'frequent':
                recorded = terminal_journal(self.manager).commands(d.serial, 20) if d.serial else []
                return response(200, {'commands': frequent_commands(entries, recorded)[:limit]})
            groups = group_consecutive_commands(entries)
            return response(200, {'commands': groups[offset:offset + limit], 'total': len(groups)})
        if action == 'logs':
            archive = os.path.relpath(root, self.log_root)
            aliases = {}
            if d.serial:
                registry = getattr(self.manager, 'board_registry', None) or self.manager.store
                aliases = registry.log_aliases(d.serial)
            files = [dict(file, alias=aliases.get(('file', file['name']), '')) for file in files]
            epochs = []
            for boot in boots():
                epoch = _boot_metadata(boot)
                epoch['alias'] = aliases.get(('boot', _boot_alias_key(boot, aliases)), '')
                if boot.get('parts'):
                    epoch['start_file'] = boot['parts'][0]['file']
                    epoch['start_off'] = boot['parts'][0]['start']
                epochs.append(epoch)
            return response(200, {'label': d.label, 'serial': d.serial,
                'archive': archive, 'files': files, 'boots': epochs,
                'current_serial_log': self._current_serial_log(d) if online else '',
                'current_boot': epochs[0]['id'] if online and epochs else '',
                'connections': connections, 'archive_connection': connection or (d.connection_id if not d.serial else '')})
        if action == 'boot-search':
            query = params.get('q', '').strip()
            try:
                offset = int(params.get('offset', '0'))
                limit = int(params.get('limit', '20'))
                count = params.get('count', '0')
                if not query or len(query) > 200 or offset < 0 or not 1 <= limit <= 50 or count not in ('0', '1'):
                    raise ValueError
            except ValueError:
                return response(400, {'error': '请输入 1–200 字符的关键词，分页参数必须有效'})
            try:
                criteria = {name: search_time(params[name]) for name in ('since', 'until') if params.get(name)}
                recent = params.get('recent') == '1' and not criteria
                if recent:
                    now = datetime.now()
                    criteria = {'since': (now - timedelta(days=1)).isoformat(sep=' ', timespec='seconds'),
                                'until': now.isoformat(sep=' ', timespec='seconds')}
                if 'since' in criteria and 'until' in criteria and criteria['since'] > criteria['until']:
                    raise ValueError
            except ValueError:
                return response(400, {'error': '请输入有效的时间范围，开始时间不能晚于结束时间'})
            bounds = {name: value.replace(' ', 'T') for name, value in criteria.items()} if recent else None
            if 'anchor_file' in params or 'anchor_off' in params:
                try:
                    name, off = params.get('anchor_file'), int(params.get('anchor_off', '-1'))
                    if off < 0 or not any(f['name'] == name and off < f['size'] for f in files):
                        raise ValueError
                except ValueError:
                    return response(400, {'error': '搜索位置已失效，请重新搜索'})
                criteria['anchor'] = (name, off)
            try:
                if count == '1':
                    criteria['count_all'] = True
                result = self.search_epochs(root, boots(), query, offset, limit, **criteria)
            except OSError:
                return response(404, {'error': '启动日志不可用，请刷新后重试'})
            result.update({'query': query, 'serial': d.serial, 'label': d.label})
            anchor = criteria.get('anchor')
            if anchor is None and offset == 0 and result['results']:
                first = result['results'][0]
                anchor = (first['file'], first['file_off'])
            if anchor is not None:
                result['anchor'] = {'file': anchor[0], 'file_off': anchor[1]}
            if bounds is not None:
                result['bounds'] = bounds
            return response(200, result)
        if action == 'boot-log':
            boot_id = params.get('id', '')
            indexed_boots = boots()
            boot = next((item for item in indexed_boots if boot_id in boot_ids(item)), None)
            if not boot:
                return response(404, {'error': 'no such boot'})
            parts = boot_parts(boot, boot_id)
            if params.get('view') == 'preview':
                return self._preview(root, parts, params, current=bool(online and boot is indexed_boots[0]))
            try:
                data = self.read_epoch(root, dict(boot, parts=parts))
            except OSError:
                return response(404, {'error': 'boot log unavailable'})
            return response(200, {'id': boot_id, 'data': data.decode('utf-8', 'replace'),
                'data_b64': base64.b64encode(data).decode('ascii'), 'start_off': 0,
                'off': len(data), 'size': len(data), 'more': False})
        name = params.get('file', '')
        if name not in {entry['name'] for entry in files}:
            return response(404, {'error': 'no such log'})
        path = os.path.join(root, name)
        if params.get('view') == 'preview':
            return self._preview(root, [{'file': name, 'start': 0, 'end': None}], params,
                                 current=bool(online and name == self._current_serial_log(d)))
        if params.get('view') == 'lines':
            try:
                anchor = int(params['off']) if 'off' in params else None
                return response(200, dict(read_line_context(path, anchor), file=name))
            except ValueError:
                return response(400, {'error': '日志定位不在现有文件范围内'})
        if params.get('download', '0') == '1':
            return ArchiveDownload(path, name)
        try:
            offset = int(params.get('off', '-1'))
            if offset < -1:
                raise ValueError
            full = params.get('full', '0') == '1'
            # Open only regular files inside the selected board's directory, no symlink traversal.
            with open_archive(path) as source:
                size = os.fstat(source.fileno()).st_size
                start = (0 if full else max(0, size - 65536)) if offset == -1 else min(offset, size)
                source.seek(start)
                data = source.read() if full else source.read(65536)
            return response(200, {'file': name, 'data': data.decode('utf-8', 'replace'),
                'data_b64': base64.b64encode(data).decode('ascii'), 'start_off': start,
                'off': start + len(data), 'size': size, 'more': start + len(data) < size})
        except ValueError:
            return response(400, {'error': 'bad offset'})
        except OSError:
            return response(404, {'error': 'log unavailable'})

    @staticmethod
    def _live_preview(device):
        with device.log_lock:
            root = device.stable_dir()
            path = device.logpath or ''
            name = os.path.basename(path)
            if not serial_archive(name) or os.path.dirname(path) != root:
                name = next((file['name'] for file in device.log_files()
                             if serial_archive(file['name'])), '')
            if not name:
                return response(200, {'file': '', 'lines': [], 'end': 0})
            path = os.path.join(root, name)
            rows, left, _, end = read_preview_page(path, 0, None, before=True)
            if rows and left:
                # A long line can begin before the tail window. Its visible suffix
                # has no line-start offset to resolve in a complete archive view.
                with open_archive(path) as source:
                    source.seek(left - 1)
                    if source.read(1) != b'\n':
                        rows = rows[1:]
        return response(200, {'file': name, 'lines': rows, 'end': end})

    @staticmethod
    def _current_serial_log(device):
        today = time.strftime('%Y%m%d')
        path = device.logpath
        name = os.path.basename(path) if isinstance(path, str) else ''
        match = serial_archive(name)
        return name if match and match[1] == today else ''

    @staticmethod
    def _preview(root, parts, params, *, current=False):
        tracking = {'current': current} if 'tail' in params or 'after' in params else {}
        if not parts:
            return response(200, {'lines': [], 'file': '', 'previous': None, 'next': None,
                                  'range': {'start': 0, 'end': 0, 'size': 0}, **tracking})
        bases = [0]
        for part in parts:
            bases.append(bases[-1] + (0 if part['end'] is None else part['end'] - part['start']))
        seek = 'seek' in params
        append = 'after' in params
        tail = params.get('tail') == '1'
        try:
            if seek or append:
                position = int(params['seek' if seek else 'after'])
                if position < 0:
                    raise ValueError
                index = next((i for i, end in enumerate(bases[1:]) if position < end), len(parts) - 1)
                offset = parts[index]['start'] + position - bases[index]
            elif tail:
                index, offset = len(parts) - 1, None
            else:
                name = params.get('file') or parts[0]['file']
                index = next(i for i, part in enumerate(parts) if part['file'] == name)
                offset = int(params['off']) if 'off' in params else None
            part = parts[index]
            name = part['file']
            if params.get('complete') == 'auto' and not (seek or append) and params.get('before') != '1':
                complete = read_complete_preview(root, parts)
                if complete is not None:
                    lines, size = complete
                    end = size if part['end'] is None else part['end']
                    if offset is not None and not part['start'] <= offset <= end:
                        raise ValueError
                    return response(200, {'lines': lines, 'file': name, 'previous': None, 'next': None,
                                          'range': {'start': 0, 'end': size, 'size': size},
                                          'complete': True, **tracking})
            rows, left, right, end = read_preview_page(os.path.join(root, name), part['start'], part['end'],
                                                        offset, tail or params.get('before') == '1', seek=seek)
        except (ValueError, StopIteration):
            return response(400, {'error': '日志定位不在现有文件范围内'})
        except OSError:
            return response(404, {'error': 'log unavailable'})
        base = bases[index] - part['start']
        span = {'start': base + left, 'end': base + right,
                'size': base + end if part['end'] is None else bases[-1]}
        previous = {'file': name, 'off': left, 'before': '1'} if left > part['start'] else None
        following = {'file': name, 'off': right} if right < end else None
        if previous is None and index:
            part = parts[index - 1]
            previous = {'file': part['file'], 'off': part['end'], 'before': '1'}
        if following is None and index + 1 < len(parts):
            part = parts[index + 1]
            following = {'file': part['file'], 'off': part['start']}
        return response(200, {'lines': rows, 'file': name, 'previous': previous, 'next': following,
                              'range': span, **tracking})

    def _task_window(self, device, task_id, allow_connection_history, actor):
        from .tasks import TaskError

        tasks = getattr(self.manager, 'tasks', None)
        if not tasks or not device.serial or not allow_connection_history:
            return response(403, {'error': '当前授权不能读取任务时段的历史串口'})
        try:
            task = tasks.store.get(task_id)
        except TaskError as error:
            return response(error.status, {'error': str(error)})
        if (not self.batch_owner and identification_batch(task) or actor != 'web' and task['actor'] != actor
                or not tasks.store.visible_serial(task, device.serial)):
            return response(404, {'error': '该板卡不在此任务的目标中'})
        end = task['updated']
        start = max(task['created'], end - 300)
        return response(200, self.serial_interval(device, start, end))

    @staticmethod
    def serial_interval(device, start, end):
        start_text, end_text = (time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(stamp)).encode()
                                for stamp in (start, end))
        output = bytearray()
        limited = False
        for entry in reversed(device.log_files()):
            if entry['kind'] != 'serial' or not start_text[:10].decode() <= entry['date'] <= end_text[:10].decode():
                continue
            with open_archive(os.path.join(device.stable_dir(), entry['name'])) as source:
                skip = max(0, os.fstat(source.fileno()).st_size - (16 << 20))
                if skip:
                    limited = True
                    source.seek(skip)
                    source.readline(16384)
                for line in source:
                    if len(line) >= 21 and line[19:21] == b'  ' and start_text <= line[:19] <= end_text:
                        output.extend(line)
                        if len(output) > (512 << 10):
                            limited = True
                            del output[:len(output) - (512 << 10)]
        if limited and output and not output[:4].isdigit():
            first_newline = output.find(b'\n')
            del output[:first_newline + 1]
        return {'data': output.decode('utf-8', 'replace'), 'from': start, 'to': end, 'limited': limited}

    def compare(self, values):
        params = parameters(values)
        if params is None:
            return response(400, {'error': 'invalid query parameters'})
        selected = []
        for side in ('left', 'right'):
            key = params.get(side + '_key', '')
            serial = params.get(side + '_serial', '')
            boot_id = params.get(side + '_id', '')
            device = self.manager.resolve(key) if key else None
            if not device or not serial or device.serial != serial:
                return response(404, {'error': '%s device unavailable' % side})
            try:
                boot = next((item for item in device.boot_epochs() if boot_id in boot_ids(item)), None)
            except OSError:
                return response(404, {'error': 'boot log unavailable'})
            if not boot:
                return response(404, {'error': '%s boot unavailable' % side})
            if boot['size'] > MAX_BOOT_BYTES:
                return response(413, {'error': '%s boot exceeds 4 MiB' % side})
            selected.append((device, boot))
        try:
            data = [self.read_epoch(device.stable_dir(), boot) for device, boot in selected]
            comparison = self.compare_boots(*data)
        except OSError:
            return response(404, {'error': 'boot log unavailable'})
        except ValueError as error:
            return response(413, {'error': str(error)})
        comparison['left'] = {'key': selected[0][0].key, 'serial': selected[0][0].serial,
                              'boot': _boot_metadata(selected[0][1])}
        comparison['right'] = {'key': selected[1][0].key, 'serial': selected[1][0].serial,
                               'boot': _boot_metadata(selected[1][1])}
        return response(200, comparison)
