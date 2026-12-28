"""Publish verified DeckLab installers to GitHub and Nexus in one command."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
import http.client
import json
import os
from pathlib import Path
import re
import ssl
import subprocess
import sys
from tempfile import TemporaryDirectory
import time
from urllib.parse import urlencode, urlsplit

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.release_inputs import updates
from tools.check_published_editions import CHECKSUM_MANIFEST, read_candidate, read_public_tag
from tools.release_notes import REFERENCE_LINK, extract
from tools.check_native_install import check_release
from tools.verify_release import release_file

REPO = urlsplit(updates.PROJECT).path.strip('/')
RECEIPT = 'windows-install-verification.json'


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()


def gh(*args, check=True):
    return subprocess.run(['gh', *args, '--repo', REPO], check=check, text=True, capture_output=True)


def release_info(tag):
    reply = subprocess.run(['gh', 'api', f'repos/{REPO}/releases/tags/{tag}'],
                           text=True, capture_output=True)
    if reply.returncode:
        if '(HTTP 404)' in reply.stderr:
            # GitHub's tag lookup only guarantees access to published releases.
            drafts = subprocess.check_output(
                ['gh', 'api', '--paginate', '--slurp', f'repos/{REPO}/releases?per_page=100'], text=True)
            matches = [release for page in json.loads(drafts) for release in page
                       if release['tag_name'] == tag]
            if len(matches) > 1:
                raise ValueError('GitHub has more than one release for ' + tag)
            return next(iter(matches), None)
        raise ValueError('GitHub release lookup failed: ' + reply.stderr.strip())
    return json.loads(reply.stdout)


def verify_github_assets(release, expected, temporary, checksum):
    actual = {item['name']: {'name': item['name'], 'size': item['size'],
                             'sha256': (item.get('digest') or '').removeprefix('sha256:')}
              for item in release['assets'] if item['state'] == 'uploaded'}
    if len(actual) != len(release['assets']):
        raise ValueError('GitHub release has duplicate or unfinished attachments')
    actual_checksum = actual.get(CHECKSUM_MANIFEST)
    if actual_checksum and actual_checksum != expected[CHECKSUM_MANIFEST]:
        with TemporaryDirectory(dir=temporary) as directory:
            gh('release', 'download', release['tag_name'], '--pattern', CHECKSUM_MANIFEST,
               '--dir', directory)
            downloaded = Path(directory) / CHECKSUM_MANIFEST
            if (release_file(downloaded) != actual_checksum
                    or sorted(downloaded.read_bytes().splitlines()) != sorted(checksum.read_bytes().splitlines())):
                raise ValueError('GitHub SHA256SUMS lists different attachments')
        expected = {**expected, CHECKSUM_MANIFEST: actual_checksum}
    if release['prerelease'] or actual != expected:
        differences = sorted(name for name in actual.keys() | expected.keys()
                             if actual.get(name) != expected.get(name))
        raise ValueError('GitHub release does not match the verified attachments: ' + ', '.join(differences))
    for name in expected:
        if name.endswith('.dmg'):
            prefix = f'{updates.PROJECT}/releases/download/{release["tag_name"]}/'
            before, link, _ = (release.get('body') or '').partition(prefix + name)
            zip_link = prefix + Path(name).with_suffix('.zip').name
            if not link or zip_link in before:
                raise ValueError('Link the Mac DMG before the ZIP in the GitHub release notes')


def ensure_tag(tag, commit):
    ref = f'refs/tags/{tag}'
    remote_main, _, _ = git('ls-remote', 'github', 'refs/heads/main').partition('\t')
    if not remote_main:
        raise ValueError('GitHub main has not been pushed')
    subprocess.run(['git', 'merge-base', '--is-ancestor', commit, remote_main], cwd=ROOT, check=True)
    remote_tag = git('ls-remote', 'github', ref)
    if not remote_tag:
        if not git('tag', '--list', tag):
            git('tag', '-a', tag, commit, '-m', f'DeckLab {tag}')
        if git('cat-file', '-t', ref) != 'tag' or git('rev-parse', ref + '^{}') != commit:
            raise ValueError('Local release tag does not identify the verified commit')
        git('push', 'github', ref)
    for attempt in range(5):
        evidence = read_public_tag(tag[1:], commit, updates.open_github)
        if evidence['status'] != 'not_found' or attempt == 4:
            break
        time.sleep(1)
    if evidence['status'] != 'verified':
        raise ValueError('GitHub annotated tag did not verify: ' + evidence['status'])


class Nexus:
    def __init__(self, directory):
        channel = updates.packaged_update_channel(directory)
        if not channel:
            raise ValueError('Nexus publishing requires the internal update configuration')
        self.base = urlsplit(channel['nexus_base'])
        self.repository, _, self.prefix = self.base.path.removeprefix('/repository/').partition('/')
        self.context = ssl.create_default_context(
            cafile=str(directory / updates.NEXUS_CA_FILE) if channel['nexus_ca'] else None)
        self.auth = os.environ.get('NEXUS_BASIC_AUTH', '').strip()
        if not self.auth:
            raise ValueError('Set NEXUS_BASIC_AUTH from the approved private Nexus credential')

    def request(self, method, path, *, body=None, size=None, media=None, condition=None):
        headers = {'Authorization': 'Basic ' + self.auth}
        if body is not None:
            headers.update({'Content-Type': media, 'Content-Length': str(size)})
        if condition:
            headers.update(condition)
        connection = http.client.HTTPSConnection(self.base.netloc, timeout=90, context=self.context)
        try:
            connection.request(method, path, body, headers)
            with connection.getresponse() as response:
                if response.status == 404 and method in ('GET', 'HEAD'):
                    return None, {}
                if response.status not in (200, 201, 204):
                    raise ValueError(f'Nexus {method} returned HTTP {response.status}')
                payload = response.read(1024 * 1024 + 1) if method == 'GET' else b''
                if len(payload) > 1024 * 1024:
                    raise ValueError('Nexus metadata exceeds the read limit')
                return payload, {name.lower(): value for name, value in response.getheaders()}
        finally:
            connection.close()

    def read(self, relative):
        return self.request('GET', self.base.path + '/' + relative)

    def put(self, relative, body, size, media, condition=None):
        try:
            self.request('PUT', self.base.path + '/' + relative, body=body,
                         size=size, media=media, condition=condition)
        except (OSError, http.client.HTTPException):
            # The request may have finished before the response was lost. The caller checks the result.
            pass

    def verify_asset(self, relative, row, source):
        path = self.base.path + '/' + relative
        result, headers = self.request('HEAD', path)
        if result is None:
            with source.open('rb') as stream:
                self.put(relative, stream, row['size'], 'application/octet-stream', {'If-None-Match': '*'})
            _, headers = self.request('HEAD', path)
        if headers.get('content-length') != str(row['size']):
            raise ValueError('Nexus asset size differs for ' + row['name'])
        target = self.prefix + '/' + relative
        query = urlencode({'repository': self.repository, 'name': target})
        for attempt in range(8):
            payload, _ = self.request('GET', '/service/rest/v1/search/assets?' + query)
            matches = [item for item in json.loads(payload)['items'] if item['path'] == target]
            if matches:
                if len(matches) != 1 or matches[0].get('checksum', {}).get('sha256') != row['sha256']:
                    raise ValueError('Nexus asset digest differs for ' + row['name'])
                return
            if attempt < 7:
                time.sleep(1)
        raise ValueError('Nexus did not report an SHA-256 for ' + row['name'])

    def write_manifest(self, relative, expected, before, condition):
        if before != expected:
            self.put(relative, expected, len(expected), 'application/json', condition)
        result, _ = self.read(relative)
        if result != expected:
            raise ValueError('Nexus did not confirm ' + relative)


def internal_changelog(version, changelog):
    """Keep history out of latest.json and the package selection path."""
    start = re.search(r'^## \[' + re.escape(version) + r'\] - ', changelog, re.MULTILINE)
    if not start:
        raise ValueError('Missing changelog section for ' + version)
    body = REFERENCE_LINK.split(changelog[start.start():], maxsplit=1)[0].strip()
    document = {'schema': 1, 'version': version, 'changelog': body}
    content = (json.dumps(document, ensure_ascii=False, sort_keys=True) + '\n').encode()
    if len(body.encode()) > 512 * 1024 or len(content) > 1024 * 1024:
        raise ValueError('Changelog exceeds the updater read limit')
    return content


def internal_manifest(version, assets, notes):
    packages = {role: assets[role] for role in ('linux', 'windows')}
    components = {role: asset for role, asset in assets.items() if role not in (*packages, 'center')}
    defaults = {role: components.get(role + '-station', row) for role, row in packages.items()}
    manifest = {'schema': 1, 'edition': 'internal', 'version': version, 'notes': notes.strip(),
                'packages': packages, 'components': components, 'center': assets['center'],
                'default_installers': defaults}
    return (json.dumps(manifest, ensure_ascii=False, indent=2, sort_keys=True) + '\n').encode()


# Compare the shared payload. Fast local builds were 29-50 % larger than release builds.
# Only the installed internal runtime has a separate, measured LZMA allowance.
ARCHIVE_SIZE_RATIO_LIMIT = 1.15


def check_compression_parity(pair):
    community, internal = (pair['assets'][edition] for edition in ('community', 'internal'))
    for platform, remedy in (('linux', 'build it with --release-compression'),
                             ('windows', 'build it without -FastCompression')):
        if platform in community and platform in internal:
            size = internal[platform]['size']
            estimates = pair.get('embedded_titanx', {})
            if platform in estimates:
                row = estimates[platform]
                if (not isinstance(row, dict)
                        or row.get('installer_sha256') != internal[platform]['sha256']
                        or not re.fullmatch('[0-9a-f]{64}', str(row.get('files_sha256')))
                        or any(type(row.get(field)) is not int or row[field] <= 0
                               for field in ('files', 'bytes', 'xz_bytes'))
                        or row['xz_bytes'] >= size or row['xz_bytes'] > row['bytes']):
                    raise ValueError('Invalid embedded TitanX measurement for ' + platform)
                size -= row['xz_bytes']
            ratio = size / community[platform]['size']
            if ratio > ARCHIVE_SIZE_RATIO_LIMIT:
                raise ValueError(f'The internal {platform} installer is {ratio:.0%} the size of the community one, '
                                 f'which points to fast archive compression; {remedy}.')


def checked_assets(directory, assets):
    for row in assets.values():
        name = row['name']
        if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.-]*', name):
            raise ValueError('Invalid attachment name')
        path = directory / name
        if path.is_symlink() or release_file(path) != row:
            raise ValueError('Attachment changed after verification: ' + name)


def prepare_macos(nexus, version, candidate, notes, history):
    from tools.macos_update_manifest import check_previous, release_record
    manifest = release_record(candidate['asset'], candidate['channel_sha256'], version, notes, history,
                              dmg=candidate.get('dmg'))
    body = (json.dumps(manifest, ensure_ascii=False, indent=2, sort_keys=True) + '\n').encode()
    latest, headers = nexus.read('macos/latest.json')
    if latest is not None:
        check_previous(json.loads(latest), manifest)
        if latest != body and not headers.get('etag'):
            raise ValueError('Mac channel does not provide a version for conditional update')
    prefix = f'macos/v{version}/'
    files = {}
    for name, content in [('release.json', body), ('changelog.json', history)]:
        before, _ = nexus.read(prefix + name)
        if before is not None and before != content:
            raise ValueError('Mac channel already has a different ' + name)
        files[prefix + name] = (content, before)
    condition = {'If-None-Match': '*'} if latest is None else {'If-Match': headers.get('etag')}
    return prefix, files, (body, latest, condition)


def publish(args, pair, commit, notes, history, temporary):
    tag = 'v' + args.version
    community, internal = (pair['assets'][edition] for edition in ('community', 'internal'))
    checked_assets(args.community, community)
    checked_assets(args.internal, internal)
    internal_data = internal_manifest(args.version, internal, notes)
    nexus = Nexus(args.internal_config)
    mac = pair.get('macos_internal')
    if mac:
        mac_assets = {'darwin': mac['asset']}
        if 'dmg' in mac:
            mac_assets['darwin-dmg'] = mac['dmg']
        checked_assets(args.internal, mac_assets)
        prefix, mac_files, mac_latest = prepare_macos(nexus, args.version, mac, notes, history)
    latest, latest_headers = nexus.read('latest.json')
    if latest:
        previous = json.loads(latest)
        if updates.version_key(previous['version']) >= updates.version_key(args.version) and previous != json.loads(internal_data):
            raise ValueError('Nexus already points at a different release of an equal or newer version')
    elif latest is not None:
        raise ValueError('Nexus latest manifest is empty')
    if len(notes) > updates.MAX_RELEASE_NOTES:
        raise ValueError('Release notes exceed the update dialog limit')

    paths = {row['name']: args.community / row['name'] for row in community.values()}
    paths[RECEIPT] = args.community / RECEIPT
    expected = {row['name']: row for row in community.values()}
    expected[RECEIPT] = release_file(paths[RECEIPT])
    checksum = temporary / CHECKSUM_MANIFEST
    checksum.write_text(''.join(f'{row["sha256"]}  {name}\n'
                                for name, row in sorted(expected.items())), encoding='ascii')
    paths[CHECKSUM_MANIFEST] = checksum
    expected[CHECKSUM_MANIFEST] = release_file(checksum)

    existing = release_info(tag)
    if existing:
        verify_github_assets(existing, expected, temporary, checksum)

    relative = tag + '/release.json'
    recorded, _ = nexus.read(relative)
    if recorded is not None and json.loads(recorded) != json.loads(internal_data):
        raise ValueError('Nexus already has a different versioned release manifest')
    if recorded is not None:
        internal_data = recorded
    history_path = tag + '/changelog.json'
    recorded_history, _ = nexus.read(history_path)
    if recorded_history is not None and recorded_history != history:
        raise ValueError('Nexus already has a different versioned changelog')
    current_public = subprocess.check_output(
        ['gh', 'release', 'list', '--repo', REPO, '--limit', '100',
         '--json', 'tagName,isLatest'], text=True)
    for row in json.loads(current_public):
        if (row['isLatest'] and re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', row['tagName'])
                and updates.version_key(row['tagName'][1:]) > updates.version_key(args.version)):
            raise ValueError('GitHub already points at a newer release')
    ensure_tag(tag, commit)
    with ThreadPoolExecutor(max_workers=4) as pool:
        futures = [pool.submit(nexus.verify_asset, tag + '/' + row['name'], row,
                               args.internal / row['name']) for row in internal.values()]
        for future in futures:
            future.result()
    if mac:
        for asset in mac_assets.values():
            nexus.verify_asset(prefix + asset['name'], asset, args.internal / asset['name'])
        for path, (body, before) in mac_files.items():
            nexus.write_manifest(path, body, before, {'If-None-Match': '*'})
    nexus.write_manifest(history_path, history, recorded_history, {'If-None-Match': '*'})
    nexus.write_manifest(relative, internal_data, recorded, {'If-None-Match': '*'})
    print('Nexus versioned files and SHA-256 verified', flush=True)

    if not existing:
        notes_file = temporary / 'release-notes.md'
        downloads = f'{updates.PROJECT}/releases/download/{tag}'
        installer = community.get('darwin-dmg') or community.get('darwin')
        apple = f' · [macOS Apple silicon]({downloads}/{installer["name"]})' if installer else ''
        notes_file.write_text(
            f'## Install DeckLab\n\n[Windows x64]({downloads}/{community["windows"]["name"]}) · '
            f'[Ubuntu amd64]({downloads}/{community["linux"]["name"]}){apple}\n\n'
            f'[Resource center for Linux amd64]({downloads}/{community["center"]["name"]})\n\n{notes}',
            encoding='utf-8')
        created = gh('release', 'create', tag, '--verify-tag', '--draft', '--title', f'DeckLab {tag}',
                     '--notes-file', str(notes_file), *(str(path) for path in paths.values()), check=False)
        existing = release_info(tag)
        if not existing:
            raise ValueError('GitHub could not create the draft: ' + created.stderr.strip())
        verify_github_assets(existing, expected, temporary, checksum)
    if existing['draft']:
        gh('release', 'edit', tag, '--draft=false', '--latest')
    formal = release_info(tag)
    if not formal or formal['draft']:
        raise ValueError('GitHub did not confirm the formal release')
    verify_github_assets(formal, expected, temporary, checksum)
    now, _ = nexus.read('latest.json')
    if now not in (latest, internal_data):
        raise ValueError('Nexus latest changed while publishing; the GitHub release is already public')
    condition = ({'If-Match': latest_headers['etag']} if 'etag' in latest_headers else
                 {'If-None-Match': '*'} if latest is None else None)
    nexus.write_manifest('latest.json', internal_data, now, condition)
    if mac:
        current, _ = nexus.read('macos/latest.json')
        if current not in mac_latest[:2]:
            raise ValueError('Mac channel changed while publishing')
        if current != mac_latest[0]:
            nexus.write_manifest('macos/latest.json', *mac_latest)
    return {'github': formal['html_url'], 'nexus_manifest_sha256': sha256(internal_data).hexdigest()}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('version')
    parser.add_argument('--community', required=True, type=Path)
    parser.add_argument('--internal', required=True, type=Path)
    parser.add_argument('--internal-config', required=True, type=Path)
    parser.add_argument('--commit', default='HEAD')
    parser.add_argument('--community-windows-checkout-crlf', action='store_true')
    parser.add_argument('--xterm-go-source', type=Path)
    parser.add_argument('--include-macos', action='store_true',
                        help='include the reviewed Apple silicon ZIPs on GitHub and the separate Mac update channel')
    parser.add_argument('--include-macos-dmg', action='store_true',
                        help='include both Apple silicon ZIPs and use matching DMGs for first-time installation')
    parser.add_argument('--verify-github-downloads', action='store_true')
    parser.add_argument('--receipt', required=True, type=Path, help='write the release and readback report here')
    parser.add_argument('--publish', action='store_true', help='publish after checking both candidate directories')
    args = parser.parse_args()
    try:
        if not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', args.version):
            raise ValueError('Expected a three-part release version')
        commit = git('rev-parse', args.commit + '^{commit}')
        changelog = git('show', commit + ':CHANGELOG.md')
        notes = extract(changelog, args.version)
        history = internal_changelog(args.version, changelog)
        args.receipt.parent.mkdir(parents=True, exist_ok=True)
        with TemporaryDirectory(prefix='decklab-publish-') as directory:
            temporary = Path(directory)
            candidate = temporary / 'paired-release.json'
            command = [sys.executable, 'tools/check_release_editions.py', '--version', args.version,
                       '--public-source', str(ROOT), '--public-commit', commit,
                       '--community', str(args.community.resolve()), '--internal', str(args.internal.resolve()),
                       '--require-go-terminal', '--require-modbus-driver', '--require-esphome-board-driver']
            if args.include_macos or args.include_macos_dmg:
                command += ['--macos-config', str(args.internal_config.resolve())]
            if args.include_macos_dmg:
                command.append('--include-macos-dmg')
            if args.community_windows_checkout_crlf:
                command.append('--community-windows-checkout-crlf')
            if args.xterm_go_source:
                command += ['--xterm-go-source', str(args.xterm_go_source.resolve())]
            with candidate.open('w') as stream:
                checked = subprocess.run(command, cwd=ROOT, stdout=stream)
            if checked.returncode:
                if candidate.stat().st_size:
                    args.receipt.write_bytes(candidate.read_bytes())
                    raise ValueError(f'Candidate verification failed. See {args.receipt}')
                raise ValueError('Candidate verification did not finish. See the error above.')
            pair = read_candidate(candidate, args.version)
            if args.include_macos_dmg and 'darwin-dmg' not in pair['assets']['community']:
                raise ValueError('Candidate verification did not confirm both Mac disk images')
            check_compression_parity(pair)
            report = {'version': args.version, 'commit': commit, 'candidate': pair, 'result': 'candidates_verified',
                      'nexus_changelog_sha256': sha256(history).hexdigest()}
            if updates.version_key(args.version) > (1, 19, 185):
                report['native_installs'] = {
                    edition: check_release(getattr(args, edition), pair['assets'][edition], args.version, edition, RECEIPT)
                    for edition in ('community', 'internal')
                }
            args.receipt.write_text(json.dumps(report, indent=2) + '\n')
            if not args.publish:
                return 0
            report.update(publish(args, pair, commit, notes, history, temporary))
            command = [sys.executable, 'tools/check_published_editions.py', '--version', args.version,
                       '--internal-config', str(args.internal_config.resolve()), '--candidates', str(candidate)]
            if args.verify_github_downloads:
                command.append('--verify-downloads')
            audited = subprocess.run(command, cwd=ROOT, capture_output=True, text=True)
            report['readback'] = json.loads(audited.stdout)
            report['result'] = report['readback']['result']
            args.receipt.write_text(json.dumps(report, indent=2) + '\n')
            print(report['result'])
            return audited.returncode
    except (OSError, KeyError, ValueError, updates.UpdateError, http.client.HTTPException,
            subprocess.CalledProcessError) as error:
        if isinstance(error, subprocess.CalledProcessError):
            error = error.stderr or f'Command exited with status {error.returncode}'
        parser.exit(1, str(error).strip() + '\n')


if __name__ == '__main__':
    sys.exit(main())
