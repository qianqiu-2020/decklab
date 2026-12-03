"""Read both official release channels and optionally verify the downloaded bytes."""
import argparse
from datetime import datetime, timezone
from functools import partial
from http.client import HTTPException
import json
from pathlib import Path
import re
import sys
from urllib.error import HTTPError

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from decklab_core import updates

COMPONENTS = ('linux-station', 'linux-desktop', 'windows-station', 'windows-desktop')
PRIVATE_COMPONENTS = ('linux-titanx', 'windows-titanx')
OPTIONAL_COMPONENTS = tuple(platform + '-' + kind for platform in ('linux','windows')
                            for kind in ('web-assets','web-assets-metadata')) + updates.MODBUS_COMPONENTS


def read_release(url, opener, base=None, requested=None):
    try:
        with opener(url) as response:
            raw = response.read(1024 * 1024 + 1)
        if len(raw) > 1024 * 1024:
            raise ValueError('oversized metadata')
        data = json.loads(raw)
        if base:
            if data['schema'] != 1 or data.get('edition', 'internal') != 'internal':
                raise ValueError('wrong release schema or edition')
            version = data['version']
        else:
            if data['draft'] is not False or data['prerelease'] is not False:
                return {'status': 'not_formal'}
            if not data['tag_name'].startswith('v'):
                raise ValueError('invalid version tag')
            version = data['tag_name'][1:]
        updates.version_key(version)
        if requested is not None and version != requested:
            return {'status': 'wrong_version', 'version': version}
        assets = {}
        component_set = (*COMPONENTS, *OPTIONAL_COMPONENTS, *(PRIVATE_COMPONENTS if base else ()))
        for kind in ('linux', 'windows', *component_set):
            platform = kind.partition('-')[0]
            component = kind if kind in component_set else None
            item = updates.release_package(data, version, base, platform, component)
            if item:
                assets[kind] = {key: item[key] for key in ('name', 'size', 'sha256')}
        defaults = None
        if base and 'default_installers' in data:
            defaults = {platform: assets.get(platform + '-station', assets.get(platform))
                        for platform in ('linux', 'windows')}
            if data['default_installers'] != defaults or not all(defaults.values()):
                raise ValueError('default installers do not match the published package profiles')
        center_name = f'decklab-center-{version}.pyz'
        if base:
            center = data.get('center', {})
            if center.get('name') == center_name:
                assets['center'] = {key: center[key] for key in ('name', 'size', 'sha256')}
        else:
            expected = f'{updates.PROJECT}/releases/download/v{version}/{center_name}'
            matches = [a for a in data['assets'] if a.get('name') == center_name]
            if len(matches) == 1 and matches[0].get('browser_download_url') == expected and matches[0].get('state') == 'uploaded':
                item = matches[0]
                digest = item.get('digest') or ''
                if digest.startswith('sha256:'):
                    assets['center'] = {'name': center_name, 'sha256': digest[7:], 'size': item['size']}
        if 'center' in assets:
            center = assets['center']
            if (type(center['size']) is not int or not 0 < center['size'] <= updates.MAX_PACKAGE
                    or not re.fullmatch('[a-f0-9]{64}', center['sha256'])):
                raise ValueError('invalid center metadata')
        missing = sorted({'linux', 'windows'} - assets.keys())
        if missing:
            return {'status': 'incomplete', 'version': version, 'assets': assets, 'missing_installers': missing}
        result = {'status': 'published', 'version': version, 'assets': assets}
        if defaults is not None:
            result['default_installers'] = defaults
        return result
    except HTTPError as exc:
        exc.close()
        return {'status': 'not_found' if exc.code == 404 else 'request_error', 'http_status': exc.code}
    except (OSError, HTTPException) as exc:
        return {'status': 'request_error', 'error': type(exc).__name__}
    except (AttributeError, KeyError, TypeError, ValueError) as exc:
        return {'status': 'invalid_metadata', 'error': type(exc).__name__}


def verify_downloads(target, opener, base):
    version = target['version']
    prefix = f'{base}/v{version}/' if base else f'{updates.PROJECT}/releases/download/v{version}/'
    results = {}
    for kind, asset in target['assets'].items():
        row = {'name': asset['name']}
        try:
            with opener(prefix + asset['name']) as response:
                row.update(updates.verify_package_stream(response, asset))
            row['status'] = 'verified'
        except HTTPError as exc:
            exc.close()
            row.update(status='request_error', http_status=exc.code)
        except (OSError, HTTPException) as exc:
            row.update(status='request_error', error=type(exc).__name__)
        except updates.UpdateError:
            row['status'] = 'verification_failed'
        results[kind] = row
    return results


def audit_channel(latest_url, target_url, opener, base, version, expected, *, downloads=False):
    latest = read_release(latest_url, opener, base)
    target = read_release(target_url, opener, base, version)
    result = {'latest': latest, 'requested': target}
    if target['status'] == 'published' and expected is not None:
        result['candidate_asset_differences'] = sorted(kind for kind, item in expected.items()
                                                       if target['assets'].get(kind) != item)
    if latest['status'] == target['status'] == 'published' and latest['version'] == target['version']:
        result['latest_matches_versioned_assets'] = (latest['assets'] == target['assets']
                                                    and latest.get('default_installers') == target.get('default_installers'))
    if downloads and target['status'] == 'published':
        result['downloads'] = verify_downloads(target, opener, base)
    return result


def shared_modbus_differences(assets):
    community, internal = assets['community'], assets['internal']
    if not (community.keys() | internal.keys()).intersection(updates.MODBUS_COMPONENTS):
        return []
    return [role for role in updates.MODBUS_COMPONENTS
            if role not in community or role not in internal or community[role] != internal[role]]


def summarize(channels, version):
    status = {edition: state['requested']['status'] for edition, state in channels.items()}
    count = sum(value == 'published' for value in status.values())
    latest = {edition: state['latest'].get('version') for edition, state in channels.items()}
    payload_status = {asset['status'] for channel in channels.values() for asset in channel.get('downloads', {}).values()}
    modbus = shared_modbus_differences({edition: channel['requested']['assets'] for edition, channel in channels.items()}) \
        if count == 2 and set(channels) == {'community', 'internal'} else []
    error = {'request_error', 'invalid_metadata', 'wrong_version'}
    if any(state[key]['status'] in error for state in channels.values() for key in ('latest', 'requested')):
        outcome = 'check_failed'
    elif any(state.get('candidate_asset_differences') or state.get('latest_matches_versioned_assets') is False
             for state in channels.values()):
        outcome = 'artifact_mismatch'
    elif modbus:
        outcome = 'artifact_mismatch'
    elif payload_status - {'verified'}:
        outcome = 'download_verification_failed'
    elif 'incomplete' in status.values():
        outcome = 'incomplete_release'
    elif count == 1:
        outcome = 'partially_published'
    elif count == 0:
        outcome = 'not_published'
    elif all(state['latest']['status'] == 'published' and latest[name] == version for name, state in channels.items()):
        outcome = 'both_current'
    else:
        outcome = 'published_not_current'
    latest_ok = all(state['latest']['status'] == 'published' for state in channels.values())
    comparison = ('same' if len(set(latest.values())) == 1 else 'different') if latest_ok else 'unknown'
    report = {'result': outcome, 'latest_versions': latest, 'latest_comparison': comparison, 'channels': channels,
              'version': version, 'checked_at': datetime.now(timezone.utc).isoformat()}
    if modbus:
        report['shared_modbus_differences'] = modbus
    return report


def candidate_assets(path, version):
    if path is None:
        return {edition: None for edition in ('community', 'internal')}
    report = json.loads(path.read_text(encoding='utf-8'))
    if report['schema'] != 1 or report['version'] != version:
        raise ValueError('Candidate report does not match the requested version')
    required = {'linux', 'windows', 'center', *COMPONENTS}
    for edition in ('community', 'internal'):
        names = set(report['assets'][edition])
        names.difference_update(OPTIONAL_COMPONENTS)
        if edition == 'internal':
            names.difference_update(PRIVATE_COMPONENTS)
        if names != required:
            raise ValueError('Candidate report must contain both complete distributions')
    if shared_modbus_differences(report['assets']):
        raise ValueError('Candidate report must contain the same two Modbus archives in both editions')
    return report['assets']


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--version', required=True)
    parser.add_argument('--internal-config', required=True, type=Path,
                        help='internal installation resources containing the packaged update channel and CA')
    parser.add_argument('--candidates', type=Path, help='JSON output from check_release_editions.py')
    parser.add_argument('--verify-downloads', action='store_true',
                        help='stream the exact versioned attachments and verify their size and SHA-256')
    args = parser.parse_args()
    try:
        updates.version_key(args.version)
        candidates = candidate_assets(args.candidates, args.version)
    except (AttributeError, KeyError, OSError, TypeError, ValueError) as exc:
        parser.exit(2, f'Invalid input: {exc}\n')
    github_tag = updates.LATEST.rsplit('/', 1)[0] + '/tags/v' + args.version
    channels = {'community': audit_channel(updates.LATEST, github_tag, updates.open_github, None,
                                           args.version, candidates['community'], downloads=args.verify_downloads)}
    try:
        channel = updates.packaged_update_channel(args.internal_config)
        if not channel:
            raise ValueError('Expected internal installation configuration')
        base = channel['nexus_base']
        opener = partial(updates.open_nexus, base=base, config_root=args.internal_config)
        channels['internal'] = audit_channel(base + '/latest.json', f'{base}/v{args.version}/release.json',
                                             opener, base, args.version, candidates['internal'],
                                             downloads=args.verify_downloads)
    except (OSError, ValueError) as exc:
        failure = {'status': 'request_error', 'error': type(exc).__name__, 'stage': 'installed_config'}
        channels['internal'] = {'latest': failure, 'requested': failure}
    report = summarize(channels, args.version)
    report['compared_to_local_assets'] = args.candidates is not None
    report['download_verification_requested'] = args.verify_downloads
    print(json.dumps(report, indent=2))
    return 0 if report['result'] == 'both_current' else 1


if __name__ == '__main__':
    raise SystemExit(main())
