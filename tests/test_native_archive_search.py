"""Exercise the packaged archive scanners and the native station's public pages."""
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import select
import shutil
import subprocess
import sys
import tempfile
import unittest
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import ProxyHandler, build_opener


GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')


def boot_id(path, offset):
    return 'boot-' + hashlib.sha256(f'{path.name}:{offset}'.encode()).hexdigest()[:16]


@unittest.skipUnless(GATEWAY, 'set DECKLAB_TEST_NATIVE_GATEWAY to the binary under test')
class NativeArchiveSearchTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        self.gateway = Path(GATEWAY).resolve(strict=True)
        self.env = dict(HOME=str(self.root), TMPDIR=str(self.root), TZ='UTC')
        if os.name == 'nt':
            self.env.update(SystemRoot=os.environ['SystemRoot'], TEMP=str(self.root), TMP=str(self.root))

    def scan(self, path, command, *args, query=None, reject=False):
        env = self.env.copy()
        if query is not None:
            env['DECKLAB_ARCHIVE_QUERY'] = query.encode('ascii').hex()
        with path.open('rb') as source:
            result = subprocess.run([self.gateway, command, *map(str, args)], cwd=self.root,
                                    stdin=source, env=env, capture_output=True, timeout=15)
        if reject:
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stdout, b'')
            return
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(result.stdout)

    def test_boot_snapshot_resumes_at_newline_and_preserves_absolute_offsets(self):
        path = self.root / 'serial-20260102.log'
        stamp = b'2026-01-02 00:00:01  '
        rom = stamp + b'SYS: 0xA2\n'
        text = rom + stamp + b'U-Boot 2024.10\n' + b'kernel output without timestamp\n' * 4200
        tail = stamp + b'[0.0] Linux version 6'
        path.write_bytes(text + tail)
        first = self.scan(path, 'archive-boots', 0, path.stat().st_size, '')
        clock = stamp[:19].decode()
        self.assertEqual(first, dict(end=len(text), lines=4202, low=clock, high=clock, last=clock,
                                     ordered=True, candidates=[[0, 0], [len(rom), 1]]))
        spl = b'\x1b[1mU-BOOT SPL 2024.10\n'
        earlier = '2026-01-01 10:00:00'
        with path.open('ab') as out:
            out.write(b'\n' + spl + earlier.encode() + b'  Linux version 6.0\n')
        end = path.stat().st_size
        delta = self.scan(path, 'archive-boots', first['end'], end, first['last'])
        second = len(text) + len(tail) + 1
        self.assertEqual(delta, dict(end=end, lines=3, low=earlier, high=clock, last=earlier,
                                     ordered=False, candidates=[[len(text), 0], [second, 1], [second + len(spl), 2]]))
        full = self.scan(path, 'archive-boots', 0, end, '')
        self.assertEqual(full['candidates'], first['candidates'] +
                         [[off, first['lines'] + line] for off, line in delta['candidates']])
        self.assertEqual(full['lines'], first['lines'] + delta['lines'])
        self.assertFalse(full['ordered'])

    def test_scan_ranges_timestamps_and_full_text_fallback(self):
        path = self.root / 'first.log'
        early = b'2026-03-14 10:00:00  KERNEL\r\r\n'
        row = b'2026-03-14 10:00:01  Kernel ready\r\n'
        runs = early + row * 2800 + b'untimed kernel\n'
        special = [b'a\0b\n', b'ke\x1b[1mrnel\n', 'Kernel Straße\n'.encode(),
                   b'broken\xe1\x80\n', b'a' * 131072 + b' Kernel\n']
        path.write_bytes(runs + b''.join(special))
        edges = [0, len(runs)]
        for line in special:
            edges.append(edges[-1] + len(line))
        ranges = ','.join(f'{left}:{right}' for left, right in zip(edges, edges[1:]))
        blocks, nul, ansi, unicode, broken, long_line = self.scan(
            path, 'archive-search', '', '', ranges, 'physical', query='kernel')
        self.assertGreater(len(blocks), 1)
        self.assertEqual([sum(b['span'][i] for b in blocks) for i in (2, 3)], [2802, 2802])
        self.assertEqual(blocks[0]['span'][0], 0)
        self.assertEqual(blocks[-1]['span'][1], len(runs))
        for left, right in zip(blocks, blocks[1:]):
            self.assertEqual(left['span'][1], right['span'][0])
            self.assertEqual(runs[left['span'][1] - 1], ord('\n'))
        for i, block in enumerate((nul, ansi, unicode, broken, long_line), 1):
            self.assertEqual(block, [{'span': [edges[i], edges[i + 1], 1, 0 if i == 1 else -1]}])
        stamp = '2026-03-14 10:00:01'
        timed = self.scan(path, 'archive-search', stamp, stamp, ranges, 'clock', query='kernel')
        self.assertEqual(sum(b['span'][3] for b in timed[0]), 2800)
        self.assertEqual((timed[0][0]['lo'], timed[0][0]['hi']), ('2026-03-14 10:00:00', stamp))
        self.assertTrue(timed[0][-1]['unstamped'])
        self.assertEqual(timed[-1][0], dict(span=[edges[-2], edges[-1], 1, -1], lo='!', hi='~', unstamped=True))
        self.assertEqual(self.scan(path, 'archive-search', '', '', f'{edges[1]}:{edges[2]}',
                                   'physical', query='a\0b')[0][0]['span'][3], 1)
        path.write_bytes(early)
        self.scan(path, 'archive-search', '', '', ranges, 'physical', query='kernel', reject=True)
        self.scan(path, 'archive-boots', 0, edges[-1], '', reject=True)

    @contextmanager
    def archive(self):
        # The third demo board is offline. Its files have no active writer.
        # Use a private install root so even a standalone gateway needs no
        # neighbouring UI, MCP catalog, worker or system station directory.
        binary = self.root / 'gateway'
        shutil.copy(self.gateway, binary)
        (self.root / 'index.html').touch()
        env = dict(self.env, DECKLAB_MCP_ENABLED='0')
        with subprocess.Popen([binary, 'demo', '--port', '0'], env=env, cwd=self.root,
                              stdin=subprocess.DEVNULL, stdout=subprocess.PIPE) as proc:
            try:
                self.assertTrue(select.select([proc.stdout], [], [], 15)[0], 'demo startup timeout')
                ready = re.match(rb'DeckLab DEMO: (http://127\.0\.0\.1:\d+)/ ', proc.stdout.readline(512))
                self.assertIsNotNone(ready)
                origin = ready[1].decode()
                opener = build_opener(ProxyHandler({}))
                base, = self.root.glob('decklab-demo-*')
                directory = base / 'logs' / 'DEMO-003'
                directory.rename(self.root / 'sample-logs')
                directory.mkdir()

                def get(action, **params):
                    query = urlencode(dict(serial='DEMO-003', **params))
                    with opener.open(f'{origin}/api/{action}?{query}', timeout=10) as response:
                        return json.load(response)

                yield directory, get
            finally:
                proc.terminate()
                try:
                    proc.wait(8)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
        self.assertEqual(proc.returncode, 0)
        self.assertFalse(base.exists())

    @unittest.skipUnless(sys.platform in ('linux', 'darwin'), 'requires the native Unix demo')
    def test_delayed_boot_handoffs_and_legacy_cursors_after_append(self):
        rom = (b'2026-03-14 10:00:00  sys: 0x10\n'
               b'2026-03-14 10:00:10  ROM: usb download handler\n')
        spl = (b'2026-03-14 10:02:00  U-Boot SPL 2024.10\n'
               b'2026-03-14 10:03:00  fastboot_handle_command: continue\n')
        loader = (b'2026-03-14 10:05:00  U-Boot 2024.10\n'
                  b'2026-03-14 10:08:00  Starting kernel ...\n'
                  b'2026-03-14 10:08:01  EFI stub: Booting Linux Kernel...\n'
                  b'2026-03-14 10:08:02  <6>[ 0.000] Booting Linux on CPU 0\n')
        kernel = b'2026-03-14 10:08:03  Linux version 6'
        with self.archive() as (directory, get):
            path = directory / 'serial-20260314.log'
            raw = b''
            for block in (rom, spl + loader + kernel, b'\n'):
                with path.open('ab') as out:
                    out.write(block)
                raw += block
                boot, = get('logs')['boots']
                self.assertEqual((boot['id'], boot['marker'], boot['size']), (boot_id(path, 0), 'Boot ROM', len(raw)))
                self.assertEqual(get('boot-log', id=boot['id'])['data'].encode(), raw)
            offsets = [0, len(rom), len(rom + spl), len(rom + spl + loader)]
            candidates = self.scan(path, 'archive-boots', 0, len(raw), '')['candidates']
            self.assertEqual(candidates, [[raw.index(line), n] for n, line in enumerate(raw.splitlines())])
            for off in offsets:
                ident = boot_id(path, off)
                page = get('boot-log', id=ident)
                self.assertEqual((page['id'], page['data'].encode()), (ident, raw[off:]))
            with path.open('ab') as out:
                out.write(b'2026-03-14 10:09:00  Linux version 7\n')
            self.assertEqual([row['id'] for row in get('logs')['boots']], [boot_id(path, len(raw)), boot['id']])
            self.assertEqual(get('boot-log', id=boot['id'])['data'].encode(), raw)

    @unittest.skipUnless(sys.platform in ('linux', 'darwin'), 'requires the native Unix demo')
    def test_order_pages_unicode_offsets_time_filters_and_anchors(self):
        with self.archive() as (directory, get):
            first, second = directory / 'serial-20260314.log', directory / 'serial-20260315.log'
            head = b'2026-03-14 10:00:00  U-Boot 2024.10\n'
            row = b'2026-03-14 10:00:01  Kernel ready\r\r\n'
            prefix = head + row * 2800
            first.write_bytes(prefix + b'2026-03-14 10:00:02  a\0b ke\x1b[1mrnel\n')
            start = b'2026-03-15 10:00:00  U-Boot 2024.10\n'
            long_line = b'2026-03-15 10:00:03  ' + b'a' * 131072 + b' Kernel\n'
            folded = '2026-03-15 10:00:05  Kernel Straße\n'.encode()
            broken = b'2026-03-15 10:00:05  broken\xe1\x80\n'
            title = b'2026-03-15 10:00:06  \x1b]only a title\x07Kernel'

            def search(q, **args):
                return get('boot-search', q=q, limit=4, **args)

            for ordered in (True, False):
                clock = b'2026-03-15' if ordered else b'2026-03-09'
                repeat = clock + b' 10:00:01  Kernel ready\r\n'
                middle = start + repeat * 2200
                data = middle + long_line + folded + broken + title
                second.write_bytes(data)
                with self.subTest(ordered=ordered):
                    page = search('kernel', count=1)
                    self.assertEqual((page['total'], page['more'], page['next_offset']), (5004, True, 4))
                    expected = [(second.name, len(data) - len(title), 2205),
                                (second.name, len(middle + long_line), 2203),
                                (second.name, len(middle), 2202),
                                (second.name, len(middle) - len(repeat), 2201) if ordered
                                else (first.name, len(prefix), 2802)]
                    self.assertEqual([(r['file'], r['file_off'], r['line']) for r in page['results']], expected)
                    self.assertEqual(page['results'][0]['excerpt'], '2026-03-15 10:00:06  Kernel')
                    self.assertTrue(page['results'][2]['excerpt'].endswith(' Kernel'))
                    for q, path, off in [('STRASSE', second, len(middle + long_line)),
                                         ('\ufffd', second, len(middle + long_line + folded)),
                                         ('a\0b', first, len(prefix))]:
                        only, = search(q)['results']
                        self.assertEqual((only['id'], only['file_off']), (boot_id(path, 0), off))
                    self.assertEqual(search('not-here')['total'], 0)
                    filtered = search('kernel', since='2026-03-12T00:00:00', until='2026-03-15T10:00:01', count=1)
                    self.assertEqual(filtered['total'], 5001 if ordered else 2801)
                    anchor = page['anchor']
                    self.assertEqual(anchor, dict(file=second.name, file_off=len(data) - len(title)))
                    with second.open('ab') as out:
                        out.write(b'\n2026-03-15 10:00:07  Kernel appended\n')
                    older = search('kernel', offset=1999, anchor_file=anchor['file'], anchor_off=anchor['file_off'])
                    # After the three newest hits, clock rollback puts the first file ahead.
                    line = (2201 if ordered else 2802) - (1999 - 3)
                    self.assertEqual([r['line'] for r in older['results']], list(range(line, line - 4, -1)))
                    self.assertEqual({r['file'] for r in older['results']}, {second.name if ordered else first.name})
                    self.assertEqual(older['next_offset'], 2003)
                    last = search('kernel', offset=5003, anchor_file=anchor['file'], anchor_off=anchor['file_off'])
                    self.assertEqual((last['more'], last['next_offset'], last['total']), (False, None, 5004))
                    self.assertEqual(last['results'][0]['line'], 2)
                    self.assertEqual(search('kernel', count=1)['total'], 5005)
            with self.assertRaises(HTTPError) as error:
                search('kernel', offset=10**25)
            with error.exception as response:
                self.assertEqual(response.code, 400)
