"""Build the DeckLab HTTP MCP gateway and collect notices for its linked modules."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile


SOURCE = Path(__file__).resolve().parents[1] / 'native/mcp-gateway'
TARGETS = {'linux-amd64': 62, 'linux-arm64': 183, 'linux-riscv64': 243, 'windows-amd64': 0x8664}


VISUAL_STATIC = SOURCE.parents[1] / 'packaging/visual-static-linux-amd64.json'


def ubuntu_visual_inputs():
    libraries = json.loads(VISUAL_STATIC.read_text(encoding='utf-8'))
    for name, row in libraries.items():
        package = row['package'] + ':amd64'
        version = subprocess.check_output(['dpkg-query', '-W', '-f=${source:Version}', package],
                                          text=True).strip()
        if version != row['version']:
            raise ValueError(f'{package} version differs from the reviewed Ubuntu 22.04 build input')
        for filename, digest in row['files'].items():
            if sha256(filename) != digest:
                raise ValueError(f'Static {name} build input differs from inventory: {filename}')
    return libraries


def verify_binary(path, platform):
    with Path(path).open('rb') as stream:
        header = stream.read(64)
        if platform.startswith('linux-'):
            if header[:6] == b'\x7fELF\x02\x01' and int.from_bytes(header[18:20], 'little') == TARGETS[platform]:
                return
        elif len(header) == 64 and header[:2] == b'MZ':
            stream.seek(struct.unpack_from('<I', header, 60)[0])
            if stream.read(6) == b'PE\0\0' + struct.pack('<H', TARGETS[platform]):
                return
    raise ValueError('MCP gateway architecture mismatch: ' + platform)


def sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def verify_gateway(executable, platform, notices):
    verify_binary(executable, platform)
    if platform.startswith('linux-') and not Path(executable).stat().st_mode & 0o111:
        raise ValueError('MCP gateway is not executable')
    directory = Path(notices)
    manifest = json.loads((directory / 'inventory.json').read_text(encoding='utf-8'))
    if (manifest.get('platform') != platform or manifest.get('sha256') != sha256(executable)
            or not manifest.get('go_version') or not isinstance(manifest.get('modules'), dict)
            or not manifest['modules']):
        raise ValueError('MCP gateway build inventory differs from executable')
    actual = {p.relative_to(directory).as_posix(): sha256(p) for p in directory.rglob('*')
              if p.is_file() and p != directory / 'inventory.json'}
    if not actual or manifest.get('notices') != actual:
        raise ValueError('MCP gateway notices differ from inventory')
    native = manifest.get('native_libraries', {})
    if native and (platform != 'linux-amd64' or native != json.loads(VISUAL_STATIC.read_text(encoding='utf-8'))):
        raise ValueError('Unexpected native libraries in gateway inventory')
    if native:
        with Path(executable).open('rb') as binary:
            header = binary.read(64)
            start = struct.unpack_from('<Q', header, 32)[0]
            size, count = struct.unpack_from('<HH', header, 54)
            if size < 4 or count == 0:
                raise ValueError('Invalid static gateway ELF headers')
            for index in range(count):
                binary.seek(start + index * size)
                if struct.unpack('<I', binary.read(4))[0] in (2, 3):
                    raise ValueError('Ubuntu gateway unexpectedly needs a dynamic loader')
        for name, row in native.items():
            for notice in row['notices']:
                if actual.get(name + '/' + Path(notice).name) != row['files'][notice]:
                    raise ValueError('Native gateway license differs from the reviewed input: ' + notice)
    for module in ['Go', *manifest['modules'], *native]:
        if not any(Path(name).parent.as_posix() == module for name in actual):
            raise ValueError('MCP gateway missing module license: ' + module)
    return manifest


def build(platform, output, notices=None, *, ubuntu=False):
    if platform not in TARGETS:
        raise ValueError('unsupported gateway platform: ' + platform)
    output = Path(output).resolve()
    output.parent.mkdir(parents=True, exist_ok=True)
    notices = Path(notices) if notices else output.parent / 'third-party/mcp-gateway'
    goos, arch = platform.split('-')
    env = {**os.environ, 'GOOS': goos, 'GOARCH': arch, 'CGO_ENABLED': '0', 'GOWORK': 'off'}
    def go(*args, capture=False):
        return subprocess.run(['go', *args], cwd=SOURCE, env=env, check=True,
                              text=True, stdout=subprocess.PIPE if capture else None).stdout
    with tempfile.TemporaryDirectory(dir=output.parent) as staging:
        temporary = Path(staging)
        exe = temporary / output.name
        native = ubuntu_visual_inputs() if ubuntu and platform == 'linux-amd64' else {}
        tags = []
        ldflags = '-s -w'
        if native:
            include = temporary / 'include'
            include.mkdir()
            shutil.copyfile('/usr/include/libdeflate.h', include / 'libdeflate.h')
            env.update(CC='/usr/bin/x86_64-linux-musl-gcc', REALGCC='/usr/bin/x86_64-linux-gnu-gcc-11', CGO_ENABLED='1',
                       CGO_CFLAGS='-I' + str(include), CGO_LDFLAGS='/usr/lib/x86_64-linux-gnu/libdeflate.a')
            tags = ['-tags', 'decklab_deflate,netgo,osusergo']
            ldflags += ' -linkmode=external -extldflags=-static'
        go('build', *tags, '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=' + ldflags, '-o', str(exe), '.')
        verify_binary(exe, platform)
        licenses = temporary / 'notices'
        goroot = Path(go('env', 'GOROOT', capture=True).strip())
        module_paths = {}
        modules = {}
        template = '{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}'
        for line in go('list', *tags, '-mod=readonly', '-deps', '-f', template, '.', capture=True).splitlines():
            if line:
                name, version, directory = line.split('\t')
                module_paths[name] = Path(directory)
                modules[name] = version
        files = {}
        for name, source in {'Go': goroot, **module_paths}.items():
            candidates = [p for p in source.iterdir() if p.is_file() and
                          p.name.upper().split('.')[0] in ('LICENSE', 'COPYING', 'NOTICE', 'PATENTS')]
            if not candidates:
                raise ValueError('no redistributable notice found for gateway module ' + name)
            for p in candidates:
                destination = licenses / name / p.name
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(p, destination)
                files[destination.relative_to(licenses).as_posix()] = sha256(destination)
        for name, row in native.items():
            for notice in row['notices']:
                dest = licenses / name / Path(notice).name
                dest.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(notice, dest)
                files[dest.relative_to(licenses).as_posix()] = sha256(dest)
        manifest = {'native_libraries': native, 'platform': platform, 'sha256': sha256(exe), 'modules': modules, 'notices': files,
                    'go_version': go('env', 'GOVERSION', capture=True).strip()}
        (licenses / 'inventory.json').write_text(json.dumps(manifest, sort_keys=True, indent=2) + '\n',
                                                encoding='utf-8')
        verify_gateway(exe, platform, licenses)
        if notices.exists():
            if not (notices / 'inventory.json').is_file():
                raise ValueError('refusing to replace a directory without gateway inventory')
            shutil.rmtree(notices)
        notices.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(licenses, notices)
        exe.replace(output)
    return output


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--platform', choices=sorted(TARGETS), required=True)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--notices', type=Path)
    options = parser.parse_args()
    print(build(options.platform, options.output, options.notices))
