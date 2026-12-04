#!/usr/bin/env python3
"""Observe an authorized Windows Web round trip without changing the station."""

import argparse
import base64
from getpass import getpass
from hashlib import sha256
from http.client import HTTPConnection, HTTPException
import json
import os
from pathlib import Path
import re
import time
from urllib.parse import urlencode


PHASES = ('before', 'active', 'rollback', 'completed')
ROLE_PIDS = ('supervisor_pid', 'backend_pid', 'agent_pid', 'web_pid')
BOARD_KEYS = ('key', 'serial', 'connection_id', 'dev', 'capture_started')
TASK_KEYS = ('id', 'request_id', 'reservation_id', 'started_at', 'start_off')
BOOT_ID = rb'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}'
MAX_RESPONSE = 8 * 1024 * 1024


def require(condition, message):
    if not condition:
        raise ValueError(message)


def read_json(path, maximum=MAX_RESPONSE):
    with path.open('rb') as source:
        raw = source.read(maximum + 1)
    require(len(raw) <= maximum, f'{path.name} exceeds the evidence size limit')
    doc = json.loads(raw)
    require(isinstance(doc, dict), f'{path.name} must contain an object')
    return doc


def local_getter(port, token):
    def get(route, **params):
        connection = HTTPConnection('127.0.0.1', port, timeout=5)
        try:
            path = route + ('?' + urlencode(params) if params else '')
            headers = {'Authorization': 'Bearer ' + token} if token else {}
            connection.request('GET', path, headers=headers)
            reply = connection.getresponse()
            require(reply.status == 200, f'{route} returned HTTP {reply.status}')
            raw = reply.read(MAX_RESPONSE + 1)
            require(len(raw) <= MAX_RESPONSE, f'{route} exceeds the evidence size limit')
            return raw
        finally:
            connection.close()
    return get


def json_reader(get):
    def read(route, **params):
        doc = json.loads(get(route, **params))
        require(isinstance(doc, dict), f'{route} did not return a JSON object')
        return doc
    return read


def local_reader(port, token):
    return json_reader(local_getter(port, token))


def select_split(record):
    pids = {key: record[key] for key in ROLE_PIDS}
    require(record['state'] == 'running' and record['run_id']
            and all(type(pid) is int and pid > 0 for pid in pids.values())
            and len(set(pids.values())) == len(pids), 'The four Windows station roles must be running separately')
    return {'run_id': record['run_id'], 'pids': pids, 'base': record['web_compatibility'],
            'component': record.get('web_component')}


def select_board(read, serial, port, *, normalize_port=str.upper, port_label='COM port'):
    boards = [row for row in read('/api/devices')['devices'] if row['alive'] and row['serial'] == serial]
    require(len(boards) == 1 and normalize_port(boards[0]['dev']) == normalize_port(port)
            and boards[0]['connection_id'] and boards[0]['capture_started']
            and not boards[0].get('capture_paused') and not boards[0].get('log_error'),
            f'Expected identified board is not uniquely collecting on the specified {port_label}')
    return {key: boards[0][key] for key in BOARD_KEYS}


def select_task(read, task_id, scope, phase):
    task = read('/api/task', id=task_id, **scope)['task']
    targets = task['targets']
    require(task['id'] == task_id and task['kind'] == 'serial-command' and len(targets) == 1
            and targets[0]['serial'] == scope['serial']
            and targets[0]['connection_id'] == scope['connection_id'], 'The original serial task is for another connection')
    result = task.get('result') or {}
    receipt = result.get('serial_receipt') or {}
    window = receipt.get('serial_window') or {}
    require(window.get('connection_id') == scope['connection_id']
            and type(window.get('start_off')) is int and window['start_off'] >= 0
            and task['request_id'] and receipt.get('reservation_id') and receipt.get('started_at'),
            'The task has no issued serial receipt for this connection')
    evidence = {'id': task_id, 'request_id': task['request_id'], 'reservation_id': receipt['reservation_id'],
                'started_at': receipt['started_at'], 'start_off': window['start_off'],
                'state': task['state'], 'outcome': task['outcome']}
    if phase == 'completed':
        require(task['state'] == 'completed' and task['outcome'] == 'observed'
                and receipt.get('exit_code') == 0 and result.get('cleanup_confirmed') is True,
                'The original task has not confirmed completion, exit zero and cleanup')
        evidence.update(exit_code=0, cleanup_confirmed=True)
    else:
        require(task['state'] == 'running' and task['outcome'] == 'issued',
                'The original task was not in flight during this Web phase')
    return evidence


def log_page(read, cursor, marker, *, archive=False):
    raw = base64.b64decode(read['data_b64'], validate=True)
    start = read['off'] - len(raw)
    require(not read.get('more') and start == cursor, 'Original byte cursor was lost or the read window overflowed')
    complete = raw[:raw.rfind(b'\n') + 1]
    stamp = rb'\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}  ' if archive else b''
    pattern = rb'(?m)^' + stamp + marker.encode('ascii') + rb' ([1-9]\d{0,8}) (' + BOOT_ID + rb')\r?\n'
    marks = [[int(seq), boot.decode('ascii')] for seq, boot in re.findall(pattern, complete)]
    require(len({seq for seq, _ in marks}) == len(marks), 'A witness sequence appeared twice in one window')
    return {'from': cursor, 'to': cursor + len(complete), 'sha256': sha256(complete).hexdigest(), 'marks': marks}


def shared_marks(live, archive):
    marks = [tuple(mark) for mark in live['marks'] if mark in archive['marks']]
    require(marks and archive['to'] > archive['from'], 'No identical new serial witness in the live and archive windows')
    return marks


def collect_station(read, station_snapshot, *, phase, serial, port, task_id, marker, previous,
                    normalize_port=str.upper, port_label='COM port'):
    started = time.time()
    station = station_snapshot()
    control = read('/healthz')
    collector = read('/api/health')
    require(control['ok'] and control['role'] == 'control' and control['web_runtime_supported']
            and control['web_assets'] == station['component'] and control['pid'] == station['pids']['web_pid']
            and collector['ok'] and collector['role'] == 'collector' and collector['registry_owner'] == 'go'
            and collector['pid'] == station['pids']['backend_pid'] and collector['logging_ok'],
            'Live Web or Go collector health disagrees with the split station receipt')
    station['collector_started'] = collector['started']
    def current_board():
        return select_board(read, serial, port, normalize_port=normalize_port, port_label=port_label)

    board = current_board()
    scope = {key: board[key] for key in ('key', 'serial', 'connection_id')}
    task = select_task(read, task_id, scope, phase)
    def current_lease():
        owner = read('/api/input-owner', **scope)['input_owner']
        if phase == 'completed':
            require(owner is None, 'The original board lease has not been released')
            return None
        require(owner and owner.get('state') == 'active' and owner.get('id') == task['reservation_id']
                and owner.get('generation'), 'The original task board lease is not active')
        return {key: owner[key] for key in ('id', 'generation')}

    lease = current_lease()

    cursor = previous['live']['to'] if previous else task['start_off']
    stream = read('/api/serial', off=cursor, wait=0, max_bytes=65536, **scope)
    require(stream['alive'] and stream['key'] == board['key']
            and normalize_port(stream['dev']) == normalize_port(port),
            'Serial output is no longer from the selected live device')
    live = log_page(stream, cursor, marker)
    inventory = read('/api/logs', **scope)
    name = inventory['current_serial_log']
    require(re.fullmatch(r'serial-\d{8}\.log', name or ''), 'The selected board has no active serial archive')
    prefix = base64.b64decode(read('/api/log', file=name, off=0, **scope)['data_b64'], validate=True)
    count = previous['archive']['prefix_size'] if previous else min(len(prefix), 4096)
    require(0 < count <= min(4096, len(prefix)), 'The original serial archive prefix is missing')
    page = read('/api/log', file=name, off=previous['archive']['to'] if previous else -1, **scope)
    require(page['file'] == name and (previous is None or
            (name == previous['archive']['file'] and page['start_off'] == previous['archive']['to'])),
            'Original serial archive rotated or lost its cursor during the sample')
    archive = log_page(page, page['start_off'], marker, archive=True)
    archive.update(file=name, prefix_size=count, prefix_sha256=sha256(prefix[:count]).hexdigest())
    if phase != 'completed':
        # The append can lag a live read. Capture both before accepting a phase
        # so an operator can sample again without replaying the update or task.
        shared_marks(live, archive)
    require(current_board() == board and select_task(read, task_id, scope, phase) == task
            and current_lease() == lease
            and station_snapshot() == {key: value for key, value in station.items() if key != 'collector_started'},
            'Station, board or task changed while reading this sample')
    return {'phase': phase, 'sample_started': started, 'sample_ended': time.time(), 'marker': marker,
            'station': station, 'board': board, 'task': task, 'lease': lease, 'live': live, 'archive': archive}


def collect(read, process_receipt, **kwargs):
    return collect_station(read, lambda: select_split(process_receipt()), **kwargs)


def verify(samples, version, digest, *, role_pids=ROLE_PIDS):
    require(tuple(sample['phase'] for sample in samples) == PHASES, 'Expected four samples in Web phase order')
    before, active, rollback, completed = samples
    components = [s['station']['component'] for s in samples]
    require(components[1] == {'version': version, 'sha256': digest}
            and components[0] != components[1] and components[0] == components[2] == components[3],
            'Approved Web ZIP was not activated and the original component restored')
    web_pids = [s['station']['pids']['web_pid'] for s in samples]
    require(len(set(web_pids[:3])) == 3 and web_pids[2] == web_pids[3], 'Unexpected Web process generations')
    original = before['station']
    last = None
    common = []
    for sample in samples:
        station = sample['station']
        task = sample['task']
        done = sample is completed
        require(all(station['pids'][key] == original['pids'][key] for key in role_pids if key != 'web_pid')
                and all(station[key] == original[key] for key in ('run_id', 'base', 'collector_started')),
                'Supervisor, Go collector or Agent changed during the Web round trip')
        require(sample['board'] == before['board'] and sample['marker'] == before['marker']
                and all(task[key] == before['task'][key] for key in TASK_KEYS), 'The original board or task changed')
        require((task['state'], task['outcome']) == (('completed', 'observed') if done else ('running', 'issued'))
                and (sample['lease'] is None if done else bool(before['lease']) and sample['lease'] == before['lease']
                     and sample['lease']['id'] == task['reservation_id']),
                'The original task or board lease did not span the Web round trip')
        archive = sample['archive']
        live = sample['live']
        require(all(archive[key] == before['archive'][key] for key in ('file', 'prefix_size', 'prefix_sha256')),
                'The original serial archive prefix changed')
        if last:
            require(sample['sample_started'] >= last['sample_ended'] and live['from'] == last['live']['to']
                    and archive['from'] == last['archive']['to'], 'Capture or archive cursor skipped or rewound')
        if not done:
            common.extend(shared_marks(live, archive))
        last = sample
    seq = [number for number, _ in common]
    require(all(right == left + 1 for left, right in zip(seq, seq[1:]))
            and len({boot for _, boot in common}) == 1
            and completed['task']['exit_code'] == 0 and completed['task']['cleanup_confirmed'],
            'Witness sequence, boot ID or original task completion did not reconcile')
    return {'round_trip_verified': True, 'board': before['board'], 'task_id': before['task']['id'],
            'web_pids': web_pids[:3], 'live_bytes': rollback['live']['to'] - before['live']['from'],
            'archive_bytes': rollback['archive']['to'] - before['archive']['from'], 'witness_count': len(common)}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest='action', required=True)
    capture = actions.add_parser('capture')
    capture.add_argument('phase', choices=PHASES)
    capture.add_argument('--data', type=Path, required=True)
    capture.add_argument('--serial', required=True)
    capture.add_argument('--com', required=True)
    capture.add_argument('--task', required=True)
    capture.add_argument('--marker', required=True)
    capture.add_argument('--previous', type=Path)
    capture.add_argument('--prompt-token', action='store_true')
    check = actions.add_parser('verify')
    check.add_argument('--web-metadata', type=Path, required=True)
    check.add_argument('samples', type=Path, nargs=4)
    args = parser.parse_args(argv)
    try:
        if args.action == 'capture':
            require(os.name == 'nt', 'Capture must run on the Windows workstation')
            require(re.fullmatch(r'COM[1-9]\d*', args.com, re.I) and re.fullmatch(r'[0-9a-f]{24}', args.task)
                    and re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_-]{13,63}', args.marker), 'Invalid COM, task or witness marker')
            index = PHASES.index(args.phase)
            previous = read_json(args.previous) if args.previous else None
            require((index == 0 and previous is None) or (index > 0 and previous and previous['phase'] == PHASES[index-1]),
                    'Supply the last sample as --previous after the baseline')
            def receipt():
                return read_json(args.data / 'station-processes.json', 8192)
            token = getpass('Local DeckLab Web credential: ') if args.prompt_token else ''
            result = collect(local_reader(receipt()['web_port'], token), receipt, phase=args.phase, serial=args.serial,
                             port=args.com, task_id=args.task, marker=args.marker, previous=previous)
        else:
            metadata = read_json(args.web_metadata, 8192)
            require(metadata['component'] == 'windows-web-assets' and metadata['runtime'] is True
                    and re.fullmatch(r'[0-9a-f]{64}', metadata['sha256']), 'Use reviewed Windows Web runtime metadata')
            samples = [read_json(path) for path in args.samples]
            base = samples[0]['station']['base']
            require(all(base[key] == metadata[key] for key in
                        ('station_version', 'edition', 'collector_build_id', 'agent_build_id')),
                    'Reviewed component does not match the observed Windows station')
            result = verify(samples, metadata['version'], metadata['sha256'])
    except (KeyError, TypeError, ValueError, OSError, HTTPException) as error:
        parser.exit(1, f'Windows Web continuity verification failed: {error}\n')
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
