"""Board link components and their station-side operation handlers."""
from typing import Callable, NamedTuple, TYPE_CHECKING

from . import uart_native
from .session_base import open_ssh_terminal, ssh_address
from .tasks import RegistryUnavailable

if TYPE_CHECKING:
    from .results import ActionResult


class LinkContext(NamedTuple):
    manager: object
    device: object
    snapshot: dict
    actor: str
    flash_book: object


class LinkAdapter(NamedTuple):
    key: str
    label: str
    observe: Callable[[LinkContext], dict]
    tasks: tuple[tuple[str, Callable[..., "ActionResult"]], ...] = ()
    open_session: Callable[..., "ActionResult"] | None = None
    open_transfer: Callable | None = None


def control_capabilities(manager, serial, actor):
    hardware = manager.hardware
    result = hardware.available(serial or '', actor)
    target = getattr(hardware, 'management_targets', {}).get(serial)
    if target is not None:
        management = getattr(manager, 'management_status', {}).get(serial, {})
        if getattr(target, 'provider', None) == 'bmc':
            result['management'] = management if management.get('provider') == 'bmc' else {'provider': 'bmc'}
        supported = management.get('actions', ())
        result['providers'] = {action: provider for action, provider in result['providers'].items()
                               if provider != 'redfish' or action in supported}
        result['actions'] = list(result['providers'])
        if 'routes' in result:
            result['routes'] = {action: route for action, route in result['routes'].items()
                                if action in result['providers']}
    return result


def _usb_link(wiring, operation):
    row = wiring or {}
    state = {'verified': 'connected', 'registered': 'configured',
             'last_verified': 'last_seen', 'ambiguous': 'ambiguous'}.get(row.get('state'), 'unknown')
    link = {'state': state, 'capabilities': [operation] if state == 'connected' else []}
    if row.get('path'):
        link['location'] = row['path']
    return link


def _serial(ctx):
    snapshot = ctx.snapshot
    uart = {'state': 'connected' if snapshot.get('alive') else 'offline' if snapshot.get('last_dev') else 'unknown',
            'capabilities': ['serial'] if snapshot.get('alive') else []}
    path = (snapshot['usb_wiring'].get('serial') or {}).get('path') or snapshot.get('dev')
    if path:
        uart['location'] = path
    return uart


def _adb(ctx):
    return _usb_link(ctx.snapshot['usb_wiring'].get('adb'), 'adb')


def _identity_conflict(ctx, serial):
    manager = ctx.manager
    catalogue = getattr(manager, 'board_registry', None) or getattr(manager, 'store', None)
    try:
        return bool(catalogue and catalogue.has_conflict(serial))
    except RegistryUnavailable:
        ctx.snapshot.update(registry_degraded=True, input_owner=None, operation=None)
        return True


def _fastboot(ctx):
    snapshot = ctx.snapshot
    flash_book = ctx.flash_book
    serial = snapshot['serial']
    fastboot = _usb_link(snapshot['usb_wiring'].get('flash'), 'flash')
    fastboot['configured'] = bool(flash_book and serial in flash_book.boards)
    if flash_book is None or fastboot['state'] == 'ambiguous' or snapshot.get('identity_error'):
        fastboot['capabilities'] = []
    elif fastboot['configured']:
        fastboot['capabilities'] = ['flash'] if flash_book.available(serial, ctx.actor)['supported'] else []
        if fastboot['state'] == 'unknown':
            fastboot['state'] = 'configured'
    if fastboot['capabilities'] and _identity_conflict(ctx, serial):
        fastboot.update(state='ambiguous', capabilities=[])
    return fastboot


def _ssh_session_active(device):
    with device.sessions_lock:
        return any(getattr(session, 'kind', 'ssh') == 'ssh' and not getattr(session, 'closed', True)
                   and getattr(session, 'fd', None) is not None for session in device.ssh_sessions.values())


def _ssh(ctx):
    snapshot = ctx.snapshot
    info = snapshot.get('info') or {}
    address = ssh_address(info)
    if _ssh_session_active(ctx.device):
        state = 'connected'
    elif address and snapshot.get('alive') and info.get('sshd') in ('active', 'running'):
        state = 'observed'
    elif (snapshot.get('ssh_settings') or {}).get('saved'):
        state = 'configured'
    elif address:
        state = 'last_seen'
    else:
        state = 'unknown'
    return {'state': state, 'capabilities': ['ssh'] if state in ('connected', 'observed') else []}


def _control(ctx):
    hardware = control_capabilities(ctx.manager, ctx.snapshot['serial'], ctx.actor)
    actions = hardware['actions'] if hardware['supported'] else []
    management = ctx.snapshot.get('management') or {}
    if management.get('provider') and management.get('reachable'):
        state = 'connected'
    else:
        state = 'configured' if actions else 'unknown'
    link = {'state': state, 'capabilities': ['hardware-' + action for action in actions],
            'providers': sorted(set(hardware['providers'].values()))}
    if actions and hardware.get('routes'):
        link['routes'] = hardware['routes']
    return link


# Listing an idle board must not load the flash, shell or USB executors. Keep
# their imports explicit so packagers can see the exact station dependencies.
def _accepted(task):
    from .results import response
    return response(202, {'ok': True, 'task': task})


def _serial_command(manager, device, payload, actor):
    from .serial_tasks import start
    return _accepted(start(manager, device, payload, actor))


def _adb_command(manager, device, payload, actor):
    from .adb_tasks import start_adb
    return _accepted(start_adb(manager, device, payload, actor))


def _ssh_command(manager, device, payload, actor):
    from .adb_tasks import start_ssh
    return _accepted(start_ssh(manager, device, payload, actor))


def _flash(manager, device, payload, actor):
    from .flash_tasks import FlashActions
    return FlashActions(manager).start(payload, device, actor)


def _preview_flash(manager, device, payload, actor):
    from .flash_tasks import FlashActions
    return FlashActions(manager).plan(payload, device, actor)


def _ram_boot(manager, _device, payload, actor):
    from .flash_tasks import FlashActions
    from .ramboot_tasks import start
    return start(FlashActions(manager), payload, actor)


def _nor_backup(manager, device, payload, actor):
    from .flash_tasks import FlashActions
    return FlashActions(manager).backup(payload, device, actor)


def _open_adb(manager, device, payload, actor, **options):
    from .adb_session import open_terminal
    return open_terminal(manager, device, payload, actor, **options)


def _serial_transfer(*args):
    from .transfer_tasks import TransferPort
    return TransferPort(*args)


def _adb_transfer(*args):
    from .transfer_tasks import CommandTransferPort
    return CommandTransferPort(*args, channel='adb')


def _ssh_transfer(*args):
    from .transfer_tasks import CommandTransferPort
    return CommandTransferPort(*args, channel='ssh')


class LinkRegistry:
    """Resolve trusted station components once, before serving requests."""
    def __init__(self, adapters):
        self.adapters = tuple(adapters)
        self.tasks = {}
        self.sessions = {}
        self.transfers = {}
        keys = set()
        for adapter in self.adapters:
            if adapter.key in keys:
                raise ValueError(f'duplicate board link: {adapter.key}')
            keys.add(adapter.key)
            for name, handler in adapter.tasks:
                if name in self.tasks:
                    raise ValueError(f'duplicate board link task: {name}')
                self.tasks[name] = handler
            if adapter.open_session:
                self.sessions[adapter.key + '-connect'] = adapter.open_session
            if adapter.open_transfer:
                self.transfers[adapter.key] = adapter.open_transfer


# A connection grant is tied to this serial attachment. Board adapters always
# require board scope, even when a new transport can supply a serial terminal.
SERIAL_ATTACHMENT = LinkAdapter('serial', '串口', _serial, (('serial-command', _serial_command),),
                                open_transfer=_serial_transfer)
BOARD_LINK_ADAPTERS = LinkRegistry((
    SERIAL_ATTACHMENT,
    LinkAdapter('adb', 'ADB', _adb, (('adb-command', _adb_command),), _open_adb, _adb_transfer),
    LinkAdapter('fastboot', 'Fastboot', _fastboot,
                (('flash-preview', _preview_flash), ('flash', _flash),
                 ('ram-boot', _ram_boot), ('nor-backup', _nor_backup))),
    LinkAdapter('ssh', 'SSH', _ssh, (('ssh-command', _ssh_command),), open_ssh_terminal, _ssh_transfer),
    LinkAdapter('control', '板卡控制', _control),
))


def task_handler(kind):
    return BOARD_LINK_ADAPTERS.tasks.get(kind)


def session_opener(action):
    return BOARD_LINK_ADAPTERS.sessions.get(action)


def file_transfer_port(channel):
    return BOARD_LINK_ADAPTERS.transfers.get(channel) if isinstance(channel, str) else None


def _python_links(ctx, serial_only):
    adapters = (SERIAL_ATTACHMENT,) if serial_only else BOARD_LINK_ADAPTERS.adapters
    return {adapter.key: {**adapter.observe(ctx), 'label': adapter.label} for adapter in adapters}


def _link_evidence(ctx, serial_only):
    snapshot, flash_book = ctx.snapshot, ctx.flash_book
    wiring = snapshot['usb_wiring']
    evidence = {'serial_only': serial_only, 'uart_alive': bool(snapshot.get('alive')),
                'uart_known': bool(snapshot.get('last_dev')),
                'uart_location': (wiring.get('serial') or {}).get('path') or snapshot.get('dev') or ''}
    if serial_only:
        return evidence

    serial = snapshot['serial']
    adb, flash = wiring.get('adb') or {}, wiring.get('flash') or {}
    flash_state = flash.get('state') or ''
    flash_configured = bool(flash_book and serial in flash_book.boards)
    identity_error = bool(snapshot.get('identity_error'))
    can_inspect_flash = flash_book is not None and not identity_error and flash_state != 'ambiguous'
    flash_supported = bool(can_inspect_flash and flash_configured and flash_book.available(serial, ctx.actor)['supported'])
    check_conflict = can_inspect_flash and (flash_supported or (not flash_configured and flash_state == 'verified'))
    info, management = snapshot.get('info') or {}, snapshot.get('management') or {}
    control = control_capabilities(ctx.manager, serial, ctx.actor)
    evidence.update(adb_state=adb.get('state') or '', adb_location=adb.get('path') or '',
                    flash_state=flash_state, flash_location=flash.get('path') or '',
                    flash_available=flash_book is not None, flash_configured=flash_configured,
                    flash_supported=flash_supported, identity_error=identity_error,
                    identity_conflict=check_conflict and _identity_conflict(ctx, serial),
                    ssh_active=_ssh_session_active(ctx.device), ssh_address=bool(ssh_address(info)),
                    ssh_service=info.get('sshd') in ('active', 'running'),
                    ssh_saved=bool((snapshot.get('ssh_settings') or {}).get('saved')),
                    control_actions=control['actions'] if control['supported'] else [],
                    control_providers=list(control['providers'].values()),
                    control_routes=control.get('routes', {}),
                    management_reached=bool(management.get('provider') and management.get('reachable')))
    return evidence


def board_links_many(manager, devices_and_snapshots, actor, flash_book, *, connection_only=False):
    """Project a scoped response from one batch of existing observations."""
    contexts = [(LinkContext(manager, device, snapshot, actor, flash_book),
                 bool(connection_only or not snapshot.get('serial'))) for device, snapshot in devices_and_snapshots]
    binary = uart_native.station_gateway()
    if binary is None:
        return [_python_links(ctx, serial_only) for ctx, serial_only in contexts]
    return uart_native.link_snapshots(binary, [_link_evidence(ctx, serial_only) for ctx, serial_only in contexts])


def board_links(manager, device, snapshot, actor, flash_book, *, connection_only=False):
    return board_links_many(manager, [(device, snapshot)], actor, flash_book, connection_only=connection_only)[0]
