"""Collector-owned file transfers over the registered board links."""
import base64
import hashlib
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, nullcontext
import threading
import time

from .actions import DeviceActions
from .board_maintenance import maintenance_for
from .file_transfer import TransferError, _remote_path
from .tasks import TaskCancelled, TaskError
from .transactions import TransactionError, transactions_for


RECEIPT_INTERVAL_SECONDS = .25


class TransferPort:
    """Apply identical actor, identity, generation and cancellation guards to all tasks."""
    def __init__(self, manager, device, context, actor, client_id, snapshot, cancellation=None):
        self.actions, self.device, self.context = DeviceActions(manager), device, context
        self.actor, self.client_id = actor, client_id
        self.connection, self.stop, self.serial = snapshot
        self.cancellation = cancellation if cancellation is not None else context.cancelled
        self.transactions = transactions_for(device)
        context.on_cancel(self.transactions._wake)

    def check(self, cleanup=False):
        device = self.device
        if (device.connection_id != self.connection or device.stop is not self.stop or self.stop.is_set()
                or (device.serial or '') != self.serial):
            raise TaskError('device connection or identity changed', 409)
        if not cleanup:
            self.context.check()
            if self.cancellation.is_set():
                raise TaskError('peer transfer failed')

    def call(self, action, cleanup=False, **payload):
        self.check(cleanup)
        with self.transactions.task_scope(threading.Event() if cleanup else self.cancellation,
                                         self.connection, self.stop):
            result = self.actions.execute('file-transfer/' + action,
                dict(payload, connection_id=self.connection, client_id=self.client_id), self.device, self.actor)
        if result.status >= 400 or not result.payload.get('ok'):
            if not cleanup:
                self.context.check()
            raise TaskError(result.payload.get('error', 'transfer failed'), result.status)
        return result.payload

    def write(self, transfer, offset, data):
        if transfer.get('batch_size'):
            result = self.call('batch', id=transfer['id'], offset=offset,
                               data_b64=base64.b64encode(data).decode('ascii'))
            if result.get('offset') != offset + len(data):
                raise TaskError('destination transfer offset mismatch')
            return result
        sent = 0
        while sent < len(data):
            length = min(transfer['chunk_size'], len(data) - sent)
            while True:
                try:
                    result = self.call('chunk', id=transfer['id'], offset=offset + sent,
                        data_b64=base64.b64encode(data[sent:sent + length]).decode('ascii'))
                    break
                except TaskError as error:
                    if error.status != 413 or length == 1:
                        raise
                    length = max(1, length // 2)
            if result.get('offset') != offset + sent + length:
                raise TaskError('destination transfer offset mismatch')
            sent += length
        return result

    def read(self, transfer, offset, size):
        chunk = self.call('chunk', id=transfer['id'], offset=offset)
        data = base64.b64decode(chunk['data_b64'], validate=True)
        if not data or chunk.get('offset') != offset + len(data) or offset + len(data) > transfer['size']:
            raise TaskError('source transfer offset mismatch')
        return data

    def cleanup(self, transfer):
        if transfer:
            try:
                self.call('abort', cleanup=True, id=transfer['id'])
            except (TaskError, OSError):
                pass
            finally:
                self.device.file_transfer.release_local(transfer['id'], self.connection)

    def close(self):
        pass


class CommandTransferPort(TransferPort):
    """Keep one verified binary stream open on the selected ADB or SSH link."""

    def __init__(self, *args, channel, **kwargs):
        super().__init__(*args, **kwargs)
        self.manager = self.actions.manager
        self.channel = channel
        self.stack = ExitStack()
        self.transfer = None

    def call(self, action, **payload):
        self.check()
        with self.transactions.actor_scope(self.actor, self.client_id):
            self.transactions.check_owner(self.actor, include_uart=False)
            if action == 'start':
                from .binary_file_transfer import BinaryFileTransfer
                from .transfer_shell import transfer_shell

                maintenance = maintenance_for(self.manager)
                if maintenance is not None:
                    self.stack.enter_context(maintenance.operation(self.serial, independent=True))
                self.stack.enter_context(self.device.file_transfer.reserve_external())
                run = self.stack.enter_context(transfer_shell(
                    self.manager, self.device, self.actor, self.client_id, self.channel, self.check))
                self.transfer = BinaryFileTransfer(run, self.check)
                self.stack.callback(self.transfer.close)
                result = self.transfer.start(**payload)
                record_transfer_activity(self.manager, self.serial, self.actor, 'file-transfer-start',
                    '%s %s %s (%s bytes)' % (self.channel, result['direction'], result['path'], result['size']))
                return result

            result = self.transfer.finish(expected_sha256=payload.get('expected_sha256'))
            record_transfer_activity(self.manager, self.serial, self.actor, 'file-transfer-finish',
                '%s %s %s (%s bytes, sha256 %s)' % (
                    self.channel, result['direction'], result['path'], result['size'], result['sha256']))
            self.transfer = None
            return result

    def write(self, transfer, offset, data):
        self.check()
        self.transactions.check_owner(self.actor, self.client_id, include_uart=False)
        return self.transfer.write(offset, data)

    def read(self, transfer, offset, size):
        self.check()
        self.transactions.check_owner(self.actor, self.client_id, include_uart=False)
        return self.transfer.read(offset, size)

    def cleanup(self, transfer):
        if self.transfer is not None:
            try:
                def check():
                    self.check(cleanup=True)
                    self.transactions.check_owner(self.actor, self.client_id, include_uart=False)

                self.transfer.abort(check=check)
            except (TaskError, TransferError, TransactionError, OSError):
                pass
            else:
                if transfer:
                    record_transfer_activity(self.manager, self.serial, self.actor, 'file-transfer-abort',
                                             '%s %s' % (self.channel, transfer['id']))

    def close(self):
        self.stack.close()


def record_transfer_activity(manager, serial, actor, action, detail):
    owner = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
    if getattr(owner, 'supports_transfer', False):
        owner.record_transfer_activity(serial, actor, action, detail)
    else:
        manager.store.event(serial, actor, action, detail)


def transfer_adapter(channel, serial):
    from .board_links import file_transfer_port
    port = file_transfer_port(channel)
    if port is None:
        raise TaskError('不支持的文件传输通路')
    if channel != 'serial' and not serial:
        raise TaskError('通过 ADB 或 SSH 传输文件须先核实板卡序列号', 409)
    return port


def effective_rate(size, elapsed):
    return {'effective_kib_s': round(size / max(elapsed, .001) / 1024, 2), 'total_s': round(elapsed, 3)}


def board_endpoint(device, serial, connection_id, channel, path):
    return dict(kind='board', device=device.key, serial=serial, connection_id=connection_id,
                channel=channel, path=path)


class TransferReceipt:
    def __init__(self, context, direction, source, destination, channels):
        self.context, self.channels = context, channels
        self.source = dict(source, state='waiting', bytes=0, verified_bytes=0)
        self.destination = dict(destination, state='waiting', bytes=0, verified_bytes=0, attempted_bytes=0)
        self.data = dict(direction=direction, source=self.source, destination=self.destination,
                         total_bytes=None, stages=[])
        self.phase, self.side, self.operation = 'checking', None, None
        self.last_report = 0.0

    def step(self, side, operation):
        self.side, self.operation = side, operation

    def start(self, side):
        now = time.time()
        self.data[side].update(state='running', started_at=now)
        self.step(side, 'preparing')
        self.report()

    def complete(self, side):
        endpoint = self.data[side]
        endpoint.update(state='complete', finished_at=time.time(), verified_bytes=endpoint['bytes'])

    def report(self, phase=None, *, check=True):
        self.phase = phase or self.phase
        stages = self.data['stages']
        if not stages or stages[-1]['phase'] != self.phase:
            stages.append(dict(phase=self.phase, at=time.time()))
        record = self.context.progress if check else self.context.record_progress
        record(self.destination['bytes'], self.data['total_bytes'] or 0, self.phase,
               transfer=self.data, **self.channels)
        self.last_report = time.monotonic()

    def sample(self):
        if time.monotonic() - self.last_report >= RECEIPT_INTERVAL_SECONDS:
            self.report()
        else:
            self.context.check()

    def finish(self, digest):
        self.complete('destination')
        self.data['sha256'] = digest
        # A final receipt can arrive just as cancellation is requested.
        self.report('completed', check=False)
        return self.data

    def record_failure(self, error):
        code = getattr(error, 'code', '')
        state = ('cancelled' if isinstance(error, TaskCancelled)
                 or code in ('cancelled', 'authorization-revoked') else 'failed')
        if self.side:
            self.data.update(failed_side=self.side, failed_operation=self.operation)
        for side in ('source', 'destination'):
            endpoint = self.data[side]
            if endpoint['state'] == 'running':
                endpoint.update(state=state if side == self.side else 'stopped', finished_at=time.time())
        self.report(check=False)


class TransferCopy:
    def __init__(self, manager, source, destination, actor, client_id, path, target, overwrite,
                 *, source_channel='serial', destination_channel='serial'):
        self.manager = manager
        self.source, self.destination = source, destination
        self.actor, self.client_id = actor, client_id
        self.path, self.target = _remote_path(path), _remote_path(target)
        self.overwrite = overwrite
        self.snapshots = {device: (device.connection_id, device.stop)
                          for device in (source, destination)}
        self.serials = {device: device.serial or '' for device in (source, destination)}
        self.channels = {'source_channel': source_channel, 'destination_channel': destination_channel}
        self.adapters = {
            source: transfer_adapter(source_channel, self.serials[source]),
            destination: transfer_adapter(destination_channel, self.serials[destination]),
        }

    def run(self, context):
        receipt = TransferReceipt(
            context, 'copy',
            board_endpoint(self.source, self.serials[self.source], self.snapshots[self.source][0],
                           self.channels['source_channel'], self.path),
            board_endpoint(self.destination, self.serials[self.destination], self.snapshots[self.destination][0],
                           self.channels['destination_channel'], self.target),
            self.channels)
        failed = threading.Event()
        class Cancellation:
            def is_set(self):
                return context.cancelled.is_set() or failed.is_set()
        cancellation = Cancellation()
        ports = {device: self.adapters[device](self.manager, device, context, self.actor, self.client_id,
                                               (*snapshot, self.serials[device]), cancellation)
                 for device, snapshot in self.snapshots.items()}
        def call(device, action, **payload):
            return ports[device].call(action, **payload)

        incoming = outgoing = None
        source_seconds = destination_seconds = 0.0
        started = time.monotonic()
        try:
            receipt.start('source')
            incoming = call(self.source, 'start', direction='download', path=self.path)
            receipt.data['total_bytes'] = incoming['size']
            receipt.start('destination')
            outgoing = call(self.destination, 'start', direction='upload', path=self.target,
                            size=incoming['size'], overwrite=self.overwrite)
            size, batch_size = incoming['size'], outgoing.get('batch_size', incoming['chunk_size'])
            if self.channels['source_channel'] == 'serial':
                block = incoming['chunk_size']
                batch_size = max(block, batch_size // block * block)
            receipt.report('copying')

            def read_batch(offset):
                data, elapsed = bytearray(), 0.0
                while offset + len(data) < size and len(data) < batch_size:
                    position, before = offset + len(data), time.monotonic()
                    part = ports[self.source].read(incoming, position, min(batch_size - len(data), size - position))
                    elapsed += time.monotonic() - before
                    if not part or position + len(part) > size:
                        raise TaskError('source transfer offset mismatch')
                    data.extend(part)
                return bytes(data), elapsed

            # UART-only copy can use the existing overlapped reader. A verified
            # network channel stays in the task thread holding its lease context.
            parallel = all(channel == 'serial' for channel in self.channels.values())
            with ThreadPoolExecutor(max_workers=1) if parallel else nullcontext() as reader:
                try:
                    pending = reader.submit(read_batch, 0) if reader and size else None
                    offset = 0
                    while offset < size:
                        receipt.step('source', 'reading')
                        data, elapsed = pending.result() if reader else read_batch(offset)
                        source_seconds += elapsed
                        next_offset = offset + len(data)
                        receipt.source['bytes'] = next_offset
                        pending = reader.submit(read_batch, next_offset) if reader and next_offset < size else None
                        before = time.monotonic()
                        receipt.step('destination', 'writing')
                        receipt.destination['attempted_bytes'] = next_offset
                        sent = ports[self.destination].write(outgoing, offset, data)
                        destination_seconds += time.monotonic() - before
                        if sent.get('offset') != next_offset:
                            raise TaskError('destination transfer offset mismatch')
                        offset = next_offset
                        receipt.destination['bytes'] = offset
                        receipt.sample()
                except BaseException:
                    failed.set()
                    for device in self.snapshots:
                        transactions_for(device)._wake()
                    raise
            receipt.step('source', 'verifying')
            receipt.report('verifying')
            expected_digest = incoming['sha256']
            verified = call(self.source, 'finish', id=incoming['id'])
            incoming = None
            if verified['sha256'] != expected_digest:
                raise TaskError('source file changed during transfer')
            receipt.complete('source')
            receipt.step('destination', 'verifying')
            receipt.report()
            result = call(self.destination, 'finish', id=outgoing['id'], expected_sha256=verified['sha256'])
            outgoing = None
            if result['sha256'] != verified['sha256']:
                raise TaskError('destination SHA-256 mismatch')
            elapsed = time.monotonic() - started
            return dict(ok=True, path=result['path'], size=result['size'], sha256=result['sha256'],
                        transfer=receipt.finish(result['sha256']),
                        source_device=self.source.key, destination_device=self.destination.key,
                        rate_diagnostics={
                            'source_kib_s': round(size / max(source_seconds, .001) / 1024, 2),
                            'destination_kib_s': round(size / max(destination_seconds, .001) / 1024, 2),
                            **effective_rate(size, elapsed)}, **self.channels)
        except Exception as error:
            receipt.record_failure(error)
            raise
        finally:
            with ExitStack() as close:
                for device, transfer in ((self.source, incoming), (self.destination, outgoing)):
                    close.callback(ports[device].close)
                    close.callback(ports[device].cleanup, transfer)


class TransferFile:
    """One board and one host artifact; staged content never enters task results."""
    def __init__(self, manager, device, actor, client_id, direction, path, artifact_id=None, overwrite=False,
                 snapshot=None, *, channel='serial'):
        self.manager, self.device = manager, device
        self.actor, self.client_id = actor, client_id
        self.direction, self.path = direction, _remote_path(path)
        self.artifact_id, self.overwrite = artifact_id, overwrite
        self.connection, self.stop, self.serial = snapshot or (device.connection_id, device.stop, device.serial or '')
        self.channel = channel
        self.adapter = transfer_adapter(channel, self.serial)
        self.artifacts = manager.artifacts
        if self.artifacts is None:
            raise TaskError('artifact service unavailable', 503)
        if direction == 'upload':
            row = self.artifacts.get(artifact_id, actor, self.serial)
            if row['state'] != 'ready' or row['direction'] != 'upload':
                raise TaskError('upload artifact is not ready', 409)

    def run(self, context):
        device, artifacts = self.device, self.artifacts
        board = board_endpoint(device, self.serial, self.connection, self.channel, self.path)
        host = {'kind': 'host'}
        if self.direction == 'download':
            name = self.path.rsplit('/', 1)[-1].replace('\\', '_') or 'board-file'
            host['name'] = name.encode()[:255].decode('utf-8', errors='ignore')
        source, destination = (host, board) if self.direction == 'upload' else (board, host)
        receipt = TransferReceipt(context, self.direction, source, destination, {'channel': self.channel})
        port = self.adapter(self.manager, device, context, self.actor, self.client_id,
                            (self.connection, self.stop, self.serial))
        call = port.call
        transfer, artifact, successful, corrupt = None, None, False, False
        started = time.monotonic()

        try:
            receipt.start('source')
            if self.direction == 'upload':
                context.check()
                artifact = artifacts.claim(self.artifact_id, context.id, self.actor, self.serial)
                receipt.source['name'] = artifact['name']
                receipt.data['total_bytes'] = artifact['size']
                receipt.start('destination')
                transfer = call('start', direction='upload', path=self.path,
                                size=artifact['size'], overwrite=self.overwrite)
                offset, digest = 0, hashlib.sha256()
                receipt.step('source', 'reading')
                receipt.report('uploading')
                try:
                    source = artifacts.open(artifact['id'], self.actor, self.serial, context.id)
                except (OSError, TaskError):
                    corrupt = True
                    raise
                with source:
                    while offset < artifact['size']:
                        receipt.step('source', 'reading')
                        context.check()
                        length = min(transfer.get('batch_size', transfer['chunk_size']), artifact['size'] - offset)
                        data = source.read(length)
                        if len(data) != length:
                            receipt.source['bytes'] = offset + len(data)
                            corrupt = True
                            raise TaskError('staged upload size changed', 409)
                        digest.update(data)
                        receipt.source['bytes'] = offset + len(data)
                        receipt.step('destination', 'writing')
                        receipt.destination['attempted_bytes'] = offset + len(data)
                        written = port.write(transfer, offset, data)
                        if written.get('offset') != offset + len(data):
                            raise TaskError('upload offset mismatch')
                        offset += len(data)
                        receipt.destination['bytes'] = offset
                        receipt.sample()
                    receipt.step('source', 'verifying')
                    if source.read(1) or digest.hexdigest() != artifact['sha256']:
                        corrupt = True
                        raise TaskError('staged upload checksum changed', 409)
                receipt.complete('source')
                receipt.step('destination', 'verifying')
                receipt.report('verifying')
                result = call('finish', id=transfer['id'], expected_sha256=artifact['sha256'])
                transfer = None
                if result['sha256'] != artifact['sha256']:
                    raise TaskError('upload checksum mismatch', 502)
                successful = True
                return dict(ok=True, path=result['path'], size=result['size'], sha256=result['sha256'],
                            transfer=receipt.finish(result['sha256']), channel=self.channel,
                            rate_diagnostics=effective_rate(result['size'], time.monotonic() - started))

            transfer = call('start', direction='download', path=self.path)
            receipt.data['total_bytes'] = transfer['size']
            receipt.start('destination')
            artifact = artifacts.create('download', host['name'], transfer['size'], self.actor, self.serial, context.id)
            offset = 0
            receipt.report('downloading')
            while offset < transfer['size']:
                receipt.step('source', 'reading')
                data = port.read(transfer, offset, min(transfer['chunk_size'], transfer['size'] - offset))
                if not data or offset + len(data) > transfer['size']:
                    raise TaskError('download offset mismatch')
                receipt.source['bytes'] = offset + len(data)
                receipt.step('destination', 'writing')
                receipt.destination['attempted_bytes'] = offset + len(data)
                artifacts.append(artifact['id'], offset, data, self.actor, self.serial, context.id)
                offset += len(data)
                receipt.destination['bytes'] = offset
                receipt.sample()
            expected = transfer['sha256']
            receipt.step('source', 'verifying')
            receipt.report('verifying')
            result = call('finish', id=transfer['id'])
            transfer = None
            if result['sha256'] != expected:
                raise TaskError('source checksum changed', 502)
            receipt.complete('source')
            receipt.step('destination', 'verifying')
            receipt.report()
            sealed = artifacts.seal(artifact['id'], self.actor, self.serial, context.id,
                                    expected_sha256=expected, check=context.check)
            successful = True
            return dict(ok=True, path=self.path, size=sealed['size'], sha256=sealed['sha256'],
                        transfer=receipt.finish(sealed['sha256']),
                        artifact_id=sealed['id'], name=sealed['name'], channel=self.channel,
                        rate_diagnostics=effective_rate(sealed['size'], time.monotonic() - started))
        except Exception as error:
            receipt.record_failure(error)
            raise
        finally:
            try:
                port.cleanup(transfer)
            finally:
                try:
                    port.close()
                finally:
                    if artifact:
                        if self.direction == 'upload' and not corrupt:
                            artifacts.finish_claim(artifact['id'], context.id, consumed=successful)
                        elif not successful:
                            artifacts.fail(artifact['id'], context.id)
