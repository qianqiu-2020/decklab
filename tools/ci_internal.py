"""Build a branch workstation or collect a verified installer for a release tag."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import ssl
import subprocess
import sys
import tempfile
from urllib.request import HTTPSHandler, build_opener

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from tools import ci_workers
from tools.install_components import digest, tree_inventory
from tools.release_inputs import selftest, updates
from tools.release_inputs.version import __version__

PLATFORMS = ('linux', 'arch', 'windows', 'darwin')


def package_for(manifest, base, platform, *, tag=None, commit=None):
    if (not isinstance(manifest, dict) or manifest.get('schema') != 1
            or manifest.get('edition') != 'internal'):
        raise ValueError('Expected an internal release manifest')
    version = manifest.get('version')
    updates.version_key(version)
    if tag is not None and (tag != 'v' + version or version != __version__
                            or manifest.get('public_commit') != commit):
        raise ValueError('The published release must match this tag, source version and commit')
    package = updates.release_package(manifest, version, updates.nexus_update_base(base), platform)
    if not package:
        raise ValueError(f'Missing or invalid {platform} installer')
    return package


def fetch(base, output, platform, commit, tag=None):
    path = f'{tag}/release.json' if tag else 'latest.json'
    context = ssl.create_default_context()
    if os.environ.get('CI_SERVER_TLS_CA_FILE'):
        context.load_verify_locations(os.environ['CI_SERVER_TLS_CA_FILE'])

    opener = build_opener(updates.NexusRedirects(base), HTTPSHandler(context=context))

    with opener.open(f'{base}/{path}', timeout=30) as response:
        manifest = json.loads(response.read(1024 * 1024))
    package = package_for(manifest, base, platform, tag=tag, commit=commit)
    target = output / package['name']
    with tempfile.TemporaryDirectory(dir=output) as scratch:
        incoming = Path(scratch) / package['name']
        with opener.open(package['url'], timeout=120) as response, incoming.open('xb') as stream:
            updates.verify_package_stream(response, package, output=stream)
        incoming.replace(target)
    print('Verified', package['sha256'], target.name, flush=True)
    return target


def stage_components(usr, work):
    doc = usr / 'share/doc/decklab'
    app = usr / 'lib/decklab'
    helpers = usr / 'libexec/decklab'
    executor = work / 'decklab-flash'
    shutil.copy2(helpers / executor.name, executor)
    manifest = {'version': 1, 'platform': 'linux-amd64',
                'executor': {'path': executor.name, 'sha256': digest(executor)}}
    for name, directory in [('loaders', ROOT / 'packaging/flash-components/common/flash-loaders'),
                            ('notices', doc / 'flash-third-party'), ('lz4', doc / 'ramboot-lz4')]:
        dest = work / name
        shutil.copytree(directory, dest)
        if name == 'lz4':
            shutil.copy2(app / 'ramboot-tools/lz4', dest / 'lz4')
        manifest[name] = {'path': name, 'files': tree_inventory(dest)}
    (work / 'manifest.json').write_text(json.dumps(manifest))
    shutil.copytree(helpers / 'titanx', work / 'titanx')
    shutil.copy2(doc / 'titanx-components.json', work / 'titanx/manifest.json')
    cert = (app / 'station-root-ca.cer').read_bytes()
    (work / 'root.pem').write_text(ssl.DER_cert_to_PEM_cert(cert), encoding='ascii')


def build_development(deb, work, output, base, commit):
    subprocess.run(['dpkg-deb', '-x', deb, work / 'base'], check=True)
    usr = work / 'base/usr'
    app = usr / 'lib/decklab'
    if updates.packaged_update_channel(app)['nexus_base'] != base:
        raise ValueError('The baseline must use the configured update channel')
    batch = app / selftest.BATCH_FILE
    selftest.check_packaged_batch(app)
    stage_components(usr, work)
    version = __version__ + '+local.g' + commit[:12]
    subprocess.run([
        sys.executable, 'tools/build_deb.py', '--version', version, '--output', output,
        '--local-fast', *ci_workers.linux_arguments(app, work), '--titanx-tools', work / 'titanx',
        '--components-manifest', work / 'manifest.json',
        '--visual-cases', app / 'visual-cases.json', '--visual-fixtures', app / 'visual-fixtures',
        *(['--release-batch', batch] if batch.is_file() else []),
        '--legacy-components', app / 'legacy-components.json',
        '--fastboot-examples', app / 'fastboot-examples.json',
        '--station-root-ca', work / 'root.pem', '--station-defaults', app / 'station-defaults.json',
        '--nexus-update-base', base, '--nexus-update-ca', app / 'update-nexus-ca.pem',
    ], check=True, cwd=ROOT)
    package = output / updates.package_name('linux', version)
    subprocess.run([sys.executable, 'tools/verify_release.py', package, '--linux-package',
                    '--version', version, '--edition', 'internal', '--require-go-terminal',
                    '--require-internal-flash', '--require-visual-runner'], cwd=ROOT, check=True)
    return package


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('job', choices=('development', 'release'))
    parser.add_argument('--platform', choices=PLATFORMS)
    args = parser.parse_args()
    base = updates.nexus_update_base(os.environ.get('DECKLAB_INTERNAL_BASE'))
    commit = os.environ['CI_COMMIT_SHA']
    tag = os.environ.get('CI_COMMIT_TAG')
    if not re.fullmatch('[0-9a-f]{40}', commit):
        raise ValueError('Build the exact pipeline commit')
    output = ROOT / 'dist'
    output.mkdir(exist_ok=True)
    if args.job == 'development':
        head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip()
        if tag or args.platform or head != commit:
            parser.error('Development jobs require a branch or merge request')
        with tempfile.TemporaryDirectory() as folder:
            work = Path(folder)
            baseline = fetch(base, work, 'linux', commit)
            package = build_development(baseline, work, output, base, commit)
    else:
        if tag != 'v' + __version__ or not args.platform:
            parser.error('Release jobs require the source release tag and a platform')
        package = fetch(base, output, args.platform, commit, tag=tag)
    (output / 'SHA256SUMS').write_text(f'{digest(package)}  {package.name}\n', encoding='ascii')


if __name__ == '__main__':
    main()
