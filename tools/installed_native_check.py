"""Additional assertions for the isolated Debian package acceptance container."""
import base64
from contextlib import contextmanager
import importlib.util
import json
import os
from pathlib import Path
import py_compile
import re
import shutil
import stat
import subprocess
import sys

ROOT = Path('/usr/lib/decklab')
GATEWAY = ROOT / 'decklab-mcp-gateway'
TERMINAL = ROOT / 'terminal-worker/decklab-terminal-worker'
DESKTOP = ROOT / 'desktop-worker/decklab-mcp-worker'
LAUNCHERS = {
    'decklab-collector': 'station-collector', 'decklab-backend': 'station-backend',
    'decklab-web': 'station-web', 'decklab-control': 'station-web',
    'decklab-admin': 'station-admin', 'decklabctl': 'station-cli',
    'decklab-access': 'station-access', 'decklab-update': 'update',
    'decklab-web-update': 'update-web', 'decklab-demo': 'demo',
}


def package_field(package, field):
    return subprocess.check_output(['dpkg-deb', '-f', str(package), field], text=True).strip()


def assert_dependencies(package):
    for field in ('Depends', 'Recommends', 'Pre-Depends'):
        value = package_field(package, field)
        assert not re.search(r'\b(?:lib)?python[0-9.-]*\b', value, re.I), (field, value)


@contextmanager
def isolated_driver():
    """Keep Python solely for the test driver. Remove all system launch paths.

    This is safe only inside the dedicated, disposable Docker fixture. The
    legacy package needs its interpreter back before a real dpkg downgrade.
    """
    if (not Path('/.dockerenv').is_file() or os.geteuid() != 0
            or not Path('/tmp/decklab.deb').is_file() or not Path('/tmp/check.py').is_file()):
        raise RuntimeError('requires a disposable DeckLab acceptance container')
    binary = Path(sys.executable).resolve(strict=True)
    assert binary.parent == Path('/usr/bin') and re.fullmatch(r'python3\.[0-9]+', binary.name)
    driver = binary.with_name('.decklab-container-test-driver')
    assert not driver.exists() and not driver.is_symlink()
    binary.rename(driver)
    try:
        for name in ('python', 'python3', binary.name):
            assert not shutil.which(name), 'system interpreter still available: ' + name
        assert not any(path.is_file() and os.access(path, os.X_OK)
                       for path in Path('/usr/bin').glob('python[0-9]*'))
        yield str(driver)
    finally:
        assert not binary.exists(), 'native install unexpectedly added a Python interpreter'
        driver.rename(binary)


def trusted_executable(path):
    info = path.lstat()
    assert stat.S_ISREG(info.st_mode) and info.st_uid == 0 and not info.st_mode & 0o022, path
    assert os.access(path, os.X_OK), path
    with path.open('rb') as stream:
        assert stream.read(4) == b'\x7fELF', path


def check_payload(root):
    for path in root.rglob('*'):
        assert path.suffix.lower() not in ('.py', '.pyc', '.pyo', '.pyz', '.whl', '.pyd'), path
        assert not re.match(r'(?:lib)?python(?:[0-9.]|$)', path.name, re.I), path
    assert not (root / 'mcp-runtime').exists(), 'obsolete runtime was retained'


def installed_layout(version):
    check_payload(ROOT)
    trusted_executable(GATEWAY)
    trusted_executable(TERMINAL)
    metadata = json.loads((ROOT / 'installation.json').read_bytes())
    assert metadata['web_runtime'] == 'go-v1' and metadata['terminal_engine'] == 'go'
    assert metadata['version'] == version
    for name, command in LAUNCHERS.items():
        path = Path('/usr/bin') / name
        script = path.read_text()
        assert os.access(path, os.X_OK) and 'python' not in script.lower(), name
        assert 'exec ' + str(GATEWAY) + ' ' + command + ' ' in script, name
    assert 'station-agent --socket' in Path('/usr/bin/decklab-control').read_text()
    print('PASS: no Python payload or runtime, native station commands and exact Debian version', flush=True)
    return metadata


def flash_materials(metadata, environment):
    assert not environment.get('DECKLAB_FLASH_EXECUTOR') and not environment.get('DECKLAB_FLASH_LOADERS')
    executor = Path('/usr/libexec/decklab/decklab-flash')
    manifest = ROOT / 'flash-loaders/manifest.json'
    assert Path(metadata['flash_executor']) == executor and Path(metadata['ram_loaders']) == manifest
    trusted_executable(executor)
    assert str(executor) in Path('/usr/bin/decklab-collector').read_text()
    assert 'k3' in json.loads(manifest.read_text())['families']
    print('PASS: bundled flashing executor, default launcher path and RAM materials', flush=True)


def desktop_layout():
    trusted_executable(DESKTOP)
    check_payload(DESKTOP.parent)
    descriptor = json.loads((DESKTOP.parent / 'runtime-manifest.json').read_bytes())
    assert descriptor['schema'] == 3 and descriptor['role'] == 'desktop-worker'
    assert descriptor['platform'] == 'linux-amd64' and descriptor['go_version']
    assert descriptor['executable'] == DESKTOP.name


def stale_cache(legacy=False):
    """Leave a timestamp-valid .185 bytecode file to be retired by postinst."""
    target = ROOT / 'decklab_core/version.py'
    stale = b"__version__ = '0.0.0'\n"
    source = Path('/tmp/previous-version.py')
    if legacy:
        assert target.is_file()
        stale = stale.ljust(target.stat().st_size, b' ')
    source.write_bytes(stale)
    if legacy:
        ns = target.stat().st_mtime_ns
        os.utime(source, ns=(ns, ns))
    cached = Path(importlib.util.cache_from_source(str(target)))
    py_compile.compile(str(source), cfile=str(cached), dfile=str(target), doraise=True,
                       invalidation_mode=py_compile.PycInvalidationMode.TIMESTAMP)
    assert cached.is_file()
    if legacy:
        version = subprocess.check_output([sys.executable, '-c',
            'from decklab_core import __version__; print(__version__)'], cwd=ROOT, text=True)
        assert version.strip() == '0.0.0', 'stale bytecode fixture did not reproduce'
    return cached


def terminal_probe(executable):
    with subprocess.Popen([str(executable)], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as worker:
        try:
            def call(number, sid, action, **fields):
                worker.stdin.write(json.dumps(dict(fields, id=number, sid=sid, action=action)).encode() + b'\n')
                worker.stdin.flush()
                answer = json.loads(worker.stdout.readline())
                assert answer['id'] == number and not answer.get('error')
                return answer['result']

            call(1, 'first', 'create', kind='ssh', cols=120, rows=32)
            data = base64.b64encode(b'\x1b[32766;32766H\x1b[6n').decode()
            result = call(2, 'first', 'feed', data=data, live=True, off=21)
            assert result['replies'] == ['\x1b[32;120R']
            snapshot = call(3, 'first', 'snapshot')
            call(4, 'second', 'create', kind='ssh', cols=80, rows=24)
            restored = call(5, 'second', 'restore', snapshot=snapshot)
            assert restored['geometry'] == {'cols': 120, 'rows': 32} and restored['off'] == 21
            call(6, 'first', 'dispose')
            call(7, 'second', 'dispose')
            worker.stdin.close()
            assert worker.wait(timeout=5) == 0
        finally:
            if worker.poll() is None:
                worker.kill()
    print('PASS: installed canonical terminal parser, replies and restored snapshot', flush=True)


def backend_demo(base, account, environment, start, stop):
    import secrets
    import ssl
    import tempfile
    import time
    from urllib.error import HTTPError
    from urllib.request import Request, urlopen

    with tempfile.TemporaryDirectory(dir=base) as directory:
        os.chown(directory, account.pw_uid, account.pw_gid)
        cert = str(Path(directory) / 'demo.crt')
        key = str(Path(directory) / 'demo.key')
        subprocess.run(['runuser', '-u', 'decklab', '--', 'openssl', 'req', '-x509', '-newkey', 'rsa:2048',
                        '-nodes', '-days', '1', '-subj', '/CN=localhost', '-addext', 'subjectAltName=IP:127.0.0.1',
                        '-keyout', key, '-out', cert], check=True, stderr=subprocess.DEVNULL)
        token = secrets.token_hex(32)
        env = dict(environment, DECKLAB_BASE=directory, DECKLAB_BACKEND_CERT=cert,
                   DECKLAB_BACKEND_KEY=key, DECKLAB_BACKEND_TOKEN=token)
        process = start('/usr/bin/decklab-backend', '--demo', '--bind', '127.0.0.1', '--port', '18899', env=env)
        try:
            tls = ssl.create_default_context(cafile=cert)
            url = 'https://127.0.0.1:18899/api/devices'
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline and process.poll() is None:
                try:
                    with urlopen(Request(url, headers={'Authorization': 'Bearer ' + token}),
                                 timeout=2, context=tls) as response:
                        assert len(json.load(response)['devices']) == 3
                    break
                except OSError:
                    time.sleep(.1)
            else:
                raise AssertionError('standalone simulated backend did not start')
            try:
                urlopen(url, context=tls, timeout=2)
            except HTTPError as error:
                assert error.code == 401
            else:
                raise AssertionError('backend accepted an unauthenticated request')
        finally:
            stop(process, clean=True)


if __name__ == '__main__':
    terminal_probe(TERMINAL)
