"""Manual Linux UART recovery with one durable request and one physical attempt."""
import errno
import os
from pathlib import Path
import re
import subprocess
import sys
import time

from .request_client import request_client_id, valid_client_id
from .config import BY_PATH, RESCUE_BIN
from .results import response
from .serial_rescue import snapshot_serial_rescue
from .tasks import RegistryUnavailable, TASK_ID, TaskCancelled, TaskError
from .transactions import TransactionError, transactions_for


def _receipt(status, note, requires_setup=False):
    hint = ''
    if requires_setup:
        hint = '请检查当前版本的 decklab-rescue、/etc/sudoers.d/decklab-rescue 和采集器日志。'
    return dict(ok=status == 'rebound', recovered=False, status=status, note=note, hint=hint,
                requires_setup=requires_setup, mode='rebind')


def run_guarded_rebind(target):
    command = [RESCUE_BIN, *target.helper_arguments()]
    use_sudo = os.geteuid() != 0
    if use_sudo:
        command[:0] = ['sudo', '-n']
    if not Path(RESCUE_BIN).is_file():
        return 'not-issued', '工位未安装串口恢复辅助程序', True
    environment = dict(os.environ, LC_ALL='C')
    try:
        reply = subprocess.run(command, capture_output=True, encoding='utf-8', errors='replace',
                               timeout=25, env=environment)
    except (FileNotFoundError, PermissionError):
        return 'not-issued', '无法启动串口恢复辅助程序', True
    except (OSError, subprocess.TimeoutExpired):
        return 'unknown', '辅助程序未返回完整结果，请核对原 USB 设备', False
    if reply.returncode == 0 and reply.stdout.splitlines() == ['unbind: ok', 'bind: ok']:
        return 'rebound', 'USB 软拔插步骤已完成', False
    if reply.returncode == 4:
        return 'not-issued', '原串口或 USB 设备已变化，未执行重连', False
    if reply.returncode == 2 or (use_sudo and reply.returncode == 1 and not reply.stdout
            and reply.stderr.startswith('sudo:') and any(text in reply.stderr for text in
            ('a password is required', 'not allowed to execute', 'is not in the sudoers file'))):
        return 'not-issued', '工位的串口恢复辅助程序或服务权限需要更新', True
    return 'unknown', 'USB 软拔插结果未确认，请核对原 USB 设备', False


def _check_attachment(manager, device, serial, connection, stop):
    with manager.lock:
        if (manager.stopping.is_set() or not device.present or stop.is_set()
                or manager.devices.get(device.by_path) is not device or device.stop is not stop
                or device.connection_id != connection or device.serial != serial
                or serial and (device.board is None or device.board.connection is not device)):
            raise TaskError('串口连接已变化，未执行重连', 409)


def _run(manager, device, target, serial, connection, stop, client, context):
    transactions = transactions_for(device)
    attachment = Path(BY_PATH) / device.by_path

    def check():
        context.check()
        _check_attachment(manager, device, serial, connection, stop)
        if snapshot_serial_rescue(attachment, device.dev, device.identity) != target:
            raise TaskError('原串口或 USB 设备已变化，未执行重连', 409)

    dispatched = False
    try:
        with transactions.actor_scope('web', client), transactions.task_scope(
                context.cancelled, connection, stop, task_id=context.id):
            with transactions.begin('usb-recovery', 35, require_open=False, expected_connection=connection,
                                    exclusive_board=True) as lease:
                with manager.exclusive_serial(device, check, manual_rescue=True):
                    with device.write_lock:
                        check()
                        context.issued()
                        # Acknowledging the journal may take time. Validate its
                        # original generation again before starting the helper.
                        check()
                        device.last_rescue = time.time()
                        lease.input_written = True
                        dispatched = True
                        status, note, requires_setup = run_guarded_rebind(target)
                device.rescue_note = note
                if status == 'rebound':
                    device.fail_count = 0
                # The capture stays paused until this completion is durable.
                # Report only the helper result here; device state tracks capture.
                return _receipt(status, note, requires_setup)
    except (RegistryUnavailable, TaskCancelled):
        raise
    except (TaskError, TransactionError, OSError) as error:
        # Errors before helper execution are known not to have touched sysfs.
        # Leave a failed effect receipt if an unexpected post-dispatch error
        # escapes the helper instead of classifying it as not issued.
        if dispatched or getattr(error, 'code', '') == 'cancelled':
            raise
        if isinstance(error, OSError):
            return _receipt('not-issued', '原串口或 USB 设备已变化，未执行重连')
        return _receipt('not-issued', ' '.join(str(error).split())[:512])


def _reply(tasks, task, asynchronous):
    if asynchronous:
        return response(202, {'ok': True, 'task': task})
    # Cached old Web assets still expect the synchronous result contract.
    with tasks._lock:
        active = tasks._active.get(task['id'])
    if active:
        active[1].join(timeout=32)
    task = tasks.store.get(task['id'])
    if task['state'] in ('queued', 'running'):
        result = _receipt('unknown', '仍在确认原串口重连。任务编号 ' + task['id'])
    else:
        result = task.get('result') or {}
    if 'ok' not in result:
        status = 'unknown' if task.get('outcome') == 'unknown' else 'not-issued'
        result = _receipt(status, task.get('error') or '请查看原任务并核对串口状态')
    result = dict(result)
    result.pop('status', None)
    return response(200, result)


def start(manager, payload):
    if not sys.platform.startswith('linux'):
        result = _receipt('not-issued', 'Windows 不支持 Linux USB 自愈')
        result.pop('status')
        return response(200, result)
    serial = payload.get('serial', '')
    connection = payload.get('connection_id', '')
    client = request_client_id(payload)
    asynchronous = 'request_id' in payload
    request_id = payload.get('request_id') if asynchronous else 'serial-rescue-' + str(connection)
    if (set(payload) - {'key', 'serial', 'connection_id', 'mode', 'actor', 'client_id', 'request_id'}
            or payload.get('mode', 'rebind') != 'rebind'
            or not isinstance(connection, str) or not TASK_ID.fullmatch(connection)
            or not isinstance(serial, str) or len(serial.encode()) > 100
            or not isinstance(payload.get('key'), str) or not payload['key'] or len(payload['key']) > 512
            or not valid_client_id(client)
            or not isinstance(request_id, str) or not re.fullmatch(r'[A-Za-z0-9_-]{8,100}', request_id)):
        raise TaskError('invalid serial recovery request')
    tasks = manager.tasks
    digest = tasks.store.request_digest(dict(kind='serial-rescue', mode='rebind',
                                             serial=serial, connection_id=connection))
    prior = tasks.store.find_request('web', request_id, digest, kind='serial-rescue')
    if prior:
        return _reply(tasks, tasks.store.get(prior), asynchronous)
    device = manager.resolve(payload['key'])
    if device is None:
        raise TaskError('原串口连接未找到，请刷新设备', 404)
    stop = device.stop
    _check_attachment(manager, device, serial, connection, stop)
    if serial and manager.board_registry.has_conflict(serial):
        raise TaskError('板卡身份存在冲突，请先确认原串口', 409)
    try:
        target = snapshot_serial_rescue(Path(BY_PATH) / device.by_path, device.dev, device.identity)
    except OSError as error:
        message = ('原串口没有可重连的 USB 设备' if error.errno in (errno.ENOENT, errno.ENOTSUP)
                   else '原串口或 USB 设备已变化，未执行重连')
        raise TaskError(message, 409) from error
    port, _, name, tty_identity, usb_identity = target.helper_arguments()
    binding = dict(path=device.by_path, device=name, usb_port=port,
                   tty_identity=tty_identity, usb_identity=usb_identity)
    task = tasks.start_board('serial-rescue', 'web', client, serial,
                             lambda context: _run(manager, device, target, serial, connection, stop, client, context),
                             request_id=request_id, input_digest=digest, connection_id=connection,
                             tracks_outcome=True, serial_rescue=binding)
    return _reply(tasks, task, asynchronous)
