"""Async operation adapters; all hardware work still uses DeviceActions."""
import hashlib
import re
import secrets
import uuid
from .collaboration import identification_batch, shared_task_page
from .request_client import client_scope, request_client_id
from .actions import DeviceActions, validate_identify_request
from .results import response
from .storage import IdentityError
from .api_contract import BASE_TASK_KINDS
from .board_links import task_handler
from .tasks import (BOARD_COMMAND_TASK_KINDS, BOARD_CONTROL_TASK_KINDS, FILE_TRANSFER_TASK_KINDS,
                    TERMINAL_OPEN_TASK_KINDS, RegistryUnavailable, TaskCancelled, TaskError)
from .transactions import transactions_for, TransactionError
from .transfer_tasks import TransferCopy, TransferFile
from .file_transfer import TransferError
from .hardware import ACTIONS, HardwareOperation
from .terminal_access import adb_recovery_request_id


def _adb_recovery_uncertain(context):
    phases = {step['phase'] for step in context._stages}
    return ('restarting-adbd-over-serial' in phases and 'adbd-restart-acknowledged' not in phases)


class TaskActions:
    kinds = frozenset(BASE_TASK_KINDS) | frozenset('hardware-' + action for action in ACTIONS)

    def __init__(self, manager, *, batch_owner=False):
        self.manager = manager
        self.batch_owner = batch_owner

    @property
    def tasks(self):
        tasks = getattr(self.manager, 'tasks', None)
        if tasks is None:
            raise TaskError('task service unavailable', 503)
        return tasks

    def _receipt_reader(self):
        return (getattr(self.manager, 'task_receipt_reader', None)
                or getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None))

    @staticmethod
    def _request_input(payload):
        return {key: value for key, value in payload.items()
                if key not in ('request_id', 'actor', 'client_id', 'key', 'to_key')}

    def pending_attachment_replay(self, payload, actor):
        """A pending attachment may have received its stable label already."""
        request_id = payload.get('request_id')
        try:
            if request_id is None and payload.get('kind') == 'identify' and payload.get('init_boot_marker') is True:
                request_id = self._marker_request_id(payload.get('serial', ''), payload.get('connection_id'))
            if request_id is None:
                return None
            from .flash_store import validate_request
            validate_request(request_id, '0' * 64)
            store = self.tasks.store
            digest = store.request_digest(self._request_input(payload))
            original = store.find_request(actor, request_id, digest, kind=payload['kind'])
            if original is not None:
                return response(202, {'ok': True, 'task': store.get(original)})
        except TaskError as error:
            return response(error.status, {'ok': False, 'error': str(error)})
        return None

    @staticmethod
    def _marker_request_id(serial, connection):
        if (not isinstance(serial, str) or len(serial.encode()) > 100
                or not isinstance(connection, str) or not re.fullmatch(r'[0-9a-f]{24}', connection)):
            raise TaskError('创建 /boot 标记需要原设备和连接编号')
        digest = hashlib.sha256(serial.encode()).hexdigest()[:16]
        return f'boot-marker-{connection}-{digest}'

    def start_legacy_identify(self, payload):
        """Keep the existing synchronous CLI but journal each original UART request."""
        invalid = validate_identify_request(payload, 'web')
        if invalid is not None:
            return invalid
        marker = payload.get('init_boot_marker', False)
        operation = '/boot 标记' if marker else '设备识别'
        stale = '原串口已变化，未创建 /boot 标记' if marker else '原串口已变化，未执行识别'
        if not isinstance(payload.get('key'), str) or not payload['key'] or 'kind' in payload:
            error = '创建 /boot 标记需要原设备和连接编号' if marker else '识别需要指定原设备'
            return response(400, {'ok': False, 'error': error})
        if 'request_id' in payload and not isinstance(payload['request_id'], str):
            return response(400, {'ok': False, 'error': 'invalid request_id'})
        request = dict(payload, kind='identify', actor='web')
        if marker:
            serial = request.setdefault('serial', '')
            try:
                marker_id = self._marker_request_id(serial, request.get('connection_id'))
            except TaskError as error:
                return response(error.status, {'ok': False, 'error': str(error)})
            request.setdefault('request_id', marker_id)
        elif 'request_id' in request and ('serial' not in request or not request.get('connection_id')):
            return response(400, {'ok': False, 'error': '复查识别请求需要原板号和连接编号'})
        admitted = self.pending_attachment_replay(request, 'web')
        if admitted is None:
            device = self.manager.resolve(request['key'])
            if device is None:
                return response(409 if marker else 404, {'ok': False, 'error': stale if marker else '未找到原设备'})
            # Older clients may provide only the key. Pin it to the current
            # attachment now, then let native admission recheck both values.
            serial = request.setdefault('serial', device.serial or '')
            connection = request.setdefault('connection_id', device.connection_id)
            if connection != device.connection_id or serial != (device.serial or ''):
                return response(409, {'ok': False, 'error': stale})
            request.setdefault('request_id', secrets.token_hex(16))
            admitted = self.start(request, device, 'web')
        if admitted.status != 202:
            if admitted.status == 503:
                return self._identify_unconfirmed(marker, {'request_id': request['request_id']})
            return admitted
        task = admitted.payload['task']
        reference = {'task_id': task['id'], 'request_id': request['request_id']}
        with self.tasks._lock:
            active = self.tasks._active.get(task['id'])
        if active:
            active[1].join(timeout=34)
        try:
            task = self.tasks.store.get(task['id'])
        except RegistryUnavailable:
            task = None
        if (task is None or task['state'] in ('queued', 'running')
                or task.get('outcome') in ('issued', 'unknown')):
            return self._identify_unconfirmed(marker, reference)
        result = task.get('result') or {}
        fields = {} if marker else {'device_key': request['key']}
        if task['state'] == 'completed':
            return response(200, {**fields, **result, **reference})
        refusal = result.get('boot_marker_refusal')
        if refusal:
            return response(502, dict(reference, ok=False,
                                      error='/boot 标记初始化失败: ' + refusal['reason']))
        fields.update({name: result[name] for name in ('code', 'identity_confirmation') if name in result})
        return response(502, dict(reference, **fields, ok=False, error=task.get('error') or operation + '失败'))

    @staticmethod
    def _identify_unconfirmed(marker, reference):
        operation = '/boot 标记' if marker else '设备识别'
        code = 'boot-marker-outcome-unknown' if marker else 'identify-outcome-unknown'
        if reference.get('task_id'):
            identifier = '任务编号 ' + reference['task_id']
        else:
            identifier = '请求编号 ' + reference['request_id']
        return response(503, dict(reference, ok=False, code=code, error='原' + operation + '结果待核对。' + identifier))

    def start(self, payload, device, actor, *, adb_share_creator='', collaborator=None, maintainer=False):
        try:
            if not isinstance(payload, dict):
                raise TaskError('JSON object required')
            kind = payload.get('kind')
            if adb_share_creator and (kind != 'adb-connect' or actor != 'web'
                                      or not re.fullmatch(r'[0-9a-f]{16}', adb_share_creator)):
                raise TaskError('共享 ADB 创建者无效', 403)
            if collaborator and actor != 'web':
                raise TaskError('协作者身份无效', 403)
            reader = self._receipt_reader()
            transfer = kind in FILE_TRANSFER_TASK_KINDS
            native_control = native_terminal = native_identify = False
            if reader is not None:
                writer = getattr(self.tasks, 'registry_owner', None)
                board_task = kind in BOARD_COMMAND_TASK_KINDS and getattr(writer, 'supports_board', False)
                if kind == 'board-test' and getattr(writer, 'supports_board', False):
                    from .board_cases import CUSTOM_CASE, REBOOT_CASE, RTC_WAKE_CASE
                    case = payload.get('case')
                    board_task = (payload.get('source') == 'titanx' or isinstance(case, str)
                                  and (case in (RTC_WAKE_CASE, REBOOT_CASE) or CUSTOM_CASE.fullmatch(case) is not None))
                storage_workspace = (kind == 'nor-backup' and bool(payload.get('target_id'))
                                     and getattr(writer, 'supports_board', False))
                ordinary_flash = (kind == 'flash' and bool(payload.get('target_id'))
                                  and getattr(writer, 'supports_board', False))
                if storage_workspace and actor != 'web':
                    raise TaskError('USB storage inspection requires the web owner', 403)
                native_control = kind in BOARD_CONTROL_TASK_KINDS and getattr(writer, 'supports_board', False)
                native_terminal = kind in TERMINAL_OPEN_TASK_KINDS and getattr(writer, 'supports_board', False)
                native_identify = kind == 'identify' and getattr(writer, 'supports_board', False)
                if reader is not writer or not (board_task or storage_workspace or ordinary_flash or native_control
                                                 or native_terminal or native_identify
                                                 or transfer and getattr(writer, 'supports_transfer', False)):
                    raise TaskError('task creation is unavailable with this registry owner', 503)
            if not isinstance(kind, str) or kind not in self.kinds:
                raise TaskError('unsupported task kind')
            if not isinstance(actor, str) or not actor or len(actor) > 80:
                raise TaskError('invalid task actor')
            native_ssh_enable = reader is not None and kind == 'ssh-enable'
            if native_ssh_enable and actor != 'web':
                raise TaskError('只有主访问身份可以启用 SSH', 403)
            submit = task_handler(kind)
            if submit:
                self.tasks._check_actor(actor)
                return submit(self.manager, device, payload, actor)
            if kind == 'board-test':
                if payload.get('source') == 'titanx':
                    from .team_run import start
                    options = {}
                else:
                    from .board_cases import start
                    options = {'maintainer': maintainer}
                if device is None or not device.serial or payload.get('serial') != device.serial:
                    raise TaskError('板卡用例需要已识别的设备', 404)
                if not device.present or payload.get('connection_id') != device.connection_id:
                    raise TaskError('板卡串口连接已变化', 409)
                return response(202, {'ok': True, 'task': start(self.manager, device, payload, actor, **options)})
            self.tasks._check_actor(actor)
            request_id, input_digest = payload.get('request_id'), None
            if request_id is None and native_identify and payload.get('init_boot_marker') is True:
                request_id = self._marker_request_id(payload.get('serial', ''), payload.get('connection_id'))
            if request_id is None and (native_terminal or native_identify or native_ssh_enable
                                       or native_control and payload.get('resolve_flash_target') is not True):
                request_id = secrets.token_hex(16)
            recovery_boot = None
            if 'recover_from' in payload:
                from .board_cases import BOOT_ID
                original_id = payload['recover_from']
                if kind != 'adb-connect' or actor != 'web':
                    raise TaskError('无效的 ADB 恢复请求', 403)
                try:
                    request_id = adb_recovery_request_id(original_id)
                except ValueError as error:
                    raise TaskError('无效的 ADB 恢复请求', 403) from error
                original = self.tasks.store.get(original_id)
                if (not original or original['kind'] != 'adb-connect' or original['state'] != 'failed'
                        or not device.serial or payload.get('serial') != device.serial
                        or not any(target['serial'] == device.serial and target['connection_id'] == device.connection_id
                                   for target in original['targets'])):
                    raise TaskError('原 ADB 诊断与当前板卡连接不匹配', 409)
                recovery_boot = next((step.get('endpoint', '') for step in original['progress'].get('stages', [])
                                      if step['phase'] == 'adb-usb-transport-closed'), '')
                if not BOOT_ID.fullmatch(recovery_boot):
                    raise TaskError('原任务没有可用于恢复的 ADB 断连证据', 409)
            if request_id is not None:
                from .flash_store import validate_request
                validate_request(request_id, '0' * 64)
                # Actor is pinned by authorization; mutable labels and browser
                # page IDs are routing/ownership metadata, not operation input.
                # All remaining inputs, including optional SSH credentials and
                # execution lease proofs, only enter a private HMAC in memory.
                document = self._request_input(payload)
                if collaborator:
                    document['collaborator_id'] = collaborator['id']
                store = self.tasks.transfer_store if transfer else self.tasks.store
                input_digest = store.request_digest(document)
                request_kind = {'kind': kind} if native_terminal or native_identify or native_ssh_enable else {}
                previous = store.find_request(actor, request_id, input_digest, **request_kind)
                if previous is not None:
                    return response(202, {'ok': True, 'task': self.tasks.store.get(previous)})
            submission = dict(request_id=request_id, input_digest=input_digest, tracks_outcome=True)
            if kind == 'identify':
                invalid = validate_identify_request(payload, actor)
                if invalid is not None:
                    return invalid
            elif 'association' in payload or payload.get('init_boot_marker') is True:
                raise TaskError('identity association or marker initialization requires an identify task')
            client = request_client_id(payload) if actor == 'web' else ''
            if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
                raise TaskError('invalid task client')
            if native_ssh_enable:
                from .ssh_enable_tasks import start
                return response(202, {'ok': True, 'task': start(self.manager, device, payload, client, submission)})
            connection, stop = device.connection_id, device.stop
            source_serial = device.serial or ''
            pending_ssh = native_terminal and kind == 'ssh-connect' and not source_serial
            hardware = kind.startswith('hardware-')
            if (payload.get('connection_id') != connection or
                    (not hardware and (not device.present or stop.is_set()))):
                raise TaskError('device connection changed', 409)
            if hardware and not source_serial:
                raise TaskError('hardware operations require an identified board serial', 409)
            if native_terminal and not pending_ssh and (
                    not source_serial or payload.get('serial') != source_serial
                    or device.board is None or device.board.connection is not device):
                raise TaskError('终端会话需要已识别且在线的原板卡', 409)
            identify_attachment = None
            identity_association = None
            marker = None
            if native_identify or pending_ssh:
                if actor != 'web':
                    raise TaskError('识别串口需要主访问身份', 403)
                requested_serial = payload.get('serial')
                if ((requested_serial if requested_serial is not None else '') != source_serial
                        or source_serial and (device.board is None or device.board.connection is not device)
                        or not device.dev or not device.by_path
                        or device.fd is None or self.manager.devices.get(device.by_path) is not device):
                    raise TaskError('请选择当前在线的原串口连接', 409)
                if payload.get('init_boot_marker') is True:
                    from .boot_marker import marker_serial
                    if set(payload) - {'kind', 'key', 'serial', 'connection_id', 'actor', 'client_id',
                                       'request_id', 'execution_lease', 'init_boot_marker'}:
                        raise TaskError('invalid boot marker request')
                    if device.profile.probe != 'linux':
                        raise TaskError('仅默认 Linux 探测支持创建 /boot 软件标记', 409)
                    if source_serial and (marker_serial({'boot_marker': source_serial}) != source_serial
                                          or device.probe_info.get('serial_source') != 'boot-marker'):
                        raise TaskError('设备已有身份，无需创建 /boot 软件标记', 409)
                    marker = source_serial or 'boot-' + str(uuid.uuid4())
                if 'association' in payload:
                    identity_association = payload['association']
                    self._check_identity_association(device, identity_association, actor)
                identify_attachment = {'path': device.by_path, 'device': device.dev}
                if marker:
                    identify_attachment['boot_marker'] = marker
            transactions = transactions_for(device)
            channel = 'serial'
            if kind in ('file-upload', 'file-download'):
                channel = payload.get('channel', 'serial')
            elif kind == 'file-copy':
                channel = payload.get('source_channel', 'serial')
            with transactions.actor_scope(actor, client):
                transactions.check_owner(actor, include_uart=channel not in ('adb', 'ssh'))
            if kind.startswith('hardware-'):
                if set(payload) - {'kind', 'key', 'serial', 'connection_id', 'actor', 'client_id', 'request_id',
                                   'execution_lease', 'wiring_revision', 'resolve_flash_target'}:
                    raise TaskError('hardware task accepts only a configured action and target')
                resolve_flash_target = payload.get('resolve_flash_target', False)
                if type(resolve_flash_target) is not bool or (resolve_flash_target and kind != 'hardware-enter-download'):
                    raise TaskError('刷机目标检测仅适用于进入下载模式')
                if resolve_flash_target:
                    if native_control:
                        if actor != 'web' and not maintainer:
                            raise TaskError('检测下载目标需要工位管理员或该板卡的维护者权限', 403)
                        if not device.present or stop.is_set():
                            raise TaskError('检测下载目标需要当前在线的板卡', 409)
                        if not request_id:
                            raise TaskError('检测下载目标需要请求编号，刷新后可查询原任务')
                    else:
                        from .board_ownership import ownership_for
                        owner = ownership_for(self.manager).current(source_serial)
                        if not owner or owner['state'] != 'active' or not request_id:
                            raise TaskError('检测下载目标需要当前板卡占用和请求编号', 423)
                operation = HardwareOperation(self.manager, device, kind[9:], actor, client,
                                              resolve_flash_target=resolve_flash_target)
                if 'wiring_revision' in payload and payload['wiring_revision'] != (
                        operation.book.wiring(source_serial) or {}).get('revision', ''):
                    raise TaskError('接线已更新，请重新打开电源与启动并核对槽位', 409)
                if native_control:
                    if payload.get('serial', source_serial) != source_serial:
                        raise TaskError('hardware target connection or identity changed', 409)
                    task = self.tasks.start_board(kind, actor, client, source_serial, operation.run,
                                                  connection_id=connection, offline=not device.present,
                                                  resolve_flash_target=resolve_flash_target,
                                                  download_maintainer=resolve_flash_target and maintainer, **submission)
                else:
                    task = self.tasks.start(kind, actor, client,
                        [{'serial': source_serial, 'connection_id': connection}], operation.run, **submission)
                return response(202, {'ok': True, 'task': task})
            if kind in ('file-upload', 'file-download'):
                operation = TransferFile(self.manager, device, actor, client,
                    'upload' if kind == 'file-upload' else 'download', payload.get('path'),
                    payload.get('artifact_id'), payload.get('overwrite') is True, (connection, stop, source_serial),
                    channel=channel)
                task = self.tasks.start(kind, actor, client,
                    [{'serial': source_serial, 'connection_id': connection}],
                    self._file_runner(operation.run), **submission)
                return response(202, {'ok': True, 'task': task})
            if kind == 'file-copy':
                destination = self.manager.resolve(payload.get('to_key'))
                if (destination is None or destination is device or
                        payload.get('to_connection_id') != destination.connection_id or
                        payload.get('to_serial') != (destination.serial or '') or not destination.present or
                        destination.stop.is_set()):
                    raise TaskError('destination device connection changed or invalid', 409)
                destination_transactions = transactions_for(destination)
                destination_channel = payload.get('destination_channel', 'serial')
                with destination_transactions.actor_scope(actor, client):
                    destination_transactions.check_owner(actor, include_uart=destination_channel not in ('adb', 'ssh'))
                copy = TransferCopy(self.manager, device, destination, actor, client,
                                    payload.get('path'), payload.get('to_path'), payload.get('overwrite') is True,
                                    source_channel=channel, destination_channel=destination_channel)
                copy.snapshots[device] = (connection, stop)
                copy.serials[device] = source_serial
                copy.serials[destination] = payload['to_serial'] or ''
                copy.snapshots[destination] = (payload['to_connection_id'], copy.snapshots[destination][1])
                task = self.tasks.start(kind, actor, client, [
                    {'serial': source_serial, 'connection_id': connection},
                    {'serial': payload['to_serial'] or '', 'connection_id': payload['to_connection_id']}],
                    self._file_runner(copy.run), **submission)
                return response(202, {'ok': True, 'task': task})
            # Request credentials can be needed by SSH but never enter the task record.
            request = dict(payload)
            def run(context):
                context.on_cancel(transactions._wake)
                context.check()
                if device.connection_id != connection or device.stop is not stop or stop.is_set():
                    raise TaskError('device connection changed', 409)

                start_phase = {'identify': 'checking-probe-settings', 'ssh-connect': 'checking-session-target',
                               'adb-connect': 'checking-session-target'}.get(kind)
                if start_phase:
                    context.stage(start_phase, total=1)
                    action_options = {'on_stage': lambda phase, endpoint=None: context.stage(phase, endpoint, total=1)}
                else:
                    context.progress(0, 1, kind)
                    action_options = {}
                if identify_attachment is not None:
                    if ((device.serial or '') != source_serial
                            or source_serial and (device.board is None or device.board.connection is not device)
                            or self.manager.devices.get(identify_attachment['path']) is not device
                            or device.by_path != identify_attachment['path'] or device.dev != identify_attachment['device']
                            or device.fd is None):
                        raise TaskError('原串口已变化，未执行识别', 409)
                    action_options['identify_task'] = context.id
                    if identity_association is not None:
                        self._check_identity_association(device, identity_association, actor)
                    if marker:
                        def marker_stage(phase, endpoint=None):
                            context.stage(phase, endpoint, total=1)
                            if phase == 'sending-probe':
                                if not self.manager._matches(device):
                                    raise TaskError('原串口已变化，未创建 /boot 标记', 409)
                                context.issued()
                        action_options.update(on_stage=marker_stage, marker_attempt=(marker,
                            lambda event, receipt: context.store.record_marker_receipt(context.id, event, receipt)))
                with device.sessions_lock:
                    existing_sessions = set(device.ssh_sessions)
                try:
                    # The worker runs outside the HTTP tab scope. Keep the caller
                    # resolved at admission, including header precedence over legacy JSON.
                    with (client_scope(client if actor == 'web' else None),
                          transactions.task_scope(context.cancelled, connection, stop,
                                                  task_id=context.id if native_terminal or native_identify else None)):
                        if not marker:
                            context.issued()
                        if recovery_boot:
                            action_options['recovery_boot'] = recovery_boot
                        if kind == 'adb-connect' and adb_share_creator:
                            action_options['adb_share_creator'] = adb_share_creator
                        if collaborator and kind in TERMINAL_OPEN_TASK_KINDS:
                            action_options['collaborator'] = collaborator
                        result = DeviceActions(self.manager).execute(kind, request, device, actor, **action_options)
                except TransactionError:
                    if native_terminal and not _adb_recovery_uncertain(context):
                        context.store.confirm_stopped(context.id)
                    context.check()
                    raise
                except TaskError as error:
                    if native_identify and not marker and getattr(error, 'code', None) == 'board-identity-blocked':
                        if blocker := getattr(error, 'blocking_task_id', None):
                            context.store.record_blocker(context.id, {'blocking_task_id': blocker})
                        elif lease_block := getattr(error, 'lease_block', None):
                            context.store.record_blocker(context.id, {'lease_block': lease_block})
                    raise
                if result.status >= 400 or not result.payload.get('ok'):
                    if native_terminal:
                        code = result.payload.get('code')
                        if code == 'registry-unavailable':
                            raise RegistryUnavailable()
                        fields = {}
                        if code == 'adb-recovery-not-issued' or not _adb_recovery_uncertain(context):
                            fields['cleanup_confirmed'] = True
                        if code == 'adb-recovery-not-issued':
                            fields['code'] = code
                        if kind == 'ssh-connect' and code in ('ssh-authentication-failed', 'ssh-credentials-required'):
                            user = result.payload.get('ssh_user')
                            fields.update(code=code, ssh_user=user if isinstance(user, str) and len(user) <= 128 else '')
                        if pending_ssh and code == 'ssh-target-not-identified':
                            fields['code'] = code
                        if fields:
                            context.store.update(context.id, result=fields)
                    context.check()
                    if native_identify and not marker and result.payload.get('code') == 'identity-mismatch':
                        context.store.record_mismatch(context.id)
                    confirmation = result.payload.get('identity_confirmation')
                    if (kind == 'identify' and not marker and actor == 'web' and isinstance(confirmation, dict)
                            and result.payload.get('code') == 'identity-confirmation-required'):
                        # A failed probe can offer human review without claiming it
                        # identified a board. Keep only bounded identity metadata.
                        fields = ('nonce', 'serial', 'label', 'hostname', 'last_seen', 'last_dev',
                                  'last_path', 'detected_at', 'expires_at', 'connection_id')
                        offer = {key: confirmation[key] for key in fields if key in confirmation}
                        if native_identify:
                            context.store.record_association_offer(context.id, offer)
                        else:
                            self.tasks.store.update(context.id, result={'code': 'identity-confirmation-required',
                                                                       'identity_confirmation': offer})
                    elif (not native_terminal and kind == 'ssh-connect'
                            and result.payload.get('code') == 'ssh-authentication-failed'):
                        # Failed authentication is actionable after a page refresh.
                        # Keep the account name, never request credentials or raw output.
                        user = result.payload.get('ssh_user')
                        self.tasks.store.update(context.id, result={
                            'code': 'ssh-authentication-failed',
                            'ssh_user': user if isinstance(user, str) and len(user) <= 128 else ''})
                    raise TaskError(result.payload.get('error', 'operation failed'), result.status)
                if kind in TERMINAL_OPEN_TASK_KINDS and context.cancelled.is_set():
                    sid = result.payload.get('sid', '')
                    if sid not in existing_sessions:
                        session = device.get_session(sid) if native_terminal else None
                        device.close_session(sid)
                        if native_terminal and getattr(session, 'archive_close_confirmed', None) is not False:
                            context.store.confirm_stopped(context.id)
                        raise TaskCancelled('terminal connection cancelled')
                # Only operation metadata; no raw probe dumps, credentials or file contents.
                output = {key: value for key, value in result.payload.items() if key in (
                    'ok', 'device_key', 'serial', 'hostname', 'ips', 'sshd', 'identity_status',
                    'serial_source', 'sid', 'ip', 'auto_configured', 'already_connected',
                    'ssh_credentials_saved', 'ssh_credentials_note', 'share_creator', 'collaborator')}
                if collaborator:
                    output['collaborator'] = collaborator
                if recovery_boot:
                    output['recover_from'] = request['recover_from']
                if native_identify and result.payload.get('identified') is False:
                    output['identified'] = False
                # Preserve a completed result if cancellation races the final response.
                if start_phase:
                    context.stage('probe-finished' if kind == 'identify' else 'session-ready', done=1, total=1)
                else:
                    self.tasks.store.update(context.id, progress={'done': 1, 'total': 1, 'phase': kind})
                if not native_terminal and not native_identify:
                    context.mark_outcome('observed' if kind in ('identify', *TERMINAL_OPEN_TASK_KINDS) else 'acknowledged')
                return output
            if native_terminal or native_identify:
                task = self.tasks.start_board(kind, actor, client, source_serial, run, connection_id=connection,
                                              identify_attachment=identify_attachment,
                                              identity_association=identity_association, **submission)
            else:
                task = self.tasks.start(kind, actor, client, [
                    {'serial': source_serial, 'connection_id': connection}], run, **submission)
            return response(202, {'ok': True, 'task': task})
        except (TaskError, TransactionError, TransferError, ValueError) as error:
            failure = {'ok': False, 'error': str(error)}
            if blocker := getattr(error, 'blocking_task_id', None):
                failure['blocking_task_id'] = blocker
            return response(getattr(error, 'status', 400), failure)

    @staticmethod
    def _check_identity_association(device, association, actor):
        try:
            with device.manager.lock:
                device.manager.check_association_offer(device, association, actor)
        except IdentityError as error:
            raise TaskError(str(error), 409) from error

    @staticmethod
    def _file_runner(run):
        def execute(context):
            context.issued()
            try:
                result = run(context)
            except OSError as error:
                # An OS exception can include the private artifact staging path.
                raise TaskError('文件传输 I/O 失败', 502) from error
            # Older task stores require the verification marker before completion.
            if not getattr(context.store, 'finalizes_transfer_outcome', False):
                context.mark_outcome('verified')
            return result
        return execute

    def query(self, task_id=None, actor='web', serial=None, limit=20, offset=0, connection_id=None, target_serial=None,
              target_id=None, request_id=None, flash_history=False, file_transfer_history=False, connection_scope=False):
        try:
            self.tasks._check_actor(actor)
            if request_id is not None and task_id is not None:
                raise TaskError('select a task ID or request ID, not both')
            reader = self._receipt_reader()
            if reader is not None:
                params = dict(task_id=task_id, request_id=request_id, actor=actor, serial=serial, limit=limit,
                              offset=offset, connection_id=connection_id, target_serial=target_serial,
                              target_id=target_id, flash_history=flash_history,
                              file_transfer_history=file_transfer_history, connection_scope=connection_scope)
                if not self.batch_owner and not task_id and request_id is None and actor == 'web':
                    ready = getattr(reader, 'ready', None)
                    if isinstance(ready, dict) and ready.get('hide_batch_readers') is True:
                        params['hide_batches'] = True
                    else:
                        def fetch(start):
                            return reader.query(**dict(params, offset=start))['tasks']
                        if not 1 <= limit <= 100 or offset < 0:
                            raise TaskError('invalid task pagination')
                        return response(200, {'tasks': shared_task_page(fetch, limit, offset)})
                result = reader.query(**params)
                if not self.batch_owner and 'task' in result and identification_batch(result['task']):
                    raise TaskError('task not found', 404)
                if request_id is not None and 'task' in result:
                    # Older collectors resolve the right task but may echo a different cache alias.
                    result['task']['request_id'] = request_id
                return response(200, result)
            if request_id is not None:
                task_id = self.tasks.store.find_request(actor, request_id)
                if task_id is None:
                    raise TaskError('task not found', 404)
            if task_id:
                task = self.tasks.store.get(task_id)
                if target_id is not None and not any(value['target_id'] == target_id
                                                     for value in task.get('flash_targets', [])):
                    raise TaskError('task not found', 404)
                if (not self.batch_owner and identification_batch(task) or actor != 'web' and task['actor'] != actor
                        or serial is not None and not self.tasks.store.visible_serial(task, serial)
                        or connection_id is not None
                        and (not task['targets'] or any(target['connection_id'] != connection_id
                                                       for target in task['targets']))):
                    raise TaskError('task not found', 404)
                if request_id is not None:
                    task['request_id'] = request_id
                return response(200, {'task': task})
            tasks = self.tasks.store.list(actor=actor if actor != 'web' else None,
                                         serials=[serial] if serial is not None else None,
                                         limit=limit, offset=offset, connection_id=connection_id, target_serial=target_serial,
                                         target_id=target_id, flash_history=flash_history,
                                         file_transfer_history=file_transfer_history, connection_scope=connection_scope,
                                         hide_batches=not self.batch_owner and actor == 'web')
            return response(200, {'tasks': tasks})
        except TaskError as error:
            return response(error.status, {'error': str(error)})

    def cancel(self, task_id, actor='web', serial=None, connection_id=None):
        visible = self.query(task_id, actor, serial, connection_id=connection_id)
        if visible.status != 200:
            return visible
        try:
            reader = self._receipt_reader()
            task = (self.tasks.cancel(task_id, actor) if reader is None else
                    self.tasks.cancel(task_id, actor, registry_owner=reader))
            return response(200, {'ok': True, 'task': task})
        except TaskError as error:
            return response(error.status, {'error': str(error)})
