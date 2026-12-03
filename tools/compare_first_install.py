"""Compare paired fresh installations using archive or live UART evidence."""
import argparse
import hashlib
import json
import math
from pathlib import Path
import re
import statistics
import sys


# Elapsed times start at the first request for the installer and include
# download, verification, installation and startup within that sample.
METRICS = (
    'downloaded_bytes', 'total_downloaded_bytes', 'owned_allocated_bytes',
    'start_to_web_archive_s', 'start_to_mcp_archive_s',
)
TARGETS = ('total_downloaded_bytes', 'start_to_web_archive_s', 'start_to_mcp_archive_s')
BROWSER_TIME = 'start_to_browser_archive_s'
BROWSER_FIELDS = {BROWSER_TIME, 'browser_version', 'browser_line_sha256'}
LIVE_TARGETS = ('total_downloaded_bytes', 'start_to_browser_live_s', 'start_to_mcp_live_s')
CHROMIUM_VERSION = re.compile(r'(?:Chrome|Chromium|HeadlessChrome|Edg)/[0-9]+(?:\.[0-9]+){3}')
SHA256 = re.compile(r'[0-9a-f]{64}')
SAME_INPUT = (
    'image_id', 'http_limit_bps', 'serial', 'connection_id', 'archive', 'anchor',
    'utf8_bytes', 'web_and_mcp_line_sha256',
)


def verify_artifact(path, expected_digest, installer_bytes):
    if not path.is_file():
        raise ValueError('missing installation file: ' + path.name)
    digest = hashlib.sha256()
    with path.open('rb') as package:
        for chunk in iter(lambda: package.read(1024 * 1024), b''):
            digest.update(chunk)
    if digest.hexdigest() != expected_digest or path.stat().st_size != installer_bytes:
        raise ValueError('file differs from the measured download: ' + path.name)


def payload_bytes(row):
    """A bootstrap executable and its payload together make up one installer."""
    files = row.get('payload_downloads', {})
    if not isinstance(files, dict):
        raise ValueError('invalid payload downloads')
    names = {row['package'].lower()}
    total = 0
    for name, receipt in files.items():
        if (not isinstance(name, str) or not re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9._-]{0,254}', name)
                or name.endswith('.') or name.lower() in names):
            raise ValueError('invalid or duplicate payload filename')
        if (not isinstance(receipt, dict) or set(receipt) != {'bytes', 'sha256'}
                or type(receipt['bytes']) is not int or receipt['bytes'] <= 0
                or not isinstance(receipt['sha256'], str) or not re.fullmatch('[0-9a-f]{64}', receipt['sha256'])):
            raise ValueError('payload needs a positive byte count and SHA-256')
        names.add(name.lower())
        total += receipt['bytes']
    return total


def verify_live(row, markers):
    if row.get('source_kind') != 'physical-uart':
        raise ValueError('physical UART measurements require a live hardware receipt for every sample')
    receipt = row['live']
    marker = receipt['marker_sha256']
    if not SHA256.fullmatch(marker) or marker in markers:
        raise ValueError('each installation needs a fresh and uniquely measured UART marker')
    markers.add(marker)
    start, issued, browser_time, mcp_time = (receipt[k] for k in
                                            ('start_ns', 'issued_ns', 'browser_visible_ns', 'mcp_read_ns'))
    if (any(type(value) is not int or value < 0 for value in (start, issued, browser_time, mcp_time))
            or not start < issued <= min(browser_time, mcp_time) or not receipt.get('boot_id')):
        raise ValueError('live marker and both readers must follow download start on one host clock')
    reader = receipt['reader_before']
    reader_fields = ('uart_id', 'connection_id', 'pid', 'process_start_id', 'read_handles')
    if (any(reader[key] != receipt['reader_after'][key] for key in reader_fields)
            or reader['connection_id'] != row['connection_id']
            or not reader.get('uart_id') or not reader.get('process_start_id')
            or type(reader.get('pid')) is not int or reader['pid'] <= 0
            or type(reader.get('read_handles')) is not int or reader['read_handles'] != 1):
        raise ValueError('UART evidence must retain one reader and the same connection')
    offsets = []
    for channel, protocol in (('browser', 'serial-sse'), ('mcp', 'streamable-http')):
        result = receipt[channel]
        begin, end = result['start_off'], result['end_off']
        if (result['protocol'] != protocol or result['line_sha256'] != marker
                or type(begin) is not int or type(end) is not int or not 0 <= begin < end):
            raise ValueError('both readers must observe the fresh UART marker through their live protocols')
        offsets.append((begin, end))
    if offsets[0] != offsets[1]:
        raise ValueError('browser and MCP read different UART byte ranges')
    browser = receipt['browser']['version']
    if not CHROMIUM_VERSION.fullmatch(browser):
        raise ValueError('live browser evidence must identify Chromium')
    row.update(start_to_browser_live_s=(browser_time - start) / 1_000_000_000,
               start_to_mcp_live_s=(mcp_time - start) / 1_000_000_000,
               browser_version=browser)
    return reader['uart_id'], offsets[0][1] - offsets[0][0]


def summarize(rows, baseline, candidate, *, require_browser=False, require_physical=False):
    if baseline == candidate:
        raise ValueError('choose two different installer names')
    selected = [dict(row) for row in rows if row['package'] in (baseline, candidate)]
    if not selected:
        raise ValueError('no matching samples')
    reference = selected[0]
    with_browser = not require_physical and (require_browser or any(BROWSER_FIELDS.intersection(row) for row in selected))
    metrics_to_compare = (*METRICS, BROWSER_TIME) if with_browser else METRICS
    targets = (*TARGETS, BROWSER_TIME) if with_browser else TARGETS
    if require_physical:
        metrics_to_compare = ('downloaded_bytes', 'owned_allocated_bytes', *LIVE_TARGETS)
        targets = LIVE_TARGETS
        same_input = ('platform', 'image_id', 'http_limit_bps', 'serial')
    else:
        same_input = SAME_INPUT
    endpoints = [key for key in metrics_to_compare if key.startswith('start_to_')]
    install_stage = next((key for key in ('apt_s', 'install_s')
                          if all(key in row and 'download_and_verify_s' in row for row in selected)), None)
    markers, live_readers = set(), []
    for row in selected:
        # Receipts from a preprovisioned machine record the installer alone.
        if ('os_downloaded_bytes' in row) != ('os_downloaded_bytes' in reference):
            raise ValueError('system dependency downloads must be measured consistently')
        os_bytes = row.get('os_downloaded_bytes', 0)
        installer_bytes = row['downloaded_bytes']
        if type(os_bytes) is not int or os_bytes < 0 or type(installer_bytes) is not int or installer_bytes <= 0:
            raise ValueError('invalid downloaded byte count')
        total = installer_bytes + os_bytes + payload_bytes(row)
        if row.setdefault('total_downloaded_bytes', total) != total:
            raise ValueError('total download differs from installer, payload and system package receipts')
        if any(row[field] != reference[field] for field in same_input):
            raise ValueError('machine, bandwidth, board or observed log line changed')
        if any(row.get(field) != reference.get(field) for field in
               ('install_profile', 'edition', 'dependency_state')):
            raise ValueError('installer profile, edition or initial dependency state changed')
        if (any(not row[key] for key in ('image_id', 'serial', 'connection_id'))
                or not SHA256.fullmatch(row['package_sha256'])):
            raise ValueError('missing installer or board identity')
        if require_physical:
            if row.get('edition') not in ('internal', 'community'):
                raise ValueError('physical samples must identify their release channel')
            live_readers.append(verify_live(row, markers))
            if live_readers[-1][0] != live_readers[0][0] or row['browser_version'] != reference['browser_version']:
                raise ValueError('all physical samples must identify the same UART and Chromium version')
        elif (not row['archive'] or type(row['anchor']) is not int or row['anchor'] < 0
                or type(row['utf8_bytes']) is not int or row['utf8_bytes'] <= 0
                or not SHA256.fullmatch(row['web_and_mcp_line_sha256'])):
            raise ValueError('missing verified nonempty archive output')
        if with_browser:
            if not BROWSER_FIELDS.issubset(row):
                raise ValueError('each round of both installers needs a complete browser receipt')
            version = row['browser_version']
            if (not isinstance(version, str) or not CHROMIUM_VERSION.fullmatch(version)
                    or version != reference['browser_version']):
                raise ValueError('all browser receipts must identify the same Chromium version')
            if row['browser_line_sha256'] != row['web_and_mcp_line_sha256']:
                raise ValueError('browser did not show the verified Web and MCP archive line')
        for metric in metrics_to_compare:
            value = row[metric]
            if type(value) not in (int, float) or not math.isfinite(value) or value <= 0:
                raise ValueError('invalid sample for ' + metric)
        install_s = row.get('apt_s', row.get('install_s'))
        if install_s is not None and 'download_and_verify_s' in row:
            times = (row['download_and_verify_s'], install_s)
            if any(type(t) not in (int, float) or not math.isfinite(t) or t <= 0 for t in times):
                raise ValueError('invalid download or installation time')
            for key in endpoints:
                seconds = row[key] - sum(times)
                if seconds < -0.001:  # Some archived receipts rounded each timestamp to milliseconds.
                    raise ValueError('observed output predates completion of the measured installation')
                row[key.replace('start_to_', 'installed_to_', 1)] = max(0, seconds)
    groups = [[row for row in selected if row['package'] == name] for name in (baseline, candidate)]
    rounds = [{row['round'] for row in group} for group in groups]
    if rounds[0] != rounds[1] or not rounds[0] or any(len(group) != len(rounds[0]) for group in groups):
        raise ValueError('both packages need the same paired rounds, once each')
    for group in groups:
        if len({(row['package_sha256'], row['downloaded_bytes'], row['total_downloaded_bytes']) for row in group}) != 1:
            raise ValueError('installer or dependency downloads changed during the comparison')
        if any(row.get('payload_downloads', {}) != group[0].get('payload_downloads', {}) for row in group):
            raise ValueError('payload identity changed during the comparison')
    metrics = {}
    if install_stage:
        metrics_to_compare = (*metrics_to_compare, 'download_and_verify_s', install_stage,
                              *(key.replace('start_to_', 'installed_to_', 1) for key in endpoints))
    for key in metrics_to_compare:
        old, new = [statistics.median(row[key] for row in group) for group in groups]
        metrics[key] = {'baseline': old, 'candidate': new,
                        'change_percent': round(100 * (new / old - 1), 2) if old else None}
    report = {
        'baseline': baseline, 'candidate': candidate,
        'baseline_sha256': groups[0][0]['package_sha256'], 'candidate_sha256': groups[1][0]['package_sha256'],
        'paired_rounds': len(rounds[0]),
        'source_kind': 'physical-uart' if require_physical else 'archive',
        'metrics': metrics,
        'meets_30_percent_in_this_scenario': all(metrics[k]['candidate'] <= 0.70 * metrics[k]['baseline']
                                                  for k in targets),
    }
    if require_physical:
        report['verified_output_bytes_per_sample'] = [length for _, length in live_readers]
    else:
        report['verified_output_bytes'] = reference['utf8_bytes']
    if with_browser or require_physical:
        report['browser_version'] = reference['browser_version']
    if any(group[0].get('payload_downloads') for group in groups):
        report['payload_downloads'] = {label: group[0].get('payload_downloads', {})
                                       for label, group in zip(('baseline', 'candidate'), groups)}
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('samples', type=Path)
    parser.add_argument('baseline', help='installer filename in the samples')
    parser.add_argument('candidate', help='installer filename in the samples')
    parser.add_argument('--require-target', action='store_true', help='exit 1 if a measured target is missed')
    parser.add_argument('--chromium', action='store_true', help='require visible Chromium output in every round')
    parser.add_argument('--physical-uart', action='store_true',
                        help='require a fresh physical UART marker in every installation and reject archive replay')
    parser.add_argument('--artifacts', nargs=2, type=Path, metavar=('OLD', 'NEW'),
                        help='verify both local installers against the measured SHA-256 values')
    args = parser.parse_args()
    try:
        report = summarize(json.loads(args.samples.read_text(encoding='utf-8')), args.baseline, args.candidate,
                           require_browser=args.chromium, require_physical=args.physical_uart)
        if args.artifacts:
            for label, path in zip(('baseline', 'candidate'), args.artifacts):
                verify_artifact(path, report[label + '_sha256'], report['metrics']['downloaded_bytes'][label])
                for name, payload in report.get('payload_downloads', {}).get(label, {}).items():
                    verify_artifact(path.with_name(name), payload['sha256'], payload['bytes'])
    except (OSError, ValueError, KeyError, TypeError) as error:
        parser.error(str(error))
    print(json.dumps(report, indent=2))
    return int(args.require_target and not report['meets_30_percent_in_this_scenario'])


if __name__ == '__main__':
    sys.exit(main())
