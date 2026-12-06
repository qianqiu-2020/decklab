"""Deterministic Debian GNOME login checks. The test password never reaches the model."""
from base64 import b64decode
import hashlib
import json
from pathlib import Path
import re
import secrets
import shlex
import time

from . import visual_frames
from .device_agent import AgentError
from .legacy_components import LOGIN_ACTIONS
from .visual_fixtures import ACCOUNT, BOOT_ID, FixtureOutcomeUnknown
from .web_settings import _atomic

# Rejection needs the greeter, then the successful login supplies the desktop
# for locking or logging out. An individual action can also establish its own session.
REJECT, LOGIN, UNLOCK, LOGOUT = LOGIN_ACTIONS
GDM_LOG = 'journalctl -b --no-pager -q -o json _COMM=gdm-session-wor'
PAM_FAILURE = r'pam_unix\(gdm-password:auth\): authentication failure'
LOGIN_STATE = """set -eu
export LC_ALL=C
grep -qx 'ID=debian' /etc/os-release
test -x /usr/bin/gnome-shell
cat /proc/sys/kernel/random/boot_id
getent passwd {user} | cut -d: -f3
busctl --system --json=short call org.freedesktop.Accounts /org/freedesktop/Accounts org.freedesktop.Accounts ListCachedUsers
loginctl list-sessions --no-legend | awk '{{print $1}}' | while IFS= read -r session; do
  loginctl show-session "$session" -p Id -p Name -p Remote -p Class -p Type -p Active -p LockedHint || continue
  printf '\n'
done
"""
GNOME_READY = (
    'systemctl --user is-active --quiet graphical-session.target || exit 0; '
    'busctl --user --timeout=2s call org.gnome.SessionManager /org/gnome/SessionManager '
    'org.gnome.SessionManager IsSessionRunning 2>/dev/null || true'
)


def _account_path(base, serial):
    key = hashlib.sha256(serial.encode()).hexdigest()
    return Path(base) / 'visual-login-accounts' / (key + '.json')


def account_revision(base, serial):
    """Identify an atomic file replacement without hashing the stored password."""
    try:
        stat = _account_path(base, serial).stat()
    except FileNotFoundError:
        return ''
    identity = (stat.st_dev, stat.st_ino, stat.st_mtime_ns, stat.st_ctime_ns)
    return hashlib.sha256(repr(identity).encode('ascii')).hexdigest()


def load_account(base, serial):
    try:
        account = json.loads(_account_path(base, serial).read_bytes())
    except FileNotFoundError:
        return None
    if not valid_account(account):
        raise AgentError('专用登录账号配置无效', 503)
    return account


def valid_account(account):
    return (isinstance(account, dict) and set(account) == {'username', 'password', 'allow_mcp'}
            and isinstance(account['username'], str) and ACCOUNT.fullmatch(account['username'])
            and isinstance(account['password'], str) and 1 <= len(account['password']) <= 256
            and account['password'].isprintable() and type(account['allow_mcp']) is bool)


def save_account(base, serial, account):
    path = _account_path(base, serial)
    if account is None:
        path.unlink(missing_ok=True)
        return
    if not valid_account(account):
        raise AgentError('请填写专用测试用户名和口令', 400)
    _atomic(path, json.dumps(account, ensure_ascii=False).encode())


def public_account(account):
    return dict(username=account['username'] if account else '', password_saved=bool(account),
                allow_mcp=account['allow_mcp'] if account else False)


def parse_state(stdout):
    boot, uid, accounts, *rows = stdout.splitlines()
    if not BOOT_ID.fullmatch(boot) or not uid.isdecimal() or int(uid) < 1000:
        raise AgentError('板上启动编号或测试账号不符合条件')
    if json.loads(accounts).get('data') != [[f'/org/freedesktop/Accounts/User{uid}']]:
        raise AgentError('GNOME 登录页必须只列出已配置的专用测试账号')
    sessions = [dict(line.split('=', 1) for line in row.splitlines())
                for row in '\n'.join(rows).strip().split('\n\n') if row]
    return boot, sessions


def graphical_sessions(rows):
    return [row for row in rows if row.get('Class') == 'user' and row.get('Type') in ('wayland', 'x11')]


def greeter(rows):
    return any(row.get('Class') == 'greeter' and row.get('Type') == 'wayland'
               and row.get('Remote') == 'yes' and row.get('Active') == 'yes' for row in rows)


def image_pixels(frame):
    try:
        return b64decode(frame['image'], validate=True)
    except ValueError as error:
        raise AgentError('无法校验登录截图的格式或尺寸') from error


def prompt_changed(before, after, fraction):
    try:
        return visual_frames.prompt_changed(before, after, fraction)
    except ImportError as error:
        raise AgentError('控制机缺少登录画面核对所需的图像组件') from error
    except (OSError, ValueError) as error:
        raise AgentError('无法校验登录截图的格式或尺寸') from error


class LoginRun:
    def __init__(self, account, desktop, backend):
        self.user, self.password = account['username'], account['password']
        self.desktop, self.backend = desktop, backend
        self.boot, self.session = '', ''
        self.before = None
        self.event = lambda row: None
        self.observe = lambda frame, decision: None
        self.unconfirmed = False

    def command(self, script, step):
        try:
            return self.backend.command(script, step)
        except FixtureOutcomeUnknown:
            self.unconfirmed = True
            raise

    def state(self):
        boot, rows = parse_state(self.command(LOGIN_STATE.format(user=shlex.quote(self.user)), 'gnome-session-state'))
        if self.boot and self.boot != boot:
            raise AgentError('板卡启动编号已改变，已停止登录用例')
        self.boot = boot
        return rows

    def active(self, rows, locked, session=''):
        matches = [row['Id'] for row in graphical_sessions(rows) if row.get('Name') == self.user
                   and row.get('Type') == 'wayland' and row.get('Remote') == 'yes' and row.get('Active') == 'yes'
                   and row.get('LockedHint') == locked and (not session or row.get('Id') == session)]
        return matches[0] if len(matches) == 1 else None

    @staticmethod
    def wait(check, message, timeout=20):
        deadline = time.monotonic() + timeout
        while True:
            result = check()
            if result:
                return result
            if time.monotonic() >= deadline:
                raise AgentError(message)
            time.sleep(.5)

    def frame(self):
        return self.desktop.capture()

    def wait_screen(self, before, message, fraction=.01):
        reference = image_pixels(before)
        last_unchanged = None

        def check():
            nonlocal last_unchanged
            frame = self.frame()
            encoded = frame['image']
            if encoded == last_unchanged:
                return None
            current = reference if encoded == before['image'] else image_pixels(frame)
            if prompt_changed(reference, current, fraction):
                return frame
            last_unchanged = encoded
            return None

        return self.wait(check, message)

    def input_receipt(self, label, receipt, decision):
        self.event(dict(receipt, tool=label, step=receipt['request_id'], phase='tool-end',
                        ok=receipt.get('outcome') == 'acknowledged', decision=decision))
        if receipt.get('state') != 'completed' or receipt.get('outcome') != 'acknowledged':
            self.unconfirmed = self.desktop.input_unconfirmed
            raise AgentError('本轮桌面输入未确认，请核对原任务')

    def key(self, frame, *keys, decision, retain=True):
        if retain:
            self.observe(frame, decision)
        self.input_receipt('press_desktop_key', self.desktop.input('press_desktop_key',
                           {'frame_id': frame['frame']['id'], 'keys': list(keys)}), decision)

    def authenticate(self, password):
        self.observe(self.frame(), '核对输入口令前的 GNOME 提示。')
        self.input_receipt('login_secret', self.desktop.login_secret(password), '在专用账号的口令提示中输入口令。')
        # Never archive the frame between entering and submitting the secret.
        self.key(self.frame(), 'Return', decision='提交口令，等待 GNOME 验证。', retain=False)

    def prompt(self):
        if graphical_sessions(self.state()):
            raise AgentError('板上已有图形用户会话，请先退出专用账号的桌面')
        self.desktop.open_reserved(system_login=True)
        self.wait(lambda: greeter(self.state()), '板上未出现已核验的 GNOME 系统登录页')
        picker = self.frame()
        self.key(picker, 'Return', decision='选择专用测试账号。')
        prompt = self.wait_screen(picker, '桌面未显示可核对的登录口令提示')
        if not greeter(self.state()):
            raise AgentError('系统登录页已退出')
        return prompt

    def user_shell(self, command, step):
        user, boot, session = map(shlex.quote, (self.user, self.boot, self.session))
        script = (f'set -eu; user={user}; session={session}; '
                  f'test "$(cat /proc/sys/kernel/random/boot_id)" = {boot}; '
                  'test "$(loginctl show-session "$session" -p Name --value)" = "$user"; '
                  'test "$(loginctl show-session "$session" -p Remote --value)" = yes; '
                  'test "$(loginctl show-session "$session" -p Active --value)" = yes; '
                  'uid=$(id -u "$user"); runuser -u "$user" -- env XDG_RUNTIME_DIR="/run/user/$uid" '
                  'DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" ' + command)
        return self.command(script, step)

    def sign_in(self):
        prompt = self.prompt()
        self.before = prompt
        self.authenticate(self.password)
        self.session = self.wait(lambda: self.active(self.state(), 'no'), '未建立新的 GNOME 用户会话')
        self.wait(lambda: self.user_shell('sh -c ' + shlex.quote(GNOME_READY), 'gnome-desktop-ready').strip() == 'b true',
                  'GNOME 用户桌面尚未就绪')
        return self.wait_screen(prompt, '远程桌面画面尚未就绪')

    def reject(self):
        prompt = self.prompt()
        self.before = prompt
        logs = self.command(GDM_LOG + ' -n 1 --output-fields=SYSLOG_IDENTIFIER', 'gnome-journal-cursor')
        cursor = json.loads(logs).get('__CURSOR')
        if not isinstance(cursor, str) or not cursor or len(cursor) > 256:
            raise AgentError('无法核对本轮 GDM 日志起点')
        wrong = secrets.token_urlsafe(16)
        self.authenticate(wrong if wrong != self.password else wrong + '_')
        command = (GDM_LOG + ' --no-tail --output-fields=MESSAGE --after-cursor=' + shlex.quote(cursor)
                   + ' --grep=' + shlex.quote(PAM_FAILURE) + ' || test "$?" -eq 1')
        account = re.compile(r'(?:^|\s)user=' + re.escape(self.user) + r'(?:\s|$)')

        def rejected():
            rows = self.state()
            if graphical_sessions(rows):
                raise AgentError('输入错误口令后出现图形用户会话')
            if not greeter(rows):
                return False
            for line in self.command(command, 'gnome-password-rejected').splitlines():
                row = json.loads(line)
                message = row.get('MESSAGE', '')
                if row.get('__CURSOR') and re.search(PAM_FAILURE, message) and account.search(message):
                    return True
            return False

        self.wait(rejected, '本轮 GDM 没有返回可核对的口令拒绝事件')
        frame = self.wait_screen(prompt, 'GDM 拒绝了口令，登录画面尚未显示提示', fraction=.002)
        self.close_session()
        return frame, 'GDM 拒绝了本轮错误口令，且未创建图形用户会话。'

    def unlock(self):
        self.key(self.frame(), 'Super_L', 'l', decision='锁定当前 GNOME 会话。')
        self.wait(lambda: self.active(self.state(), 'yes', self.session), 'GNOME 会话未进入锁屏')
        locked = self.frame()
        self.key(locked, 'Escape', decision='打开解锁口令提示。')
        prompt = self.wait_screen(locked, '桌面未显示可核对的解锁提示')
        self.before = prompt
        if not self.active(self.state(), 'yes', self.session):
            raise AgentError('原桌面已退出锁屏状态')
        self.authenticate(self.password)
        self.wait(lambda: self.active(self.state(), 'no', self.session), '原 GNOME 会话没有恢复为未锁定')
        return self.wait_screen(prompt, '解锁后的画面尚未就绪'), '原 GNOME 会话锁定后，用专用口令恢复了同一桌面。'

    def relogin(self):
        before = self.frame()
        original = self.session
        self.user_shell('gnome-session-quit --logout', 'gnome-logout')
        confirm = self.wait_screen(before, '桌面尚未显示注销确认')
        if not self.active(self.state(), 'no', original):
            raise AgentError('待注销的 GNOME 会话已改变')
        self.key(confirm, 'Tab', decision='把焦点移到注销确认按钮。')
        focused = self.wait_screen(confirm, '注销确认按钮焦点尚未切换', fraction=.001)
        self.key(focused, 'Return', decision='确认注销，返回系统登录页。')
        self.wait(lambda: not graphical_sessions(self.state()), '原 GNOME 会话尚未退出', timeout=75)
        self.close_session()
        frame = self.sign_in()
        self.before = before
        if original == self.session:
            raise AgentError('重新登录没有建立不同的 GNOME 会话')
        return frame, '原 GNOME 会话退出，系统回到登录页并建立了新的用户会话。'

    def execute(self, action):
        if action not in LOGIN_ACTIONS:
            raise AgentError('不支持此 GNOME 登录动作')
        self.before = None
        if action == REJECT:
            return self.reject()
        if action == LOGIN:
            return self.sign_in(), 'GNOME 建立了专用账号的活动 Wayland 会话，并显示了用户桌面。'
        if not self.session:
            self.sign_in()
        elif not self.active(self.state(), 'no', self.session):
            raise AgentError('本轮登录的 GNOME 会话已改变')
        return self.unlock() if action == UNLOCK else self.relogin()

    def checked_desktop(self):
        if (not self.session or not self.desktop.session_id
                or not self.active(self.state(), 'no', self.session)):
            raise AgentError('原 GNOME 会话已退出、锁定或改变，已停止后续桌面用例')
        return self.boot, self.session

    def close_session(self):
        if self.desktop.session_id:
            if not self.desktop.close():
                self.unconfirmed = True
                raise AgentError('本轮系统登录桌面未确认关闭')
            self.desktop.session_id = ''
