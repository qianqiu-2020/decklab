"""Runs only inside the private mount, process and network namespaces of test_package."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import time
import unittest
from urllib.error import HTTPError, URLError
from urllib.request import Request, build_opener

CODE = Path('/usr/lib/decklab')
STATE = Path('/state')
ASSETS = Path('/var/lib/decklab-web-assets')
VERSION = '1.90.1'


class IsolatedStation(unittest.TestCase):
    def test_native_station(self):
        # Fail closed if someone invokes this test helper outside the sandbox.
        self.assertTrue(Path('/tester/isolated').is_file())
        self.assertFalse(Path('/sys/bus').exists())
        self.assertFalse(Path('/dev/serial').exists())
        self.assertIsNone(shutil.which('python3'))
        self.assertIsNone(shutil.which('node'))
        os.umask(0o022)
        self.check_welcome()

        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        collector_socket = Path('/run/decklab/collector.sock')
        agent_socket = Path('/run/decklab-agent-runner/control.sock')
        for path in (collector_socket, agent_socket):
            path.parent.mkdir(mode=0o700)
        owner = 'packaged-station-test-password'
        opener = build_opener()
        opener.addheaders.append(('Authorization', 'Bearer ' + owner))
        urlopen = opener.open
        env = dict(os.environ, DECKLAB_BASE=str(STATE),
                   DECKLAB_STATIC=str(CODE), DECKLAB_SOCKET=str(collector_socket),
                   DECKLAB_BY_PATH='/empty-ports', DECKLAB_PORT=str(port), DECKLAB_BIND='127.0.0.1',
                   DECKLAB_DEVICE_AGENT_KEY='', DECKLAB_MCP_ENABLED='1', DECKLAB_HTTPS_PORT='0',
                   DECKLAB_AUTH_TOKEN=owner)
        collector = subprocess.Popen(['decklab-collector'], cwd=CODE, env=env,
                                     stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        control = runner = None

        hint = Path('/run/decklab-web/listener')
        hint.parent.mkdir(mode=0o755)

        def start_control(password=owner):
            web_env = dict(env, RUNTIME_DIRECTORY=str(hint.parent), DECKLAB_AUTH_TOKEN=password)
            return subprocess.Popen(['decklab-web', '--agent-socket', str(agent_socket)], cwd=CODE, env=web_env,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, umask=0o007)

        def stop(process):
            if process is None:
                return
            process.terminate()
            try:
                process.wait(timeout=8)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=2)

        try:
            for _ in range(50):
                if collector_socket.exists():
                    break
                if collector.poll() is not None:
                    self.fail(collector.stdout.read().decode())
                time.sleep(.05)
            else:
                self.fail('collector socket did not start')
            collector_pid = collector.pid
            duplicate = subprocess.run(
                ['decklab-collector'], cwd=CODE, env=env,
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=5)
            self.assertNotEqual(duplicate.returncode, 0)
            self.assertIn('another collector already owns this runtime data directory', duplicate.stdout)
            self.assertIsNone(collector.poll(), 'duplicate launch must not disturb the live collector')
            runner = subprocess.Popen(['decklab-control',
                                       '--serve-agent', str(agent_socket)], cwd=CODE, env=env,
                                      stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            for _ in range(50):
                if agent_socket.exists():
                    break
                if runner.poll() is not None:
                    self.fail(runner.stdout.read().decode())
                time.sleep(.05)
            else:
                self.fail('Agent execution socket did not start')
            url = 'http://127.0.0.1:%d' % port
            # There is no graphical session in this namespace. Exercise both
            # launch targets using the real packaged Web and its ephemeral port.
            control = start_control(password='')
            self.assertEqual(subprocess.check_output(['decklab-open', '--setup-only'], text=True, timeout=18),
                             url + '/setup\n')
            self.assertEqual(hint.read_text(), '127.0.0.1:%d\n' % port)
            self.assertEqual(hint.stat().st_mode & 0o777, 0o644)
            stop(control)
            control.stdout.close()
            self.assertFalse(hint.exists())
            control = start_control()
            failed_request = ''
            for _ in range(50):
                try:
                    with urlopen(url + '/api/devices', timeout=.5) as response:
                        devices = json.load(response)['devices']
                    break
                except (URLError, TimeoutError) as error:
                    failed_request = str(error)
                    if isinstance(error, HTTPError):
                        with error:
                            failed_request += ': ' + error.read(4096).decode(errors='replace')
                    if control.poll() is not None:
                        self.fail(control.stdout.read().decode())
                    time.sleep(.05)
            else:
                stop(control)
                stop(collector)
                self.fail('isolated service did not start\n' + failed_request + '\n'
                          + control.stdout.read().decode(errors='replace')
                          + collector.stdout.read().decode(errors='replace'))
            with urlopen(url + '/api/device-agent') as response:
                self.assertFalse(json.load(response)['configured'])
            with urlopen(url + '/healthz') as response:
                web_health = json.load(response)
                self.assertEqual(web_health['version'], VERSION)
                self.assertFalse(web_health.get('web_assets_supported'))
                self.assertFalse(web_health.get('web_runtime_supported'))
            with urlopen(url + '/api/access') as response:
                web_access = json.load(response)
                self.assertTrue(web_access['mcp_enabled'])
                self.assertEqual(web_access['package_version'], VERSION)
            self.assertEqual(subprocess.check_output(['decklab-open'], text=True, timeout=5), url + '/\n')
            self.assertEqual(subprocess.check_output(['decklab-open', '--setup-only'], text=True, timeout=5), '')
            self.assertEqual([(d['key'], d['serial'], d['state']) for d in devices],
                             [('test-board', 'TEST-SERIAL', 'offline')])
            for route in ('/decklabctl.py', '/serialctl.py', '/client-downloads.json',
                          '/skills/decklab-board/SKILL.md', '/decklab_mcp.py', '/requirements-mcp.txt', '/pyproject.toml'):
                with self.assertRaises(HTTPError) as removed:
                    urlopen(url + route)
                self.assertEqual(removed.exception.code, 404)
                removed.exception.close()
            share = Request(url + '/api/agent-share',
                            data=json.dumps({'scope': 'device', 'serial': 'TEST-SERIAL'}).encode(),
                            headers={'Content-Type': 'application/json'})
            with urlopen(share) as response:
                grant = json.load(response)
            scoped = Request(url + '/api/devices', headers={'Authorization': 'Bearer ' + grant['token']})
            with urlopen(scoped) as response:
                self.assertEqual(json.load(response)['devices'][0]['serial'], 'TEST-SERIAL')
            with urlopen(url + '/api/health') as response:
                first_health = json.load(response)
            self.assertEqual(first_health['role'], 'collector')
            self.assertEqual(first_health['version'], VERSION)
            self.assertEqual(first_health['pid'], collector_pid)
            for name in ('i18n.js', 'ui-common.js', 'app.js', 'board-tests.js', 'flashing.js', 'serial-progress.js'):
                with urlopen(url + '/static/' + name) as response:
                    self.assertIn('no-cache', response.headers['Cache-Control'])
                    self.assertEqual(response.read(), (CODE / 'static' / name).read_bytes())
            with urlopen(url + '/static/icons.svg') as response:
                self.assertIn('image/svg+xml', response.headers['Content-Type'])
                self.assertIn('no-cache', response.headers['Cache-Control'])
                sprite = response.read()
                self.assertIn(b'id="i-terminal"', sprite)
                self.assertIn(b'id="i-transfer"', sprite)
            for asset, mime, signature in (('decklab.svg', 'image/svg+xml', b'<svg'),
                                            ('decklab.png', 'image/png', b'\x89PNG')):
                with urlopen(url + '/static/' + asset) as response:
                    self.assertIn(mime, response.headers['Content-Type'])
                    self.assertIn('no-cache', response.headers['Cache-Control'])
                    self.assertTrue(response.read().startswith(signature))
            for route, expected in (('/registry.sqlite3', 404), ('/vendor/%2e%2e/decklab.py', 400)):
                with self.assertRaises(HTTPError) as error:
                    urlopen(url + route)
                self.assertEqual(error.exception.code, expected, route)
                error.exception.close()
            cli = subprocess.run(['decklabctl', '--url', url, 'devices'],
                                 env=dict(os.environ, DECKLAB_TOKEN=owner),
                                 capture_output=True, text=True, timeout=5)
            self.assertEqual(cli.returncode, 0, cli.stdout + cli.stderr)
            self.assertEqual(json.loads(cli.stdout)['devices'][0]['key'], 'test-board')
            stop(control)
            control.stdout.close()
            self.assertFalse(hint.exists())
            control = start_control()
            for _ in range(50):
                try:
                    with urlopen(url + '/api/devices', timeout=.5) as response:
                        restarted = json.load(response)['devices']
                    break
                except (URLError, TimeoutError):
                    time.sleep(.05)
            else:
                self.fail('control plane did not restart')
            self.assertEqual(subprocess.check_output(['decklab-open'], text=True, timeout=5), url + '/\n')
            with urlopen(scoped) as response:
                self.assertEqual(json.load(response)['devices'][0]['serial'], 'TEST-SERIAL')
            self.assertIsNone(collector.poll(), 'collector must survive control restart')
            self.assertIsNone(runner.poll(), 'the Agent runner must survive control restart')
            with urlopen(url + '/api/visual-case-catalog') as response:
                self.assertEqual(json.load(response)['cases'][0]['id'], 'SCREEN')
            self.assertEqual(collector.pid, collector_pid)
            self.assertEqual(restarted[0]['key'], 'test-board')
            with urlopen(url + '/api/health') as response:
                second_health = json.load(response)
            self.assertEqual(second_health['pid'], first_health['pid'])
            self.assertEqual(second_health['started'], first_health['started'])

            def restart_web():
                nonlocal control
                stop(control)
                control.stdout.close()
                control = start_control()
                for _ in range(60):
                    try:
                        with urlopen(url + '/healthz', timeout=.5) as response:
                            health = json.load(response)
                        break
                    except (URLError, TimeoutError):
                        if control.poll() is not None:
                            self.fail(control.stdout.read().decode())
                        time.sleep(.05)
                else:
                    self.fail('isolated Web service did not restart')
                self.assertEqual(health['version'], VERSION)
                self.assertIsNone(health.get('web_assets'))
                with urlopen(url + '/index.html') as response:
                    self.assertEqual(response.read(), (CODE / 'index.html').read_bytes())
                for route in ('/decklabctl.py', '/serialctl.py', '/client-downloads.json'):
                    with self.assertRaises(HTTPError) as removed:
                        urlopen(url + route)
                    self.assertEqual(removed.exception.code, 404)
                    removed.exception.close()
                with urlopen(url + '/api/health') as response:
                    self.assertEqual(json.load(response)['pid'], collector_pid)
                self.assertIsNone(runner.poll())
                call = Request(url + '/mcp', data=json.dumps({
                    'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                    'params': {'name': 'get_workbench_access', 'arguments': {}},
                }).encode(), headers={'Authorization': 'Bearer ' + grant['token'],
                                     'Content-Type': 'application/json',
                                     'Accept': 'application/json, text/event-stream',
                                     'MCP-Protocol-Version': '2025-11-25'})
                with urlopen(call, timeout=8) as response:
                    access = json.load(response)['result']['structuredContent']
                self.assertIsNone(access.get('web_component_version'))
                self.assertEqual(access['package_version'], VERSION)
                self.assertEqual(access['grant_scope'], 'device')

            # A previous selection belongs to the old package. Preserve it for rollback.
            digest = self.previous_slot()
            old = ASSETS / 'slots' / digest
            selection = ASSETS / 'selection.json'
            state = json.dumps({'active': digest, 'previous': None})
            selection.write_text(state)
            restart_web()
            self.assertEqual(selection.read_text(), state)
            self.assertEqual((old / 'index.html').read_bytes(), b'previous static page')
        finally:
            stop(control)
            stop(runner)
            stop(collector)
            if control and control.stdout:
                control.stdout.close()
            if runner and runner.stdout:
                runner.stdout.close()
            collector.stdout.close()

    def previous_slot(self):
        # Match the native 1.19.187 slot format, including its full static file list.
        files = '''index.html static/app.js static/i18n.js static/ui-common.js static/flashing.js
            static/board-tests.js static/serial-progress.js static/root-ssh-policy.sh static/app.css
            static/decklab.svg static/decklab.png static/icons.svg static/icons-LICENSE.txt
            static/wiring/com260-header.png static/wiring/pico-overview.png static/wiring/pico-uart.png
            static/wiring/muse-pi-pro.jpg static/wiring/controller-slots.png
            vendor/markdown-it/markdown-it.min.js vendor/preact/preact.umd.js vendor/xterm.js vendor/xterm.css
            vendor/addon-fit.js vendor/ace/ace.js vendor/ace/mode-json.js vendor/ace/mode-yaml.js
            vendor/ace/theme-github.js vendor/ace/theme-tomorrow_night.js vendor/novnc/source.json'''.split()
        files.extend('vendor/novnc/' + name for name in json.loads((CODE / 'vendor/novnc/source.json').read_bytes())['files'])
        digest = hashlib.sha256(b'previous static page').hexdigest()
        target = ASSETS / 'slots' / digest
        hashes = {}
        for name in files:
            data = b'previous static page' if name == 'index.html' else (CODE / name).read_bytes()
            path = target / name
            path.parent.mkdir(exist_ok=True, parents=True)
            path.write_bytes(data)
            hashes[name] = hashlib.sha256(data).hexdigest()
        manifest = dict(schema=1, component='linux-web-assets', station_version=VERSION, version='1.90.2',
                        archive_sha256=digest, files=hashes, edition=(CODE / 'release-edition.txt').read_text().strip(),
                        collector_build_id=(CODE / '.collector-build-id').read_text().strip(),
                        agent_build_id=(CODE / '.agent-build-id').read_text().strip())
        (target / 'web-assets-manifest.json').write_text(json.dumps(manifest))
        return digest

    def check_welcome(self):
        config = Path('/etc/decklab/decklab.env')
        original = config.read_bytes()
        try:
            env = 'DECKLAB_BASE=/state\nDECKLAB_PORT=9123\nDECKLAB_BIND=0.0.0.0\n'
            command = [CODE / 'decklab-mcp-gateway', 'station-welcome']
            public = 'DECKLAB_PUBLIC_ORIGIN=https://station.example.test\n'
            for contents in (env, env + public):
                config.write_text(contents)
                addresses = subprocess.check_output(command, text=True)
                self.assertIn('decklab-open', addresses)
                self.assertIn('http://127.0.0.1:9123/setup', addresses)
                self.assertNotIn('station.example.test', addresses)
                self.assertNotIn('LAN:', addresses)
            config.write_text(env + public + 'DECKLAB_AUTH_TOKEN=fixture-password\n')
            addresses = subprocess.check_output(command, text=True)
            self.assertIn('https://station.example.test/', addresses)
            self.assertNotIn('http://', addresses)
            self.assertNotIn('fixture-password', addresses)
        finally:
            config.write_bytes(original)


if __name__ == '__main__':
    unittest.main()
