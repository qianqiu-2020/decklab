"""One native ADB shell with independent input and output for a file step."""
import re

from . import adb_native
from .adb_native import NativeAdbTerminal, _COMMAND_UNSUPPORTED, _READY
from .framed_command import NativeCommandProcess
from .native_binary import bundled_gateway


class NativeAdbFileChannel:
    @classmethod
    def prepare(cls, endpoint):
        binary = bundled_gateway()
        if binary is None or not adb_native._worker.supports_adb_transfer(binary):
            return None
        transport, channel, data = NativeAdbTerminal._request(binary, 'run-adb-transfer', transport_id=endpoint)
        if channel == _READY and re.fullmatch(b'[0-9a-f]{64}', data):
            return cls(binary, transport, data.decode('ascii'))
        transport.close()
        if channel == _COMMAND_UNSUPPORTED and not data:
            return None
        raise ConnectionError('本机 ADB 组件未确认文件通道')

    def __init__(self, binary, transport, token):
        self._binary, self._transport, self._token = binary, transport, token
        self._process = None

    def start(self, command, input_stream):
        self._process = NativeCommandProcess(self._transport, command, input_stream, 'ADB')
        return self._process

    def close(self):
        try:
            if self._process is None or self._process.remote_exited:
                return True
            # The file writer may be blocked on ADB. Close its exact socket
            # through the control service before another step can clean up.
            control, channel, data = NativeAdbTerminal._request(
                self._binary, 'stop-adb-transfer', adb_file_token=self._token, timeout=4)
            control.close()
            return channel == _READY and not data
        except OSError:
            return False
        finally:
            self._transport.close()
