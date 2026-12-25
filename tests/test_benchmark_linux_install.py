import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch
from urllib.parse import parse_qs, urlsplit

from tools.benchmark_linux_install import (
    PinnedArchive, UnixHTTPConnection, browser_result, dependency_sizes, planned_deps, readonly_socket,
)


class PinnedArchiveTest(unittest.TestCase):
    def setUp(self):
        self.board = dict(key='fixture-board', serial='DEMO-001', connection_id='fixture-link', alive=True)
        self.devices = dict(devices=[dict(self.board, private_data='hidden'), dict(
            self.board, serial='OTHER', key='other-board')], server_time=7)
        self.text = 'fixture 已启动'
        self.digest = hashlib.sha256(self.text.encode()).hexdigest()
        self.anchor = 15
        self.archive = dict(key=self.board['key'], file='boot.log', focus=self.anchor, raw_text='hidden',
                            lines=[dict(off=0, text='previous'), dict(off=15, text=self.text, user='hidden'),
                                   dict(off=60, text='next')], next_off=60, previous_off=0)
        self.path = '/api/log?key=fixture-board&file=boot.log&off=15&view=lines'
        self.calls = []

    def connect(self):
        conn = Mock()

        def answer():
            method, path = conn.request.call_args.args
            self.assertEqual(method, 'GET')
            self.calls.append(path)
            if path == '/api/devices':
                body = self.devices
            else:
                parsed = urlsplit(path)
                self.assertEqual(parsed.path, '/api/log')
                base = dict(key=['fixture-board'], serial=['DEMO-001'], file=['boot.log'], off=['15'])
                self.assertIn(parse_qs(parsed.query),
                              [dict(base, view=['lines']), dict(base, view=['preview'])])
                body = self.archive
            response = Mock(status=200)
            response.read.return_value = json.dumps(body).encode()
            return response

        conn.getresponse.side_effect = answer
        return conn

    def pin(self, digest=None, *, browser=False):
        return PinnedArchive(self.connect, self.board['key'], self.board['serial'], 'boot.log', self.anchor,
                             self.digest if digest is None else digest, browser=browser)

    def test_browser_sees_only_the_pinned_line_even_for_a_complete_small_archive(self):
        self.archive['range'] = {'start': 0, 'end': 100, 'size': 100}
        path = self.path.replace('view=lines', 'serial=DEMO-001&view=preview&complete=auto')
        self.assertEqual(self.pin().response(path), (403, {}))
        source = self.pin(browser=True)
        del self.archive['focus']  # preview replies use the file and line offsets
        status, reply = source.response(path)
        self.assertEqual(status, 200)
        self.assertEqual(reply, dict(key=self.board['key'], file='boot.log', current=False, complete=False,
                                     previous=None, next=None,
                                     lines=[dict(off=15, archive_off=15, text=self.text)]))
        self.calls.clear()
        for wrong in [path.replace('15', '60'), path.replace('DEMO-001', 'OTHER'), path + '&seek=0',
                      path.replace('&complete=auto', ''), path.replace('boot.log', 'other.log')]:
            self.assertEqual(source.response(wrong), (403, {}))
        self.assertEqual(self.calls, [])
        self.archive['lines'][1]['text'] = 'a different line'
        self.assertEqual(source.response(path), (409, {}))

    def test_simulated_device_and_blank_output_are_rejected(self):
        self.devices['devices'][0]['dev'] = 'demo://device'
        with self.assertRaisesRegex(ValueError, 'simulated'):
            self.pin()
        del self.devices['devices'][0]['dev']
        self.archive['lines'][1]['text'] = '  \t'
        with self.assertRaisesRegex(ValueError, 'nonempty'):
            self.pin()

    def test_only_pinned_device_line_and_metadata_are_exposed(self):
        source = self.pin()
        self.assertEqual(source.identity, dict(key='fixture-board', serial='DEMO-001', connection_id='fixture-link',
                                               archive='boot.log', anchor=15, sha256=self.digest,
                                               utf8_bytes=len(self.text.encode())))
        self.assertEqual(source.response('/api/devices'), (200, dict(devices=[self.board], server_time=7)))
        expected = dict(key='fixture-board', file='boot.log', focus=15, lines=[dict(off=15, text=self.text)],
                        next_off=None, previous_off=None)
        self.assertEqual(source.response(self.path), (200, expected))

    def test_invalid_or_ambiguous_anchors_do_not_pin(self):
        with self.assertRaises(ValueError):
            self.pin('0' * 64)
        for lines in [[], [dict(off=15, text='')], [dict(off=15, text=self.text)] * 2]:
            with self.subTest(lines=lines), self.assertRaises(ValueError):
                self.archive['lines'] = lines
                self.pin()
        self.devices['devices'].append(dict(self.board))
        with self.assertRaisesRegex(ValueError, 'unique online board'):
            self.pin()

    def test_changed_archive_and_changed_connection_are_detected(self):
        source = self.pin()
        self.archive['lines'][1]['text'] = 'different bytes'
        self.assertEqual(source.response(self.path), (409, {}))
        self.archive['lines'][1]['text'] = self.text
        self.devices['devices'][0]['connection_id'] = 'new-link'
        self.calls.clear()
        self.assertEqual(source.response(self.path), (409, {}))
        self.assertEqual(source.response('/api/devices'), (409, {}))
        self.assertEqual(self.calls, ['/api/devices'] * 2)

    def test_out_of_scope_queries_never_reach_collector(self):
        source = self.pin()
        self.calls.clear()
        for path in ['/api/terminal', 'http://example.test/api/devices', self.path + '&off=0',
                     self.path + '&key=fixture-board', self.path.replace('boot.log', 'another.log'),
                     self.path + '&serial=OTHER', self.path.replace('off=15', 'off=16'),
                     self.path.replace('&view=lines', ''), '/api/devices?file=boot.log']:
            with self.subTest(path=path):
                self.assertEqual(source.response(path), (403, {}))
        self.assertFalse(self.calls)

    def test_unix_socket_drops_writes_and_old_connection_headers(self):
        source = self.pin()
        with tempfile.TemporaryDirectory() as directory:
            sock = Path(directory) / 'bridge.sock'
            with readonly_socket(sock, source):
                def send(method, path, headers=None):
                    client = UnixHTTPConnection(str(sock), timeout=2)
                    try:
                        client.request(method, path, headers=headers or {})
                        response = client.getresponse()
                        response.read()
                        return response.status
                    finally:
                        client.close()

                self.assertEqual(send('GET', self.path, {'X-DeckLab-Connection': 'fixture-link'}), 200)
                self.calls.clear()
                self.assertEqual(send('GET', self.path, {'X-DeckLab-Connection': 'different'}), 403)
                for method in ['POST', 'PUT', 'PATCH', 'DELETE']:
                    with self.subTest(method=method):
                        self.assertGreaterEqual(send(method, '/api/agent-revoke'), 400)
                self.assertFalse(self.calls)


class DependencyReceiptsTest(unittest.TestCase):
    plan = """Reading package lists...
'file:/tmp/bench.deb' bench.deb 1000
'http://packages.example.test/pool/base.deb' base.deb 87
'http://packages.example.test/pool/tool.deb' tool.deb 203 MD5Sum:fixture
"""

    def test_only_actual_system_dependency_bytes_count(self):
        expected = {'base.deb': 87, 'tool.deb': 203}
        self.assertEqual(planned_deps(self.plan), expected)
        self.assertEqual(dependency_sizes(self.plan, 'tool.deb 203\nbase.deb 87\n'), expected)
        self.assertEqual(dependency_sizes("'file:/local.deb' local.deb 11", ''), {})

    def test_rejects_unexpected_missing_duplicate_and_short_downloads(self):
        valid = 'tool.deb 203\nbase.deb 87\n'
        for receipt in ['base.deb 87', valid + 'bench.deb 1000', valid + 'base.deb 87',
                        valid.replace('203', '202')]:
            with self.subTest(receipt=receipt), self.assertRaises(ValueError):
                dependency_sizes(self.plan, receipt)
        for plan in [self.plan.replace('http:', 'https:'), self.plan + self.plan]:
            with self.subTest(plan=plan), self.assertRaises(ValueError):
                planned_deps(plan)


class BrowserReceiptTest(unittest.TestCase):
    def test_only_accepts_this_rounds_rendered_line_after_navigation(self):
        identity = {'utf8_bytes': 10, 'sha256': 'a' * 64}
        browser = Mock()
        # The child clock may have an entirely different origin on Windows.
        row = dict(identity, browser='Chrome/149.0.0.0', visible_ns='1234')
        def result(receipt, received=1_500_000_000):
            browser.receive.return_value = (received, json.dumps(receipt))
            with patch('tools.benchmark_browser_client.time.monotonic_ns', return_value=2_000_000_000):
                return browser_result(browser, identity, 100_000_000, 1_000_000_000)
        self.assertAlmostEqual(result(row)['start_to_browser_archive_s'], 1.4)
        for wrong in [dict(row, sha256='b' * 64), dict(row, utf8_bytes=0), dict(row, visible_ns='invalid')]:
            with self.subTest(wrong=wrong), self.assertRaises(ValueError):
                result(wrong)
        for stamp in (999_999_999, 2_000_000_001):
            with self.subTest(stamp=stamp), self.assertRaises(ValueError):
                result(row, stamp)


class PackageEditionTest(unittest.TestCase):
    def setUp(self):
        import shutil
        if not shutil.which('dpkg-deb'):
            self.skipTest('requires dpkg-deb')
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.root = self.directory / 'root'
        control = self.root / 'DEBIAN'
        control.mkdir(parents=True)
        control.chmod(0o755)  # dpkg-deb also checks this on temporary test packages.
        self.resources = self.root / 'usr/lib/decklab'
        self.resources.mkdir(parents=True)

    def build(self, field='', marker=None, *, cli=False, channel=False, resource=None):
        import subprocess
        for path in self.resources.iterdir():
            path.unlink()
        if resource:
            (self.resources / resource).touch()
        if cli:
            (self.resources / 'decklabctl.py').touch()
        if channel:
            (self.resources / 'update-channel.json').write_text('{}')
        if marker is not None:
            (self.resources / 'release-edition.txt').write_text(marker + '\n')
        control = ('Package: decklab\nVersion: 1.0\nArchitecture: all\n'
                   'Maintainer: Test <build@example.test>\nDescription: Edition test\n')
        if field:
            control += 'DeckLab-Edition: ' + field + '\n'
        (self.root / 'DEBIAN/control').write_text(control)
        package = self.directory / 'fixture.deb'
        subprocess.run(['dpkg-deb', '--build', str(self.root), str(package)], check=True, capture_output=True)
        return package

    def test_legacy_requires_positive_origin_evidence(self):
        from tools.benchmark_linux_install import check_package_edition
        for channel, cli, detected in [(False, True, 'community'), (True, True, 'internal'),
                                       (True, False, 'internal'), (False, False, None)]:
            with self.subTest(channel=channel, cli=cli):
                package = self.build(channel=channel, cli=cli)
                for expected in ('internal', 'community'):
                    if expected == detected:
                        check_package_edition(package, expected)
                    else:
                        with self.assertRaisesRegex(ValueError, 'edition'):
                            check_package_edition(package, expected)

    def test_only_baseline_can_ship_retired_clients(self):
        from tools.benchmark_linux_install import check_package_edition
        check_package_edition(self.build('community'), 'community', candidate=True)
        for name in ('client-downloads.json', 'decklabctl.py', 'serialctl.py'):
            with self.subTest(resource=name):
                package = self.build('community', resource=name)
                check_package_edition(package, 'community')
                with self.assertRaisesRegex(ValueError, 'retired Python client'):
                    check_package_edition(package, 'community', candidate=True)

    def test_declared_edition_and_optional_marker_must_agree(self):
        from tools.benchmark_linux_install import check_package_edition
        for edition in ('internal', 'community'):
            opposite = 'community' if edition == 'internal' else 'internal'
            check_package_edition(self.build(edition, edition), edition)
            check_package_edition(self.build(edition), edition)
            with self.assertRaisesRegex(ValueError, 'edition'):
                check_package_edition(self.build(edition), opposite)
            with self.assertRaisesRegex(ValueError, 'edition'):
                check_package_edition(self.build(edition, opposite), edition)
            with self.assertRaisesRegex(ValueError, 'edition'):
                check_package_edition(self.build(marker=opposite, cli=True, channel=edition == 'internal'), edition)
