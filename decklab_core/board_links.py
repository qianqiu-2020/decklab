"""Board link components and their station-side operation handlers."""
from typing import Callable, NamedTuple, TYPE_CHECKING

from .session_base import open_ssh_terminal, ssh_address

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


def control_capabilities(manager, serial, actor):
    hardware = manager.hardware
    result = hardware.available(serial or '', actor)
    if serial in getattr(hardware, 'management_targets', {}):
        supported = getattr(manager, 'management_status', {}).get(serial, {}).get('actions', ())
        result['providers'] = {action: provider for action, provider in result['providers'].items()
                               if provider != 'redfish' or action in supported}
        result['actions'] = list(result['providers'])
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
    store = getattr(ctx.manager, 'store', None)
    if fastboot['capabilities'] and store and store.has_conflict(serial):
        fastboot.update(state='ambiguous', capabilities=[])
    return fastboot


def _ssh(ctx):
    snapshot = ctx.snapshot
    info = snapshot.get('info') or {}
    with ctx.device.sessions_lock:
        active = any(getattr(session, 'kind', 'ssh') == 'ssh'
                     and not getattr(session, 'closed', True) and getattr(session, 'fd', None) is not None
                     for session in ctx.device.ssh_sessions.values())
    address = ssh_address(info)
    if active:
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
    return {'state': state, 'capabilities': ['hardware-' + action for action in actions],
            'providers': sorted(set(hardware['providers'].values()))}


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


def _nor_backup(manager, device, payload, actor):
    from .flash_tasks import FlashActions
    return FlashActions(manager).backup(payload, device, actor)


def _open_adb(manager, device, payload, actor, **options):
    from .adb_session import open_terminal
    return open_terminal(manager, device, payload, actor, **options)


class LinkRegistry:
    """Resolve trusted station components once, before serving requests."""
    def __init__(self, adapters):
        self.adapters = tuple(adapters)
        self.tasks = {}
        self.sessions = {}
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


# A connection grant is tied to this serial attachment. Board adapters always
# require board scope, even when a new transport can supply a serial terminal.
SERIAL_ATTACHMENT = LinkAdapter('serial', '串口', _serial, (('serial-command', _serial_command),))
BOARD_LINK_ADAPTERS = LinkRegistry((
    SERIAL_ATTACHMENT,
    LinkAdapter('adb', 'ADB', _adb, (('adb-command', _adb_command),), _open_adb),
    LinkAdapter('fastboot', 'Fastboot', _fastboot, (('flash', _flash), ('nor-backup', _nor_backup))),
    LinkAdapter('ssh', 'SSH', _ssh, (('ssh-command', _ssh_command),), open_ssh_terminal),
    LinkAdapter('control', '板卡控制', _control),
))


def task_handler(kind):
    return BOARD_LINK_ADAPTERS.tasks.get(kind)


def session_opener(action):
    return BOARD_LINK_ADAPTERS.sessions.get(action)


def board_links(manager, device, snapshot, actor, flash_book, *, connection_only=False):
    """Project existing collector observations. Never probe or interact with a board here."""
    ctx = LinkContext(manager, device, snapshot, actor, flash_book)
    adapters = (SERIAL_ATTACHMENT,) if connection_only or not snapshot.get('serial') else BOARD_LINK_ADAPTERS.adapters
    return {adapter.key: {**adapter.observe(ctx), 'label': adapter.label} for adapter in adapters}
