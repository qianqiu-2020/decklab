#!/usr/bin/env python3
"""Standalone DeckLab JSON-RPC control driver for an auto-return Modbus relay."""
import argparse
import json
import struct
import sys
import time
import uuid


PROTOCOL = 1
DRIVER_ID = 'modbus-relay'
ACTIONS = ['reset']
MAX_FRAME = 8192


def reset_slot(port, baud, unit, slot):
    import serial  # Install pyserial in the driver's own environment.

    request = struct.pack('>BBHH', unit, 5, slot - 1, 0xff00)
    crc = 0xffff
    for byte in request:
        crc ^= byte
        for _ in range(8):
            crc = (crc >> 1) ^ (0xa001 if crc & 1 else 0)
    request += crc.to_bytes(2, 'little')
    with serial.Serial(port, baudrate=baud, timeout=2, write_timeout=2) as relay:
        relay.reset_input_buffer()
        time.sleep(max(.00175, 3.5 * 12 / baud))
        if relay.write(request) != len(request) or relay.read(len(request)) != request:
            raise OSError('relay did not acknowledge the write')


def reply(document):
    print(json.dumps({'jsonrpc': '2.0', **document}, separators=(',', ':')), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--controller', required=True)
    parser.add_argument('--unit', type=int, choices=range(1, 248), default=1, metavar='1..247')
    parser.add_argument('--baud', type=int, choices=(4800, 9600, 19200, 38400, 57600, 115200), default=9600)
    options = parser.parse_args()
    methods = iter(('driver.describe', 'control.execute'))
    while line := sys.stdin.buffer.readline(MAX_FRAME + 1):
        if len(line) > MAX_FRAME or not line.endswith(b'\n'):
            return 2
        try:
            request = json.loads(line.decode('utf-8'))
        except ValueError:
            return 2
        if not isinstance(request, dict) or request.get('jsonrpc') != '2.0' or not isinstance(request.get('id'), str):
            return 2
        request_id = request['id']
        method, values = request.get('method'), request.get('params')
        if (method != next(methods, None) or not isinstance(values, dict)
                or type(values.get('protocol')) is not int or values['protocol'] != PROTOCOL):
            reply({'id': request_id, 'error': {'code': -32602, 'message': 'Invalid driver request'}})
            return 2
        if method == 'driver.describe':
            reply({'id': request_id, 'result': {'protocol': PROTOCOL, 'id': DRIVER_ID, 'actions': ACTIONS}})
            continue
        slot, port = values.get('slot'), values.get('port')
        if (values.get('controller') != options.controller or values.get('action') != 'reset'
                or type(slot) is not int or not 1 <= slot <= 65536 or not isinstance(port, str) or not port):
            reply({'id': request_id, 'error': {'code': -32602, 'message': 'Invalid relay binding'}})
            return 2
        try:
            reset_slot(port, options.baud, options.unit, slot)
        except (OSError, ImportError, ValueError):
            reply({'id': request_id, 'error': {'code': -32000, 'message': 'Relay acknowledgement unavailable'}})
            return 1
        reply({'id': request_id, 'result': {'outcome': 'acknowledged', 'receipt_id': uuid.uuid4().hex}})
        return 0
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
