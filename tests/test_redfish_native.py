"""Use the real compiled station gateway against the existing loopback TLS rack."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock

from decklab_core import adb_native
from decklab_core.redfish import RedfishTarget, redfish_actions
from decklab_core.tasks import TaskCancelled, TaskError
import test_redfish


ROOT = Path(__file__).resolve().parents[1]
LEGACY_REQUESTER = RedfishTarget._requester


@unittest.skipUnless(shutil.which('go'), 'requires the Go station gateway build')
class NativeRedfishTests(test_redfish.RedfishTests):
    @classmethod
    def setUpClass(cls):
        output = tempfile.TemporaryDirectory()
        cls.addClassCleanup(output.cleanup)
        cls.gateway = Path(output.name) / ('decklab-mcp-gateway.exe' if os.name == 'nt' else 'decklab-mcp-gateway')
        subprocess.run(['go', 'build', '-trimpath', '-o', str(cls.gateway), '.'],
                       cwd=ROOT / 'native/mcp-gateway', check=True)

    def setUp(self):
        super().setUp()
        worker = self.worker = adb_native.StationAdbWorker()
        self.addCleanup(worker.close)
        self.enter_patch(mock.patch.object(adb_native, '_worker', worker))
        self.enter_patch(mock.patch('decklab_core.redfish_native.bundled_gateway', return_value=self.gateway))
        self.enter_patch(mock.patch.object(RedfishTarget, '_requester', side_effect=AssertionError('legacy path invoked')))

    def enter_patch(self, patch):
        patch.start()
        self.addCleanup(patch.stop)

    def test_authorization_cancellation_never_sends_the_power_request(self):
        with test_redfish.rack() as (server, _, requests):
            action = redfish_actions(self.config(server))['power-on']
            notifications = []

            def issued(value):
                notifications.append(value)
                raise TaskCancelled('fixture lease released before issuance')

            with self.assertRaisesRegex(TaskCancelled, 'lease released'):
                action.run(lambda: None, outcome=issued)
            self.assertEqual(notifications, ['issued'])
            self.assertEqual(requests, [('GET', action.target.path, None)])
            self.assertEqual(action.target.inspect(lambda: None)['system_uuid'], test_redfish.IDS[0])

    def test_redirect_after_one_power_request_never_reaches_another_server(self):
        with test_redfish.rack() as (server, _, requests), test_redfish.rack() as (other, _, destination):
            action = redfish_actions(self.config(server))['power-on']
            server.redirect = self.config(other)['url'] + action.target.path
            notifications = []
            with self.assertRaisesRegex(TaskError, 'outcome unknown'):
                action.run(lambda: None, outcome=notifications.append)
            self.assertEqual(notifications, ['issued', 'unknown'])
            self.assertEqual(sum(method == 'POST' for method, _, _ in requests), 1)
            self.assertEqual(destination, [])

    def test_ca_and_strict_json_errors_are_redacted(self):
        with test_redfish.rack() as (server, systems, requests):
            config = self.config(server)
            untrusted = redfish_actions(dict(config, ca_file=''))['power-on']
            action = redfish_actions(config)['power-on']
            with self.assertRaisesRegex(TaskError, '^Redfish TLS certificate could not be verified$'):
                untrusted.target.inspect(lambda: None)
            self.assertEqual(requests, [])
            path = action.target.path
            serialized = json.dumps(systems[path]).encode()
            for body in (b'{"duplicate":1,"duplicate":2}',
                         b'{"oversized":"' + b'x' * (1 << 20) + b'"}',
                         serialized.replace(b'"PowerState": "Off"', b'"PowerState": "Off", "PowerState": "On"')):
                systems[path] = body
                with self.assertRaisesRegex(TaskError, '^Redfish control preflight failed; no control request sent$'):
                    action.run(lambda: None)
            self.assertEqual({method for method, _, _ in requests}, {'GET'})

    def test_stopping_after_observed_issuance_is_unknown_and_never_replayed(self):
        with test_redfish.rack() as (server, _, requests):
            action = redfish_actions(self.config(server))['power-on']
            action.target.inspect(lambda: None)
            old_process = self.worker._process
            server.after_post = self.worker.close
            server.drop_ack = True
            notifications = []
            with self.assertRaisesRegex(TaskError, 'outcome unknown'):
                action.run(lambda: None, outcome=notifications.append)
            self.assertEqual(notifications, ['issued', 'unknown'])
            old_process.wait(timeout=2)
            action.target.inspect(lambda: None)
            self.assertIsNot(self.worker._process, old_process)
            self.assertEqual(sum(method == 'POST' for method, _, _ in requests), 1)

    @unittest.skipUnless(os.name == 'posix', 'legacy worker simulator is an executable POSIX script')
    def test_worker_without_redfish_capability_keeps_existing_provider(self):
        old = self.secret.parent / 'old-gateway'
        old.write_text('#!/usr/bin/env python3\nimport json,sys\n'
                       'print(json.dumps(dict(version=1,port=1,key="a"*64,adb_command=True)),flush=True)\n'
                       'sys.stdin.read()\n')
        old.chmod(0o700)
        with (mock.patch('decklab_core.redfish_native.bundled_gateway', return_value=old),
              mock.patch.object(RedfishTarget, '_requester', LEGACY_REQUESTER),
              test_redfish.rack() as (server, _, requests)):
            notifications = []
            result = redfish_actions(self.config(server))['power-on'].run(lambda: None, outcome=notifications.append)
            self.assertEqual(result['http_status'], 202)
            self.assertEqual(notifications, ['issued', 'acknowledged'])
            self.assertEqual(sum(method == 'POST' for method, _, _ in requests), 1)

    @unittest.skipUnless(os.name == 'posix', 'legacy worker simulator is an executable POSIX script')
    def test_worker_with_old_redfish_capability_uses_checked_processor_fallback_only(self):
        old = self.secret.parent / 'old-redfish-gateway'
        old.write_text('#!/usr/bin/env python3\nimport json,sys\n'
                       'print(json.dumps(dict(version=1,port=1,key="a"*64,redfish_control=True)),flush=True)\n'
                       'sys.stdin.read()\n')
        old.chmod(0o700)
        with (mock.patch('decklab_core.redfish_native.bundled_gateway', return_value=old),
              mock.patch.object(RedfishTarget, '_requester', LEGACY_REQUESTER),
              test_redfish.rack() as (server, systems, requests)):
            self.assertTrue(self.worker.supports_redfish(old))
            self.assertFalse(self.worker.supports_redfish(old, processor_pin=True))
            config = self.processor_config(server, systems)
            action = redfish_actions(config)['power-on']
            notifications = []
            systems[action.target.path + '/Processors/cpu0']['Status'] = {'State': 'Absent'}
            with self.assertRaisesRegex(TaskError, 'processor is absent'):
                action.run(lambda: None, outcome=notifications.append)
            self.assertEqual(notifications, [])
            self.assertEqual({method for method, _, _ in requests}, {'GET'})
