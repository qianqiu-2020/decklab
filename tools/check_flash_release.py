#!/usr/bin/env python3
"""Check the physical flashing regression evidence for a release candidate."""
import argparse
import hashlib
import json
from pathlib import Path
import re


DISTRIBUTIONS = ('debian', 'bianbu', 'buildroot')
MODES = ('normal', 'url', 'ram')
CASES = tuple(f'{distribution}/{mode}' for distribution in DISTRIBUTIONS for mode in MODES)
PROFILES = {'full': CASES, 'paths': ('debian/normal', 'bianbu/url', 'buildroot/ram')}
EVIDENCE = ('task', 'protocol', 'console', 'readback')
SHA256 = re.compile('[0-9a-f]{64}')


def file_sha256(path):
    digest = hashlib.sha256()
    with path.open('rb') as source:
        while block := source.read(1024 * 1024):
            digest.update(block)
    return digest.hexdigest()


def evidence_path(root, name):
    path = Path(name)
    if path.is_absolute() or '..' in path.parts:
        raise ValueError('evidence path must be relative to the report')
    path = (root / path).resolve()
    if not path.is_relative_to(root) or not path.is_file() or not path.stat().st_size:
        raise ValueError(f'missing or invalid evidence file: {name}')
    return path


def check_report(path, version, packages, profile='full'):
    if path is None:
        raise ValueError('physical flashing regression report is required')
    path = path.resolve()
    report = json.loads(path.read_text(encoding='utf-8'))
    if report['schema'] != 1 or report['version'] != version or report['packages_sha256'] != packages:
        raise ValueError('flashing report does not match the release installers')
    if not report['reviewed_by'].strip():
        raise ValueError('flashing evidence must be reviewed')
    # The reviewer chooses the scope. A report cannot opt itself into a
    # smaller set of checks, and a partial run cannot stand in for a full one.
    if profile not in PROFILES or report.get('profile', 'full') != profile:
        raise ValueError('unexpected flashing regression profile')
    if profile != 'full' and set(report['cases']) != set(PROFILES[profile]):
        raise ValueError('unexpected paths in the representative flashing report')

    task_ids = set()
    for case_id in PROFILES[profile]:
        try:
            distribution, mode = case_id.split('/')
            image = report['images'][distribution]
            row = report['cases'][case_id]
            if row['status'] != 'passed':
                raise ValueError('case has not passed')
            if not image['name'].strip() or not SHA256.fullmatch(image['sha256']) or row['image_sha256'] != image['sha256']:
                raise ValueError('case does not match the pinned original image')
            files = {kind: evidence_path(path.parent, row[kind]) for kind in EVIDENCE}
            task = json.loads(files['task'].read_text(encoding='utf-8'))['task']
            task_id = task['id']
            if not re.fullmatch('[0-9a-f]{24}', task_id) or task_id in task_ids or task['state'] != 'completed':
                raise ValueError('expected a distinct completed DeckLab task')
            task_ids.add(task_id)
            flash, result = task['flash'], task['result']
            serial = row['board_serial']
            if not serial.strip() or (serial not in task.get('board_targets', [])
                                      and serial != flash.get('resolved_serial')):
                raise ValueError('task does not identify the tested board')
            if mode == 'ram':
                if (task['kind'] != 'ram-boot' or result['handoff'] != 'acknowledged'
                        or result['write_result'] != 'not-started'
                        or result['ram_boot']['image_sha256'] != image['sha256']):
                    raise ValueError('RAM boot handoff or source receipt does not match')
            elif task['kind'] != 'flash' or result['write_result'] != 'completed':
                raise ValueError('expected a completed flash write')
            elif mode == 'normal':
                if not flash.get('plan_id') or result['verify_result'] != 'verified':
                    raise ValueError('expected a verified normal flash')
            else:
                media = result['media_written']
                expected_media = {'system'} if distribution == 'bianbu' else {'system', 'nor'}
                verified = result['verify_result'] == 'zip-crc' and image['name'].lower().endswith('.zip')
                if result['verify_result'] in ('archive-sha256', 'pinned-archive'):
                    verified = result.get('archive_sha256') == image['sha256']
                if flash.get('operation') != 'stream' or set(media) != expected_media or not verified:
                    raise ValueError('URL flash source verification or written media does not match the case')
                builtin = result.get('layout_source') == 'builtin'
                if distribution == 'debian' and not (builtin and result['verify_result'] == 'pinned-archive'):
                    raise ValueError('Debian URL case must exercise the pinned built-in layout')
                if distribution == 'bianbu' and builtin:
                    raise ValueError('Bianbu URL case must read the layout directly from the archive')
                if distribution == 'buildroot' and (result['verify_result'] != 'zip-crc'
                        or Path(media['nor']['partition_table']).name.lower() != 'partition_4m.json'):
                    raise ValueError('Buildroot URL case must exercise ZIP CRC and the 4 MiB NOR table fallback')
        except (KeyError, TypeError, AttributeError, ValueError, OSError) as error:
            raise ValueError(f'{case_id}: {error}') from error


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('report', type=Path, nargs='?')
    parser.add_argument('--version', required=True)
    parser.add_argument('--linux', type=Path, required=True)
    parser.add_argument('--windows', type=Path, required=True)
    parser.add_argument('--profile', choices=PROFILES, default='full',
                        help='full checks all nine combinations, paths checks one complete run per operation')
    args = parser.parse_args()
    try:
        packages = {platform: file_sha256(path) for platform, path in (
            ('linux', args.linux), ('windows', args.windows))}
        if args.report is None:
            report = {'schema': 1, 'version': args.version, 'packages_sha256': packages, 'reviewed_by': '',
                      'images': {name: {'name': '', 'sha256': ''} for name in DISTRIBUTIONS},
                      'cases': {case: dict.fromkeys(('status', 'board_serial', 'image_sha256', *EVIDENCE), '')
                                for case in PROFILES[args.profile]}}
            if args.profile != 'full':
                report['profile'] = args.profile
            print(json.dumps(report, indent=2))
            return
        check_report(args.report, args.version, packages, args.profile)
    except (KeyError, TypeError, AttributeError, ValueError, OSError) as error:
        parser.exit(1, f'Flashing regression failed: {error}\n')
    print(f'Flashing regression verified: {args.version}, {args.profile}, {len(PROFILES[args.profile])} cases')


if __name__ == '__main__':
    main()
