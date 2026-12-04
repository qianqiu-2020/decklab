"""Check a Web candidate's base installers against the current formal releases."""
import argparse
from datetime import datetime, timezone
from functools import partial
import json
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from decklab_core import updates
from tools.check_published_editions import read_release
from tools.verify_release import read_web_predecessors


def check_channel(receipts, opener, base=None):
    """Match the original verified installer to both views of its own channel."""
    latest = read_release(base + '/latest.json' if base else updates.LATEST, opener, base)
    version = latest.get('version')
    result = {'latest_status': latest['status'], 'latest_version': version, 'platforms': {}}
    if latest['status'] != 'published':
        return result

    matching = any(receipt['base']['station_version'] == version for receipt in receipts.values())
    if matching:
        target_url = (f'{base}/v{version}/release.json' if base else
                      updates.LATEST.rsplit('/', 1)[0] + '/tags/v' + version)
        versioned = read_release(target_url, opener, base, version)
        result['versioned_status'] = versioned['status']

    for platform, receipt in receipts.items():
        claimed = receipt['base']['station_version']
        row = {'base_version': claimed, 'profile': receipt['profile'],
               'expected_installer': receipt['predecessor_installer']}
        result['platforms'][platform] = row
        if claimed != version:
            row['status'] = 'not_current'
            continue
        if versioned['status'] != 'published':
            row['status'] = 'versioned_release_unavailable'
            continue
        kind = platform + '-station' if receipt['profile'] == 'station' else platform
        latest_installer = latest['assets'].get(kind)
        versioned_installer = versioned['assets'].get(kind)
        row.update(latest_installer=latest_installer, versioned_installer=versioned_installer)
        if latest_installer is None or versioned_installer is None:
            row['status'] = 'installer_missing'
        elif latest_installer != versioned_installer:
            row['status'] = 'channel_metadata_differs'
        elif versioned_installer != row['expected_installer']:
            row['status'] = 'installer_differs'
        else:
            row['status'] = 'verified'
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--version', required=True, help='Web candidate version')
    parser.add_argument('--public-source-commit', required=True, help='reviewed candidate commit')
    parser.add_argument('--web-predecessor', type=Path, action='append', required=True,
                        help='community predecessor-release.json (repeatable)')
    parser.add_argument('--internal-web-predecessor', type=Path, action='append', default=[],
                        help='internal predecessor-release.json (repeatable)')
    parser.add_argument('--internal-config', type=Path, help='installed internal channel configuration and CA')
    args = parser.parse_args(argv)
    if bool(args.internal_web_predecessor) != bool(args.internal_config):
        parser.error('internal predecessor receipts and --internal-config must be supplied together')

    sources = [('community', args.web_predecessor, updates.open_github, None)]
    try:
        updates.version_key(args.version)
        if args.internal_config:
            channel = updates.packaged_update_channel(args.internal_config)
            if not channel:
                raise ValueError('Expected internal installation configuration')
            base = channel['nexus_base']
            opener = partial(updates.open_nexus, base=base, config_root=args.internal_config)
            sources.append(('internal', args.internal_web_predecessor, opener, base))
        receipts = {edition: read_web_predecessors(paths, args.version, edition, args.public_source_commit)
                    for edition, paths, _, _ in sources}
        if args.internal_config and any(set(rows) != {'linux', 'windows'} for rows in receipts.values()):
            raise ValueError('Paired preflight requires Linux and Windows predecessor receipts for each channel')
    except (AttributeError, KeyError, OSError, TypeError, ValueError) as exc:
        parser.exit(2, f'Invalid input: {exc}\n')

    channels = {edition: check_channel(receipts[edition], opener, base)
                for edition, _, opener, base in sources}
    verified = all(set(state['platforms']) == set(receipts[edition])
                   and all(row['status'] == 'verified' for row in state['platforms'].values())
                   for edition, state in channels.items())
    report = {'schema': 1, 'checked_at': datetime.now(timezone.utc).isoformat(), 'version': args.version,
              'public_source_commit': args.public_source_commit,
              'result': 'verified' if verified else 'predecessor_unverified', 'channels': channels}
    print(json.dumps(report, indent=2))
    return 0 if verified else 1


if __name__ == '__main__':
    raise SystemExit(main())
