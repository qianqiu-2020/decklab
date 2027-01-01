"""Build and stage the Cargo-locked PraisonAI graphical case runner."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.build_native_gateway import sha256, verify_binary


ROOT = Path(__file__).resolve().parents[1]
SOURCE = ROOT / 'native/visual-runner'
RUST = '1.94.1'
TARGETS = {'linux-amd64': 'x86_64-unknown-linux-gnu', 'linux-arm64': 'aarch64-unknown-linux-gnu',
           'linux-riscv64': 'riscv64gc-unknown-linux-gnu', 'windows-amd64': 'x86_64-pc-windows-msvc',
           'darwin-arm64': 'aarch64-apple-darwin'}
NOTICES = 'third-party/visual-runner'
# The two published PraisonAI crates omit their upstream license file.
PRAISON_LICENSE = ROOT / 'packaging/third-party/praisonai-0.2.0/LICENSE'
PRAISON_LICENSE_SHA256 = '92abc5cac5659c5c583aed07c427b61e5999989b5d98d18ec56451913f53b167'
BUILD_SOURCES = ('Cargo.toml', 'Cargo.lock', 'src/main.rs', '.cargo/config.toml')
LICENSE_ARCHIVE = 'licenses.zip'


def binary_name(platform):
    return 'decklab-visual-runner' + ('.exe' if platform == 'windows-amd64' else '')


def source_digests():
    return {name: sha256(SOURCE / name) for name in BUILD_SOURCES}


def build(platform, destination, *, target=None):
    target = target or TARGETS[platform]
    target_dir = Path(os.environ.get('CARGO_TARGET_DIR', ROOT / 'build/visual-runner')).resolve()
    command = ['cargo', '+' + RUST]
    if sys.platform in ('darwin', 'linux') and not shutil.which('rustup'):
        # A standalone, pinned toolchain can be installed into a disposable
        # build directory. The +version syntax is specific to rustup.
        for program in ('cargo', 'rustc'):
            version = subprocess.check_output([program, '--version'], text=True).split()
            if version[:2] != [program, RUST]:
                raise ValueError(f'Expected {program} {RUST}')
        command = ['cargo']

    env = {**os.environ, 'CARGO_TARGET_DIR': str(target_dir)}
    if platform == 'darwin-arm64' and not (env.get('RUSTFLAGS') or env.get('CARGO_ENCODED_RUSTFLAGS')):
        # Avoid embedding the builder's user name or disposable package paths
        # in panic locations. Cargo may expand a /tmp symlink on macOS.
        home = Path(env.get('CARGO_HOME') or Path.home() / '.cargo').absolute()
        remaps = {home: '/cargo', home.resolve(): '/cargo', SOURCE: '/visual-runner', target_dir: '/target'}
        env['CARGO_ENCODED_RUSTFLAGS'] = '\x1f'.join(
            f'--remap-path-prefix={directory}={name}' for directory, name in remaps.items())

    def cargo(action, *args, capture=False):
        return subprocess.run([*command, action, '--locked', *args], cwd=SOURCE, check=True,
                              env=env,
                              capture_output=capture, text=True).stdout

    if platform == 'darwin-arm64':
        # The Apple linker can hash object paths into LC_UUID even when
        # rustc strips debug symbols afterwards. Discard those paths at
        # link time too, keeping a stable UUID and valid ad-hoc signature.
        cargo('rustc', '--release', '--target', target, '--', '-C', 'link-arg=-Wl,-S')
    else:
        cargo('build', '--release', '--target', target)
    source = target_dir / target / 'release' / binary_name(platform)
    verify_binary(source, platform)
    destination.mkdir(parents=True, exist_ok=True)
    shutil.copy2(source, destination / source.name)
    notices = destination / NOTICES
    notices.mkdir(parents=True, exist_ok=True)
    metadata = json.loads(cargo('metadata', '--format-version', '1', '--filter-platform', target, capture=True))
    packages = {row['id']: row for row in metadata['packages']}
    inventory = {}
    license_files = {}
    for node in metadata['resolve']['nodes']:
        row = packages[node['id']]
        if row['source'] is None:
            continue
        name = row['name'] + '-' + row['version']
        crate = Path(row['manifest_path']).parent
        files = [path for path in crate.iterdir()
                 if path.is_file() and path.name.lower().startswith(('licen', 'copying', 'copyright', 'notice', 'unlicense'))]
        if row['license_file']:
            license_file = crate / row['license_file']
            if license_file not in files:
                files.append(license_file)
        if name in ('praisonai-0.2.0', 'praisonai-derive-0.2.0'):
            if sha256(PRAISON_LICENSE) != PRAISON_LICENSE_SHA256:
                raise ValueError('PraisonAI upstream license differs from the reviewed copy')
            files.append(PRAISON_LICENSE)
        inventory[name] = {'license': row['license'], 'repository': row['repository'],
                           'files': {path.name: sha256(path) for path in files}}
        for path in files:
            license_files[name + '/' + path.name] = path
    archive_path = notices / LICENSE_ARCHIVE
    with zipfile.ZipFile(archive_path, 'w') as archive:
        for name, path in sorted(license_files.items()):
            archive.writestr(zipfile.ZipInfo(name), path.read_bytes(), zipfile.ZIP_DEFLATED, compresslevel=9)
    manifest = {'schema': 1, 'engine': 'praisonai-rust', 'platform': platform, 'rust': RUST,
                'target': target, 'binary_sha256': sha256(destination / source.name),
                'licenses_sha256': sha256(archive_path),
                'sources': source_digests(),
                'dependencies': inventory}
    (notices / 'source.json').write_text(json.dumps(manifest, ensure_ascii=True, indent=2, sort_keys=True) + '\n',
                                      encoding='ascii')
    return verify(destination, platform)


def verify(directory, platform, *, expected_sources=None):
    directory = Path(directory)
    binary = directory / binary_name(platform)
    notices = directory / NOTICES
    verify_binary(binary, platform)
    if not os.access(binary, os.X_OK) or binary.is_symlink():
        raise ValueError('Graphical case runner is not executable')
    if platform == 'windows-amd64':
        imports = binary.read_bytes().lower()
        if any(name in imports for name in (b'vcruntime140.dll\0', b'vcruntime140_1.dll\0')):
            raise ValueError('Windows graphical case runner needs the Microsoft C runtime linked statically')
    data = json.loads((notices / 'source.json').read_text(encoding='ascii'))
    if (platform == 'darwin-arm64' and (data.get('target') != TARGETS[platform] or data.get('rust') != RUST)):
        raise ValueError('Apple silicon graphical runner requires the pinned Rust target and version')
    if (data['schema'] != 1 or data['engine'] != 'praisonai-rust' or data['platform'] != platform
            or data['binary_sha256'] != sha256(binary)
            or data['sources'] != (source_digests() if expected_sources is None else expected_sources)
            or not data['dependencies'].get('praisonai-0.2.0', {}).get('files')):
        raise ValueError('Graphical case runner does not match this checkout')
    archive_path = notices / LICENSE_ARCHIVE
    if sha256(archive_path) != data['licenses_sha256']:
        raise ValueError('Graphical case runner license archive differs from the inventory')
    expected = {name + '/' + filename: digest for name, row in data['dependencies'].items()
                for filename, digest in row['files'].items()}
    with zipfile.ZipFile(archive_path) as archive:
        found = {row.filename: hashlib.sha256(archive.read(row)).hexdigest() for row in archive.infolist()}
        if found != expected or len(found) != len(archive.infolist()):
            raise ValueError('Graphical case runner notices differ from the inventory')
    return {'engine': data['engine'], 'sha256': data['binary_sha256'], 'bytes': binary.stat().st_size,
            'sources': data['sources']}


def stage(bundle, destination, platform):
    verify(bundle, platform)
    destination.mkdir(parents=True, exist_ok=True)
    name = binary_name(platform)
    shutil.copy2(bundle / name, destination / name)
    shutil.copytree(bundle / NOTICES, destination / NOTICES)
    return verify(destination, platform)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--platform', choices=TARGETS, required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--reuse', type=Path, help='stage a reviewed build of the current sources')
    args = parser.parse_args()
    destination = args.output.resolve()
    receipt = stage(args.reuse, destination, args.platform) if args.reuse else build(args.platform, destination)
    print(json.dumps(receipt))
