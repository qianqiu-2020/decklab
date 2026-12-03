"""Measure one complete Windows install on an explicitly selected clean guest."""
import argparse
from contextlib import contextmanager, ExitStack
import ctypes
from http.client import HTTPConnection, HTTPException
import json
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import sys
import tempfile
import time

TOOLS = Path(__file__).resolve().parent
sys.path.insert(0, str(TOOLS.parent))
from decklab_core.backend_link import BackendLink
from tools.benchmark_archive_reader import CheckFailed, check_at_endpoint
from tools.benchmark_browser_client import browser_result, navigate_when_ready, prepared_browser
from tools.benchmark_download import file_digest, get_installer, installer_source


def artifact(path, digest):
    path = path.resolve(strict=True)
    if (not re.fullmatch('[0-9a-f]{64}', digest or '') or not path.is_file() or path.stat().st_size == 0
            or file_digest(path) != digest):
        raise ValueError('local installer or payload differs from its expected SHA-256')
    return path


def bridge_identity(link, args):
    conn = link.connection(timeout=10)
    try:
        conn.request('GET', '/benchmark/identity')
        reply = conn.getresponse()
        if reply.status != 200:
            raise ValueError('expected a dedicated read-only benchmark bridge')
        record = json.loads(reply.read(16384))
    finally:
        conn.close()
    fixed = dict(key=args.key, serial=args.serial, archive=args.archive, anchor=args.offset, sha256=args.line_sha256)
    if (record.get('schema') != 'decklab-readonly-archive-v1' or any(record.get(k) != v for k, v in fixed.items())
            or not isinstance(record.get('connection_id'), str) or not record['connection_id']
            or type(record.get('utf8_bytes')) is not int or record['utf8_bytes'] <= 0):
        raise ValueError('bridge board, archive offset or original line differs')
    return dict(fixed, connection_id=record['connection_id'], utf8_bytes=record['utf8_bytes'])


@contextmanager
def exclusive_vm():
    kernel = ctypes.WinDLL('kernel32', use_last_error=True)
    kernel.CreateMutexW.argtypes = (ctypes.c_void_p, ctypes.c_int, ctypes.c_wchar_p)
    kernel.CreateMutexW.restype = ctypes.c_void_p
    kernel.CloseHandle.argtypes = (ctypes.c_void_p,)
    ctypes.set_last_error(0)
    handle = kernel.CreateMutexW(None, False, 'Global\\DeckLabFreshInstallBenchmark')
    if not handle:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        if ctypes.get_last_error() == 183:  # ERROR_ALREADY_EXISTS
            raise ValueError('another Windows install benchmark is already active')
        yield
    finally:
        kernel.CloseHandle(handle)


def preflight(vm_name):
    if sys.platform != 'win32':
        raise ValueError('run this command inside the named disposable Windows VM')
    cmd = [str(Path(os.environ['SystemRoot']) / 'System32/WindowsPowerShell/v1.0/powershell.exe'),
           '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File',
           str(TOOLS / 'benchmark_windows_preflight.ps1'), '-ExpectedVM', vm_name]
    result = subprocess.run(cmd, check=True, stdout=subprocess.PIPE, text=True, timeout=60)
    identity = json.loads(result.stdout)
    if identity['name'].casefold() != vm_name.casefold():
        raise ValueError('unexpected Windows guest')
    return identity


def download_parts(setup, setup_sha, sidecar, sidecar_sha, base, folder):
    installer = folder / setup.name
    get_installer(base + '/setup', installer, setup_sha)
    download_bytes = installer.stat().st_size
    if download_bytes != setup.stat().st_size:
        raise ValueError('incomplete installer download')
    payloads = {}
    if sidecar is not None:
        destination = folder / sidecar.name
        get_installer(base + '/payload', destination, sidecar_sha)
        size = destination.stat().st_size
        if size != sidecar.stat().st_size:
            raise ValueError('incomplete companion payload download')
        payloads[sidecar.name] = dict(bytes=size, sha256=sidecar_sha)
    return installer, download_bytes, payloads


def check_transfer_mode(log, sidecar):
    text = log.read_text(encoding='utf-8-sig', errors='replace')
    adjacent = 'Preparing adjacent DeckLab payload.' in text
    if 'Retrieving DeckLab payload' in text or adjacent != bool(sidecar):
        raise ValueError('installer selected a different payload source than the measured downloads')


def check_distribution(app, version, edition):
    metadata = json.loads((app / 'installation.json').read_text(encoding='utf-8-sig'))
    if metadata.get('profile') != 'complete' or (app / 'package-version.txt').read_text().strip() != version:
        raise ValueError('installed profile or package version differs')
    manifest = json.loads((app / 'bundle-manifest.json').read_text(encoding='utf-8-sig'))
    files = manifest.get('files', {})
    if manifest.get('scope') != 'complete-distribution-files' or 'decklab.exe' not in files:
        raise ValueError('expected the inventory of a complete Windows distribution')
    resources = app / '_internal'
    # Early packages predate release-edition.txt; their manifest records the channel.
    original = 'internal' if '_internal/update-channel.json' in files else 'community'
    marker = resources / 'release-edition.txt'
    if original != edition or marker.is_file() and marker.read_text().strip() != original:
        raise ValueError('installed edition differs')


def owned_size(app):
    # FILE_STANDARD_INFO.AllocationSize is measured on the installed NTFS volume.
    import msvcrt

    class FileStandardInfo(ctypes.Structure):
        _fields_ = [('AllocationSize', ctypes.c_longlong), ('EndOfFile', ctypes.c_longlong),
                    ('NumberOfLinks', ctypes.c_ulong), ('DeletePending', ctypes.c_ubyte),
                    ('Directory', ctypes.c_ubyte)]

    kernel = ctypes.WinDLL('kernel32', use_last_error=True)
    query = kernel.GetFileInformationByHandleEx
    query.argtypes = (ctypes.c_void_p, ctypes.c_int, ctypes.c_void_p, ctypes.c_ulong)
    seen = set()
    total = 0
    for path in app.rglob('*'):
        stat = path.lstat()
        if stat.st_file_attributes & 0x400:  # FILE_ATTRIBUTE_REPARSE_POINT
            raise ValueError('unexpected redirected path in the installed application directory')
        if path.is_dir() or (stat.st_dev, stat.st_ino) in seen:
            continue
        seen.add((stat.st_dev, stat.st_ino))
        info = FileStandardInfo()
        with path.open('rb') as stream:
            if not query(msvcrt.get_osfhandle(stream.fileno()), 1, ctypes.byref(info), ctypes.sizeof(info)):
                raise ctypes.WinError(ctypes.get_last_error())
        total += info.AllocationSize
    return total


@contextmanager
def installed_web(app, port, env, log):
    with log.open('wb') as stream:
        child = subprocess.Popen([str(app / 'decklab.exe'), 'web', '--no-browser', str(port), '127.0.0.1'],
                                 cwd=app, env=env, stdout=stream, stderr=stream)
        try:
            yield
        finally:
            if child.poll() is None:
                subprocess.run(['taskkill.exe', '/PID', str(child.pid), '/T', '/F'],
                               check=True, stdout=subprocess.DEVNULL, timeout=20)
                child.wait(timeout=10)


def installed_version(port, owner):
    conn = HTTPConnection('127.0.0.1', port, timeout=10)
    try:
        conn.request('GET', '/api/access', headers={'Authorization': 'Bearer ' + owner})
        resp = conn.getresponse()
        if resp.status != 200:
            raise ValueError('installed Web rejected the scratch owner')
        return json.loads(resp.read(32768))['version']
    finally:
        conn.close()


def measure(args, base, identity, token, directory):
    app = directory / 'installed'
    owner = secrets.token_urlsafe(32)
    phases = {} if getattr(args, 'phase_receipt', False) else None
    timing_options = {} if phases is None else {'phases': phases}
    reservation = socket.socket()
    with reservation, ExitStack() as clients:
        reservation.bind(('127.0.0.1', 0))
        endpoint = reservation.getsockname()
        config = dict(identity, owner=owner, browser_url='http://%s:%s' % endpoint)
        settings = directory / 'browser.json'
        settings.write_text(json.dumps(config))
        browser = clients.enter_context(prepared_browser(settings)) if args.chromium else None
        # Never start a WindowsManager/collector; use only the installed split Web entry.
        setup_env = {k: v for k, v in os.environ.items() if not k.upper().startswith('DECKLAB_')}
        setup_env.update(TEMP=str(directory), TMP=str(directory))
        web_env = dict(setup_env, DECKLAB_BASE=str(directory / 'web-state'), DECKLAB_BACKEND_URL=args.bridge_url,
                       DECKLAB_BACKEND_CA=str(args.ca), DECKLAB_BACKEND_TOKEN=token, DECKLAB_AUTH_TOKEN=owner,
                       DECKLAB_HTTPS_PORT='0', DECKLAB_MCP_ENABLED='1')
        downloads = directory / 'downloads'
        downloads.mkdir()
        start = time.monotonic_ns()
        local, size, parts = download_parts(args.installer, args.sha256, args.payload, args.payload_sha256,
                                            base, downloads)
        obtained = time.monotonic_ns()
        log = directory / 'setup.log'
        uninstaller = app / 'unins000.exe'
        try:
            subprocess.run([str(local), '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/NOTASKS',
                            '/NOICONS', '/NOCLOSEAPPLICATIONS', '/LANG=english', '/DIR=' + str(app),
                            '/LOG=' + str(log)], cwd=downloads, env=setup_env, check=True, timeout=600)
            installed = time.monotonic_ns()
            if not uninstaller.is_file() or not (app / 'decklab.exe').is_file():
                raise ValueError('installer did not populate the isolated target directory')
            reservation.close()
            if phases is not None:
                phases.update(download_verified=obtained, installer_finished=installed,
                              web_spawn_requested=time.monotonic_ns())
            with installed_web(app, endpoint[1], web_env, directory / 'web.log'):
                if phases is not None:
                    phases['web_spawn_returned'] = time.monotonic_ns()
                navigation = navigate_when_ready(browser, endpoint, **timing_options) if browser else None
                read = check_at_endpoint(config, endpoint, **timing_options)
                visible = browser_result(browser, identity, start, navigation) if browser else {}
                if installed_version(endpoint[1], owner) != args.version:
                    raise ValueError('installed Web version differs from the intended installer')
            check_transfer_mode(log, args.payload)
            allocated = owned_size(app)
            check_distribution(app, args.version, args.edition)
            row = dict(package=args.installer.name, package_sha256=args.sha256, round=args.round, edition=args.edition,
                        install_profile='full', dependency_state='vm-snapshot', image_id=args.snapshot_id,
                        http_limit_bps=args.mbps * 1_000_000, key=identity['key'], serial=identity['serial'],
                        connection_id=identity['connection_id'], archive=identity['archive'], anchor=identity['anchor'],
                        utf8_bytes=identity['utf8_bytes'], web_and_mcp_line_sha256=identity['sha256'],
                        downloaded_bytes=size, payload_downloads=parts,
                        total_downloaded_bytes=size+sum(item['bytes'] for item in parts.values()),
                        download_and_verify_s=(obtained-start)/1e9, install_s=(installed-obtained)/1e9,
                        start_to_web_archive_s=(read['web_ns']-start)/1e9,
                        start_to_mcp_archive_s=(read['mcp_ns']-start)/1e9, owned_allocated_bytes=allocated, **visible)
            if phases is not None:
                phases.update(web_archive_verified=read['web_ns'], mcp_archive_verified=read['mcp_ns'])
                if browser:
                    phases.update(chromium_navigation_sent=navigation, chromium_visible=visible['browser_visible_ns'])
                row['phase_receipt'] = dict(schema='decklab-first-install-phases-v1',
                                            elapsed_ns={name: stamp-start for name, stamp in phases.items()})
            return row
        finally:
            # Run only the uninstaller produced in this run's brand new, private directory.
            if uninstaller.is_file():
                subprocess.run([str(uninstaller), '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART'],
                               check=True, timeout=180)
                end = time.monotonic() + 15
                while uninstaller.exists() and time.monotonic() < end:
                    time.sleep(.1)
                if uninstaller.exists():
                    raise ValueError('temporary uninstaller did not finish; revert this guest snapshot')


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument('--vm-name', required=True, help='explicit machine name of this disposable Windows VM')
    cli.add_argument('--snapshot-id', required=True, help='hypervisor checkpoint restored by the caller')
    cli.add_argument('--installer', type=Path, required=True)
    cli.add_argument('--sha256', required=True, help='expected installer SHA-256')
    cli.add_argument('--payload', type=Path, help='adjacent DeckLab payload using its release filename')
    cli.add_argument('--payload-sha256')
    cli.add_argument('--version', required=True)
    cli.add_argument('--edition', required=True, choices=('community', 'internal'))
    cli.add_argument('--round', type=int, required=True)
    cli.add_argument('--mbps', type=int, default=100)
    cli.add_argument('--bridge-url', required=True, help='HTTPS origin of tools/benchmark_archive_bridge.py')
    cli.add_argument('--ca', type=Path, required=True)
    cli.add_argument('--token-file', type=Path, required=True)
    cli.add_argument('--key', required=True)
    cli.add_argument('--serial', required=True)
    cli.add_argument('--archive', required=True)
    cli.add_argument('--offset', type=int, required=True)
    cli.add_argument('--line-sha256', required=True)
    cli.add_argument('--chromium', action='store_true')
    cli.add_argument('--phase-receipt', action='store_true',
                     help='include installer, Web, MCP and optional Chromium milestones on the benchmark clock')
    cli.add_argument('--output', type=Path, required=True, help='new JSON file; one trial per restored guest')
    args = cli.parse_args()
    if (not args.snapshot_id.strip() or not args.vm_name.strip() or args.round < 1 or not 1 <= args.mbps <= 100000
            or args.offset < 0 or not re.fullmatch('[0-9a-f]{64}', args.line_sha256)):
        cli.error('expected named VM, snapshot, positive round and bandwidth, valid line offset and SHA-256')
    if (bool(args.payload) != bool(args.payload_sha256) or args.installer.suffix.lower() != '.exe' or
            args.payload and args.installer.name.casefold() == args.payload.name.casefold()):
        cli.error('use an .exe installer and provide separate payload and SHA-256 together')
    if sys.platform != 'win32':
        cli.error('requires a named clean Windows VM')
    try:
        with exclusive_vm():
            vm = preflight(args.vm_name)
            args.installer = artifact(args.installer, args.sha256)
            routes = {'/setup': args.installer}
            if args.payload:
                args.payload = artifact(args.payload, args.payload_sha256)
                routes['/payload'] = args.payload
            args.ca = args.ca.resolve(strict=True)
            token = args.token_file.read_text(encoding='utf-8-sig').strip()
            link = BackendLink(args.bridge_url, token, str(args.ca))
            identity = bridge_identity(link, args)
            with args.output.open('x', encoding='utf-8') as out:
                out.write('[]\n')   # claim the path; cancelled trials never become a valid row
            with tempfile.TemporaryDirectory(prefix='decklab-fresh-install-') as tmp:
                with installer_source(routes, args.mbps*1_000_000) as base:
                    row = measure(args, base, identity, token, Path(tmp))
            if identity != bridge_identity(link, args):
                raise ValueError('board connection or source line changed during the measurement')
            preflight(args.vm_name)
            row['vm'] = vm
            with tempfile.NamedTemporaryFile(mode='w', dir=args.output.parent, encoding='utf-8', delete=False) as f:
                json.dump([row], f, indent=2)
                f.write('\n')
            Path(f.name).replace(args.output)
    except (OSError, ValueError, KeyError, CheckFailed, HTTPException, subprocess.SubprocessError) as exc:
        cli.exit(1, str(exc)+'\n')


if __name__ == '__main__':
    main()
