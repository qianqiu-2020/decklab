"""Read Debian GNOME desktop login facts over the verified private USB channel."""
import errno
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import select
import signal
import ssl
import stat
import subprocess
import sys
import time


queried = []
GDM = 'org.gnome.DisplayManager'
HANDOVER = 'org.gnome.RemoteDesktop.Handover'


def bus_value(*args):
    return json.loads(run('/usr/bin/busctl', '--system', '--json=short', *args))['data']


def network_offline():
    bus = 'org.freedesktop.NetworkManager'
    return bus_value('get-property', bus, '/org/freedesktop/NetworkManager', bus, 'PrimaryConnection') == '/'


def remote_sessions():
    rows, = bus_value('call', GDM, '/org/gnome/DisplayManager/Displays',
                      'org.freedesktop.DBus.ObjectManager', 'GetManagedObjects')
    result = []
    for path, interfaces in rows.items():
        values = interfaces.get(GDM + '.RemoteDisplay', {})
        remote = values.get('RemoteId', {}).get('data', '')
        session = values.get('SessionId', {}).get('data', '')
        if re.fullmatch(r'/org/gnome/RemoteDesktop/Client/[0-9]+', remote) and re.fullmatch(r'[a-zA-Z0-9]+', session):
            result.append((path, remote, session))
    return result


def handover_pending(session):
    # GDM can publish a display even when the RDP dispatcher has no
    # connection for it. Its helper asks only once and can remain alive
    # after rejection. Wait for this session's object without activating GRD.
    root = '/org/gnome/RemoteDesktop/Rdp/Handovers'
    routes, = bus_value('--auto-start=no', '--timeout=1s', 'call', 'org.gnome.RemoteDesktop',
                        root, 'org.freedesktop.DBus.ObjectManager', 'GetManagedObjects')
    entry = routes.get(root + '/session' + session) if isinstance(routes, dict) else None
    return isinstance(entry, dict) and 'org.gnome.RemoteDesktop.Rdp.Handover' in entry


def handover_ready(address, user):
    # logind can already see a session whose compositor cannot yet
    # serve screen casts. The monitor retries on its next observation.
    # Check for an existing handover last, including GSD's own daemon.
    for name in ('org.gnome.Mutter.RemoteDesktop', 'org.gnome.Mutter.ScreenCast',
                 'org.gnome.Shell', HANDOVER):
        reply = subprocess.run(['/usr/bin/busctl', '--address=' + address, 'call', 'org.freedesktop.DBus',
            '/org/freedesktop/DBus', 'org.freedesktop.DBus', 'NameHasOwner', 's', name],
            user=user.pw_uid, group=user.pw_gid, extra_groups=[], stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, text=True, timeout=2)
        if reply.returncode or reply.stdout.strip() != ('b false' if name == HANDOVER else 'b true'):
            return False
    return True


def start_handover(session):
    props = dict(line.split('=', 1) for line in run('/usr/bin/loginctl', 'show-session', session,
        '-p', 'Remote', '-p', 'Type', '-p', 'Service', '-p', 'User', '-p', 'Scope').splitlines() if '=' in line)
    if (props.get('Remote') != 'yes' or props.get('Type') != 'wayland'
            or props.get('Service') not in ('gdm-launch-environment', 'gdm-password')
            or props.get('Scope') != f'session-{session}.scope'):
        return None
    uid = int(props['User'])
    if uid <= 0:
        return None
    user_slice = Path(f'/sys/fs/cgroup/user.slice/user-{uid}.slice')
    group = user_slice / f'session-{session}.scope' / 'cgroup.procs'
    pids = group.read_text().split()
    if props['Service'] == 'gdm-password':
        # The regular user shell can run under the user systemd manager. Use it
        # only when this is the account's sole graphical session.
        sessions = run('/usr/bin/loginctl', 'show-user', str(uid), '-p', 'Sessions', '--value').split()
        graphical = [sid for sid in sessions if run('/usr/bin/loginctl', 'show-session',
            sid, '-p', 'Type', '--value').strip() in ('x11', 'wayland')]
        if graphical == [session]:
            service = user_slice / f'user@{uid}.service/session.slice/org.gnome.Shell@wayland.service/cgroup.procs'
            if service.is_file():
                pids.extend(service.read_text().split())
    for pid in pids:
        if not pid.isdecimal():
            continue
        process = Path('/proc') / pid
        try:
            if process.stat().st_uid != uid or (process / 'exe').readlink() != Path('/usr/bin/gnome-shell'):
                continue
            env = dict(item.split('=', 1) for item in (process / 'environ').read_bytes().decode(
                errors='surrogateescape').split('\0') if '=' in item)
        except OSError:
            continue
        address = env.get('DBUS_SESSION_BUS_ADDRESS', '')
        if not address.startswith(('unix:path=', 'unix:abstract=')):
            continue
        user = pwd.getpwuid(uid)
        if not handover_ready(address, user):
            continue

        def enter_session():
            # GNOME associates the D-Bus caller's PID with the logind session.
            group.write_text(str(os.getpid()))
            os.initgroups(user.pw_name, user.pw_gid)
            os.setgid(user.pw_gid)
            os.setuid(uid)

        return subprocess.Popen(['/usr/libexec/gnome-remote-desktop-daemon', '--handover'],
            env={'DBUS_SESSION_BUS_ADDRESS': address, 'XDG_RUNTIME_DIR': f'/run/user/{uid}',
                 'HOME': user.pw_dir, 'USER': user.pw_name, 'LOGNAME': user.pw_name,
                 'PATH': '/usr/bin:/bin', 'LANG': env.get('LANG', 'C.UTF-8')},
            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            preexec_fn=enter_session)
    return None


def stop_handovers(processes):
    # Only stop children of this monitor. Give all helpers a shared
    # part of the worker's 750 ms USB shutdown window to leave their scopes.
    pending = []
    deadline = time.monotonic() + 0.4
    for process in processes:
        if process.poll() is None:
            process.terminate()
            pending.append(process)
    for process in pending:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            break
        try:
            process.wait(timeout=remaining)
        except subprocess.TimeoutExpired:
            break


def monitor_handover(baseline):
    # GSD 48 can withhold the handover daemon while NetworkManager is offline.
    # Assist only a new, unambiguous remote display while this USB link is open.
    original = {tuple(row) for row in baseline}
    selected = None
    processes = {}

    # A signal can arrive between Popen and recording its return value.
    # Finish registering that child before entering cleanup.
    stopping = False

    def stop(*_):
        nonlocal stopping
        stopping = True

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGHUP, stop)
    try:
        while not stopping:
            if select.select([0], [], [], 1)[0] or stopping:
                break
            try:
                candidates = [row for row in remote_sessions() if row not in original]
                if selected:
                    candidates = [row for row in candidates if row[0] == selected[0] or row[1] == selected[1]]
                    # GDM briefly exposes both the greeter and the user session
                    # for one RDP client while signing in.
                    next_sessions = [row for row in candidates if row[2] != selected[2] and row[2] not in processes]
                    if next_sessions:
                        candidates = next_sessions
                    else:
                        candidates = [row for row in candidates if row[2] == selected[2]]
                if len(candidates) != 1:
                    continue
                selected = candidates[0]
                session = selected[2]
                if session not in processes and network_offline() and handover_pending(session) and not stopping:
                    process = start_handover(session)
                    if process is not None:
                        processes[session] = process
            except (OSError, ValueError, KeyError, subprocess.SubprocessError):
                continue
    finally:
        stop_handovers(processes.values())


def run(*args):
    if args[0] == 'busctl':
        queried.append('accounts')
    elif args[0] == 'loginctl':
        queried.append(args[1])
    elif args[0] in ('grdctl', '/usr/bin/grdctl'):
        queried.append('grdctl')
    return subprocess.check_output(args, text=True, stderr=subprocess.DEVNULL, timeout=4,
                                   env=dict(os.environ, LC_ALL='C', SYSTEMD_COLORS='0'))


def grd_access_limited(account):
    # GNOME's --system query may launch pkexec to change users. Never try
    # that on behalf of an unprivileged automatic connection. Require an
    # actual traversal denial on a directory owned by the system service.
    directory = Path(account.pw_dir)
    if (account.pw_uid <= 0 or not directory.is_absolute()
            or directory.name != 'gnome-remote-desktop'):
        return False
    for name in ('.local', 'share', 'gnome-remote-desktop'):
        metadata = directory.lstat()
        if metadata.st_uid != account.pw_uid or not stat.S_ISDIR(metadata.st_mode):
            return False
        try:
            (directory / name).lstat()
        except PermissionError as error:
            current = directory.lstat()
            return (error.errno in (errno.EACCES, errno.EPERM)
                    and current.st_uid == account.pw_uid and os.path.samestat(metadata, current))
        directory = directory / name
    return False


def inspect(stage_only=False, check_access=False):
    release = Path('/etc/os-release').read_text().splitlines()
    if 'ID=debian' not in release or (check_access and [s for s in release if s.startswith('ID=')] != ['ID=debian']):
        return {}
    if not Path('/usr/bin/grdctl').is_file():
        return {}
    # AccountsService is the account source used by GDM. Require a live local
    # Initial Setup greeter as well: empty accounts alone do not identify a UI.
    no_users = run('busctl', 'get-property', 'org.freedesktop.Accounts', '/org/freedesktop/Accounts',
                   'org.freedesktop.Accounts', 'HasNoUsers').strip()
    seat = run('loginctl', 'show-seat', 'seat0', '-p', 'ActiveSession', '--value').strip()
    props = {}
    limited_user = check_access and os.geteuid() != 0
    if seat:
        if limited_user and not re.fullmatch(r'[a-zA-Z0-9]+', seat):
            return {}
        lines = run('loginctl', 'show-session', seat, '-p', 'Name',
                    '-p', 'Active', '-p', 'Class', '-p', 'Type').splitlines()
        props = dict(line.split('=', 1) for line in lines if '=' in line)
        if limited_user and (len(lines) != 4 or not props.get('Name') or props.get('Active') != 'yes'
                             or props.get('Type') not in ('wayland', 'x11')
                             or props.get('Class') not in ('greeter', 'user', 'user-early')):
            return {}
    wizard = (props.get('Name') == 'gnome-initial-setup' and props.get('Class') == 'greeter'
              and props.get('Active') == 'yes' and props.get('Type') in ('wayland', 'x11'))
    if no_users not in ('b true', 'b false'):
        return {}
    if wizard and no_users == 'b false' and completed_setup(seat):
        wizard = False
    stage = ('initial' if no_users == 'b true' else 'finishing') if wizard else (
        'no-user' if no_users == 'b true' else 'login')
    result = {'stage': stage}
    if stage_only or stage == 'no-user':
        return result
    try:
        if limited_user:
            uid = os.geteuid()
            if sys.platform != 'linux' or os.getuid() != uid:
                return result
            account = pwd.getpwnam('gnome-remote-desktop')
            if uid != account.pw_uid:
                if grd_access_limited(account):
                    return {'desktop_access_limited': 'gnome-grdctl', 'system': 'debian', 'uid': str(uid)}
                return result
            # As the service user grdctl selects the system service itself.
            # Do not ask it to start another process via --system.
            if pwd.getpwuid(uid).pw_name != 'gnome-remote-desktop':
                return result
            status = run('/usr/bin/grdctl', 'status', '--show-credentials')
        else:
            status = run('/usr/bin/grdctl' if check_access else 'grdctl', '--system', 'status', '--show-credentials')
        # Only the RDP section may supply these fields; VNC has its own password.
        section = status.split('RDP:\n', 1)[1].split('\nVNC:', 1)[0]
        fields = dict(line.strip().split(': ', 1) for line in section.splitlines() if ': ' in line)
        if wizard:
            certs = list(Path('/run/debian-initial-setup-rdp').glob('session.*/tls/tls.crt'))
            if len(certs) != 1:
                return result
            pin = hashlib.sha256(ssl.PEM_cert_to_DER_cert(certs[0].read_text())).hexdigest()
            port = 3390  # Debian's private GNOME Initial Setup launcher
        else:
            if fields['Status'] != 'enabled':
                return result
            port = int(fields['Port'])
            pin = fields['TLS fingerprint'].replace(':', '').lower()
        result.update(port=port, pin=pin, username=fields['Username'], password=fields['Password'])
    except (OSError, ValueError, KeyError, IndexError, subprocess.SubprocessError):
        pass
    return result


if __name__ == '__main__':
    if len(sys.argv) == 3 and sys.argv[1] == '--usb-handover':
        if os.geteuid() == 0:
            monitor_handover(json.loads(sys.argv[2]))
        sys.exit()
    ssh = sys.argv[1:] == ['--ssh-inspect']
    try:
        report = inspect('--stage-only' in sys.argv[1:], ssh or sys.argv[1:] == ['--usb-rdp', '--check-access'])
    except (OSError, ValueError, subprocess.SubprocessError):
        report = {}
    if '--usb-rdp' in sys.argv and report.get('stage') == 'login' and report.get('pin') and os.geteuid() == 0:
        try:
            if network_offline():
                report['usb_handover_baseline'] = remote_sessions()
        except (OSError, ValueError, KeyError, subprocess.SubprocessError):
            pass
    if 'desktop_access_limited' not in report:
        report['queries'] = queried
    elif ssh:
        report['transport'] = 'ssh'
    print(json.dumps(report))
