"""One-click download of a bound board that has no serial console.

The board is selected by its bound serial in the main page. When a live
serial console exists the page keeps the existing controlled download, which
proves the attachment through that console. Otherwise this module starts the
Go owner's USB-only controlled download: the controller resets the bound
board, only a new enumeration on the board's verified USB port is a
candidate, a BootROM candidate is read through its own EEPROM child to load
the RAM loader, and only a loader whose strong serial equals the board is
published.

The known port filters candidates and never proves identity. A board swap
(forgetSwitchUSB) or a rotation removes the last verified serial from that
port, so the entry refuses before any controller command instead of guessing.
"""
from dataclasses import dataclass
import logging
import time

from .board_control import record_control_outcome
from .flash_discovery import _encoded, _selector, _valid_usb_port
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint
from .flash_store import validate_request
from .native_control_download import VERIFY_SECONDS, discardable
from .native_flash_identity import EEPROMTask
from .native_flash_probe import _evidence
from .request_client import request_client_id, valid_client_id
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError

TASK_KIND = 'hardware-enter-download'
USB_ONLY_UNAVAILABLE = '当前工位后端不支持只有 USB 的下载'
USB_DOWNLOAD_DENIED = '只有主访问身份可以一键进入下载模式'
REQUEST_FIELDS = frozenset(('serial', 'request_id', 'client_id', 'actor'))

log = logging.getLogger(__name__)


def available(tasks):
    """Only the Go registry owner admits a USB-only download.

    The owner must also advertise ``usb_only_download`` in its ready reply:
    an older owner decodes the registry request strictly and rejects the
    ``usb_only`` field after the collector already accepted the request.
    Checking the flag here refuses with 409 before any controller command.
    """
    owner = getattr(tasks, 'registry_owner', None)
    ready = getattr(owner, 'ready', None)
    return (getattr(owner, 'supports_board', False) is True and callable(getattr(owner, 'control_download', None))
            and isinstance(ready, dict) and ready.get('usb_only_download') is True)


def reader_request(parent):
    """The deterministic request ID of the EEPROM child; Go recomputes it."""
    return 'usb-download-eeprom-' + parent


@dataclass
class _CommandTarget:
    """The few attributes a controller command may read without a console.

    SerialControllerAction and the Home Assistant slot action only use the
    manager. A configured helper that interpolates {device} or {port} names
    the missing serial console and refuses to expand.
    """
    manager: object
    serial: str
    dev: str = ''
    by_path: str = ''


def resolve(manager, payload):
    """Decide how this board can enter download mode, and start USB-only.

    Returns ``{'status', 'payload'}``. A live console keeps the existing
    controlled download, so no task is started and nothing is reset here.
    """
    if set(payload) - REQUEST_FIELDS or payload.get('actor', 'web') != 'web':
        raise TaskError('USB 下载请求无效', 403 if payload.get('actor', 'web') != 'web' else 400)
    serial = payload.get('serial')
    if not isinstance(serial, str) or not serial or len(serial.encode()) > 100:
        raise TaskError('请选择一块已绑定的板卡')
    client = request_client_id(payload)
    if not valid_client_id(client):
        raise TaskError('USB 下载请求需要客户端编号')
    request_id = payload.get('request_id')
    if not isinstance(request_id, str):
        raise TaskError('USB 下载请求需要请求编号')
    tasks = manager.tasks
    if not available(tasks):
        raise TaskError(USB_ONLY_UNAVAILABLE, 409)
    if manager.board_registry.get(serial) is None:
        raise TaskError('这块板卡还没有登记，请先识别板卡', 404)
    if manager.board_registry.has_conflict(serial):
        raise TaskError('这块板卡的序列号与其他板卡冲突，请先核对身份', 409)
    if console_online(manager, serial):
        return {'status': 200, 'payload': {'ok': True, 'available': True, 'mode': 'console', 'serial': serial}}
    endpoint, port = known_port(manager, serial)
    command = controller_command(manager, serial)
    controller_ready(manager, serial, command)
    digest = tasks.store.request_digest({'kind': TASK_KIND, 'serial': serial, 'resolve_flash_target': True,
                                         'download_usb_only': True})
    validate_request(request_id, digest)
    original = tasks.registry_owner.match_board_request('web', request_id, digest, kind=TASK_KIND)
    if original:
        return {'status': 202, 'payload': {'ok': True, 'available': True, 'mode': 'usb-only',
                                           'task': tasks.store.get(original)}}
    # The Go owner decodes ``ports`` as one port path per selector ([][]int),
    # the same shape the console-backed controlled download prepares.
    download = USBOnlyDownload(manager, serial, [port], endpoint, client)
    task = tasks.start_board(TASK_KIND, 'web', client, serial, download.run, request_id=request_id,
                             input_digest=digest, connection_id='', offline=False, tracks_outcome=True,
                             resolve_flash_target=True, download_usb_only=True)
    return {'status': 202, 'payload': {'ok': True, 'available': True, 'mode': 'usb-only', 'task': task}}


def console_online(manager, serial):
    """A live serial console means the stronger controlled download applies.

    The page marks a row as live from ``/api/devices`` ``alive``, which is
    ``fd is not None and present``. A device that is present while its reader
    is still being reopened has no console to prove the attachment, so the
    reply must not send the page into the controlled download it cannot open.
    """
    board = getattr(manager, 'boards', {}).get(serial)
    device = board.connection if board is not None else None
    return bool(device is not None and device.present and device.fd is not None
                and not device.stop.is_set())


def known_port(manager, serial):
    """Ask the registry for a route after committing the current USB scan."""
    owner = manager.tasks.registry_owner
    native = getattr(owner, 'ready', {}).get('download_ports') is True
    try:
        if native:
            scan = _download_scan(manager)
            ports = owner.flash_observation('download-ports', board_serial=serial, live_scan=bool(scan.get('available')))
        else:
            ports = _legacy_download_ports(manager, serial)
    except RegistryUnavailable:
        raise
    except TaskError:
        raise TaskError('当前无法读取已核实的刷机 USB 口，请稍后重试', 409) from None
    if not ports:
        raise TaskError(missing_port_hint(manager.hardware, serial), 409, code='usb-download-no-known-port')
    if len(ports) > 1:
        raise TaskError('这块板卡记录了多个已核实的刷机 USB 口，请先核对并清理接线', 409,
                        code='usb-download-multiple-ports')
    return '.'.join(map(str, ports[0])), ports[0]


def _download_scan(manager):
    try:
        from .flash_tasks import _discovery
        return _discovery(manager).refresh()
    except RegistryUnavailable:
        raise
    except TaskError:
        return {'available': False}


def _legacy_download_ports(manager, serial):
    """Compatibility with a collector paired with a pre-download-ports owner."""
    rows = manager.tasks.registry_owner.flash_observation('presence')

    def port_of(endpoint):
        # flash_targets stores the selector's port path joined with dots.
        if not isinstance(endpoint, str) or not endpoint or len(endpoint) > 65:
            return None
        if set(endpoint) - set('0123456789.'):
            return None
        port = [int(part) for part in endpoint.split('.') if part.isdigit()]
        return port if '.' in endpoint and _valid_usb_port(port) else None

    mine, other = {}, set()

    def collect(board, endpoint):
        port = port_of(endpoint)
        if port is None:
            return
        if board == serial:
            mine[endpoint] = port
        elif board:
            # Another board was verified on this port after a switch or a
            # rotation. The port is not this board's known port.
            other.add(endpoint)

    for row in rows or ():
        collect(row.get('serial') or '', (row.get('document') or {}).get('endpoint'))
    scan = _download_scan(manager)
    if scan.get('available'):
        for target in scan.get('targets') or ():
            usb = target.get('usb') or {}
            path = usb.get('port_path')
            if not target.get('present') or not isinstance(path, list):
                continue
            board = target.get('serial') or ''
            if not board and target.get('last_verified_serial') == serial:
                board = serial
            collect(board, '.'.join(str(hop) for hop in path))
    return [mine[endpoint] for endpoint in mine if endpoint not in other]


def missing_port_hint(hardware, serial):
    """Explain the saved route without resolving or issuing a controller command."""
    from .ha_slots import active_slot_for_serial

    reason = '这块板卡还没有已核实的刷机 USB 口。请先接上日志串口。'
    route = getattr(hardware, 'serial_controller_routes', {}).get(serial)
    if route is not None:
        return (reason + f'ESPHome 槽位 {route.slot}：在设备列表选择这块板的待识别串口，'
                '点击“绑定控制槽位”，在“USB 串口接线”中选择控制器和槽位，再点击“进入下载模式并识别”。')
    connections = getattr(hardware, 'document', {}).get('home_assistant', {})
    network = active_slot_for_serial(connections, serial)
    if network:
        return reason + f'Home Assistant 槽位 {network[1].split("/")[1]}：请在“管理接线”中用“批量识别”核对这个槽位。'
    return reason


def controller_command(manager, serial):
    try:
        return manager.hardware.command(serial, 'enter-download', 'web')
    except TaskError:
        raise TaskError('这块板卡没有配置进入下载模式的控制器', 409) from None


def controller_ready(manager, serial, command):
    """Refuse a command that needs a console or an absent serial controller."""
    from .esphome_control import SerialControllerAction, SerialUnavailable
    if manager.hardware.wiring(serial) is None:
        raise TaskError('这块板卡还没有绑定槽位控制器，无法一键进入下载模式', 409)
    target = _CommandTarget(manager, serial)
    try:
        bound = command.bind(target)
    except TaskError:
        raise TaskError('这块板卡的进入下载命令需要在线串口，无法只靠 USB 使用', 409) from None
    if isinstance(command, SerialControllerAction) and command.fallback is None:
        try:
            bound.matching_device()
        except SerialUnavailable:
            raise TaskError('串口控制器未连接，请检查控制器 USB 接线', 409) from None


class USBOnlyDownload:
    """Drive one USB-only controlled download from prepare to publish."""

    def __init__(self, manager, serial, ports, endpoint, client):
        self.manager, self.serial = manager, serial
        self.owner = manager.tasks.registry_owner
        self.discovery = None
        self.ports, self.endpoint, self.client = ports, endpoint, client
        self.context = None
        self.usb_observation = ''

    def call(self, action, **parameters):
        return self.owner.control_download(action, task_id=self.context.id, actor='web', **parameters)

    def scan(self):
        result = self.discovery.refresh()
        if not result['available']:
            error = TaskError(result.get('reason') or 'USB discovery is unavailable', 503)
            error.cleanup_confirmed = False
            raise error

    def receipt(self):
        """The controller receipt and its bound command, without a console."""
        command = self.manager.hardware.command(self.serial, 'enter-download', 'web')
        bound = command.bind(_CommandTarget(self.manager, self.serial))
        receipt = {'provider': command.provider, 'observation': 'not-checked'}
        if command.provider == 'serial-relay':
            receipt.update(unit=command.unit, slot=command.slot)
        if command.provider == 'external':
            receipt.update(driver=command.driver.id, slot=command.slot)
        if command.provider == 'esphome-board':
            receipt.update(controller=command.controller_identity, slot=command.slot)
        wiring = self.manager.hardware.wiring(self.serial)
        if wiring and command.provider == 'home-assistant':
            receipt.update(controller=wiring['name'], slot=wiring['number'])
        return receipt, command, bound

    def run(self, context):
        from .flash_tasks import _discovery

        self.context = context
        self.discovery = _discovery(self.manager)
        context.stage('preparing-board-controller')
        try:
            context.check()
            # Go records the known port and the baseline before the command.
            self.call('prepare', serial=self.serial, connection_id='', ports=self.ports, usb_only=True)
            receipt, command, bound = self.receipt()
            context.store.update(context.id, result={'control': receipt})

            def outcome(value):
                if value == 'written':
                    receipt['serial_written'] = True
                    context.store.update(context.id, result={'control': receipt, 'control_result': 'written'})
                    return
                if value == 'issued':
                    context.check()
                record_control_outcome(context, value, receipt)

            def transport(name):
                receipt['transport'] = name
                context.store.update(context.id, result={'control': receipt})

            progress = {}
            if command.provider == 'external':
                progress['progress'] = lambda done, total: context.progress(done, total, 'sending-board-control')
            elif command.provider == 'esphome-board':
                progress.update(actor='web', transport=transport)

            def cleanup_failed():
                # There is no console lease to release here, but a controller
                # that did not confirm its own cleanup must keep the board
                # hold: the ordinary controlled download retains it too.
                context.retain_cleanup_failure(self.serial)

            context.stage('sending-board-control')
            result = bound.run(context.check, cleanup_failed, outcome, **progress)
            if command.provider == 'external' and result.get('driver_receipt_id'):
                receipt['driver_receipt_id'] = result['driver_receipt_id']
                context.store.update(context.id, result={'control': receipt, 'control_result': 'acknowledged'})
            if not receipt.get('acknowledged'):
                raise TaskError('未收到控制器的下载模式确认，请核对控制器和板卡状态', 502)
            context.stage('checking-usb-identity')
            self.verify(context)
            # The receipt must keep the ordinary controlled-download shape: Go
            # decodes it strictly, and Go itself records usb_only and
            # known_port on the task result during prepare.
            return dict(result, ok=True, action='enter-download', control=receipt,
                        control_result='acknowledged')
        except RegistryUnavailable:
            raise
        except (TaskError, TaskCancelled, RegistryOutcomeUnknown) as error:
            self.stop(getattr(error, 'cleanup_confirmed', True))
            raise
        except Exception as error:
            self.stop(getattr(error, 'cleanup_confirmed', True))
            raise

    def stop(self, confirmed=True):
        """Release a reserved candidate and keep the failure outcome honest."""
        if self.context is None or not confirmed:
            return
        try:
            if self.usb_observation:
                self.call('stopped', usb_observation=self.usb_observation)
            else:
                self.call('stopped')
        except (RegistryUnavailable, TaskCancelled):
            raise
        except TaskError as error:
            # The task may already be terminal, or the registry may have
            # refused the stop; the worker still reports the original error.
            log.info('Task %s could not record its download stop (%s)', self.context.id, error.status)

    def verify(self, context):
        deadline = time.monotonic() + VERIFY_SECONDS
        loader_read = False
        while True:
            context.check()
            self.scan()
            expired = time.monotonic() >= deadline
            choice = self.call('candidate', allow_uart=False)
            row = choice['target']
            if row is None:
                if expired:
                    if not loader_read:
                        self.usb_observation = 'no-matching-download-device'
                    raise TaskError('控制器已确认，但已知 USB 口没有出现新的下载设备', 409)
                context.cancelled.wait(.25)
                continue
            selected = row['document']['device']
            if row['document'].get('mode') != 'loader':
                # BootROM cannot publish. Load the RAM loader through its own
                # EEPROM child, then wait for the loader's new enumeration.
                if loader_read:
                    raise TaskError('RAM 加载器没有重新枚举，板卡仍停在 BootROM', 409)
                context.check()
                self.call('discard-candidate', target_id=row['id'], generation=row['generation'])
                serial = self.read_loader(context, row, selected)
                if serial != self.serial:
                    raise TaskError('USB 读到的板载序列号与目标板卡不一致，请核对接线', 409)
                loader_read = True
                deadline = time.monotonic() + VERIFY_SECONDS
                context.cancelled.wait(.25)
                continue
            try:
                observation, strong = _evidence(self.discovery, row, selected, context.check,
                                                controlled_serial=self.serial)
            except TaskError as error:
                if not discardable(error, deadline):
                    raise
                # Firmware still running when the controller acted can
                # enumerate before the reset. Release only that enumeration.
                context.check()
                self.call('discard-candidate', target_id=row['id'], generation=row['generation'])
                context.cancelled.wait(.25)
                continue
            if not strong:
                raise TaskError('下载设备没有返回与目标板卡一致的强序列号', 409)
            context.check()
            self.scan()
            context.check()
            self.call('publish', target_id=row['id'], generation=row['generation'], selector=_encoded(selected),
                      observation=observation, strong_serial=True)
            context.stage('board-usb-identity-verified', done=1, total=1)
            return

    def read_loader(self, context, row, selected):
        """Read the board's EEPROM through the parent's discarded candidate."""
        context.stage('reading-board-serial')
        binding = FlashBinding('', 1, '', {}, BoardControl(), SerialEndpoint('none'), 'auto-' + row['id'],
                               self.discovery.argv, _selector(selected), target_id=row['id'],
                               target_generation=row['generation'])
        read = EEPROMTask(self.discovery, binding, 'web', expected_serial=self.serial)
        digest = self.manager.tasks.store.request_digest(
            {'parent': context.id, 'target': row['id'], 'generation': row['generation']})
        read.call('accept', client_id=self.client, target_id=row['id'], generation=row['generation'],
                  selector=_encoded(binding.device), request_id=reader_request(context.id),
                  input_digest=digest, parent_task_id=context.id)
        read.run(context)
        reader = self.manager.tasks.store.get(read.task_id)
        result = reader.get('result') or {}
        serial = result.get('serial') if isinstance(result.get('serial'), str) else ''
        if reader['state'] != 'completed' or result.get('target_generation') != read.generation:
            raise TaskError(reader.get('error') or '未能读取下载加载器的板载序列号', 409)
        return serial
