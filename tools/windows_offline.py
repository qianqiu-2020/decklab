"""Build and verify a local Windows amd64 offline installation kit."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from decklab_core.hermes_component import image_inputs
from decklab_core.updates import package_name, version_key
from decklab_core.version import __version__
from tools.windows_app_sources import INSTALLED_SOURCE_ROWS_SCHEMA

PLATFORM = 'windows-amd64'
RECEIPT = 'windows-install-verification.json'
INSTALLER = ROOT / 'tools/windows_offline_install.ps1'
HERMES_IMPORTER = 'decklab_core/hermes_component.py'
VENDOR = {
    'docker': ('docker-desktop-x64.exe', 2 * 1024**3, bytes.fromhex('4d5a')),
    'rancher': ('rancher-desktop-x64.msi', 2 * 1024**3, bytes.fromhex('d0cf11e0a1b11ae1')),
    'wsl': ('wsl-x64.msi', 1024**3, bytes.fromhex('d0cf11e0a1b11ae1')),
}
SHA256 = re.compile(r'[a-fA-F0-9]{64}')


def offline_names(version):
    version_key(version)
    prefix = f'decklab-{version}-windows-amd64-offline'
    return {
        'manifest': prefix + '.json', 'launcher': prefix + '.ps1',
        'setup': package_name('windows', version), 'receipt': RECEIPT,
        'hermes': f'decklab-{version}-hermes-linux-amd64.tar.gz',
        **{role: values[0] for role, values in VENDOR.items()},
    }


def regular_file(path, limit=None):
    if path.is_symlink() or not path.is_file() or (limit is not None and not 0 < path.stat().st_size <= limit):
        raise ValueError('Missing or invalid Windows offline file: ' + path.name)
    return path


def inspect_vendor(path, role, sha256):
    from tools.verify_release import fingerprint

    name, limit, magic = VENDOR[role]
    if path.name != name or not SHA256.fullmatch(sha256 or ''):
        raise ValueError(f'Provide the approved SHA-256 and exact filename for {role}')
    with regular_file(path, limit).open('rb') as stream:
        if stream.read(len(magic)) != magic:
            raise ValueError('Unexpected Windows vendor package format: ' + name)
        if role == 'docker':
            stream.seek(60)
            offset = int.from_bytes(stream.read(4), 'little')
            if not 64 <= offset <= 1024 * 1024:
                raise ValueError('Invalid Docker Desktop PE header')
            stream.seek(offset)
            if stream.read(4) != b'PE\0\0':
                raise ValueError('Invalid Docker Desktop PE header')
        stream.seek(0)
        entry = {'name': name, **fingerprint(stream)}
    if entry['sha256'] != sha256.lower():
        raise ValueError('Windows vendor package differs from the approved SHA-256: ' + name)
    return entry


def _document(directory, version, edition, *, wsl_sha256, hermes_sha256, docker_sha256=None, rancher_sha256=None,
              terminal_sources=None, windows_terminal_manifest=None):
    from tools.verify_release import check_windows_receipt, inspect_hermes_archive, release_file

    if version != __version__ or edition not in ('community', 'internal'):
        raise ValueError('Windows offline kit must match the checkout version and selected release edition')
    if not SHA256.fullmatch(hermes_sha256 or ''):
        raise ValueError('Provide the approved SHA-256 for the Hermes image')
    if bool(docker_sha256) == bool(rancher_sha256):
        raise ValueError('Provide the approved SHA-256 for exactly one Windows container installer')
    runtime = 'rancher' if rancher_sha256 else 'docker'
    names = offline_names(version)
    setup = release_file(regular_file(directory / names['setup']))
    receipt = regular_file(directory / names['receipt'], 2 * 1024 ** 2)
    report = check_windows_receipt(receipt, version, setup['sha256'], edition,
                                   terminal_sources=terminal_sources, windows_terminal_manifest=windows_terminal_manifest)
    if report.get('profile') != 'complete' or report.get('platform') != PLATFORM:
        raise ValueError('Windows offline requires the installed-file receipt of the x64 complete setup')
    host_digest = report.get('web_host_sha256')
    if not isinstance(host_digest, str) or not re.fullmatch(r'[0-9a-f]{64}', host_digest):
        raise ValueError('Windows installed-file receipt lacks the verified decklab.exe digest')
    importer = hashlib.sha256((ROOT / HERMES_IMPORTER).read_bytes()).hexdigest()
    sources = report.get('application_source_files')
    if (type(report.get('installed_source_rows_schema')) is not int
            or report['installed_source_rows_schema'] != INSTALLED_SOURCE_ROWS_SCHEMA
            or not isinstance(sources, dict) or sources.get(HERMES_IMPORTER) != importer):
        raise ValueError('Windows installed-file receipt lacks the matching frozen Hermes importer')
    _, workers = image_inputs()
    if report.get('hermes_worker_files') != {name: hashlib.sha256(contents).hexdigest()
                                              for name, contents in workers.items()}:
        raise ValueError('Windows installed-file receipt lacks the matching Hermes worker files')
    files = {
        'setup': setup,
        'receipt': release_file(receipt),
        runtime: inspect_vendor(directory / names[runtime], runtime, rancher_sha256 or docker_sha256),
        'wsl': inspect_vendor(directory / names['wsl'], 'wsl', wsl_sha256),
    }
    hermes = inspect_hermes_archive(directory / names['hermes'], version, hermes_sha256)
    files['hermes'] = {key: hermes[key] for key in ('name', 'size', 'sha256')}
    return {'schema': 1, 'version': version, 'edition': edition, 'platform': PLATFORM,
            'files': files, 'decklab_exe_sha256': host_digest, 'hermes_importer_sha256': importer,
            'hermes_image': hermes['image'], 'hermes_image_id': hermes['image_id']}


def installer_bytes(document):
    entries = '\n'.join(
        f"    {role} = @{{ Name = '{value['name']}'; Size = {value['size']}; Sha256 = '{value['sha256']}' }}"
        for role, value in sorted(document['files'].items())
    )
    launcher = INSTALLER.read_text(encoding='utf-8')
    return launcher.replace('# RELEASE_FILES', entries).replace('@DECKLAB_VERSION@', document['version']).replace(
        '@DECKLAB_EDITION@', document['edition']).replace('@DECKLAB_EXE_SHA256@', document['decklab_exe_sha256']).replace(
        '\n', '\r\n').encode('utf-8')


def _render(document):
    launch = installer_bytes(document)
    name = offline_names(document['version'])['launcher']
    result = {**document, 'files': {**document['files'], 'launcher': {
        'name': name, 'sha256': hashlib.sha256(launch).hexdigest(), 'size': len(launch)}}}
    manifest = (json.dumps(result, indent=2, sort_keys=True) + '\n').encode('utf-8')
    return result, manifest, launch


def inspect_windows_offline(directory, version, edition, **checks):
    directory = Path(directory)
    result, manifest, launch = _render(_document(directory, version, edition, **checks))
    names = offline_names(version)
    if regular_file(directory / names['manifest'], 128 * 1024).read_bytes() != manifest:
        raise ValueError('Windows offline manifest differs from the verified asset receipts')
    if regular_file(directory / names['launcher'], 128 * 1024).read_bytes() != launch:
        raise ValueError('Windows offline launcher differs from the verified asset receipts')
    return result


def build_windows_offline(directory, version, edition, **checks):
    directory = Path(directory)
    result, manifest, launch = _render(_document(directory, version, edition, **checks))
    names = offline_names(version)
    with TemporaryDirectory(prefix='.decklab-windows-offline-', dir=directory) as temporary:
        for role, content in (('launcher', launch), ('manifest', manifest)):
            Path(temporary, names[role]).write_bytes(content)
        for role in ('launcher', 'manifest'):
            Path(temporary, names[role]).replace(directory / names[role])
    return result


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', type=Path, help='local staging with complete setup, exact receipt, Hermes and vendor prerequisites')
    parser.add_argument('--version', required=True)
    parser.add_argument('--edition', choices=('community', 'internal'), required=True)
    engine = parser.add_mutually_exclusive_group(required=True)
    engine.add_argument('--docker-sha256', help='official or organization-approved Docker Desktop SHA-256')
    engine.add_argument('--rancher-sha256', help='official or organization-approved Rancher Desktop x64 MSI SHA-256')
    parser.add_argument('--wsl-sha256', required=True, help='official or organization-approved standalone x64 WSL MSI SHA-256')
    parser.add_argument('--hermes-sha256', required=True, help='approved SHA-256 of the shared Hermes archive')
    args = parser.parse_args()
    try:
        result = build_windows_offline(args.directory, args.version, args.edition, docker_sha256=args.docker_sha256,
                                       rancher_sha256=args.rancher_sha256,
                                       wsl_sha256=args.wsl_sha256, hermes_sha256=args.hermes_sha256)
    except (ValueError, OSError, KeyError, subprocess.SubprocessError) as error:
        parser.exit(1, f'Windows offline build failed: {error}\n')
    print(json.dumps(result, indent=2, sort_keys=True))
