"""Identify an original pending UART through one verified controller and USB reader.

Three modes share one worker. With a preselected UART (``key`` and
``connection_id``) only that UART may echo. Without one, the Go owner admits
the task under the exclusive station USB enumeration lock and the UART that
uniquely echoes the loader's link nonce becomes the target (``bind-uart``).
``verify`` resets a saved slot and accepts the bound board's own UART echo
or, with no echo, the bound board's own serial read over USB; it never binds.
"""
from dataclasses import dataclass, field
from functools import partial
import hashlib
import logging
import time

from .request_client import request_client_id, valid_client_id
from .control_slots import _slot_digest
from .esphome_control import PROVIDER, controller_role
from .flash_discovery import _encoded, _selector
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint, executor_capabilities
from .flash_store import validate_request
from .ha_slots import SlotAction
from .native_control_download import VERIFY_SECONDS, discardable
from .native_flash_identity import EEPROMTask
from .native_flash_probe import _unverified
from .storage import IdentityError
from .tasks import (BOARD_CONTROL_TASK_KINDS, TASK_ID, RegistryOutcomeUnknown, RegistryUnavailable,
                    TaskCancelled, TaskError, task_cancelled)
from .transactions import TransactionError, transactions_for
from .wiring_diagnosis import (BootOutputObserver, WiringEvidence, echo_status, identity_status,
                               raise_registry_failure, record_diagnosis)

TASK_KIND = 'hardware-enter-download'
# One controlled wait for the new download enumeration and boot output,
# with the same budget as a controlled download.
WAIT_SECONDS = VERIFY_SECONDS
POLL_SECONDS = 0.25
# A candidate already enumerated when the controller acknowledged must keep
# the same enumeration this long before it is read.
PRE_ACK_SETTLE_SECONDS = 1.5

_IDENTITY_MESSAGES = {
    'empty': '板载序列号为空，请先由工位管理员初始化板卡身份',
    'placeholder': '板载序列号是占位值，请先初始化板卡身份',
    'unreadable': '未能读取板载序列号，请检查板卡 EEPROM 总线',
    'conflict': '该序列号与其他板卡冲突，未绑定串口',
    'mismatch': '读取的序列号与板卡身份不一致，请核对接线',
}


@dataclass
class SlotConsole:
    manager: object
    device: object
    connection_id: str
    stop: object
    parent: object = field(default=None, repr=False)

    def check(self):
        if self.parent is not None:
            self.parent.check()
        device = self.device
        with self.manager.lock:
            if (self.manager.devices.get(device.by_path) is not device or not device.present or device.fd is None
                    or device.stop is not self.stop or self.stop.is_set() or device.serial
                    or getattr(device, 'simulated', False) is True
                    or device.connection_id != self.connection_id):
                raise TaskError('待识别串口已变化，无法核对接线', 409)


@dataclass
class LinkProbe:
    discovery: object
    console: SlotConsole

    def __post_init__(self):
        # Where the link nonce echoed and which USB modes the probe saw;
        # devices only, never console text.
        self.evidence = {'status': 'not-sent', 'consoles': [], 'modes': []}

    @property
    def connection_id(self):
        return self.console.connection_id

    def record_verified(self):
        self.console.parent.stage('reading-board-serial')

    def record(self, evidence):
        """Copy loader and echo evidence into a WiringEvidence."""
        modes, status = self.evidence['modes'], self.evidence['status']
        if 'loader' in modes:
            if status == 'not-sent':
                evidence.loader(prepared=False, mode='loader', reason='prepare-failed')
                evidence.echo(sent=False, status='not-sent', consoles=[])
            else:
                evidence.loader(prepared=True, mode='loader')
                evidence.echo(sent=True, status=status, consoles=self.evidence['consoles'])
        elif 'bootrom' in modes:
            evidence.loader(prepared=False, mode='bootrom', reason='prepare-failed')
        elif modes:
            evidence.loader(prepared=False, reason='unavailable')

    def __call__(self, binding, check, *, allow_bootrom=False):
        links = self.discovery.manager.console_links
        token = links.start()
        try:
            self.console.check()
            probe = self.discovery.executor.discover(self.discovery.argv, probe=True, device=binding.device,
                                                      check=check, link_token=token)
            items = probe.get('devices') if isinstance(probe, dict) else None
            if (not isinstance(items, list) or len(items) != 1 or not isinstance(items[0], dict)
                    or _selector(items[0].get('device')) != binding.device):
                raise TaskError('无法核实当前 USB 下载设备的串口回显', 409)
            item = items[0]
            self.evidence['modes'].append(item.get('mode') if item.get('mode') in ('bootrom', 'loader') else 'unknown')
            # BootROM firmware can be silent. Before reading any board
            # identity, the loader must prove that USB and UART reach the
            # same board. The staging step only loads RAM.
            if allow_bootrom and item.get('mode') == 'bootrom':
                return item
            if item.get('link_sent') is not True:
                self.evidence.update(status='not-sent', consoles=[])
                raise TaskError('无法核实当前 USB 下载设备的串口回显', 409)
            console = links.finish(token, settle=1.0)
            self.evidence.update(status=echo_status(console, self.console.device), consoles=list(console))
            if len(console) != 1 or console[0] is not self.console.device:
                if len(console) == 1 and getattr(console[0], 'serial', ''):
                    raise TaskError('未在原串口收到此 USB 设备的唯一回显：回显来自另一根已识别的串口，未绑定', 409)
                raise TaskError('未在原串口收到此 USB 设备的唯一回显，请核对接线', 409)
            self.console.check()
            check()
            return item
        finally:
            links.cancel(token)


@dataclass
class EchoConsole:
    """The console that echoed without a preselection, or none yet.

    It only reads the existing Device attributes; no reader is opened.
    ``check`` keeps the parent task and, once found, the echoing console's
    attachment current. ``connection_id`` is '' until the echo.
    """
    manager: object
    verify_serial: str = ''
    parent: object = field(default=None, repr=False)
    device: object = None
    stop: object = None
    connection_id: str = ''

    def eligible(self, device):
        """A collected, present, physical, non-controller console that may echo."""
        return (device.present and device.fd is not None and getattr(device, 'simulated', False) is not True
                and not controller_role(device) and not device.stop.is_set()
                and self.manager.devices.get(device.by_path) is device
                and (device.serial == self.verify_serial if self.verify_serial else not device.serial))

    def select(self, device):
        with self.manager.lock:
            if not self.eligible(device):
                raise TaskError('回显串口已变化，无法核对接线', 409)
            # Same local guard as a preselected UART: no running console
            # operation or file transfer on the echoing console.
            if device.operation_lock.locked() or device.file_transfer.active:
                raise TaskError('回显串口正在使用，请结束后重试', 423)
            self.device, self.stop, self.connection_id = device, device.stop, device.connection_id

    def check(self):
        if self.parent is not None:
            self.parent.check()
        device = self.device
        if device is None:
            return
        with self.manager.lock:
            if not self.eligible(device) or device.stop is not self.stop or device.connection_id != self.connection_id:
                raise TaskError('回显串口已变化，无法核对接线', 409)


@dataclass
class AnyLinkProbe:
    """Link probe without a preselected UART.

    The loader's link nonce must echo on exactly one eligible console. That
    console is recorded with the Go owner (bind-uart) before the EEPROM read
    finishes, so the reader's evidence and the later binding name it. Zero
    and several echoes fail with uart-not-wired and uart-ambiguous; a
    verification may instead pass with no echo when the USB side reads the
    bound board's own serial.
    """
    discovery: object
    console: EchoConsole
    owner: object
    task_id: str
    # Pair-only identification records the echoing UART with its own Go
    # action; it never calls bind-uart, which expects a reader.
    bind_uart: bool = True

    def __post_init__(self):
        # Where the link nonce echoed and which USB modes the probe saw;
        # devices only, never console text.
        self.evidence = {'status': 'not-sent', 'consoles': [], 'modes': []}
        # The TaskError that kept the unique echo from being claimed.
        self.failure = None

    @property
    def connection_id(self):
        # The reader's link evidence; '' when a verification had no echo.
        return self.console.connection_id

    record_verified = LinkProbe.record_verified
    record = LinkProbe.record

    def announce(self):
        """Report the console that uniquely echoed to the Go owner."""
        # The task must still hold the exclusive USB enumeration lock;
        # the Go owner moves the UART reservation to this console.
        self.owner.control_download('bind-uart', task_id=self.task_id, actor='web',
                                    connection_id=self.console.connection_id)

    def __call__(self, binding, check, *, allow_bootrom=False):
        links = self.discovery.manager.console_links
        token = links.start()
        try:
            self.console.check()
            probe = self.discovery.executor.discover(self.discovery.argv, probe=True, device=binding.device,
                                                      check=check, link_token=token)
            items = probe.get('devices') if isinstance(probe, dict) else None
            if (not isinstance(items, list) or len(items) != 1 or not isinstance(items[0], dict)
                    or _selector(items[0].get('device')) != binding.device):
                raise TaskError('无法核实当前 USB 下载设备的串口回显', 409)
            item = items[0]
            self.evidence['modes'].append(item.get('mode') if item.get('mode') in ('bootrom', 'loader') else 'unknown')
            if allow_bootrom and item.get('mode') == 'bootrom':
                return item
            if item.get('link_sent') is not True:
                self.evidence.update(status='not-sent', consoles=[])
                raise TaskError('无法核实当前 USB 下载设备的串口回显', 409)
            echoed = links.finish(token, settle=1.0)
            with self.console.manager.lock:
                consoles = [device for device in echoed if self.console.eligible(device)]
                other = [device for device in echoed if device not in consoles]
            verify = bool(self.console.verify_serial)
            if len(echoed) > 1:
                self.evidence.update(status='ambiguous', consoles=list(echoed))
                raise TaskError('有多根串口回显识别暗号，无法唯一绑定，请核对接线', 409)
            if other:
                # One echo, but on a console that is identified (as another
                # board), a controller or not collected: never bound.
                self.evidence.update(status='other', consoles=list(echoed))
                raise TaskError('识别暗号回显在另一根已识别的串口上，未绑定，请核对接线', 409)
            if not consoles:
                self.evidence.update(status='none', consoles=[])
                if verify:
                    # Verification may still pass on the bound board's own
                    # USB serial; the Go owner checks it at slot-verified.
                    self.console.check()
                    check()
                    return item
                raise TaskError('加载器已启动，但没有任何串口回显识别暗号，请核对串口线是否接在采集器上', 409)
            if self.console.device is not None and consoles[0] is not self.console.device:
                self.evidence.update(status='other', consoles=list(consoles))
                raise TaskError('识别暗号回显在另一根串口上，请核对接线', 409)
            self.evidence.update(status='unique', consoles=list(consoles))
            try:
                if self.console.device is None:
                    # A busy console (423) or a refused bind-uart is a claim
                    # failure, not an EEPROM fault. start_download re-raises
                    # it with its own status and never reads it as identity.
                    self.console.select(consoles[0])
                    if self.bind_uart:
                        self.announce()
                self.console.check()
            except TaskError as error:
                self.failure = error
                raise
            check()
            return item
        finally:
            links.cancel(token)


def any_uart_available(tasks):
    """Whether a slot task may skip the preselected UART.

    Only the Go registry owner admits a slot identification under the
    exclusive station USB enumeration lock, which proves no other reset on
    this station can produce the echo. The owner must also advertise
    ``slot_any_uart``: an older Go owner decodes ``slot_control`` strictly
    and would reject the request. The Python registry and older owners keep
    requiring a preselected UART, before any reset is sent.
    """
    owner = getattr(tasks, 'registry_owner', None)
    ready = getattr(owner, 'ready', None)
    return (getattr(owner, 'supports_board', False) is True and callable(getattr(owner, 'control_download', None))
            and isinstance(ready, dict) and ready.get('slot_any_uart') is True)


def pair_slot_control_available(tasks):
    """Whether the Go owner can record a pair-only slot identification.

    An executor without ``eeprom_identity`` can still prove that one USB
    target and one UART belong together. Only this private Go action can keep
    the pairing on the flash target; an older owner answers it with 400, so
    the collector refuses pair-only mode before any reset.
    """
    owner = getattr(tasks, 'registry_owner', None)
    ready = getattr(owner, 'ready', None)
    return (getattr(owner, 'supports_board', False) is True and callable(getattr(owner, 'board_identity', None))
            and isinstance(ready, dict) and ready.get('pair_slot_control') is True)


def _blocking_task(owner, task_id, *, serial=None, check_hold=False):
    """Only the web owner can start a slot task. Use its receipt scope.

    Local reservations must refer to a running control on that exact board.
    A registry conflict can also refer to a terminal task awaiting recovery.
    When the online-board check prevents admission, only a fresh read of
    that board's resource hold can supply the missing task ID.
    """
    local = serial is not None and task_id is not None
    if check_hold and serial and task_id is None:
        try:
            owner.board_lease('serial-access', serial=serial, actor='service')
        except TaskError as error:
            if error.status == 423:
                task_id = getattr(error, 'blocking_task_id', None)
    if not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id):
        return None
    try:
        task = owner.query(actor='web', task_id=task_id, serial=serial).get('task')
    except TaskError:
        # A missing or unreadable blocker never turns a refusal into a retry.
        return None
    if not isinstance(task, dict) or task.get('id') != task_id:
        return None
    if local:
        if (task.get('kind') not in BOARD_CONTROL_TASK_KINDS or task.get('state') != 'running'
                or task.get('board_targets') != [serial]):
            return None
    return task_id


def _busy_error(message, owner, task_id, *, serial=None, code=None, check_hold=False):
    task_id = _blocking_task(owner, task_id, serial=serial, check_hold=check_hold)
    message = {
        'previous board still has an execution lease': '该槽位的板卡仍被独占',
        'board operation or recovery hold is active': '所需资源被任务占用或等待恢复',
        'board task is still active': '已有任务在排队或运行',
    }.get(message, message)
    message = message.partition('（阻塞任务：')[0] + ('，未发送控制请求' if serial else '，本次未发送控制请求')
    if task_id:
        message += f'（阻塞任务：{task_id}）'
    return TaskError(message, 423, blocking_task_id=task_id, code=code)


def start(slots, payload, *, verify=False):
    if payload.get('actor', 'web') != 'web':
        raise TaskError('只有管理员可以修改工位接线', 403)
    if set(payload) - {'action', 'actor', 'key', 'scan', 'slot', 'revision', 'request_id', 'connection_id', 'client_id'}:
        raise TaskError('槽位识别请求无效')
    slot, scan_id, connection = (payload.get(name) for name in ('slot', 'scan', 'connection_id'))
    request_id, client = payload.get('request_id'), request_client_id(payload)
    if not all(isinstance(value, str) and value for value in (slot, scan_id)) or not valid_client_id(client):
        raise TaskError('请选择槽位和当前串口连接')
    manager = slots.manager
    tasks = manager.tasks
    owner = tasks.registry_owner
    any_uart = connection is None and payload.get('key') is None
    if verify and not any_uart:
        raise TaskError('槽位识别请求无效')
    if not any_uart and not (isinstance(connection, str) and connection and isinstance(payload.get('key'), str)):
        raise TaskError('请选择槽位和当前串口连接')
    if any_uart and not any_uart_available(tasks):
        # Without the exclusive lock, keep requiring the preselected UART.
        raise TaskError('当前工位无法独占 USB 枚举，无法复位核对槽位' if verify
                        else '当前工位无法独占 USB 枚举，请先选择待识别串口', 409)
    digest = tasks.store.request_digest({key: payload.get(key) for key in ('action', 'slot', 'scan', 'connection_id')})
    validate_request(request_id, digest)

    def conflict(prior, *, initial):
        # Decide under both locks, then look up the visible receipt outside
        # them. A slow or failed registry read must never reopen admission.
        if verify:
            # An online board is allowed for verification. The Go owner
            # checks leases, persistent holds and allocations at admission.
            if prior not in slots.in_use:
                return None
            message = '该槽位的板卡仍被控制任务占用'
        elif prior and (slots._online(prior) or prior in slots.in_use):
            message = '该槽位的原板卡在线或仍被任务占用' if initial else '该槽位的原板卡已上线或被占用'
        else:
            return None
        return partial(_busy_error, message, owner, slots.in_use_tasks.get(prior),
                       serial=prior, check_hold=initial and not verify)

    def replay():
        original = owner.match_board_request('web', request_id, digest)
        if original:
            return {'task': tasks.store.get(original)}

    previous = replay()
    if previous:
        return previous
    snapshot = slots.settings.snapshot(secrets=True)
    document = snapshot['configuration']['documents'].get('hardware', {})
    if payload.get('revision') != snapshot['revision']:
        previous = replay()
        if previous:
            return previous
        raise TaskError('接线或配置已更新，请重新打开', 409)
    with manager.lock, slots.lock:
        previous = replay()
        if previous:
            return previous
        scan = slots.scans.get(scan_id)
        if (not scan or scan.expires < time.monotonic() or scan.revision != snapshot['revision']
                or manager.hardware.document != document):
            raise TaskError('接线清单已变化，请重新检测槽位', 409)
        origin, token, old = scan.origin, scan.token, scan.legacy
        live = scan.inventory.get(slot, {})
        entity = live.get('entities', {}).get('enter-download')
        if not entity:
            # A reset-only slot cannot be identified or verified.
            raise TaskError('请选择支持下载模式的槽位', 409)
        saved = document.get('home_assistant', {}).get(origin, {}).get('slots', {}).get(slot) or old.get(slot, {})
        prior = saved.get('serial', '')
        if verify and not prior:
            raise TaskError('该槽位尚未绑定板卡，无法复位核对', 409)
        refusal = conflict(prior, initial=True)
        if not refusal:
            if any_uart:
                console = EchoConsole(manager, prior if verify else '')
                # The admission key stands in for the unknown UART. It derives
                # from the request so a retry replays the original task.
                connection = hashlib.sha256(('slot-any-uart\0' + request_id + '\0' + digest).encode()).hexdigest()[:24]
            else:
                device = manager.resolve(payload.get('key') or '')
                if device is None:
                    raise TaskError('待识别串口已变化，请重新打开', 409)
                console = SlotConsole(manager, device, connection, device.stop)
                console.check()
            command = SlotAction(origin, token, slot, 'enter-download', entity, False)
            controller = {'slot_digest': _slot_digest(origin, slot), 'prior_serial': prior,
                          'controller': live['name'], 'slot_number': live['number']}
            if any_uart:
                controller['any_uart'] = True
            if verify:
                controller['verify'] = True
            saving = {'origin': origin, 'key': slot, 'inventory': live, 'slots': slots}
    if refusal:
        raise refusal()

    def check_wiring():
        with manager.lock, slots.lock:
            if (manager.hardware.document != document
                    or slots.settings.snapshot()['revision'] != snapshot['revision']):
                raise TaskError('接线清单已变化，未发送控制请求', 409)
            refusal = conflict(prior, initial=False)
        if refusal:
            raise refusal()

    def send(check, outcome, transport):
        command.run(check, outcome=outcome)

    return start_download(console, controller, client, request_id, digest, check_wiring, send, replay,
                          connection=connection, saving=saving)




def start_download(console, controller, client, request_id, digest, check_wiring, send, replay, *, endpoint=None,
                   connection=None, saving=None):
    """Run one slot task: control, new USB target, link echo, EEPROM read, bind.

    ``console`` is a SlotConsole for a preselected UART or an EchoConsole
    when the UART is decided by the unique echo (``controller['any_uart']``).
    ``saving`` names the Home Assistant slot to save after the binding.
    """
    from .flash_tasks import _discovery

    manager, device = console.manager, console.device
    any_uart, verify = controller.get('any_uart') is True, controller.get('verify') is True
    connection = connection if any_uart else console.connection_id
    tasks = manager.tasks
    transactions = transactions_for(device) if device is not None else None
    if transactions is not None:
        transactions.check_owner('web', client)
        if device.operation_lock.locked() or device.file_transfer.active:
            raise TaskError('待识别串口正在使用，请结束后重试', 423)
    discovery = _discovery(manager)
    capabilities = executor_capabilities(discovery.argv) if discovery.argv else None
    if not discovery.argv or capabilities is None:
        raise TaskError('请安装支持板载身份读取的刷机执行器', 409)
    # A community executor cannot read the board EEPROM. It still proves the
    # USB/UART pairing; the serial is learned later through serial login.
    pair_only = 'eeprom_identity' not in capabilities
    if verify and pair_only:
        # A reset verification compares the bound board's own serial read
        # over USB; it cannot run without the EEPROM capability.
        raise TaskError('复位核对需要能读取板载序列号的刷机执行器', 409)
    if pair_only and not pair_slot_control_available(tasks):
        raise TaskError('当前工位组件不支持只配对识别，请升级工位组件', 409)
    provider = controller.get('provider', 'home-assistant')
    prior = controller.get('prior_serial', '')

    def run(context):
        console.parent = context
        owner = tasks.registry_owner
        receipt = {'provider': provider, 'controller': controller['controller'],
                   'slot': controller['slot_number'], 'observation': 'not-checked'}
        context.store.update(context.id, result={'control': receipt})
        context.stage('checking-board-control-target')
        mode = 'verify' if verify else 'pair-only' if pair_only else 'identity'
        evidence = WiringEvidence(mode, any_uart=any_uart)
        evidence.controller(present=True, provider=provider, identity=controller['controller'])
        evidence.executor(available=True, capabilities=capabilities)
        if not any_uart:
            evidence.uart(device, connection)
        observer = BootOutputObserver()
        issued = []

        def check_before_control():
            console.check()
            check_wiring()

        def transport(channel):
            receipt['transport'] = channel
            context.store.update(context.id, result={'control': receipt})

        def outcome(value):
            if value == 'issued':
                check_before_control()
                context.stage('sending-board-control', endpoint)
                context.issued()
                issued.append(True)
            elif value == 'written' and provider == PROVIDER:
                receipt['serial_written'] = True
                context.store.update(context.id, result={'control': receipt, 'control_result': value})
            elif value == 'acknowledged':
                receipt['acknowledged'] = True
                context.store.update(context.id, result={'control': receipt, 'control_result': value}, outcome=value)
                context.stage('board-controller-acknowledged', endpoint)
            else:
                context.mark_outcome(value)

        def control(check_dispatch):
            check_dispatch()
            context.stage('recording-existing-usb-targets')
            before = {(row['target_id'], row['target_generation']) for row in _targets(discovery)}
            # Only bytes received from here on count as boot output.
            observer.begin(manager)
            try:
                send(check_dispatch, outcome, transport)
            except (TaskCancelled, RegistryUnavailable):
                raise
            except (TaskError, TransactionError) as error:
                evidence.send_failure(error, receipt, issued=bool(issued))
                raise
            evidence.controller(present=True, provider=provider, identity=controller['controller'],
                                transport=receipt.get('transport', ''))
            if issued or receipt.get('serial_written') or receipt.get('acknowledged'):
                evidence.control(receipt, issued=bool(issued))
            if not receipt.get('acknowledged'):
                raise TaskError('未收到控制器的下载模式确认，请核对原任务和板卡状态', 502)
            return before

        try:
            if transactions is None:
                # No UART is known before the echo, so no console lease is
                # taken yet. The controller is reached over the network and
                # nothing is written to any UART.
                before = control(check_before_control)
            else:
                with transactions.actor_scope('web', client), \
                        transactions.task_scope(context.cancelled, connection, console.stop, task_id=context.id), \
                        transactions.begin(TASK_KIND, 31, expected_connection=connection) as lease:
                    def check_dispatch():
                        lease.check()
                        check_before_control()

                    before = control(check_dispatch)
            context.stage('checking-usb-identity')
            target = _wait_for_new_target(discovery, console, before, observer, evidence)
            binding = FlashBinding('', 1, '', {}, BoardControl(), SerialEndpoint('none'), 'auto-' + target['id'],
                                   discovery.argv, _selector(target['document']['device']), target_id=target['id'],
                                   target_generation=target['generation'])
            if pair_only:
                return _finish_pairing(context, manager, console, discovery, target, binding,
                                       evidence, receipt, saving, any_uart=any_uart)
            probe = AnyLinkProbe(discovery, console, owner, context.id) if any_uart else LinkProbe(discovery, console)
            read = EEPROMTask(discovery, binding, 'web', link_probe=probe)
            console.check()
            read.call('accept', client_id=client, target_id=target['id'], generation=target['generation'],
                      selector=_encoded(binding.device), request_id='identify-usb-' + context.id,
                      input_digest=tasks.store.request_digest({'parent': context.id, 'generation': target['generation']}),
                      parent_task_id=context.id)
            # One drain-tracked worker owns both the controller and its reader.
            # The reader still has its own durable receipt and USB holds.
            try:
                read.run(context)
            finally:
                probe.record(evidence)
            failure = getattr(probe, 'failure', None)
            if failure is not None:
                # The unique echo's console was busy or the Go owner refused
                # bind-uart. No identity was read; keep the original status
                # (423 with its blocking task, where one is known).
                evidence.binding('failed')
                raise failure
            reader = tasks.store.get(read.task_id)
            result = reader.get('result') or {}
            serial = result.get('serial') if isinstance(result.get('serial'), str) else ''
            linked = probe.evidence['status'] == 'unique' or verify and probe.evidence['status'] == 'none'
            status, reason = identity_status(
                reader, registry=getattr(manager, 'board_registry', None), target_id=target['id'],
                targets=_targets(discovery), link_verified=linked, expected_serial=prior if verify else '')
            evidence.identity(status, serial, reason)
            if reader['state'] != 'completed' or result.get('target_generation') != read.generation:
                raise TaskError(reader.get('error') or '未能核实下载设备的板载序列号', 409)
            if status != 'confirmed':
                # Never bind an empty, placeholder, conflicting or mismatched
                # serial; the diagnosis says which one it was.
                raise TaskError(_IDENTITY_MESSAGES.get(status, '未能核实下载设备的板载序列号'), 409)
            console.check()
            if verify:
                return _finish_verification(context, owner, manager, console, target, serial, evidence, receipt)
            echo, echo_connection = console.device, console.connection_id
            # The Go owner completes the task in the binding transaction and
            # copies the running task's diagnosis into the final receipt; a
            # later update of the finished task would be ignored.
            evidence.binding('requested')
            diagnosis = record_diagnosis(context, owner, evidence, receipt)
            try:
                if any_uart:
                    # The echoing UART gets the same local lease as a
                    # preselected one before its identity changes.
                    leased = transactions_for(echo)
                    with leased.actor_scope('web', client), \
                            leased.task_scope(context.cancelled, echo_connection, console.stop, task_id=context.id), \
                            leased.begin(TASK_KIND, 31, expected_connection=echo_connection):
                        manager.bind_linked_console(echo, serial, echo_connection, slot_task=context.id)
                else:
                    manager.bind_linked_console(echo, serial, echo_connection, slot_task=context.id)
            except TransactionError as error:
                raise_registry_failure(error)
                evidence.binding('failed')
                raise TaskError(str(error), error.status, code=error.code) from error
            except IdentityError:
                # Another board took this serial or the connection changed
                # after the identity check; the receipt must not say bound.
                evidence.binding('failed')
                raise
            reply = {'ok': True, 'action': 'enter-download', 'control': receipt, 'control_result': 'acknowledged'}
            if any_uart:
                reply['uart'] = {'connection_id': echo_connection, 'port': getattr(echo, 'dev', '')}
            if diagnosis is not None:
                reply['diagnosis'] = diagnosis
            if saving is not None:
                reply['slot_binding'] = _save_slot(context, owner, saving, serial)
            return reply
        except (TaskError, TaskCancelled, IdentityError, TransactionError) as error:
            # Lease checks also run before send and when acquiring the echo UART.
            raise_registry_failure(error)
            if (evidence.document.get('binding') or {}).get('status') == 'requested':
                evidence.binding('failed')
            evidence.error('cancelled' if task_cancelled(error) else str(error))
            record_diagnosis(context, owner, evidence, receipt)
            raise
        finally:
            observer.stop()

    try:
        task = tasks.start_board(TASK_KIND, 'web', client, '', run, request_id=request_id,
                                 input_digest=digest, connection_id=connection, tracks_outcome=True, slot_control=controller)
    except RegistryOutcomeUnknown:
        task = replay()
        if task:
            return task
        raise
    except TaskError as error:
        if error.status != 423:
            raise
        raise _busy_error(str(error), tasks.registry_owner, getattr(error, 'blocking_task_id', None),
                          code=getattr(error, 'code', None)) from error
    return {'task': task}


def _finish_pairing(context, manager, console, discovery, target, binding, evidence, receipt, saving, *,
                    any_uart):
    """Prove one USB/UART pair without reading the board EEPROM.

    The community executor cannot read the board serial. The reset, the single
    new USB target and the one UART that echoed the link nonce still prove that
    both cables reach the same board. The Go owner records that pairing on the
    current flash target generation; it creates no board identity.
    """
    def check():
        context.check()
        console.check()

    context.stage('pairing-usb-uart')
    probe = (AnyLinkProbe(discovery, console, None, '', bind_uart=False) if any_uart
             else LinkProbe(discovery, console))
    try:
        probe(binding, check)
    finally:
        probe.record(evidence)
        # Pair-only has no loader step, so record the echo itself: the same
        # probe may report a BootROM/loader mode and skip it.
        evidence.echo(sent=probe.evidence['status'] != 'not-sent',
                      status=probe.evidence['status'], consoles=probe.evidence['consoles'])
    echo = console.device
    connection = console.connection_id
    if echo is None or not connection:
        raise TaskError('未收到此 USB 设备的唯一串口回显，请核对接线', 409)
    # No serial was read: the diagnosis ends with a pending identity.
    evidence.identity('pending')
    evidence.binding('requested')
    document = evidence.encoded()
    if document is None:
        raise TaskError('接线证据过大，无法记录配对，请重新检测', 409)
    endpoint = (target.get('document') or {}).get('endpoint', '')
    pair = {'target_id': target['id'], 'target_generation': target['generation'],
            'selector': _encoded(binding.device), 'endpoint': endpoint, 'evidence': document}
    if saving is not None:
        # ``saving['inventory']`` is the scanned slot entry itself, the same
        # shape save_identified_slot reads later. It is not a slot-keyed map.
        live = saving.get('inventory') or {}
        if live:
            pair.update(origin=saving['origin'], slot_key=saving['key'],
                        name=live.get('name', ''), area=live.get('area', ''),
                        entities={action: entity for action, entity in (live.get('entities') or {}).items()
                                  if action in ('reset', 'enter-download')})
    context.stage('classifying-wiring')
    try:
        manager.board_registry.pair_slot_control(
            pair, path=getattr(echo, 'by_path', ''), dev=getattr(echo, 'dev', ''),
            connection_id=connection, task_id=context.id)
    except IdentityError as error:
        raise TaskError('未能保存 USB 与串口的配对：' + str(error), 409) from error
    context.stage('wiring-paired-pending-serial')
    paired = {'connection_id': connection, 'by_path': getattr(echo, 'by_path', ''),
              'usb_endpoint': endpoint, 'target_id': target['id'],
              'target_generation': target['generation']}
    return {'ok': True, 'action': 'enter-download', 'control': receipt, 'control_result': 'acknowledged',
            'serial': '', 'paired': paired}


def _finish_verification(context, owner, manager, console, target, serial, evidence, receipt):
    """Record slot-verified; the Go owner completes the task. Nothing is bound."""
    echo = console.device
    path = getattr(echo, 'by_path', '') if echo is not None else str(target.get('document', {}).get('endpoint', ''))
    # Stored while the task runs so that slot-verified carries it into the
    # final receipt.
    evidence.binding('not-requested')
    diagnosis = record_diagnosis(context, owner, evidence, receipt)
    try:
        manager.board_registry.record_slot_verified(serial, path, context.id, console.connection_id or None)
    except IdentityError:
        evidence.binding('failed')
        raise
    reply = {'ok': True, 'action': 'enter-download', 'control': receipt, 'control_result': 'acknowledged',
             'verified_by': 'uart-echo' if echo is not None else 'usb-serial'}
    if diagnosis is not None:
        reply['diagnosis'] = diagnosis
    return reply


def _save_slot(context, owner, saving, serial):
    """Save the slot after the Go binding and record the outcome on the task.

    A failure never undoes the identity binding; the receipt then reports
    身份已绑定、槽位未保存 and the existing manual save stays available.
    """
    saved = saving['slots'].save_identified_slot(saving['origin'], saving['key'], serial,
                                                 inventory=saving['inventory'])
    record = {key: saved[key] for key in ('state', 'reason', 'revision') if saved.get(key)}
    try:
        owner.control_download('slot-binding', task_id=context.id, actor='web', serial=serial, observation=record)
    except TaskError as error:
        # The Go transaction already completed the task. Its receipt keeps
        # pending-save, which still offers the manual save.
        logging.getLogger(__name__).warning('Task %s could not record its slot save (%s)', context.id, error.status)
    return saved


def _targets(discovery):
    scan = discovery.refresh()
    if not scan['available']:
        raise TaskError(scan.get('reason') or '无法刷新刷机 USB，请核对接线', 503)
    return [target for target in scan['targets'] if target['present']]


def _endpoint(row):
    """Name the USB port the same way a flash target document does.

    The Go owner accepts an evidence endpoint only when it equals the target
    document endpoint, which is the dot-joined ``port_path`` (bus 1 port 2.3
    is ``1.2.3``, not the sysfs ``1-2.3``).
    """
    usb = row.get('usb') if isinstance(row.get('usb'), dict) else {}
    ports = usb.get('port_path')
    if isinstance(ports, (list, tuple)) and len(ports) >= 2:
        return '.'.join(map(str, ports))
    return ''


def _usb_row(row, *, early=False, rejected=''):
    return {'target_id': row.get('target_id', ''), 'target_generation': row.get('target_generation', ''),
            'endpoint': _endpoint(row), 'mode': row.get('mode', ''), 'serial': row.get('serial') or '',
            'appeared_before_ack': early, 'rejected': rejected}


def _wait_for_new_target(discovery, console, before, observer=None, evidence=None, discard=None, observe=None):
    """Wait up to WAIT_SECONDS for the board's own new USB download target.

    Every POLL_SECONDS this scans the USB targets and, with an observer, the
    new output on every collected UART. A target already present in the
    first scan after the acknowledgement may be firmware that was still
    running when the controller acted. It must keep the same enumeration for
    PRE_ACK_SETTLE_SECONDS. If it disappears or re-enumerates first, it failed
    verification: it is recorded as rejected and released under the same rule
    as a controlled download (``discardable``), and the wait continues. Two
    new targets in one scan stop the wait as ambiguous; the identification
    never guesses. ``discard`` receives each rejected (target_id,
    generation) before it joins ``before``, so a batch can tell the Go owner.
    ``observe`` receives every target first seen after the acknowledgement,
    including rejected ones and ones still there at a timeout, so a batch can
    keep them away from its later slots.
    """
    manager, parent = console.manager, console.parent
    # Read the clock once before the loop and once per iteration so a mocked
    # test clock stays a simple sequence.
    deadline = time.monotonic() + WAIT_SECONDS
    seen, early, rejected, first, observed = {}, {}, [], True, set()

    def record(rows):
        if evidence is not None:
            evidence.new_usb(rejected + rows)

    while True:
        console.check()
        now = time.monotonic()
        if observer is not None and evidence is not None:
            evidence.boot_output(observer.poll(manager))
        new = {(row['target_id'], row['target_generation']): row for row in _targets(discovery)
               if (row['target_id'], row['target_generation']) not in before}
        if observe is not None:
            for key in new.keys() - observed:
                observe(key)
                observed.add(key)
        if first:
            early = {key: now for key in new}
            first = False
        for key in [key for key in early if key not in new]:
            if not discardable(_unverified('复位前已枚举的下载设备在复位生效时消失'), deadline):
                break
            rejected.append(_usb_row(seen.get(key, {'target_id': key[0], 'target_generation': key[1]}),
                                     early=True, rejected='vanished-before-reset'))
            if discard is not None:
                discard(key)
            before.add(key)
            del early[key]
        seen.update(new)
        if len(new) > 1:
            record([_usb_row(row, early=key in early) for key, row in new.items()])
            parent.stage('slot-usb-observation-stopped')
            raise TaskError('发现多个新下载设备，未自动关联，请核对 USB 接线', 409)
        if new:
            key, row = next(iter(new.items()))
            if key not in early or now - early[key] >= PRE_ACK_SETTLE_SECONDS:
                record([_usb_row(row, early=key in early)])
                return discovery.get(*key)
        if now >= deadline:
            record([])
            parent.stage('slot-usb-observation-stopped')
            message = '控制器已确认，但未发现新的下载设备，请核对 USB 接线'
            if rejected:
                message += '；复位前已枚举的下载设备在复位生效时消失，已忽略'
            raise TaskError(message, 409)
        parent.cancelled.wait(POLL_SECONDS)
