"""Build the versioned notices archive for the vendored Markdown browser bundle."""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import sys
from tempfile import NamedTemporaryFile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.release_inputs.updates import version_key

VENDOR = ROOT / 'vendor' / 'markdown-it'
REQUIRED_NOTICES = {
    'entities/LICENSE', 'linkify-it/LICENSE', 'mdurl/LICENSE', 'mdurl/NODE-PARSER-LICENSE.txt',
    'punycode.js/LICENSE-MIT.txt', 'uc.micro/LICENSE.txt',
}


def checked_bytes(path, expected):
    data = path.read_bytes()
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError('Third-party source digest differs: ' + str(path))
    return data


def archive_bytes(vendor):
    members = {name: (vendor / name).read_bytes() for name in ('LICENSE', 'source.json', 'notices/inventory.json')}
    source = json.loads(members['source.json'])
    inventory = json.loads(members['notices/inventory.json'])
    bundle = inventory['browser_bundle']
    if (source['project'] != bundle['package'] or
            any(source[key] != bundle[key] for key in ('version', 'tarball', 'integrity'))):
        raise ValueError('Markdown browser bundle and source metadata differ')
    checked_bytes(vendor / 'markdown-it.min.js', bundle['sha256_browser_js'])
    digests = {}
    for package, info in inventory['embedded'].items():
        for name, digest in info['notices_sha256'].items():
            digests[f'{package}/{name}'] = digest
        for name, notice in info.get('source_notices', {}).items():
            digests[f'{package}/{name}'] = notice['sha256']
    if digests.keys() != REQUIRED_NOTICES:
        raise ValueError('Incomplete or unexpected Markdown bundle notice inventory')
    notices = vendor / 'notices'
    files = {path.relative_to(notices).as_posix() for path in notices.rglob('*') if path.is_file()}
    if files != REQUIRED_NOTICES | {'inventory.json'}:
        raise ValueError('Vendored Markdown notice files differ from the reviewed inventory')
    for name, digest in digests.items():
        path = 'notices/' + name
        members[path] = checked_bytes(vendor / path, digest)

    output = io.BytesIO()
    with zipfile.ZipFile(output, 'w') as archive:
        for path, content in sorted(members.items()):
            # Fixed timestamp, Unix file mode and stored bytes give identical output across hosts.
            entry = zipfile.ZipInfo('markdown-it/' + path)
            entry.create_system = 3
            entry.external_attr = 0o100644 << 16
            archive.writestr(entry, content)
    return output.getvalue()


def markdown_receipt(vendor):
    archive = archive_bytes(vendor)
    return {'markdown_bundle_sha256': hashlib.sha256((vendor / 'markdown-it.min.js').read_bytes()).hexdigest(),
            'markdown_notices_sha256': hashlib.sha256(archive).hexdigest()}


def verify_installed_markdown(resources):
    vendor = resources / 'vendor' / 'markdown-it'
    if vendor.parent.is_symlink() or vendor.is_symlink() or any(path.is_symlink() for path in vendor.rglob('*')):
        raise ValueError('Installed Markdown browser bundle or notices contain a symbolic link')
    installed = markdown_receipt(vendor)
    if installed != markdown_receipt(VENDOR):
        raise ValueError('Installed Markdown browser bundle or notices differ from the release checkout')
    return installed


def build(version, output_dir, vendor=VENDOR):
    version_key(version)
    output = output_dir / f'decklab-{version}-third-party-notices.zip'
    data = archive_bytes(vendor)
    if output.exists():
        if output.read_bytes() != data:
            raise ValueError('Existing notices ZIP differs from the verified vendor inputs: ' + output.name)
        return output
    output_dir.mkdir(parents=True, exist_ok=True)
    tmp = None
    try:
        with NamedTemporaryFile(dir=output_dir, delete=False) as stream:
            tmp = Path(stream.name)
            stream.write(data)
        tmp.chmod(0o644)
        os.replace(tmp, output)
    finally:
        if tmp is not None:
            tmp.unlink(missing_ok=True)
    return output


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--version', required=True)
    parser.add_argument('--output-dir', type=Path, default=ROOT / 'dist')
    args = parser.parse_args()
    print(build(args.version, args.output_dir))
