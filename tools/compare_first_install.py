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


def physical_uart(row, reader):
    """Use the platform enumeration for the actual handle, not its assigned display name."""
    source = reader['source']
    if row['platform'].startswith(('linux', 'ubuntu')) and source == 'linux-proc-fd':
        tty = reader['tty']
        device = Path(reader['sysfs_device'])
        if (not re.fullmatch(r'/dev/tty[A-Za-z0-9._-]+', tty)
                or not device.is_relative_to('/sys/devices')
                or device == Path('/sys/devices') or '..' in device.parts or 'virtual' in device.parts
                or not re.fullmatch('[0-9]+:[0-9]+', reader['rdev']) or reader.get('exclusive_flock') is not True):
            raise ValueError('expected a host tty with a hardware device and an observed device number')
        return source, str(device), tty, reader['rdev']
    if row['platform'].startswith('windows') and source == 'windows-com-handle':
        instance = reader['pnp_instance_id']
        if (not re.fullmatch(r'COM[1-9][0-9]*', reader['com_port'], re.I)
                or not re.fullmatch(r'(USB|FTDIBUS|PCI|ACPI)\\[^\s]+', instance, re.I)
                or reader['uart_id'] != instance.upper()
                or type(reader.get('share_mode')) is not int or reader['share_mode'] != 0):
            raise ValueError('expected a native COM handle associated with its hardware instance')
        return source, instance.upper(), reader['com_port'].upper()
    raise ValueError('missing platform evidence for a physical serial reader')


def verify_live(row, markers):
    if row.get('source_kind') != 'physical-uart':
        raise ValueError('physical UART measurements require a live hardware receipt for every sample')
    receipt = row['live']
    challenge = receipt['marker']
    if not isinstance(challenge, str) or not re.fullmatch(r'DL-LIVE-[0-9a-f]{32}', challenge):
        raise ValueError("expected a new UART challenge for this installation")
    raw = challenge.encode('ascii')
    marker = hashlib.sha256(raw).hexdigest()
    if receipt['marker_sha256'] != marker or marker in markers:
        raise ValueError('each installation needs a fresh and uniquely measured UART marker')
    markers.add(marker)
    emitter = receipt['emitter']
    if (emitter['source'] != 'board-console' or emitter['serial'] != row['serial']
            or emitter['sha256'] != marker or not emitter['receipt_id']):
        raise ValueError('missing independent board console emission for this challenge')
    before, after = receipt['reader_before'], receipt['reader_after']
    fields = ('uart_id', 'connection_id', 'pid', 'process_start_id', 'read_handles', 'package_sha256')
    if (any(before[k] != after[k] for k in fields) or before['connection_id'] != row['connection_id']
            or before['package_sha256'] != row['package_sha256'] or not before['uart_id'] or not before['process_start_id']
            or type(before['pid']) is not int or before['pid'] <= 0
            or any(type(r['read_handles']) is not int or r['read_handles'] != 1 for r in (before, after))):
        raise ValueError('UART evidence must retain one reader for this package and connection')
    hardware = physical_uart(row, before)
    if hardware != physical_uart(row, after):
        raise ValueError('physical serial device changed within the installation')
    if hardware[0] == 'windows-com-handle':
        collector = before.get('collector_pid')
        opened = str(before.get('collector_start_id', ''))
        reader_started = str(before['process_start_id'])
        if (type(collector) is not int or collector <= 4 or not opened.isdecimal()
                or not reader_started.isdecimal() or not 0 < int(opened) <= int(reader_started)
                or before.get('collector_pid') != after.get('collector_pid')
                or before.get('collector_start_id') != after.get('collector_start_id')
                or any(witness.get('boot_id') != receipt.get('boot_id') for witness in (before, after))):
            raise ValueError('Windows collector process or host boot changed during the measurement')
    stamps = ('start_ns', 'download_verified_ns', 'installer_exited_ns', 'browser_armed_ns', 'mcp_armed_ns',
              'issued_ns', 'browser_visible_ns', 'mcp_read_ns')
    start, verified, installed, browser_armed, mcp_armed, issued, browser_time, mcp_time = [receipt[k] for k in stamps]
    times = [receipt[k] for k in stamps] + [before['observed_ns'], after['observed_ns']]
    if (not receipt.get('boot_id') or any(type(n) is not int or n < 0 for n in times)
            or not start < verified < installed <= min(browser_armed, mcp_armed)
            or not installed <= before['observed_ns'] <= issued
            or not max(browser_armed, mcp_armed) <= issued <= min(browser_time, mcp_time)
            or max(browser_time, mcp_time) > after['observed_ns']):
        raise ValueError('both readers must be armed after installation and observe the challenge after emission')
    browser, mcp = receipt['browser'], receipt['mcp']
    expecting, mcp_arm = receipt['browser_expecting'], receipt['mcp_arm']
    if (expecting.get('event') != 'expecting' or expecting.get('connection_id') != row['connection_id']
            or expecting.get('off') != browser.get('armed_off') or mcp_arm.get('tool') != 'read_terminal'
            or mcp_arm.get('off') != mcp.get('armed_off') or mcp_arm.get('sid') != 'serial'
            or any(mcp_arm.get(k) != row[k] for k in ('key', 'serial', 'connection_id'))):
        raise ValueError('initial live cursors must come from this browser and MCP serial session')
    if (browser.get('source') != 'serial-sse-delta' or browser.get('renderer') != 'visible-xterm-dom'
            or browser.get('event') != 'visible' or not CHROMIUM_VERSION.fullmatch(browser['browser'])):
        raise ValueError('expected a visible Chromium terminal receipt for a live serial delta')
    if (mcp.get('protocol') != 'streamable-http' or mcp.get('tool') != 'read_terminal'
            or mcp.get('sid') != 'serial' or mcp.get('gap') is not False
            or type(mcp.get('truncated_bytes')) is not int or mcp['truncated_bytes'] != 0):
        raise ValueError('expected a contiguous Streamable HTTP read_terminal response')
    for observed in (browser, mcp):
        if any(observed.get(k) != row[k] for k in ('key', 'serial', 'connection_id')):
            raise ValueError('live channel evidence belongs to another board or connection')
        armed, begin, end, last = [observed[k] for k in ('armed_off', 'start_off', 'end_off', 'frame_end_off')]
        if (observed['sha256'] != marker or any(type(n) is not int for n in (armed, begin, end, last))
                or not 0 <= armed <= begin < end <= last or end - begin != len(raw)):
            raise ValueError('live bytes must match this challenge in full after the armed cursor')
    if (browser['start_off'] != mcp['start_off'] or browser['end_off'] != mcp['end_off']
            or type(mcp['request_off']) is not int or not mcp['armed_off'] <= mcp['request_off'] <= mcp['start_off']):
        raise ValueError('the MCP read and visible event must cover the same UART bytes')
    row.update(start_to_browser_live_s=(browser_time - start) / 1_000_000_000,
               start_to_mcp_live_s=(mcp_time - start) / 1_000_000_000, browser_version=browser['browser'])
    # Use the same host clock for the full measurement. Installed and download stages
    # from another run must not overstate or understate setup and collector startup.
    stage = 'apt_s' if 'apt_s' in row else 'install_s'
    for field, elapsed in (('download_and_verify_s', verified - start), (stage, installed - verified)):
        measured = elapsed / 1_000_000_000
        if field in row and not math.isclose(row[field], measured, rel_tol=0, abs_tol=.001):
            raise ValueError('reported installation stages differ from observed timestamps')
        row[field] = measured
    return (before['uart_id'], *hardware[:2]), len(raw)


def summarize(rows, baseline, candidate, *, require_browser=False, require_physical=False, allow_profile_change=False):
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
    comparable = ('edition', 'dependency_state') if require_physical or allow_profile_change \
        else ('install_profile', 'edition', 'dependency_state')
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
        if any(row.get(field) != reference.get(field) for field in comparable):
            raise ValueError('installer profile, edition or initial dependency state changed')
        if allow_profile_change and row.get('install_profile') not in ('full', 'complete', 'station'):
            raise ValueError('expected a recorded full or station installer profile')
        if (any(not row[key] for key in ('image_id', 'serial', 'connection_id'))
                or not SHA256.fullmatch(row['package_sha256'])):
            raise ValueError('missing installer or board identity')
        if require_physical:
            if row.get('edition') not in ('internal', 'community'):
                raise ValueError('physical samples must identify their release channel')
            if (not row.get('dependency_state') or not row.get('install_profile')
                    or 'os_downloaded_bytes' not in row or not row.get('key')):
                raise ValueError('physical comparison needs the installer profile, dependency state and its download cost')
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
        if len({row.get('install_profile') for row in group}) != 1:
            raise ValueError('default installer profile changed between rounds of the same version')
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
        report['stimulus'] = 'same fresh board console marker after both clients are ready'
        report['verified_output_bytes_per_sample'] = [length for _, length in live_readers]
    else:
        report['verified_output_bytes'] = reference['utf8_bytes']
    if 'install_profile' in reference:
        report['install_profiles'] = {label: group[0]['install_profile']
                                      for label, group in zip(('baseline', 'candidate'), groups)}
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
    parser.add_argument('--allow-profile-change', action='store_true',
                        help='compare full and station installers while requiring one recorded profile per version')
    parser.add_argument('--artifacts', nargs=2, type=Path, metavar=('OLD', 'NEW'),
                        help='verify both local installers against the measured SHA-256 values')
    args = parser.parse_args()
    try:
        report = summarize(json.loads(args.samples.read_text(encoding='utf-8')), args.baseline, args.candidate,
                           require_browser=args.chromium, require_physical=args.physical_uart,
                           allow_profile_change=args.allow_profile_change)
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
