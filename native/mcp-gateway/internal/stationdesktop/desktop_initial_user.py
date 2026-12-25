"""One phase of first-user setup, on the target's private GNOME greeter.

Only constant protocol events and observations leave this process. Never
send credentials through an input emulator, command line or environment.
"""
import grp
import json
import os
from pathlib import Path
import pwd
import re
import subprocess
import sys

ACCOUNT = 'org.freedesktop.Accounts'


def receive():
    line = sys.stdin.buffer.readline(4097)
    require(len(line) <= 4096 and line.endswith(b'\n'))
    return json.loads(line)


def signal(event, **fields):
    print(json.dumps(dict(event=event, **fields)), flush=True)


def command(*args, user=None):
    env = ENV
    if user is not None:
        runtime = '/run/user/%d' % user.pw_uid
        env = dict(ENV, USER=user.pw_name, HOME=user.pw_dir, XDG_RUNTIME_DIR=runtime,
                   DBUS_SESSION_BUS_ADDRESS='unix:path=' + runtime + '/bus')
    return subprocess.check_output(
        args, text=True, stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        user=user.pw_uid if user else None, group=user.pw_gid if user else None,
        extra_groups=[] if user else None, env=env, timeout=4).strip()


def accounts(*args):
    op, *fields = args
    return command('busctl', op, ACCOUNT, *fields)


def setup_empty(username):
    require(not normal_users() and not grp.getgrnam('sudo').gr_mem)
    try:
        pwd.getpwnam(username)
    except KeyError:
        pass
    else:
        raise ValueError()
    require(not os.path.lexists('/home/' + username))
    require(accounts('get-property', '/org/freedesktop/Accounts', ACCOUNT, 'HasNoUsers') == 'b true')
    require(accounts('call', '/org/freedesktop/Accounts', ACCOUNT, 'ListCachedUsers') == 'ao 0')


def account_status(username, uid):
    user, = normal_users()
    require(user.pw_name == username and (not uid or uid == str(user.pw_uid))
            and 1000 <= user.pw_uid < 60000 and pwd.getpwnam(username).pw_uid == user.pw_uid
            and user.pw_dir == '/home/' + username and Path(user.pw_dir).stat().st_uid == user.pw_uid)
    path = '/org/freedesktop/Accounts/User%d' % user.pw_uid
    require(accounts('get-property', '/org/freedesktop/Accounts', ACCOUNT, 'HasNoUsers') == 'b false')
    require(accounts('call', '/org/freedesktop/Accounts', ACCOUNT, 'ListCachedUsers') == 'ao 1 "' + path + '"')

    def field(name):
        return accounts('get-property', path, ACCOUNT + '.User', name)

    require(field('UserName') == 's "' + username + '"' and field('Uid') == 't %d' % user.pw_uid
            and field('LocalAccount') == 'b true' and field('SystemAccount') == 'b false')
    admin = (field('AccountType') == 'i 1' and field('Locked') == 'b false'
             and field('PasswordMode') == 'i 0' and grp.getgrnam('sudo').gr_mem == [username])
    return user, admin


def session_ids():
    lines = command('loginctl', 'list-sessions', '--no-legend', '--no-pager').splitlines()
    keys = [line.split()[0] for line in lines]
    require(len(keys) == len(set(keys)) and all(re.fullmatch('[a-zA-Z0-9]+', key) for key in keys))
    return keys


def session_rows(keys):
    rows = []
    for key in keys:
        data = command('loginctl', 'show-session', key, '-p', 'Id', '-p', 'Class', '-p', 'Name',
                       '-p', 'Seat', '-p', 'Type', '-p', 'Remote', '-p', 'Active', '-p', 'Service',
                       '-p', 'LockedHint', '-p', 'User', '-p', 'TimestampMonotonic')
        props = dict(row.split('=', 1) for row in data.splitlines())
        require(props['Id'] == key)
        if props['Class'] not in ('manager', 'manager-early'):
            rows.append(props)
    return rows


def sessions():
    # GDM can remove a session between list-sessions and show-session.
    # Rebuild the whole observation on a changed list, never skip a row
    # or retry any input, account creation or logout.
    before = session_ids()
    for _ in range(3):
        try:
            rows = session_rows(before)
        except subprocess.CalledProcessError:
            after = session_ids()
            if before == after:
                raise
        else:
            after = session_ids()
            if before == after:
                return rows
        before = after
    raise ValueError()


def local(session, name, kind):
    return (session['Seat'] == 'seat0' and session['Name'] == name and session['Remote'] == 'no'
            and session['Class'] == kind and session['Type'] in ('wayland', 'x11')
            and session['Active'] == 'yes' and session['LockedHint'] == 'no'
            and session['Id'] == command('loginctl', 'show-seat', 'seat0', '-p', 'ActiveSession', '--value'))


def greeter():
    session, = sessions()
    require(local(session, WIZARD, 'greeter'))
    user = pwd.getpwnam(WIZARD)
    require(session['User'] == str(user.pw_uid) and 0 < user.pw_uid < 1000)
    return user, session['Id']


def wizard_phase(phase, username, binding, boot):
    user, seat = greeter()
    pid, bus = wizard_process(user)
    expected = identity(pid, bus, seat, boot)
    require(binding == expected if phase != 'prepare' else not binding)
    # Communicate with the wizard only as its own unprivileged user. All
    # subsequent account and seat observations run in the parent.
    child = os.fork()
    if child == 0:
        try:
            as_greeter(user, bus)
            wizard = Wizard(pid, lambda: require(identity(pid, bus, seat, boot) == expected))
            if phase == 'prepare':
                wizard.prepare(username)
            elif phase == 'submit':
                wizard.submit(username, expected)
            elif phase == 'finish':
                wizard.finish(expected)
            else:
                raise ValueError()
        except BaseException:
            os._exit(1)
        os._exit(0)
    require(os.waitpid(child, 0)[1] == 0)
    return expected


class PageChanging(Exception):
    pass


class Wizard:
    def __init__(self, pid, verify):
        import gi
        gi.require_version('Atspi', '2.0')
        from gi.repository import Atspi, Gio
        self.pid, self.verify, self.at = pid, verify, Atspi
        self.bus = Gio.bus_get_sync(Gio.BusType.SESSION, None)
        self.owner = self.bus_id('GetNameOwner', 'org.gnome.InitialSetup')
        address, = call(self.bus, 'org.a11y.Bus', '/org/a11y/bus', 'org.a11y.Bus', 'GetAddress')
        self.access = Gio.DBusConnection.new_for_address_sync(
            address, Gio.DBusConnectionFlags.AUTHENTICATION_CLIENT |
            Gio.DBusConnectionFlags.MESSAGE_BUS_CONNECTION, None, None)
        Atspi.set_timeout(1800, 3000)
        Atspi.init()
        # A pinned RDP connection can open before GTK has registered the
        # greeter. Wait only for this process and revalidate it throughout.
        # No input or page action is retried.
        for attempt in range(56):
            if attempt % 4 == 0:
                self.check()
            desktop = Atspi.get_desktop(0)
            apps = [p for p in self.children(desktop) if p and p.get_name() == WIZARD]
            if apps:
                self.app, = apps
                require(self.app.get_process_id() == pid)
                return
            wait(.25)
        raise ValueError()

    def bus_id(self, method, name):
        db = 'org.freedesktop.DBus'
        value, = call(self.bus, db, '/org/freedesktop/DBus', db, method, '(s)', (name,))
        return value

    def check(self):
        self.verify()
        require(self.bus_id('GetNameOwner', 'org.gnome.InitialSetup') == self.owner)
        require(self.bus_id('GetConnectionUnixProcessID', self.owner) == self.pid)
        m = 'org.gnome.Mutter.DisplayConfig'
        _, physical, logical, _ = call(self.bus, m, '/org/gnome/Mutter/DisplayConfig', m, 'GetCurrentState')
        # A physical display plus a virtual monitor often gives RDP only
        # wallpaper, while the real wizard is active on the other screen.
        require(len(logical) == len(physical) == 1 and physical[0][0][0].startswith('Meta-')
                and logical[0][0:2] == (0, 0) and logical[0][2] == 1.0)
        self.size, = [(mode[1], mode[2]) for mode in physical[0][1] if mode[6].get('is-current')]
        reg = 'org.a11y.atspi.Registry'
        listeners, = call(self.access, reg, '/org/a11y/atspi/registry', reg, 'GetRegisteredEvents')
        require(not listeners)

    @staticmethod
    def children(node):
        node.clear_cache()
        count = node.get_child_count()
        if count == -1:
            raise PageChanging()
        require(0 <= count <= 256)
        return [node.get_child_at_index(i) for i in range(count)]

    def states(self, node, *names):
        state = node.get_state_set()
        return all(state.contains(getattr(self.at.StateType, name)) for name in names)

    def tree(self, node, depth=0):
        if node is None:
            raise PageChanging()
        node.clear_cache()
        require(depth < 48 and node.get_process_id() == self.pid)
        if not self.states(node, 'VISIBLE', 'SHOWING'):
            return
        yield node
        for child in self.children(node):
            yield from self.tree(child, depth + 1)

    def page(self):
        # GTK may withdraw a child between enumeration and lookup. Only
        # retry a read of the same verified application, never an action.
        for _ in range(6):
            self.check()
            try:
                return self.read_page()
            except PageChanging:
                wait(.25)
        raise PageChanging()

    def read_page(self):
        frames = self.children(self.app)
        if not frames or frames == [None]:
            raise PageChanging()
        frame, = frames
        require(frame.get_role_name() == 'frame' and self.states(frame, 'ACTIVE', 'SHOWING', 'VISIBLE')
                and frame.get_name() in ('Initial Setup', '初始配置'))
        self.frame = frame
        self.nodes = list(self.tree(frame))
        self.labels = {p.get_name() for p in self.nodes if p.get_role_name() == 'label'}
        self.buttons = [p for p in self.nodes if p.get_role_name() == 'button']
        self.entries = [p for p in self.nodes if p.get_role_name() == 'text'
                        and 'EditableText' in p.get_interfaces()]
        return self.labels

    def click(self, button):
        require(self.states(button, 'VISIBLE', 'SHOWING', 'SENSITIVE'))
        index, = [i for i in range(button.get_n_actions()) if button.get_action_name(i) == 'click']
        require(button.do_action(index))

    def advance(self, allow_skip=False):
        names = {'Next', '前进(N)'}
        if allow_skip:
            names.update(('Skip', '跳过(S)'))
        button, = [p for p in self.buttons if p.get_name() in names]
        self.click(button)
        wait(.9)

    def prepare(self, username):
        for _ in range(16):
            if self.page() & {'Welcome', '欢迎'}:
                break
            wait(.35)
        require(self.labels & {'Welcome', '欢迎'} and all(
            p.get_character_count() == 0 for p in self.nodes if 'EditableText' in p.get_interfaces()))
        frame = self.frame.get_extents(self.at.CoordType.WINDOW)
        require((frame.width, frame.height) == (1024, 768))
        signal('visible')
        mode = receive()
        require((mode['Width'], mode['Height']) == self.size)
        require(self.page() & {'Welcome', '欢迎'})
        # Keep the selected language, layout and privacy switches. Never
        # search, choose a different language or join a network.
        self.advance()
        require(self.page() & {'Typing', '输入'})
        self.advance()
        if self.page() & {'Wi-Fi', 'Network', '网络'}:
            skip, = [b for b in self.buttons if b.get_name() in ('Skip', '跳过(S)')]
            self.click(skip)
            wait(.9)
            self.page()
        require(self.labels & {'Privacy', '隐私'})
        self.advance()
        if self.page() & {'Time Zone', '时区'}:
            self.zone()
            self.advance()
            self.page()
        require(self.labels & {'About You', '关于您'} and
                self.labels & {'Full Name', '全名(F)'} and self.labels & {'Username', '用户名(U)'})
        full, login = self.entries
        require(full.get_character_count() == login.get_character_count() == 0)
        require(all(not self.states(p, 'CHECKED') for p in self.nodes if p.get_role_name() == 'switch'))
        require(full.set_text_contents(username))
        wait(.75)
        read = lambda p: self.at.Text.get_text(p, 0, p.get_character_count())
        require(read(full) == username)
        if read(login) != username:
            require(login.set_text_contents(username))
            wait(.75)
        require(self.page() & {'About You', '关于您'} and self.entries == [full, login]
                and read(login) == read(full) == username)
        self.advance()
        self.password_fields(username, [0, 0])

    def password_fields(self, username, lengths):
        labels = self.page()
        require(labels & {'Password', '密码'} and
                labels & {'Set a Password for ' + username, '设置用户 ' + username + ' 的密码'})
        require(len(self.entries) == 2)
        # libadwaita exposes the children of masked password rows as
        # ordinary text. Never identify a receiver by role or focus alone.
        for i, field in enumerate(self.entries):
            row = field.get_parent().get_parent().get_parent()
            expected = (('Password Password', '密码(P) 密码(P)'),
                        ('Confirm Password Confirm Password', '确定密码(C) 确定密码(C)'))[i]
            require(row.get_role_name() == 'list item' and row.get_name() in expected
                    and field.get_attributes().get('keyshortcuts') == ('Alt+p', 'Alt+c')[i]
                    and self.states(field, 'SENSITIVE', 'EDITABLE')
                    and field.get_character_count() == lengths[i])
            reveal, = [p for p in self.tree(row) if p.get_role_name() == 'button']
            require(reveal.get_name() in ('Show Password', '显示密码') and
                    not self.states(reveal, 'CHECKED') and not self.states(reveal, 'PRESSED'))
        return self.entries

    def summary(self):
        require(self.page() & {'All done!', '全部搞定！'} and not self.entries)
        start, = [p for p in self.buttons if p.get_name().startswith(('Start Using ', '开始使用 '))]
        return start

    def submit(self, username, binding):
        lengths = [0, 0]
        entries = self.password_fields(username, lengths)
        setup_empty(username)
        signal('password', binding=binding)
        value = receive()
        require(isinstance(value, str) and 0 < len(value) <= 256)
        for i, field in enumerate(entries):
            require(self.password_fields(username, lengths) == entries)
            require(field.set_text_contents(value))
            lengths[i] = len(value)
            wait(.5)
        del value
        wait(.6)
        require(self.password_fields(username, lengths) == entries)
        setup_empty(username)
        # Recheck the station lease, boot and session immediately before
        # the irreversible page transition. EOF means no submission.
        signal('commit', binding=binding)
        require(receive() is True and self.password_fields(username, lengths) == entries)
        setup_empty(username)
        # This is the one and only submit. Entering Summary starts the
        # save, even if the remote client disconnects before Start Using.
        self.advance()
        for _ in range(18):
            wait(.5)
            try:
                if self.page() & {'All done!', '全部搞定！'}:
                    self.summary()
                    return
            except PageChanging:
                # During the final page animation a child can disappear.
                # Re-read only. Never click or send the password again.
                pass
        raise ValueError()

    def finish(self, binding):
        start = self.summary()
        signal('start', binding=binding)
        require(receive() is True and self.summary() == start)
        self.click(start)

    def zone(self):
        # On an offline ordinary image the required map has no city.
        # Use only the existing image zone in the verified single-screen
        # layout. An incomplete search or a highlighted result is not a
        # selected zone. No geolocation or personal settings are changed.
        require(command('timedatectl', 'show', '-p', 'Timezone', '--value') == 'Asia/Shanghai')
        next_button, = [p for p in self.buttons if p.get_name() in ('Next', '前进(N)')]
        if not self.states(next_button, 'SENSITIVE'):
            entry, = self.entries
            require(entry.get_character_count() == 0 and self.size == (1280, 800))
            frame = self.frame.get_extents(self.at.CoordType.WINDOW)
            require((frame.width, frame.height) == (1024, 768))
            areas = [p.get_extents(self.at.CoordType.WINDOW) for p in self.nodes
                     if p.get_role_name() == 'grouping' and 'Component' in p.get_interfaces()]
            area, = [a for a in areas if a.width == 802 and 380 <= a.height <= 430
                     and a.x == 111 and 295 <= a.y <= 345]
            # Coordinates of the current zone on GNOME's map, relative to
            # the widget, never an arbitrary pointer target from the API.
            self.check()
            signal('timezone', x=128 + area.x + round(.804 * area.width),
                   y=32 + area.y + round(.465 * area.height))
            require(receive() is True)
            wait(1.25)
        require(self.page() & {'Time Zone', '时区'})
        require(command('timedatectl', 'show', '-p', 'Timezone', '--value') == 'Asia/Shanghai')


def snapshot(user, binding):
    rows = sessions()
    if len(rows) == 1 and local(rows[0], 'Debian-gdm', 'greeter') and gdm_finished():
        return True, 'empty', None
    if (len(rows) == 1 and local(rows[0], WIZARD, 'greeter')
            and completed_setup(rows[0]['Id'], binding)):
        return True, 'empty', None
    users = [row for row in rows if row['Class'] == 'user']
    if len(users) == 1 and local(users[0], user.pw_name, 'user'):
        row = users[0]
        require(row['User'] == str(user.pw_uid) and row['Service'] in ('gdm-password', 'gdm-autologin'))
        for other in rows:
            if other is not row:
                require(other['Class'] == 'greeter' and other['Name'] in (WIZARD, 'Debian-gdm')
                        and other['Seat'] == 'seat0' and other['Active'] == 'no')
        return False, 'active', row
    return False, 'unknown', None


def session_ready(user):
    # Do not activate a replacement session manager or ask GNOME to
    # log out while a client is already inhibiting logout.
    def check(*args):
        return command('busctl', '--user', '--auto-start=no', 'call', 'org.gnome.SessionManager',
                       '/org/gnome/SessionManager', 'org.gnome.SessionManager', *args, user=user)
    try:
        command('systemctl', '--user', 'is-active', '--quiet', 'graphical-session.target', user=user)
        return check('IsSessionRunning') == 'b true' and check('IsInhibited', 'u', '1') == 'b false'
    except subprocess.CalledProcessError:
        return False


def settle(user, binding):
    # A client disconnect or an empty moment during GDM handover proves
    # neither a completed wizard nor an empty desktop. Require stable GDM.
    stable = 0
    logged_out = False
    current = None
    ready = None
    deadline = time.monotonic() + 46
    while time.monotonic() < deadline:
        time.sleep(.6)
        closed, state, row = snapshot(user, binding)
        if row is None:
            ready = None
        if closed and state == 'empty':
            stable += 1
            if stable >= 3:
                return
            continue
        stable = 0
        if row is None:
            continue
        if current is None:
            current = row
        require(row == current)
        if logged_out:
            continue
        if not session_ready(user):
            ready = None
            continue
        # GDM can keep the first greeter while finishing the switch to
        # the new local user. Wait past that transition, rechecking the
        # same session throughout, before asking GNOME to log out.
        if ready is None:
            ready = time.monotonic()
        if time.monotonic() - ready < 20:
            continue
        # The only eligible logout is the one fresh, local, unlocked
        # session of the new user. Never resume or force a session.
        require(account_status(user.pw_name, str(user.pw_uid))[1])
        signal('logout', binding=binding)
        require(receive() is True and snapshot(user, binding)[2] == current and session_ready(user))
        logged_out = True
        command('gnome-session-quit', '--logout', '--no-prompt', user=user)
    # A final isolated observation cannot replace the stability interval.
    raise ValueError()


def run():
    phase, username, binding, uid, boot = receive()
    require(phase in ('prepare', 'submit', 'finish', 'observe') and os.geteuid() == 0
            and Path('/proc/sys/kernel/random/boot_id').read_text().strip() == boot
            and re.fullmatch(r'[a-z_][a-z0-9_-]{0,31}', username)
            and 'ID=debian' in Path('/etc/os-release').read_text().splitlines())
    if phase in ('prepare', 'submit'):
        setup_empty(username)
        binding = wizard_phase(phase, username, binding, boot)
        if phase == 'prepare':
            setup_empty(username)
            signal('done', binding=binding, result={'status': 'ready'})
            return
    if phase == 'finish':
        user, admin = account_status(username, uid)
        require(admin and uid)
        wizard_phase(phase, username, binding, boot)
        settle(user, binding)
    # A read-only observation can salvage an incomplete receipt. It never
    # presses a button, logs anyone out, or upgrades a run to a success.
    for i in range(15):
        try:
            user, admin = account_status(username, uid)
            if admin or phase != 'submit' or i == 14:
                break
        except (OSError, ValueError, subprocess.CalledProcessError):
            if i == 14:
                raise
        time.sleep(.4)
    closed, session, _ = snapshot(user, binding)
    status = {'submit': 'created', 'finish': 'finished', 'observe': 'observed'}[phase]
    signal('done', binding=binding, result=dict(status=status, uid=str(user.pw_uid),
           account_confirmed=True, administrator_confirmed=admin,
           wizard_closed=closed, session_state=session))


if __name__ == '__main__':
    try:
        run()
    except BaseException:
        # Exception strings, command output, private addresses and account
        # details must not be returned to the workstation.
        signal('stop')
