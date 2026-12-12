"""MCP worker lifecycle and public single-port access; no real serial devices."""
import asyncio
import importlib.util
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import sys
import queue
import shutil
import socket
import subprocess
import tempfile
import threading
import time
import unittest
from unittest import mock
from types import SimpleNamespace
from urllib.error import HTTPError
from urllib.request import Request, urlopen

import decklab_mcp
from decklab_core.mcp_host import LOG_LIMIT, MCPHost, _WorkerLog, local_control_url
from test_connection_access import protected_connection, api_request


class IsolatedMCPHostTestCase(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix='decklab-mcp-test-')
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.base_patch = mock.patch('decklab_core.mcp_host.BASE', str(self.directory))
        self.base_patch.start()
        self.addCleanup(self.base_patch.stop)
        environment = mock.patch.dict(os.environ, {'DECKLAB_BASE': str(self.directory),
            'DECKLAB_MCP_ENABLED': '1', 'DECKLAB_MCP_PYTHON': ''})
        environment.start()
        self.addCleanup(environment.stop)


class MCPHostTests(IsolatedMCPHostTestCase):
    def test_proxy_diagnostics_are_bounded_and_separate_from_startup_errors(self):
        host = MCPHost('http://localhost')
        host.note_proxy('busy', 'ping', 429, 0, 'owner')
        log = host._log = _WorkerLog(host._log_path)
        self.addCleanup(log.close)
        log.write('startup error')
        with mock.patch('decklab_core.mcp_host.time.monotonic', side_effect=[0, 1, 2, 10]):
            for _ in range(3):
                host.note_proxy('busy', 'ping\nBearer private', 429, 0, 'owner')
            host.note_proxy('busy', 'tools/list', 429, .25, '0123abcd')
        with mock.patch.object(log, 'write', side_effect=RuntimeError):
            host.note_proxy('listen-rejected', 'subscriptions/listen', 200, 0, 'owner')
        self.assertEqual(log.close(), 'startup error')
        data = log.path.read_text(encoding='utf-8')
        self.assertEqual(data.count('MCP proxy busy'), 2)
        self.assertIn('method=other caller=owner', data)
        self.assertIn('method=tools/list caller=0123abcd', data)
        self.assertNotIn('private', data)
        self.assertIn('省略 2 次', data)

    def test_demo_gateway_is_explicit_and_does_not_change_other_hosts(self):
        gateway = self.directory / 'decklab-mcp-gateway'
        with mock.patch.dict(os.environ, DECKLAB_MCP_PYTHON=sys.executable), \
                mock.patch.object(sys, 'frozen', False, create=True):
            demo = MCPHost('http://127.0.0.1:9', demo_gateway=gateway)
            self.assertEqual(demo._native_gateway(), gateway)
            self.assertIsNone(MCPHost('http://127.0.0.1:9')._native_gateway())

    def test_web_component_still_resolves_the_installed_worker(self):
        from decklab_core import mcp_host

        copied = self.directory / 'web-component' / 'decklab_core' / 'mcp_host.py'
        copied.parent.mkdir(parents=True)
        shutil.copyfile(mcp_host.__file__, copied)
        spec = importlib.util.spec_from_file_location('decklab_core.component_mcp_host_fixture', copied)
        mounted = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mounted)

        self.assertNotEqual(mounted.CODE_ROOT, copied.parents[1])
        self.assertEqual(mounted.CODE_ROOT, mcp_host.CODE_ROOT)
        worker = mcp_host.CODE_ROOT / 'decklab-mcp-gateway'
        with mock.patch.object(mounted.native_binary, 'bundled_gateway', return_value=worker) as resolve:
            self.assertEqual(mounted.MCPHost('http://127.0.0.1:9')._native_gateway(), worker)
        resolve.assert_called_once_with(mcp_host.CODE_ROOT)

    def test_background_failure_is_shared_by_first_callers(self):
        release = self.directory / 'finish-startup'
        program = ('import pathlib,sys,time\n'
                   'while not pathlib.Path(sys.argv[1]).exists(): time.sleep(.01)\n'
                   'print("MCP SDK import failed", flush=True)\nsys.exit(23)')
        host = MCPHost('http://127.0.0.1:9', startup_timeout=8, background_start=True)
        with mock.patch.object(host, '_native_gateway', return_value=None), mock.patch.object(
                host, '_command', return_value=[sys.executable, '-c', program, str(release)]) as command, host:
            with ThreadPoolExecutor(max_workers=3) as executor:
                target = executor.submit(lambda: host.target)
                initial_access = executor.submit(host.snapshot)
                second_target = executor.submit(lambda: host.target)
                release.touch()
                self.assertIsNone(target.result(timeout=5))
                self.assertIsNone(second_target.result(timeout=5))
                access = initial_access.result(timeout=5)
            self.assertFalse(access['mcp_enabled'])
            self.assertIn('依赖加载失败（退出码 23）', access['mcp_error'])
            self.assertEqual(host.snapshot(), access)
            command.assert_called_once()

    def test_close_interrupts_initial_readiness_and_reaps_worker(self):
        spawned = threading.Event()
        host = MCPHost('http://127.0.0.1:9', startup_timeout=30, background_start=True)
        with mock.patch.object(host, '_native_gateway', return_value=None), mock.patch.object(
                host, '_command', return_value=[sys.executable, '-c', 'import time; time.sleep(60)']) as command:
            # Capture the actual child only after Popen has assigned host.process.
            original = _WorkerLog.attach
            def attach(log, stream):
                spawned.set()
                return original(log, stream)
            with mock.patch.object(_WorkerLog, 'attach', attach), host:
                self.assertTrue(spawned.wait(timeout=4))
                child = host.process
                with ThreadPoolExecutor() as executor:
                    shutdown = executor.submit(host.close)
                    shutdown.result(timeout=4)
                self.assertIsNotNone(child.poll())
                self.assertIsNone(host.target)
                self.assertFalse(host.snapshot()['mcp_enabled'])
                self.assertIsNone(host._temporary)
                self.assertIsNone(host._bridge)
                self.assertIsNone(host._log)
                command.assert_called_once()

    def test_local_callback_reaches_specific_bind_addresses_and_formats_ipv6(self):
        for address, expected in ((('0.0.0.0', 8898), 'http://127.0.0.1:8898'),
                                  (('127.0.0.2', 9001), 'http://127.0.0.2:9001'),
                                  (('192.0.2.98', 8898), 'http://192.0.2.98:8898'),
                                  (('::', 8898, 0, 0), 'http://[::1]:8898'),
                                  (('2001:db8::1', 8898, 0, 0), 'http://[2001:db8::1]:8898')):
            self.assertEqual(local_control_url(SimpleNamespace(server_address=address)), expected)

    def test_disabled_worker_does_not_spawn_or_require_the_sdk(self):
        with mock.patch.dict(os.environ, {'DECKLAB_MCP_ENABLED': '0'}), \
                mock.patch('decklab_core.mcp_host.subprocess.Popen') as spawn:
            with MCPHost('http://127.0.0.1:8898') as host:
                self.assertIsNone(host.target)
                self.assertEqual(host.snapshot(), {'mcp_enabled': False, 'mcp_url': '/mcp',
                                                   'mcp_error': '服务端 MCP 已停用'})
            spawn.assert_not_called()

    def test_early_exit_is_reported_without_stopping_control(self):
        host = MCPHost('http://127.0.0.1:8898', startup_timeout=2)
        with mock.patch.object(host, '_command', return_value=[sys.executable, '-c', 'raise SystemExit(23)']):
            with host:
                self.assertFalse(host.snapshot()['mcp_enabled'])
                self.assertIn('工作进程提前退出（退出码 23）', host.snapshot()['mcp_error'])
                self.assertIn(str(self.directory / 'mcp-worker.log'), host.snapshot()['mcp_error'])
                self.assertIsNone(host.target)
                self.assertIn('exited with code 23', (self.directory / 'mcp-worker.log').read_text())
            self.assertIsNone(host.process)
            self.assertIsNone(host._temporary)

    def test_dependency_error_is_logged_privately_without_exposing_tokens_to_ui(self):
        program = ('import sys; '
                   'print("ModuleNotFoundError: mcp Bearer hidden-token decklab-ag-secret", file=sys.stderr); '
                   'raise SystemExit(1)')
        host = MCPHost('http://127.0.0.1:8898', startup_timeout=2)
        with mock.patch.object(host, '_command', return_value=[sys.executable, '-c', program]), host:
            self.assertIn('依赖加载失败（退出码 1）', host.error)
            self.assertNotIn('ModuleNotFoundError', host.error)
            log = (self.directory / 'mcp-worker.log').read_text()
            self.assertIn('ModuleNotFoundError', log)
            self.assertNotIn('hidden-token', log)
            self.assertNotIn('decklab-ag-secret', log)
            if os.name != 'nt':
                self.assertEqual((self.directory / 'mcp-worker.log').stat().st_mode & 0o777, 0o600)

    def test_adapter_missing_sdk_diagnostic_is_classified_as_dependency_failure(self):
        message = decklab_mcp.sdk_unavailable_message()
        program = 'import sys; print(sys.argv[1], file=sys.stderr); raise SystemExit(1)'
        host = MCPHost('http://127.0.0.1:8898', startup_timeout=2)
        with mock.patch.object(host, '_command', return_value=[sys.executable, '-c', program, message]), host:
            self.assertIn('依赖加载失败（退出码 1）', host.error)
            self.assertIn('MCP SDK import failed', (self.directory / 'mcp-worker.log').read_text())

    def test_source_entry_point_does_not_follow_custom_static_assets(self):
        host = MCPHost('http://127.0.0.1:8898')
        with mock.patch('decklab_core.mcp_host.STATIC', str(self.directory / 'assets'), create=True), \
                mock.patch.dict(os.environ, {'DECKLAB_STATIC': str(self.directory / 'assets')}), \
                mock.patch.object(sys, 'frozen', False, create=True):
            command = host._command(self.directory / 'ready.json')
        self.assertEqual(Path(command[1]), Path(__file__).resolve().parents[1] / 'decklab_mcp.py')

    def test_bundled_worker_is_selected_before_source_python_and_override_takes_priority(self):
        bundle = self.directory / 'mcp-runtime' / 'decklab-mcp-worker'
        bundle.parent.mkdir()
        bundle.write_text('#!/bin/sh\n')
        bundle.chmod(0o755)
        (self.directory / 'decklab_mcp.py').write_text('')
        host = MCPHost('http://127.0.0.1:8898')
        with mock.patch('decklab_core.mcp_host.CODE_ROOT', self.directory), \
                mock.patch.object(sys, 'frozen', False, create=True):
            self.assertEqual(host._command(self.directory / 'ready')[0], str(bundle))
            with mock.patch.dict(os.environ, {'DECKLAB_MCP_PYTHON': '/custom/python'}):
                self.assertEqual(host._command(self.directory / 'ready')[:2],
                                 ['/custom/python', str(self.directory / 'decklab_mcp.py')])

    @unittest.skipIf(os.name == 'nt', 'POSIX executable permissions only apply to the Linux bundle')
    def test_nonexecutable_bundle_is_an_installation_error_without_fallback(self):
        bundle = self.directory / 'mcp-runtime' / 'decklab-mcp-worker'
        bundle.parent.mkdir()
        bundle.write_text('invalid runtime')
        bundle.chmod(0o644)
        with mock.patch('decklab_core.mcp_host.CODE_ROOT', self.directory), \
                mock.patch.object(sys, 'frozen', False, create=True), \
                mock.patch('decklab_core.mcp_host.subprocess.Popen') as spawn:
            with MCPHost('http://127.0.0.1:8898') as host:
                self.assertIn('内置 MCP 运行程序不可执行', host.error)
                self.assertIsNone(host.target)
            spawn.assert_not_called()

    def test_missing_executable_permission_and_log_directory_errors_are_specific(self):
        for exception, expected in ((FileNotFoundError(2, 'missing'), '启动程序不存在'),
                                    (PermissionError(13, 'denied'), '启动程序权限不足')):
            with self.subTest(exception=exception), \
                    mock.patch('decklab_core.mcp_host.subprocess.Popen', side_effect=exception):
                with MCPHost('http://127.0.0.1:8898') as host:
                    self.assertIn(expected, host.error)
                    self.assertIsNone(host.process)
                    self.assertIsNone(host._temporary)
        with mock.patch('decklab_core.mcp_host._WorkerLog', side_effect=PermissionError(13, 'denied')), \
                mock.patch('decklab_core.mcp_host.subprocess.Popen') as spawn:
            with MCPHost('http://127.0.0.1:8898') as host:
                self.assertIn('无法创建诊断日志', host.error)
            spawn.assert_not_called()

    def test_invalid_ready_document_and_timeout_are_reported_and_cleaned_up(self):
        host = MCPHost('http://127.0.0.1:8898', startup_timeout=.2)

        def invalid_command(ready):
            program = ('from pathlib import Path; import sys,time; '
                       'Path(sys.argv[1]).write_text(\'{"host":"0.0.0.0","port":1234}\'); time.sleep(5)')
            return [sys.executable, '-c', program, str(ready)]

        with mock.patch.object(host, '_command', side_effect=invalid_command), host:
            self.assertIn('返回的启动信息无效', host.error)
            self.assertIsNone(host._temporary)
        host = MCPHost('http://127.0.0.1:8898', startup_timeout=.2)
        with mock.patch.object(host, '_command', return_value=[sys.executable, '-c', 'import time; time.sleep(5)']), host:
            self.assertIn('启动超时', host.error)
            self.assertIn('0.2 秒', host.error)
            self.assertIsNone(host.process)

    def test_large_child_output_is_continuously_drained_and_log_size_is_bounded(self):
        program = ('import sys; '
                   'sys.stdout.write("x" * 200000 + "\\n"); '
                   'sys.stdout.write("diagnostic line\\n" * 20000); '
                   'sys.stderr.write("last diagnostic\\n"); raise SystemExit(7)')
        host = MCPHost('http://127.0.0.1:8898', startup_timeout=5)
        with mock.patch.object(host, '_command', return_value=[sys.executable, '-c', program]), host:
            self.assertIn('退出码 7', host.error)
            self.assertIn('last diagnostic', host._last_log_tail)
        paths = list(self.directory.glob('mcp-worker.log*'))
        self.assertLessEqual(len(paths), 2)
        for path in paths:
            self.assertLessEqual(path.stat().st_size, LOG_LIMIT)
            if os.name != 'nt':
                self.assertEqual(path.stat().st_mode & 0o777, 0o600)

    def test_diagnostic_log_redacts_credentials_and_removes_terminal_escapes(self):
        path = self.directory / 'mcp-worker.log'
        log = _WorkerLog(path)
        suffix = 'dummy_value_' + str(id(log))
        try:
            log.write('Authorization: Bearer hide\x1b[31m-this\x1b[0m\n')
            log.write('token=' + 'decklab-ag-' + suffix + ' url=https://user:password@localhost/mcp\n')
            log.write('control\x00characters\x7f\n')
        finally:
            tail = log.close()
        contents = path.read_text()
        for secret in ('hide-this', 'hide', suffix, 'user:password', '\x1b', '\x00', '\x7f'):
            self.assertNotIn(secret, contents)
            self.assertNotIn(secret, tail)
        self.assertIn('Bearer <redacted>', contents)
        self.assertIn('https://<redacted>@localhost', contents)

    def test_server_python_is_one_executable_and_frozen_host_reuses_its_dispatch(self):
        host = MCPHost('http://127.0.0.1:8898')
        with mock.patch.dict(os.environ, {'DECKLAB_MCP_PYTHON': '/opt/a path/python'}), \
                mock.patch.object(sys, 'frozen', False, create=True):
            command = host._command(Path('/tmp/readiness.json'))
            self.assertEqual(command[0], '/opt/a path/python')
            self.assertIn(str(Path('/tmp/readiness.json')), command)
            self.assertEqual(command[-2:], ['--parent-pid', str(os.getpid())])
        with mock.patch.object(sys, 'frozen', True, create=True):
            with self.assertRaisesRegex(RuntimeError, '缺少内置 MCP 网关'):
                host._native_gateway()


@unittest.skipUnless(decklab_mcp.MCPServer is not None, 'optional server-side MCP SDK is not installed')
class PublicMCPHostTests(IsolatedMCPHostTestCase):
    def test_abrupt_parent_exit_does_not_leave_a_private_mcp_listener_running(self):
        program = ('import json,time; from decklab_core.mcp_host import MCPHost; '
                   "h=MCPHost('http://127.0.0.1:9'); h.start(); "
                   "print(json.dumps({'target':h.target,'temporary':h._temporary.name if h._temporary else None}),flush=True); "
                   'time.sleep(60)')
        environment = dict(os.environ, DECKLAB_MCP_ENABLED='1')
        child = subprocess.Popen([sys.executable, '-c', program], stdout=subprocess.PIPE,
                                 stderr=subprocess.DEVNULL, text=True, env=environment)
        output = queue.Queue()
        reader = threading.Thread(target=lambda: output.put(child.stdout.readline()), daemon=True)
        reader.start()
        directory = None
        try:
            details = json.loads(output.get(timeout=20))
            directory = details['temporary']
            self.assertIsNotNone(details['target'], details)
            address = tuple(details['target'])
            child.kill()
            child.wait(timeout=5)
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline:
                try:
                    with socket.create_connection(address, timeout=.2):
                        pass
                except OSError:
                    break
                time.sleep(.05)
            else:
                self.fail('MCP worker kept listening after its host exited')
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=5)
            reader.join(timeout=2)
            child.stdout.close()
            if directory:
                shutil.rmtree(directory, ignore_errors=True)

    def test_official_remote_client_uses_only_public_control_url_and_revocable_grant(self):
        from mcp import Client as MCPClient
        from mcp.client.streamable_http import streamable_http_client
        import httpx2

        with protected_connection() as fixture:
            with MCPHost(fixture.url) as host:
                fixture.control.mcp_host = host
                self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
                child = host.process
                port = host.target[1]
                status, access = api_request(fixture.url, '/api/access', fixture.owner_token)
                self.assertEqual(status, 200)
                self.assertTrue(access['mcp_enabled'])
                self.assertEqual(access['mcp_url'], '/mcp')
                fixture.device.append(b'unknown-rtos> ')

                async def run():
                    async with httpx2.AsyncClient(headers={'Authorization': 'Bearer ' + fixture.token}) as http:
                        transport = streamable_http_client(fixture.url + '/mcp', http_client=http)
                        async with MCPClient(transport, mode='legacy') as client:
                            tools = await client.list_tools()
                            self.assertIn('read_terminal', {tool.name for tool in tools.tools})
                            access = await client.call_tool('get_workbench_access', {})
                            self.assertFalse(access.is_error, repr(access))
                            self.assertEqual(access.structured_content['grant_scope'], fixture.grant['scope'])
                            self.assertEqual(access.structured_content['grant_expires'], fixture.grant['expires'])
                            self.assertFalse(access.structured_content['workbench_actions']['usb_topology'])
                            self.assertNotIn('local_origin', access.structured_content)
                            listed = await client.call_tool('list_devices', {})
                            self.assertFalse(listed.is_error, repr(listed))
                            selected = listed.structured_content['devices'][0]
                            self.assertFalse(selected['serial'])
                            read = await client.call_tool('read_terminal', {'device': selected['key']})
                            self.assertIn('unknown-rtos>', read.structured_content['data'])
                            sent = await client.call_tool('send_input', {'device': selected['key'],
                                'connection_id': selected['connection_id'], 'data': 'help', 'enter': True})
                            self.assertFalse(sent.is_error, repr(sent))
                            fixture.send.assert_called_once_with('help\r')
                            fixture.probe.assert_not_called()
                        fixture.grant_store.revoke(fixture.grant['id'])
                        denied = await http.post(fixture.url + '/mcp', json={
                            'jsonrpc': '2.0', 'id': 1, 'method': 'tools/list'})
                        self.assertEqual(denied.status_code, 401)
                asyncio.run(run())
            self.assertIsNotNone(child.poll())
            with self.assertRaises(OSError):
                urlopen('http://127.0.0.1:%d/mcp' % port, timeout=.2)

    def test_worker_restart_never_replays_a_tool_request(self):
        with protected_connection() as fixture, MCPHost(fixture.url) as host:
            fixture.control.mcp_host = host
            self.assertTrue(host.snapshot()['mcp_enabled'], host.snapshot())
            old = host.process
            old.terminate()
            old.wait(timeout=5)
            self.assertFalse(host.snapshot()['mcp_enabled'])
            self.assertIsNotNone(host.target)
            self.assertIsNot(host.process, old)
            self.assertTrue(host.snapshot()['mcp_enabled'])
            fixture.send.assert_not_called()
            fixture.probe.assert_not_called()


if __name__ == '__main__':
    unittest.main()
