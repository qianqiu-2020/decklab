#!/usr/bin/env python3
"""Build and deploy the resource center with a private Kubernetes profile."""
import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import ssl
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit
from urllib.request import HTTPSHandler, ProxyHandler, build_opener


ROOT = Path(__file__).resolve().parents[1]
DIGEST = r'sha256:[a-f0-9]{64}'
VERSION = r'[0-9]+\.[0-9]+\.[0-9]+'
OCI_REVISION = 'org.opencontainers.image.revision'
BACKUP = """
from contextlib import closing
from pathlib import Path
import shutil
import sqlite3
import sys
import tempfile

with tempfile.TemporaryDirectory(dir='/scratch') as folder:
    path = Path(folder) / 'before.sqlite3'
    with closing(sqlite3.connect(Path(sys.argv[1]).as_uri() + '?mode=ro', uri=True)) as database, \
            closing(sqlite3.connect(path)) as snapshot:
        database.backup(snapshot)
        if snapshot.execute('PRAGMA integrity_check').fetchone() != ('ok',):
            raise RuntimeError('SQLite integrity check failed')
    with path.open('rb') as snapshot:
        shutil.copyfileobj(snapshot, sys.stdout.buffer)
"""


def run(*args, timeout=45, **kwargs):
    return subprocess.run(args, check=True, timeout=timeout, **kwargs)


def output(*args, timeout=20, **kwargs):
    return run(*args, timeout=timeout, stdout=subprocess.PIPE, text=True, **kwargs).stdout.strip()


def log(message):
    print(message, file=sys.stderr, flush=True)


def timestamp():
    return datetime.now(timezone.utc).isoformat()


def source_at(ref):
    commit = output('git', 'rev-parse', '--verify', '--end-of-options', ref + '^{commit}', cwd=ROOT)
    content = output('git', 'show', commit + ':tools/release_inputs/version.py', cwd=ROOT)
    version = re.search(r"^__version__ = '(" + VERSION + r")'$", content, re.MULTILINE)
    if not version:
        raise ValueError('The selected commit has no release version')
    return commit, version[1]


def render_image(commit, tag):
    recipe = 'packaging/kubernetes/fleet-center/Dockerfile'
    with subprocess.Popen(['git', 'archive', commit], cwd=ROOT, stdout=subprocess.PIPE) as archive:
        with archive.stdout:
            run('docker', 'build', '--platform', 'linux/amd64', '-f', recipe,
                '--label', f'{OCI_REVISION}={commit}', '-t', tag, '-', stdin=archive.stdout,
                stdout=sys.stderr, timeout=900)
        if archive.wait(timeout=15):
            raise ValueError('Could not archive the release source')


def image_config(image):
    return json.loads(output('crane', 'config', image))


def image_source(image):
    return (image_config(image)['config'].get('Labels') or {}).get(OCI_REVISION)


def published_image(repository, commit, version):
    tag = repository + ':go-' + commit
    lookup = subprocess.run(['crane', 'digest', tag], text=True, capture_output=True, timeout=20)
    if lookup.returncode:
        if not re.search(r'\bMANIFEST_UNKNOWN\b|:\s+NOT_FOUND:\s+artifact\s+\S+\s+not found\s*$',
                         lookup.stderr):
            raise ValueError('Could not look up the release image: ' + lookup.stderr.strip())
        log('Building center ' + version + ' from ' + commit[:12])
        render_image(commit, tag)
        if output('docker', 'run', '--rm', '--network', 'none', tag, '--version') != version:
            raise ValueError('The built center does not report the selected source version')
        run('docker', 'push', tag, stdout=sys.stderr, timeout=180)
        digest = output('crane', 'digest', tag)
    else:
        log('Reusing the image built from ' + commit[:12])
        digest = lookup.stdout.strip()
    if not re.fullmatch(DIGEST, digest):
        raise ValueError('Registry did not supply an image digest')
    image = repository + '@' + digest
    config = image_config(image)
    if config['architecture'] != 'amd64' or config['config'].get('Labels', {}).get(OCI_REVISION) != commit:
        raise ValueError('Registry image differs from the selected source or platform')
    if lookup.returncode:
        try:
            subprocess.run(['docker', 'image', 'rm', tag], check=False, stdout=sys.stderr, timeout=15)
        except (OSError, subprocess.TimeoutExpired) as error:
            log(f'Local image cleanup failed: {error}')
    return image


class Center:
    def __init__(self, profile):
        self.config = json.loads(profile.read_text(encoding='utf-8'))
        self.name = self.config.get('deployment', 'decklab-center')
        self.container = self.config.get('container', 'center')
        self.origin = self.config['origin'].rstrip('/')
        origin = urlsplit(self.origin)
        if origin.scheme != 'https' or not origin.hostname or origin.path or origin.query or origin.fragment or origin.username:
            raise ValueError('The profile origin must be a trusted HTTPS origin')
        self.repository = self.config['image_repository']
        if not re.fullmatch(r'[A-Za-z0-9.:-]+/[A-Za-z0-9_./-]+', self.repository):
            raise ValueError('The image repository must omit the tag and digest')
        self.command = ('kubectl', '--context', self.config['context'], '-n', self.config['namespace'])
        ca = self.config.get('ca_file')
        tls = ssl.create_default_context(cafile=str(profile.parent / ca) if ca else None)
        self.opener = build_opener(ProxyHandler({}), HTTPSHandler(context=tls))
        self.state = profile.with_suffix('.state')

    def deployment(self):
        return json.loads(output(*self.command, 'get', 'deployment', self.name, '-o', 'json'))

    def target(self, deployment):
        candidates = deployment['spec']['template']['spec']['containers']
        return next((index, container) for index, container in enumerate(candidates) if container['name'] == self.container)

    def health(self):
        with self.opener.open(self.origin + '/healthz', timeout=5) as reply:
            result = json.load(reply)
        if result.get('service') != 'decklab-fleet' or result.get('api_version') != 1 or not re.fullmatch(
                VERSION, result.get('version', '')):
            raise ValueError('Unexpected response from the center HTTPS health endpoint')
        return result

    def status(self):
        deployment = self.deployment()
        _, container = self.target(deployment)
        return dict(image=container['image'], source=image_source(container['image']), health=self.health(),
                    ready_replicas=deployment['status'].get('readyReplicas', 0))

    def switch(self, expected, desired):
        index, container = self.target(self.deployment())
        if container['image'] != expected:
            raise ValueError('The deployed image changed during the release')
        path = f'/spec/template/spec/containers/{index}'
        patch = [
            {'op': 'test', 'path': path + '/name', 'value': self.container},
            {'op': 'test', 'path': path + '/image', 'value': expected},
            {'op': 'replace', 'path': path + '/image', 'value': desired},
        ]
        try:
            run(*self.command, 'patch', 'deployment', self.name, '--type=json', '-p', json.dumps(patch),
                stdout=sys.stderr, timeout=15)
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
            # A request with a lost reply may already have installed the image.
            if self.target(self.deployment())[1]['image'] != desired:
                raise

    def ready(self, image, version):
        run(*self.command, 'rollout', 'status', 'deployment/' + self.name, '--timeout=45s', stdout=sys.stderr)
        deadline = time.monotonic() + 25
        while time.monotonic() < deadline:
            try:
                health = self.health()
            except (OSError, ValueError):
                time.sleep(1)
                continue
            if health['version'] == version:
                deployment = self.deployment()
                if self.target(deployment)[1]['image'] != image:
                    raise ValueError('The deployed image changed while waiting for readiness')
                if deployment['status'].get('readyReplicas') == 1:
                    return dict(image=image, health=health, ready_replicas=1)
            time.sleep(1)
        raise ValueError('The center did not serve version ' + version + ' at the configured HTTPS address')

    def snapshot(self, image, destination):
        backup_image = self.config['backup_image']
        if not re.fullmatch(r'[^\s@]+@' + DIGEST, backup_image):
            raise ValueError('The backup helper image must be pinned by digest')
        deployment = self.deployment()
        spec = deployment['spec']
        pod_spec = spec['template']['spec']
        _, container = self.target(deployment)
        if (container['image'] != image or spec.get('replicas') != 1 or spec['strategy']['type'] != 'Recreate'
                or deployment['status'].get('readyReplicas') != 1):
            raise ValueError('The center must have one ready replica using the expected image')
        args = container['args']
        database = args[args.index('--db') + 1]
        mount = max((m for m in container['volumeMounts'] if database.startswith(m['mountPath'].rstrip('/') + '/')),
                    key=lambda m: len(m['mountPath']))
        volume = next(v for v in pod_spec['volumes'] if v['name'] == mount['name'])
        claim = volume['persistentVolumeClaim']['claimName']
        selector = ','.join(f'{k}={v}' for k, v in spec['selector']['matchLabels'].items())
        pods = json.loads(output(*self.command, 'get', 'pods', '-l', selector, '-o', 'json'))['items']
        live = [p for p in pods if not p['metadata'].get('deletionTimestamp')
                and any(c['name'] == self.container and c['ready'] for c in p['status'].get('containerStatuses', []))]
        if len(live) != 1:
            raise ValueError('Could not identify the live center pod for SQLite backup')
        node = live[0]['spec']['nodeName']
        security = pod_spec['securityContext']
        helper = {
            'apiVersion': 'v1', 'kind': 'Pod', 'metadata': {'generateName': 'decklab-center-backup-'},
            'spec': {
                'nodeName': node, 'automountServiceAccountToken': False, 'restartPolicy': 'Never',
                'activeDeadlineSeconds': 240, 'terminationGracePeriodSeconds': 3,
                'imagePullSecrets': pod_spec.get('imagePullSecrets', []),
                'securityContext': {'runAsNonRoot': True, 'runAsUser': security['runAsUser'],
                                    'runAsGroup': security.get('runAsGroup', security['runAsUser']),
                                    'seccompProfile': {'type': 'RuntimeDefault'}},
                'volumes': [
                    {'name': mount['name'], 'persistentVolumeClaim': {'claimName': claim, 'readOnly': True}},
                    {'name': 'backup-scratch', 'emptyDir': {}},
                ],
                'containers': [{
                    'name': 'backup', 'image': backup_image,
                    'command': ['python3', '-c',
                                'import signal,sys,time; signal.signal(signal.SIGTERM,lambda *_:sys.exit(0)); time.sleep(220)'],
                    'securityContext': {'allowPrivilegeEscalation': False, 'readOnlyRootFilesystem': True,
                                        'capabilities': {'drop': ['ALL']}},
                    'volumeMounts': [{**mount, 'readOnly': True}, {'name': 'backup-scratch', 'mountPath': '/scratch'}],
                    'resources': {'requests': {'memory': '32Mi'}, 'limits': {'memory': '256Mi'}},
                }],
            },
        }
        pod = output(*self.command, 'create', '-f', '-', '-o', 'name', input=json.dumps(helper))
        try:
            run(*self.command, 'wait', '--for=condition=Ready', pod, '--timeout=35s', stdout=sys.stderr)
            with destination.open('xb') as snapshot:
                run(*self.command, 'exec', pod, '--', 'python3', '-c', BACKUP, database, stdout=snapshot)
            with destination.open('rb') as file:
                if file.read(16) != b'SQLite format 3\x00':
                    raise ValueError('The backup helper did not return a SQLite database')
                file.seek(0)
                digest = hashlib.sha256()
                for block in iter(lambda: file.read(1024 * 1024), b''):
                    digest.update(block)
            return digest.hexdigest()
        finally:
            run(*self.command, 'delete', pod, '--ignore-not-found', '--timeout=15s', stdout=sys.stderr)

    def write_receipt(self, data):
        with tempfile.NamedTemporaryFile(dir=self.state, mode='w', encoding='utf-8', delete=False) as stream:
            json.dump(data, stream, indent=2)
            stream.write('\n')
        os.replace(stream.name, self.state / 'last-deployment.json')

    def read_receipt(self):
        try:
            return json.loads((self.state / 'last-deployment.json').read_text(encoding='utf-8'))
        except FileNotFoundError:
            return None

    def deploy(self, ref):
        commit, version = source_at(ref)
        pending = self.read_receipt()
        if pending and pending['result'] in ('prepared', 'rollback-pending'):
            if pending['source'] != commit:
                raise ValueError('A prior release is unfinished. Resume its source or run rollback.')
            if pending['result'] == 'rollback-pending':
                return self.rollback()
            return self.finish_release(pending)
        previous = self.status()
        if previous['source'] == commit and previous['health']['version'] == version and previous['ready_replicas'] == 1:
            return dict(result='already-deployed', **previous)
        if not re.search('@' + DIGEST + '$', previous['image']):
            raise ValueError('An immutable current image is required for automatic rollback')
        image = published_image(self.repository, commit, version)
        receipt = {'source': commit, 'version': version, 'image': image, 'previous': previous,
                   'result': 'prepared', 'started_at': timestamp()}
        with tempfile.TemporaryDirectory(prefix='release-', dir=self.state) as folder:
            snapshot = Path(folder) / 'before.sqlite3'
            log('Backing up center SQLite database')
            receipt['backup_sha256'] = self.snapshot(previous['image'], snapshot)
            os.replace(snapshot, self.state / 'before.sqlite3')
        self.write_receipt(receipt)
        return self.finish_release(receipt)

    def finish_release(self, receipt):
        previous, image = receipt['previous'], receipt['image']
        deployed = self.target(self.deployment())[1]['image']
        if deployed == previous['image']:
            log('Switching Kubernetes to ' + image)
            self.switch(previous['image'], image)
        elif deployed != image:
            receipt.update(result='superseded', finished_at=timestamp())
            self.write_receipt(receipt)
            raise ValueError('Another release changed the center image')
        try:
            receipt.update(result='deployed', final=self.ready(image, receipt['version']))
        except (OSError, ValueError, subprocess.SubprocessError) as failure:
            receipt.update(result='rollback-pending', error=str(failure))
            self.write_receipt(receipt)
            log('Restoring the previous center image')
            self.rollback()
            raise ValueError(f'Previous center restored after verification failed. {failure}') from failure
        receipt['finished_at'] = timestamp()
        self.write_receipt(receipt)
        return receipt

    def rollback(self):
        receipt = self.read_receipt()
        if receipt is None:
            raise ValueError('This profile has no prior deployment receipt')
        previous = receipt['previous']
        live = self.target(self.deployment())[1]['image']
        if live == receipt['image']:
            receipt['result'] = 'rollback-pending'
            self.write_receipt(receipt)
            self.switch(receipt['image'], previous['image'])
        elif live != previous['image']:
            if receipt['result'] in ('prepared', 'rollback-pending'):
                receipt.update(result='superseded', finished_at=timestamp())
                self.write_receipt(receipt)
            raise ValueError('The live center does not match the last release in this profile')
        receipt.update(result='rolled-back', final=self.ready(previous['image'], previous['health']['version']),
                       rolled_back_at=timestamp())
        self.write_receipt(receipt)
        return receipt


@contextmanager
def release_lock(state):
    import fcntl

    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    with (state / 'release.lock').open('a') as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise ValueError('A center release is already running for this profile') from None
        yield


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    default_config = Path(os.environ.get('XDG_CONFIG_HOME', Path.home() / '.config')) / 'decklab' / 'center-release.json'
    parser.add_argument('--config', type=Path, default=default_config)
    commands = parser.add_subparsers(dest='command', required=True)
    commands.add_parser('status', help='read the deployed source, image and health')
    commands.add_parser('rollback', help='restore the previous image from this profile’s receipt')
    deploy = commands.add_parser('deploy', help='build, publish, deploy and verify one Git commit')
    deploy.add_argument('--ref', default='HEAD')
    args = parser.parse_args()
    os.umask(0o077)
    try:
        center = Center(args.config.expanduser().resolve())
        if args.command == 'status':
            result = center.status()
        else:
            with release_lock(center.state):
                result = center.deploy(args.ref) if args.command == 'deploy' else center.rollback()
        if center.read_receipt():
            result['receipt'] = str(center.state / 'last-deployment.json')
    except (OSError, ValueError, KeyError, StopIteration, subprocess.SubprocessError) as error:
        parser.exit(1, f'Center release failed: {error}\n')
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
