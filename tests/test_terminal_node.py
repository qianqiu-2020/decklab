"""Drive the source-mode Node parser directly, even if a Go worker is installed."""
import base64
import json
from pathlib import Path
import shutil
import subprocess
import unittest


NODE = shutil.which('node') or shutil.which('nodejs')
WORKER = Path(__file__).resolve().parents[1] / 'decklab_core' / 'terminal_worker.js'


@unittest.skipUnless(NODE, 'requires Node.js')
class NodeBootHistoryTests(unittest.TestCase):
    def screen(self, *chunks, saved=None):
        geometry = saved['geometry'] if saved else {'cols': 80, 'rows': 24}
        calls = [dict(action='create', kind='serial', **geometry)]
        off = 0
        if saved:
            calls.append(dict(action='restore', snapshot=saved))
            off = saved['off']
        for chunk in chunks:
            off += len(chunk)
            calls.append(dict(action='feed', data=base64.b64encode(chunk).decode(), off=off, live=True))
        calls.append(dict(action='snapshot'))
        requests = ''.join(json.dumps(dict(call, sid='serial', id=i)) + '\n' for i, call in enumerate(calls))
        output = subprocess.run([NODE, str(WORKER)], input=requests, text=True, capture_output=True,
                                timeout=10, check=True)
        replies = [json.loads(line) for line in output.stdout.splitlines()]
        self.assertEqual([r['id'] for r in replies], list(range(len(calls))))
        for reply in replies:
            self.assertNotIn('error', reply)
            self.assertEqual(reply['result'].get('replies', []), [])
        snapshot = replies[-1]['result']
        self.assertEqual(snapshot['off'], off)
        return snapshot, base64.b64decode(snapshot['data'])

    def test_boot_history_is_independent_of_feed_boundaries(self):
        boot = (b'\x00sys: 0x1024\r\nROM proof\r\nU-Boot SPL 2023.09\r\nOpenSBI proof\r\n'
                b'U-Boot 2023.09\r\nStarting kernel ...\r\n[    0.000000] Linux version 6.18\r\n'
                b'[    0.012345] kernel proof\r\n')
        for step in (len(boot), 1, 13):
            with self.subTest(step=step):
                state, data = self.screen(*(boot[i:i+step] for i in range(0, len(boot), step)))
                self.assertEqual(state['phase'], 'text')
                self.assertEqual(state['cursor']['buffer'], 'normal')
                for marker in (b'ROM proof', b'U-Boot SPL 2023.09', b'OpenSBI proof', b'U-Boot 2023.09',
                               b'Starting kernel ...', b'Linux version 6.18', b'kernel proof'):
                    self.assertEqual(data.count(marker), 1, (marker, data))

    def test_split_banner_and_boot_boundary_across_handoff(self):
        # The last SPL banner starts another boot even when Linux never ran.
        saved, _ = self.screen(b'U-Boot SPL 2024.01\r\nprevious attempt\r\n' + b'line\r\n' * 50)
        self.assertEqual(saved['adapter_state']['boot_stage'], 'spl')
        state, data = self.screen(b'U-Boot SPL 2024.01\r\nnew attempt\r\nLinux ', b'version 6.18', saved=saved)
        self.assertEqual(state['adapter_state']['boot_stage'], 'linux')
        self.assertIn(b'new attempt', data)
        self.assertIn(b'Linux version 6.18', data)
        self.assertNotIn(b'previous attempt', data)
        self.assertNotIn(b'previous attempt', state['adapter_state']['scan'].encode('latin1'))

    def test_priority_banner_survives_split_and_legacy_menu_handoff(self):
        for line in (b'<6>[0.000000] Linux version 6.18', b'<6>Linux version 6.18',
                     b'<4>[0.001234] kernel proof'):
            with self.subTest(line=line):
                saved, _ = self.screen(b'U-Boot 2024.01\r\nloader proof\r\n\x1b[2J\x1b[9;3HGRUB\r\n',
                                       line[:2])
                self.assertEqual(saved['cursor']['buffer'], 'alternate')
                saved['adapter_state'].pop('boot_stage')
                state, data = self.screen(*(bytes([byte]) for byte in line[2:]), saved=saved)
                self.assertEqual(state['adapter_state']['boot_stage'], 'linux')
                self.assertEqual(state['cursor']['buffer'], 'normal')
                self.assertEqual(data.count(line), 1)
                self.assertEqual(data.count(line[:3]), 1)
                self.assertIn(b'loader proof', data)
                self.assertNotIn(b'GRUB', data)

    def test_firmware_resize_is_not_a_shell_restart(self):
        saved, _ = self.screen(b'U-Boot 2024.01\r\nloader proof\r\n\x1b[8;41;112t',
                               b'<6>\r\n<7>U-Boot 2025.01\r\n')
        self.assertEqual(saved['geometry'], {'cols': 112, 'rows': 41})
        self.assertEqual(saved['adapter_state']['boot_stage'], 'uboot')
        saved['adapter_state'].pop('boot_stage')
        state, data = self.screen(b'<', b'6>Linux ', b'version 6.18\r\n', saved=saved)
        self.assertEqual(state['adapter_state']['boot_stage'], 'linux')
        self.assertEqual(data.count(b'<6>Linux version 6.18'), 1)
        self.assertIn(b'loader proof', data)
        self.assertIn(b'<7>U-Boot 2025.01', data)
        _, data = self.screen(b'\x1b[8;41;112tprevious shell\r\n<6>Linux version 6.18\r\n')
        self.assertNotIn(b'previous shell', data)

    def test_legacy_firmware_snapshot_keeps_only_normal_history(self):
        saved, _ = self.screen(b'OpenSBI proof\r\n\x1b[47m\x1b[2J\x1b[50;27HEDK2\r\nLinux ver')
        saved['adapter_state'] = {k: v for k, v in saved['adapter_state'].items()
                                  if k in ('phase', 'linux', 'scan', 'text_geometry', 'progress')}
        saved['adapter_state']['text_geometry'] = {'cols': 171, 'rows': 51}
        state, data = self.screen(b'sion 6.18\r\n', saved=saved)
        self.assertEqual(state['geometry'], saved['adapter_state']['text_geometry'])
        self.assertEqual(data.count(b'OpenSBI proof'), 1)
        self.assertEqual(data.count(b'Linux version 6.18'), 1)
        self.assertNotIn(b'EDK2', data)
        self.assertNotIn(b'\x1b[47m', data)
        _, restarted = self.screen(b'\r\nU-Boot 2025.01\r\nnew boot\r\n', saved=state)
        self.assertIn(b'new boot', restarted)
        self.assertNotIn(b'OpenSBI proof', restarted)
