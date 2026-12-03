"""Run the existing SSH setup command against one leased UART generation."""
import time

from .board_ownership import ownership_for
from .protocol import SSH_CMD, SSH_ENABLE_STATES, ssh_enable_state
from .tasks import RegistryUnavailable, TaskError
from .transactions import transactions_for


def start(manager, device, payload, client, submission):
    if set(payload) - {'kind', 'key', 'serial', 'connection_id', 'actor', 'client_id', 'request_id'}:
        raise TaskError('invalid SSH enable request')
    if (device is None or not device.serial or payload.get('serial') != device.serial
            or payload.get('connection_id') != device.connection_id):
        raise TaskError('启用 SSH 需要已识别且在线的原串口连接', 409)
    serial, connection, stop = device.serial, device.connection_id, device.stop
    ownership = ownership_for(manager)
    transactions = transactions_for(device)

    def check_target():
        if (not device.present or device.fd is None or device.stop is not stop or stop.is_set()
                or device.connection_id != connection or device.serial != serial or not device.board
                or device.board.connection is not device or manager.board_registry.has_conflict(serial)):
            raise TaskError('板卡串口连接或身份已变化', 409)

    check_target()
    ownership.check(serial, 'web', client, required=True)

    def run(context):
        receipt = None
        confirmed = False

        def on_stage(phase):
            nonlocal receipt
            if phase != 'sending-probe':
                return
            check_target()
            started = {'state': 'running', 'started_at': time.time(),
                       'serial_window': {'connection_id': connection, 'start_off': device.now_off()}}
            context.issued(result={'cleanup_confirmed': False, 'ssh_enable_receipt': started})
            receipt = started

        def evidence(state, **fields):
            return {**receipt, 'state': state, 'finished_at': max(receipt['started_at'], time.time()),
                    'end_off': device.now_off(), **fields}

        context.on_cancel(transactions._wake)
        with transactions.actor_scope('web', client), transactions.task_scope(
                context.cancelled, connection, stop, task_id=context.id):
            check_target()
            with transactions.begin('ssh-enable', 240, expected_connection=connection):
                device.probing = True
                registry_lost = False
                try:
                    ok, output = device.console.run_locked(SSH_CMD, 240, on_stage=on_stage)
                    if not ok:
                        raise TaskError('SSH 服务状态回执未确认' if receipt else
                                        '串口未进入可用 Shell，SSH 启用命令未执行', 502)
                    state = ssh_enable_state(output)
                    if state not in SSH_ENABLE_STATES:
                        raise TaskError('SSH 服务状态回执未确认', 502)
                    result = {'cleanup_confirmed': True, 'ssh_enable_receipt': evidence('exited', sshd=state)}
                    context.store.update(context.id, result=result, outcome='observed')
                    confirmed = True
                    if state not in ('active', 'activating'):
                        raise TaskError('sshd 未能启动: ' + state, 502)
                    return result
                except RegistryUnavailable:
                    registry_lost = True
                    raise
                finally:
                    device.probing = False
                    if receipt and not confirmed and not registry_lost:
                        context.store.retain_board_failure(context.id, {
                            'cleanup_confirmed': False, 'ssh_enable_receipt': evidence('unconfirmed')})

    return manager.tasks.start_board('ssh-enable', 'web', client, serial, run,
                                     connection_id=connection, **submission)
