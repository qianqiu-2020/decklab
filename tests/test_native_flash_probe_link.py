"""USB probe finish reports collector console facts to the Go registry; no real USB or UART."""
import json
import logging
from pathlib import Path
import tempfile
import types
import unittest
from unittest import mock

from decklab_core import device as device_module
from decklab_core import devices
from decklab_core import native_flash_probe
from decklab_core.storage import IdentityError, Store, archive_component

SERIAL = 'SN-EXAMPLE-1'
TARGET = 'b' * 24
GENERATION = 'c' * 24
OLD_FINISH_FIELDS = {'task_id', 'actor', 'client_id', 'target_id', 'generation', 'serial',
                     'document', 'cleanup', 'verified_serial'}


class ProbeFinishConsoleFactsTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.store = Store(str(self.root / 'registry.sqlite3'))
        self.addCleanup(self.store.close)
        for module in (devices, device_module):
            patch = mock.patch.object(module, 'LOG_ROOT', str(self.root / 'logs'))
            patch.start()
            self.addCleanup(patch.stop)
        patch = mock.patch.object(devices, 'BASE', str(self.root))
        patch.start()
        self.addCleanup(patch.stop)
        self.manager = devices.Manager(self.store, artifact_dir=self.root / 'artifacts')
        self.addCleanup(self.manager.close)
        self.connections = []
        self.addCleanup(lambda: [connection.close_log() for connection in self.connections])
        self.echo = self.console('PORT_A')
        self.finishes = []
        # What the Go registry stores for the echo after this finish.
        self.registry_state = 'linked'
        self.owner = mock.Mock()
        self.owner.ready = {'probe_link_binding': True}
        self.owner.flash_probe.side_effect = self.flash_probe
        self.owner.query.return_value = {'task': {'state': 'completed', 'error': ''}}
        self.reset_target()
        self.discovery = types.SimpleNamespace(manager=self.manager, registry_owner=self.owner, argv=('mock-executor',),
                                               get=lambda *_: json.loads(json.dumps(self.stored)),
                                               public=lambda row: row)
        for name, value in (('ownership_for', lambda _: mock.Mock(proof=lambda: None)),):
            patch = mock.patch.object(native_flash_probe, name, value)
            patch.start()
            self.addCleanup(patch.stop)
        patch = mock.patch.object(self.manager.tasks, 'run_native_flash_probe', side_effect=self.run_worker)
        patch.start()
        self.addCleanup(patch.stop)
        patch = mock.patch.object(self.manager, 'refresh_flash_presence')
        patch.start()
        self.addCleanup(patch.stop)

    def reset_target(self):
        self.stored = {'id': TARGET, 'generation': GENERATION, 'serial': None,
                       'document': {'device': {'port_path': [1, 2, 3], 'usb_address': 7}, 'endpoint': '1.2.3'}}

    def console(self, port, serial=None):
        connection = devices.Device(port, port, self.manager)
        connection.present, connection.fd = True, 98765
        self.connections.append(connection)
        self.manager.devices[connection.by_path] = connection
        if serial:
            self.manager.identify(connection, {'serial': serial, 'eeprom_serial': serial, 'hostname': serial})
        return connection

    def link(self, state='pending-bind'):
        return {'connection_id': self.echo.connection_id, 'by_path': self.echo.by_path,
                'serial': SERIAL, 'seen': 1.5, 'state': state}

    def evidence(self, link):
        document = dict(self.stored['document'], identity={'serialno': SERIAL}, mode='loader')
        if link is not None:
            document['uart_link'] = link
        return mock.patch.object(native_flash_probe, '_evidence', return_value=(document, SERIAL))

    @staticmethod
    def run_worker(task_id, actor, accept, run, worker_not_started):
        accept(1)
        run(mock.Mock(check=lambda: None))

    def flash_probe(self, action, **params):
        if action != 'finish':
            return None
        self.finishes.append((dict(params), self.manager.lock._is_owned()))
        document = json.loads(json.dumps(params['document']))
        link = document.get('uart_link')
        if link and link['state'] == 'pending-bind':
            link['state'] = self.registry_state
        self.stored.update(serial=params['verified_serial'] or None, document=document)
        return None

    def aliases(self, raw):
        (self.root / 'port-aliases.json').write_text(raw, encoding='utf-8')

    def probe(self):
        return native_flash_probe.run_probe(self.discovery, TARGET, GENERATION, None, 'web', 'page')

    def test_finish_reports_live_consoles_and_alias_while_holding_device_lock(self):
        self.aliases(json.dumps({'version': 1, 'ports': {'PORT_A': 'A3'}}))
        other = self.console('PORT_B', SERIAL)
        # The registry refuses: the listed console is already bound to this serial.
        self.registry_state = 'bind-failed'
        with self.evidence(self.link()):
            self.probe()
        (params, locked), = self.finishes
        self.assertTrue(locked)
        self.assertEqual(params['live_console_ids'], [other.connection_id])
        self.assertEqual(params['port_alias'], 'A3')
        self.assertEqual(params['verified_serial'], SERIAL)
        self.assertEqual(params['document']['uart_link']['state'], 'pending-bind')

    def test_no_live_console_reports_an_empty_list(self):
        with self.evidence(self.link()):
            self.probe()
        (params, _), = self.finishes
        self.assertEqual(params['live_console_ids'], [])
        self.assertEqual(params['port_alias'], '')

    def test_unreadable_alias_file_still_finishes_the_probe(self):
        self.aliases('{damaged')
        with self.evidence(self.link()):
            result = self.probe()
        (params, _), = self.finishes
        self.assertEqual(params['port_alias'], '')
        self.assertEqual(params['live_console_ids'], [])
        self.assertEqual(result['serial'], SERIAL)

    def test_wide_alias_is_dropped_instead_of_failing(self):
        self.aliases(json.dumps({'version': 1, 'ports': {'PORT_A': '接' * 32}}))
        with self.evidence(self.link()):
            self.probe()
        self.assertEqual(self.finishes[0][0]['port_alias'], '')

    def test_echo_console_that_changed_is_bind_failed_before_finish(self):
        self.echo.present = False
        with self.evidence(self.link()):
            self.probe()
        (params, _), = self.finishes
        self.assertEqual(set(params), OLD_FINISH_FIELDS)
        link = params['document']['uart_link']
        self.assertEqual((link['state'], link['reason']), ('bind-failed', native_flash_probe.CONSOLE_CHANGED))
        self.assertEqual(self.echo.serial, '')

    def test_other_echo_states_keep_the_previous_request_shape(self):
        for link in (None, self.link('ambiguous'), self.link('mismatch'), self.link('paired'),
                     dict(self.link(), serial='SN-EXAMPLE-2')):
            self.reset_target()
            with self.subTest(link=link), self.evidence(link):
                self.finishes.clear()
                self.probe()
                (params, _), = self.finishes
                self.assertEqual(set(params), OLD_FINISH_FIELDS)

    def test_too_many_live_consoles_stay_unknown(self):
        live = ['%024x' % index for index in range(native_flash_probe.MAX_LIVE_CONSOLES + 1)]
        with self.evidence(self.link()), \
                mock.patch.object(self.manager, 'usb_link_facts', return_value=(self.echo, live)):
            self.probe()
        (params, _), = self.finishes
        self.assertNotIn('live_console_ids', params)
        self.assertIn('port_alias', params)

    def test_registry_binding_attaches_live_console_without_second_event(self):
        with self.evidence(self.link()), \
                mock.patch.object(self.manager, 'bind_linked_console', wraps=self.manager.bind_linked_console) as bind:
            self.probe()
        bind.assert_called_once_with(self.echo, SERIAL, self.echo.connection_id, registry_bound=True)
        self.assertEqual(self.echo.serial, SERIAL)
        # The Go registry recorded the identification in the finish transaction.
        self.assertFalse(any(event['action'] == 'identified-usb-link' for event in self.store.events(SERIAL)))

    def test_refused_registry_binding_leaves_console_unidentified(self):
        self.registry_state = 'bind-failed'
        with self.evidence(self.link()), mock.patch.object(self.manager, 'bind_linked_console') as bind:
            self.probe()
        bind.assert_not_called()
        self.assertEqual(self.echo.serial, '')

    def test_attach_failure_after_registry_binding_only_logs(self):
        with self.evidence(self.link()), \
                mock.patch.object(self.manager, 'bind_linked_console', side_effect=IdentityError('mock')), \
                self.assertLogs(native_flash_probe.__name__, logging.WARNING):
            result = self.probe()
        self.assertEqual(result['serial'], SERIAL)

    def test_older_gateway_receives_the_original_finish(self):
        # An older Go owner decodes the finish strictly and would refuse the
        # console facts with 400, stranding the probe task and its holds.
        for ready in ({}, {'probe_link_binding': False}, None):
            self.reset_target()
            self.finishes.clear()
            self.owner.ready = ready
            with self.subTest(ready=ready), self.evidence(self.link()), \
                    mock.patch.object(self.manager, 'bind_linked_console') as bind:
                result = self.probe()
                (params, _), = self.finishes
                self.assertEqual(set(params), OLD_FINISH_FIELDS)
                self.assertEqual(params['document']['uart_link']['state'], 'pending-bind')
                self.assertEqual(result['serial'], SERIAL)
                bind.assert_not_called()
                self.assertEqual(self.echo.serial, '')

    def lose_finish_answer(self, *, committed):
        """The transport drops while the binding finish is in flight."""
        def flash_probe(action, **params):
            if action == 'finish' and 'live_console_ids' in params:
                if committed:
                    self.flash_probe(action, **params)
                raise native_flash_probe.RegistryUnavailable()
            return self.flash_probe(action, **params)
        self.owner.flash_probe.side_effect = flash_probe

    def test_lost_finish_answer_attaches_the_console_the_registry_bound(self):
        self.lose_finish_answer(committed=True)
        with self.evidence(self.link()), \
                mock.patch.object(self.manager, 'bind_linked_console', wraps=self.manager.bind_linked_console) as bind, \
                self.assertRaises(native_flash_probe.RegistryOutcomeUnknown):
            self.probe()
        bind.assert_called_once_with(self.echo, SERIAL, self.echo.connection_id, registry_bound=True)
        self.assertEqual(self.echo.serial, SERIAL)
        self.assertFalse(self.manager.lock._is_owned())

    def test_lost_finish_answer_without_binding_leaves_console_unidentified(self):
        self.lose_finish_answer(committed=False)
        with self.evidence(self.link()), mock.patch.object(self.manager, 'bind_linked_console') as bind, \
                self.assertRaises(native_flash_probe.RegistryOutcomeUnknown):
            self.probe()
        bind.assert_not_called()
        self.assertEqual(self.echo.serial, '')

    def test_lost_finish_answer_with_unreadable_target_leaves_console_unidentified(self):
        self.lose_finish_answer(committed=True)

        def unavailable(*_):
            raise native_flash_probe.RegistryUnavailable()
        self.discovery.get = lambda *_: (unavailable() if self.finishes else json.loads(json.dumps(self.stored)))
        with self.evidence(self.link()), mock.patch.object(self.manager, 'bind_linked_console') as bind, \
                self.assertRaises(native_flash_probe.RegistryOutcomeUnknown):
            self.probe()
        bind.assert_not_called()
        self.assertEqual(self.echo.serial, '')


class BindLinkedConsoleTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name)
        self.store = Store(str(root / 'registry.sqlite3'))
        self.addCleanup(self.store.close)
        for module in (devices, device_module):
            patch = mock.patch.object(module, 'LOG_ROOT', str(root / 'logs'))
            patch.start()
            self.addCleanup(patch.stop)
        self.manager = devices.Manager(self.store, artifact_dir=root / 'artifacts')
        self.addCleanup(self.manager.close)
        self.console = devices.Device('PORT_A', 'PORT_A', self.manager)
        self.console.present, self.console.fd = True, 98765
        self.addCleanup(self.console.close_log)
        self.manager.devices[self.console.by_path] = self.console

    def test_default_binding_still_records_its_own_event(self):
        self.manager.bind_linked_console(self.console, SERIAL, self.console.connection_id)
        self.assertTrue(any(event['action'] == 'identified-usb-link' for event in self.store.events(SERIAL)))

    def test_usb_link_facts_refuse_a_changed_or_identified_console(self):
        self.assertEqual(self.manager.usb_link_facts(SERIAL, self.console.connection_id), (self.console, []))
        self.assertIsNone(self.manager.usb_link_facts(SERIAL, 'f' * 24))
        self.manager.bind_linked_console(self.console, SERIAL, self.console.connection_id)
        self.assertIsNone(self.manager.usb_link_facts(SERIAL, self.console.connection_id))

    def test_registry_bound_record_keeps_archive_and_port_consistent(self):
        # The USB probe recorded the board with its USB-side source first, as
        # the Go registry does in the finish transaction.
        self.store.bind({'serial': SERIAL, 'serial_source': 'fastboot', 'identity_status': 'confirmed'}, '', '')
        board = self.manager.bind_linked_console(self.console, SERIAL, self.console.connection_id,
                                                 registry_bound=True)
        record = self.store.get(SERIAL)
        # Same outcome as the Python registry: the echo confirms the identity,
        # and the record's archive is the directory the console logs moved to.
        self.assertEqual(record['info']['serial_source'], 'usb-link')
        self.assertEqual(board.archive_path, archive_component(SERIAL, 'usb-link'))
        self.assertEqual(record['last_path'], 'PORT_A')
        self.assertFalse(any(event['action'] == 'identified-usb-link' for event in self.store.events(SERIAL)))

    def test_registry_bound_keeps_a_confirmed_source(self):
        self.store.bind({'serial': SERIAL, 'serial_source': 'eeprom-onie', 'identity_status': 'confirmed'}, '', '')
        self.manager.bind_linked_console(self.console, SERIAL, self.console.connection_id, registry_bound=True)
        self.assertEqual(self.store.get(SERIAL)['info']['serial_source'], 'eeprom-onie')


if __name__ == '__main__':
    unittest.main()
