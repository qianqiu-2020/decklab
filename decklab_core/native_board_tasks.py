"""Opt-in board-command access to the exclusive registry owner."""
from contextlib import nullcontext
import threading

from .agent_grants import GrantRevoked
from .board_maintenance import check_local_attachment
from .board_ownership import BoardInputOwnership, inventory_only_board
from .native_desktop_tasks import NativeDesktopTaskStore
from .tasks import BOARD_CONTROL_TASK_KINDS, TERMINAL_OPEN_TASK_KINDS, RegistryUnavailable, TASK_ID, TaskError
from .transactions import TransactionError


_LEASE_CODES = {'execution lease is stale': 'stale-lease', 'execution lease requires recovery': 'lease-recovery',
                'current execution lease is required': 'lease-required',
                'invalid fleet allocation': 'invalid-lease', 'fleet allocation deadline passed': 'not-issued',
                'board operation or recovery hold is active': 'busy', 'board task is still active': 'busy',
                'pending UART is reserved for slot identification': 'busy',
                'board connection identity changed': 'stale'}


class NativeBoardOwnership(BoardInputOwnership):
    # Reuse the existing request/worker scope and proof validation. The native
    # owner replaces the SQL methods rather than opening a second Store here.
    def __init__(self, manager, owner):
        self.manager, self.owner = manager, owner
        self.local = threading.local()

    def proof(self):
        scope = getattr(self.local, 'context', None)
        return scope[2] if scope else None

    def _lease(self, action, serial, actor, client_id, **fields):
        grants = None
        if action in ('claim', 'renew') and actor.startswith('shared-agent/'):
            grants = getattr(self.manager, 'agent_grants', None)
            if grants is None:
                raise self._error('agent authorization store is unavailable', 'lease-worker-unavailable', 503)
        try:
            # Requests waiting for the board must recheck authorization.
            # The collector drops this lock before fencing the native owner.
            with grants.lock if grants is not None else nullcontext():
                if grants is not None:
                    grants.check_actor(actor)
                return self.owner.board_lease(action, serial=serial, actor=actor,
                                              client_id=client_id if actor == 'web' else '', **fields)
        except TaskError as error:
            code = ('lease-worker-unavailable' if error.status == 503 else
                    _LEASE_CODES.get(str(error), 'input-owned'))
            failure = self._error(str(error), code, error.status)
            # Name the task that holds the board so the caller can read or cancel it.
            failure.blocking_task_id = getattr(error, 'blocking_task_id', None)
            raise failure from error

    def check_serial_access(self, serial, task_id='', connection_id='', *, uart_path=''):
        if not TASK_ID.fullmatch(connection_id):
            connection_id = ''
        if serial or connection_id:
            self._lease('serial-access', serial, 'service', '', task_id=task_id, connection_id=connection_id,
                        **({'uart_path': uart_path} if uart_path else {}))

    def check_serial_write(self, serial, client_id, connection_id, uart_path):
        self._lease('serial-write-access', serial, 'web', client_id, proof=self.proof(),
                    connection_id=connection_id, uart_path=uart_path)

    def current(self, serial):
        if not serial:
            return None
        return self._lease('status', serial, 'web', '').get('input_owner')

    def check(self, serial, actor=None, client_id=None, *, required=False,
              registry_wait_outside_maintenance=False):
        if not serial:
            return
        scoped_actor, scoped_client, proof = getattr(self.local, 'context', None) or ('service', '', None)
        actor = scoped_actor if actor is None else actor
        if proof is None and required:
            raise self._error('需要当前板卡的执行占用', 'lease-required')
        grants = getattr(self.manager, 'agent_grants', None)
        if grants is not None:
            try:
                grants.check_actor(actor)
            except GrantRevoked as error:
                raise TransactionError(error.code, str(error), error.status) from None
        self._lease('check', serial, actor,
                    scoped_client if client_id is None else client_id, proof=proof, required=required)

    def claim(self, serial, actor, client_id='', ttl=300, *, fleet_claim=None, connection_id=''):
        self._ttl(ttl)
        fields = {}
        with self.manager.tasks._lock:
            board = self.manager.boards.get(serial)
            device = self._claim_target(board)
            if device is None:
                raise self._error('执行占用需要当前在线板卡或已核实的管理网络设备', 'not-found', 404)
            detached = not device.present
            selected_connection = connection_id or device.connection_id
            if selected_connection != device.connection_id or fleet_claim is not None and not connection_id:
                raise self._error('板卡连接已变化', 'stale-lease', 409)
            if detached:
                fields['management_id'] = board.record['info']['management_id']
            if fleet_claim is not None:
                fields['fleet_claim'] = fleet_claim
            try:
                check_local_attachment(self.manager, serial, actor, client_id)
            except TaskError as error:
                if fleet_claim is None:
                    raise self._error(str(error), 'busy', error.status) from error
                fields['local_busy'] = True
            if (self._claim_target(board) is not device or detached != (not device.present)
                    or selected_connection != device.connection_id):
                raise self._error('板卡连接已变化', 'stale-lease', 409)
            lease = self._lease('claim', serial, actor, client_id, ttl=ttl, connection_id=selected_connection, **fields)
        return {'ok': True, **lease}

    def _claim_target(self, board):
        if board is None or inventory_only_board(board):
            return None
        device = board.connection
        if device is not None and device.present and not device.stop.is_set():
            return device
        # A Redfish-only resource has a stable registry identity and an
        # offline Web view, but it never acquires a UART connection identity.
        facts = board.record['info']
        management = self.manager.management_status.get(board.serial, {})
        if (device is None and facts.get('serial_source') == 'redfish' and facts.get('management_id')
                and management.get('reachable') is True and management.get('resource_id') == facts['management_id']):
            return board.history
        return None

    def renew(self, serial, actor, client_id, proof, ttl=300):
        return {'ok': True, **self._lease('renew', serial, actor, client_id, proof=self._proof(proof), ttl=self._ttl(ttl))}

    def release(self, serial, actor, client_id, proof, *, stopped=False, reason=''):
        return {'ok': True, **self._lease('release', serial, actor, client_id, proof=self._proof(proof),
                                         stopped=stopped, reason=reason)}

    def recover(self, serial, actor, expected_generation, *, stopped=False, reason=''):
        if actor != 'web':
            raise self._error('仅人工主访问身份可以恢复其他执行者的占用', 'forbidden', 403)
        if (type(expected_generation) is not int or not 1 <= expected_generation <= 2**63-1
                or stopped is not True or not isinstance(reason, str)
                or not reason.strip() or len(reason.encode()) > 2048):
            raise self._error('恢复需要原占用代次、停止确认与原因', 'invalid-lease', 400)
        with self.manager.tasks._lock:
            board = self.manager.boards.get(serial)
            device = (board.connection or board.history) if board is not None else None
            lock = getattr(device, 'operation_lock', None)
            acquired = lock is not None and lock.acquire(blocking=False)
            try:
                transactions = getattr(device, 'transactions', None)
                local_busy = bool((lock is not None and not acquired)
                                  or (transactions is not None and transactions.snapshot() is not None)
                                  or getattr(getattr(device, 'file_transfer', None), 'active', False)
                                  or getattr(getattr(board, 'sessions', None), 'pending', 0))
                lease = self._lease('recover', serial, actor, '', expected_generation=expected_generation,
                                    stopped=True, reason=reason, local_busy=local_busy)
            finally:
                if acquired:
                    lock.release()
        return {'ok': True, **lease}

    def fence_actor(self, actor):
        try:
            self.owner.fence_board_actor(actor)
        except TaskError as error:
            raise self._error(str(error), 'lease-worker-unavailable', error.status) from error


class NativeBoardTaskStore(NativeDesktopTaskStore):
    def __init__(self, owner):
        super().__init__(owner)
        self.ownership = None

    def find_request(self, actor, request_id, input_digest, *, kind=None):
        return self.owner.match_board_request(actor, request_id, input_digest, kind=kind)

    def accept_board(self, kind, actor, client_id, serial, connection_id, resources,
                     request_id, input_digest, active, limit, closing, *, offline=False, remote=None,
                     resolve_flash_target=False, case_run=None, slot_control=None, identify_attachment=None,
                     identity_association=None, serial_rescue=None, download_maintainer=False,
                     download_usb_only=False):
        if self.ownership is None:
            raise RegistryUnavailable()
        port = ''
        if kind in ('adb-command', 'board-test') or (kind == 'ssh-command' and resources):
            if len(resources) != 1 or not resources[0].startswith('board-test-usb:'):
                raise TaskError('native board command requires one verified USB connection')
            port = resources[0].removeprefix('board-test-usb:')
        elif kind not in ('serial-command', 'ssh-command', 'ssh-enable', 'identify', 'serial-rescue',
                          *BOARD_CONTROL_TASK_KINDS, *TERMINAL_OPEN_TASK_KINDS) or resources:
            raise TaskError('native serial task requires the board resource')
        if slot_control is None and identify_attachment is None and (serial or serial_rescue is None):
            check_local_attachment(self.ownership.manager, serial, actor, client_id)
        attachment = {'offline': True} if offline else {}
        if resolve_flash_target:
            attachment['resolve_flash_target'] = True
        if download_maintainer:
            attachment['download_maintainer'] = True
        if download_usb_only:
            attachment['download_usb_only'] = True
        if remote is not None:
            attachment['remote'] = remote
        if case_run is not None:
            attachment['case_run'] = case_run
        if slot_control is not None:
            attachment['slot_control'] = slot_control
        if identify_attachment is not None:
            attachment['identify_attachment'] = identify_attachment
        if identity_association is not None:
            attachment['identity_association'] = identity_association
        if serial_rescue is not None:
            attachment['serial_rescue'] = serial_rescue
        return self.owner.accept_board(kind=kind, actor=actor, client_id=client_id, serial=serial,
                                       connection_id=connection_id, request_id=request_id, input_digest=input_digest,
                                       active=active, limit=limit, closing=closing,
                                       usb_port=port, proof=self.ownership.proof(), **attachment)

    def update(self, task_id, *, result=None, outcome=None, progress=None):
        return self._state(task_id, 'update', result=result, outcome=outcome, progress=progress)

    def retain_board_failure(self, task_id, result):
        return self._state(task_id, 'retain', result=result)

    def titanx_case_receipts(self, serial, job_id, case_code, round_number, kind='adb-command', *, reservation=None):
        scope = None
        if reservation is not None:
            lease, actor, start, end = reservation
            scope = dict(lease=lease, actor=actor, start=start, end=end)
        reply = self.owner.titanx_evidence('receipts', serial=serial, job_id=job_id, case_code=case_code or '',
                                          round=round_number, kind=kind, reservation=scope)
        if not isinstance(reply.get('receipts'), list):
            raise RegistryUnavailable()
        return reply['receipts']

    def case_script_upload(self, serial, actor, path, start, end):
        return self.owner.titanx_evidence('script', serial=serial, script_path=path,
                                          reservation=dict(actor=actor, start=start, end=end)).get('script', {})

    def stage_serial_input(self, task_id, result, artifact_id):
        if not self._state(task_id, 'stage-input', result=result, artifact_id=artifact_id):
            raise TaskError('task changed before dispatch', 409)

    def discard_serial_input(self, task_id, result):
        return self._state(task_id, 'discard-input', result=result)

    def _state(self, task_id, event, **document):
        if event in ('issue', 'stage-input', 'discard-input'):
            document['proof'] = self.ownership.proof() if self.ownership is not None else None
        error = document.get('error')
        if isinstance(error, str) and len(error.encode('utf-8', 'replace')) > 2048:
            document['error'] = 'board command failed'
        return self.owner.board_state(task_id, event, **{key: value for key, value in document.items()
                                                        if value is not None})


class NativeControlTaskStore(NativeDesktopTaskStore):
    @staticmethod
    def failure_message(error):
        # Only authored failures belong in a public control receipt. Raw
        # transport/OS exceptions can contain private paths or credentials.
        if not isinstance(error, (TaskError, TransactionError)):
            return ''
        if getattr(error, 'code', None) == 'input-owned':
            return '串口输入仍由其他操作占用'
        # Bound the request even for an oversized provider error. The
        # journal checks the reference and applies the shorter display limit.
        message, marker, tail = str(error).partition('（阻塞任务：')
        suffix = marker + tail if tail.endswith('）') and TASK_ID.fullmatch(tail[:-1]) else ''
        return message[:2048 - len(suffix)] + suffix

    def __init__(self, owner, board_store):
        super().__init__(owner)
        self.board_store = board_store

    def update(self, task_id, *, result=None, outcome=None, progress=None):
        return self._state(task_id, 'update', result=result, outcome=outcome, progress=progress)

    def retain_cleanup_failure(self, task_id, _serial):
        if not self._state(task_id, 'retain'):
            raise TaskError('hardware task cleanup hold could not be retained', 409)

    def _state(self, task_id, event, **document):
        if event == 'issue':
            document['proof'] = self.board_store.ownership.proof()
        return self.owner.board_state(task_id, event, control=True,
                                      **{key: value for key, value in document.items() if value is not None})


class NativeTerminalOpenTaskStore(NativeDesktopTaskStore):
    def __init__(self, owner, board_store):
        super().__init__(owner)
        self.ownership = board_store.ownership

    def update(self, task_id, *, progress=None, result=None):
        return self._state(task_id, 'update', progress=progress, result=result)

    def confirm_stopped(self, task_id):
        return self.update(task_id, result={'cleanup_confirmed': True})

    def advance(self, task_id, event, *, result=None, error='', cancelled=False, entered=False):
        # The Go journal derives the failure from bounded stages and codes.
        # Adapter exceptions can contain diagnostic values that are private.
        return self._state(task_id, event, result=result, cancelled=cancelled, entered=entered)

    def _state(self, task_id, event, **document):
        if event == 'issue':
            document['proof'] = self.ownership.proof()
        return self.owner.board_state(task_id, event, terminal_open=True,
                                      **{key: value for key, value in document.items() if value is not None})


class NativeUARTIdentifyTaskStore(NativeDesktopTaskStore):
    def __init__(self, owner, board_store):
        super().__init__(owner)
        self.ownership = board_store.ownership

    def update(self, task_id, *, progress):
        return self.owner.board_state(task_id, 'update', identify=True, progress=progress)

    def record_mismatch(self, task_id):
        return self._state(task_id, 'mismatch')

    def record_blocker(self, task_id, result):
        return self.owner.board_state(task_id, 'identity-blocked', identify=True, result=result)

    def record_association_offer(self, task_id, offer):
        return self.owner.board_state(task_id, 'association-offer', identify=True, result=offer)

    def record_marker_receipt(self, task_id, event, receipt):
        if not self.owner.board_state(task_id, event, identify=True, result=receipt):
            raise TaskError('无法保存原 /boot 标记回执', 409)

    def advance(self, task_id, event, *, result=None, error='', cancelled=False, entered=False):
        # Identity, safe hints and audit were committed by the attachment
        # binder. A raw parse or transport failure does not enter the journal.
        if event == 'complete' and result.get('identified') is False:
            return self.owner.board_state(task_id, event, identify=True, result={'identified': False})
        return self._state(task_id, event, cancelled=cancelled, entered=entered)

    def _state(self, task_id, event, **document):
        document.pop('result', None)
        if event == 'issue':
            proof = self.ownership.proof()
            if proof is not None:
                document['proof'] = proof
        return self.owner.board_state(task_id, event, identify=True, **document)


class NativeSerialRescueTaskStore(NativeDesktopTaskStore):
    def __init__(self, owner, board_store):
        super().__init__(owner)
        self.ownership = board_store.ownership

    def _state(self, task_id, event, **document):
        fields = {'serial_rescue': True}
        if event == 'issue':
            proof = self.ownership.proof()
            if proof is not None:
                fields['proof'] = proof
        elif event == 'complete':
            fields['result'] = document['result']
        elif event == 'fail':
            fields.update(cancelled=document['cancelled'], entered=document['entered'])
        return self.owner.board_state(task_id, event, **fields)


class NativeShellCaseTaskStore(NativeDesktopTaskStore):
    def __init__(self, owner, board_store):
        super().__init__(owner)
        self.board_store = board_store

    def update(self, task_id, *, result=None, progress=None):
        return self._state(task_id, 'update', result=result, progress=progress)

    def observed_case_step(self, task_id, result):
        self._state(task_id, 'observed', result=result)

    def finish_case_cleanup(self, task_id):
        self._state(task_id, 'cleanup')

    def _state(self, task_id, event, **document):
        if event == 'issue':
            document['proof'] = self.board_store.ownership.proof()
        error = document.get('error')
        if isinstance(error, str) and len(error.encode('utf-8', 'replace')) > 2048:
            document['error'] = error.encode('utf-8', 'replace')[:2048].decode('utf-8', 'ignore')
        return self.owner.board_state(task_id, event, shell_case=True,
                                      **{key: value for key, value in document.items() if value is not None})
