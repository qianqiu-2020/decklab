"""Prove one new local USB download endpoint for an issued board-control task."""
import sys
import time

from .board_cases import adb_binding
from .board_ownership import ownership_for
from .flash_discovery import _encoded, download_ports
from .native_flash_probe import _evidence
from .tasks import RegistryUnavailable, TaskError
from .usb_topology import usb_device

# Entering download mode usually verifies in about 3.5 s. Firmware that was
# still running when the controller acknowledged the reset, such as SPL during
# DDR training, can enumerate first and delay BootROM, so allow extra time.
VERIFY_SECONDS = 30


def discardable(error, deadline):
    """Whether a candidate that failed verification may be released to wait on.

    Firmware still running when the controller acted can enumerate before the
    reset takes effect. Only such an unverified attachment is released, and
    only while the wait has time left; any other failure stops the wait.
    Slot identification uses the same rule.
    """
    return getattr(error, 'unverified_attachment', False) is True and time.monotonic() < deadline


class ControlledDownload:
    def __init__(self, operation, context):
        from .flash_tasks import _discovery

        self.manager, self.device = operation.manager, operation.device
        self.actor, self.serial, self.connection = operation.actor, operation.serial, operation.connection
        self.context = context
        self.owner = self.manager.tasks.registry_owner
        self.proof = ownership_for(self.manager).proof()
        self.discovery = _discovery(self.manager)
        self.ports = []
        self.adb_port, self.adb_generation = '', None
        self.flash_source = None

    def _call(self, action, **parameters):
        return self.owner.control_download(action, task_id=self.context.id, actor=self.actor, **parameters)

    def _scan(self):
        result = self.discovery.refresh()
        if not result['available']:
            error = TaskError(result.get('reason') or 'USB discovery is unavailable', 503)
            error.cleanup_confirmed = False
            raise error

    def prepare(self, check):
        if (not self.device.present or not self.device.dev or not self.device.by_path
                or getattr(self.device, 'simulated', False) is True or not self.discovery.argv):
            raise TaskError('进入下载模式需要当前已识别的物理串口和 USB 探测器', 409)
        self.context.stage('recording-existing-usb-targets')
        try:
            binding = adb_binding(self.manager, self.device, require_unique=True)
        except RegistryUnavailable:
            raise
        except TaskError:
            # A current UART can still prove a fresh, unique USB connection
            # by echoing the nonce. Never fall back to stored ADB wiring.
            binding = None
        if binding is not None:
            if binding['serial'] != self.serial or binding['connection_id'] != self.connection:
                raise TaskError('板卡的实时 ADB 连接已变化', 409)
            self.adb_port = binding['usb_port']
            self.adb_generation = usb_device(self.adb_port).get('generation')
            if self.adb_generation is not None:
                self.ports = download_ports(self.adb_port)
        if not self.ports:
            self.flash_source = self.verified_flash_source()
            if self.flash_source is not None:
                self.ports = self.flash_source[0]
        if not self.ports and self.device.fd is None:
            raise TaskError('没有可核实的实时 USB 接口或正在采集的串口，未下发控制命令', 409)
        self._scan()
        check()
        self.recheck_source()
        self._call('prepare', serial=self.serial, connection_id=self.connection, proof=self.proof, ports=self.ports)

    def recheck_source(self):
        if self.flash_source is not None:
            if self.verified_flash_source() != self.flash_source:
                raise TaskError('已核实的刷机 USB 连接在控制器下发前发生变化', 409)
        elif self.ports and usb_device(self.adb_port).get('generation') != self.adb_generation:
            raise TaskError('实时 ADB USB 连接在控制器下发前发生变化', 409)

    def verified_flash_source(self):
        target = self.discovery.current_for_board(self.serial)
        if not target:
            return None
        target = self.discovery.public(self.discovery.get(target['target_id'], target['target_generation']))
        if target['serial'] != self.serial or target['mode'] != 'loader':
            return None
        identity, device = target['identity'], target['usb']
        if identity.get('eeprom-serial') != self.serial or identity.get('serialno') != self.serial:
            return None
        attachment = target['target_id'], target['target_generation']
        if sys.platform == 'win32':
            # Fastboot discovery fingerprints the current Windows enumeration.
            # Before switching speeds, BootROM and a USB 2.0 loader use this path.
            return ([device['port_path']], *attachment) if device.get('usb_address') else None
        bus, *ports = device['port_path']
        path = str(bus) + '-' + '.'.join(map(str, ports))
        generation = usb_device(path).get('generation')
        if generation and generation[1:] == tuple(device.get(key) for key in ('usb_address', 'vendor_id', 'product_id')):
            return download_ports(path), generation, *attachment
        return None

    def verify(self):
        def check():
            self.context.check()
            self.owner.flash_probe_checkpoint()

        self.context.stage('checking-usb-identity')
        deadline = time.monotonic() + VERIFY_SECONDS
        usb_observation = ''
        rejected = None
        try:
            while True:
                check()
                self._scan()
                expired = time.monotonic() >= deadline
                allow_uart = self.device.fd is not None and (not self.ports or expired)
                choice = self._call('candidate', proof=self.proof, allow_uart=allow_uart)
                row = choice['target']
                if row is None:
                    if expired:
                        if rejected is not None:
                            raise rejected
                        usb_observation = 'no-matching-download-device'
                        if self.ports and self.adb_port and usb_device(self.adb_port).get('generation') == self.adb_generation:
                            usb_observation = 'original-adb-still-enumerated'
                        raise TaskError('控制请求已发出，但未发现唯一的新下载设备', 409)
                    self.context.cancelled.wait(.25)
                    continue
                selected = row['document']['device']
                try:
                    observation, strong = _evidence(self.discovery, row, selected, check, controlled_serial=self.serial,
                        console_connection=self.connection if choice['require_uart'] else None)
                    break
                except TaskError as error:
                    if not discardable(error, deadline):
                        raise
                    rejected = error
                # Firmware still running when the controller acted can enumerate
                # before the reset takes effect. Release only that enumeration
                # and wait for the board's next one.
                check()
                self._call('discard-candidate', proof=self.proof, target_id=row['id'], generation=row['generation'])
                self.context.cancelled.wait(.25)
            check()
            self._scan()
            check()
            self._call('publish', proof=self.proof, target_id=row['id'], generation=row['generation'],
                       selector=_encoded(selected), observation=observation, strong_serial=strong)
            self.context.stage('board-usb-identity-verified', done=1, total=1)
        except RegistryUnavailable:
            raise
        except Exception as error:
            if getattr(error, 'cleanup_confirmed', True) is True:
                if usb_observation:
                    self._call('stopped', usb_observation=usb_observation)
                else:
                    self._call('stopped')
            raise
