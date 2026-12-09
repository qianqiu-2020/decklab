"""Application actions shared by protocol adapters; no HTTP or global manager."""
import time
import sqlite3
from contextlib import nullcontext
from .results import response
from .api_contract import execution_capabilities
from .board_links import session_opener

from .config import RESCUE_BIN
from .transport import try_rescue
from .storage import IdentityError, validate_conflict_reason
from .file_transfer import TransferError
from .transactions import transactions_for, TransactionError
from . import __version__
from .hardware import ACTIONS, host_adapter
from .terminal_backend import SharedTerminal, control_session, screen_for
from .session_base import SessionBase
from .native_terminal_journal import terminal_journal
from .adb_native import GuardedCOMWriteError, guarded_com_write_enabled
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError
from .request_client import request_client_id, valid_client_id


def capabilities():
    """Protocol features, not a promise that a particular board supports a shell."""
    return response(200, execution_capabilities(__version__, ACTIONS, host_adapter()))




def validate_identify_request(payload, actor):
    """Association is a human confirmation, never an agent or implicit action."""
    init_marker = payload.get('init_boot_marker', False)
    if type(init_marker) is not bool:
        return response(400, {'ok': False, 'error': 'init_boot_marker must be a boolean'})
    if 'association' not in payload:
        return None
    if actor != 'web':
        return response(403, {'ok': False, 'error': '只有网页操作者可以确认关联历史档案'})
    association = payload['association']
    if (not isinstance(association, dict) or set(association) != {'nonce', 'serial', 'reason'}
            or any(not isinstance(association.get(key), str) or not association[key].strip()
                   for key in ('nonce', 'serial', 'reason'))
            or len(association['nonce']) > 128 or len(association['serial'].encode('utf-8')) > 100):
        return response(400, {'ok': False, 'error': 'invalid identity association confirmation'})
    if init_marker:
        return response(400, {'ok': False, 'error': '关联历史档案时不能同时创建身份标记'})
    try:
        validate_conflict_reason(association['reason'])
    except IdentityError as error:
        return response(400, {'ok': False, 'error': str(error)})
    return None


class DeviceActions:
    def __init__(self, manager, recover=None, recovery_binary=RESCUE_BIN, *, maintainer_metadata=False):
        self.maintainer_metadata = maintainer_metadata
        self.manager = manager
        self.recover = recover if recover is not None else try_rescue
        self.recovery_binary = recovery_binary

    def operation(self, device):
        transactions = transactions_for(device)
        return response(200, {'operation': transactions.snapshot(), 'input_owner': transactions.ownership()})

    @staticmethod
    def _session_control_conflict(session, status=409):
        terminal = screen_for(session)
        transport = 'ADB' if getattr(session, 'sid', '').startswith('adb') else 'SSH'
        return response(status, {'ok': False, 'error': f'{transport} 会话的输入控制权已变化',
                              'code': 'forbidden' if status == 403 else 'session-controlled',
                              'terminal_state': terminal.metadata() if isinstance(terminal, SharedTerminal) else {}})

    def _session_send(self, d, actor, sid, text, *, web_serial_input=False, report_device=False):
        if not text:
            return response(400, {'error': 'data required'})
        audit = None
        audit_in_send = False
        if sid == 'serial':
            transactions = transactions_for(d)
            try:
                transactions.check_owner(actor, registry_wait_outside_maintenance=web_serial_input)
            except TransactionError as error:
                return response(error.status, {'ok': False, 'error': str(error), 'code': error.code})
            try:
                audit = d.prepare_input_audit()
            except (OSError, sqlite3.Error, TaskError):
                return response(503, {'ok': False, 'code': 'input-audit-unavailable',
                                      'error': '无法打开终端输入审计，命令尚未发送。'})
            audit_in_send = audit is not None and transactions.native_linux_input(actor)
            try:
                if audit_in_send:
                    ok, err = d.send(text, after_write=lambda: d.record_input(sid, actor, text, audit=audit))
                elif web_serial_input and guarded_com_write_enabled():
                    ok, err = d.send(text, guarded_com=True)
                else:
                    ok, err = d.send(text)
            except GuardedCOMWriteError as error:
                result = {'ok': False, 'code': error.code, 'error': str(error),
                          'written_bytes': error.written_bytes}
                if error.operation_id is not None:
                    result['operation_id'] = error.operation_id
                return response(503, result)
            except (OSError, sqlite3.Error, TaskError):
                if not audit_in_send:
                    raise
                return self._input_audit_unconfirmed()
        else:
            s = d.get_session(sid)
            if not s:
                return response(404, {'error': 'no such session'})
            if actor != s.actor and actor not in s.takeovers:
                return self._session_control_conflict(s, 403)
            if not control_session(s, actor, transactions_for(d).client_id):
                return self._session_control_conflict(s)
            if self.manager.store is None:
                try:
                    audit = d.prepare_input_audit()
                except (OSError, sqlite3.Error, TaskError):
                    return response(503, {'ok': False, 'code': 'input-audit-unavailable',
                                          'error': '无法打开终端输入审计，命令尚未发送。'})
            ok = (s.write(text, actor=actor, client_id=transactions_for(d).client_id)
                  if isinstance(s, SessionBase) else s.write(text))
            err = ''
        if ok and not audit_in_send:
            try:
                if audit is None:
                    d.record_input(sid, actor, text)
                else:
                    d.record_input(sid, actor, text, audit=audit)
            except (OSError, sqlite3.Error, TaskError):
                return self._input_audit_unconfirmed()
        result = {'ok': ok, 'error': err}
        if report_device:
            result['dev'] = d.dev
        return response(200 if ok else 503, result)

    @staticmethod
    def _input_audit_unconfirmed():
        return response(503, {'ok': False, 'code': 'input-audit-unconfirmed',
                              'error': '终端可能已收到输入，审计未确认。请查看原会话输出。'})

    def execute(self, action, payload, device, actor='web', *, on_stage=None, recovery_boot=None, identify_task=None,
                registry_wait_outside_maintenance=False, marker_attempt=None, adb_share_creator='', collaborator=None):
        from .board_ownership import ownership_for
        ownership = ownership_for(self.manager)
        if ownership is None or not isinstance(payload, dict):
            return self._execute(action, payload, device, actor, on_stage, recovery_boot, identify_task,
                                 marker_attempt, adb_share_creator, collaborator)
        client = request_client_id(payload) if actor == 'web' else ''
        data = payload.get('data')
        # Web UART input checks this owner during board admission, with the
        # same request scope. Nested operations still check in _dispatch.
        uart_admission_checks_owner = (
            registry_wait_outside_maintenance and action == 'session-send' and actor == 'web'
            and payload.get('sid') == 'serial' and valid_client_id(client)
            and isinstance(data, str) and bool(data))
        try:
            with ownership.scope(actor, client, payload.get('execution_lease')):
                if not uart_admission_checks_owner and action not in ('operation-cancel', 'session-close', 'input-release'):
                    if registry_wait_outside_maintenance:
                        ownership.check(device.serial, actor, client, registry_wait_outside_maintenance=True)
                    else:
                        ownership.check(device.serial, actor, client)
                return self._execute(action, payload, device, actor, on_stage, recovery_boot, identify_task,
                                     marker_attempt, adb_share_creator, collaborator)
        except TransactionError as error:
            return response(error.status, {'ok': False, 'error': str(error), 'code': error.code})

    def _execute(self, action, payload, device, actor='web', on_stage=None, recovery_boot=None,
                 identify_task=None, marker_attempt=None, adb_share_creator='', collaborator=None):
        if not isinstance(payload, dict):
            return response(400, {'error': 'JSON object required'})
        if not isinstance(actor, str) or not actor or len(actor) > 80:
            return response(400, {'error': 'actor must be a non-empty string of at most 80 characters'})
        client_id = request_client_id(payload) if actor == 'web' else ''
        if not valid_client_id(client_id):
            return response(400, {'error': 'invalid client_id'})
        web_serial_input = actor == 'web' and (
            action == 'send' or action == 'session-send' and payload.get('sid') == 'serial')
        transactions = transactions_for(device)
        with transactions.actor_scope(actor, client_id, web_serial_input=web_serial_input):
            opener = session_opener(action)
            if opener or action in ('session-send', 'session-resize', 'switch-mode', 'session-takeover'):
                try:
                    from .board_maintenance import maintenance_for
                    maintenance = maintenance_for(self.manager)
                    scope = (maintenance.operation(device.serial, exclusive=action == 'switch-mode',
                                                   web_serial_input=web_serial_input)
                             if maintenance is not None else nullcontext())
                    with scope:
                        if opener:
                            options = {'identify_task': identify_task} if identify_task is not None else {}
                            if adb_share_creator:
                                options['share_creator'] = adb_share_creator
                            if collaborator:
                                options['collaborator'] = collaborator
                            return opener(self.manager, device, payload, actor, on_stage=on_stage,
                                          recovery_boot=recovery_boot, **options)
                        if web_serial_input:
                            transactions.check_task_attachment()
                        return self._dispatch(action, payload, device, actor, on_stage)
                except TransactionError as error:
                    return response(error.status, {'ok': False, 'error': str(error), 'code': error.code})
            if action in ('send', 'probe', 'identify', 'ssh-enable', 'rescue') or (
                    action.startswith('file-transfer/') and action != 'file-transfer/abort'):
                try:
                    transactions_for(device).check_owner(actor)
                except TransactionError as error:
                    return response(error.status, {'ok': False, 'error': str(error), 'code': error.code})
            return self._dispatch(action, payload, device, actor, on_stage, identify_task=identify_task,
                                  marker_attempt=marker_attempt)

    def _dispatch(self, action, payload, d, actor, on_stage=None, *, identify_task=None, marker_attempt=None):
        if action == 'probe-settings':
            # Persisting a command changes future identity probes. This is a
            # human configuration operation, never delegated by an AI grant.
            if actor != 'web':
                return response(403, {'ok': False, 'error': '只有网页操作者可以配置探测命令'})
            if payload.get('read') is True:
                try:
                    return response(200, dict(d.probe_settings(include_default=True), connection_id=d.connection_id))
                except ValueError as error:
                    return response(getattr(error, 'status', 400), {'ok': False, 'error': str(error)})
            connection = payload.get('connection_id')
            if not isinstance(connection, str) or connection != d.connection_id:
                return response(409, {'ok': False, 'error': '连接已变化，请刷新后重试'})
            try:
                from .profiles import validate_probe_settings
                settings = validate_probe_settings({'mode': payload.get('mode'),
                                                     'command': payload.get('command', '')})
                from .device_preferences import _native_owner, save_native_probe
                if _native_owner(self.manager) is not None:
                    save_native_probe(self.manager, d, settings, connection, request_client_id(payload))
                else:
                    with transactions_for(d).begin('probe-settings', 5, require_open=False,
                                                   expected_connection=connection):
                        if not d.present or not d.by_path:
                            return response(409, {'ok': False, 'error': '请先选择当前串口连接'})
                        self.manager.store.set_probe_settings(d.by_path, settings)
                        # Saving preferences must not inject a command into a console.
                        d.auto_identify_started = True
                        if d.serial:
                            self.manager.store.event(d.serial, actor, 'probe-settings', settings['mode'])
                return response(200, dict(d.probe_settings(include_default=True), ok=True,
                                         connection_id=d.connection_id))
            except RegistryOutcomeUnknown:
                return response(503, {'ok': False, 'error': '探测设置保存结果未确认，请重新读取后核对'})
            except (ValueError, TransactionError) as error:
                return response(getattr(error, 'status', 400), {'ok': False, 'error': str(error)})

        if action in ('input-claim', 'input-release'):
            try:
                transactions = transactions_for(d)
                if action == 'input-claim':
                    takeover = payload.get('takeover', False)
                    if type(takeover) is not bool:
                        return response(400, {'error': 'takeover must be a boolean'})
                    expected_owner = payload.get('expected_owner')
                    if expected_owner is not None and (not isinstance(expected_owner, str) or len(expected_owner) > 80):
                        return response(400, {'error': 'invalid expected_owner'})
                    owner = transactions.claim(actor, takeover, expected_owner)
                else:
                    owner = transactions.release(str(payload.get('id') or ''), actor)
                if d.serial:
                    terminal_journal(self.manager).event(
                        d.serial, actor, action, owner['id'] if action == 'input-claim' else str(payload.get('id') or ''))
                return response(200, {'ok': True, 'input_owner': owner})
            except TransactionError as error:
                return response(error.status, {'ok': False, 'error': str(error), 'code': error.code})
        if action == 'operation-cancel':
            try:
                transactions_for(d).cancel(str(payload.get('id') or ''), actor)
                if d.serial:
                    terminal_journal(self.manager).event(d.serial, actor, 'operation-cancel', str(payload.get('id') or ''))
                return response(200, {'ok': True})
            except TransactionError as error:
                return response(error.status, {'ok': False, 'error': str(error), 'code': error.code})
        if action == 'session-result':
            try:
                if not d.serial:
                    raise IdentityError('设备尚未识别')
                terminal_journal(self.manager).session_result(
                    d.serial, str(payload.get('sid') or ''), payload.get('completed'), payload.get('exit_code'), actor=actor)
                return response(200, {'ok': True})
            except IdentityError as error:
                return response(400, {'ok': False, 'error': str(error)})

        if action == 'switch-mode':
            try:
                old_serial = d.serial
                key = self.manager.prepare_switch(d, actor, serial=payload.get('serial'),
                                                  connection_id=payload.get('connection_id'),
                                                  client_id=request_client_id(payload))
                return response(200, {'ok': True, 'device_key': key, 'serial': '',
                                        'old_serial': old_serial, 'connection_id': d.connection_id})
            except RegistryOutcomeUnknown:
                return response(503, {'ok': False, 'error': '换板结果未确认，请刷新设备列表核对原板卡和接线',
                                      'code': 'board-switch-outcome-unknown'})
            except ValueError as error:
                return response(getattr(error, 'status', 409), {'ok': False, 'error': str(error)})
            except OSError:
                return response(503, {'ok': False, 'error': '换板配置保存未确认，请重新读取原板卡状态'})

        if action.startswith('file-transfer/'):
            from .transfer_tasks import record_transfer_activity
            action = action.rsplit('/', 1)[-1]
            if action not in ('start', 'chunk', 'batch', 'finish', 'abort'):
                return response(404, {'ok': False, 'error': 'unknown transfer action'})
            connection_id = str(payload.get('connection_id') or '')
            try:
                if action == 'start':
                    result = d.file_transfer.start(
                        payload.get('direction'), payload.get('path'), connection_id,
                        actor=actor, size=payload.get('size'),
                        overwrite=payload.get('overwrite') is True)
                    if d.serial:
                        record_transfer_activity(self.manager, d.serial, actor, 'file-transfer-start',
                                        '%s %s (%s bytes)' % (result['direction'], result['path'], result['size']))
                elif action == 'chunk':
                    result = d.file_transfer.chunk(str(payload.get('id') or ''), connection_id,
                                                   payload.get('offset'), payload.get('data_b64'))
                elif action == 'batch':
                    result = d.file_transfer.batch(str(payload.get('id') or ''), connection_id,
                                                   payload.get('offset'), payload.get('data_b64'))
                elif action == 'finish':
                    result = d.file_transfer.finish(str(payload.get('id') or ''), connection_id)
                    if d.serial:
                        record_transfer_activity(self.manager, d.serial, actor, 'file-transfer-finish',
                                        '%s %s (%s bytes, sha256 %s)' % (
                                            result['direction'], result['path'], result['size'], result['sha256']))
                else:
                    result = d.file_transfer.abort(str(payload.get('id') or ''), connection_id)
                    if d.serial:
                        record_transfer_activity(self.manager, d.serial, actor, 'file-transfer-abort', result['id'])
                return response(200, dict(result, ok=True))
            except TransferError as error:
                return response(error.status, {'ok': False, 'error': str(error)})

        native_input = action in ('send', 'probe') and d.serial and self.manager.store is None
        native_identify = action == 'identify' and identify_task is not None
        if d.serial and action in ('send', 'rescue', 'identify', 'ssh-enable') and not (native_input or native_identify):
            self.manager.store.event(d.serial, actor, action.rsplit('/', 1)[-1],
                            'request: sid=' + str(payload.get('sid') or 'serial'))

        if action == 'send':
            text = str(payload.get('data') or '')
            if native_input:
                return self._session_send(d, actor, 'serial', text, report_device=True)
            if not text:
                return response(400, {'error': 'data required'})
            ok, err = d.send(text)
            return response(200 if ok else 503, {'ok': ok, 'error': err, 'dev': d.dev})

        if action == 'probe':
            if native_input:
                result = self._session_send(d, actor, 'serial', '\r')
                if result.status != 200:
                    return result
                ok, err = result.payload['ok'], result.payload['error']
            else:
                ok, err = d.send('\r')
            if ok:
                d.last_probe = time.time()
                d.probed += 1
                d._say('手动探测:已发送回车')
            return response(200, {'ok': ok, 'error': err})

        if action == 'rescue':
            if d.file_transfer.active:
                return response(409, {'ok': False, 'error': '串口文件传输中，请先完成或取消'})
            # 只有用户主动选择才重新绑定 USB，不基于静默时长自动执行。
            mode = str(payload.get('mode') or 'rebind')
            if mode != 'rebind':
                return response(400, {'error': 'mode must be rebind'})
            try:
                with transactions_for(d).begin('usb-recovery', 35, require_open=False, exclusive_board=True):
                    with d.write_lock:
                        if not d.present or not self.manager._matches(d):
                            return response(409, {'ok': False, 'error': '设备已重新枚举,请刷新后重试'})
                        d.last_rescue = time.time()
                        rx_before = d.bytes
                        ok, note = self.recover(d.dev, mode)
                    d.rescue_note = note
                    d.fail_count = 0
                    d._say('手动自愈(%s)%s: %s' % (mode, '步骤完成' if ok else '失败', note))
            except TransactionError as error:
                return response(error.status, {'ok': False, 'error': str(error), 'code': error.code})
            # sysfs 写成功只能证明辅助步骤完成;不能据此宣布采集器已恢复。
            recovered = d.fd is not None and d.bytes > rx_before and self.manager._matches(d)
            requires_setup = not ok and any(x in note.lower() for x in
                                           ('未安装', 'password', 'not allowed', 'sudo 需要密码'))
            hint = ''
            if requires_setup:
                hint = ('特权 recovery helper 未就绪。检查 %s、'
                        '/etc/sudoers.d/decklab-rescue 和 collector 日志；'
                        'Ubuntu 包会自动安装并仅向 decklab 服务账户放行该 helper。' % self.recovery_binary)
            return response(200, {'ok': ok, 'recovered': recovered, 'requires_setup': requires_setup,
                                    'note': note, 'hint': hint, 'mode': mode})

        if action == 'session-send':
            return self._session_send(
                d, actor, str(payload.get('sid') or 'serial'), str(payload.get('data') or ''),
                web_serial_input=actor == 'web' and payload.get('sid') == 'serial')

        if action in ('session-takeover', 'session-release'):
            sid = str(payload.get('sid') or '')
            s = d.get_session(sid)
            if not d.serial or not s:
                return response(404, {'ok': False, 'error': '没有找到活动的终端会话'})
            client_id = transactions_for(d).client_id
            revision = payload.get('control_revision')
            if revision is not None and (type(revision) is not int or revision < 0):
                return response(400, {'ok': False, 'error': '需要当前终端控制版本'})
            if action == 'session-release':
                if revision is None:
                    return response(400, {'ok': False, 'error': '需要当前终端控制版本'})
                if not isinstance(s, SessionBase) or not s.release_control(actor, client_id, revision):
                    return self._session_control_conflict(s)
            elif isinstance(s, SessionBase):
                if not s.takeover(actor, client_id, revision):
                    return self._session_control_conflict(s)
            else:
                s.takeovers.add(actor)
                control_session(s, actor, transactions_for(d).client_id, takeover=True)
            terminal_journal(self.manager).event(d.serial, actor, action, sid)
            terminal = screen_for(s)
            result = {'ok': True, 'sid': sid}
            if isinstance(terminal, SharedTerminal):
                state = terminal.metadata()
                result.update(terminal_state=state, terminal_writable=state['controller'] == {
                    'actor': actor, 'client_id': client_id})
            return response(200, result)

        if action == 'session-resize':
            sid = str(payload.get('sid') or '')
            try:
                cols = int(payload.get('cols') or 0)
                rows = int(payload.get('rows') or 0)
            except (TypeError, ValueError, OverflowError):
                return response(400, {'error': 'bad cols/rows'})
            if sid == 'serial':
                if (not 20 <= cols <= 500 or not 2 <= rows <= 200
                        or type(payload.get('observed_off')) is not int
                        or type(payload.get('automatic', False)) is not bool
                        or type(payload.get('presentation', False)) is not bool):
                    return response(400, {'error': 'bad serial terminal dimensions or offset'})
                if rows < 5 and (payload.get('automatic') or payload.get('presentation')):
                    return response(200, {'ok': True, 'skipped': True})
                try:
                    if payload.get('presentation') is True:
                        return response(200, d.terminal.presentation(cols, rows))
                    result = d.terminal.configure(cols, rows, payload['observed_off'], payload.get('automatic', False))
                    return response(200 if result['ok'] else 503, result)
                except TransactionError as error:
                    return response(error.status, {'ok': False, 'code': error.code, 'error': str(error)})
            s = d.get_session(sid)
            if not s:
                return response(404, {'error': 'no such session'})
            if actor != s.actor and actor not in s.takeovers:
                return response(403, {'ok': False, 'error': '先介入该终端会话才能调整终端大小'})
            if not control_session(s, actor, transactions_for(d).client_id):
                return response(200, {'ok': True, 'skipped': True, 'cols': s.cols, 'rows': s.rows,
                                      'terminal_state': screen_for(s).metadata()})
            ok = (s.resize(cols, rows, actor=actor, client_id=transactions_for(d).client_id)
                  if isinstance(s, SessionBase) else s.resize(cols, rows))
            return response(200, {'ok': ok, 'cols': s.cols, 'rows': s.rows})

        if action == 'session-close':
            sid = str(payload.get('sid') or '')
            s = d.get_session(sid)
            if not s:
                return response(404, {'error': 'no such session'})
            if actor != s.actor and actor not in s.takeovers:
                return self._session_control_conflict(s, 403)
            client_id = transactions_for(d).client_id
            if not (s.begin_close(actor, client_id) if isinstance(s, SessionBase)
                    else control_session(s, actor, client_id)):
                return self._session_control_conflict(s)
            if not d.close_session(sid):
                return response(404, {'error': 'no such session'})
            if getattr(s, 'archive_close_confirmed', None) is False:
                return response(503, {'ok': False, 'code': 'registry-unavailable',
                                      'error': '终端已关闭，历史记录未收到确认。请按原会话查询。'})
            return response(200, {'ok': True})

        if action == 'identify':
            invalid = validate_identify_request(payload, actor)
            if invalid is not None:
                return invalid
            init_marker = payload.get('init_boot_marker', False)
            probe_options = {'on_stage': on_stage} if on_stage is not None else {}
            if 'association' in payload:
                probe_options.update(association=payload['association'], actor=actor)
            elif init_marker:
                probe_options['init_boot_marker'] = True
            if identify_task is not None:
                probe_options['identify_task'] = identify_task
            if marker_attempt is not None:
                probe_options['marker_attempt'] = marker_attempt
            info = d.run_probe(**probe_options)
            if actor != 'web':
                info = dict(info)
                info.pop('identity_confirmation', None)
            if init_marker and identify_task is None and info.get('ok'):
                self.manager.store.event(d.serial, actor, 'boot-marker-initialized', '/boot/decklab-id')
            return response(200 if info.get('ok') else 502, dict(info, device_key=d.key))

        if action == 'ssh-enable':
            r = d.run_ssh_enable()
            return response(200 if r.get('ok') else 502, r)

        if action == 'label':
            if actor != 'web' and (not self.maintainer_metadata or not d.serial
                                   or payload.get('serial') != d.serial or not payload.get('connection_id')):
                return response(403, {'ok': False, 'error': '修改标签需要已核实板卡的单板维护授权'})
            try:
                key = self.manager.rename(d, payload.get('label'), payload.get('connection_id'),
                                          payload.get('serial'), actor=actor)
                return response(200, {'ok': True, 'label': d.label, 'device_key': key, 'serial': d.serial,
                                      'attachment_label': d.attachment_label if not d.serial else ''})
            except IdentityError as error:
                return response(409, {'ok': False, 'error': str(error)})
            except RegistryOutcomeUnknown:
                return response(503, {'ok': False, 'error': '标签保存结果未知，请刷新设备列表核对',
                                      'code': 'device-label-outcome-unknown'})
            except RegistryUnavailable as error:
                return response(503, {'ok': False, 'error': str(error)})

        return response(404, {'error': 'not found'})
