"""Compare paired fresh installations that read the same log line through Web and MCP."""
import argparse
import hashlib
import json
import math
from pathlib import Path
import re
import statistics
import sys


# Units are bytes and seconds. The last two times start at the first request for
# the installer and include download, verification, installation and startup.
METRICS = (
    'downloaded_bytes', 'total_downloaded_bytes', 'owned_allocated_bytes',
    'start_to_web_archive_s', 'start_to_mcp_archive_s',
)
TARGETS = ('total_downloaded_bytes', 'start_to_web_archive_s', 'start_to_mcp_archive_s')
SAME_INPUT = (
    'image_id', 'http_limit_bps', 'serial', 'connection_id', 'archive', 'anchor',
    'utf8_bytes', 'web_and_mcp_line_sha256',
)


def verify_artifact(path, expected_digest, installer_bytes):
    digest = hashlib.sha256()
    with path.open('rb') as package:
        for chunk in iter(lambda: package.read(1024 * 1024), b''):
            digest.update(chunk)
    if digest.hexdigest() != expected_digest or path.stat().st_size != installer_bytes:
        raise ValueError('installer differs from the measured download: ' + path.name)


def summarize(rows, baseline, candidate):
    if baseline == candidate:
        raise ValueError('choose two different installer names')
    selected = [dict(row) for row in rows if row['package'] in (baseline, candidate)]
    if not selected:
        raise ValueError('no matching samples')
    reference = selected[0]
    for row in selected:
        # Receipts from a preprovisioned machine record the installer alone.
        if ('os_downloaded_bytes' in row) != ('os_downloaded_bytes' in reference):
            raise ValueError('system dependency downloads must be measured consistently')
        os_bytes = row.get('os_downloaded_bytes', 0)
        installer_bytes = row['downloaded_bytes']
        if type(os_bytes) is not int or os_bytes < 0 or type(installer_bytes) is not int or installer_bytes <= 0:
            raise ValueError('invalid downloaded byte count')
        total = installer_bytes + os_bytes
        if row.setdefault('total_downloaded_bytes', total) != total:
            raise ValueError('total download differs from installer and system package receipts')
        if any(row[field] != reference[field] for field in SAME_INPUT):
            raise ValueError('machine, bandwidth, board or observed log line changed')
        if any(row.get(field) != reference.get(field) for field in
               ('install_profile', 'edition', 'dependency_state')):
            raise ValueError('installer profile, edition or initial dependency state changed')
        if (any(not row[key] for key in ('image_id', 'serial', 'connection_id', 'archive'))
                or type(row['anchor']) is not int or row['anchor'] < 0
                or type(row['utf8_bytes']) is not int or row['utf8_bytes'] <= 0
                or not re.fullmatch('[0-9a-f]{64}', row['web_and_mcp_line_sha256'])
                or not re.fullmatch('[0-9a-f]{64}', row['package_sha256'])):
            raise ValueError('missing installer identity or verified nonempty output')
        for metric in METRICS:
            value = row[metric]
            if type(value) not in (int, float) or not math.isfinite(value) or value <= 0:
                raise ValueError('invalid sample for ' + metric)
    groups = [[row for row in selected if row['package'] == name] for name in (baseline, candidate)]
    rounds = [{row['round'] for row in group} for group in groups]
    if rounds[0] != rounds[1] or not rounds[0] or any(len(group) != len(rounds[0]) for group in groups):
        raise ValueError('both packages need the same paired rounds, once each')
    for group in groups:
        if len({(row['package_sha256'], row['downloaded_bytes'], row['total_downloaded_bytes']) for row in group}) != 1:
            raise ValueError('installer or dependency downloads changed during the comparison')
    metrics = {}
    for key in METRICS:
        old, new = [statistics.median(row[key] for row in group) for group in groups]
        metrics[key] = {'baseline': old, 'candidate': new, 'change_percent': round(100 * (new / old - 1), 2)}
    return {
        'baseline': baseline, 'candidate': candidate,
        'baseline_sha256': groups[0][0]['package_sha256'], 'candidate_sha256': groups[1][0]['package_sha256'],
        'paired_rounds': len(rounds[0]), 'verified_output_bytes': reference['utf8_bytes'],
        'metrics': metrics,
        'meets_30_percent_in_this_scenario': all(metrics[k]['candidate'] <= 0.70 * metrics[k]['baseline']
                                                  for k in TARGETS),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('samples', type=Path)
    parser.add_argument('baseline', help='installer filename in the samples')
    parser.add_argument('candidate', help='installer filename in the samples')
    parser.add_argument('--require-target', action='store_true', help='exit 1 if a measured target is missed')
    parser.add_argument('--artifacts', nargs=2, type=Path, metavar=('OLD', 'NEW'),
                        help='verify both local installers against the measured SHA-256 values')
    args = parser.parse_args()
    try:
        report = summarize(json.loads(args.samples.read_text(encoding='utf-8')), args.baseline, args.candidate)
        if args.artifacts:
            for label, path in zip(('baseline', 'candidate'), args.artifacts):
                verify_artifact(path, report[label + '_sha256'], report['metrics']['downloaded_bytes'][label])
    except (OSError, ValueError, KeyError, TypeError) as error:
        parser.error(str(error))
    print(json.dumps(report, indent=2))
    return int(args.require_target and not report['meets_30_percent_in_this_scenario'])


if __name__ == '__main__':
    sys.exit(main())
