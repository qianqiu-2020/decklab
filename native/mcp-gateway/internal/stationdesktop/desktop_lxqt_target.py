"""Share the active Bianbu Wayland seat through an existing USB shell."""
import configparser
import errno
import json
import os
from pathlib import Path
import pwd
import select
import signal
import socket
import stat
import struct
import subprocess
import sys
import tempfile
import time


queried = []
INIT_LAUNCHER = Path('/usr/libexec/start-bianbu-init-env')
RUNTIME_LAUNCHER = Path('/run/decklab-lxqt-init/start-bianbu-init-env')
SDDM_OVERRIDE = Path('/run/systemd/system/sddm.service.d/90-decklab-lxqt-init.conf')
DRM_WAIT = """wait_for_display() {
    while :; do
        for s in /sys/class/drm/card*-*/status; do
            [ -r "$s" ] && [ "$(cat "$s" 2>/dev/null)" = "connected" ] && return 0
        done
        sleep 0.5
    done
}
wait_for_display
"""


def property_value(kind, identity, *properties, strict=False):
    queried.append('show-' + kind)
    result = subprocess.check_output(
        ['loginctl', 'show-' + kind, identity, *['--property=' + key for key in properties]],
        text=True, timeout=4)
    lines = result.splitlines()
    values = dict(line.split('=', 1) for line in lines if '=' in line)
    if strict and (len(lines) != len(values) or set(values) != set(properties)):
        raise ValueError('unconfirmed seat properties')
    return values


class SeatAccessLimited(Exception):
    """A verified local Wayland seat cannot be read as this user."""


def lxqt_seat(check_access=False):
    strict = check_access and os.geteuid() != 0
    seat = property_value('seat', 'seat0', 'ActiveSession', strict=strict).get('ActiveSession')
    if not seat or (strict and (not seat.isascii() or not seat.isalnum())):
        return None
    values = property_value('session', seat, 'Active', 'Remote', 'Type', 'Class', 'User', 'Name', 'Scope', strict=strict)
    if (values.get('Active') != 'yes' or values.get('Remote') != 'no'
            or values.get('Type') != 'wayland' or values.get('Class') not in ('greeter', 'user', 'user-early')):
        return None
    uid = int(values['User'])
    directory = Path('/run/user') / str(uid)
    metadata = directory.lstat()
    if metadata.st_uid != uid or not stat.S_ISDIR(metadata.st_mode):
        return None
    other_user = check_access and os.geteuid() not in (0, uid)
    if other_user and (sys.platform != 'linux' or os.getuid() != os.geteuid() or uid <= 0
                       or str(uid) != values['User']
                       or not values.get('Name') or values.get('Scope') != f'session-{seat}.scope'):
        return None
    # glob can silently turn a directory permission failure into an empty
    # list. Distinguish it only for a confirmed seat owned by another user.
    def same_owner():
        current = directory.lstat()
        return current.st_uid == uid and os.path.samestat(metadata, current)

    try:
        entries = directory.iterdir() if other_user else directory.glob('wayland-*')
        displays = []
        for entry in entries:
            if entry.name.startswith('wayland-') and entry.name[8:].isdigit():
                info = entry.lstat()
                if stat.S_ISSOCK(info.st_mode) and info.st_uid == uid:
                    displays.append(entry)
    except PermissionError as error:
        if other_user and error.errno in (errno.EACCES, errno.EPERM) and same_owner():
            raise SeatAccessLimited(uid) from None
        raise
    if other_user:
        # Even a visible socket cannot be served under a different UID.
        # Do not connect to any of the sockets to resolve ambiguities.
        if len(displays) == 1 and same_owner():
            raise SeatAccessLimited(uid)
        return None
    if len(displays) > 1:
        displays = [entry for entry in displays if display_in_scope(entry, values.get('Scope'))]
    if len(displays) != 1:
        return None
    return uid, displays[0], values['Class'], values.get('Name', ''), values.get('Scope')


def display_in_scope(display, scope):
    if not scope:
        return False
    try:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as peer:
            peer.settimeout(0.2)
            peer.connect(str(display))
            pid, _, _ = struct.unpack('3i', peer.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
        return any(line.endswith('/' + scope) for line in Path(f'/proc/{pid}/cgroup').read_text().splitlines())
    except OSError:
        return False


def initial_autologin():
    conf = configparser.ConfigParser(interpolation=None, strict=False)
    conf.read('/etc/sddm.conf')
    return (conf.get('Autologin', 'User', fallback='') == 'initer'
            and conf.get('Autologin', 'Session', fallback='') == 'bianbu-init')


def drm_connected():
    for status in Path('/sys/class/drm').glob('card*-*/status'):
        try:
            if status.read_text().strip() == 'connected':
                return True
        except OSError:
            continue
    return False


def initial_wizard_running():
    result = subprocess.run(['/usr/bin/pgrep', '-x', 'calamares'], stdout=subprocess.DEVNULL,
                            stderr=subprocess.DEVNULL, timeout=2)
    return result.returncode == 0


def headless_launcher(seat):
    if (os.geteuid() != 0 or not seat or seat[2] == 'greeter' or seat[3] != 'initer'
            or not initial_autologin() or drm_connected() or initial_wizard_running()):
        return None
    if not INIT_LAUNCHER.is_file() or not Path('/usr/bin/wlr-randr').is_file():
        return None
    source = INIT_LAUNCHER.read_text()
    start = '/usr/bin/labwc -c /home/initer/.config/labwc/rc.xml &'
    if source.count(DRM_WAIT) != 1 or source.count(start) != 1:
        return None
    configure = """decklab_headless=1
for s in /sys/class/drm/card*-*/status; do
    if [ -r "$s" ] && [ "$(cat "$s" 2>/dev/null)" = "connected" ]; then
        decklab_headless=0
        break
    fi
done
if [ "$decklab_headless" = 1 ]; then
    export WLR_BACKENDS=headless WLR_HEADLESS_OUTPUTS=1 WLR_RENDERER=pixman
    export WLR_LIBINPUT_NO_DEVICES=1
fi
"""
    wait = """if [ "$decklab_headless" = 1 ]; then
    for attempt in $(seq 1 30); do
        if WAYLAND_DISPLAY="${WAYLAND_DISPLAY:-wayland-0}" /usr/bin/wlr-randr 2>/dev/null |
            awk '/^[^[:space:]]/ { virtual = ($1 ~ /^HEADLESS-/); enabled = 0 }
                 virtual && $1 == "Enabled:" && $2 == "yes" { enabled = 1 }
                 enabled && /current/ { ready = 1 }
                 END { exit !ready }'; then
            break
        fi
        if [ "$attempt" = 30 ]; then
            log "DeckLab virtual display unavailable"
            kill "$LABWC_PID" 2>/dev/null
            exit 1
        fi
        sleep 0.1
    done
else
""" + DRM_WAIT + 'fi\n'
    return source.replace(start, configure + start).replace(DRM_WAIT, wait)


def run_systemctl(*args):
    subprocess.run(['/usr/bin/systemctl', *args], check=True, stdout=subprocess.DEVNULL,
                   stderr=subprocess.DEVNULL, timeout=6)


def prepare_headless(seat):
    source = headless_launcher(seat)
    if not source:
        return seat
    # Only SDDM sees the runtime copy. The packaged startup file stays intact.
    RUNTIME_LAUNCHER.parent.mkdir(mode=0o755, exist_ok=True)
    SDDM_OVERRIDE.parent.mkdir(mode=0o755, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode='w', dir=RUNTIME_LAUNCHER.parent, delete=False) as output:
        output.write(source)
        os.fchmod(output.fileno(), 0o755)
    os.replace(output.name, RUNTIME_LAUNCHER)
    override = ('[Service]\nBindReadOnlyPaths=' + str(RUNTIME_LAUNCHER) + ':' + str(INIT_LAUNCHER)
                + '\nExecPaths=' + str(INIT_LAUNCHER) + '\n')
    with tempfile.NamedTemporaryFile(mode='w', dir=SDDM_OVERRIDE.parent, delete=False) as output:
        output.write(override)
        os.fchmod(output.fileno(), 0o644)
    os.replace(output.name, SDDM_OVERRIDE)
    stopped = False
    try:
        run_systemctl('daemon-reload')
        # Recheck the active first-boot session before replacing only its display service.
        current = lxqt_seat()
        if current == seat and seat[4] and headless_launcher(current) is not None:
            run_systemctl('stop', 'sddm.service')
            stopped = True
            run_systemctl('stop', seat[4])
            run_systemctl('start', '--no-block', 'sddm.service')
            deadline = time.monotonic() + 9
            while time.monotonic() < deadline:
                try:
                    ready = lxqt_seat()
                    if ready and ready[3] == 'initer' and initial_wizard_running():
                        return ready
                except (OSError, ValueError, KeyError, subprocess.SubprocessError):
                    pass
                time.sleep(0.2)
            raise TimeoutError('Bianbu headless first setup did not start')
    except (OSError, subprocess.SubprocessError):
        SDDM_OVERRIDE.unlink(missing_ok=True)
        run_systemctl('daemon-reload')
        if stopped:
            run_systemctl('restart', '--no-block', 'sddm.service')
        raise
    SDDM_OVERRIDE.unlink(missing_ok=True)
    run_systemctl('daemon-reload')
    return lxqt_seat()


def serve_lxqt():
    if 'ID=bianbu' not in Path('/etc/os-release').read_text().splitlines():
        raise ValueError('system changed')
    seat = prepare_headless(lxqt_seat())
    if not seat:
        raise ValueError('active Wayland seat unavailable')
    uid, display, _, name, _ = seat
    try:
        account = pwd.getpwuid(uid)
    except KeyError:
        # Calamares removes its temporary account while the finish page is still open.
        if name != 'initer' or not Path('/usr/share/calamares/sddm.conf').is_file():
            raise
        account = None
    if os.geteuid() == 0:
        if account:
            os.initgroups(account.pw_name, account.pw_gid)
            os.setgid(account.pw_gid)
        else:
            os.setgroups([])
            os.setgid(pwd.getpwnam('nobody').pw_gid)
        os.setuid(uid)
    if os.geteuid() != uid:
        raise PermissionError('Wayland seat belongs to another user')
    env = dict(os.environ, XDG_RUNTIME_DIR=str(display.parent), WAYLAND_DISPLAY=display.name,
               HOME=account.pw_dir if account else str(display.parent), USER=name)
    def disconnected(*_):
        raise SystemExit()
    signal.signal(signal.SIGHUP, disconnected)
    signal.signal(signal.SIGTERM, disconnected)
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='decklab-vnc-', dir=display.parent) as folder:
        address = folder + '/display'
        process = subprocess.Popen(['/usr/bin/wayvnc', '--unix-socket', '--config=/dev/null',
                                    '--socket=' + folder + '/control', address], env=env,
                                   stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as screen:
                deadline = time.monotonic() + 5
                while True:
                    if process.poll() is not None:
                        raise OSError('Wayland screen capture unavailable')
                    try:
                        screen.connect(address)
                        break
                    except (ConnectionRefusedError, FileNotFoundError):
                        if time.monotonic() >= deadline:
                            raise TimeoutError('display socket unavailable')
                        time.sleep(0.05)
                while True:
                    ready, _, _ = select.select([0, screen], [], [])
                    if 0 in ready:
                        data = os.read(0, 65536)
                        if not data:
                            break
                        screen.sendall(data)
                    if screen in ready:
                        data = screen.recv(65536)
                        if not data:
                            break
                        sys.stdout.buffer.write(data)
                        sys.stdout.buffer.flush()
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


def desktop_not_installed():
    # A graphical default target alone does not imply an installed desktop.
    # Treat partial installs, broken links and inaccessible paths conservatively.
    for name in ('/usr/bin/wayvnc', '/usr/bin/labwc', '/usr/bin/lxqt-session',
                 '/usr/bin/gnome-shell', '/usr/bin/grdctl', '/usr/bin/sddm', '/usr/sbin/gdm3'):
        try:
            Path(name).lstat()
        except FileNotFoundError:
            continue
        return False
    for directory in ('/usr/share/wayland-sessions', '/usr/share/xsessions'):
        try:
            if any(entry.name.endswith('.desktop') for entry in Path(directory).iterdir()):
                return False
        except FileNotFoundError:
            continue
    for runtime in Path('/run/user').iterdir():
        if runtime.name.isdecimal() and any(entry.name.startswith('wayland-') for entry in runtime.iterdir()):
            return False
    queried.append('show-display-manager')
    status = subprocess.check_output(
        ['/usr/bin/systemctl', 'show', 'display-manager.service', '--property=LoadState', '--property=ActiveState'],
        text=True, stderr=subprocess.DEVNULL, timeout=2)
    return set(status.splitlines()) == {'LoadState=not-found', 'ActiveState=inactive'}


def report_lxqt(transport=''):
    stage = 'lxqt-unavailable'
    headless = False
    check_access = transport in ('adb', 'ssh')
    try:
        if check_access:
            release = Path('/etc/os-release').read_text().splitlines()
            if [s for s in release if s.startswith('ID=')] != ['ID=bianbu']:
                raise ValueError('system changed')
        wayvnc = Path('/usr/bin/wayvnc').is_file()
        seat = lxqt_seat(check_access) if wayvnc else None
        if seat:
            stage = 'lxqt-greeter' if seat[2] == 'greeter' else 'lxqt-desktop'
            if seat[2] != 'greeter' and seat[3] == 'initer':
                if initial_autologin():
                    stage = 'lxqt-initial'
                    headless = not drm_connected() and (SDDM_OVERRIDE.exists() or headless_launcher(seat) is not None)
                elif Path('/usr/share/calamares/sddm.conf').is_file():
                    stage = 'lxqt-finishing'
        elif not wayvnc and desktop_not_installed():
            stage = 'lxqt-not-installed'
    except SeatAccessLimited as error:
        report = {'desktop_access_limited': 'lxqt-seat', 'system': 'bianbu',
                  'uid': str(os.geteuid()), 'seat_uid': str(error.args[0])}
        if transport == 'ssh':
            report['transport'] = 'ssh'
        print(json.dumps(report))
        return
    except (OSError, ValueError, KeyError, configparser.Error, subprocess.SubprocessError):
        pass
    print(json.dumps({'stage': stage, 'queries': queried, 'headless': headless}))
