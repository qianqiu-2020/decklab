"""Project the collector's existing observations into one board-scoped link inventory."""
from typing import Callable, NamedTuple

from .session_base import ssh_address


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


# A connection grant is tied to this serial attachment. Board adapters always
# require board scope, even when a new transport can supply a serial terminal.
SERIAL_ATTACHMENT = LinkAdapter('serial', '串口', _serial)
BOARD_LINK_ADAPTERS = (
    SERIAL_ATTACHMENT,
    LinkAdapter('adb', 'ADB', _adb),
    LinkAdapter('fastboot', 'Fastboot', _fastboot),
    LinkAdapter('ssh', 'SSH', _ssh),
    LinkAdapter('control', '板卡控制', _control),
)


def board_links(manager, device, snapshot, actor, flash_book, *, connection_only=False):
    """Project existing collector observations. Never probe or interact with a board here."""
    ctx = LinkContext(manager, device, snapshot, actor, flash_book)
    adapters = (SERIAL_ATTACHMENT,) if connection_only or not snapshot.get('serial') else BOARD_LINK_ADAPTERS
    return {adapter.key: {**adapter.observe(ctx), 'label': adapter.label} for adapter in adapters}
