#!/usr/bin/env python3
"""Build the Apple silicon desktop component offline with Xcode CLT, CMake,
pkg-config, openssl and Go. Supply freerdp.tar.gz, openssl.tar.gz and openh264.tar.gz
from packaging/third-party/freerdp-sources.json in --sources.
"""
import argparse
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools import build_desktop_worker as worker, package_desktop_runtime as sdk

TARGET = 'darwin-arm64'
WRAPPER = sdk.WRAPPERS[TARGET]
MINIMUM = worker.MACOS_MINIMUM
NOTICES = {
    'freerdp': ('LICENSE', 'README.md', 'winpr/libwinpr/sysinfo/cpufeatures/NOTICE'),
    'openssl': ('LICENSE.txt', 'AUTHORS.md', 'ACKNOWLEDGEMENTS.md', 'README.md'),
    'openh264': ('LICENSE', 'README.md'),
}


def inputs(directory):
    archives = {}
    for name, record in sdk.reviewed_sources().items():
        path = sdk.regular(directory / (name + '.tar.gz'))
        if sdk.digest(path) != record['sha256']:
            raise ValueError('unexpected archive checksum for ' + name)
        archives[name] = path.resolve()
    return archives


def trust_fixture(work, run):
    # Generate a throwaway root for just the offline SecTrust test. No
    # private keys are copied to the SDK or added to a keychain.
    (work / 'extensions').write_text('basicConstraints=CA:FALSE\nextendedKeyUsage=serverAuth\n'
                                     'subjectAltName=DNS:desktop.example.test\n')
    run('openssl', 'req', '-x509', '-nodes', '-newkey', 'rsa:2048', '-days', '1',
        '-keyout', 'root.key', '-out', 'root.crt', '-subj', '/CN=Fixture CA')
    run('openssl', 'req', '-nodes', '-newkey', 'rsa:2048', '-keyout', 'server.key',
        '-out', 'server.csr', '-subj', '/CN=desktop.example.test')
    run('openssl', 'x509', '-req', '-in', 'server.csr', '-out', 'server.crt', '-days', '1',
        '-CA', 'root.crt', '-CAkey', 'root.key', '-set_serial', '2', '-extfile', 'extensions')
    (work / 'chain.pem').write_bytes((work / 'server.crt').read_bytes() + (work / 'root.crt').read_bytes())


def compile_libraries(work, archives):
    source = work / 'build'
    prefix = work / 'root/usr'
    home = work / 'home'
    home.mkdir()
    env = dict(os.environ, HOME=str(home), PKG_CONFIG_LIBDIR=str(prefix / 'lib/pkgconfig'),
               PKG_CONFIG_PATH='', PKG_CONFIG_SYSROOT_DIR=str(work / 'root'),
               MACOSX_DEPLOYMENT_TARGET=MINIMUM, SOURCE_DATE_EPOCH='1743465600')

    def run(*args, cwd=work):
        subprocess.run(args, cwd=cwd, env=env, check=True)

    for name, archive in archives.items():
        (source / name).mkdir(parents=True)
        run('tar', '-xf', archive, '--strip-components', '1', cwd=source / name)

    # DESTDIR stages headers and archives locally. No install step writes to
    # system directories, and no build directory becomes a runtime prefix.
    openssl = source / 'openssl'
    run('perl', './Configure', 'darwin64-arm64-cc', '--prefix=/usr', '--libdir=lib',
        '--openssldir=/etc/ssl', 'no-shared', 'no-module', 'no-dso', 'no-tests',
        'no-autoload-config', cwd=openssl)
    run('make', '-j2', 'build_libs', cwd=openssl)
    destdir = 'DESTDIR=' + str(work / 'root')
    run('make', '-j2', destdir, 'install_dev', cwd=openssl)
    run('make', '-j2', 'OS=darwin', 'ARCH=arm64', 'BUILDTYPE=Release', 'PREFIX=/usr',
        destdir, 'install-static', cwd=source / 'openh264')

    freerdp = source / 'freerdp'
    build = source / 'libfreerdp'
    disabled = ('CLIENT', 'SERVER', 'SAMPLE', 'MANPAGES', 'FFMPEG', 'CUPS', 'SWSCALE', 'CAIRO',
                'FUSE', 'KRB5', 'PCSC', 'PKCS11', 'MACAUDIO', 'OPUS', 'X11', 'OPENH264_LOADING')
    run('cmake', '-S', freerdp, '-B', build, '-DCMAKE_BUILD_TYPE=Release',
        '-DCMAKE_OSX_ARCHITECTURES=arm64', '-DCMAKE_OSX_DEPLOYMENT_TARGET=' + MINIMUM,
        '-DCMAKE_INSTALL_PREFIX=/usr', '-DCMAKE_PREFIX_PATH=' + str(prefix),
        '-DCMAKE_IGNORE_PREFIX_PATH=/opt/homebrew;/usr/local;/opt/local',
        '-DCMAKE_EXPORT_NO_PACKAGE_REGISTRY=ON', '-DCMAKE_FIND_USE_PACKAGE_REGISTRY=OFF',
        '-DFETCHCONTENT_FULLY_DISCONNECTED=ON', '-DBUILD_SHARED_LIBS=OFF',
        '-DOPENSSL_ROOT_DIR=' + str(prefix), '-DOPENSSL_USE_STATIC_LIBS=ON',
        '-DOPENH264_ROOT=' + str(prefix), '-DWITH_OPENH264=ON', '-DWITH_CLIENT_COMMON=ON',
        '-DWITH_CLIENT_CHANNELS=ON', '-DWITH_CHANNELS=ON', '-DWITH_UNICODE_BUILTIN=ON',
        '-DCHANNEL_URBDRC=OFF', *('-DWITH_' + name + '=OFF' for name in disabled),
        '-DCMAKE_C_FLAGS=-ffile-prefix-map=' + str(work) + '=. -Wno-deprecated-declarations')
    run('cmake', '--build', build, '--target', 'freerdp-client', '--parallel', '2')

    # The workstation uses a private headless client. Only the adapter ABI is
    # exported. Neither an external desktop client nor a package manager is
    # required at runtime.
    includes = (freerdp / 'include', build / 'include', freerdp / 'winpr/include', build / 'winpr/include')
    # Redirect only the adapter's CA lookup. The statically linked FreeRDP
    # library retains its standard hostname matcher and all its own symbols.
    options = ['-arch', 'arm64', '-fvisibility=hidden', '-std=gnu11', '-Wall', '-Wextra', '-Werror',
               '-Dfreerdp_certificate_verify=dl_macos_verify_chain',
               '-Wno-deprecated-declarations', '-DDECKLAB_RDP_BUILD', '-O2',
               *(item for folder in includes for item in ('-isystem', folder)),
               '-I', freerdp / 'libfreerdp', '-I', prefix / 'include']
    frameworks = ('Security', 'CoreServices', 'CoreFoundation', 'Carbon', 'AppKit', 'UniformTypeIdentifiers',
                  'IOKit', 'VideoToolbox', 'CoreVideo', 'CoreMedia')
    libraries = [build / 'client/common/libfreerdp-client3.a', *sorted(build.glob('channels/*/common/*.a')),
                 build / 'libfreerdp/libfreerdp3.a', build / 'winpr/libwinpr/libwinpr3.a',
                 prefix / 'lib/libssl.a', prefix / 'lib/libcrypto.a', prefix / 'lib/libopenh264.a',
                 '-lz', '-lc++', *(item for framework in frameworks for item in ('-framework', framework)),
                 '-Wl,-dead_strip']
    run('clang', *options, 'native/freerdp/macos_trust.c', '-dynamiclib', '-Wl,-install_name,@loader_path/' + WRAPPER,
        '-Wl,-exported_symbol,_dl_rdp_*', 'native/freerdp/decklab_rdp.c', *libraries,
        '-o', work / WRAPPER, cwd=ROOT)
    for name, fixture in (('color', work / 'test-colors.raw'),
                          ('runtime', ROOT / 'tests/fixtures/backend-tls/certificate.pem')):
        test = work / ('check-' + name)
        run('clang', *options, 'native/freerdp/macos_trust.c', 'native/freerdp/test_' + name + '.c',
            *libraries, '-o', test, cwd=ROOT)
        run(test, fixture)
    trust_fixture(work, run)
    run('clang', *options, 'native/freerdp/test_macos_trust.c', *libraries, '-o', work / 'check-trust', cwd=ROOT)
    run(work / 'check-trust', 'root.crt', 'chain.pem')


def check_linkage(binary, *, library=False):
    names = [line.strip().split(' (compatibility version', 1)[0]
             for line in subprocess.check_output(['otool', '-L', binary], text=True).splitlines()[1:]]
    if library and (not names or names.pop(0) != '@loader_path/' + WRAPPER):
        raise ValueError('unexpected macOS desktop library install name')
    if not names or any(not name.startswith(('/usr/lib/', '/System/Library/')) for name in names):
        raise ValueError('unexpected external macOS desktop dependency')
    load_commands = subprocess.check_output(['otool', '-l', binary], text=True)
    minimums = [line.split()[1:] for line in load_commands.splitlines() if line.strip().startswith('minos ')]
    if minimums != [[MINIMUM]]:
        raise ValueError('unexpected minimum macOS desktop version')
    subprocess.run(['codesign', '--verify', '--strict', binary], check=True)


def stage_sdk(work):
    stage = work / 'sdk'
    stage.mkdir()
    check_linkage(work / WRAPPER, library=True)
    shutil.copyfile(work / WRAPPER, stage / WRAPPER)
    notices = {}
    for name, files in NOTICES.items():
        notices[name] = []
        for path in files:
            relative = f'third-party/{name}/{path}'
            (stage / relative).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(work / 'build' / name / path, stage / relative)
            notices[name].append(relative)
    manifest = {'schema': 1, 'platform': TARGET, 'abi': 1, 'wrapper': WRAPPER,
                'source_files': {name: sdk.digest(ROOT / name) for name in sdk.source_paths(TARGET)},
                'sources': sdk.reviewed_sources(), 'notices': notices, 'files': sdk.tree_inventory(stage)}
    (stage / sdk.MANIFEST).write_text(json.dumps(manifest, indent=2, sort_keys=True) + '\n', encoding='utf-8')
    sdk.validate(stage, TARGET, reject_build_roots=[work, ROOT])
    return stage


def build(sources, output):
    if platform.system() != 'Darwin' or platform.machine() != 'arm64':
        raise ValueError('build on Apple silicon with macOS')
    if output.exists() or output.is_symlink():
        raise ValueError('desktop worker destination already exists')
    archives = inputs(sources)
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='desktop-libs-') as temporary, \
            tempfile.TemporaryDirectory(prefix='.component-', dir=output.parent) as directory:
        work = Path(temporary).resolve()
        compile_libraries(work, archives)
        stage = Path(directory).resolve() / 'desktop-worker'
        result = worker.build(stage, TARGET, stage_sdk(work), cc='clang')
        check_linkage(stage / result['executable'])
        sdk.reject_local_paths(stage, [*result['files'], sdk.MANIFEST], [ROOT, work, stage])
        stage.rename(output)
    return result


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--sources', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    args = parser.parse_args()
    build(args.sources, args.output)
    print('Verified desktop worker manifest:', sdk.digest(args.output / sdk.MANIFEST))
