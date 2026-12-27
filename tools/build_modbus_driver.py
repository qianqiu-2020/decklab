"""Build and verify optional native board control driver archives."""
import argparse
from dataclasses import dataclass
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
from tools.release_inputs.version import __version__
from tools.release_inputs.updates import component_name
from tools.build_native_gateway import SOURCE, verify_binary


RELEASE_PLATFORMS = ('linux-amd64', 'windows-amd64')
PLATFORMS = (*RELEASE_PLATFORMS, 'darwin-arm64')
COMMON_FILES = ('README.md', 'LICENSE', 'NOTICE', 'licenses/Go-LICENSE', 'licenses/golang-x-sys-LICENSE')


@dataclass(frozen=True)
class Driver:
    command: str
    id: str
    label: str
    controller: str
    actions: tuple[str, ...]


MODBUS = Driver('modbus-driver', 'modbus-relay', 'Modbus', 'relay-a', ('reset',))
ESPHOME = Driver('esphome-board-driver', 'esphome-board', 'ESPHome board', 'board-controller-a', ('reset',))
DRIVERS = {driver.command: driver for driver in (MODBUS, ESPHOME)}


def archive_name(platform, version, *, driver=MODBUS):
    if platform not in PLATFORMS:
        raise ValueError(f'Unsupported {driver.label} driver platform')
    if platform == 'darwin-arm64':
        return f'decklab-{driver.command}-{version}-{platform}.tar.gz'
    return component_name(platform.split('-')[0] + '-' + driver.command, version)


def executable_name(platform, *, driver=MODBUS):
    filename = 'decklab-' + driver.command
    return filename + '.exe' if platform == 'windows-amd64' else filename


def manifest(platform, *, driver=MODBUS):
    system, _ = platform.split('-')
    filename = executable_name(platform, driver=driver)
    executable = (rf'C:\DeckLabDrivers\{filename}' if system == 'windows'
                  else '/opt/decklab-driver/' + filename)
    return {'protocol': 1, 'id': driver.id, 'platforms': [system], 'actions': list(driver.actions),
            'argv': [executable, '--controller', driver.controller]}


def write_archive(path, platform, files, *, driver=MODBUS):
    binary = executable_name(platform, driver=driver)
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


def verify_archive(path, platform, *, driver=MODBUS):
    binary = executable_name(platform, driver=driver)
    expected = [*COMMON_FILES, 'manifest.example.json', binary]
    if platform == 'windows-amd64':
        with zipfile.ZipFile(path) as archive:
            members = archive.infolist()
            if (sorted(archive.namelist()) != sorted(expected)
                    or any(member.is_dir() or (member.external_attr >> 28) != 8
                           or not 0 < member.file_size <= 4 * 1024 * 1024 for member in members)):
                raise ValueError(f'invalid {driver.label} ZIP contents')
            data = archive.read(binary)
            example = archive.read('manifest.example.json')
    else:
        with tarfile.open(path, 'r:gz') as archive:
            members = archive.getmembers()
            if (sorted(archive.getnames()) != sorted(expected)
                    or any(not member.isfile() or not 0 < member.size <= 4 * 1024 * 1024
                           for member in members)
                    or archive.getmember(binary).mode != 0o755):
                raise ValueError(f'invalid {driver.label} tar archive contents')
            data = archive.extractfile(binary).read()
            example = archive.extractfile('manifest.example.json').read()
    if json.loads(example) != manifest(platform, driver=driver):
        raise ValueError(f'{driver.label} example manifest differs from this release')
    with tempfile.TemporaryDirectory() as folder:
        executable = Path(folder) / binary
        executable.write_bytes(data)
        try:
            verify_binary(executable, platform)
        except ValueError as error:
            raise ValueError(f'{driver.label} driver architecture mismatch: {platform}') from error


def build(output, *, driver=MODBUS, platforms=RELEASE_PLATFORMS):
    if not platforms or any(platform not in PLATFORMS for platform in platforms):
        raise ValueError('Unsupported board driver platform')
    output.mkdir(parents=True, exist_ok=True)
    go_root = Path(subprocess.check_output(['go', 'env', 'GOROOT'], cwd=SOURCE, text=True).strip())
    sys_module = json.loads(subprocess.check_output(
        ['go', 'mod', 'download', '-json', 'golang.org/x/sys'], cwd=SOURCE, text=True))
    guide = ROOT / 'packaging' / driver.command / 'README.md'
    common = {'README.md': guide.read_bytes(), 'LICENSE': (ROOT / 'LICENSE').read_bytes(),
              'NOTICE': (ROOT / 'NOTICE').read_bytes(), 'licenses/Go-LICENSE': (go_root / 'LICENSE').read_bytes(),
              'licenses/golang-x-sys-LICENSE': (Path(sys_module['Dir']) / 'LICENSE').read_bytes()}
    with tempfile.TemporaryDirectory(dir=output) as folder:
        for platform in platforms:
            system, architecture = platform.split('-')
            filename = executable_name(platform, driver=driver)
            executable = Path(folder).resolve() / filename
            subprocess.run(['go', 'build', '-trimpath', '-buildvcs=false', '-ldflags=-s -w',
                            '-o', str(executable), './cmd/' + driver.command], cwd=SOURCE, check=True,
                           env=dict(os.environ, GOOS=system, GOARCH=architecture, CGO_ENABLED='0'))
            name = archive_name(platform, __version__, driver=driver)
            archive = executable.with_name(name)
            example = json.dumps(manifest(platform, driver=driver), indent=2).encode() + b'\n'
            files = {**common, 'manifest.example.json': example,
                     filename: executable.read_bytes()}
            write_archive(archive, platform, files, driver=driver)
            verify_archive(archive, platform, driver=driver)
            archive.replace(output / name)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, default=Path('dist'))
    parser.add_argument('--driver', choices=DRIVERS, default=MODBUS.command)
    parser.add_argument('--platform', choices=PLATFORMS, help='build a single platform')
    args = parser.parse_args()
    build(args.output, driver=DRIVERS[args.driver], platforms=(args.platform,) if args.platform else RELEASE_PLATFORMS)
