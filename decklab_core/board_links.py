"""Project the collector's existing observations into one board-scoped link inventory."""
from .session_base import ssh_address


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


def board_links(manager, device, snapshot, actor, flash_book, *, connection_only=False):
    """Never enumerate USB, contact a board, resolve an SSH login or execute a driver here."""
    wiring = snapshot['usb_wiring']
    serial = snapshot.get('serial')
    uart = {'state': 'connected' if snapshot.get('alive') else 'offline' if snapshot.get('last_dev') else 'unknown',
            'capabilities': ['serial'] if snapshot.get('alive') else []}
    path = (wiring.get('serial') or {}).get('path') or snapshot.get('dev')
    if path:
        uart['location'] = path
    links = {'serial': uart}
    if connection_only or not serial:
        return links

    links['adb'] = _usb_link(wiring.get('adb'), 'adb')
    fastboot = _usb_link(wiring.get('flash'), 'flash')
    fastboot['configured'] = bool(flash_book and serial in flash_book.boards)
    if flash_book is None or fastboot['state'] == 'ambiguous' or snapshot.get('identity_error'):
        fastboot['capabilities'] = []
    elif fastboot['configured']:
        fastboot['capabilities'] = ['flash'] if flash_book.available(serial, actor)['supported'] else []
        if fastboot['state'] == 'unknown':
            fastboot['state'] = 'configured'
    store = getattr(manager, 'store', None)
    if fastboot['capabilities'] and store and store.has_conflict(serial):
        fastboot.update(state='ambiguous', capabilities=[])
    links['fastboot'] = fastboot

    info = snapshot.get('info') or {}
    with device.sessions_lock:
        active = any(getattr(session, 'kind', 'ssh') == 'ssh'
                     and not getattr(session, 'closed', True) and getattr(session, 'fd', None) is not None
                     for session in device.ssh_sessions.values())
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
    links['ssh'] = {'state': state, 'capabilities': ['ssh'] if state in ('connected', 'observed') else []}

    hardware = control_capabilities(manager, serial, actor)
    actions = hardware['actions'] if hardware['supported'] else []
    management = snapshot.get('management') or {}
    if management.get('provider') and management.get('reachable'):
        state = 'connected'
    else:
        state = 'configured' if actions else 'unknown'
    links['control'] = {'state': state, 'capabilities': ['hardware-' + action for action in actions],
                        'providers': sorted(set(hardware['providers'].values()))}
    return links
