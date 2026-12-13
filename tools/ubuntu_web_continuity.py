#!/usr/bin/env python3
"""Observe a Web-only upgrade and rollback on one Ubuntu station."""

import argparse
from getpass import getpass
from hashlib import sha256
from http.client import HTTPException
import json
from pathlib import Path
import re
import stat
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from decklab_core.updates import version_key
from decklab_core.web_assets import (AssetSet, COMPATIBILITY_FIELDS, MANIFEST, MAX_BYTES, MAX_FILES,
                                     MAX_MANIFEST, WebAssets, asset_name, compatibility, validate_manifest)
from decklab_core.web_assets_update import SYSTEMCTL, UNITS
from tools.native_web_assets import LAST_PYTHON, MAX_NATIVE, NOTICES, executable_name, supports_native
from tools.windows_web_continuity import (
    PHASES, collect_station, json_reader, local_getter, read_json, require, verify,
)


INSTALLATION = Path('/usr/lib/decklab')
BOOT_ID = Path('/proc/sys/kernel/random/boot_id')
PROCESS_UNITS = {'backend_pid': 'decklab-collector.service', 'agent_pid': 'decklab-agent-runner.service'}
ROLE_PIDS = (*PROCESS_UNITS, 'web_pid')
UNIT_PROPERTIES = ('Id', 'ActiveState', 'MainPID', 'InvocationID')
DIGEST = re.compile(r'[0-9a-f]{64}')
INVOCATION = re.compile(r'(?!0{32})[0-9a-f]{32}')


def unit_states():
    output = subprocess.check_output(
        [SYSTEMCTL, 'show', '--property=' + ','.join(UNIT_PROPERTIES), *UNITS, *PROCESS_UNITS.values()],
        text=True, timeout=5,
    )
    records = [dict(line.split('=', 1) for line in paragraph.splitlines())
               for paragraph in output.strip().split('\n\n')]
    return {record['Id']: record for record in records}


def select_processes(states):
    web = [name for name in UNITS if states.get(name, {}).get('ActiveState') == 'active']
    require(len(web) == 1, 'Expected one active DeckLab systemd Web unit')
    units = {'web_pid': web[0], **PROCESS_UNITS}
    pids, invocations = {}, {}
    for role, name in units.items():
        state = states[name]
        pid, invocation = state['MainPID'], state['InvocationID']
        require(state['ActiveState'] == 'active' and pid.isdecimal() and int(pid) > 0
                and INVOCATION.fullmatch(invocation), f'{name} has no active systemd process')
        pids[role], invocations[role] = int(pid), invocation
    require(len(set(pids.values())) == len(ROLE_PIDS) and len(set(invocations.values())) == len(ROLE_PIDS),
            'Web, collector and Agent must be separate systemd processes')
    return {'pids': pids, 'invocations': invocations, 'units': units}


def index_digest(path):
    with path.open('rb') as source:
        content = source.read(2 * 1024 * 1024 + 1)
    require(0 < len(content) <= 2 * 1024 * 1024, 'Local Web index is missing or too large')
    return sha256(content).hexdigest()


def selected_component(assets, base, digest):
    if not supports_native(assets.installation, base):
        active = assets.selected(None)
        require((active.digest if active else None) == digest, 'Web selection changed during observation')
        return active
    if not digest:
        return None
    directory = assets.slots / digest
    for path in (assets.root, assets.slots, directory):
        assets._trusted(path, stat.S_IFDIR)
    assets._trusted(directory / MANIFEST, stat.S_IFREG)
    manifest = read_json(directory / MANIFEST, MAX_MANIFEST)
    require(manifest.pop('archive_sha256', None) == digest, 'Web component archive digest mismatch')
    # A full station upgrade leaves the previous slot untouched. The native
    # launcher serves the installed page when that slot belongs to an older build.
    if version_key(manifest['station_version']) < version_key(base['station_version']):
        return None
    files = manifest['files']
    require(isinstance(files, dict) and len(files) < MAX_FILES, 'Invalid Web component inventory')
    browser = {name: value for name, value in files.items() if asset_name(name)}
    validate_manifest(dict(manifest, files=browser), None, base)
    executable = executable_name('linux')
    remaining = MAX_NATIVE if executable in files else MAX_BYTES
    for name, expected in files.items():
        require(name in browser or name == executable or (
            executable in files and name.startswith(NOTICES + '/') and
            all(re.fullmatch(r'[\w.~\-]+', part) and part not in ('.', '..') for part in name.split('/'))),
            'Invalid Web component path')
        path = directory / name
        for parent in reversed(path.relative_to(directory).parents):
            assets._trusted(directory / parent, stat.S_IFDIR)
        assets._trusted(path, stat.S_IFREG)
        info = path.stat()
        if name == executable:
            require(info.st_mode & 0o111 and not info.st_mode & 0o6000, 'Unsafe Web runtime mode')
        remaining -= info.st_size
        require(remaining >= 0, 'Web component exceeds size limit')
        checksum = sha256()
        with path.open('rb') as source:
            while block := source.read(1024 * 1024):
                checksum.update(block)
        require(checksum.hexdigest() == expected, 'Web component file digest mismatch')
    return AssetSet(directory, manifest['version'], digest, files.get(executable))


def snapshot(read, get, assets, read_units=unit_states):
    processes = select_processes(read_units())
    base = compatibility(assets.installation)
    selection = assets.selection()
    active = selected_component(assets, base, selection['active'])
    component = {'version': active.version, 'sha256': active.digest} if active else None
    runtime = active.runtime_sha256 if active else None
    control = read('/healthz')
    collector = read('/api/health')
    require(control['ok'] and control['role'] == 'control' and control['backend_transport'] == 'local'
            and control['pid'] == processes['pids']['web_pid'] and control['web_assets_supported']
            and control['web_assets'] == component and control['web_runtime'] == runtime,
            'Web health disagrees with the systemd process or selected local component')
    require(collector['ok'] and collector['role'] == 'collector' and collector['logging_ok']
            and collector['pid'] == processes['pids']['backend_pid'] and collector['registry_owner'] == 'go',
            'Local Go collector and its original log service are required')
    index = index_digest((active.root if active else assets.installation) / 'index.html')
    require(sha256(get('/index.html')).hexdigest() == index,
            'The actual Web listener is not serving the selected index')
    require(select_processes(read_units()) == processes and assets.selection() == selection,
            'Systemd processes or Web selection changed during observation')
    boot_id = BOOT_ID.read_text(encoding='ascii').strip()
    require(re.fullmatch(r'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}', boot_id), 'Invalid station boot ID')
    return {**processes, 'run_id': boot_id, 'base': base,
            'component': component, 'runtime_supported': control['web_runtime_supported'] is True,
            'runtime_sha256': runtime, 'index_sha256': index}


def reviewed_metadata(path):
    doc = read_json(path, 8192)
    native = doc['runtime'] is True and version_key(doc['station_version']) > LAST_PYTHON
    require(type(doc['schema']) is int and doc['schema'] == 1 and doc['component'] == 'linux-web-assets'
            and doc['edition'] in ('community', 'internal') and type(doc['runtime']) is bool
            and type(doc['size']) is int and 0 < doc['size'] <= (MAX_NATIVE if native else MAX_BYTES)
            and all(DIGEST.fullmatch(doc[key]) for key in ('sha256', 'collector_build_id', 'agent_build_id')),
            'Use reviewed Ubuntu Web component metadata')
    require(version_key(doc['version']) >= version_key(doc['station_version']),
            'Reviewed Web version is earlier than its required station')
    return doc


def check_snapshot(station, metadata, phase):
    require(all(station['base'][key] == metadata[key] for key in COMPATIBILITY_FIELDS),
            'Reviewed component does not match the installed release channel, version and role builds')
    require(not metadata['runtime'] or station['runtime_supported'],
            'Installed Web service cannot load the reviewed Web runtime')
    candidate = {'version': metadata['version'], 'sha256': metadata['sha256']}
    if phase == 'active':
        require(station['component'] == candidate
                and bool(station['runtime_sha256']) == metadata['runtime'],
                'The reviewed component and runtime type are not selected')
    else:
        require(station['component'] != candidate, 'Reviewed component was already selected or has not been rolled back')


def verify_ubuntu(samples, metadata, witness_count):
    topology = [entry['station'] for entry in samples]
    for entry in samples:
        check_snapshot(entry['station'], metadata, entry['phase'])
    result = verify(samples, metadata['version'], metadata['sha256'], role_pids=ROLE_PIDS)
    original = topology[0]
    web_invocations = []
    for station in topology:
        require(station['units'] == original['units']
                and all(station['invocations'][role] == original['invocations'][role] for role in PROCESS_UNITS),
                'Collector or Agent systemd invocation changed')
        web_invocations.append(station['invocations']['web_pid'])
    require(len(set(web_invocations[:3])) == 3 and web_invocations[2] == web_invocations[3],
            'Expected three distinct Web systemd invocations')
    require(all(station[key] == original[key] for station in topology[2:]
                for key in ('index_sha256', 'runtime_sha256')), 'The original served Web index or runtime was not restored')
    marks = [mark for entry in samples for mark in entry['live']['marks']]
    archived = [mark for entry in samples for mark in entry['archive']['marks']]
    require(marks == archived and len({boot for _, boot in marks}) == 1
            and [number for number, _ in marks] == list(range(1, witness_count + 1)),
            'The complete serial witness was not retained in both the live and archive cursors')
    captured = {source + '_bytes': samples[-1][source]['to'] - samples[0][source]['from']
                for source in ('live', 'archive')}
    return {**result, **captured, 'witness_count': witness_count, 'web_invocations': web_invocations[:3],
            'web_unit': original['units']['web_pid']}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest='action', required=True)
    for action in ('baseline', 'capture'):
        observe = actions.add_parser(action)
        observe.add_argument('--port', type=int, default=8898)
        observe.add_argument('--prompt-token', action='store_true')
        observe.add_argument('--web-metadata', type=Path, required=True)
        if action == 'capture':
            observe.add_argument('phase', choices=PHASES)
            observe.add_argument('--serial', required=True)
            observe.add_argument('--tty', required=True)
            observe.add_argument('--task', required=True)
            observe.add_argument('--marker', required=True)
            observe.add_argument('--previous', type=Path)
    check = actions.add_parser('verify')
    check.add_argument('--web-metadata', type=Path, required=True)
    check.add_argument('--witness-count', type=int, required=True)
    check.add_argument('samples', type=Path, nargs=4)
    args = parser.parse_args(argv)
    try:
        metadata = reviewed_metadata(args.web_metadata)
        if args.action == 'verify':
            require(3 <= args.witness_count <= 10000, 'Invalid expected witness count')
            result = verify_ubuntu([read_json(path) for path in args.samples], metadata, args.witness_count)
        else:
            require(sys.platform.startswith('linux') and 1 <= args.port <= 65535,
                    'Observation requires the local Ubuntu Web listener')
            token = getpass('Local DeckLab Web credential: ') if args.prompt_token else ''
            get = local_getter(args.port, token)
            read = json_reader(get)
            assets = WebAssets(INSTALLATION)
            phase = args.phase if args.action == 'capture' else 'before'

            def observed_station():
                station = snapshot(read, get, assets)
                check_snapshot(station, metadata, phase)
                return station

            if args.action == 'baseline':
                result = {'phase': 'read-only-baseline', 'station': observed_station()}
            else:
                require(re.fullmatch(r'/dev/(?:serial/by-path/)?[a-zA-Z0-9_.:+-]+', args.tty)
                        and re.fullmatch(r'[0-9a-f]{24}', args.task)
                        and re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_-]{13,63}', args.marker),
                        'Invalid tty path, task or witness marker')
                previous = read_json(args.previous) if args.previous else None
                index = PHASES.index(phase)
                require((index == 0 and previous is None) or (index > 0 and previous
                        and previous['phase'] == PHASES[index - 1]),
                        'Supply the preceding capture as --previous after the before phase')
                result = collect_station(read, observed_station, phase=phase, serial=args.serial, port=args.tty,
                                         task_id=args.task, marker=args.marker, previous=previous,
                                         normalize_port=str, port_label='tty')
    except (KeyError, TypeError, ValueError, OSError, HTTPException, subprocess.SubprocessError) as error:
        parser.exit(1, f'Ubuntu Web continuity verification failed: {error}\n')
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
