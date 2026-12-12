"""Explicit host-command hardware adapters; never discover or guess a target."""
from contextlib import nullcontext
from dataclasses import dataclass
import json
import os
import signal
import string
import subprocess
import sys
import time

from .api_contract import BOARD_POWER_ACTIONS
from .ha_slots import active_slot_for_serial, add_slots
from .profiles import _unique_object
from .external_control import validate_external_routes
from .serial_relay import reserved_ports, validate_routes
from .tasks import TaskError, TaskCancelled
from .transactions import transactions_for, TransactionError
from .usb_topology import usb_device
from .board_control import ControlAction, bmc_control, control_actions
from .esphome_control import PowerKeyBusy, SerialControllerAction

ACTIONS = BOARD_POWER_ACTIONS + ('flash',)


def host_adapter():
    return 'windows-job-object' if os.name == 'nt' else 'linux-process-group'


class PosixProcess:
    def __init__(self, argv, *, rpc=False):
        channel = subprocess.PIPE if rpc else subprocess.DEVNULL
        self.process = subprocess.Popen(argv, stdin=channel, stdout=channel,
                                        stderr=subprocess.DEVNULL, start_new_session=True, close_fds=True)
        self.stdin, self.stdout = self.process.stdin, self.process.stdout

    def poll(self):
        return self.process.poll()

    @property
    def returncode(self):
        return self.process.returncode

    def close(self):
        try:
            os.killpg(self.process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        deadline = time.monotonic() + 3
        try:
            self.process.wait(timeout=3)
        except subprocess.TimeoutExpired as error:
            raise OSError('POSIX helper root process did not stop') from error
        while self._group_running():
            if time.monotonic() >= deadline:
                raise OSError('POSIX helper process group did not stop')
            time.sleep(0.01)

    def _group_running(self):
        """Prove the owned group has no live members before releasing UART."""
        try:
            os.killpg(self.process.pid, 0)
        except ProcessLookupError:
            return False
        if not sys.platform.startswith('linux'):
            return True
        # Orphan zombies can keep a group ID present until their parent reaps
        # them. Check threads below before treating them as exited. Fields after (comm) are
        # state, ppid, pgrp; comm itself can contain spaces and parentheses.
        found = False
        with os.scandir('/proc') as entries:
            for entry in entries:
                if not entry.name.isdigit():
                    continue
                try:
                    with open(os.path.join(entry.path, 'stat'), encoding='utf-8', errors='replace') as source:
                        fields = source.read().rpartition(')')[2].split()
                except (FileNotFoundError, ProcessLookupError):
                    continue
                try:
                    group = int(fields[2])
                    state = fields[0]
                except (ValueError, IndexError) as error:
                    raise OSError('Unable to verify helper process group') from error
                if group == self.process.pid:
                    found = True
                    if state not in ('Z', 'X'):
                        return True
                    # A zombie thread-group leader can still have live threads
                    # (for example after pthread_exit); those may hold UART fds.
                    try:
                        with os.scandir(os.path.join(entry.path, 'task')) as threads:
                            for thread in threads:
                                try:
                                    with open(os.path.join(thread.path, 'stat'), encoding='utf-8', errors='replace') as source:
                                        thread_state = source.read().rpartition(')')[2].split()[0]
                                except (FileNotFoundError, ProcessLookupError):
                                    continue
                                if thread_state not in ('Z', 'X'):
                                    return True
                    except (FileNotFoundError, ProcessLookupError):
                        pass
        # An existing but invisible group is not proof of completed cleanup.
        return not found


def helper_process(argv, *, rpc=False):
    if os.name == 'nt':
        from .process_windows import WindowsProcess
        return WindowsProcess(argv, capture_stdout=rpc, pipe_stdin=rpc)
    if os.name == 'posix':
        return PosixProcess(argv, rpc=rpc)
    raise TaskError('unsupported helper process platform', 503)


@dataclass(frozen=True)
class HardwareCommand:
    argv: tuple
    timeout: int = 60
    allow_agent: bool = False
    exclusive_serial: bool = False
    provider = 'command'

    def __post_init__(self):
        if (not isinstance(self.argv, tuple) or not 1 <= len(self.argv) <= 64
                or any(not isinstance(arg, str) or len(arg.encode()) > 4096 or '\x00' in arg for arg in self.argv)
                or not os.path.isabs(self.argv[0])):
            raise ValueError('hardware argv requires an absolute executable and bounded string arguments')
        if type(self.timeout) is not int or not 1 <= self.timeout <= 3600:
            raise ValueError('hardware timeout must be an integer between 1 and 3600 seconds')
        if type(self.exclusive_serial) is not bool:
            raise ValueError('hardware exclusive_serial must be boolean')
        if type(self.allow_agent) is not bool:
            raise ValueError('hardware allow_agent must be boolean')
        for index, arg in enumerate(self.argv):
            for _, field, spec, conversion in string.Formatter().parse(arg):
                if field is not None and (index == 0 or field not in ('serial', 'device', 'port') or spec or conversion):
                    raise ValueError('hardware placeholders may only be serial, device or port arguments')

    def expand(self, device):
        for arg in self.argv:
            for _, field, _, _ in string.Formatter().parse(arg):
                if field in ('device', 'port') and not getattr(device, 'dev' if field == 'device' else 'by_path'):
                    raise TaskError('configured helper requires a current serial attachment', 409)
        return [arg.format(serial=device.serial, device=device.dev, port=device.by_path) for arg in self.argv]

    def bind(self, device):
        return BoundCommand(self, self.expand(device))


@dataclass(frozen=True)
class BoundCommand:
    command: HardwareCommand
    argv: list

    def run(self, check, cleanup_failed=None, outcome=None):
        return run_command(self.argv, self.command.timeout, check, cleanup_failed, outcome)


class HardwareBook:
    def __init__(self, document=None):
        document = {} if document is None else document
        if not isinstance(document, dict) or set(document) - {'boards', 'home_assistant', 'board_tests'} or not isinstance(document.get('boards', {}), dict):
            raise ValueError('hardware configuration requires a boards object')
        self.document = document
        self.boards: dict[str, dict[str, ControlAction]] = {}
        self.relay_routes = {}
        self.external_routes = {}
        self.serial_controller_routes = {}
        self.management_targets = {}
        bmc_routes = {}
        managed_ids, managed_paths, managed_processor_serials = set(), set(), set()
        for serial, actions in document.get('boards', {}).items():
            if not isinstance(serial, str) or not serial or len(serial.encode()) > 100:
                raise ValueError('invalid hardware board serial')
            if not isinstance(actions, dict) or set(actions) - (set(ACTIONS) | {'control'}):
                raise ValueError('invalid hardware action')
            self.boards[serial] = {}
            if 'control' in actions:
                control = actions['control']
                if isinstance(control, dict) and control.get('provider') == 'bmc':
                    commands, target = bmc_control(control, serial)
                    endpoint = (target.origin.lower(), target.module_index)
                    if endpoint in bmc_routes and (target.expected_serial or bmc_routes[endpoint]):
                        raise ValueError('duplicate observation-only BMC module mapping')
                    bmc_routes[endpoint] = bool(target.expected_serial)
                    self.boards[serial].update(commands)
                    self.management_targets[serial] = target
                elif isinstance(control, dict) and control.get('provider') == 'esphome-board':
                    from .esphome_control import actions as controller_actions
                    self.boards[serial].update(controller_actions(control))
                    route = self.boards[serial]['reset']
                    if any(other.controller_identity == route.controller_identity and other.slot == route.slot
                           for other in self.serial_controller_routes.values()):
                        raise ValueError('串口控制器槽位已绑定其他板卡')
                    self.serial_controller_routes[serial] = route
                else:
                    self.boards[serial].update(control_actions(control))
                provider = next(iter(self.boards[serial].values()), None)
                if provider is not None and provider.provider == 'serial-relay':
                    self.relay_routes[serial] = provider
                if provider is not None and provider.provider == 'external':
                    self.external_routes[serial] = provider
                if provider is not None and provider.provider == 'redfish':
                    target = provider.target
                    endpoint = (target.origin.lower(), target.system_id)
                    if target.resource_id in managed_ids or endpoint in managed_paths:
                        raise ValueError('duplicate Redfish system mapping')
                    if target.processor_id:
                        asset = target.processor_serial_number.lower()
                        if asset in managed_processor_serials:
                            raise ValueError('duplicate Redfish processor asset serial')
                        managed_processor_serials.add(asset)
                    managed_ids.add(target.resource_id)
                    managed_paths.add(endpoint)
                    self.management_targets[serial] = target
            for action, values in actions.items():
                if action == 'control':
                    continue
                if action in self.boards[serial]:
                    raise ValueError('duplicate board control action')
                if (not isinstance(values, dict) or set(values) - {'argv', 'timeout', 'allow_agent', 'exclusive_serial'}
                        or not isinstance(values.get('argv'), list)):
                    raise ValueError('invalid hardware command configuration')
                self.boards[serial][action] = HardwareCommand(tuple(values['argv']), values.get('timeout', 60),
                                                            values.get('allow_agent', False),
                                                            values.get('exclusive_serial', False))

        validate_routes(self.relay_routes)
        validate_external_routes(self.external_routes, self.relay_routes)
        add_slots(self.boards, document.get('home_assistant', {}))
        for serial, target in self.management_targets.items():
            if getattr(target, 'expected_serial', '') and self.boards[serial]:
                raise ValueError('observation-only BMC board cannot have configured control actions')
        from .board_cases import config
        self.board_tests = config(document.get('board_tests', {}))

    def control_ports(self):
        return reserved_ports(self.relay_routes) | reserved_ports(self.external_routes)

    @classmethod
    def from_env(cls):
        path = os.environ.get('DECKLAB_HARDWARE')
        if not path:
            return cls()
        with open(path, 'rb') as source:
            raw = source.read(512 * 1024 + 1)
        if len(raw) > 512 * 1024:
            raise ValueError('hardware configuration exceeds 512 KiB')
        return cls(json.loads(raw.decode('utf-8-sig'), object_pairs_hook=_unique_object))

    def command(self, serial, action, actor):
        command = self.boards.get(serial, {}).get(action)
        if command is None:
            raise TaskError('hardware action is not configured for this board', 404)
        if actor != 'web' and not command.allow_agent:
            raise TaskError('this hardware action is not enabled for agents', 403)
        if os.name not in ('posix', 'nt'):
            raise TaskError('unsupported helper process platform', 503)
        return command

    def wiring(self, serial):
        if serial in self.serial_controller_routes:
            from hashlib import sha256
            controller = self.serial_controller_routes[serial]
            binding = self.document['boards'][serial]['control']
            network = active_slot_for_serial(self.document.get('home_assistant', {}), serial)
            if network is not None:
                binding = [binding, network]
            binding = json.dumps(binding, sort_keys=True).encode()
            return {'name': 'USB 串口控制器', 'number': controller.slot, 'revision': sha256(binding).hexdigest()}
        for url, cfg in self.document.get('home_assistant', {}).items():
            for key, row in cfg['slots'].items():
                if row['serial'] == serial:
                    from hashlib import sha256
                    binding = json.dumps([url, key, row], sort_keys=True).encode()
                    return {'name': row['name'], 'number': int(key.split('/')[1]),
                            'revision': sha256(binding).hexdigest()}
        return None

    def available(self, serial, actor):
        providers, routes = {}, {}
        for action, command in self.boards.get(serial, {}).items():
            if actor != 'web' and not command.allow_agent:
                continue
            providers[action] = command.provider
            routes[action] = [command.provider]
            if isinstance(command, SerialControllerAction):
                fallback = command.fallback_for(actor)
                if fallback is not None:
                    routes[action].append(fallback.provider)
        return {'actions': list(providers), 'supported': os.name in ('posix', 'nt'),
                'adapter': host_adapter(), 'providers': providers, 'routes': routes}


def run_command(argv, timeout, check, cleanup_failed=None, outcome=None):
    """Bound execution and terminate the whole owned group, including descendants."""
    check()
    started = time.monotonic()
    if outcome is not None:
        outcome('issued')
    process = helper_process(argv)
    try:
        while process.poll() is None:
            check()
            if time.monotonic() - started >= timeout:
                raise TaskError('hardware helper timed out; operation may be partial', 504)
            time.sleep(0.05)
        check()
        if process.returncode:
            raise TaskError('hardware helper exited with status %s; operation may be partial' % process.returncode, 502)
        if outcome is not None:
            # Exit zero acknowledges only the configured helper's completion;
            # it cannot establish board startup or content verification.
            outcome('acknowledged')
        return {'exit_code': process.returncode, 'duration_ms': round((time.monotonic() - started) * 1000)}
    finally:
        try:
            process.close()
        except BaseException:
            if cleanup_failed is not None:
                cleanup_failed()
            raise


class HardwareOperation:
    def __init__(self, manager, device, action, actor, client_id, *, resolve_flash_target=False):
        self.manager, self.device, self.action = manager, device, action
        self.actor, self.client_id = actor, client_id
        self.serial, self.connection, self.stop = device.serial or '', device.connection_id, device.stop
        self.was_stopped = self.stop.is_set()
        self.resolve_flash_target = resolve_flash_target
        self.book = manager.hardware
        self.command = self.book.command(self.serial, action, actor)
        self.bound = self.command.bind(device)

    def run(self, context):
        from .board_control import record_control_outcome
        device = self.device
        transactions = transactions_for(device)
        native = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None) is not None
        controlled = None
        if native and self.resolve_flash_target:
            from .native_control_download import ControlledDownload
            controlled = ControlledDownload(self, context)
        receipt = {'provider': self.command.provider, 'observation': 'not-checked'}
        if self.command.provider == 'serial-relay':
            receipt.update(unit=self.command.unit, slot=self.command.slot)
        if self.command.provider == 'external':
            receipt.update(driver=self.command.driver.id, slot=self.command.slot)
        if self.command.provider == 'esphome-board':
            receipt.update(controller=self.command.controller_identity, slot=self.command.slot)
        wiring = self.book.wiring(self.serial)
        if wiring and self.command.provider == 'home-assistant':
            receipt.update(controller=wiring['name'], slot=wiring['number'])
        context.store.update(context.id, result={'control': receipt})
        context.stage('checking-board-control-target')
        lease = None
        context.on_cancel(transactions._wake)
        def check():
            context.check()
            if lease is not None:
                lease.check()
            if (device.connection_id != self.connection or device.stop is not self.stop
                    or (device.serial or '') != self.serial or self.stop.is_set() != self.was_stopped):
                raise TaskError('hardware target connection or identity changed', 409)
            current = self.manager.boards[self.serial].connection
            if current is not None and current is not device and current.present:
                raise TaskError('hardware target has a new connection', 409)
            transactions.check_owner(self.actor, self.client_id)
        def outcome(value):
            if value == 'written':
                receipt['serial_written'] = True
                context.store.update(context.id, result={'control': receipt, 'control_result': 'written'})
                return
            if value == 'issued':
                check()
                if controlled is not None:
                    controlled.recheck_source()
                elif self.resolve_flash_target and ports:
                    if (binding['usb_generation'] is None
                            or usb_device(binding['usb_port']).get('generation') != binding['usb_generation']):
                        raise TaskError('实时 ADB USB 连接在控制器下发前发生变化', 409)
            if native and value == 'acknowledged':
                receipt['acknowledged'] = True
                context.store.update(context.id, outcome=value,
                                     result={'control': receipt, 'control_result': value})
                context.stage('board-controller-acknowledged')
            else:
                record_control_outcome(context, value, receipt)
        def transport(name):
            receipt['transport'] = name
            context.store.update(context.id, result={'control': receipt})
        slots = getattr(self.manager, 'control_slots', None)
        guard = slots.using(self.serial, self.action, self.command, task_id=context.id) if slots else nullcontext()
        with guard, transactions.actor_scope(self.actor, self.client_id), \
                transactions.task_scope(context.cancelled, self.connection, self.stop, task_id=context.id), \
                transactions.begin('hardware-' + self.action, self.command.timeout + (16 if controlled else 1),
                                   require_open=False, exclusive_board=True) as lease:
            check()
            if not native:
                self.manager.store.event(self.serial, self.actor, 'hardware-start', self.action)
            context.stage('preparing-board-controller')
            try:
                if controlled is not None:
                    controlled.prepare(check)
                elif self.resolve_flash_target:
                    from .board_cases import adb_binding
                    from .flash_discovery import download_ports
                    from .flash_tasks import _discovery
                    context.stage('recording-existing-usb-targets')
                    binding = adb_binding(self.manager, device, require_unique=True)
                    ports = download_ports(binding['usb_port'])
                    discovery = _discovery(self.manager)
                    scan = discovery.refresh()
                    if not scan['available']:
                        raise TaskError(scan.get('reason') or 'USB discovery is unavailable', 503)
                    previous = {entry['target_generation'] for entry in scan['targets'] if entry['present']}
                handoff = (self.manager.exclusive_serial(device, check)
                           if self.command.exclusive_serial else nullcontext())
                with handoff as permit:
                    def cleanup_failed():
                        if permit is not None:
                            permit.update(resume=False)
                        context.retain_cleanup_failure(self.serial)
                    progress = {}
                    if self.command.provider == 'external':
                        progress['progress'] = lambda done, total: context.progress(done, total, 'sending-board-control')
                    elif self.command.provider == 'esphome-board':
                        progress.update(actor=self.actor, transport=transport)
                    result = self.bound.run(check, cleanup_failed, outcome, **progress)
                if self.command.provider == 'external' and result.get('driver_receipt_id'):
                    receipt['driver_receipt_id'] = result['driver_receipt_id']
                    context.store.update(context.id, result={'control': receipt, 'control_result': 'acknowledged'})
                check()
                if not native:
                    self.manager.store.event(self.serial, self.actor, 'hardware-complete', self.action)
                context.stage('board-control-finished', done=1, total=1)
                output = dict(result, ok=True, action=self.action, control=receipt)
                if receipt.get('acknowledged'):
                    output['control_result'] = 'acknowledged'
                elif receipt.get('serial_written'):
                    output['control_result'] = 'written'
            except Exception as error:
                if controlled is not None and getattr(error, 'cleanup_confirmed', True) is False:
                    context.retain_cleanup_failure(self.serial)
                if not native:
                    self.manager.store.event(self.serial, self.actor, 'hardware-stopped', self.action)
                    if isinstance(error, PowerKeyBusy):
                        context.mark_outcome('not-issued')
                        raise TaskError(error.message, error.status) from error
                if isinstance(error, TransactionError) and error.code == 'cancelled':
                    raise TaskCancelled('hardware operation cancelled; outcome may be partial') from error
                raise
        if controlled is not None:
            controlled.verify()
        elif self.resolve_flash_target:
            context.stage('checking-usb-identity')
            target = discovery.wait_for_download(self.serial, ports, previous, context,
                actor=self.actor, client_id=self.client_id,
                expected_console_connection=binding['connection_id'] if not ports else None)
            output['serial_evidence'] = target.pop('serial_evidence')
            output['flash_target'] = target
            identity_task = (context.store.get(context.id)['result'] or {}).get('identity_task_id')
            if identity_task:
                output['identity_task_id'] = identity_task
            receipt['observation'] = 'usb-identity-verified'
            context.stage('board-usb-identity-verified', done=1, total=1)
            context.mark_outcome('observed')
        return output
