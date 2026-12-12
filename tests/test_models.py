"""Persistent boards, replaceable connections and independent session ownership."""
import io
import json
import os
import tempfile
import threading
import time
import unittest
from unittest import mock

from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.models import Board, SessionRegistry
from decklab_core.storage import IdentityError, Store


class ModelTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = temporary.name
        self.store = Store(':memory:')
        self.addCleanup(self.store.close)
        for module in ('decklab_core.device', 'decklab_core.devices'):
            patcher = mock.patch(module + '.LOG_ROOT', os.path.join(self.root, 'logs'))
            patcher.start()
            self.addCleanup(patcher.stop)
        self.record = self.store.bind({'serial': 'MODEL-SN1', 'hostname': 'board-one',
                                       'serial_source': 'device-tree',
                                       'identity_status': 'confirmed', 'ips': ['eth0 192.0.2.1/24']},
                                      'usb-a', '/fake/tty0')
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)
        self.board = self.manager.boards['MODEL-SN1']

    def connection(self, key='usb-a'):
        connection = Device(key, '/fake/tty', self.manager, board=self.board)
        self.board.attach(connection)
        connection.present = True
        self.manager.devices[key] = connection
        return connection

    def test_registry_holds_board_without_allocating_a_live_connection(self):
        self.assertIsInstance(self.board, Board)
        self.assertIsNone(self.board.connection)
        history = self.manager.resolve('board-one')
        self.assertIs(history.board, self.board)
        self.assertIsNone(history.fd)
        self.assertFalse(history.present)
        self.assertEqual(history.stable_dir(), os.path.join(self.root, 'logs', 'MODEL-SN1'))

    def test_board_and_session_catalog_survive_connection_replacement(self):
        original = self.connection()
        session = mock.Mock(sid='ssh1', closed=False)
        original.ssh_sessions['ssh1'] = session
        original.present = False
        original.stop.set()
        replacement = self.connection()
        self.assertIsNot(original, replacement)
        self.assertNotEqual(original.connection_id, replacement.connection_id)
        self.assertIs(replacement.board, self.board)
        self.assertIs(self.board.connection, replacement)
        self.assertIs(replacement.get_session('ssh1'), session)
        self.assertIs(original._sessions, replacement._sessions)
        self.assertIs(self.manager.resolve('board-one'), replacement)

    def test_two_online_connections_cannot_attach_to_one_board(self):
        original = self.connection()
        other = Device('usb-b', '/fake/other', self.manager)
        with self.assertRaises(IdentityError):
            self.board.attach(other)
        self.assertIs(self.board.connection, original)
        self.assertIsNone(other.board)

    def test_real_scan_reuses_board_without_copying_or_clearing_ssh_sessions(self):
        original = self.connection()
        original.identity = (1, 10, 20)
        original.stop.set()
        original.present = False
        session = mock.Mock(sid='ssh-kept')
        original.ssh_sessions[session.sid] = session
        with mock.patch.object(self.manager, '_discover',
                               return_value={'usb-a': ('/fake/tty-renumbered', (1, 11, 20))}), \
                mock.patch.object(self.manager, '_capture'):
            self.manager.scan()
        replacement = self.manager.resolve('board-one')
        self.assertIsNot(replacement, original)
        self.assertIs(self.manager.boards['MODEL-SN1'], self.board)
        self.assertIs(self.board.connection, replacement)
        self.assertEqual(replacement.dev, '/fake/tty-renumbered')
        self.assertIs(replacement.get_session(session.sid), session)
        self.assertIs(replacement._sessions, original._sessions)
        session.close.assert_not_called()

    def test_identifying_board_on_new_port_retains_identity_sessions_and_logs(self):
        original = self.connection()
        original.append('original-port-output\r\n')
        original.close_log()
        original.present = False
        session = mock.Mock(sid='ssh-kept')
        original.ssh_sessions[session.sid] = session
        replacement = Device('usb-b', '/fake/tty1', self.manager)
        replacement.present = True
        replacement.append('new-port-output\r\n')
        self.manager.devices['usb-b'] = replacement
        self.manager.identify(replacement, dict(self.record['info']))
        self.assertIs(self.manager.boards['MODEL-SN1'], self.board)
        self.assertIs(self.board.connection, replacement)
        self.assertIs(replacement.get_session(session.sid), session)
        self.assertEqual(replacement.record['last_path'], 'usb-b')
        text = ''
        for file in replacement.log_files():
            with open(os.path.join(replacement.stable_dir(), file['name'])) as source:
                text += source.read()
        self.assertIn('original-port-output', text)
        self.assertIn('new-port-output', text)

    def test_rename_updates_board_views_without_changing_archive_identity(self):
        history = self.manager.resolve('board-one')
        connection = self.connection()
        directory = connection.stable_dir()
        self.manager.rename(connection, 'renamed')
        self.assertEqual(history.key, 'renamed')
        self.assertIs(self.manager.resolve('renamed'), connection)
        self.assertIsNone(self.manager.resolve('board-one'))
        self.assertEqual(connection.stable_dir(), directory)
        with self.assertRaises(IdentityError):
            self.board.update(dict(self.board.record, serial='OTHER'))

    def test_preparing_swap_keeps_old_board_and_isolates_new_sessions(self):
        connection = self.connection()
        connection.fd = object()
        session = mock.Mock(sid='ssh1')
        connection.ssh_sessions['ssh1'] = session
        old_registry = self.board.sessions
        self.manager.prepare_switch(connection)
        session.close.assert_called_once()
        self.assertIsNone(connection.board)
        self.assertIsNone(self.board.connection)
        self.assertIsNot(connection._sessions, old_registry)
        history = self.manager.resolve('board-one')
        self.assertIs(history.board, self.board)
        self.assertFalse(history.present)
        self.assertFalse(history.ssh_sessions)
        connection.ssh_sessions['ssh-new'] = mock.Mock()
        self.assertFalse(history.ssh_sessions)

    def _directory(self, now, headers=None):
        from decklab_core import web

        handler = web.Handler.__new__(web.Handler)
        handler.server = mock.Mock(manager=self.manager, spec=['manager'])
        handler.path, handler.headers, handler.wfile = '/api/devices', headers or {}, io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        with (mock.patch.object(web, 'BASE', self.root), mock.patch.object(web, 'LOG_ROOT', self.root),
              mock.patch.object(web, 'usb_serial_warnings', return_value=[]),
              mock.patch('decklab_core.usb_topology.serial_usb_path', return_value=''),
              mock.patch('decklab_core.board_links.board_links_many',
                         side_effect=lambda _, rows, *args, **kw: [{} for row in rows]),
              mock.patch('time.time', return_value=now)):
            handler.do_GET()
        self.assertEqual(handler.send_response.call_args.args[0], 200)
        return json.loads(handler.wfile.getvalue())['devices']

    def test_directory_expires_cached_serial_proof_without_a_rescan(self):
        from decklab_mcp import Adapter

        connection = self.connection()
        connection.fd = object()
        seen, serial, generation = time.time(), self.board.serial, 'b' * 24
        proof = dict(serial=serial, target_generation=generation, source='eeprom',
                     verified=True, attachment_proof='eeprom')
        document = json.dumps({'mode': 'loader', 'serial_evidence': proof})
        with self.store.lock, self.store.db:
            self.store.db.execute('INSERT INTO flash_targets VALUES(?,?,?,?,?,?)',
                                  ('a' * 24, generation, serial, document, seen, 1))
        self.manager.refresh_flash_presence()
        for elapsed in (0, 15, 15.001, 30, -1):
            with self.subTest(elapsed=elapsed):
                full, = self._directory(seen + elapsed)
                current = 0 <= elapsed <= 15
                for row in (full, Adapter._compact_device(full)):
                    self.assertEqual(row['flash_mode_current'], 'loader' if current else '')
                    evidence = row['serial_evidence']
                    self.assertIs(evidence['verified'], current)
                    if current:
                        self.assertEqual(evidence, proof)
                    else:
                        self.assertEqual((evidence['source'], evidence['attachment_proof'], evidence['previous_source']),
                                         ('board-binding', 'none', 'eeprom'))
        self.assertEqual(self.manager._flash_presence[serial]['serial_evidence'], proof)
        self.assertNotIn('serial_evidence', self._directory(seen, {'X-DeckLab-Connection': connection.connection_id})[0])
        registry = mock.Mock(spec=['health', 'available'])
        registry.supports_board = False
        registry.health.return_value = {'state': 'degraded'}
        with mock.patch.object(self.manager.tasks, 'registry_owner', registry, create=True):
            row, = self._directory(seen)
            self.assertTrue(row['registry_degraded'])
            self.assertFalse(row['serial_evidence']['verified'])
        self.manager._flash_presence[serial]['wiring']['connection_id'] = 'replaced'
        row, = self._directory(seen)
        self.assertFalse(row['serial_evidence']['verified'])

    def test_switch_drops_old_flash_mode_from_pending_directory_and_compact_rows(self):
        from decklab_mcp import Adapter

        connection = self.connection()
        connection.fd = object()
        original = connection.connection_id
        offline = self.store.bind({'serial': 'USB-ONLY', 'serial_source': 'fastboot'}, '', '', 'usb-only')
        self.manager.boards[offline['serial']] = Board(offline)
        seen = time.time()
        with self.store.lock, self.store.db:
            for serial, mode, key in ((self.board.serial, 'loader', 'a'), (offline['serial'], 'bootrom', 'b')):
                self.store.db.execute('INSERT INTO flash_targets VALUES(?,?,?,?,?,?)',
                                      (key * 24, 'c' * 24, serial, json.dumps({'mode': mode}), seen, 1))
        self.manager.refresh_flash_presence()
        self.manager.all_devices()
        self.assertEqual(connection.snapshot()['flash_mode_current'], 'loader')
        self.manager.prepare_switch(connection)
        self.assertNotEqual(connection.connection_id, original)

        for elapsed in (0, 30):
            rows = self._directory(seen + elapsed)
            pending, = [row for row in rows if row['state'] == 'pending']
            self.assertEqual((pending['connection_id'], pending['serial']), (connection.connection_id, ''))
            for row in (pending, Adapter._compact_device(pending)):
                self.assertEqual((row['flash_connected'], row['flash_mode'], row['flash_mode_current']),
                                 (False, '', ''))
            self.assertEqual(pending['flash_last_seen'], 0)
            self.assertNotIn('flash', pending['usb_wiring'])
            usb, = [row for row in rows if row['serial'] == offline['serial']]
            self.assertFalse(usb['alive'])
            self.assertEqual(usb['flash_mode'], 'bootrom')
            self.assertEqual(usb['flash_mode_current'], 'bootrom' if not elapsed else '')
        self.assertEqual((connection.flash_connected, connection.flash_mode, connection.flash_last_seen,
                          connection.flash_wiring), (False, '', 0, {}))
        # A late observation still cannot identify the pending connection.
        connection.flash_connected, connection.flash_mode, connection.flash_last_seen = True, 'loader', seen
        pending = connection.snapshot()
        self.assertEqual((pending['flash_connected'], pending['flash_mode'], pending['flash_mode_current'],
                          pending['flash_last_seen']), (False, '', '', 0))

    def test_late_ssh_opener_releases_its_original_board_reservation(self):
        connection = self.connection()
        old_registry = connection._sessions
        entered, release = threading.Event(), threading.Event()
        session = mock.Mock()

        def ensure():
            entered.set()
            if not release.wait(5):
                raise RuntimeError('test synchronization timeout')
            return True

        session.ensure.side_effect = ensure
        result = []
        with mock.patch('decklab_core.device.SshSession', return_value=session), \
                mock.patch('decklab_core.device.check_password_login', return_value=(True, False, '')):
            worker = threading.Thread(target=lambda: result.append(connection.ssh_connect()))
            worker.start()
            try:
                self.assertTrue(entered.wait(5))
                self.assertEqual(old_registry.pending, 1)
                self.manager.prepare_switch(connection)
                replacement_registry = connection._sessions
                self.assertEqual(replacement_registry.pending, 0)
            finally:
                release.set()
                worker.join(timeout=5)
        self.assertFalse(worker.is_alive())
        self.assertIsNone(result[0][0])
        session.close.assert_called_once()
        self.assertEqual(old_registry.pending, 0)
        self.assertEqual(replacement_registry.pending, 0)
        self.assertFalse(connection.ssh_sessions)

    def test_session_catalog_transfer_rejects_pending_and_collisions(self):
        source, destination = SessionRegistry(), SessionRegistry()
        source.sessions['ssh1'] = mock.Mock()
        source.pending = 1
        with self.assertRaises(IdentityError):
            source.transfer_to(destination)
        source.pending = 0
        destination.sessions['ssh1'] = mock.Mock()
        with self.assertRaises(IdentityError):
            source.transfer_to(destination)
        destination.sessions.clear()
        original = source.sessions['ssh1']
        source.transfer_to(destination)
        self.assertIs(destination.sessions['ssh1'], original)
        self.assertFalse(source.sessions)


if __name__ == '__main__':
    unittest.main()
