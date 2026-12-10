"""Physical USB port aliases are station-wide display metadata for sorting."""
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

from decklab_core.devices import Manager
from decklab_core.port_aliases import FILE_NAME, MAX_ALIAS, PortAliases
from decklab_core.storage import Store
from decklab_core.web import Handler
from decklab_core.web_settings import SettingsError

PORT_A = 'pci-0000:00:14.0-usb-0:2.3:1.0-port0'
PORT_B = 'pci-0000:00:14.0-usb-0:2.4:1.0-port0'


class PortAliasTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.aliases = PortAliases(self.base)

    def test_assign_rename_and_remove_one_port(self):
        empty = self.aliases.snapshot()
        self.assertEqual(empty['ports'], {})
        saved = self.aliases.set(PORT_A, '  A3 ')
        self.assertEqual(saved['ports'], {PORT_A: 'A3'})
        self.assertNotEqual(saved['revision'], empty['revision'])
        self.assertEqual(self.aliases.set(PORT_B, 'A10')['ports'], {PORT_A: 'A3', PORT_B: 'A10'})
        self.assertEqual(self.aliases.set(PORT_A, 'A2')['ports'][PORT_A], 'A2')
        self.assertEqual(self.aliases.set(PORT_A, '')['ports'], {PORT_B: 'A10'})
        self.assertEqual(PortAliases(self.base).snapshot(), self.aliases.snapshot())
        document = json.loads((self.base / FILE_NAME).read_text('utf-8'))
        self.assertEqual(document, {'version': 1, 'ports': {PORT_B: 'A10'}})
        # Removing an alias that was never assigned is not an error.
        self.assertEqual(self.aliases.set(PORT_A, '')['ports'], {PORT_B: 'A10'})

    def test_one_alias_names_one_port(self):
        self.aliases.set(PORT_A, 'Rack-1')
        with self.assertRaises(SettingsError) as raised:
            self.aliases.set(PORT_B, 'rack-1')
        self.assertEqual(raised.exception.status, 409)
        self.assertEqual(self.aliases.snapshot()['ports'], {PORT_A: 'Rack-1'})
        self.assertEqual(self.aliases.set(PORT_A, 'RACK-1')['ports'], {PORT_A: 'RACK-1'})

    def test_invalid_ports_and_aliases_change_nothing(self):
        self.aliases.set(PORT_A, 'A1')
        for port, alias in (('', 'A2'), ('bad\nport', 'A2'), ('x' * 2049, 'A2'), (None, 'A2'),
                            (PORT_B, 'x' * (MAX_ALIAS + 1)), (PORT_B, 'A\t2'), (PORT_B, 7)):
            with self.subTest(port=port, alias=alias), self.assertRaises(SettingsError):
                self.aliases.set(port, alias)
        self.assertEqual(self.aliases.snapshot()['ports'], {PORT_A: 'A1'})

    def test_damaged_file_is_reported_instead_of_replaced(self):
        (self.base / FILE_NAME).write_text('{"version": 1, "ports": {"p": ""}}', 'utf-8')
        with self.assertRaises(ValueError):
            self.aliases.snapshot()
        with self.assertRaises(ValueError):
            self.aliases.set(PORT_A, 'A1')
        self.assertIn('"p"', (self.base / FILE_NAME).read_text('utf-8'))


class CollectorRouteTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        for target, value in (('decklab_core.web.BASE', str(root)), ('decklab_core.device.LOG_ROOT', str(root / 'logs')),
                              ('decklab_core.devices.LOG_ROOT', str(root / 'logs'))):
            patch = mock.patch(target, value)
            patch.start()
            self.addCleanup(patch.stop)
        self.store = Store(root / 'registry.sqlite3')
        self.addCleanup(self.store.close)
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)

    def request(self, document=None, actor=None):
        handler = Handler.__new__(Handler)
        handler.server = mock.Mock(manager=self.manager, spec=['manager'])
        handler.path = '/api/port-aliases'
        body = json.dumps(document or {}).encode()
        handler.headers = {'Content-Length': str(len(body))}
        if actor:
            handler.headers['X-DeckLab-Actor'] = actor
        handler.rfile, handler.wfile = io.BytesIO(body), io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        if document is None:
            handler.do_GET()
        else:
            handler.do_POST()
        return handler.send_response.call_args.args[0], json.loads(handler.wfile.getvalue())

    def test_owner_saves_and_reads_aliases(self):
        status, saved = self.request({'port': PORT_A, 'alias': 'A3'})
        self.assertEqual(status, 200, saved)
        self.assertEqual(saved['ports'], {PORT_A: 'A3'})
        self.assertEqual(self.request(), (200, saved))
        status, error = self.request({'port': PORT_B, 'alias': 'a3'})
        self.assertEqual(status, 409, error)
        self.assertEqual(self.request({'port': PORT_A, 'alias': ''})[1]['ports'], {})

    def test_agents_cannot_read_or_change_aliases(self):
        self.request({'port': PORT_A, 'alias': 'A3'})
        self.assertEqual(self.request(actor='agent-1')[0], 403)
        self.assertEqual(self.request({'port': PORT_A, 'alias': 'B1'}, actor='agent-1')[0], 403)
        self.assertEqual(self.request({'port': PORT_A, 'alias': 'B1', 'actor': 'agent-1'})[0], 403)
        self.assertEqual(self.request()[1]['ports'], {PORT_A: 'A3'})


if __name__ == '__main__':
    unittest.main()
