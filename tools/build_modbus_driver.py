"""Build and verify the optional native Modbus driver archives."""
import argparse
import gzip
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from decklab_core.version import __version__
from decklab_core.updates import component_name
from tools.build_native_gateway import SOURCE, verify_binary


PLATFORMS = ('linux-amd64', 'windows-amd64')
GUIDE = 'packaging/modbus-driver/README.md'
COMMON_FILES = ('README.md', 'LICENSE', 'NOTICE', 'licenses/Go-LICENSE', 'licenses/golang-x-sys-LICENSE')


def archive_name(platform, version):
    if platform not in PLATFORMS:
        raise ValueError('Unsupported Modbus driver platform')
    return component_name(platform.split('-')[0] + '-modbus-driver', version)


def executable_name(platform):
    return 'decklab-modbus-driver.exe' if platform == 'windows-amd64' else 'decklab-modbus-driver'


def manifest(platform):
    system, _ = platform.split('-')
    executable = (r'C:\DeckLabDrivers\decklab-modbus-driver.exe' if system == 'windows'
                  else '/opt/decklab-driver/decklab-modbus-driver')
    return {'protocol': 1, 'id': 'modbus-relay', 'platforms': [system], 'actions': ['reset'],
            'argv': [executable, '--controller', 'relay-a']}


def write_archive(path, platform, files):
    binary = executable_name(platform)
    if platform == 'windows-amd64':
        with zipfile.ZipFile(path, 'w', compression=zipfile.ZIP_DEFLATED) as archive:
            for name, data in files.items():
                member = zipfile.ZipInfo(name)
                member.create_system = 3
                member.external_attr = (0o100755 if name == binary else 0o100644) << 16
                archive.writestr(member, data, compress_type=zipfile.ZIP_DEFLATED)
        return
    with path.open('wb') as output, gzip.GzipFile(filename='', mode='wb', fileobj=output, mtime=0) as compressed:
        with tarfile.open(fileobj=compressed, mode='w') as archive:
            for name, data in files.items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                member.mode = 0o755 if name == binary else 0o644
                archive.addfile(member, io.BytesIO(data))


def verify_archive(path, platform):
    binary = executable_name(platform)
    expected = [*COMMON_FILES, 'manifest.example.json', binary]
    if platform == 'windows-amd64':
        with zipfile.ZipFile(path) as archive:
            members = archive.infolist()
            if (sorted(archive.namelist()) != sorted(expected)
                    or any(member.is_dir() or (member.external_attr >> 28) != 8
                           or not 0 < member.file_size <= 4 * 1024 * 1024 for member in members)):
                raise ValueError('invalid Modbus ZIP contents')
            data = archive.read(binary)
            example = archive.read('manifest.example.json')
    else:
        with tarfile.open(path, 'r:gz') as archive:
            members = archive.getmembers()
            if (sorted(archive.getnames()) != sorted(expected)
                    or any(not member.isfile() or not 0 < member.size <= 4 * 1024 * 1024
                           for member in members)
                    or archive.getmember(binary).mode != 0o755):
                raise ValueError('invalid Modbus tar archive contents')
            data = archive.extractfile(binary).read()
            example = archive.extractfile('manifest.example.json').read()
    if json.loads(example) != manifest(platform):
        raise ValueError('Modbus example manifest differs from this release')
    with tempfile.TemporaryDirectory() as folder:
        executable = Path(folder) / binary
        executable.write_bytes(data)
        try:
            verify_binary(executable, platform)
        except ValueError as error:
            raise ValueError(f'Modbus driver architecture mismatch: {platform}') from error


def build(output):
    output.mkdir(parents=True, exist_ok=True)
    go_root = Path(subprocess.check_output(['go', 'env', 'GOROOT'], cwd=SOURCE, text=True).strip())
    sys_module = json.loads(subprocess.check_output(
        ['go', 'mod', 'download', '-json', 'golang.org/x/sys'], cwd=SOURCE, text=True))
    common = {'README.md': (ROOT / GUIDE).read_bytes(), 'LICENSE': (ROOT / 'LICENSE').read_bytes(),
              'NOTICE': (ROOT / 'NOTICE').read_bytes(), 'licenses/Go-LICENSE': (go_root / 'LICENSE').read_bytes(),
              'licenses/golang-x-sys-LICENSE': (Path(sys_module['Dir']) / 'LICENSE').read_bytes()}
    with tempfile.TemporaryDirectory(dir=output) as folder:
        for platform in PLATFORMS:
            system, architecture = platform.split('-')
            filename = executable_name(platform)
            executable = Path(folder).resolve() / filename
            subprocess.run(['go', 'build', '-trimpath', '-buildvcs=false', '-ldflags=-s -w',
                            '-o', str(executable), './cmd/modbus-driver'], cwd=SOURCE, check=True,
                           env=dict(os.environ, GOOS=system, GOARCH=architecture, CGO_ENABLED='0'))
            name = archive_name(platform, __version__)
            archive = executable.with_name(name)
            files = {**common, 'manifest.example.json': (json.dumps(manifest(platform), indent=2) + '\n').encode(),
                     filename: executable.read_bytes()}
            write_archive(archive, platform, files)
            verify_archive(archive, platform)
            archive.replace(output / name)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, default=Path('dist'))
    build(parser.parse_args().output)
