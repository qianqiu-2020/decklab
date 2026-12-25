"""Shared read-only evidence for GNOME Initial Setup on the selected board."""
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import stat
import time

WIZARD = 'gnome-initial-setup'
PROGRAM = '/usr/libexec/gnome-initial-setup'
ENV = {'PATH': '/usr/bin:/bin', 'LC_ALL': 'C.UTF-8'}


def require(ok):
    if not ok:
        raise ValueError()


def normal_users():
    return [p for p in pwd.getpwall() if 1000 <= p.pw_uid <= 60000]


def wizard_process(user):
    candidates = []
    for path in Path('/proc').glob('[0-9]*'):
        try:
            if path.stat().st_uid == user.pw_uid and os.readlink(path / 'exe') == PROGRAM:
                candidates.append(path)
        except FileNotFoundError:
            continue
    path, = candidates
    bus, = [v.split(b'=', 1)[1].decode('ascii') for v in (path / 'environ').read_bytes().split(b'\0')
            if v.startswith(b'DBUS_SESSION_BUS_ADDRESS=')]
    require(re.fullmatch(r'unix:(?:path|abstract)=[/a-zA-Z0-9._-]+(?:,guid=[a-f0-9]+)?', bus))
    require(bus.split(',')[0] != 'unix:path=/run/user/%d/bus' % user.pw_uid)
    return int(path.name), bus


def identity(pid, bus, seat, boot):
    path = Path('/proc/%d' % pid)
    start = (path / 'stat').read_text().rsplit(')', 1)[1].split()[19]
    require(os.readlink(path / 'exe') == PROGRAM and start.isdecimal())
    return hashlib.sha256(json.dumps([pid, start, bus, seat, boot]).encode('ascii')).hexdigest()


def wait(seconds):
    from gi.repository import GLib
    loop = GLib.MainContext.default()
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        for _ in range(32):
            if not loop.iteration(False):
                break
        time.sleep(.025)


def call(bus, dest, path, iface, method, signature=None, args=()):
    from gi.repository import Gio, GLib
    params = GLib.Variant(signature, args) if signature else None
    return bus.call_sync(dest, path, iface, method, params, None,
                         Gio.DBusCallFlags.NO_AUTO_START, 1800, None).unpack()



def as_greeter(user, bus):
    os.setgroups([])
    os.setgid(user.pw_gid)
    os.setuid(user.pw_uid)
    os.environ.clear()
    os.environ.update(ENV, HOME=user.pw_dir, USER=user.pw_name,
                      XDG_RUNTIME_DIR='/run/user/%d' % user.pw_uid,
                      DBUS_SESSION_BUS_ADDRESS=bus)


def setup_stamp(user, copied_uid=None):
    # Read only the fixed, regular stamp below the matching home. Do not
    # follow links or block on a special file during an account transition.
    if not user.pw_dir.startswith('/'):
        return False
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC
    home = os.open(user.pw_dir, flags | os.O_DIRECTORY)
    try:
        folder = os.open('.config', flags | os.O_DIRECTORY, dir_fd=home)
        try:
            fd = os.open('gnome-initial-setup-done', flags | os.O_NONBLOCK, dir_fd=folder)
            try:
                info = os.fstat(fd)
                return (stat.S_ISREG(info.st_mode) and info.st_uid in (user.pw_uid, copied_uid)
                        and info.st_size == 3 and os.read(fd, 4) == b'yes')
            finally:
                os.close(fd)
        finally:
            os.close(folder)
    finally:
        os.close(home)


def setup_hidden(pid, bus, user):
    # GDM may leave the old greeter active indefinitely after logout. A
    # surviving manager or a closed RDP socket says nothing about the UI.
    child = os.fork()
    if child == 0:
        try:
            as_greeter(user, bus)
            import gi
            gi.require_version('Atspi', '2.0')
            from gi.repository import Atspi, Gio
            session = Gio.bus_get_sync(Gio.BusType.SESSION, None)
            db = 'org.freedesktop.DBus'
            sender, = call(session, db, '/org/freedesktop/DBus', db,
                           'GetConnectionUnixProcessID', '(s)', ('org.gnome.InitialSetup',))
            require(sender == pid)
            Atspi.set_timeout(1200, 1800)
            Atspi.init()
            for _ in range(6):
                root = Atspi.get_desktop(0)
                root.clear_cache()
                apps = [root.get_child_at_index(i) for i in range(root.get_child_count())]
                matches = [app for app in apps if app.get_name() == WIZARD]
                if matches:
                    app, = matches
                    app.clear_cache()
                    require(app.get_process_id() == pid and app.get_child_count() == 0)
                    os._exit(0)
                wait(.1)
        except BaseException:
            pass
        os._exit(1)
    return os.waitpid(child, 0)[1] == 0


def gdm_finished():
    # The two per-user stamps can precede the end of the greeter. Require
    # GDM's root-owned, volatile marker for this boot as well.
    try:
        fd = os.open('/run/gdm3/gdm.ran-initial-setup', os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        try:
            info = os.fstat(fd)
            return (stat.S_ISREG(info.st_mode) and info.st_uid == 0 and not info.st_mode & 0o022
                    and os.read(fd, 3) in (b'1', b'1\n'))
        finally:
            os.close(fd)
    except OSError:
        return False


def completed_setup(seat, binding=None):
    # This exception to 'finishing' is deliberately narrow. It never
    # starts a display, removes a session or substitutes for a login.
    if os.geteuid() != 0 or not re.fullmatch(r'[A-Za-z0-9]+', seat):
        return False
    try:
        user, = normal_users()
        greeter = pwd.getpwnam(WIZARD)
        if not gdm_finished() or not 0 < greeter.pw_uid < 1000 or not setup_stamp(greeter, user.pw_uid) or not setup_stamp(user):
            return False
        setup = Path('/run/debian-initial-setup-rdp')
        if list(setup.glob('session.*/tls/tls.crt')):
            return False
        pid, bus = wizard_process(greeter)
        boot = Path('/proc/sys/kernel/random/boot_id').read_text().strip()
        expected = identity(pid, bus, seat, boot)
        return ((not binding or binding == expected) and setup_hidden(pid, bus, greeter)
                and identity(pid, bus, seat, boot) == expected)
    except (OSError, KeyError, ValueError):
        return False
