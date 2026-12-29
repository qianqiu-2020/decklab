"""Build the DeckLab HTTP MCP gateway and collect notices for its linked modules."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import tempfile


SOURCE = Path(__file__).resolve().parents[1] / 'native/mcp-gateway'
TARGETS = {'linux-amd64': 62, 'linux-arm64': 183, 'linux-riscv64': 243, 'windows-amd64': 0x8664,
           'darwin-arm64': 0x0100000C}
GATEWAY_SOURCE_SCHEMA = 1
PACKAGE_STATION_REGISTRY = True
REGISTRY_TAG = 'decklab_registry_slice'
REGISTRY_MODULE_FILES = ('registry-slice.mod', 'registry-slice.sum')
REGISTRY_SQLITE = 'modernc.org/sqlite'
WINDOWS_TRAY = 'decklab-tray.exe'


VISUAL_STATIC = SOURCE.parents[1] / 'packaging/visual-static-linux-amd64.json'


def ubuntu_visual_inputs():
    libraries = json.loads(VISUAL_STATIC.read_text(encoding='utf-8'))
    for name, row in libraries.items():
        package = row['package'] + ':amd64'
        version = subprocess.check_output(['dpkg-query', '-W', '-f=${source:Version}', package],
                                          text=True).strip()
        if version != row['version']:
            raise ValueError(f"{package} version {version} differs from the reviewed Ubuntu 22.04 "
                             f"build input {row['version']} in {VISUAL_STATIC.name}")
        for filename, digest in row['files'].items():
            if sha256(filename) != digest:
                raise ValueError(f'Static {name} build input differs from inventory: {filename}')
    return libraries


def macho_header(header, platform, filetype):
    """Check a thin little-endian 64-bit Mach-O component."""
    return (len(header) == 64 and platform.startswith('darwin-') and platform in TARGETS
            and struct.unpack_from('<II4xI', header) == (0xFEEDFACF, TARGETS[platform], filetype))


def verify_binary(path, platform):
    with Path(path).open('rb') as stream:
        header = stream.read(64)
        if platform.startswith('linux-'):
            if header[:6] == b'\x7fELF\x02\x01' and int.from_bytes(header[18:20], 'little') == TARGETS[platform]:
                return
        elif platform.startswith('darwin-'):
            if macho_header(header, platform, 2):  # MH_EXECUTE
                return
        elif len(header) == 64 and header[:2] == b'MZ':
            stream.seek(struct.unpack_from('<I', header, 60)[0])
            if stream.read(6) == b'PE\0\0' + struct.pack('<H', TARGETS[platform]):
                return
    raise ValueError('MCP gateway architecture mismatch: ' + platform)


def sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def source_digest(files):
    data = json.dumps(files, sort_keys=True, separators=(',', ':')).encode('ascii')
    return hashlib.sha256(data).hexdigest()


def collector_go_inputs(go, build_args, invocation, station_registry):
    """Record the Go settings and modules that can change the collector commands."""
    template = '{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{if .Replace}}replaced{{end}}{{end}}{{end}}'
    modules = {}
    roots = ['./internal/stationentry']
    if station_registry:
        roots.append('./internal/stationcore')
    for line in go('list', *build_args, '-buildvcs=false', '-deps', '-f', template, *roots,
                   capture=True).splitlines():
        if not line:
            continue
        path, version, replacement = line.split('\t')
        if replacement or not version:
            raise ValueError('Unpinned native collector module: ' + path)
        modules[path] = version
    sumfile = SOURCE / (REGISTRY_MODULE_FILES[1] if station_registry else 'go.sum')
    checksums = {}
    for line in sumfile.read_text(encoding='utf-8').splitlines():
        name, version, checksum = line.split()
        if name in modules and version.removesuffix('/go.mod') == modules[name]:
            checksums[name + ' ' + version] = checksum
    if any(name + ' ' + version not in checksums for name, version in modules.items()):
        raise ValueError('Native collector module is missing from ' + sumfile.name)
    arguments = list(invocation)
    if arguments and arguments[0] == '-tags':
        # This tag selects only the Web Agent's image compression routine.
        tags = [tag for tag in arguments[1].split(',') if tag != 'decklab_deflate']
        arguments[:2] = ['-tags', ','.join(tags)] if tags else []
    environment = json.loads(go('env', '-json', 'GOOS', 'GOARCH', 'GOVERSION', 'CGO_ENABLED',
                                'GOAMD64', 'GOARM64', 'GORISCV64', 'GOEXPERIMENT', capture=True))
    return {'arguments': arguments, 'environment': environment, 'modules': modules, 'checksums': checksums}


def gateway_embedded_input(root, path):
    """Keep the development watcher and build receipts aware of go:embed inputs."""
    return (path.relative_to(root).as_posix() in ('internal/desktopentry/open.js',
                                                 'internal/stationflash/import.sha256',
                                                 'internal/stationcore/ssh_key_edit.sh',
                                                 'internal/stationweb/login.html',
                                                 'internal/stationweb/firewall/Get-decklab-LANFirewall.ps1')
            or path.parent.name == 'stationdesktop' and path.name.endswith('_target.py'))


def gateway_source_inputs(project=None, *, station_registry=False):
    """Fingerprint the station and MCP Go inputs, independent of checkout EOLs."""
    root = SOURCE if project is None else project / 'native/mcp-gateway'
    recipe = Path(__file__) if project is None else project / 'tools/build_native_gateway.py'
    static = VISUAL_STATIC if project is None else project / 'packaging/visual-static-linux-amd64.json'
    module_files = ('go.mod', 'go.sum') + (REGISTRY_MODULE_FILES if station_registry else ())
    paths = {f'native/mcp-gateway/{name}': root / name for name in module_files}
    for path in root.rglob('*'):
        if (gateway_embedded_input(root, path)
                or path.suffix in ('.go', '.c', '.cc', '.cpp', '.h', '.s', '.S', '.syso') and not path.name.endswith('_test.go')):
            paths[f'native/mcp-gateway/{path.relative_to(root).as_posix()}'] = path
    paths.update({'tools/build_native_gateway.py': recipe, 'packaging/visual-static-linux-amd64.json': static})
    files = {}
    for name, path in sorted(paths.items()):
        if not path.is_file() or path.is_symlink():
            raise ValueError('Native gateway source input is missing or is a symbolic link: ' + name)
        data = path.read_bytes()
        if path.suffix != '.syso':
            data = data.replace(b'\r\n', b'\n')
        files[name] = hashlib.sha256(data).hexdigest()
    return {'schema': GATEWAY_SOURCE_SCHEMA, 'sha256': source_digest(files), 'files': files}


def verify_registry_build(executable, platform, go_version, modules, *, windows_tray=False):
    if not shutil.which('go'):
        raise ValueError('Verifying the station registry gateway needs the Go toolchain on PATH (go version -m)')
    command = ['go', 'version', '-m', '-json', str(Path(executable).resolve())]
    build = json.loads(subprocess.check_output(command, cwd=SOURCE, env={**os.environ, 'GOWORK': 'off'}, text=True))
    settings = {row['Key']: row['Value'] for row in build['Settings']}
    dependencies = build.get('Deps', [])
    linked = {row['Path']: row['Version'] for row in dependencies}
    goos, arch = platform.split('-')
    tags = settings.get('-tags', '').split(',')
    if (build['GoVersion'] != go_version or settings.get('GOOS') != goos or settings.get('GOARCH') != arch
            or REGISTRY_TAG not in tags or any(row.get('Replace') for row in dependencies)):
        raise ValueError('Station registry gateway build settings or linked modules differ from inventory')
    if windows_tray:
        # The GUI launcher must only use dependencies covered by the host's notices.
        if (build['Path'] != 'decklab/mcp-gateway/cmd/decklab-tray'
                or not linked.items() <= modules.items() or settings.get('CGO_ENABLED') != '0'):
            raise ValueError('Unexpected Windows tray launcher build or dependencies')
    elif REGISTRY_SQLITE not in linked or linked != modules:
        raise ValueError('Station registry gateway build settings or linked modules differ from inventory')


def verify_windows_tray(path, manifest):
    if not path.is_file() or path.is_symlink() or manifest.get('tray_sha256') != sha256(path):
        raise ValueError('Windows tray launcher missing or different from inventory')
    verify_binary(path, 'windows-amd64')
    with path.open('rb') as stream:
        stream.seek(60)
        pe = struct.unpack('<I', stream.read(4))[0]
        # PE signature and COFF header (24 bytes), then OptionalHeader.Subsystem.
        stream.seek(pe + 24 + 68)
        if stream.read(2) != b'\x02\x00':
            raise ValueError('Windows tray launcher must use the Windows GUI subsystem')
    verify_registry_build(path, 'windows-amd64', manifest['go_version'], manifest['modules'], windows_tray=True)


def verify_gateway(executable, platform, notices, *, require_current_source=False, station_registry=False):
    verify_binary(executable, platform)
    if platform.startswith(('linux-', 'darwin-')) and not Path(executable).stat().st_mode & 0o111:
        raise ValueError('MCP gateway is not executable')
    directory = Path(notices)
    manifest = json.loads((directory / 'inventory.json').read_text(encoding='utf-8'))
    if (manifest.get('platform') != platform or manifest.get('sha256') != sha256(executable)
            or not manifest.get('go_version') or not isinstance(manifest.get('modules'), dict)
            or not manifest['modules']):
        raise ValueError('MCP gateway build inventory differs from executable')
    if manifest.get('station_registry', False) is not station_registry:
        raise ValueError('Native gateway build mode differs from inventory')
    actual = {p.relative_to(directory).as_posix(): sha256(p) for p in directory.rglob('*')
              if p.is_file() and p != directory / 'inventory.json'}
    if not actual or manifest.get('notices') != actual:
        raise ValueError('MCP gateway notices differ from inventory')
    provenance = manifest.get('source')
    files = provenance.get('files') if isinstance(provenance, dict) else None
    if provenance is not None:
        if (not isinstance(files, dict) or not files or provenance.get('schema') != GATEWAY_SOURCE_SCHEMA
                or any(not isinstance(digest, str) or not re.fullmatch(r'[0-9a-f]{64}', digest)
                       for digest in files.values()) or provenance.get('sha256') != source_digest(files)):
            raise ValueError('Invalid source fingerprint in native gateway inventory')
    if station_registry and (provenance is None or any(
            f'native/mcp-gateway/{name}' not in files for name in REGISTRY_MODULE_FILES)):
        raise ValueError('Station registry gateway is missing its module source fingerprint')
    if require_current_source and provenance != gateway_source_inputs(station_registry=station_registry):
        raise ValueError('Native gateway was built from different or unrecorded source inputs')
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
    if station_registry:
        notice_modules = {Path(name).parent.as_posix() for name in actual}
        if notice_modules != {'Go', *manifest['modules'], *native}:
            raise ValueError('Station registry gateway notices contain an unexpected module')
        verify_registry_build(executable, platform, manifest['go_version'], manifest['modules'])
        if platform == 'windows-amd64':
            verify_windows_tray(Path(executable).with_name(WINDOWS_TRAY), manifest)
    return manifest


def build(platform, output, notices=None, *, ubuntu=False, station_registry=False):
    if platform not in TARGETS:
        raise ValueError('unsupported gateway platform: ' + platform)
    output = Path(output).resolve()
    build_tray = station_registry and platform == 'windows-amd64'
    if build_tray and output.name.casefold() == WINDOWS_TRAY:
        raise ValueError('Choose separate paths for the Windows station and tray launcher')
    output.parent.mkdir(parents=True, exist_ok=True)
    notices = Path(notices) if notices else output.parent / 'third-party/mcp-gateway'
    goos, arch = platform.split('-')
    provenance = gateway_source_inputs(station_registry=station_registry)
    env = {**os.environ, 'GOOS': goos, 'GOARCH': arch, 'CGO_ENABLED': '0', 'GOWORK': 'off', 'GOFLAGS': ''}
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
            tags = ['decklab_deflate', 'netgo', 'osusergo']
            ldflags += ' -linkmode=external -extldflags=-static'
        module_args = ['-mod=readonly']
        if station_registry:
            tags.append(REGISTRY_TAG)
            module_args.append('-modfile=' + REGISTRY_MODULE_FILES[0])
        build_args = (['-tags', ','.join(tags)] if tags else []) + module_args
        invocation = build_args + ['-trimpath', '-buildvcs=false', '-ldflags=' + ldflags]
        go('build', *invocation, '-o', str(exe), '.')
        collector = collector_go_inputs(go, build_args, invocation, station_registry)
        verify_binary(exe, platform)
        licenses = temporary / 'notices'
        goroot = Path(go('env', 'GOROOT', capture=True).strip())
        module_paths = {}
        modules = {}
        template = '{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}'
        for line in go('list', *build_args, '-buildvcs=false', '-deps', '-f', template, '.', capture=True).splitlines():
            if line:
                name, version, directory = line.split('\t')
                module_paths[name] = Path(directory)
                modules[name] = version
        files = {}
        notice_separator = r'[.-]' if station_registry else r'\.'
        for name, source in {'Go': goroot, **module_paths}.items():
            candidates = [p for p in source.iterdir() if p.is_file() and
                          re.split(notice_separator, p.name.upper(), maxsplit=1)[0]
                          in ('LICENSE', 'COPYING', 'NOTICE', 'PATENTS')]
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
        manifest = {'native_libraries': native, 'platform': platform, 'sha256': sha256(exe), 'modules': modules,
                    'notices': files, 'source': provenance,
                    'go_version': collector['environment']['GOVERSION'], 'collector': collector}
        if station_registry:
            manifest['station_registry'] = True
        if build_tray:
            tray = temporary / WINDOWS_TRAY
            go('build', *build_args, '-trimpath', '-buildvcs=false', '-ldflags=' + ldflags + ' -H=windowsgui',
               '-o', str(tray), './cmd/decklab-tray')
            manifest['tray_sha256'] = sha256(tray)
        (licenses / 'inventory.json').write_text(json.dumps(manifest, sort_keys=True, indent=2) + '\n',
                                                encoding='utf-8')
        verify_gateway(exe, platform, licenses, require_current_source=True, station_registry=station_registry)
        if notices.exists():
            if not (notices / 'inventory.json').is_file():
                raise ValueError('refusing to replace a directory without gateway inventory')
            shutil.rmtree(notices)
        notices.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(licenses, notices)
        if build_tray:
            tray.replace(output.with_name(WINDOWS_TRAY))
        exe.replace(output)
    return output


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--platform', choices=sorted(TARGETS), required=True)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--notices', type=Path)
    parser.add_argument('--station-registry', action='store_true',
                        help='include the Go station registry as in the installation packages')
    options = parser.parse_args()
    print(build(options.platform, options.output, options.notices, station_registry=options.station_registry))
