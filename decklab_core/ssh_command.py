"""Open a noninteractive SSH channel to the board verified on the station's USB link."""
import base64
from contextlib import closing, contextmanager, suppress
from ipaddress import ip_address
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

from .board_cases import BOOT_ID, READ_IDENTITY, adb_command
from .session_base import ssh_address, valid_ssh_user, valid_ssh_password
from .ssh_exec_native import NativeSshCommandChannel
from .tasks import TaskError


class LoginDenied(TaskError):
    pass


class SSHDispatchUncertain(ConnectionError):
    pass


def _rejected_login(saved):
    if saved:
        return TaskError('板卡拒绝了 DeckLab 已保存的 SSH 账号，请在本板的 SSH 设置中重新连接并保存', 409)
    return LoginDenied('板卡拒绝了本次 SSH 登录，请检查账号及 sshd 的登录策略', 409)


SSH_PORT = 22


class SSHCommandStream:
    def __init__(self, receive):
        self.read1 = receive

    def __enter__(self):
        return self

    def __exit__(self, *_):
        pass


class SSHCommandInput:
    def __init__(self, channel):
        self.channel = channel

    def write(self, data):
        self.channel.sendall(data)

    def flush(self):
        pass

    def close(self):
        self.channel.shutdown_write()


class WindowsSSHCommand:
    """Expose a Paramiko exec channel to the existing command receipt reader."""
    def __init__(self, client, command, source):
        channel = client.get_transport().open_session(timeout=5)
        self.channel = channel
        self.returncode = None
        self.stdout = SSHCommandStream(channel.recv)
        self.stderr = SSHCommandStream(channel.recv_stderr)
        try:
            channel.exec_command(command)
            if source == subprocess.DEVNULL:
                channel.shutdown_write()
            elif source == subprocess.PIPE:
                self.stdin = SSHCommandInput(channel)
            else:
                threading.Thread(target=self.send_input, args=(source,), daemon=True).start()
        except BaseException as error:
            with suppress(Exception):
                channel.close()
            if isinstance(error, Exception):
                raise SSHDispatchUncertain('SSH exec was not confirmed') from error
            raise

    def send_input(self, source):
        try:
            while data := source.read(32768):
                self.channel.sendall(data)
            self.channel.shutdown_write()
        except (OSError, ValueError):
            self.channel.close()

    def poll(self):
        if self.returncode is None and self.channel.exit_status_ready():
            self.returncode = self.channel.recv_exit_status()
        return self.returncode

    def kill(self):
        self.channel.close()

    def wait(self):
        self.returncode = self.channel.recv_exit_status()
        return self.returncode


@contextmanager
def windows_channel(address, keys, user, password, saved):
    import paramiko

    hostname = 'board' if SSH_PORT == 22 else f'[board]:{SSH_PORT}'
    with paramiko.SSHClient() as client:
        for kind, value in keys:
            try:
                key = paramiko.PKey.from_type_string(kind, base64.b64decode(value, validate=True))
            except (ValueError, paramiko.SSHException):
                continue
            client.get_host_keys().add(hostname, kind, key)
        if not client.get_host_keys():
            raise TaskError('未读到与本板身份匹配的 SSH 主机公钥', 409)
        try:
            connection = socket.create_connection((address, SSH_PORT), timeout=5)
            try:
                client.connect('board', SSH_PORT, username=user, password=password, sock=connection,
                               look_for_keys=False, allow_agent=False, timeout=5,
                               banner_timeout=5, auth_timeout=5, channel_timeout=5)
                yield client
            finally:
                client.close()
                connection.close()
        except paramiko.AuthenticationException:
            raise _rejected_login(saved) from None
        except (OSError, paramiko.SSHException):
            raise TaskError('无法建立经主机公钥验证的 SSH 连接', 409) from None


def serial_ssh_identity(device, actor, client, connection):
    """Read public keys and boot ID from the leased console before network login."""
    command = (READ_IDENTITY + '\nif [ "$serial" = ' + shlex.quote(device.serial) +
               ' ]; then printf "BOOT=%s\\n" "$(cat /proc/sys/kernel/random/boot_id)"; '
               'cat /etc/ssh/ssh_host_*_key.pub; fi')
    with device.transactions.actor_scope(actor, client):
        ok, output = device._run_cmd(command, timeout=15, expected_connection=connection)
    boot = re.findall(r'^BOOT=([0-9a-f-]+)$', output.replace('\r', ''), re.M) if ok else []
    if len(boot) != 1 or not BOOT_ID.fullmatch(boot[0]):
        raise TaskError('无法经本板串口核实 SSH 主机身份和启动编号', 409)
    return {'boot_id': boot[0], 'host_keys': output}


def board_login(manager, device, serial, login=None):
    owner = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
    saved = (owner.board_ssh_login(serial) if getattr(owner, 'supports_transfer', False)
             else manager.store.get_ssh_credentials(serial))
    if saved:
        user, password = saved['ssh_user'], saved['ssh_password']
    elif login is not None:
        user, password = login['user'], login['password']
    else:
        family = device.login_os_family()
        profile = device.login_profile(family)
        if device._needs_ssh_credentials(family, profile):
            raise TaskError('请先在本板的 SSH 设置保存登录信息', 409)
        user, password = profile.ssh_user, profile.ssh_password
    if not valid_ssh_user(user) or not valid_ssh_password(password):
        raise TaskError('本板 SSH 登录信息无效', 409)
    return user, password, bool(saved)


@contextmanager
def command_channel(operation, endpoint, context):
    device = operation.device
    address = ssh_address(device.probe_info)
    credentials = board_login(operation.manager, device, operation.serial, operation.ssh_login)
    # Learn public host keys over the identity-checked wire before offering a
    # password to a network address that DHCP may have reassigned.
    if endpoint is None:
        key_text = operation.serial_host_keys
    else:
        probe = READ_IDENTITY + '\n[ "$serial" = ' + shlex.quote(operation.serial) + \
            ' ] && [ "$(cat /proc/sys/kernel/random/boot_id)" = ' + shlex.quote(operation.boot_id) + \
            ' ] && cat /etc/ssh/ssh_host_*_key.pub'
        try:
            response = adb_command(operation.executable, '-t', endpoint, 'shell', '-T', probe)
        except (OSError, subprocess.TimeoutExpired) as error:
            raise TaskError('无法通过已绑定的 USB 连接核对 SSH 主机公钥', 409) from error
        key_text = response.stdout if response.returncode == 0 else ''
    with verified_channel(address, key_text, credentials, context.check, use_native=True) as channel:
        yield channel


@contextmanager
def verified_channel(address, key_text, credentials, check, *, use_native=False):
    try:
        address = str(ip_address(address))
    except ValueError:
        raise TaskError('本板暂无可用的 SSH 地址', 409) from None
    user, password, saved = credentials
    keys = [parts[:2] for line in key_text.splitlines() if len(parts := line.split()) >= 2
            and re.fullmatch(r'[a-zA-Z0-9@._-]+', parts[0])
            and re.fullmatch(r'[A-Za-z0-9+/=]+', parts[1])]
    if not keys:
        raise TaskError('未读到与本板身份匹配的 SSH 主机公钥', 409)
    if use_native:
        try:
            binary = NativeSshCommandChannel.gateway()
        except (OSError, RuntimeError):
            raise TaskError('控制机无法准备原生 SSH 命令组件', 409) from None
        if binary is not None:
            try:
                channel = NativeSshCommandChannel.prepare(binary, address, SSH_PORT, user, password, keys, check)
            except OSError:
                raise TaskError('无法建立经主机公钥验证的 SSH 连接', 409) from None
            if channel is None:
                raise _rejected_login(saved)
            with closing(channel):
                check()
                yield channel
            return
    if sys.platform == 'win32':
        check()
        with windows_channel(address, keys, user, password, saved) as client:
            yield client
        return
    if not shutil.which('sshpass') or not shutil.which('ssh'):
        raise TaskError('控制机缺少 OpenSSH 或 sshpass', 409)
    with tempfile.TemporaryDirectory(prefix='decklab-ssh-') as tmp:
        known = Path(tmp, 'known_hosts')
        known.write_text(''.join('board ' + ' '.join(key) + '\n' for key in keys), encoding='ascii')
        base = ['ssh', '-p', str(SSH_PORT), '-F', '/dev/null', '-S', str(Path(tmp, 'socket')), '-o', 'HostKeyAlias=board',
                '-o', 'StrictHostKeyChecking=yes', '-o', 'UserKnownHostsFile=' + str(known),
                '-o', 'GlobalKnownHostsFile=/dev/null', '-o', 'UpdateHostKeys=no',
                '-o', 'PubkeyAuthentication=no', '-o', 'NumberOfPasswordPrompts=1',
                '-o', 'ConnectTimeout=5', '-o', 'LogLevel=ERROR']
        destination = user + '@' + address
        check()
        with subprocess.Popen(['sshpass', '-e', *base, '-M', '-N', destination], stdin=subprocess.DEVNULL,
                              stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
                              env={**os.environ, 'LC_ALL': 'C', 'SSHPASS': password}, start_new_session=True) as master:
            try:
                deadline = time.monotonic() + 7
                while not Path(tmp, 'socket').is_socket():
                    check()
                    status = master.poll()
                    if status is not None:
                        diagnostic = master.stderr.read(8192).lower()
                        if status == 5 or b'permission denied' in diagnostic:
                            raise _rejected_login(saved)
                        raise TaskError('无法建立经主机公钥验证的 SSH 连接', 409)
                    if time.monotonic() >= deadline:
                        raise TaskError('本板 SSH 连接或认证失败，请核对 SSH 设置与服务状态', 409)
                    time.sleep(0.05)
                # Refuse a fresh network login if the authenticated master died.
                yield [*base, '-o', 'ProxyCommand=false', '-T', destination]
            finally:
                try:
                    os.killpg(master.pid, signal.SIGTERM)
                except ProcessLookupError:
                    pass
                try:
                    master.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    try:
                        os.killpg(master.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
