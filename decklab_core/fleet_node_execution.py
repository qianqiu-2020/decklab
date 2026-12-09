"""Translate a bounded fleet command into a board-scoped collector operation."""
import base64
import binascii
import hashlib
import http.client
import json
import re
import secrets
import time
from urllib.parse import urlencode


class FleetError(ValueError):
    def __init__(self, message, status=400, code=''):
        super().__init__(message)
        self.status, self.code = status, code


def valid_id(value):
    return isinstance(value, str) and bool(re.fullmatch(r'[a-f0-9]{32}', value))


TASK_FIELDS = {
    'board-test': {'case', 'case_revision', 'rounds', 'seconds'},
    'identify': set(),
    'serial-command': {'command', 'timeout'},
    'ssh-command': {'command', 'timeout'},
    'adb-command': {'command', 'timeout'},
    'hardware-reset': set(), 'hardware-power-on': set(), 'hardware-power-off': set(), 'hardware-wake': set(),
    'hardware-enter-download': set(),
    'flash-preview': {'artifact_id', 'mode', 'selections', 'verify', 'target_storage', 'reset_after',
                      'skip_ec', 'firmware_artifact_id', 'firmware_table', 'loader_source', 'binding_revision'},
    'flash': {'plan_id', 'binding_revision'},
    'image-download': {'name', 'url', 'sha256'},
}
FLASH_TASKS = frozenset(('flash-preview', 'flash', 'image-download'))
CHANNELS = frozenset(('serial', 'ssh', 'adb'))
MAX_OFFSET = (1 << 63) - 1
TASK_LOG_PAGE_BYTES = 32 * 1024
FINAL_TASK_STATES = frozenset(('completed', 'failed', 'cancelled', 'interrupted'))


def uncertain_collector_response(error):
    return error.status >= 500 or error.status == 408


def resource_id(row):
    management = row.get('management') or {}
    if management.get('provider') == 'redfish':
        if management.get('resource_id'):
            return management['resource_id']
        if management.get('system_uuid'):
            return 'redfish:' + str(management['system_uuid']).lower()
    return row['serial']


def features(row):
    management = row.get('management') or {}
    if 'links' in row:
        links = row['links']
        caps = set()
        if not isinstance(links, dict):
            return caps, False
        online = management.get('reachable') is True
        for link in links.values():
            if not isinstance(link, dict) or not isinstance(link.get('capabilities'), list):
                continue
            state = link.get('state')
            if state not in ('connected', 'observed', 'configured', 'last_seen'):
                continue
            supported = {cap for cap in link['capabilities']
                         if isinstance(cap, str) and (cap in CHANNELS or cap in TASK_FIELDS)}
            caps.update(supported)
            if state == 'connected' and (supported or not link['capabilities']):
                online = True
        if 'serial' in caps:
            caps.update(('board-test', 'identify', 'task-serial-log'))
        caps.update(channel + '-command' for channel in CHANNELS if channel in caps)
        return caps, online
    wiring = row.get('usb_wiring') or {}
    info = row.get('info') or {}
    caps = set()
    if row.get('alive'):
        caps.update(('serial', 'board-test', 'identify', 'task-serial-log'))
        if (row.get('ssh_settings') or {}).get('saved') or str(info.get('sshd', '')).lower() in ('active', 'running'):
            caps.add('ssh')
    adb_present = (wiring.get('adb') or {}).get('state') == 'verified'
    flash_present = row.get('flash_connected') or (wiring.get('flash') or {}).get('state') == 'verified'
    if adb_present:
        caps.add('adb')
    if flash_present:
        caps.add('flash')
    caps.update(channel + '-command' for channel in CHANNELS if channel in caps)
    return caps, bool(row.get('alive') or adb_present or flash_present or management.get('reachable'))


class StationExecutor:
    def __init__(self, db, factory, lock):
        self.db, self.factory, self.lock = db, factory, lock

    def request(self, route, actor='fleet/inventory', *, body=None, query=None):
        # All routes are constants chosen here. Neither the center nor its CI clients
        # supply local URLs, credentials, actor, device selector, or lease proof.
        conn = self.factory(30)
        headers = {'Content-Type': 'application/json', 'X-DeckLab-Actor': actor, 'X-DeckLab-Fleet': '1'}
        if query:
            route += '?' + urlencode(query)
        try:
            data = None if body is None else json.dumps({**body, 'actor': actor}).encode()
            conn.request('GET' if data is None else 'POST', route, body=data, headers=headers)
            response = conn.getresponse()
            raw = response.read(8 * 1024 * 1024 + 1)
            if len(raw) > 8 * 1024 * 1024:
                raise ValueError()
            reply = json.loads(raw)
            if not isinstance(reply, dict):
                raise ValueError()
            if not 200 <= response.status < 300 or reply.get('ok') is False:
                code = reply.get('code')
                raise FleetError('工位拒绝操作（HTTP %d）' % response.status, response.status,
                                code if isinstance(code, str) and re.fullmatch('[a-z0-9-]{1,64}', code) else '')
            return reply
        except FleetError:
            raise
        except (OSError, ValueError, http.client.HTTPException):
            raise FleetError('工位操作回执未确认', 502) from None
        finally:
            conn.close()

    def devices(self):
        rows = self.request('/api/devices').get('devices')
        if not isinstance(rows, list):
            raise FleetError('工位清单暂时不可用', 502)
        verified = {}
        for row in rows:
            if not isinstance(row, dict):
                continue
            serial = row.get('serial')
            if not isinstance(serial, str) or not serial:
                continue
            if serial in verified or row.get('identity_error') or (row.get('info') or {}).get('identity_status') != 'confirmed':
                verified[serial] = None
            else:
                verified[serial] = row
        return {sn: row for sn, row in verified.items() if row and row.get('connection_id') and row.get('key')}

    def inventory(self, config):
        resources = []
        for sn, row in self.devices().items():
            if not config['share_all'] and sn not in config['shared_serials']:
                continue
            caps, online = features(row)
            if not online:
                continue
            legacy = 'links' not in row
            query = {'serial': sn, 'key': row['key'], 'connection_id': row['connection_id']}
            mgmt = row.get('management') or {}
            try:
                if legacy:
                    hardware = self.request('/api/hardware', query=query)
                    actions = set(hardware['actions'])
                    if mgmt.get('provider') == 'redfish':
                        actions.intersection_update(mgmt.get('actions', []))
                    caps.update('hardware-' + a for a in actions if 'hardware-' + a in TASK_FIELDS)
                owner = row['input_owner'] if 'input_owner' in row else self.read_owner(query)
                available = not (row.get('busy') or row.get('operation') or owner)
            except (FleetError, KeyError, TypeError):
                available = False
            if legacy and mgmt.get('provider') != 'redfish':
                try:
                    flash = self.request('/api/flash-capabilities', query=query)
                    if flash.get('supported') is True:
                        caps.add('flash')
                    elif flash.get('configured'):
                        caps.discard('flash')
                except FleetError:
                    caps.discard('flash')
            info = row.get('info') or {}
            resources.append({'id': resource_id(row), 'serial': sn, 'model': str(info.get('model') or row.get('label') or sn)[:120],
                              'capabilities': sorted(caps), 'available': available,
                              'present': True,
                              'connection_id': row['connection_id']})
        return resources

    def read_owner(self, target, actor='fleet/inventory'):
        reply = self.request('/api/input-owner', actor, query=target)
        owner = reply.get('input_owner')
        if 'input_owner' not in reply or owner is not None and (not isinstance(owner, dict) or not owner.get('id')):
            raise FleetError('无法确认工位占用状态', 502)
        return owner

    def flash_capabilities(self, target, actor):
        # Resolve a discovered USB generation only when the station has no
        # configured binding. A disabled binding must remain disabled.
        caps = self.request('/api/flash-capabilities', actor, query=target)
        if not caps.get('configured') and not caps.get('supported'):
            found = self.request('/api/flash-capabilities', actor, query={**target, 'resolve_target': 1})
            usb = found.get('automatic_target') or {}
            if (usb.get('serial') == target['serial'] and usb.get('target_id') and usb.get('target_generation')):
                caps = self.request('/api/flash-capabilities', actor, query={
                    'target_id': usb['target_id'], 'target_generation': usb['target_generation'], 'serial': target['serial']})
        if caps.get('board_serial') != target['serial'] or caps.get('supported') is not True:
            raise FleetError('当前板卡没有已核实且允许执行的刷机绑定', 409)
        return {k: caps[k] for k in ('board_serial', 'binding_revision', 'profile', 'target_id', 'target_generation',
                                    'storages', 'modes', 'verification', 'artifacts') if k in caps}

    def process(self, cmd, current_config):
        if not isinstance(cmd, dict) or not valid_id(cmd.get('command_id')) or not valid_id(cmd.get('allocation_id')):
            raise FleetError('中心返回的操作编号无效', 502)
        command_id, aid, kind = cmd['command_id'], cmd['allocation_id'], cmd.get('kind')
        if not isinstance(kind, str):
            raise FleetError('中心返回的操作类型无效', 502)
        sig = hashlib.sha256(json.dumps(cmd, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
        with self.lock:
            prior = self.db.execute('SELECT * FROM commands WHERE id=?', (command_id,)).fetchone()
            if prior and prior['signature'] != sig:
                raise FleetError('中心操作编号被重复用于不同请求', 409)
            if prior and prior['receipt']:
                with self.db:
                    self.db.execute('UPDATE commands SET pending=1 WHERE id=?', (command_id,))
                return json.loads(prior['receipt'])
            if not prior:
                with self.db:
                    self.db.execute('INSERT INTO commands(id,signature,allocation,kind) VALUES(?,?,?,?)',
                                    (command_id, sig, aid, kind))
            try:
                args = cmd.get('args')
                if not isinstance(args, dict):
                    raise FleetError('无效的工位操作参数')
                deadline = cmd.get('valid_until', 0)
                if type(deadline) is not int or deadline < 0:
                    raise FleetError('无效的操作截止时间')
                if deadline and deadline <= time.time() and not prior:
                    raise FleetError('操作已过期，工位尚未执行', 409, 'not-issued')
                result = self.execute(cmd, args, current_config(), bool(prior))
                if result is None:
                    return None  # The center will deliver the same operation on the next heartbeat.
                status = 'ok'
                # Large task reports remain available by their original ID at
                # the station. A single report must not stop the heartbeat queue.
                size = len(json.dumps(result, ensure_ascii=False, separators=(',', ':')).encode())
                if size > 256 * 1024:
                    result = {k: result[k] for k in ('task_id', 'kind', 'state', 'outcome') if k in result}
                    result.update(details_at_station=True, bytes=size)
            except FleetError as error:
                status = 'failed'
                code = error.code or 'station-error'
                if (kind in ('task-get', 'task-serial-log', 'terminal-read') and uncertain_collector_response(error)
                        and code not in ('stale-lease', 'lease-recovery')):
                    # A lost read cannot leave a board action in doubt. Even
                    # older centers keep the lease active on a failed read.
                    code = 'collector-read-unavailable'
                elif uncertain_collector_response(error) or error.code in ('stale-lease', 'lease-recovery'):
                    status = 'unknown'
                elif error.status == 423 or error.code in ('input-owned', 'busy'):
                    status = 'busy'
                result = {'error': str(error), 'code': code}
            receipt = {'command_id': command_id, 'status': status, 'result': result}
            with self.db:
                self.db.execute('UPDATE commands SET receipt=? WHERE id=?', (json.dumps(receipt), command_id))
                if kind == 'claim' and not prior and (status == 'busy' or result.get('code') == 'not-issued'):
                    self.db.execute("DELETE FROM allocations WHERE id=? AND state='claiming' AND generation=0 "
                                    "AND resource=? AND binding=?", (aid, cmd.get('resource_id'), cmd.get('connection_id')))
                if status == 'unknown' and kind in ('terminal-write', 'terminal-open', 'task-start'):
                    self.db.execute("UPDATE allocations SET state='uncertain' WHERE id=? AND state='active'", (aid,))
            return receipt

    def execute(self, cmd, args, config, replay):
        cid, aid, kind = cmd['command_id'], cmd['allocation_id'], cmd['kind']
        serial, binding = cmd.get('serial'), cmd.get('connection_id')
        saved = self.db.execute('SELECT * FROM allocations WHERE id=?', (aid,)).fetchone()
        if saved and (saved['resource'], saved['serial'], saved['binding']) != (cmd.get('resource_id'), serial, binding):
            raise FleetError('操作与原分配的设备身份不符', 409)
        if kind == 'claim':
            return self.claim(cmd, args, config, saved)
        if not saved or saved['state'] not in ('active', 'uncertain'):
            # A release response can be lost between local commit and the outbox.
            if kind == 'release' and saved and saved['state'] == 'released':
                return {'released': True}
            raise FleetError('未找到当前工位分配', 409, 'stale-lease')
        actor = saved['actor']
        proof = {'id': saved['lease_id'], 'token': saved['token'], 'generation': saved['generation']}
        target = {'key': saved['key'], 'serial': serial}
        try:
            owner = self.read_owner(target, actor)
        except FleetError as error:
            if (replay and kind in ('terminal-open', 'renew') and cmd.get('valid_until', 0) > time.time()
                    and uncertain_collector_response(error)):
                return None
            raise

        def our_owner(observed):
            return bool(observed and observed.get('id') == proof['id'] and observed.get('generation') == proof['generation']
                        and observed.get('actor') == actor)
        ours = our_owner(owner)
        if kind == 'release':
            if ours:
                if (saved['state'] != 'active'
                        or self.db.execute('SELECT 1 FROM terminals WHERE allocation=?', (aid,)).fetchone()):
                    raise FleetError('请先核对未决操作并关闭此分配的终端', 423)
                for job in self.db.execute('SELECT task_id FROM jobs WHERE allocation=?', (aid,)).fetchall():
                    task = self.read_task(job['task_id'], actor, serial)
                    if task.get('state') in ('running', 'queued'):
                        raise FleetError('原任务仍在运行', 423)
                    if (task.get('kind') not in ('image-download', 'flash-preview')
                            and (task.get('outcome') in ('issued', 'unknown') or task.get('state') == 'interrupted')):
                        raise FleetError('原任务的物理结果未确定，请先在工位核查', 409, 'lease-recovery')
                reply = self.request('/api/input-release', actor, body={**target, 'scope': 'board', 'execution_lease': proof})
                if 'input_owner' not in reply or reply['input_owner'] is not None:
                    raise FleetError('无法确认占用已释放', 502)
            with self.db:
                self.db.execute("UPDATE allocations SET state='released',token='' WHERE id=?", (aid,))
                self.db.execute('DELETE FROM terminals WHERE allocation=?', (aid,))
                self.db.execute('DELETE FROM jobs WHERE allocation=?', (aid,))
                self.db.execute('DELETE FROM flash_previews WHERE allocation=?', (aid,))
            return {'released': True}
        # Check the actual gate for reads too. A stale project ticket must not read
        # board output after a local administrator has revoked or replaced its lease.
        if (not ours or owner.get('state') != 'active'
                and not (owner.get('state') == 'recovery' and kind in ('task-get', 'terminal-close'))):
            raise FleetError('工位占用已到期或变更', 409, 'stale-lease')
        if saved['state'] == 'uncertain' and kind not in ('task-get', 'terminal-read', 'terminal-close'):
            raise FleetError('上次操作尚未核实，请查看原任务或终端', 409, 'lease-recovery')
        if kind == 'renew':
            return self.renew(cmd, args.get('ttl'), actor, target, proof, owner, replay)
        grants = json.loads(saved['capabilities'])
        if kind == 'task-serial-log':
            if 'serial' not in grants:
                raise FleetError('此次分配没有授权串口日志', 403)
            # The archive is attached to the task and board, including across
            # a serial reconnect. The active lease still fences both reads.
            page = self.task_serial_log(aid, args, actor, target)
            current = self.read_owner(target, actor)
            if not our_owner(current) or current.get('state') != 'active':
                raise FleetError('读取期间工位占用已到期或变更', 409, 'stale-lease')
            return page
        target['connection_id'] = binding
        write = {**target, 'execution_lease': proof}
        if kind == 'flash-capabilities':
            if 'flash' not in grants or args:
                raise FleetError('此次分配没有授权该刷机查询', 403)
            return self.flash_capabilities(target, actor)
        if kind == 'flash-selection':
            if 'flash' not in grants:
                raise FleetError('此次分配没有授权确认刷机', 403)
            return self.flash_selection(aid, cid, args, target, proof, actor, replay)
        if kind == 'task-start':
            return self.start_task(cmd, args, saved, target, proof, replay)
        if kind == 'task-get':
            return self.task_result(aid, args.get('task_id'), actor, serial)
        if kind == 'terminal-open':
            channel = args.get('channel')
            if not isinstance(channel, str) or channel not in CHANNELS:
                raise FleetError('不支持此终端通道')
            if channel not in json.loads(saved['capabilities']):
                raise FleetError('此次分配没有授权该通道', 403)
            if channel == 'serial':
                sid = 'serial'
                start_offset = self.serial_tail(actor, target)
            else:
                sid = self.open_terminal(cmd, channel, actor, write, replay)
                if sid is None:
                    return None
                start_offset = 0
            if not isinstance(sid, str) or not re.fullmatch(r'[A-Za-z0-9_-]{1,100}', sid):
                raise FleetError('工位终端回执缺少会话编号', 502)
            with self.db:
                self.db.execute('INSERT OR IGNORE INTO terminals(allocation,sid,channel,start_offset) VALUES(?,?,?,?)',
                                (aid, sid, channel, start_offset))
            return {'session_id': sid}
        sid = args.get('session_id')
        if kind not in ('terminal-read', 'terminal-write', 'terminal-close') or not isinstance(sid, str):
            raise FleetError('当前分配无权访问此终端', 403)
        terminal = self.db.execute('SELECT start_offset FROM terminals WHERE allocation=? AND sid=?', (aid, sid)).fetchone()
        if not terminal:
            raise FleetError('当前分配无权访问此终端', 403)
        if kind == 'terminal-read':
            off = args.get('offset', 0)
            if type(off) is not int or not 0 <= off <= MAX_OFFSET:
                raise FleetError('无效的输出偏移')
            origin = terminal['start_offset']
            if origin is None:
                # An older station did not record a visibility boundary. Start
                # its shared UART at the current tail, like a freshly opened session.
                origin = self.serial_tail(actor, target) if sid == 'serial' else 0
                with self.db:
                    self.db.execute('UPDATE terminals SET start_offset=? WHERE allocation=? AND sid=?', (origin, aid, sid))
            data = self.request('/api/session', actor, query={**target, 'sid': sid, 'off': origin + off, 'wait': '0'})
            try:
                raw = base64.b64decode(data['data_b64'], validate=True)
                start = data['off'] - len(raw) - origin
                if data.get('sid') != sid or start < off:
                    raise ValueError()
            except (KeyError, binascii.Error, TypeError, ValueError):
                raise FleetError('无效的工位终端回执', 502) from None
            block = raw[:16 * 1024]
            current = self.request('/api/input-owner', actor, query=target).get('input_owner')
            if not our_owner(current) or current.get('state') != 'active':
                raise FleetError('读取期间工位占用已到期或变更', 409, 'stale-lease')
            return {'session_id': sid, 'off': start + len(block), 'gap': start > off, 'alive': data.get('alive', False),
                    'data_b64': base64.b64encode(block).decode()}
        if kind == 'terminal-write':
            text = args.get('text')
            if not isinstance(text, str) or not 1 <= len(text.encode()) <= 16384:
                raise FleetError('无效的终端输入长度')
            if replay:
                raise FleetError('终端输入已提交但回执未确认，请先查看输出', 502)
            self.request('/api/session-send', actor, body={**write, 'sid': sid, 'data': text})
            return {'session_id': sid, 'sent': True}
        if sid != 'serial':
            self.request('/api/session-close', actor, body={**write, 'sid': sid})
        with self.db:
            self.db.execute('DELETE FROM terminals WHERE allocation=? AND sid=?', (aid, sid))
        return {'closed': True}

    def renew(self, cmd, ttl, actor, target, proof, owner, replay):
        if type(ttl) is not int or not 30 <= ttl <= 3600:
            raise FleetError('无效的租约时长')
        request_id = cmd['command_id']
        if not replay:
            before = self.renewal_expiry(owner, actor, target, proof)
            with self.db:
                self.db.execute('UPDATE commands SET lease_expires_before=? WHERE id=?', (before, request_id))
            try:
                reply = self.request('/api/input-renew', actor, body={**target, 'ttl': ttl, 'execution_lease': proof})
                return {'expires': self.renewal_expiry(reply.get('input_owner'), actor, target, proof)}
            except FleetError as error:
                if not uncertain_collector_response(error):
                    raise
        else:
            # A fleet command holds the only local renewal proof for this lease.
            # Sync is serialized across Web processes. Observe its result after
            # a lost reply without giving the original lease another extension.
            before = self.db.execute('SELECT lease_expires_before FROM commands WHERE id=?', (request_id,)).fetchone()[0]
            if before is not None:
                expires = self.renewal_expiry(owner, actor, target, proof)
                if expires != before:
                    return {'expires': expires}
        if before is not None and cmd.get('valid_until', 0) > time.time():
            return None
        raise FleetError('原续租回执未确认，请核对工位', 409, 'lease-recovery')

    @staticmethod
    def renewal_expiry(owner, actor, target, proof):
        expires = owner.get('expires') if isinstance(owner, dict) else None
        now = time.time()
        if (type(expires) not in (int, float) or not now < expires <= now + 3601
                or owner.get('serial') != target['serial'] or owner.get('state') != 'active'
                or owner.get('actor') != actor or owner.get('id') != proof['id']
                or owner.get('generation') != proof['generation']):
            raise FleetError('续租回执与原占用不符', 502)
        return expires

    def open_terminal(self, cmd, channel, actor, target, replay):
        request_id = cmd['command_id']
        kind = channel + '-connect'
        deadline = cmd.get('valid_until', 0)
        query = {'request_id': request_id, 'serial': target['serial']}
        try:
            if replay:
                reply = self.request('/api/task', actor, query=query)
            else:
                reply = self.request('/api/task-start', actor, body={**target, 'kind': kind, 'request_id': request_id})
        except FleetError as error:
            if uncertain_collector_response(error) or (replay and error.status == 404):
                if deadline > time.time():
                    return None
                raise FleetError('原终端创建回执未确认', 502) from None
            raise

        task = reply.get('task')
        targets = task.get('targets') if isinstance(task, dict) else None
        if (not isinstance(targets, list) or len(targets) != 1 or not isinstance(targets[0], dict)
                or task.get('request_id') != request_id or task.get('actor') != actor or task.get('kind') != kind
                or targets[0].get('serial') != target['serial'] or targets[0].get('connection_id') != target['connection_id']):
            raise FleetError('工位终端任务回执与原分配不符', 502)
        state = task.get('state')
        if state in ('queued', 'running') and deadline > time.time():
            return None
        result = task.get('result') if isinstance(task.get('result'), dict) else {}
        if state == 'completed' and result.get('ok') is True:
            sid = result.get('sid')
            if isinstance(sid, str) and sid != 'serial' and re.fullmatch(r'[A-Za-z0-9_-]{1,100}', sid):
                return sid
        if state in ('cancelled', 'failed') and task.get('outcome') not in ('issued', 'unknown'):
            code = result.get('code')
            raise FleetError('工位未能打开原终端任务', 409,
                             code if isinstance(code, str) and re.fullmatch('[a-z0-9-]{1,64}', code) else '')
        raise FleetError('原终端创建结果待核对', 502)

    def serial_tail(self, actor, target):
        # A nonblocking read past the end returns the collector's current byte
        # offset with an empty body, even when it preloads archived UART output.
        reply = self.request('/api/session', actor, query={**target, 'sid': 'serial', 'off': MAX_OFFSET, 'wait': '0'})
        if reply.get('sid') != 'serial' or not reply.get('alive'):
            raise FleetError('串口未连接', 409)
        off = reply.get('off')
        if type(off) is not int or not 0 <= off <= MAX_OFFSET or reply.get('data_b64') != '':
            raise FleetError('工位串口偏移无效', 502)
        return off

    def read_task(self, task_id, actor, serial):
        task = self.request('/api/task', actor, query={'id': task_id, 'serial': serial}).get('task') or {}
        if task.get('actor') != actor or task.get('id') != task_id:
            raise FleetError('工位任务回执与当前分配不符', 502)
        return task

    def flash_selection(self, aid, cid, args, target, proof, actor, replay):
        preview, task_id = args.get('preview'), args.get('task_id')
        layout = args.get('layout_digest')
        fields = {'task_id', 'layout_digest', 'preview', 'selections' if preview else 'plan_id'}
        if (type(preview) is not bool or set(args) - fields or not isinstance(layout, str)
                or not re.fullmatch('[0-9a-f]{64}', layout) or not isinstance(task_id, str)):
            raise FleetError('无效的分区选择')
        if not self.db.execute('SELECT 1 FROM jobs WHERE allocation=? AND task_id=?', (aid, task_id)).fetchone():
            raise FleetError('当前分配无权确认此刷机任务', 403)
        task = self.read_task(task_id, actor, target['serial'])
        if task.get('kind') != 'flash':
            raise FleetError('该任务不支持刷机确认')
        body = {'key': target['key'], 'serial': target['serial'], 'id': task_id, 'layout_digest': layout,
                'execution_lease': proof}
        if task.get('flash_targets'):
            original, = task['flash_targets']
            body.update(target_id=original['target_id'], target_generation=original['generation'])
        if preview:
            body.update(preview=True, selections=args.get('selections', []))
            reply = self.request('/api/flash-selection', actor, body=body)
            return {k: reply[k] for k in ('plan', 'inspection', 'payload_candidates') if k in reply}
        plan_id = args.get('plan_id')
        if not isinstance(plan_id, str) or not re.fullmatch('[a-f0-9]{24}', plan_id):
            raise FleetError('请先核对本任务的分区预览')
        # The collector checks the actor, board, selection task, layout digest and
        # the prepared plan. It records this exact request before unblocking the writer.
        identity = {'plan_id': plan_id, 'request_id': cid, 'layout_digest': layout}
        if replay:
            if (task.get('flash') or {}).get('selection_request') != identity:
                raise FleetError('原分区确认结果待核实', 409, 'lease-recovery')
        else:
            try:
                reply = self.request('/api/flash-selection', actor, body={**body, **identity})
                if (reply.get('task') or {}).get('id') != task_id:
                    raise FleetError('原分区确认回执不匹配', 502)
            except FleetError as error:
                if error.status < 500 and error.status != 408:
                    raise
                task = self.read_task(task_id, actor, target['serial'])
                if (task.get('flash') or {}).get('selection_request') != identity:
                    raise FleetError('原分区确认结果待核实', 409, 'lease-recovery')
        return {'task_id': task_id, 'confirmed': True, 'plan_id': plan_id}

    def claim(self, cmd, args, config, saved):
        aid, serial, binding = cmd['allocation_id'], cmd.get('serial'), cmd.get('connection_id')
        enabled = not config['paused'] and (config['share_all'] or serial in config['shared_serials'])
        deadline = cmd.get('valid_until', 0)
        failure = 'lease-recovery' if saved else 'not-issued'
        allowed = args.get('capabilities')
        if (not isinstance(allowed, list) or len(allowed) > 64
                or any(not isinstance(cap, str) or not re.fullmatch('[a-z0-9-]{1,64}', cap) for cap in allowed)):
            raise FleetError('无效的分配能力列表')
        if not saved and (not enabled or deadline and deadline <= time.time()):
            raise FleetError('工位暂停接单或申请已过期', 423)
        if saved and saved['state'] not in ('claiming', 'active'):
            raise FleetError('原占用已失效', 409, 'stale-lease')
        if type(args.get('ttl')) is not int or not 30 <= args['ttl'] <= 3600:
            raise FleetError('无效的租约时长')
        try:
            row = self.devices().get(serial)
        except FleetError:
            if saved:
                raise FleetError('无法核对原工位设备', 409, failure) from None
            raise
        if not row or row['connection_id'] != binding:
            raise FleetError('工位设备身份或连接已变更', 409, failure)
        rid = resource_id(row)
        caps, online = features(row)
        if rid != cmd.get('resource_id') or not online:
            raise FleetError('工位资源当前不可用', 409, failure)
        if 'links' in row and not set(allowed).issubset(caps):
            raise FleetError('工位设备能力已变更', 409, failure)
        target = {'key': row['key'], 'serial': serial, 'connection_id': binding}
        if saved and saved['key'] != target['key']:
            raise FleetError('工位设备身份或连接已变更', 409, failure)
        if not saved:
            project = args.get('project', '')
            project_label = re.sub('[^a-zA-Z0-9._-]', '_', str(project)[:32])
            with self.db:
                self.db.execute('INSERT INTO allocations(id,resource,key,serial,binding,actor,token,lease_id,state,capabilities) '
                                "VALUES(?,?,?,?,?,?,?,?,'claiming',?)",
                                (aid, rid, row['key'], serial, binding, 'fleet/' + project_label + '/' + aid,
                                 secrets.token_urlsafe(32), secrets.token_hex(16), json.dumps(sorted(set(allowed)))))
            saved = self.db.execute('SELECT * FROM allocations WHERE id=?', (aid,)).fetchone()
            try:
                answer = self.request('/api/input-claim', saved['actor'], body={**target, 'scope': 'board', 'ttl': args['ttl'],
                    'fleet_claim': {'id': saved['lease_id'], 'token': saved['token'], 'expires_before': deadline}})
                proof = answer.get('execution_lease') or {}
                owner = answer.get('input_owner') or {}
            except FleetError as error:
                if error.status < 500 and error.status != 408:
                    if error.status != 423 and error.code not in ('stale-lease', 'lease-recovery'):
                        raise FleetError(str(error), error.status, 'not-issued') from None
                    raise
                proof, owner = self.observed_claim(saved, target)
        else:
            proof, owner = self.observed_claim(saved, target)
        if (proof.get('id') != saved['lease_id'] or proof.get('token') != saved['token']
                or type(proof.get('generation')) is not int or proof['generation'] < 1
                or saved['generation'] not in (0, proof['generation'])
                or owner.get('id') != saved['lease_id'] or owner.get('generation') != proof['generation']
                or owner.get('serial') != serial or owner.get('actor') != saved['actor'] or owner.get('state') != 'active'):
            raise FleetError('工位占用回执不匹配', 502)
        with self.db:
            self.db.execute("UPDATE allocations SET generation=?,state='active' WHERE id=?", (proof['generation'], aid))
        return {'expires': owner['expires']}

    def observed_claim(self, saved, target):
        # The original request may have reached the collector. Read back the
        # caller-generated lease identity without sending another claim.
        try:
            owner = self.read_owner(target, saved['actor']) or {}
        except FleetError:
            raise FleetError('无法核对原工位占用', 409, 'lease-recovery') from None
        return {'id': saved['lease_id'], 'token': saved['token'], 'generation': owner.get('generation')}, owner

    def start_task(self, cmd, args, saved, target, proof, replay):
        cid, aid, actor, serial = cmd['command_id'], saved['id'], saved['actor'], saved['serial']
        grants = json.loads(saved['capabilities'])
        write = {**target, 'execution_lease': proof}
        task_kind, params = args.get('kind'), args.get('params', {})
        if (not isinstance(task_kind, str) or task_kind not in TASK_FIELDS or not isinstance(params, dict)
                or set(params) - TASK_FIELDS[task_kind]):
            raise FleetError('此任务种类或参数不支持中心分配')
        if ('flash' if task_kind in FLASH_TASKS else task_kind) not in grants:
            raise FleetError('此次分配没有授权该任务', 403)
        if replay:
            try:
                reply = self.request('/api/task', actor, query={'request_id': cid, 'serial': serial})
            except FleetError:
                raise FleetError('原任务结果尚未核实', 502) from None
        else:
            route = '/api/task-start'
            body = {**params, **write, 'kind': task_kind, 'request_id': cid}
            if task_kind == 'image-download':
                route = '/api/image-download'
                body.pop('kind')
            elif task_kind == 'flash-preview':
                route = '/api/flash-plan'
                caps = self.flash_capabilities(target, actor)
                if ('binding_revision' in params and
                        (type(params['binding_revision']) is not int or params['binding_revision'] != caps['binding_revision'])):
                    raise FleetError('刷机绑定已变更，请重新读取', 409)
                body['binding_revision'] = caps['binding_revision']
                if caps.get('target_id'):
                    body.update(target_id=caps['target_id'], target_generation=caps['target_generation'])
                body.pop('kind')
                body.pop('connection_id')
            elif task_kind == 'flash':
                plan_id, revision = params.get('plan_id'), params.get('binding_revision')
                if not isinstance(plan_id, str) or not re.fullmatch('[0-9a-f]{24}', plan_id) or type(revision) is not int:
                    raise FleetError('请指定已查看的刷机计划及绑定版本')
                plan = self.db.execute('SELECT * FROM flash_previews WHERE allocation=? AND plan_id=? AND binding_revision=?',
                                       (aid, plan_id, revision)).fetchone()
                if not plan:
                    raise FleetError('请先读取本次分配的刷机预览并核对写入范围', 409)
                body.pop('connection_id')
                if plan['target_id']:
                    body.update(target_id=plan['target_id'], target_generation=plan['target_generation'])
            try:
                reply = self.request(route, actor, body=body)
            except FleetError as error:
                if error.status < 500 and error.status != 408:
                    raise
                try:
                    reply = self.request('/api/task', actor, query={'request_id': cid, 'serial': serial})
                except FleetError:
                    raise FleetError('原任务结果尚未核实', 502) from None
        task = reply.get('task', {})
        if task.get('request_id') != cid and task_kind == 'image-download':
            # The catalog may bind a new request to this allocation's already
            # downloaded file. Validate that exact alias at the collector.
            cached = self.request('/api/task', actor, query={'request_id': cid, 'serial': serial}).get('task') or {}
            if not cached.get('id') or cached['id'] != task.get('id'):
                raise FleetError('镜像缓存回执不匹配', 502)
        elif task.get('request_id') != cid:
            raise FleetError('工位任务请求编号不匹配', 502)
        if task.get('actor') != actor or task.get('kind') != task_kind or not task.get('id'):
            raise FleetError('工位任务回执不匹配', 502)
        with self.db:
            self.db.execute('INSERT OR IGNORE INTO jobs VALUES(?,?)', (aid, task['id']))
        return {'task_id': task['id'], 'request_id': cid, 'state': task.get('state')}

    def allocated_task(self, aid, task_id, actor, serial):
        if not isinstance(task_id, str) or not re.fullmatch('[a-f0-9]{24}', task_id):
            raise FleetError('无效的任务编号')
        if not self.db.execute('SELECT 1 FROM jobs WHERE allocation=? AND task_id=?', (aid, task_id)).fetchone():
            raise FleetError('当前分配无权读取此任务', 403)
        return self.read_task(task_id, actor, serial)

    def task_serial_log(self, aid, args, actor, target):
        task_id, cursor = args.get('task_id'), args.get('cursor')
        task = self.allocated_task(aid, task_id, actor, target['serial'])
        if task.get('state') not in FINAL_TASK_STATES:
            raise FleetError('任务结束后可读取对应的串口归档', 409, 'task-not-finished')
        archive = self.request('/api/logs', actor, query={**target, 'task_window': task_id})
        if not isinstance(archive.get('data'), str) or type(archive.get('limited')) is not bool:
            raise FleetError('工位串口归档回执无效', 502)
        data = archive['data'].encode('utf-8')
        revision = hashlib.sha256(data).hexdigest()
        offset = 0
        if cursor is not None:
            if not isinstance(cursor, dict) or cursor.keys() != {'offset', 'revision'}:
                raise FleetError('无效的日志游标')
            offset = cursor['offset']
            if cursor['revision'] != revision:
                raise FleetError('日志归档已变化，请从第一页重新读取', 409, 'archive-changed')
            if type(offset) is not int or not 0 <= offset <= len(data):
                raise FleetError('无效的日志偏移')
        block = data[offset:offset + TASK_LOG_PAGE_BYTES]
        # Trim at a UTF-8 boundary so each page can be displayed by itself.
        try:
            page = block.decode('utf-8')
        except UnicodeDecodeError as error:
            if error.reason != 'unexpected end of data':
                raise FleetError('日志偏移不在字符边界') from None
            page = block[:error.start].decode('utf-8')
        following = offset + len(page.encode('utf-8'))
        return {'task_id': task_id, 'data': page, 'limited': archive['limited'], 'total_bytes': len(data),
                'from': archive.get('from'), 'to': archive.get('to'), 'offset': offset,
                'next': {'offset': following, 'revision': revision} if following < len(data) else None}

    def task_result(self, aid, task_id, actor, serial):
        task = self.allocated_task(aid, task_id, actor, serial)
        if task.get('kind') == 'flash-preview' and task.get('state') == 'completed':
            plan = (task.get('result') or {}).get('plan') or {}
            if (not isinstance(plan.get('id'), str) or not re.fullmatch('[0-9a-f]{24}', plan['id'])
                    or type(plan.get('binding_revision')) is not int):
                raise FleetError('工位刷机预览回执不完整', 502)
            with self.db:
                self.db.execute('INSERT OR IGNORE INTO flash_previews VALUES(?,?,?,?,?)', (aid, plan['id'],
                                plan['binding_revision'], plan.get('target_id'), plan.get('target_generation')))
        result = {'task_id': task_id, **{k: task[k] for k in ('request_id', 'kind', 'state', 'outcome', 'progress',
                                                             'result', 'error') if k in task}}
        if task.get('kind') == 'flash':
            details = task.get('flash') or {}
            result['flash'] = {k: details[k] for k in ('inspection', 'prepared_plan', 'selection_deadline',
                              'payload_candidates', 'write_result', 'verify_result', 'boot_result') if k in details}
        return result
