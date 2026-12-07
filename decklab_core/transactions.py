"""Single-console transaction leases: exclusion, deadline and generation guards."""
from contextlib import contextmanager
import math
import secrets
import sys
import threading
import time


class TransactionError(RuntimeError):
    def __init__(self, code, message, status=409):
        super().__init__(message)
        self.code, self.status = code, status


class ConsoleLease:
    def __init__(self, device, kind, timeout, actor, require_open, client_id='', *, defer_native_registry=False):
        self.device = device
        self.id = secrets.token_hex(12)
        self.kind, self.actor = kind, actor
        self.client_id = client_id if actor == 'web' else ''
        self.connection_id, self.stop = device.connection_id, device.stop
        self.started = time.time()
        self.start_clock = time.monotonic()
        self.deadline = self.start_clock + timeout
        self.require_open = require_open
        self.cancelled = threading.Event()
        self.external_cancel = None
        self.input_written = False
        self.defer_native_registry = defer_native_registry
        self._interrupt_lock = threading.Lock()
        self._interrupt = None

    @contextmanager
    def interrupt_on_cancel(self, interrupt):
        with self._interrupt_lock:
            self._interrupt = interrupt
            cancelled = self.cancelled.is_set()
        try:
            if cancelled:
                interrupt()
            yield
        finally:
            with self._interrupt_lock:
                self._interrupt = None

    def cancel(self, *, guarded_write_only=False):
        with self._interrupt_lock:
            interrupt = self._interrupt
            if guarded_write_only and interrupt is None:
                return
            self.cancelled.set()
        if interrupt is not None:
            interrupt()

    def check_local(self):
        if self.cancelled.is_set() or self.external_cancel is not None and self.external_cancel.is_set():
            raise TransactionError('cancelled', '控制台操作已取消')
        if self.device.connection_id != self.connection_id or self.device.stop is not self.stop:
            raise TransactionError('stale', '设备连接已变化，取消旧操作')
        if self.require_open and (self.stop.is_set() or self.device.fd is None):
            raise TransactionError('disconnected', '串口连接已停止')
        if time.monotonic() >= self.deadline:
            raise TransactionError('timeout', '控制台操作超时，可能已执行部分命令', 504)

    def check(self, *, recheck_registry=False):
        self.check_local()
        transactions = self.device.transactions
        if self.defer_native_registry and not recheck_registry:
            # Linux validates the exact write-only fd before is_set consults
            # Go. Intermediate checks need only fence local changes.
            transactions._check_actor(self.actor)
            transactions.check_local_owner(self.actor, self.client_id)
        elif self.kind == 'input' and self.actor == 'web':
            transactions.check_owner(self.actor, self.client_id, registry_wait_outside_maintenance=True,
                                     recheck_registry=recheck_registry)
        else:
            transactions.check_owner(self.actor, self.client_id)
        self.check_local()

    def is_set(self):
        try:
            # POSIX transport calls this after verifying its write-only fd and
            # again on a short write or retry. Always consult durable authority.
            self.check(recheck_registry=True)
            return False
        except TransactionError:
            return True

    def snapshot(self):
        return {'id': self.id, 'kind': self.kind, 'actor': self.actor,
                'connection_id': self.connection_id, 'started': self.started,
                'remaining': max(0, self.deadline - time.monotonic()),
                'cancelled': self.cancelled.is_set()}


class SerialTransactions:
    def __init__(self, device, lock):
        self.device, self.lock = device, lock
        self._state_lock = threading.Lock()
        self._local = threading.local()
        self._active = None
        self._owner = None
        self._return_owner = None

    def _owner_locked(self):
        if self._owner and self._owner['connection_id'] != self.device.connection_id:
            self._owner = None
            self._return_owner = None
        return self._owner

    def ownership(self):
        from .board_ownership import ownership_for
        board_owner = ownership_for(getattr(self.device, 'manager', None))
        if board_owner is not None:
            current = board_owner.current(self.device.serial)
            if current is not None:
                return current
        return self.local_ownership()

    def local_ownership(self):
        """Return the serial controller that SerialTransactions.release can stop."""
        with self._state_lock:
            owner = self._owner_locked()
            return dict(owner) if owner else None

    @property
    def client_id(self):
        return getattr(self._local, 'client_id', '')

    @property
    def source_actor(self):
        return getattr(self._local, 'actor', 'service')

    @staticmethod
    def _same(owner, actor, client_id):
        return owner['actor'] == actor and (actor != 'web' or owner.get('client_id', '') == client_id)

    def _check_actor(self, actor):
        from .agent_grants import GrantRevoked
        grants = getattr(getattr(self.device, 'manager', None), 'agent_grants', None)
        if grants is not None:
            try:
                grants.check_actor(actor)
            except GrantRevoked as error:
                raise TransactionError(error.code, str(error), error.status) from None

    def native_web_input(self, actor):
        manager = getattr(self.device, 'manager', None)
        native = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
        task = getattr(self._local, 'task', None)
        # A task that owns a hold needs the task-aware maintenance check.
        return (getattr(native, 'supports_board', False) is True
                and actor == self.source_actor == 'web' and getattr(self._local, 'web_serial_input', False)
                and (task is None or not task[3]))

    def native_linux_input(self, actor):
        return sys.platform == 'linux' and self.native_web_input(actor)

    def check_owner(self, actor, client_id=None, *, include_uart=True, registry_wait_outside_maintenance=False,
                    recheck_registry=False):
        self._check_actor(actor)
        client_id = self.client_id if client_id is None else client_id
        from .board_ownership import ownership_for
        manager = getattr(self.device, 'manager', None)
        board_owner = ownership_for(manager)
        native = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
        # Pending UARTs have no board lease. Their maintenance check still
        # fences reservations for the exact connection and path before writes.
        if registry_wait_outside_maintenance and self.device.serial and self.native_web_input(actor):
            self.check_task_attachment()
            board_owner.check_serial_write(self.device.serial, client_id, self.device.connection_id,
                                           self.device.by_path)
        else:
            self.check_maintenance(registry_wait_outside_maintenance=registry_wait_outside_maintenance,
                                   recheck_registry=recheck_registry)
            # Python maintenance already checked the scoped lease.
            if board_owner is not None and (native is not None or not board_owner.matches_scope(actor, client_id)):
                board_owner.check(self.device.serial, actor, client_id)
        if include_uart:
            self.check_local_owner(actor, client_id)

    def check_local_owner(self, actor, client_id):
        with self._state_lock:
            owner = self._owner_locked()
            if owner and not self._same(owner, actor, client_id):
                raise TransactionError('input-owned', '串口输入由 %s 占用；仍可查看输出' % owner['actor'], 423)

    def check_maintenance(self, *, registry_wait_outside_maintenance=False, recheck_registry=False):
        from .board_maintenance import maintenance_for
        maintenance = maintenance_for(getattr(self.device, 'manager', None))
        if maintenance is not None:
            if registry_wait_outside_maintenance:
                if (not recheck_registry and self.source_actor == 'web'
                        and getattr(self._local, 'web_serial_input', False)
                        and maintenance.admitted_web_serial(self.device.serial, self.client_id)):
                    return
                maintenance.check(self.device.serial, registry_wait_outside_maintenance=True)
            else:
                maintenance.check(self.device.serial)
        else:
            manager = getattr(self.device, 'manager', None)
            native = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
            if getattr(native, 'supports_board', False) is True:
                from .board_ownership import ownership_for
                task = getattr(self._local, 'task', None)
                ownership_for(manager).check_serial_access(
                    self.device.serial, task[3] if task is not None else '', self.device.connection_id,
                    uart_path=self.device.by_path)

    def claim(self, actor, takeover=False, expected_owner=None):
        from .board_maintenance import maintenance_for
        from .board_ownership import inventory_only_board

        if inventory_only_board(getattr(self.device, 'board', None)):
            raise TransactionError('not-found', '串口占用需要当前板卡已核实的身份', 404)
        manager = getattr(self.device, 'manager', None)
        maintenance = maintenance_for(manager)
        if maintenance is not None:
            # Serialize old connection claims with board claims. The device
            # operation lock below is nonblocking; human takeover remains able
            # to cancel a currently waiting console operation.
            with maintenance._lock:
                return self._claim(actor, takeover, expected_owner)
        tasks = getattr(manager, 'tasks', None)
        if getattr(tasks, 'registry_owner', None) is not None:
            with tasks._lock:
                return self._claim(actor, takeover, expected_owner)
        return self._claim(actor, takeover, expected_owner)

    def _claim(self, actor, takeover=False, expected_owner=None):
        client_id = self.client_id if actor == 'web' else ''
        if takeover and actor != 'web' and not actor.startswith(('device-agent/', 'shared-agent/')):
            raise TransactionError('forbidden', '此身份不能接管串口输入', 403)
        self.check_owner(actor, client_id, include_uart=False)
        interrupt_waiter = takeover and actor == 'web'
        with self._state_lock:
            owner = self._owner_locked()
            if owner and self._same(owner, actor, client_id):
                return dict(owner)
        if not interrupt_waiter and not self.lock.acquire(blocking=False):
            raise TransactionError('busy', '控制台操作进行中，请结束后再占用')
        try:
            if not interrupt_waiter and self.device.file_transfer.active:
                raise TransactionError('transfer-busy', '文件传输进行中，请结束后再占用')
            with self._state_lock:
                owner = self._owner_locked()
                if owner and self._same(owner, actor, client_id):
                    return dict(owner)
                if expected_owner is not None and expected_owner != (owner['id'] if owner else ''):
                    raise TransactionError('stale', '串口控制者已变化，请重新查看占用')
                if owner and not takeover:
                    raise TransactionError('input-owned', '串口输入已由 %s 占用' % owner['actor'], 423)
                if self._active and (self._active.actor != actor or self._active.client_id != client_id):
                    self._active.cancel()
                if takeover:
                    if self._return_owner and self._same(self._return_owner, actor, client_id):
                        self._return_owner = None
                    elif self._return_owner is None and owner and (owner['actor'] != 'web' or owner['client_id']):
                        self._return_owner = owner
                self._owner = {'id': secrets.token_hex(12), 'actor': actor,
                               'client_id': client_id,
                               'connection_id': self.device.connection_id, 'since': time.time()}
                if self._return_owner:
                    self._owner['return_controller'] = {key: self._return_owner[key] for key in ('actor', 'client_id')}
                result = dict(self._owner)
            self._wake()
            return result
        finally:
            if not interrupt_waiter:
                self.lock.release()

    def release(self, ownership_id, actor):
        with self._state_lock:
            previous = self._return_owner
        if previous:
            try:
                self._check_actor(previous['actor'])
            except TransactionError:
                previous = None
        with self._state_lock:
            owner = self._owner_locked()
            if not owner or owner['id'] != ownership_id:
                raise TransactionError('not-found', '输入占用已结束或已替换', 404)
            if not self._same(owner, actor, self.client_id):
                raise TransactionError('forbidden', '只能释放自己的输入占用', 403)
            self._owner = ({**previous, 'id': secrets.token_hex(12), 'since': time.time()}
                           if previous is not None and previous is self._return_owner else None)
            self._return_owner = None
            if self._owner:
                self._owner.pop('return_controller', None)
            current = dict(self._owner) if self._owner else None
            if self._active and self._same(owner, self._active.actor, self._active.client_id):
                self._active.cancel()
        self._wake()
        return current

    def _wake(self):
        cv = getattr(self.device, 'cv', None)
        if cv is not None:
            with cv:
                cv.notify_all()

    @property
    def current(self):
        return getattr(self._local, 'lease', None)

    @contextmanager
    def actor_scope(self, actor, client_id='', *, web_serial_input=False):
        previous = getattr(self._local, 'actor', 'service')
        previous_client = self.client_id
        previous_serial_input = getattr(self._local, 'web_serial_input', False)
        self._local.actor = actor
        self._local.client_id = client_id if actor == 'web' else ''
        self._local.web_serial_input = web_serial_input
        try:
            yield
        finally:
            self._local.actor = previous
            self._local.client_id = previous_client
            self._local.web_serial_input = previous_serial_input

    @contextmanager
    def task_scope(self, cancelled, connection_id, stop, *, task_id=None):
        previous = getattr(self._local, 'task', None)
        if task_id is None:
            # Chunk and abort calls run under the parent UART task's board hold.
            task_id = previous[3] if previous and previous[1] == connection_id and previous[2] is stop else ''
        self._local.task = (cancelled, connection_id, stop, task_id)
        try:
            yield
        finally:
            self._local.task = previous

    def check_context(self, *, registry_wait_outside_maintenance=False):
        """Recheck a request/task attachment immediately before starting device work."""
        if registry_wait_outside_maintenance:
            self.check_maintenance(registry_wait_outside_maintenance=True)
        else:
            self.check_maintenance()
        self._check_actor(self.source_actor)
        self.check_task_attachment()

    def check_task_attachment(self):
        """Check the request's captured attachment and cancellation without registry I/O."""
        task = getattr(self._local, 'task', None)
        if task is not None:
            if task[0].is_set():
                raise TransactionError('cancelled', '控制台任务已取消')
            if self.device.connection_id != task[1] or self.device.stop is not task[2]:
                raise TransactionError('stale', '设备连接已变化，取消旧任务')

    @contextmanager
    def begin(self, kind, timeout, actor=None, allow_transfer=False,
              expected_connection=None, require_open=True, client_id=None, *, exclusive_board=False):
        if isinstance(timeout, bool) or not isinstance(timeout, (int, float)) or not math.isfinite(timeout) or timeout <= 0:
            raise ValueError('transaction timeout must be finite and positive')
        if not self.lock.acquire(blocking=False):
            raise TransactionError('busy', '已有控制台操作在进行中，稍后重试')
        lease = None
        maintenance_scope = None
        try:
            from .board_maintenance import maintenance_for
            maintenance = maintenance_for(getattr(self.device, 'manager', None))
            actor = actor if actor is not None else self.source_actor
            if maintenance is not None:
                web_serial_input = (kind == 'input' and actor == 'web' and not exclusive_board
                                    and getattr(self._local, 'web_serial_input', False))
                maintenance_scope = maintenance.operation(self.device.serial, exclusive=exclusive_board,
                                                         web_serial_input=web_serial_input)
                maintenance_scope.__enter__()
            task = getattr(self._local, 'task', None)
            defer_native_registry = kind == 'input' and self.native_linux_input(actor)
            if defer_native_registry:
                self.check_task_attachment()
            elif kind == 'input' and actor == 'web':
                self.check_context(registry_wait_outside_maintenance=True)
            else:
                self.check_context()
            if expected_connection is not None and expected_connection != self.device.connection_id:
                raise TransactionError('stale', '设备连接已变化，取消旧操作')
            visibility = getattr(self.device, 'visibility', None)
            if visibility and visibility.kind == 'terminal-setup' and visibility.active:
                raise TransactionError('busy', '终端配置进行中，请稍后重试')
            if not allow_transfer and self.device.file_transfer.active:
                raise TransactionError('transfer-busy', '串口文件传输中，请完成或取消后再操作')
            lease = ConsoleLease(self.device, kind, timeout, actor,
                                 require_open, self.client_id if client_id is None else client_id,
                                 defer_native_registry=defer_native_registry)
            lease.external_cancel = task[0] if task is not None else None
            lease.check()
            with self._state_lock:
                self._active = lease
            self._local.lease = lease
            yield lease
            # A completed one-shot write must reach its durable audit even if
            # another controller takes over after the final transport check.
            if not lease.input_written:
                lease.check()
        finally:
            self._local.lease = None
            if lease is not None:
                with self._state_lock:
                    if self._active is lease:
                        self._active = None
            if maintenance_scope is not None:
                maintenance_scope.__exit__(None, None, None)
            self.lock.release()

    def snapshot(self):
        with self._state_lock:
            return self._active.snapshot() if self._active else None

    def interrupt_guarded_write(self):
        with self._state_lock:
            if self._active is not None:
                self._active.cancel(guarded_write_only=True)

    def cancel(self, transaction_id, actor='web'):
        with self._state_lock:
            lease = self._active
            if lease is None or lease.id != transaction_id:
                raise TransactionError('not-found', '控制台操作已结束或已被其他操作替代', 404)
            if actor != 'web' and actor != lease.actor:
                raise TransactionError('forbidden', '只能取消自己发起的控制台操作', 403)
            lease.cancel()
        self._wake()


def transactions_for(device):
    coordinator = getattr(device, 'transactions', None)
    if not isinstance(coordinator, SerialTransactions):
        coordinator = SerialTransactions(device, device.operation_lock)
        device.transactions = coordinator
    return coordinator
