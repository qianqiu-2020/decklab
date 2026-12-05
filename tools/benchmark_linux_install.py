"""Measure paired Ubuntu installs through a read-only view of one existing board."""
import argparse
from contextlib import ExitStack, contextmanager
import hashlib
import ipaddress
from http.client import HTTPException
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import socketserver
import subprocess
import sys
import tempfile
import time
from urllib.parse import parse_qs, urlencode, urlsplit
import uuid

TOOLS = Path(__file__).resolve().parent
sys.path.insert(0, str(TOOLS.parent))
from decklab_core.backend_link import BackendLink
from decklab_core.control_server import UnixHTTPConnection
from tools.benchmark_browser_client import browser_result, navigate_when_ready, prepared_browser
from tools.benchmark_archive_reader import CheckFailed, check_at_endpoint
from tools.benchmark_download import QuietHandler, file_digest, get_installer, installer_source, serving
from tools.compare_first_install import summarize

INSTALL_PROFILES = {'decklab': 'complete', 'decklab-station': 'station'}


class PinnedArchive:
    def __init__(self, connect, key, serial, archive, anchor, expected, *, browser=False):
        self.connect = connect
        self.browser = browser
        self.query = dict(key=key, serial=serial, file=archive, off=str(anchor), view='lines')
        row, _ = self.device()
        self.connection = row['connection_id']
        data = self.line()
        raw = data['lines'][0]['text'].encode('utf-8')
        self.digest = hashlib.sha256(raw).hexdigest()
        if expected and self.digest != expected:
            raise ValueError('archive line differs from the supplied SHA-256')
        self.identity = dict(key=key, serial=serial, connection_id=self.connection, archive=archive,
                             anchor=anchor, sha256=self.digest, utf8_bytes=len(raw))

    def get(self, path):
        conn = self.connect()
        try:
            conn.request('GET', path)
            resp = conn.getresponse()
            if resp.status != 200:
                raise ValueError(f'collector GET returned HTTP {resp.status}')
            data = resp.read(8 * 1024 * 1024 + 1)
            if len(data) > 8 * 1024 * 1024:
                raise ValueError('collector response exceeds the size limit')
            return json.loads(data)
        finally:
            conn.close()

    def device(self):
        devices = self.get('/api/devices')
        matches = [row for row in devices['devices'] if row.get('key') == self.query['key']
                   and row.get('serial') == self.query['serial'] and row.get('alive') is True]
        if len(matches) != 1 or not matches[0].get('connection_id'):
            raise ValueError('no unique online board matches both key and serial')
        if matches[0].get('simulated') or str(matches[0].get('dev', '')).startswith('demo://'):
            raise ValueError('choose a physical device rather than a simulated board')
        row = {name: matches[0][name] for name in ('key', 'serial', 'alive', 'connection_id')}
        return row, devices['server_time']

    def line(self, *, preview=False):
        query = dict(self.query, view='preview') if preview else self.query
        data = self.get('/api/log?' + urlencode(query))
        focus = int(self.query['off'])
        if ((data['key'], data['file']) != (self.query['key'], self.query['file']) or
                (not preview and data['focus'] != focus)):
            raise ValueError('archive anchor changed')
        hits = [row for row in data['lines']
                if row.get('off') == focus and row.get('file', data['file']) == self.query['file']]
        if len(hits) != 1 or not isinstance(hits[0].get('text'), str) or not hits[0]['text'].strip():
            raise ValueError('choose the byte offset of a nonempty original output line')
        if preview:
            # The page asks for complete=auto, which may include the entire file.
            # Keep the original byte anchor while exposing only the authorized line.
            result = dict(key=data['key'], file=data['file'], complete=False, current=False,
                          previous=None, next=None,
                          lines=[dict(off=focus, archive_off=focus, text=hits[0]['text'])])
        else:
            result = dict(key=data['key'], file=data['file'], focus=focus,
                          lines=[dict(off=focus, text=hits[0]['text'])],
                          next_off=None, previous_off=None)
        return result

    def response(self, path):
        parsed = urlsplit(path)
        args = parse_qs(parsed.query, keep_blank_values=True)
        allowed = dict(self.query, connection_id=self.connection)
        preview = self.browser and parsed.path == '/api/log' and args.get('view') == ['preview']
        if preview:
            allowed.update(view='preview', complete='auto')
            if not (set(self.query) | {'complete'}).issubset(args):
                return 403, {}
        if parsed.scheme or parsed.netloc or parsed.fragment or any(
                name not in allowed or value != [allowed[name]] for name, value in args.items()):
            return 403, {}
        if parsed.path == '/api/devices':
            if set(args) - {'key', 'serial', 'connection_id'}:
                return 403, {}
        elif parsed.path != '/api/log' or not {'key', 'file', 'off', 'view'} <= args.keys():
            return 403, {}
        row, stamp = self.device()
        if row['connection_id'] != self.connection:
            return 409, {}
        if parsed.path == '/api/devices':
            return 200, dict(devices=[row], server_time=stamp)
        data = self.line(preview=preview)
        raw = next(row['text'] for row in data['lines'] if row['off'] == int(self.query['off'])).encode('utf-8')
        if hashlib.sha256(raw).hexdigest() != self.digest:
            return 409, {}
        return 200, data


class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


@contextmanager
def readonly_socket(path, source):
    class ReadOnly(QuietHandler):
        def do_GET(self):
            try:
                pinned = self.headers.get('X-DeckLab-Connection')
                status, data = (403, {}) if pinned and pinned != source.connection else source.response(self.path)
            except (OSError, ValueError, KeyError, TypeError, HTTPException):
                status, data = 502, {}
            raw = json.dumps(data).encode()
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

    with serving(UnixServer(str(path), ReadOnly)):
        # The parent is private. Only this one socket is bind-mounted into the guest.
        path.chmod(0o666)
        yield


def docker(*argv, timeout=240):
    return subprocess.check_output(['docker', *map(str, argv)], text=True, timeout=timeout).strip()


@contextmanager
def fixture_network(chromium):
    if not chromium:
        yield 'none'
        return
    name = 'decklab-install-net-' + uuid.uuid4().hex[:12]
    docker('network', 'create', '--internal', name)
    try:
        yield name
    finally:
        docker('network', 'rm', name)


# APT computes the dependency plan in a separate disposable copy of the same image.
# Its cache and package lists are never shared with the timed APT client.
def apt_plan(image, package):
    return docker('run', '--rm', '--network=none', '--mount',
                  f'type=bind,source={package},target=/tmp/fixture.deb,readonly', image, 'sh', '-ec',
                  'mkdir -p /tmp/empty/partial; LC_ALL=C apt-get -o Dir::Cache::archives=/tmp/empty '
                  '--print-uris -y install /tmp/fixture.deb')


def planned_deps(plan):
    expected = {}
    for line in plan.splitlines():
        if not line.startswith("'"):
            continue
        uri, name, size, *_ = shlex.split(line)
        if uri.startswith(('file:', '/')):
            continue
        if not uri.startswith('http://') or name in expected:
            raise ValueError('the dependency fixture requires unique HTTP package URLs')
        expected[name] = int(size)
    return expected


def dependency_sizes(plan, receipt):
    expected = planned_deps(plan)
    served = {}
    for line in receipt.splitlines():
        name, size = line.rsplit(' ', 1)
        if name in served:
            raise ValueError('dependency downloaded more than once')
        served[name] = int(size)
    if expected != served:
        raise ValueError('actual dependency downloads differ from the APT plan')
    return served


START_WEB = """
install -d -o decklab -g decklab -m 0700 /tmp/bench-web
DECKLAB_AUTH_TOKEN=$(python3 -c 'import json; print(json.load(open("/tmp/settings.json"))["owner"])')
export DECKLAB_AUTH_TOKEN DECKLAB_SOCKET=/tmp/readonly.sock DECKLAB_BASE=/tmp/bench-web DECKLAB_HTTPS_PORT=0
exec runuser -u decklab --preserve-environment -- /usr/bin/decklab-control --no-browser 18898 "$1" >/tmp/web.log 2>&1
"""

# dpkg lists package ownership, st_blocks measures disk allocation. Count each
# regular inode once; system dependencies and generated files are separate costs.
DISK_USAGE = """
import json, os, stat, subprocess, sys
package, profile = sys.argv[1:]
with open('/usr/lib/decklab/installation.json') as metadata:
    if json.load(metadata)['profile'] != profile:
        raise SystemExit('installed profile differs from the measured package')
files = subprocess.check_output(['dpkg-query', '-L', package], text=True).splitlines()
stats = [os.lstat(path) for path in files if os.path.lexists(path)]
regular = {(s.st_dev, s.st_ino): s.st_blocks * 512 for s in stats if stat.S_ISREG(s.st_mode)}
print(sum(regular.values()))
"""


def measure(image, input_url, digest, source, plan, bps, package, network='none'):
    name = 'decklab-install-bench-' + uuid.uuid4().hex[:12]
    with tempfile.TemporaryDirectory(prefix='decklab-install-bench-') as tmp:
        root = Path(tmp)
        sock = root / 'readonly.sock'
        download = root / 'download'
        download.mkdir(mode=0o755)
        settings = root / 'settings.json'
        config = dict(source.identity, owner=secrets.token_urlsafe(32), url='http://127.0.0.1:18898')
        with readonly_socket(sock, source):
            docker('create', '--network', network, '--name', name, '--mount',
                   f'type=bind,source={sock},target=/tmp/readonly.sock,readonly', '--mount',
                   f'type=bind,source={download},target=/bench,readonly', image, 'sleep', 'infinity')
            try:
                docker('start', name)
                docker('exec', name, 'sh', '-ec', 'test ! -e /usr/lib/decklab; '
                       'test ! -e /run/decklab/collector.sock; test -x /usr/sbin/policy-rc.d; '
                       'code=0; /usr/sbin/policy-rc.d decklab-collector start || code=$?; '
                       'test "$code" = 101 || { echo "seed must deny service startup" >&2; exit 1; }')
                endpoint = None
                if network != 'none':
                    address = docker('inspect', '--format',
                                     '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}', name)
                    endpoint = (str(ipaddress.IPv4Address(address)), 18898)
                    config['browser_url'] = f'http://{endpoint[0]}:{endpoint[1]}'
                else:
                    docker('cp', TOOLS / 'benchmark_archive_reader.py', name + ':/tmp/reader.py')
                settings.write_text(json.dumps(config))
                settings.chmod(0o600)
                docker('cp', settings, name + ':/tmp/settings.json')
                apt = 'apt-get '
                install_timeout = 240
                if plan is not None:
                    install_timeout += sum(planned_deps(plan).values()) * 8 / bps
                    plan_file = root / 'plan'
                    plan_file.write_text(plan)
                    docker('cp', plan_file, name + ':/tmp/plan')
                    docker('cp', TOOLS / 'benchmark_apt_mirror.pl', name + ':/tmp/mirror.pl')
                    docker('exec', name, 'mkdir', '-p', '/tmp/new-cache/partial')
                    docker('exec', '-d', name, 'sh', '-ec',
                           'exec perl /tmp/mirror.pl /tmp/plan /var/cache/apt/archives '
                           '/tmp/port /tmp/receipts "$1" >/tmp/mirror.log 2>&1', 'sh', str(bps))
                    docker('exec', name, 'sh', '-ec', 'for i in $(seq 1 100); do test ! -s /tmp/port || exit 0; '
                           'sleep 0.1; done; echo "APT mirror unavailable; check the seed cache" >&2; exit 1')
                    apt += ('-o Dir::Cache::archives=/tmp/new-cache -o Acquire::http::Pipeline-Depth=0 '
                            '-o Acquire::Retries=0 -o Acquire::http::Proxy=http://127.0.0.1:$(cat /tmp/port)/ ')
                else:
                    # --no-download also stops Jammy APT from acquiring the local
                    # .deb. The prepared dependency plan is empty; disable remote
                    # HTTP acquisitions while still permitting the local file.
                    apt += ('-o Acquire::http::Proxy=http://127.0.0.1:1/ '
                            '-o Acquire::https::Proxy=http://127.0.0.1:1/ -o Acquire::Retries=0 ')
                visible = {}
                with ExitStack() as clients:
                    browser = clients.enter_context(prepared_browser(settings)) if endpoint else None
                    start = time.monotonic_ns()
                    get_installer(input_url, download / 'package.deb', digest)
                    obtained = time.monotonic_ns()
                    docker('exec', '-e', 'DEBIAN_FRONTEND=noninteractive', name, 'sh', '-ec',
                           apt + '-y install /bench/package.deb >/tmp/install.log 2>&1', timeout=install_timeout)
                    installed = time.monotonic_ns()
                    bind = endpoint[0] if endpoint else '127.0.0.1'
                    docker('exec', '-d', name, 'sh', '-ec', START_WEB, 'sh', bind)
                    if browser:
                        navigation = navigate_when_ready(browser, endpoint)
                        # Both prepared clients now run against this installed server.
                        result = check_at_endpoint(config, endpoint)
                        visible = browser_result(browser, source.identity, start, navigation)
                    else:
                        result = json.loads(docker('exec', name, 'python3', '/tmp/reader.py', '/tmp/settings.json'))
                allocated = int(docker('exec', name, 'python3', '-c', DISK_USAGE, package, INSTALL_PROFILES[package]))
                row = dict(download_and_verify_s=(obtained-start)/1e9, apt_s=(installed-obtained)/1e9,
                           start_to_web_archive_s=(result['web_ns']-start)/1e9,
                           start_to_mcp_archive_s=(result['mcp_ns']-start)/1e9, owned_allocated_bytes=allocated,
                           downloaded_bytes=(download / 'package.deb').stat().st_size, **visible)
                if plan is not None:
                    files = dependency_sizes(plan, docker('exec', name, 'cat', '/tmp/receipts'))
                    row.update(os_downloaded_packages=len(files), os_downloaded_bytes=sum(files.values()))
                row['total_downloaded_bytes'] = row['downloaded_bytes'] + row.get('os_downloaded_bytes', 0)
                return row
            finally:
                docker('rm', '-f', name)


def check_package_edition(package, expected):
    """Apply the installer's channel checks to a package without running it."""
    import tarfile

    edition = subprocess.check_output(['dpkg-deb', '-f', str(package), 'DeckLab-Edition'], text=True).strip()
    if edition and edition != expected:
        raise ValueError('package edition differs from the selected channel')
    # Legacy preinst uses the package-owned file list when the control field
    # is absent. Inspect only these entries and the optional consistency marker.
    channel = 'usr/lib/decklab/update-channel.json'
    cli = 'usr/lib/decklab/decklabctl.py'
    marker = 'usr/lib/decklab/release-edition.txt'
    files = set()
    recorded = None
    with subprocess.Popen(['dpkg-deb', '--fsys-tarfile', str(package)], stdout=subprocess.PIPE) as payload:
        with payload.stdout, tarfile.open(fileobj=payload.stdout, mode='r|') as archive:
            for entry in archive:
                name = entry.name.removeprefix('./')
                if name not in (channel, cli, marker):
                    continue
                if name in files or not entry.isfile():
                    raise ValueError('invalid package edition evidence')
                files.add(name)
                if name == marker:
                    if entry.size > 32:
                        raise ValueError('invalid package edition marker')
                    recorded = archive.extractfile(entry).read().rstrip(b'\n')
            # tar readers may stop at the first end marker, before dpkg finishes writing padding.
            while payload.stdout.read(65536):
                pass
        if payload.wait():
            raise ValueError('failed to read package edition evidence')
    if not edition:
        if channel in files:
            edition = 'internal'
        elif cli in files:
            edition = 'community'
    if edition != expected or recorded is not None and recorded != edition.encode():
        raise ValueError('package edition differs from the selected channel')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('baseline', type=Path)
    parser.add_argument('candidate', type=Path)
    parser.add_argument('--image', required=True, help='local Ubuntu Docker seed; pinned by image ID at startup')
    parser.add_argument('--edition', required=True, choices=('internal', 'community'),
                        help='shared edition of both installers')
    parser.add_argument('--dependency-state', choices=('cold', 'prepared'), default='cold')
    parser.add_argument('--rounds', type=int, default=3)
    parser.add_argument('--mbps', type=int, default=100)
    parser.add_argument('--key', required=True)
    parser.add_argument('--serial', required=True)
    parser.add_argument('--archive', required=True)
    parser.add_argument('--offset', type=int, required=True)
    parser.add_argument('--line-sha256', help='expected SHA-256 of the selected nonempty UTF-8 line')
    parser.add_argument('--chromium', action='store_true',
                        help='also measure first visible archive line in a fresh browser; requires --line-sha256')
    endpoint = parser.add_mutually_exclusive_group(required=True)
    endpoint.add_argument('--backend-url', help='authorized collector HTTPS origin')
    endpoint.add_argument('--socket', type=Path, help='authorized local collector socket')
    parser.add_argument('--token-file', type=Path, help='backend bearer token file; only used with HTTPS')
    parser.add_argument('--ca', type=Path, help='collector CA certificate for HTTPS')
    parser.add_argument('--output', required=True, type=Path, help='new JSON samples file')
    args = parser.parse_args()
    packages = [args.baseline.resolve(), args.candidate.resolve()]
    if args.rounds < 1 or not 1 <= args.mbps <= 100000 or args.offset < 0:
        parser.error('expected positive rounds and bandwidth and a nonnegative archive offset')
    if args.line_sha256 and not re.fullmatch('[a-f0-9]{64}', args.line_sha256):
        parser.error('expected a lowercase SHA-256')
    if args.chromium and not args.line_sha256:
        parser.error('--chromium requires --line-sha256 for an independently verified board output line')
    if (not args.archive or args.archive in ('.', '..') or Path(args.archive).name != args.archive
            or not args.key.strip() or not args.serial.strip()):
        parser.error('choose one board key, serial and archive filename')
    if bool(args.backend_url) != bool(args.token_file) or (args.socket and args.ca):
        parser.error('--backend-url requires --token-file; --ca belongs to HTTPS only')
    if packages[0].name == packages[1].name:
        parser.error('choose distinct filenames for the baseline and candidate')
    try:
        if args.backend_url:
            link = BackendLink(args.backend_url, args.token_file.read_text().strip(), args.ca)
            connect = link.connection
        else:
            def connect():
                return UnixHTTPConnection(str(args.socket), timeout=10)
        source = PinnedArchive(connect, args.key, args.serial, args.archive, args.offset, args.line_sha256,
                               browser=args.chromium)
        image = docker('image', 'inspect', '--format', '{{.Id}}', args.image)
        plans, digests, package_names = {}, {}, {}
        for p in packages:
            package = subprocess.check_output(['dpkg-deb', '-f', str(p), 'Package'], text=True).strip()
            if package not in INSTALL_PROFILES:
                raise ValueError('use a full DeckLab package or a light DeckLab station package')
            package_names[p] = package
            check_package_edition(p, args.edition)
            plan = apt_plan(image, p)
            deps = planned_deps(plan)
            if args.dependency_state == 'prepared' and deps:
                raise ValueError('prepared image still needs system dependencies')
            plans[p] = plan if args.dependency_state == 'cold' else None
            digests[p] = file_digest(p)
        row_common = dict(image_id=image, http_limit_bps=args.mbps * 1_000_000, key=args.key,
                          serial=args.serial, connection_id=source.connection, archive=args.archive,
                          anchor=args.offset, utf8_bytes=source.identity['utf8_bytes'],
                          web_and_mcp_line_sha256=source.digest, edition=args.edition,
                          dependency_state=args.dependency_state)
        routes = dict(zip(('/baseline.deb', '/candidate.deb'), packages))
        rows = []
        # Claim the destination before starting. Each completed sample survives later failures.
        with args.output.open('x') as f:
            f.write('[]\n')
        with fixture_network(args.chromium) as network, installer_source(routes, row_common['http_limit_bps']) as base_url:
            for round_number in range(1, args.rounds + 1):
                order = list(routes.items())
                if round_number % 2 == 0:
                    order.reverse()
                for route, p in order:
                    print(f'round {round_number}/{args.rounds}: {p.name}', file=sys.stderr, flush=True)
                    load_start = os.getloadavg()[0]
                    row = measure(image, base_url + route, digests[p], source, plans[p],
                                  row_common['http_limit_bps'], package_names[p], network)
                    if source.device()[0]['connection_id'] != source.connection:
                        raise ValueError('board reconnected during the measurement')
                    rows.append(dict(row_common, **row, round=round_number, package=p.name,
                                     install_profile=INSTALL_PROFILES[package_names[p]],
                                     package_sha256=digests[p], host_load1_start=load_start,
                                     host_load1_end=os.getloadavg()[0]))
                    with tempfile.NamedTemporaryFile(mode='w', dir=args.output.parent,
                                                     delete=False) as out:
                        json.dump(rows, out, indent=2)
                        out.write('\n')
                    Path(out.name).replace(args.output)
        result = summarize(rows, packages[0].name, packages[1].name, allow_profile_change=True)
        print(json.dumps(result, indent=2))
    except (OSError, ValueError, RuntimeError, KeyError, subprocess.SubprocessError, CheckFailed) as error:
        parser.exit(1, str(error) + '\n')
    except HTTPException:
        parser.exit(1, 'collector returned an invalid HTTP response\n')


if __name__ == '__main__':
    main()
