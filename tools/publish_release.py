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
from tools.check_published_editions import (CHECKSUM_MANIFEST, OPTIONAL_COMPONENTS, UBUNTU_KIT_KEYS,
                                            read_candidate, read_metadata, read_public_tag)
from tools.build_go_fleet_center import archive_name as center_archive_name
from tools.ubuntu_offline import OFFLINE_ASSETS, offline_names
from tools.release_notes import REFERENCE_LINK, extract
from tools.check_native_install import check_release
from tools.sync_release_mirror import sync_release
from tools.verify_release import release_file

REPO = urlsplit(updates.PROJECT).path.strip('/')
RECEIPT = 'windows-install-verification.json'


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()


def gh(*args, check=True):
    return subprocess.run(['gh', *args, '--repo', REPO], check=check, text=True, capture_output=True)


def github_metadata(*args, missing_ok=False):
    """Retry short-lived transport failures only on read-only lookups."""
    for delay in (0, 1, 3):
        if delay:
            time.sleep(delay)
        try:
            return json.loads(subprocess.check_output(['gh', *args], text=True, stderr=subprocess.PIPE))
        except subprocess.CalledProcessError as error:
            detail = (error.stderr or '').strip()
            if missing_ok and '(HTTP 404)' in detail:
                return None
            if delay == 3 or not re.search(r'\bEOF\b|connection reset by peer|i/o timeout|HTTP 50[234]\b', detail):
                raise ValueError('GitHub metadata lookup failed: ' + detail) from error


def release_info(tag, release_id=None):
    target = str(release_id) if release_id is not None else f'tags/{tag}'
    reply = github_metadata('api', f'repos/{REPO}/releases/{target}', missing_ok=release_id is None)
    if reply is None and release_id is None:
        # The REST tag route can omit drafts. Keep duplicate detection across
        # every page without retrieving old notes and attachment inventories.
        owner, project = REPO.split('/')
        query = '''query($owner:String!, $project:String!, $endCursor:String) {
            repository(owner:$owner, name:$project) {
                releases(first:100, after:$endCursor) {
                    nodes {tagName databaseId}
                    pageInfo {hasNextPage endCursor}
                }
            }
        }'''
        pages = github_metadata('api', 'graphql', '--paginate', '--slurp', '-f', 'owner=' + owner,
                                '-f', 'project=' + project, '-f', 'query=' + query)
        if not pages or any(page.get('errors') for page in pages):
            raise ValueError('Incomplete GitHub release list')
        releases = [page['data']['repository']['releases'] for page in pages]
        if releases[-1]['pageInfo']['hasNextPage']:
            raise ValueError('Incomplete GitHub release list')
        matches = [row['databaseId'] for page in releases for row in page['nodes'] if row['tagName'] == tag]
        if len(matches) > 1:
            raise ValueError('GitHub has more than one release for ' + tag)
        if not matches:
            return None
        if type(matches[0]) is not int or matches[0] <= 0:
            raise ValueError('Missing GitHub draft identifier')
        return release_info(tag, matches[0])
    if not isinstance(reply, dict) or reply.get('tag_name') != tag or (
            release_id is not None and reply.get('id') != release_id):
        raise ValueError('GitHub release lookup returned a different release')
    return reply


def check_latest_version(version):
    # The current release need not be among the most recent 100 tags.
    owner, project = REPO.split('/')
    query = """query($owner:String!, $name:String!) {
        repository(owner:$owner, name:$name) { latestRelease { tagName } }
    }"""
    data = github_metadata('api', 'graphql', '-f', 'owner=' + owner, '-f', 'name=' + project, '-f', 'query=' + query)
    latest = data['data']['repository']['latestRelease']
    if latest is None:
        return
    tag = latest['tagName']
    if re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', tag) and updates.version_key(tag[1:]) > updates.version_key(version):
        raise ValueError('GitHub already points at a newer release')


def github_assets(release):
    actual = {}
    for item in release['assets']:
        name = item['name']
        if (not isinstance(name, str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]*', name)
                or type(item.get('size')) is not int or not 0 < item['size'] <= updates.MAX_PACKAGE):
            raise ValueError('Invalid attachment name or size')
        if name in actual or item['state'] != 'uploaded':
            raise ValueError('GitHub release has duplicate or unfinished attachments')
        digest = item.get('digest')
        if not isinstance(digest, str) or not re.fullmatch(r'sha256:[0-9a-f]{64}', digest):
            raise ValueError('GitHub has not confirmed the SHA-256 for ' + name)
        actual[name] = {'name': name, 'size': item['size'], 'sha256': digest.removeprefix('sha256:')}
    return actual


def verify_github_assets(release, expected, workflow=None):
    actual = github_assets(release)
    if workflow and (release['id'] != workflow['release_id'] or release['tag_name'] != workflow['tag']
                     or {item['name']: item['id'] for item in release['assets']} != workflow['asset_ids']):
        raise ValueError('GitHub release or attachments changed after workflow verification')
    if release['prerelease'] or actual != expected:
        differences = sorted(name for name in actual.keys() | expected.keys()
                             if actual.get(name) != expected.get(name))
        raise ValueError('GitHub release does not match the verified attachments: ' + ', '.join(differences))
    for name in expected:
        if name.endswith('.dmg'):
            prefix = f'{updates.PROJECT}/releases/download/{release["tag_name"]}/'
            body = release.get('body') or ''
            if (prefix + name not in body
                    or re.search(re.escape(prefix) + r'[^\s/)]*-macos-[^\s/)]*\.zip', body, re.IGNORECASE)):
                raise ValueError('Link the Mac DMG as the only Mac installer in the GitHub release notes')


def github_notes(tag, assets, notes):
    downloads = f'{updates.PROJECT}/releases/download/{tag}'
    mac = f' · [macOS Apple silicon]({downloads}/{assets["darwin"]["name"]})' if 'darwin' in assets else ''
    arch = f' · [Arch Linux x86_64]({downloads}/{assets["arch"]["name"]})' if 'arch' in assets else ''
    return (f'## Install DeckLab\n\n[Windows x64]({downloads}/{assets["windows"]["name"]}) · '
            f'[Ubuntu amd64]({downloads}/{assets["linux"]["name"]}){mac}{arch}\n\n'
            f'[Resource center for Linux amd64]({downloads}/{assets["center"]["name"]})\n\n{notes}')


def checksum_bytes(files):
    return ''.join(f'{row["sha256"]}  {name}\n' for name, row in sorted(files.items())).encode('ascii')


def published_release(tag, release_id=None, *, latest=False):
    """Read only public releases, without a GitHub credential or the GitHub CLI."""
    url = updates.LATEST if latest else updates.LATEST.rsplit('/', 1)[0] + '/tags/' + tag
    row = read_metadata(url, updates.open_github)
    if (row.get('tag_name') != tag or row.get('draft') is not False or row.get('prerelease') is not False
            or not row.get('id') or (release_id is not None and row['id'] != release_id)):
        raise ValueError('Expected the published GitHub release for ' + tag)
    return row


def tagged_run(tag, commit, *, public_only=False):
    if public_only:
        path = updates.LATEST.split('/releases/', 1)[0] + '/actions/workflows/release.yml/runs?'
        query = urlencode({'head_sha': commit, 'event': 'push', 'per_page': 50})
        runs = read_metadata(path + query, updates.open_github)['workflow_runs']
    else:
        runs = github_metadata('api', '--method', 'GET', f'repos/{REPO}/actions/workflows/release.yml/runs',
                               '-f', 'head_sha=' + commit, '-f', 'event=push', '-F', 'per_page=50')['workflow_runs']
    matches = [run for run in runs if run.get('path') == '.github/workflows/release.yml'
               and run.get('event') == 'push' and run.get('head_branch') == tag
               and run.get('head_sha') == commit]
    if (len(matches) != 1 or matches[0].get('status') != 'completed'
            or matches[0].get('conclusion') != 'success'):
        raise ValueError('Expected one successful tagged workflow for ' + tag + ' at ' + commit)
    return matches[0]


def verified_draft(version, commit, notes, *, public_only=False):
    """Use the tagged job's GitHub metadata. Never fetch an Actions archive or a release file."""
    tag = 'v' + version
    run = tagged_run(tag, commit, public_only=public_only)
    with ThreadPoolExecutor(max_workers=1) as pool:
        proof = pool.submit(read_public_tag, version, commit, updates.open_github)
        release = published_release(tag) if public_only else release_info(tag)
        annotation = proof.result()
    return verify_workflow_release(version, commit, notes, run, release, annotation)


def verify_workflow_release(version, commit, notes, run, release, annotation):
    tag = 'v' + version
    if (not release or (release.get('author') or {}).get('login') != 'github-actions[bot]'
            or type(release.get('draft')) is not bool):
        raise ValueError('Expected a release created by the tagged workflow')
    actual = github_assets(release)
    start, end = run['run_started_at'], run['updated_at']
    for asset in release['assets']:
        stamps = (start, asset['created_at'], asset['updated_at'], end)
        if ((asset.get('uploader') or {}).get('login') != 'github-actions[bot]'
                or not all(isinstance(value, str) and re.fullmatch(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ', value)
                           for value in stamps) or list(stamps) != sorted(stamps)):
            raise ValueError('Attachment outside the verified tagged run: ' + asset['name'])
    names = {role: updates.package_name(role, version) for role in ('linux', 'windows', 'darwin')}
    names['center'] = center_archive_name(version)
    if updates.version_key(version) >= (1, 19, 226):
        names['arch'] = updates.arch_package_name(version)
    names.update({role: updates.component_name(role, version) for role in OPTIONAL_COMPONENTS})
    offline = offline_names(version)
    if any(offline[role] in actual for role in UBUNTU_KIT_KEYS):
        names.update({OFFLINE_ASSETS[role]: offline[role] for role in UBUNTU_KIT_KEYS})
    if set(actual) != {*names.values(), CHECKSUM_MANIFEST}:
        raise ValueError('Unexpected or missing GitHub release attachments')
    public = {role: actual[name] for role, name in names.items()}
    check_workflow_draft(release, tag, public, notes)
    expected = {row['name']: row for row in public.values()}
    data = checksum_bytes(expected)
    expected[CHECKSUM_MANIFEST] = {'name': CHECKSUM_MANIFEST, 'size': len(data), 'sha256': sha256(data).hexdigest()}
    verify_github_assets(release, expected)
    if annotation['status'] != 'verified':
        raise ValueError('The annotated GitHub tag does not match the requested commit')
    return public, {'run_id': run['id'], 'release_id': release['id'], 'commit': commit, 'tag': tag,
                    'tag_object': annotation['tag_object'],
                    'asset_ids': {item['name']: item['id'] for item in release['assets']}}


def check_workflow_draft(release, tag, community, notes):
    """The tagged workflow owns the public DMG, checksum list and release notes."""
    if not release:
        raise ValueError('Wait for the tagged workflow to create the GitHub draft including the Mac DMG')
    if release.get('tag_name') != tag or release['prerelease']:
        raise ValueError('Unexpected GitHub release identity')
    if release['draft'] and (not release.get('id') or release.get('name') != f'DeckLab {tag}'
                             or (release.get('body') or '').replace('\r\n', '\n').rstrip()
                             != github_notes(tag, community, notes).rstrip()):
        raise ValueError('Unexpected GitHub draft title or notes. Inspect the tagged workflow before publishing.')


def ensure_tag(tag, commit, *, create=True, verified_object=None):
    ref = f'refs/tags/{tag}'
    rows = git('ls-remote', 'github', 'refs/heads/main', ref)
    remote = {name: sha for sha, name in (row.split('\t') for row in rows.splitlines())}
    remote_main = remote.get('refs/heads/main')
    if not remote_main:
        raise ValueError('GitHub main has not been pushed')
    subprocess.run(['git', 'merge-base', '--is-ancestor', commit, remote_main], cwd=ROOT, check=True)
    if verified_object:
        # The draft check read both annotated tag records. A matching object
        # still identifies that commit, without another pair of API requests.
        if remote.get(ref) != verified_object:
            raise ValueError('The annotated release tag changed after checking the draft')
        return
    if ref not in remote:
        if not create:
            raise ValueError('The verified release tag is missing')
        if not git('tag', '--list', tag):
            git('tag', '-a', tag, commit, '-m', f'DeckLab {tag}')
        if git('cat-file', '-t', ref) != 'tag' or git('rev-parse', ref + '^{}') != commit:
            raise ValueError('Local release tag does not identify the verified commit')
        git('-c', 'push.followTags=false', 'push', 'github', ref)
    for attempt in range(5):
        evidence = read_public_tag(tag[1:], commit, updates.open_github)
        if evidence['status'] != 'not_found' or attempt == 4:
            break
        time.sleep(1)
    if evidence['status'] != 'verified':
        raise ValueError('GitHub annotated tag did not verify: ' + evidence['status'])


class Nexus:
    def __init__(self, directory, *, auth=None):
        channel = updates.packaged_update_channel(directory)
        if not channel:
            raise ValueError('Nexus publishing requires the internal update configuration')
        self.base = urlsplit(channel['nexus_base'])
        self.repository, _, self.prefix = self.base.path.removeprefix('/repository/').partition('/')
        self.context = ssl.create_default_context(
            cafile=str(directory / updates.NEXUS_CA_FILE) if channel['nexus_ca'] else None)
        self.auth = (os.environ.get('NEXUS_BASIC_AUTH', '') if auth is None else auth).strip()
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


def internal_manifest(version, assets, notes, *, commit=None):
    packages = {role: assets[role] for role in ('linux', 'windows')}
    for key in ('darwin', 'arch'):
        if key in assets:
            packages[key] = assets[key]
    components = {role: asset for role, asset in assets.items() if role not in (*packages, 'center')}
    defaults = {role: components.get(role + '-station', row) for role, row in packages.items()}
    manifest = {'schema': 1, 'edition': 'internal', 'version': version, 'notes': notes.strip(),
                'packages': packages, 'components': components, 'center': assets['center'],
                'default_installers': defaults}
    if commit is not None:
        manifest['public_commit'] = commit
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


def publish(args, pair, commit, notes, history, temporary, *, nexus_auth=None):
    tag = 'v' + args.version
    community, internal = (pair['assets'][edition] for edition in ('community', 'internal'))
    workflow = pair.get('github_workflow')
    nexus_only = getattr(args, 'nexus_only', False)
    if nexus_only and (args.community is not None or not workflow):
        raise ValueError('Nexus-only publication requires a verified public workflow')
    if args.community is not None:
        checked_assets(args.community, community)
    elif not workflow or workflow['commit'] != commit or 'darwin' not in community:
        raise ValueError('Missing tagged workflow evidence')
    checked_assets(args.internal, internal)
    internal_data = internal_manifest(args.version, internal, notes, commit=commit)
    nexus = Nexus(args.internal_config, auth=nexus_auth)
    latest, latest_headers = nexus.read('latest.json')
    if latest:
        previous = json.loads(latest)
        if updates.version_key(previous['version']) >= updates.version_key(args.version) and previous != json.loads(internal_data):
            raise ValueError('Nexus already points at a different release of an equal or newer version')
    elif latest is not None:
        raise ValueError('Nexus latest manifest is empty')
    if len(notes) > updates.MAX_RELEASE_NOTES:
        raise ValueError('Release notes exceed the update dialog limit')

    expected = {row['name']: row for row in community.values()}
    checksum = temporary / CHECKSUM_MANIFEST
    checksum.write_bytes(checksum_bytes(expected))
    expected[CHECKSUM_MANIFEST] = release_file(checksum)

    release_id = workflow['release_id'] if workflow else None
    lookup = published_release if nexus_only else release_info
    existing = lookup(tag, release_id)
    if 'darwin' in community:
        check_workflow_draft(existing, tag, community, notes)
    if existing:
        verify_github_assets(existing, expected, workflow)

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
    if nexus_only:
        published_release(tag, release_id, latest=True)
    else:
        check_latest_version(args.version)
    if workflow:
        ensure_tag(tag, commit, create=False, verified_object=workflow['tag_object'])
    else:
        ensure_tag(tag, commit)
    with ThreadPoolExecutor(max_workers=4) as pool:
        futures = [pool.submit(nexus.verify_asset, tag + '/' + row['name'], row,
                               args.internal / row['name']) for row in internal.values()]
        for future in futures:
            future.result()
    nexus.write_manifest(history_path, history, recorded_history, {'If-None-Match': '*'})
    nexus.write_manifest(relative, internal_data, recorded, {'If-None-Match': '*'})
    print('Nexus versioned files and SHA-256 verified', flush=True)

    if nexus_only:
        formal = published_release(tag, release_id, latest=True)
    else:
        formal = publish_github(args, tag, community, notes, temporary, checksum, existing, expected, workflow)
    if not formal or formal['draft']:
        raise ValueError('GitHub did not confirm the formal release')
    verify_github_assets(formal, expected, workflow)
    now, _ = nexus.read('latest.json')
    if now not in (latest, internal_data):
        raise ValueError('Nexus latest changed while publishing; the GitHub release is already public')
    condition = ({'If-Match': latest_headers['etag']} if 'etag' in latest_headers else
                 {'If-None-Match': '*'} if latest is None else None)
    nexus.write_manifest('latest.json', internal_data, now, condition)
    return {'github': formal['html_url'], 'nexus_manifest_sha256': sha256(internal_data).hexdigest()}


def publish_github(args, tag, community, notes, temporary, checksum, existing, expected, workflow):
    release_id = workflow['release_id'] if workflow else None
    if not existing:
        paths = [args.community / row['name'] for row in community.values()] + [checksum]
        notes_file = temporary / 'release-notes.md'
        notes_file.write_text(github_notes(tag, community, notes), encoding='utf-8')
        created = gh('release', 'create', tag, '--verify-tag', '--draft', '--title', f'DeckLab {tag}',
                     '--notes-file', str(notes_file), *map(str, paths), check=False)
        existing = release_info(tag)
        if not existing:
            raise ValueError('GitHub could not create the draft: ' + created.stderr.strip())
        verify_github_assets(existing, expected, workflow)
    if existing['draft']:
        if 'darwin' in community:
            current = release_info(tag, release_id)
            check_workflow_draft(current, tag, community, notes)
            if current.get('id') != existing['id'] or not current['draft']:
                raise ValueError('GitHub draft changed while staging the internal release')
            verify_github_assets(current, expected, workflow)
        # Read back the original release even if the write response is lost. Never repeat it.
        gh('release', 'edit', tag, '--draft=false', '--latest', check=False)
    return release_info(tag, release_id)


def readback(command, version):
    """Allow an older latest pointer or a cached 404 to clear without repeating any writes."""
    for delay in (0, 2, 5, 10, 20, 30):
        if delay:
            time.sleep(delay)
        result = subprocess.run(command, cwd=ROOT, capture_output=True, text=True)
        if not result.returncode or not result.stdout or '--verify-downloads' in command:
            break
        report = json.loads(result.stdout)
        if report['result'] not in ('partially_published', 'published_not_current'):
            break
        # The paired verifier cannot start downloads in either state. Never wait
        # through an unrelated publication, a bad digest or an invalid response.
        channels = report['channels'].values()
        if any(c['requested']['status'] not in ('published', 'not_found')
               or c['latest']['status'] not in ('published', 'not_found')
               or (c['latest']['status'] == 'published'
                   and updates.version_key(c['latest']['version']) > updates.version_key(version))
               or 'downloads' in c for c in channels):
            break
    return result


def record_publication(receipt, report, audited, *, mirror_enabled=True):
    audit = json.loads(audited.stdout)
    report.update(readback=audit, result=audit['result'])
    receipt.write_text(json.dumps(report, indent=2) + '\n')
    print(report['result'])
    if audited.returncode or audit['result'] != 'both_current':
        return audited.returncode or 1
    if not mirror_enabled:
        return 0
    # Preserve the successful two-channel receipt even if the optional mirror is unavailable.
    try:
        mirror = sync_release(report)
    except (OSError, TypeError, ValueError) as exc:
        report['mirror'] = {'status': 'unconfirmed'}
        receipt.write_text(json.dumps(report, indent=2) + '\n')
        raise ValueError(f'Both channels published. {exc}. Retry only tools/sync_release_mirror.py {receipt}') from exc
    if mirror:
        report['mirror'] = mirror
        receipt.write_text(json.dumps(report, indent=2) + '\n')
        print('Release mirror', mirror['status'])
    return 0


def publication_request(parser, checked, argv):
    """Only the receipt destination and explicit write/readback flags may change."""
    requested = parser.parse_args(argv)
    expected = dict(vars(checked), receipt=requested.receipt, publish=True, verify_both_downloads=True)
    if (not checked.nexus_only or checked.publish or checked.verify_github_downloads
            or vars(requested) != expected or requested.receipt.resolve() == checked.receipt.resolve()):
        raise ValueError('Expected the same verified inputs, a separate receipt, --publish and --verify-both-downloads')
    return requested


def main(argv=None, *, after_preflight=None, nexus_auth=None):
    """Run a dry check or publish. A trusted caller may approve this live dry run in process.

    The caller receives an immutable copy of the dry receipt and must separately request
    publication. A previous receipt can never substitute for verification of the current files.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('version')
    parser.add_argument('--community', type=Path,
                        help='optional existing local public files for offline pair comparison')
    parser.add_argument('--internal', required=True, type=Path)
    parser.add_argument('--internal-config', required=True, type=Path)
    parser.add_argument('--commit', default='HEAD')
    parser.add_argument('--community-windows-checkout-crlf', action='store_true')
    parser.add_argument('--xterm-go-source', type=Path)
    parser.add_argument('--include-macos', '--include-macos-dmg', action='store_true',
                        help='include the Apple silicon DMG in both release directories')
    verification = parser.add_mutually_exclusive_group()
    verification.add_argument('--verify-github-downloads', action='store_true')
    verification.add_argument('--verify-both-downloads', action='store_true',
                              help='check the published downloads on both channels against this candidate')
    parser.add_argument('--receipt', required=True, type=Path, help='write the release and readback report here')
    parser.add_argument('--publish', action='store_true', help='publish after checking both channels')
    parser.add_argument('--nexus-only', action='store_true',
                        help='require an already published GitHub release, never write to GitHub or push a mirror')
    args = parser.parse_args(argv)
    if after_preflight is not None and (not args.nexus_only or args.publish):
        parser.error('The approval callback requires an initial --nexus-only dry run')
    if args.nexus_only and args.community is not None:
        parser.error('--nexus-only reads the public workflow and cannot take --community')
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
            if args.community is None:
                if args.community_windows_checkout_crlf or args.xterm_go_source:
                    parser.error('Local checkout options require --community')
                from tools.check_release_editions import check_internal_release
                public, workflow = verified_draft(args.version, commit, notes, public_only=args.nexus_only)
                verified = check_internal_release(ROOT, commit, args.version, args.internal.resolve(),
                                                  args.internal_config.resolve(), public)
                native_installs = verified.pop('native_installs')
                verified['github_workflow'] = workflow
                candidate.write_bytes((json.dumps(verified, indent=2) + '\n').encode())
            else:
                command = [sys.executable, 'tools/check_release_editions.py', '--version', args.version,
                           '--public-source', str(ROOT), '--public-commit', commit,
                           '--community', str(args.community.resolve()), '--internal', str(args.internal.resolve()),
                           '--require-go-terminal', '--require-modbus-driver', '--require-esphome-board-driver']
                if args.include_macos:
                    command += ['--macos-config', str(args.internal_config.resolve())]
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
            if args.include_macos and 'macos' not in pair:
                raise ValueError('Candidate verification did not confirm both Mac disk images')
            check_compression_parity(pair)
            report = {'version': args.version, 'commit': commit, 'candidate': pair, 'result': 'candidates_verified',
                      'nexus_changelog_sha256': sha256(history).hexdigest()}
            if args.community is None:
                # The release check already unpacked the deb and examined the installed files.
                report['native_installs'] = native_installs
                report['candidate'] = {**verified, 'sha256': pair['sha256']}
            elif updates.version_key(args.version) > (1, 19, 185):
                report['native_installs'] = {
                    edition: check_release(getattr(args, edition), pair['assets'][edition], args.version, edition, RECEIPT)
                    for edition in ('community', 'internal')
                }
            dry_run = (json.dumps(report, indent=2) + '\n').encode()
            args.receipt.write_bytes(dry_run)
            if after_preflight is not None:
                request = after_preflight(dry_run)
                if request is None:
                    return 0
                args = publication_request(parser, args, request)
                args.receipt.parent.mkdir(parents=True, exist_ok=True)
                args.receipt.write_bytes(dry_run)
            if not args.publish:
                return 0
            report.update(publish(args, pair, commit, notes, history, temporary, nexus_auth=nexus_auth))
            command = [sys.executable, 'tools/check_published_editions.py', '--version', args.version,
                       '--internal-config', str(args.internal_config.resolve()), '--candidates', str(candidate)]
            if args.verify_both_downloads:
                command.append('--verify-both-downloads')
            elif args.verify_github_downloads:
                command.append('--verify-downloads')
            audited = readback(command, args.version)
            return record_publication(args.receipt, report, audited, mirror_enabled=not args.nexus_only)
    except (OSError, KeyError, ValueError, updates.UpdateError, http.client.HTTPException,
            subprocess.CalledProcessError) as error:
        if isinstance(error, subprocess.CalledProcessError):
            error = error.stderr or f'Command exited with status {error.returncode}'
        parser.exit(1, str(error).strip() + '\n')


if __name__ == '__main__':
    sys.exit(main())
