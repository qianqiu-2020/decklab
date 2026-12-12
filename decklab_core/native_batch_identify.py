"""Identify the boards of one Home Assistant controller slot by slot.

The Go registry owner keeps the batch state (``identify-batch`` operation,
native/mcp-gateway/internal/stationtask/identify_batch.go). This worker only
drives its actions in order and reports what the collector observed.

Pass 1 resets one slot at a time and proves three facts for it: the one new
USB download enumeration after the controller's acknowledgement, the serial
its EEPROM child reader verified, and the one console that echoed the
loader's link nonce. Pass 1 writes no identity. ``commit`` refuses serials
that two slots reported. Pass 2 binds each remaining slot after the collector
reports which consoles are live; Go decides whether that is the same board,
a new board or a rotation from the slot's previous board. Python only relays
Go's receipt and attaches the console locally afterwards.

A slot that fails ordinarily (controller offline, no new USB, no or several
echoes, unreadable EEPROM) ends with a receipt and the batch continues. An
unknown outcome stops the batch: a command without acknowledgement, a reader
that has not stopped, a lost registry answer, or a wiring change.
"""
from copy import deepcopy
from dataclasses import dataclass
import hashlib
import logging
import re
import secrets
import time

from .archive import ArchiveConflict
from .control_slots import _slot_digest
from .desktop_errors import redact
from .esphome_control import controller_role
from .flash_discovery import _encoded, _selector
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint, executor_capabilities
from .flash_store import validate_request
from .ha_slots import CONTROLLER_ID, SlotAction, controller_id
from .native_desktop_tasks import NativeDesktopTaskStore
from .native_flash_identity import EEPROMTask
from .native_slot_control import AnyLinkProbe, EchoConsole, _targets, _wait_for_new_target
from .request_client import request_client_id, valid_client_id
from .storage import IdentityError
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError, task_cancelled
from .wiring_diagnosis import BootOutputObserver, ConsoleBootWatch, WiringEvidence, _text, classify, identity_status

# Worded like the port-history refusal (port_history.HISTORY_UNAVAILABLE).
BATCH_UNAVAILABLE = '批量识别需要 Go 工位后端'
WIRING_CHANGED = '接线清单已变化，批量识别已停止，剩余槽位未运行'
MAX_SLOTS = 4
RESTORE_MIN_GAP = 2.0
RESTORE_BOOT_TIMEOUT = 90.0
RESTORE_POLL_INTERVAL = 0.25
# The Go bind-slot request accepts at most this many live console IDs.
MAX_LIVE_CONSOLES = 512
# Stage names the Go owner accepts in a batch progress document.
PHASES = frozenset((
    'preparing-batch-slot', 'sending-board-control', 'board-controller-acknowledged', 'checking-usb-identity',
    'reading-board-serial', 'finishing-batch-slot', 'committing-batch', 'binding-batch-slot', 'saving-batch-slot',
    'restoring-board-os', 'batch-finished',
))
_FIELDS = {'action', 'actor', 'scan', 'slots', 'revision', 'allow_agent', 'restore_os', 'request_id', 'client_id'}
_CODE = re.compile(r'[A-Za-z0-9._:-]{1,64}')
_IDENTITY_CODES = {'empty': 'eeprom-empty', 'placeholder': 'eeprom-placeholder', 'unreadable': 'eeprom-i2c-failure',
                   'conflict': 'eeprom-conflict', 'mismatch': 'serial-mismatch', 'not-read': 'loader-unavailable'}
_ECHO_CODES = {'none': 'uart-not-wired', 'ambiguous': 'uart-ambiguous', 'other': 'echo-from-other-uart',
               'not-sent': 'loader-unavailable'}
_TERMINAL = ('completed', 'failed', 'cancelled', 'interrupted')

log = logging.getLogger(__name__)


class BatchStopped(TaskError):
    """The batch cannot continue safely; the remaining slots stay not-run."""


def _raise_if_stopped(error):
    """Advisory writes and observation must not absorb a stopped batch."""
    if isinstance(error, (RegistryUnavailable, BatchStopped)) or task_cancelled(error):
        raise error
    if isinstance(error, TaskError) and error.status == 409 and str(error) == 'task cancelled':
        raise TaskCancelled('task cancelled') from error


def available(tasks):
    """Only the Go registry owner keeps batch state and the enumeration lock.

    The owner must also advertise ``identify_batch`` in its ready reply: an
    older Go gateway answers the unknown operation with a generic 400 after
    the collector has already accepted the request. Checking the flag here
    refuses with 409 before any reset.
    """
    owner = getattr(tasks, 'registry_owner', None)
    ready = getattr(owner, 'ready', None)
    return (getattr(owner, 'supports_board', False) is True and callable(getattr(owner, 'identify_batch', None))
            and isinstance(ready, dict) and ready.get('identify_batch') is True)


@dataclass(frozen=True)
class SlotPlan:
    slot: int
    key: str
    digest: str
    prior: str
    entity: str
    reset: str
    inventory: dict


class BatchTaskStore(NativeDesktopTaskStore):
    """Receipts of a batch task go through the identify-batch operation.

    Go builds the result itself; the worker only sends progress and the
    final complete or fail with an honest cleanup_confirmed.
    """

    reserves_pending_uarts = True

    def __init__(self, owner, batch):
        super().__init__(owner)
        self.batch = batch

    def update(self, task_id, *, progress=None, result=None, outcome=None):
        if progress is not None:
            self.owner.identify_batch('update', task_id=task_id, actor='web', progress=progress)
        return True

    def issue(self, task_id, result=None):
        raise TaskError('identification batch records its own commands', 409)

    def advance(self, task_id, event, *, result=None, error='', cancelled=False, entered=False):
        if event == 'complete':
            self.owner.identify_batch('complete', task_id=task_id, actor='web')
            return True
        text = ''.join(char if ord(char) >= 32 else ' ' for char in str(error or ''))[:2048]
        self.owner.identify_batch('fail', task_id=task_id, actor='web', error=text,
                                  cleanup_confirmed=self.batch.cleanup_confirmed)
        return True


class Progress:
    """Live progress in the shape Go validates; unknown stage names are dropped.

    It also stands in for the task context of the shared slot helpers:
    ``check``, ``cancelled`` and ``stage``.
    """

    def __init__(self, context, owner, total):
        self.context, self.owner, self.total = context, owner, total
        self.cancelled = context.cancelled
        self.id = context.id
        self.done, self.slot, self.phase = 0, None, 'preparing-batch-slot'
        self.stages, self.slots = [], {}

    def check(self):
        self.context.check()

    def stage(self, phase, endpoint=None, **_):
        if phase not in PHASES:
            return
        step = {'phase': phase, 'at_ms': time.time_ns() // 1_000_000}
        if isinstance(endpoint, str) and re.fullmatch(r'[A-Za-z0-9.:_%\-]{1,80}', endpoint):
            step['endpoint'] = endpoint
        self.phase = phase
        self.stages.append(step)
        del self.stages[:-16]
        self.write()

    def mark(self, slot, receipt):
        row = {'slot': slot, 'status': receipt.get('status') or 'failed'}
        serial = receipt.get('serial')
        if isinstance(serial, str) and serial:
            row['serial'] = serial
        alias = receipt.get('port_alias')
        if isinstance(alias, str) and alias:
            row['port_alias'] = alias
        self.slots[slot] = row
        self.write()

    def restore(self, slot, status, record):
        """Attach one slot's restore outcome to the live progress."""
        row = self.slots.setdefault(slot, {'slot': slot, 'status': status})
        row['restore'] = dict(record)
        self.write()

    def write(self):
        document = {'phase': self.phase, 'done': self.done, 'total': self.total, 'stages': list(self.stages),
                    'slots': [dict(self.slots[slot]) for slot in sorted(self.slots)]}
        if self.slot is not None:
            document['slot'] = self.slot
        try:
            self.owner.identify_batch('update', task_id=self.id, actor='web', progress=document)
        except TaskError as error:
            _raise_if_stopped(error)
            # Progress is advisory; the step receipts are the record.
            log.debug('Batch %s progress was not stored (%s)', self.id, error.status)


@dataclass
class BatchEchoConsole(EchoConsole):
    """An echo console for one batch slot.

    Besides an unidentified console, the console already identified as the
    slot's previous board may echo: that is a board swap Go may rotate.
    ``exclude`` names the consoles an earlier slot of the same batch already
    used or saw booting. A board reset by that slot can enumerate late and
    echo on its own console; treating that echo as this slot's would bind
    the wrong board, so it answers ``other``/``echo-from-other-uart``.
    """
    prior: str = ''
    exclude: frozenset = frozenset()

    def eligible(self, device):
        return (device.connection_id not in self.exclude
                and device.present and device.fd is not None and getattr(device, 'simulated', False) is not True
                and not controller_role(device) and not device.stop.is_set()
                and self.manager.devices.get(device.by_path) is device
                and (not device.serial or bool(self.prior) and device.serial == self.prior))


class BatchLinkProbe(AnyLinkProbe):
    """The link probe of a batch slot; the Go owner learns the echo from the reader."""

    def announce(self):
        pass


@dataclass
class Echo:
    device: object
    connection_id: str
    serial: str


@dataclass
class PendingReset:
    plan: SlotPlan
    status: str
    record: dict
    watch: ConsoleBootWatch | None = None
    issued_at: float = 0.0

    @property
    def deadline(self):
        return self.issued_at + RESTORE_BOOT_TIMEOUT


class Batch:
    def __init__(self, slots, owner, *, origin, token, controller, plans, allow_agent, restore_os,
                 client, document, revision, discovery, capabilities):
        self.slots_service, self.owner = slots, owner
        self.manager = slots.manager
        self.origin, self._token, self.controller = origin, token, controller
        self.plans, self.allow_agent, self.restore_os = plans, allow_agent, restore_os
        self.client, self.document, self.revision = client, document, revision
        self.discovery, self.capabilities = discovery, capabilities
        # True while nothing this worker started has an unknown outcome.
        self.cleanup_confirmed = True
        self.echoes = {}
        self.evidence = {}
        # Consoles and USB targets already attributed to a slot of this batch.
        # A later slot must not take them as its own board: a board reset by
        # an earlier slot can enumerate late and echo on that slot's console.
        self.consoles, self.targets = set(), set()
        self.task_id = ''

    # The Go steps. A cancelled batch answers 409 "task cancelled".
    def step(self, action, **params):
        try:
            return self.owner.identify_batch(action, task_id=self.task_id, actor='web', **params)
        except TaskError as error:
            _raise_if_stopped(error)
            raise

    def check_wiring(self):
        slots = self.slots_service
        with self.manager.lock, slots.lock:
            if (self.manager.hardware.document != self.document
                    or slots.settings.snapshot()['revision'] != self.revision):
                raise BatchStopped(WIRING_CHANGED, 409)

    def run(self, context):
        self.task_id = context.id
        progress = Progress(context, self.owner, len(self.plans))
        receipts = {}
        for plan in self.plans:
            progress.check()
            self.check_wiring()
            progress.slot = plan.slot
            progress.stage('preparing-batch-slot')
            prepared = self.step('prepare-slot', slot=plan.slot)
            if not prepared.get('proceed'):
                # Go skipped the slot (its previous board or slot is busy);
                # no command was sent.
                receipts[plan.slot] = prepared['receipt']
            else:
                receipts[plan.slot] = self.probe_slot(plan, progress)
            progress.done += 1
            progress.mark(plan.slot, receipts[plan.slot])
        progress.slot = None
        progress.stage('committing-batch')
        conflicts = set(self.step('commit').get('identity_conflicts') or ())
        for plan in self.plans:
            receipt = receipts[plan.slot]
            if receipt.get('status') != 'probed':
                continue
            if receipt.get('serial') in conflicts:
                # Go marked both slots as conflicts; neither is bound or saved.
                progress.mark(plan.slot, dict(receipt, status='conflict'))
                continue
            progress.check()
            self.check_wiring()
            progress.slot = plan.slot
            receipts[plan.slot] = self.bind_slot(plan, progress)
            progress.mark(plan.slot, receipts[plan.slot])
        if self.restore_os:
            self.restore(receipts, progress)
        progress.slot = None
        return {'ok': True}

    def probe_slot(self, plan, progress):
        """Pass 1 for one slot; returns Go's finish-slot receipt."""
        manager, discovery = self.manager, self.discovery
        evidence = WiringEvidence('identity', any_uart=True)
        evidence.executor(available=True, capabilities=self.capabilities)
        observer = BootOutputObserver()
        console = BatchEchoConsole(manager, parent=progress, prior=plan.prior, exclude=frozenset(self.consoles))
        control = {'acknowledged': False}
        state = {'issued': False, 'probe': None}
        message = ''
        status, diagnosis = 'failed', None
        try:
            try:
                if plan.prior and plan.prior in self.slots_service.in_use:
                    state['code'] = 'prior-board-busy'
                    raise TaskError('该槽位的原板卡仍被控制任务占用', 423)
                before = {(row['target_id'], row['target_generation']) for row in _targets(discovery)}
                # Targets an earlier slot already saw are never this slot's
                # board, even if they re-enumerate now.
                before |= self.targets
                observer.begin(manager)

                def outcome(value):
                    if value == 'issued':
                        self.check_wiring()
                        progress.check()
                        # The command is sent only after Go records "issued".
                        # Until that answer arrives no reset can have happened,
                        # so a cancel or refusal here keeps the slot cleanup
                        # confirmed and releases its holds normally.
                        self.step('controller', slot=plan.slot, controller_result='issued')
                        state['issued'] = True
                        self.cleanup_confirmed = False
                        progress.stage('sending-board-control')
                    elif value == 'written':
                        control['serial_written'] = True
                        self.step('controller', slot=plan.slot, controller_result='written')
                    elif value == 'acknowledged':
                        self.step('controller', slot=plan.slot, controller_result='acknowledged')
                        control['acknowledged'] = True
                        self.cleanup_confirmed = True
                        progress.stage('board-controller-acknowledged')

                # The plan comes from the controller scan. Dispatch can
                # invalidate that observation, even before the first write.
                evidence.controller(present=bool(plan.inventory), provider='home-assistant',
                                    identity=self.controller, transport='home-assistant')
                try:
                    self.send(plan, progress.check, outcome)
                except (BatchStopped, RegistryUnavailable, TaskCancelled):
                    raise
                except TaskError as error:
                    state['code'] = evidence.send_failure(error, control, issued=state['issued'],
                                                          code=state.get('code', ''))
                    if state['issued'] and not control['acknowledged']:
                        raise BatchStopped('控制器结果未知，批量识别已停止：' + self.message(error), 502) from error
                    raise
                evidence.control(control, issued=state['issued'])
                if not control['acknowledged']:
                    if state['issued']:
                        raise BatchStopped('未收到控制器的下载模式确认，批量识别已停止', 502)
                    raise TaskError('控制器没有发送下载模式请求', 502)
                state['code'] = 'no-new-usb'
                progress.stage('checking-usb-identity')
                # An enumeration that appeared between the pre-command
                # snapshot and the acknowledgement may be a late straggler
                # from the previous slot's reset. Only a target that appears
                # after this slot's command was acknowledged is this board;
                # the rest join the baseline through discard-candidate, which
                # also keeps Go's matching reader from taking them.
                acknowledged = {(row['target_id'], row['target_generation']) for row in _targets(discovery)}
                for key in sorted(acknowledged - before):
                    self.step('discard-candidate', slot=plan.slot, target_id=key[0], target_generation=key[1])
                    before.add(key)

                def discard(key):
                    self.step('discard-candidate', slot=plan.slot, target_id=key[0], target_generation=key[1])

                target = _wait_for_new_target(discovery, console, before, observer, evidence, discard=discard,
                                              observe=self.targets.add)
                state['code'] = 'loader-unavailable'
                binding = FlashBinding('', 1, '', {}, BoardControl(), SerialEndpoint('none'), 'auto-' + target['id'],
                                       discovery.argv, _selector(target['document']['device']),
                                       target_id=target['id'], target_generation=target['generation'])
                probe = BatchLinkProbe(discovery, console, self.owner, self.task_id)
                state['probe'] = probe
                read = EEPROMTask(discovery, binding, 'web', link_probe=probe)
                console.check()
                tasks = manager.tasks
                # From here a reader may exist until Go reports it stopped.
                self.cleanup_confirmed = False
                read.call('accept', client_id=self.client, target_id=target['id'], generation=target['generation'],
                          selector=_encoded(binding.device),
                          request_id=f'identify-usb-{self.task_id}-slot{plan.slot}',
                          input_digest=tasks.store.request_digest({'parent': self.task_id, 'slot': plan.slot,
                                                                   'generation': target['generation']}),
                          parent_task_id=self.task_id)
                try:
                    read.run(progress)
                finally:
                    probe.record(evidence)
                reader = tasks.store.get(read.task_id)
                result = reader.get('result') or {}
                if reader.get('state') in _TERMINAL and result.get('cleanup_confirmed') is True:
                    self.cleanup_confirmed = True
                serial = result.get('serial') if isinstance(result.get('serial'), str) else ''
                linked = probe.evidence['status'] == 'unique'
                identity, reason = identity_status(
                    reader, registry=getattr(manager, 'board_registry', None), target_id=target['id'],
                    targets=_targets(discovery), link_verified=linked)
                evidence.identity(identity, serial, reason)
                if not linked:
                    state['code'] = _ECHO_CODES.get(probe.evidence['status'], 'uart-not-wired')
                    raise TaskError(reader.get('error') or '未在唯一串口收到识别暗号回显', 409)
                if reader.get('state') != 'completed' or result.get('target_generation') != read.generation:
                    state['code'] = _IDENTITY_CODES.get(identity, 'eeprom-i2c-failure')
                    raise TaskError(reader.get('error') or '未能核实下载设备的板载序列号', 409)
                if identity != 'confirmed':
                    state['code'] = _IDENTITY_CODES.get(identity, 'eeprom-i2c-failure')
                    raise TaskError('板载序列号不可用于绑定', 409)
                self.echoes[plan.slot] = Echo(console.device, console.connection_id, serial)
                status = 'probed'
                diagnosis = self.diagnose(evidence)
            except (BatchStopped, TaskCancelled, RegistryUnavailable):
                raise
            except TaskError as error:
                if task_cancelled(error):
                    raise
                probe = state['probe']
                if probe is not None and probe.evidence['status'] in ('none', 'ambiguous', 'other'):
                    state['code'] = _ECHO_CODES[probe.evidence['status']]
                message = self.message(error)
                evidence.error(message)
                if 'controller' in evidence.document:
                    diagnosis = self.diagnose(evidence)
        finally:
            observer.stop()
            self.remember(evidence)
            self.evidence[plan.slot] = evidence
        code = '' if status == 'probed' else state.get('code', '')
        # The classifier's code names the failure more precisely than the
        # step that failed, unless it saw no fault at all.
        classified = str((diagnosis or {}).get('code', ''))
        if status != 'probed' and classified not in ('ok', 'ready', 'unknown') and _CODE.fullmatch(classified):
            code = classified
        progress.stage('finishing-batch-slot')
        fields = {'slot': plan.slot, 'status': status, 'code': code}
        if message:
            fields['error'] = message
        if diagnosis is not None:
            fields['diagnosis'] = diagnosis
        try:
            receipt = self.step('finish-slot', **fields)['receipt']
        except TaskError as error:
            if isinstance(error, (RegistryUnavailable, TaskCancelled)):
                raise
            if error.status == 409 and 'reader has not stopped' in str(error):
                self.cleanup_confirmed = False
                raise BatchStopped('读板号子任务未确认停止，批量识别已停止', 409) from error
            raise
        # Go released the slot's holds; nothing of this slot is pending.
        self.cleanup_confirmed = True
        return receipt

    def message(self, error):
        return _text(redact(error, {'token': self._token}), 256)

    def remember(self, evidence):
        """Keep this slot's consoles away from later slots of the batch.

        Consoles that showed a boot banner after this slot's reset, or the one
        console that uniquely echoed the link nonce (even when the slot then
        failed), belong to this slot's board. Recording them means a late
        enumeration of that board is reported as ``echo-from-other-uart``
        instead of binding it to a later slot. An ambiguous echo names no
        single console and is not attributed. Console text is never kept,
        only connection IDs.
        """
        echo = evidence.document.get('echo') or {}
        if echo.get('status') == 'unique':
            for row in echo.get('consoles') or ():
                connection = row.get('connection_id')
                if isinstance(connection, str) and connection:
                    self.consoles.add(connection)
        for row in evidence.document.get('boot_output') or ():
            # Only a boot banner is attributed. A board that is not being
            # reset can still print (kernel messages, a login prompt); taking
            # its console away would fail that board's own slot later.
            connection = row.get('connection_id')
            if row.get('marker') and isinstance(connection, str) and connection:
                self.consoles.add(connection)

    def send(self, plan, check, outcome):
        SlotAction(self.origin, self._token, plan.key, 'enter-download', plan.entity, False).run(check, outcome=outcome)

    def bind_slot(self, plan, progress):
        """Pass 2 for one probed slot; returns Go's bind-slot receipt."""
        from .devices import port_history_alias
        manager = self.manager
        echo = self.echoes[plan.slot]
        device = echo.device
        path, dev = device.by_path, getattr(device, 'dev', '')
        alias = port_history_alias(path)
        pending = secrets.token_hex(12)
        progress.stage('binding-batch-slot')
        # Same rule as the USB probe finish: the live consoles are reported
        # and the binding is answered while the device lock is held, so no
        # console attaches or reconnects in between.
        with manager.lock:
            live = sorted({item.connection_id for item in manager.devices.values()
                           if item.present and getattr(item, 'fd', None) is not None and not item.stop.is_set()
                           and getattr(item, 'simulated', False) is not True})
            if len(live) > MAX_LIVE_CONSOLES:
                raise BatchStopped('在线串口过多，无法核对批量识别的回显串口', 409)
            receipt = self.step('bind-slot', slot=plan.slot, live_console_ids=live, path=path, device=dev,
                                port_alias=alias, pending_connection_id=pending)['receipt']
        status = receipt.get('status')
        identity = receipt.get('identity') or {}
        serial = identity.get('serial', '')
        if status in ('bound', 'rotated'):
            self.attach(device, echo, receipt, serial, pending)
            if (receipt.get('slot_binding') or {}).get('state') == 'pending-save' and serial:
                receipt = self.save_slot(plan, serial, receipt, progress)
            self.record_bound_diagnosis(plan)
        return receipt

    def diagnose(self, evidence):
        try:
            return classify(self.owner, evidence, propagate_errors=True)
        except TaskError as error:
            _raise_if_stopped(error)
            log.warning('Batch %s could not classify wiring (%s)', self.task_id, error.status)

    def record_bound_diagnosis(self, plan):
        # Pass one could only report a pending binding. Never delay the
        # settings save for this second, advisory classification.
        evidence = self.evidence[plan.slot]
        evidence.binding('bound')
        diagnosis = self.diagnose(evidence)
        if diagnosis is None:
            return
        try:
            self.step('slot-diagnosis', slot=plan.slot, diagnosis=diagnosis)
        except TaskError as error:
            _raise_if_stopped(error)
            log.warning('Batch %s could not record diagnosis for slot %s (%s)', self.task_id, plan.slot, error.status)

    def save_slot(self, plan, serial, receipt, progress):
        """Save this slot right after its binding and record the outcome with Go.

        Same save as the single-slot identification. The batch task ID lets
        the Go wiring check ignore only this batch's own holds. A save failure
        never stops the batch: the receipt then says identity-bound-slot-unsaved
        with the reason, and the manual save stays available. The one exception
        is a foreign wiring change: the save refuses to build on it and the
        batch stops with the remaining slots not-run.
        """
        slots = self.slots_service
        progress.stage('saving-batch-slot')
        # AI permission belongs to the board: the same board keeps its value,
        # a board new to the slot takes the batch's choice.
        permission = None if plan.prior == serial else self.allow_agent
        saved = slots.save_identified_slot(self.origin, plan.key, serial, allow_agent=permission,
                                           task_id=self.task_id, inventory=plan.inventory,
                                           expected_revision=self.revision)
        if saved.get('state') != 'saved' and saved.get('reason') == 'wiring-changed':
            # Someone else changed the wiring since this batch last saw it.
            # Never save on top of it; the remaining slots stay not-run.
            # Record the unsaved state first: Go keeps an already bound slot
            # receipt as-is when the batch stops, so without this the archive
            # would still say pending-save and lose the reason.
            record = {'state': 'identity-bound-slot-unsaved', 'reason': 'wiring-changed'}
            try:
                self.step('slot-binding', slot=plan.slot, slot_binding=dict(record))
            except TaskError as error:
                _raise_if_stopped(error)
                log.warning('Batch %s could not record the unsaved slot %s (%s)',
                            self.task_id, plan.slot, error.status)
            raise BatchStopped(WIRING_CHANGED, 409)
        if saved.get('state') == 'saved' and saved.get('revision'):
            # This batch's own save moves the settings revision; any other
            # change still stops the batch at the next wiring check.
            with self.manager.lock, slots.lock:
                if slots.settings.snapshot()['revision'] == saved['revision']:
                    self.revision, self.document = saved['revision'], deepcopy(self.manager.hardware.document)
        record = {key: saved[key] for key in ('state', 'reason', 'revision') if saved.get(key)}
        try:
            return self.step('slot-binding', slot=plan.slot, slot_binding=record)['receipt']
        except TaskError as error:
            _raise_if_stopped(error)
            # The receipt keeps pending-save, which still offers the manual save.
            log.warning('Batch %s could not record the save of slot %s (%s)', self.task_id, plan.slot, error.status)
            return receipt

    def attach(self, device, echo, receipt, serial, pending):
        """Attach the live console Go bound; a failure leaves it for the next scan."""
        manager = self.manager
        try:
            if receipt.get('status') == 'rotated':
                previous = (receipt.get('rotation') or {}).get('previous_serial', '')
                manager.apply_batch_rotation(device, previous, serial, pending)
            elif device.serial != serial:
                manager.bind_linked_console(device, serial, echo.connection_id, registry_bound=True)
        except ArchiveConflict as error:
            # The registry committed the slot, but the console has not moved.
            # Stop before saving or resetting and keep local paths out of the receipt.
            raise BatchStopped('已记录板卡身份，串口日志归档冲突，请核对串口连接和槽位保存状态', 409) from error
        except (IdentityError, OSError, TaskError) as error:
            _raise_if_stopped(error)
            log.warning('Batch %s bound slot %s in the registry but the live console was not attached (%s)',
                        self.task_id, receipt.get('slot'), type(error).__name__)

    def restore(self, receipts, progress):
        """Space dispatches, then poll every pending console on one clock."""
        pending = {}
        for plan in self.plans:
            receipt = receipts.get(plan.slot) or {}
            if (receipt.get('status') in ('bound', 'rotated') and plan.reset
                    and (receipt.get('identity') or {}).get('serial')):
                pending[plan.slot] = PendingReset(plan, receipt['status'], {
                    'requested': False, 'result': 'skipped', 'verified': False})
        next_reset = 0.0
        try:
            for row in list(pending.values()):
                plan = row.plan
                identity = receipts[plan.slot]['identity']
                progress.slot = plan.slot
                progress.stage('restoring-board-os')
                while (remaining := next_reset - time.monotonic()) > 0:
                    progress.check()
                    progress.cancelled.wait(min(remaining, RESTORE_POLL_INTERVAL))
                progress.check()
                row.record['started_at'] = time.time()
                if identity['serial'] in self.slots_service.in_use:
                    row.record['error'] = 'board-busy'
                else:
                    self.reset_slot(row, identity, progress)
                if row.record['requested']:
                    next_reset = row.issued_at + RESTORE_MIN_GAP
                if row.record['result'] == 'reset' and row.watch is not None:
                    progress.restore(plan.slot, row.status, dict(row.record, verification='waiting'))
                else:
                    self.finish_reset(pending.pop(plan.slot), progress, 'not-watched')

            while pending:
                for slot, row in list(pending.items()):
                    progress.slot = slot
                    progress.check()
                    if time.monotonic() >= row.deadline:
                        result = 'timeout'
                    else:
                        try:
                            result = row.watch.poll(self.manager)
                        except Exception as error:
                            _raise_if_stopped(error)
                            result = 'not-watched'
                        else:
                            if time.monotonic() >= row.deadline:
                                result = 'timeout'
                    if result:
                        self.finish_reset(pending.pop(slot), progress, result)
                if pending:
                    left = min(row.deadline for row in pending.values()) - time.monotonic()
                    progress.cancelled.wait(max(0, min(left, RESTORE_POLL_INTERVAL)))
            progress.check()
        except RegistryUnavailable:
            # The last write may have committed. Only the owner can settle
            # its persisted waiting rows on failure or startup recovery.
            raise
        except Exception as error:
            self.stop_resets(pending, progress, cancelled=task_cancelled(error))
            raise

    def stop_resets(self, pending, progress, *, cancelled):
        for row in pending.values():
            record = row.record
            if 'started_at' not in record:
                if cancelled:
                    continue
                record.update(started_at=time.time(), error='batch-stopped')
            elif record['result'] != 'reset':
                if cancelled:
                    record.update(result='cancelled', error='task cancelled')
                else:
                    record.update(result='failed', error='controller-not-acknowledged' if record['requested']
                                  else 'control-not-sent')
            try:
                self.finish_reset(row, progress, 'cancelled' if cancelled else 'not-watched')
            except Exception as secondary:
                # Never repeat an uncertain journal write or replace the
                # exception that stopped the batch with a reporting error.
                log.warning('Batch %s could not settle reset for slot %s (%s)',
                            self.task_id, row.plan.slot, type(secondary).__name__)
                if isinstance(secondary, RegistryUnavailable):
                    break

    def reset_slot(self, row, identity, progress):
        plan, record = row.plan, row.record

        def issued(value):
            if value == 'acknowledged' and record['requested']:
                record['result'] = 'reset'
            if value != 'issued':
                return
            # Snapshot after HA preparation, immediately before dispatch.
            echo = self.echoes.get(plan.slot)
            if echo is not None:
                try:
                    row.watch = ConsoleBootWatch(echo.device, identity['connection_id'])
                except Exception as error:
                    _raise_if_stopped(error)
                    row.watch = None
            progress.check()
            record.update(requested=True, started_at=time.time())
            row.issued_at = time.monotonic()

        try:
            SlotAction(self.origin, self._token, plan.key, 'reset', plan.reset, False).run(
                progress.check, outcome=issued)
            if record['result'] != 'reset':
                record.update(result='failed', error='controller-not-acknowledged' if record['requested']
                              else 'control-not-sent')
        except TaskError as error:
            _raise_if_stopped(error)
            if record['result'] != 'reset':
                record.update(result='failed', error=self.message(error))
            log.warning('Batch %s could not restore slot %s (%s)', self.task_id, plan.slot, error.status)

    def finish_reset(self, row, progress, verification):
        record = row.record
        progress.slot = row.plan.slot
        record['finished_at'] = max(record['started_at'], time.time())
        if record['result'] == 'reset':
            record.update(verification=verification, verified=verification == 'linux')
            if record['verified']:
                record['verified_at'] = record['finished_at']
        self.record_restore(row.plan, row.status, record, progress)

    def record_restore(self, plan, status, record, progress):
        """Show the restore in progress and archive it on the slot receipt."""
        try:
            self.step('restore-slot', slot=plan.slot, restore=dict(record))
        except TaskError as error:
            _raise_if_stopped(error)
            log.warning('Batch %s could not record the restore of slot %s (%s)',
                        self.task_id, plan.slot, error.status)
        progress.restore(plan.slot, status, record)


def start(slots, payload):
    if set(payload) - _FIELDS:
        raise TaskError('批量识别请求无效')
    manager = slots.manager
    tasks = manager.tasks
    if not available(tasks):
        raise TaskError(BATCH_UNAVAILABLE, 409)
    if payload.get('actor', 'web') != 'web':
        raise TaskError('只有主访问身份可以批量识别', 403)
    owner = tasks.registry_owner
    scan_id, keys, request_id = payload.get('scan'), payload.get('slots'), payload.get('request_id')
    client = request_client_id(payload)
    # A newly identified board gets AI access unless the caller says no; the
    # same board re-identified in its slot keeps its existing value.
    allow_agent, restore_os = payload.get('allow_agent', True), payload.get('restore_os', False)
    if (not isinstance(scan_id, str) or not scan_id or not isinstance(keys, list) or not 1 <= len(keys) <= MAX_SLOTS
            or not all(isinstance(key, str) and key for key in keys) or len(set(keys)) != len(keys)
            or type(allow_agent) is not bool or type(restore_os) is not bool or not valid_client_id(client)):
        raise TaskError('请选择要批量识别的槽位')
    controller = controller_id(keys[0])
    if not CONTROLLER_ID.fullmatch(controller) or any(controller_id(key) != controller for key in keys):
        raise TaskError('批量识别的槽位必须属于同一个控制器')
    digest = tasks.store.request_digest({'action': 'identify-batch', 'scan': scan_id, 'slots': keys,
                                         'allow_agent': allow_agent, 'restore_os': restore_os})
    validate_request(request_id, digest)
    if not client:
        # Older HTTP clients may omit both the client header and the body field.
        # Go's accept refuses an empty client_id, so derive a stable one from
        # the request instead of leaving the batch unstartable.
        client = 'batch-' + hashlib.sha256(request_id.encode('ascii')).hexdigest()[:24]

    def replay():
        original = owner.identify_batch('match', actor='web', request_id=request_id, input_digest=digest).get('task_id')
        if original:
            return {'task': tasks.store.get(original)}

    previous = replay()
    if previous:
        return previous
    from .flash_tasks import _discovery
    discovery = _discovery(manager)
    capabilities = executor_capabilities(discovery.argv) if discovery.argv else None
    if not discovery.argv or 'eeprom_identity' not in (capabilities or ()):
        raise TaskError('请安装支持板载身份读取的刷机执行器', 409)
    snapshot = slots.settings.snapshot(secrets=True)
    document = snapshot['configuration']['documents'].get('hardware', {})
    if payload.get('revision') != snapshot['revision']:
        raise TaskError('接线或配置已更新，请重新打开', 409)
    with manager.lock, slots.lock:
        scan = slots.scans.get(scan_id)
        if (not scan or scan.expires < time.monotonic() or scan.revision != snapshot['revision']
                or manager.hardware.document != document):
            raise TaskError('接线清单已变化，请重新检测槽位', 409)
        origin, token = scan.origin, scan.token
        plans = []
        for key in keys:
            live = scan.inventory.get(key, {})
            entities = live.get('entities', {})
            number = live.get('number')
            if not entities.get('enter-download') or type(number) is not int or not 0 <= number <= 3:
                raise TaskError('请选择支持下载模式的槽位', 409)
            saved = document.get('home_assistant', {}).get(origin, {}).get('slots', {}).get(key) or scan.legacy.get(key, {})
            plans.append(SlotPlan(number, key, _slot_digest(origin, key), saved.get('serial', ''),
                                  entities['enter-download'], entities.get('reset', ''), deepcopy(live)))
        if len({plan.slot for plan in plans}) != len(plans):
            raise TaskError('批量识别的槽位重复', 409)
        plans.sort(key=lambda plan: plan.slot)
    batch = Batch(slots, owner, origin=origin, token=token, controller=controller, plans=plans,
                  allow_agent=allow_agent, restore_os=restore_os, client=client, document=deepcopy(document),
                  revision=snapshot['revision'], discovery=discovery, capabilities=capabilities)
    store = BatchTaskStore(owner, batch)

    def accept(active, limit, closing):
        reply = owner.identify_batch(
            'accept', actor='web', client_id=client, request_id=request_id, input_digest=digest,
            worker_capacity={'active': active, 'limit': limit, 'closing': closing}, controller=controller,
            slots=[{'slot': plan.slot, 'slot_digest': plan.digest, 'prior_serial': plan.prior} for plan in plans],
            allow_agent=allow_agent, restore_os=restore_os)
        return reply['task_id'], reply['replayed']

    try:
        task = tasks.start_owned('web', client, accept, store, batch.run, worker_name='batch identification')
    except RegistryOutcomeUnknown:
        task = replay()
        if task:
            return task
        raise
    return {'task': task}
