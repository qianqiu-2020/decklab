"""Read both official release channels and optionally verify the downloaded bytes."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from functools import partial
from hashlib import sha256
from http.client import HTTPException
import io
import json
from pathlib import Path
import re
import sys
from urllib.error import HTTPError

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.release_inputs import updates
from tools.release_inputs.hermes_component import MAX_ARCHIVE as MAX_HERMES_ARCHIVE
from tools.build_go_fleet_center import archive_name as center_archive_name
from tools.ubuntu_offline import OFFLINE_ASSETS, offline_names

COMPONENTS = ('linux-station', 'linux-desktop', 'windows-station', 'windows-desktop')
PRIVATE_COMPONENTS = ('linux-titanx', 'windows-titanx')
OPTIONAL_COMPONENTS = (*updates.MODBUS_COMPONENTS, *updates.ESPHOME_BOARD_COMPONENTS)
UBUNTU_KIT_KEYS = ('apt', 'manifest', 'installer')
SHARED_UBUNTU_ROLES = (OFFLINE_ASSETS['apt'], OFFLINE_ASSETS['hermes'])
GIT_OBJECT_ID = re.compile(r'[0-9a-f]{40}')
CHECKSUM_MANIFEST = 'SHA256SUMS.txt'
GITHUB_ALIAS_NAMES = set(updates.GITHUB_INSTALLER_ALIASES.values())
MAX_CHECKSUM_MANIFEST = 128 * 1024
CHECKSUM_LINE = re.compile(r'([0-9a-f]{64}) [ *]([A-Za-z0-9][A-Za-z0-9._-]*)')


def ubuntu_offline_keys(roles):
    # Complete installers use the three kit files. Older kits also ship Hermes,
    # which can still appear as a standalone attachment on historical releases.
    keys = UBUNTU_KIT_KEYS if any(OFFLINE_ASSETS[key] in roles for key in UBUNTU_KIT_KEYS) else ()
    return keys + ('hermes',) if OFFLINE_ASSETS['hermes'] in roles else keys


def read_ubuntu_offline_assets(data, version, base):
    names = offline_names(version)
    if base:
        components = data.get('components', {})
        if not isinstance(components, dict):
            return {}
        selected = ubuntu_offline_keys(components)
        entries = {OFFLINE_ASSETS[key]: components[OFFLINE_ASSETS[key]] for key in selected}
    else:
        files = data['assets']
        present = {item.get('name') for item in files}
        selected = ubuntu_offline_keys({role for key, role in OFFLINE_ASSETS.items() if names[key] in present})
        entries = {}
        for key in selected:
            name = names[key]
            matches = [item for item in files if item.get('name') == name]
            url = f'{updates.PROJECT}/releases/download/v{version}/{name}'
            if (len(matches) != 1 or matches[0].get('state') != 'uploaded'
                    or matches[0].get('browser_download_url') != url):
                raise ValueError('missing, duplicate, or invalid Ubuntu offline attachment: ' + name)
            digest = matches[0].get('digest', '')
            if not isinstance(digest, str) or not digest.startswith('sha256:'):
                raise ValueError('missing Ubuntu offline attachment SHA-256: ' + name)
            entries[OFFLINE_ASSETS[key]] = {'name': name, 'size': matches[0].get('size'), 'sha256': digest[7:]}

    result = {}
    for key in selected:
        role = OFFLINE_ASSETS[key]
        entry = entries[role]
        limit = MAX_HERMES_ARCHIVE if key == 'hermes' else updates.MAX_PACKAGE
        if (entry.get('name') != names[key] or type(entry.get('size')) is not int
                or not 0 < entry['size'] <= limit or not isinstance(entry.get('sha256'), str)
                or not re.fullmatch(r'[0-9a-f]{64}', entry['sha256'])):
            raise ValueError('invalid Ubuntu offline attachment metadata: ' + role)
        result[role] = {field: entry[field] for field in ('name', 'size', 'sha256')}
    return result


def read_metadata(url, opener):
    with opener(url) as response:
        raw = response.read(1024 * 1024 + 1)
    if len(raw) > 1024 * 1024:
        raise ValueError('oversized metadata')
    return json.loads(raw)


def read_public_tag(version, expected_commit, opener):
    tag = 'v' + version
    api = updates.LATEST.split('/releases/', 1)[0] + '/git/'
    result = {'tag': tag, 'expected_commit': expected_commit}
    try:
        ref = read_metadata(api + 'ref/tags/' + tag, opener)
        if ref['ref'] != 'refs/tags/' + tag:
            raise ValueError('wrong GitHub tag ref')
        obj = ref['object']
        oid = obj['sha']
        if not GIT_OBJECT_ID.fullmatch(oid):
            raise ValueError('invalid GitHub tag object ID')
        if obj['type'] == 'commit':
            return dict(result, status='not_annotated', commit=oid)
        if obj['type'] != 'tag':
            raise ValueError('unexpected GitHub tag object type')
        annotation = read_metadata(api + 'tags/' + oid, opener)
        target = annotation['object']
        commit = target['sha']
        if (annotation['tag'] != tag or annotation['sha'] != oid
                or target['type'] != 'commit' or not GIT_OBJECT_ID.fullmatch(commit)):
            raise ValueError('GitHub tag does not identify the expected commit type')
        status = 'verified' if commit == expected_commit else 'commit_mismatch'
        return dict(result, status=status, tag_object=oid, commit=commit)
    except HTTPError as exc:
        exc.close()
        return dict(result, status='not_found' if exc.code == 404 else 'request_error', http_status=exc.code)
    except (OSError, HTTPException) as exc:
        return dict(result, status='request_error', error=type(exc).__name__)
    except (AttributeError, KeyError, TypeError, ValueError) as exc:
        return dict(result, status='invalid_metadata', error=type(exc).__name__)


def public_mac_assets(data, version):
    """Old releases used a ZIP (and optionally a DMG) with a different name."""
    names = [row['name'] for row in data['assets']]
    legacy = f'decklab-{version}-macos-arm64-complete.zip'
    disk = updates.package_name('darwin', version)
    apple = [name for name in names if name.lower().endswith('.dmg') or
             ('-macos-' in name.lower() and name.lower().endswith('.zip'))]
    if not apple:
        return {}
    expected = {'darwin': disk}
    if legacy in apple and updates.version_key(version) <= updates.LEGACY_ATTACHMENTS_THROUGH:
        expected['darwin'] = legacy
        if len(apple) > 1:
            expected['darwin-dmg'] = Path(legacy).with_suffix('.dmg').name
    if sorted(apple) != sorted(expected.values()):
        raise ValueError('Unexpected Mac release attachments')
    result = {}
    for role, name in expected.items():
        item = updates.github_release_asset(data, version, name)
        if not item or any(row['sha256'] == item['sha256'] for row in result.values()):
            raise ValueError('Invalid Apple silicon attachment')
        result[role] = {key: item[key] for key in ('name', 'size', 'sha256')}
    return result


def read_release(url, opener, base=None, requested=None):
    try:
        data = read_metadata(url, opener)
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
        for kind in ('linux', 'windows', 'arch', *component_set):
            platform = kind.partition('-')[0]
            component = kind if kind in component_set else None
            item = updates.release_package(data, version, base, platform, component)
            if item:
                assets[kind] = {key: item[key] for key in ('name', 'size', 'sha256')}
        defaults = None
        if base and 'darwin' in data['packages']:
            mac = updates.release_package(data, version, base, 'darwin')
            if not mac or 'default_installers' not in data:
                raise ValueError('Invalid Mac disk image or missing default installer')
            assets['darwin'] = {key: mac[key] for key in ('name', 'size', 'sha256')}
        if base and 'default_installers' in data:
            defaults = {platform: assets.get(platform + '-station', assets.get(platform))
                        for platform in ('linux', 'windows')}
            for key in ('darwin', 'arch'):
                if key in assets:
                    defaults[key] = assets[key]
            if data['default_installers'] != defaults or not all(defaults.values()):
                raise ValueError('default installers do not match the published package profiles')
        center_names = (center_archive_name(version), f'decklab-center-{version}.pyz')
        if base:
            center = data.get('center', {})
            if center.get('name') in center_names:
                assets['center'] = {key: center[key] for key in ('name', 'size', 'sha256')}
        else:
            assets.update(public_mac_assets(data, version))
            if (updates.version_key(version) > updates.LEGACY_ATTACHMENTS_THROUGH
                    and any(row['name'] == 'windows-install-verification.json' for row in data['assets'])):
                raise ValueError('Windows installation receipts belong with the build evidence')
            matches = [a for a in data['assets'] if a.get('name') in center_names]
            if len(matches) > 1:
                raise ValueError('more than one published resource center archive')
            if matches:
                item = matches[0]
                center_name = item['name']
                expected = f'{updates.PROJECT}/releases/download/v{version}/{center_name}'
                digest = item.get('digest') or ''
                if item.get('browser_download_url') == expected and item.get('state') == 'uploaded' and digest.startswith('sha256:'):
                    assets['center'] = {'name': center_name, 'sha256': digest[7:], 'size': item['size']}
        if 'center' in assets:
            center = assets['center']
            if (type(center['size']) is not int or not 0 < center['size'] <= updates.MAX_PACKAGE
                    or not re.fullmatch('[a-f0-9]{64}', center['sha256'])):
                raise ValueError('invalid center metadata')
        assets.update(read_ubuntu_offline_assets(data, version, base))
        missing = sorted({'linux', 'windows'} - assets.keys())
        if missing:
            return {'status': 'incomplete', 'version': version, 'assets': assets, 'missing_installers': missing}
        result = {'status': 'published', 'version': version, 'assets': assets}
        if defaults is not None:
            result['default_installers'] = defaults
        if not base:
            aliases = {}
            for kind, name in updates.GITHUB_INSTALLER_ALIASES.items():
                if kind not in assets:
                    continue
                item = updates.github_release_asset(data, version, name)
                if item is not None:
                    aliases[kind] = {key: item[key] for key in ('name', 'size', 'sha256')}
            result['installer_aliases'] = aliases
            result['declares_installer_aliases'] = any(
                item.get('name') in GITHUB_ALIAS_NAMES for item in data['assets'])
            if any(item.get('name') == CHECKSUM_MANIFEST for item in data['assets']):
                manifest = updates.github_release_asset(data, version, CHECKSUM_MANIFEST)
                result['checksum_manifest'] = ({key: manifest[key] for key in ('name', 'size', 'sha256')}
                                               if manifest else None)
        return result
    except HTTPError as exc:
        exc.close()
        return {'status': 'not_found' if exc.code == 404 else 'request_error', 'http_status': exc.code}
    except (OSError, HTTPException) as exc:
        return {'status': 'request_error', 'error': type(exc).__name__}
    except (AttributeError, KeyError, TypeError, ValueError) as exc:
        return {'status': 'invalid_metadata', 'error': type(exc).__name__}


def verify_download(asset, opener, prefix, *, retry=False):
    for attempt in range(2):
        row = {'name': asset['name']}
        if attempt:
            row['attempts'] = attempt + 1
        try:
            with opener(prefix + asset['name']) as response:
                row.update(updates.verify_package_stream(response, asset))
            row['status'] = 'verified'
        except HTTPError as exc:
            exc.close()
            if retry and not attempt and exc.code in (408, 429, 500, 502, 503, 504):
                continue
            row.update(status='request_error', http_status=exc.code)
        except (OSError, HTTPException) as exc:
            if retry and not attempt:
                continue
            row.update(status='request_error', error=type(exc).__name__)
        except updates.UpdateError:
            row['status'] = 'verification_failed'
        return row


def verify_downloads(assets, opener, prefix):
    return {kind: verify_download(asset, opener, prefix) for kind, asset in assets.items()}


def verify_checksum_manifest(asset, assets, opener, prefix, *, exact):
    evidence = {'name': CHECKSUM_MANIFEST}
    if not asset or asset['size'] > MAX_CHECKSUM_MANIFEST:
        return dict(evidence, status='missing_or_invalid_metadata')
    content = io.BytesIO()
    try:
        with opener(prefix + CHECKSUM_MANIFEST) as response:
            evidence.update(updates.verify_package_stream(response, asset, output=content))
    except HTTPError as exc:
        exc.close()
        return dict(evidence, status='request_error', http_status=exc.code)
    except (OSError, HTTPException) as exc:
        return dict(evidence, status='request_error', error=type(exc).__name__)
    except updates.UpdateError:
        return dict(evidence, status='verification_failed')

    entries = {}
    for line in content.getvalue().decode('ascii', errors='replace').splitlines():
        entry = CHECKSUM_LINE.fullmatch(line)
        if entry is None or entry[2] in entries:
            return dict(evidence, status='invalid_entries')
        entries[entry[2]] = entry[1]
    expected = {item['name']: item['sha256'] for item in assets}
    missing = sorted(expected.keys() - entries.keys())
    unexpected = sorted(entries.keys() - expected.keys()) if exact else []
    differences = sorted(name for name in expected.keys() & entries.keys() if entries[name] != expected[name])
    if missing or unexpected or differences:
        return dict(evidence, status='entry_mismatch', missing=missing, unexpected=unexpected,
                    digest_differences=differences)
    return dict(evidence, status='verified', entries_checked=len(expected))


def audit_channel(latest_url, target_url, opener, base, version, expected, *, downloads=False, public_commit=None):
    latest = read_release(latest_url, opener, base)
    target = read_release(target_url, opener, base, version)
    result = {'latest': latest, 'requested': target}
    if target['status'] == 'published' and expected is not None:
        published = target['assets']
        result['candidate_asset_differences'] = sorted(
            kind for kind in published.keys() | expected.keys()
            if kind not in published or kind not in expected or published[kind] != expected[kind])
    if not base and target['status'] == 'published' and public_commit is not None:
        result['public_tag'] = read_public_tag(version, public_commit, opener)
    if latest['status'] == target['status'] == 'published' and latest['version'] == target['version']:
        result['latest_matches_versioned_assets'] = (
            latest['assets'] == target['assets']
            and latest.get('default_installers') == target.get('default_installers')
            and latest.get('installer_aliases') == target.get('installer_aliases')
            and latest.get('declares_installer_aliases') == target.get('declares_installer_aliases')
            and latest.get('checksum_manifest') == target.get('checksum_manifest'))
    if not base and target.get('declares_installer_aliases') and (downloads or expected is not None):
        aliases = target['installer_aliases']
        result['installer_alias_differences'] = sorted(
            kind for kind, name in updates.GITHUB_INSTALLER_ALIASES.items()
            if kind in target['assets'] and aliases.get(kind) != {**target['assets'][kind], 'name': name})
        if downloads and result.get('latest_matches_versioned_assets') and not result['installer_alias_differences']:
            result['installer_alias_downloads'] = verify_downloads(
                aliases, opener, f'{updates.PROJECT}/releases/latest/download/')
    if downloads and target['status'] == 'published':
        prefix = f'{base}/v{version}/' if base else f'{updates.PROJECT}/releases/download/v{version}/'
        if not base and ('checksum_manifest' in target or public_commit is not None):
            result['published_checksum'] = verify_checksum_manifest(
                target.get('checksum_manifest'), (*target['assets'].values(), *target['installer_aliases'].values()),
                opener, prefix, exact=updates.version_key(version) > updates.LEGACY_ATTACHMENTS_THROUGH)
        result['downloads'] = verify_downloads(target['assets'], opener, prefix)
    return result


def verify_both_downloads(channels, version, base, nexus):
    """Gate payload traffic on the paired release, tag and checksum file."""
    public = channels['community']
    if (summarize(channels, version)['result'] != 'both_current'
            or public.get('public_tag', {}).get('status') != 'verified'
            or any(channel.get('candidate_asset_differences') != [] for channel in channels.values())):
        raise ValueError('Both current releases must match the reviewed candidates and public commit')
    prefix = f'{updates.PROJECT}/releases/download/v{version}/'
    target = public['requested']
    aliases = target.get('installer_aliases', {})
    public['published_checksum'] = verify_checksum_manifest(
        target.get('checksum_manifest'), (*target['assets'].values(), *aliases.values()),
        updates.open_github, prefix, exact=updates.version_key(version) > updates.LEGACY_ATTACHMENTS_THROUGH)
    if public['published_checksum']['status'] != 'verified':
        return
    internal = channels['internal']
    groups = [(public, 'downloads', target['assets'], updates.open_github, prefix),
              (internal, 'downloads', internal['requested']['assets'], nexus, f'{base}/v{version}/')]
    if target.get('declares_installer_aliases'):
        groups.append((public, 'installer_alias_downloads', aliases, updates.open_github,
                       f'{updates.PROJECT}/releases/latest/download/'))
    with ThreadPoolExecutor(max_workers=4) as pool:
        pending = [(channel, key, kind, pool.submit(verify_download, asset, opener, url, retry=True))
                   for channel, key, assets, opener, url in groups for kind, asset in assets.items()]
        for channel, key, kind, future in pending:
            channel.setdefault(key, {})[kind] = future.result()


def shared_modbus_differences(assets):
    return shared_driver_differences(assets, updates.MODBUS_COMPONENTS)


def shared_driver_differences(assets, roles):
    community, internal = assets['community'], assets['internal']
    if not (community.keys() | internal.keys()).intersection(roles):
        return []
    return [role for role in roles
            if role not in community or role not in internal or community[role] != internal[role]]


def shared_ubuntu_offline_differences(assets):
    community, internal = assets['community'], assets['internal']
    keys = ubuntu_offline_keys(community.keys() | internal.keys())
    if keys == ('hermes',):
        return []
    roles = (OFFLINE_ASSETS[key] for key in keys)
    return [role for role in roles if role not in community or role not in internal
            or (role in SHARED_UBUNTU_ROLES and community[role] != internal[role])]


def summarize(channels, version):
    status = {edition: state['requested']['status'] for edition, state in channels.items()}
    count = sum(value == 'published' for value in status.values())
    latest = {edition: state['latest'].get('version') for edition, state in channels.items()}
    payload_status = {asset['status'] for channel in channels.values()
                      for key in ('downloads', 'installer_alias_downloads') for asset in channel.get(key, {}).values()}
    payload_status.update(channel['published_checksum']['status'] for channel in channels.values()
                          if 'published_checksum' in channel)
    paired_assets = {edition: channel['requested']['assets'] for edition, channel in channels.items()} \
        if count == 2 and set(channels) == {'community', 'internal'} else {}
    modbus = shared_modbus_differences(paired_assets) if paired_assets else []
    esphome = shared_driver_differences(paired_assets, updates.ESPHOME_BOARD_COMPONENTS) if paired_assets else []
    ubuntu_offline = shared_ubuntu_offline_differences(paired_assets) if paired_assets else []
    public_tag_status = channels.get('community', {}).get('public_tag', {}).get('status')
    macs = [rows['darwin'] for rows in paired_assets.values() if 'darwin' in rows]
    mac_mismatch = any(row['name'].endswith('.dmg') for row in macs) and (
        len(macs) != 2 or macs[0]['name'] != macs[1]['name'] or macs[0]['sha256'] == macs[1]['sha256'])
    error = {'request_error', 'invalid_metadata', 'wrong_version'}
    if (public_tag_status in error
            or any(state[key]['status'] in error for state in channels.values() for key in ('latest', 'requested'))):
        outcome = 'check_failed'
    elif (public_tag_status not in (None, 'verified')
          or any(state.get('candidate_asset_differences') or state.get('installer_alias_differences')
                 or state.get('latest_matches_versioned_assets') is False for state in channels.values())):
        outcome = 'artifact_mismatch'
    elif modbus or esphome or ubuntu_offline or mac_mismatch:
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
    if mac_mismatch:
        report['macos_edition_mismatch'] = True
    if modbus:
        report['shared_modbus_differences'] = modbus
    if esphome:
        report['shared_esphome_board_driver_differences'] = esphome
    if ubuntu_offline:
        report['shared_ubuntu_offline_differences'] = ubuntu_offline
    return report


def read_candidate(path, version):
    raw = path.read_bytes()
    report = json.loads(raw)
    # Reuse a publisher receipt for a later read-only audit, even when the
    # publisher stopped after a write and the temporary directory is gone.
    if 'candidate' in report:
        candidate = report['candidate']
        if (not isinstance(candidate, dict) or report.get('version') != version
                or report.get('commit') != candidate.get('public_commit')):
            raise ValueError('Release receipt does not match the requested version and commit')
        expected = candidate.pop('sha256', None)
        raw = (json.dumps(candidate, indent=2) + '\n').encode()
        if sha256(raw).hexdigest() != expected:
            raise ValueError('Release receipt candidate changed after verification')
        report = candidate
    if report['schema'] != 1 or report['version'] != version:
        raise ValueError('Candidate report does not match the requested version')
    if report.get('application_matches') is not True:
        raise ValueError('Candidate report must confirm both editions match the public source')
    commit = report.get('public_commit')
    if not isinstance(commit, str) or not GIT_OBJECT_ID.fullmatch(commit):
        raise ValueError('Candidate report needs the full reviewed public commit')
    complete = {'linux', 'windows', 'center'}
    if any('arch' in assets for assets in report['assets'].values()):
        complete.add('arch')
        for edition in ('community', 'internal'):
            row = report['assets'][edition].get('arch', {})
            name = updates.arch_package_name(version, internal=edition == 'internal')
            if (row.get('name') != name or type(row.get('size')) is not int or not 0 < row['size'] <= updates.MAX_PACKAGE
                    or not re.fullmatch('[0-9a-f]{64}', row.get('sha256', ''))):
                raise ValueError('Missing or invalid Arch Linux package for ' + edition)
        if report['assets']['community']['arch']['sha256'] == report['assets']['internal']['arch']['sha256']:
            raise ValueError('Arch Linux editions must have distinct package contents')
    if 'macos' in report:
        if 'macos_internal' in report:
            raise ValueError('Conflicting Mac release formats')
        complete.add('darwin')
    for edition in ('community', 'internal'):
        names = set(report['assets'][edition])
        if edition == 'community' and 'macos_internal' in report:
            if 'darwin' not in names:
                raise ValueError('Missing community Mac package')
            names.remove('darwin')
            names.discard('darwin-dmg')
        names.difference_update(OPTIONAL_COMPONENTS)
        names.difference_update(OFFLINE_ASSETS.values())
        if edition == 'internal':
            names.difference_update(PRIVATE_COMPONENTS)
        if names not in (complete, complete.union(COMPONENTS)):
            raise ValueError('Candidate report must contain both complete distributions')
    if shared_modbus_differences(report['assets']):
        raise ValueError('Candidate report must contain the same two Modbus archives in both editions')
    if shared_driver_differences(report['assets'], updates.ESPHOME_BOARD_COMPONENTS):
        raise ValueError('Candidate report must contain the same two ESPHome board driver archives in both editions')
    if shared_ubuntu_offline_differences(report['assets']):
        raise ValueError('Candidate report must contain complete Ubuntu offline kits with matching shared assets')
    pair = {'assets': report['assets'], 'public_commit': commit, 'sha256': sha256(raw).hexdigest()}
    if 'github_workflow' in report:
        workflow = report['github_workflow']
        public = report['assets']['community']
        if (not isinstance(workflow, dict) or workflow.get('commit') != commit
                or workflow.get('tag') != 'v' + version or 'macos' not in report
                or not set(OPTIONAL_COMPONENTS).issubset(public)
                or not isinstance(workflow.get('asset_ids'), dict)
                or workflow['asset_ids'].keys() != {CHECKSUM_MANIFEST, *(a['name'] for a in public.values())}):
            raise ValueError('Invalid tagged workflow evidence')
        ids = list(workflow['asset_ids'].values())
        if (not all(type(v) is int and v > 0 for v in (*ids, workflow.get('release_id'), workflow.get('run_id')))
                or len(set(ids)) != len(ids)):
            raise ValueError('Invalid GitHub run, release or attachment identity')
        pair['github_workflow'] = workflow
    if 'macos' in report:
        from tools.macos_payload import valid_asset, valid_digest
        mac = report['macos']
        images = [report['assets'][role]['darwin'] for role in ('community', 'internal')]
        if (not isinstance(mac, dict)
                or not all(valid_asset(row, updates.package_name('darwin', version)) for row in images)
                or not all(valid_digest(mac.get(k)) for k in ('dmg_source_sha256', 'menu_sha256', 'channel_sha256'))):
            raise ValueError('Invalid Mac disk image or verification record')
        payloads = mac.get('payload_sha256')
        local = {'internal'} if 'github_workflow' in report else {'community', 'internal'}
        if (not isinstance(payloads, dict) or payloads.keys() != local
                or not all(valid_digest(v) for v in payloads.values())
                or len({images[0]['sha256'], images[1]['sha256'], *payloads.values()}) != 2 + len(local)):
            raise ValueError('Expected distinct Mac installers and station payloads')
        pair['macos'] = mac
    if 'macos_internal' in report:
        # Read-only audit of archived candidates from before the shared feed.
        from tools.macos_payload import archive_name, valid_asset, valid_digest
        if updates.version_key(version) > updates.LEGACY_ATTACHMENTS_THROUGH:
            raise ValueError('Legacy Mac candidates cannot be published')
        mac = report['macos_internal']
        public = report['assets']['community']
        if not isinstance(mac, dict) or not valid_digest(mac.get('channel_sha256')):
            raise ValueError('Invalid macOS channel identity')
        archives = [mac.get('asset'), public['darwin']]
        if not all(valid_asset(asset, archive_name(version)) for asset in archives):
            raise ValueError('Invalid macOS candidate')
        if mac['asset']['sha256'] == public['darwin']['sha256']:
            raise ValueError('Mac packages must use their own edition')
        if 'darwin-dmg' in public or {'dmg', 'dmg_source_sha256', 'menu_sha256'} & mac.keys():
            images = [mac.get('dmg'), public.get('darwin-dmg')]
            if (not all(valid_asset(image, Path(archive_name(version)).with_suffix('.dmg').name) for image in images)
                    or not valid_digest(mac.get('dmg_source_sha256')) or not valid_digest(mac.get('menu_sha256'))
                    or len({row['sha256'] for row in [*archives, *images]}) != 4):
                raise ValueError('Expected two distinct Mac DMGs, matching ZIPs and GUI verification')
        pair['macos_internal'] = mac
    if 'embedded_titanx' in report:
        pair['embedded_titanx'] = report['embedded_titanx']
    return pair


def audit_macos(base, opener, version, expected, downloads):
    prefix = f'{base}/macos/v{version}/'
    try:
        latest = read_metadata(base + '/macos/latest.json', opener)
        target = read_metadata(prefix + 'release.json', opener)
        if (latest != target or target['version'] != version or target['edition'] != 'internal'
                or type(target['schema']) is not int or target['schema'] != 1
                or target['packages'] != {'darwin': expected['asset']}
                or ('default_installers' in target) != ('dmg' in expected)
                or ('dmg' in expected and target['default_installers'] != {'darwin': expected['dmg']})
                or target['channel_sha256'] != expected['channel_sha256']):
            return {'status': 'artifact_mismatch'}
        result = {'status': 'verified', 'asset': expected['asset']}
        if 'dmg' in expected:
            result['dmg'] = expected['dmg']
        if downloads:
            assets = {'download': expected['asset']}
            if 'dmg' in expected:
                assets['dmg_download'] = expected['dmg']
            evidence = verify_downloads(assets, opener, prefix)
            result.update(evidence)
            if any(item['status'] != 'verified' for item in evidence.values()):
                result['status'] = 'download_verification_failed'
        return result
    except (KeyError, TypeError, OSError, HTTPException, ValueError) as exc:
        return {'status': 'check_failed', 'error': type(exc).__name__}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--version', required=True)
    parser.add_argument('--internal-config', required=True, type=Path,
                        help='internal installation resources containing the packaged update channel and CA')
    parser.add_argument('--candidates', type=Path, help='JSON output from check_release_editions.py')
    verification = parser.add_mutually_exclusive_group()
    verification.add_argument('--verify-downloads', action='store_true',
                              help='read back GitHub attachments, SHA256SUMS.txt and any paired internal Mac files')
    verification.add_argument('--verify-both-downloads', action='store_true',
                              help='verify both channels against --candidates, with up to four downloads at once')
    args = parser.parse_args()
    if args.verify_both_downloads and not args.candidates:
        parser.error('--verify-both-downloads requires --candidates')
    try:
        updates.version_key(args.version)
        candidate = read_candidate(args.candidates, args.version) if args.candidates is not None else {}
    except (AttributeError, KeyError, OSError, TypeError, ValueError) as exc:
        parser.exit(2, f'Invalid input: {exc}\n')
    candidates = candidate.get('assets', {})
    github_tag = updates.LATEST.rsplit('/', 1)[0] + '/tags/v' + args.version
    # Each channel has its own opener and trust configuration. Wait for both
    # independent metadata checks before starting any paired downloads.
    with ThreadPoolExecutor(max_workers=1) as pool:
        public = pool.submit(audit_channel, updates.LATEST, github_tag, updates.open_github, None,
                             args.version, candidates.get('community'), downloads=args.verify_downloads,
                             public_commit=candidate.get('public_commit'))
        try:
            channel = updates.packaged_update_channel(args.internal_config)
            if not channel:
                raise ValueError('Expected internal installation configuration')
            base = channel['nexus_base']
            opener = partial(updates.open_nexus, base=base, config_root=args.internal_config)
            internal = audit_channel(base + '/latest.json', f'{base}/v{args.version}/release.json',
                                     opener, base, args.version, candidates.get('internal'))
        except (OSError, ValueError) as exc:
            failure = {'status': 'request_error', 'error': type(exc).__name__, 'stage': 'installed_config'}
            internal = {'latest': failure, 'requested': failure}
        channels = {'community': public.result(), 'internal': internal}
    report = summarize(channels, args.version)
    if args.verify_both_downloads and report['result'] == 'both_current':
        verify_both_downloads(channels, args.version, base, opener)
        report = summarize(channels, args.version)
    if 'macos_internal' in candidate and report['result'] == 'both_current':
        mac = audit_macos(base, opener, args.version, candidate['macos_internal'],
                          args.verify_downloads or args.verify_both_downloads)
        report['macos_internal'] = mac
        if mac['status'] != 'verified':
            report['result'] = mac['status']
    report['compared_to_local_assets'] = args.candidates is not None
    report['download_verification_requested'] = args.verify_downloads or args.verify_both_downloads
    if candidate:
        report['paired_candidate'] = {key: candidate[key] for key in ('public_commit', 'sha256')}
    print(json.dumps(report, indent=2))
    return 0 if report['result'] == 'both_current' else 1


if __name__ == '__main__':
    raise SystemExit(main())
