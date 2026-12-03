"""Test parent-clock receipts without starting a browser or targeting a board."""
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

from tools.benchmark_browser_client import browser_result, navigate_when_ready, prepared_browser


class BrowserReceiptTimingTest(unittest.TestCase):
    def test_listener_is_observed_before_navigation(self):
        phases = {}
        with socket.socket() as listener, patch('tools.benchmark_browser_client.BrowserClient') as client:
            listener.bind(('127.0.0.1', 0))
            listener.listen()
            browser = client.return_value
            browser.navigate.side_effect = time.monotonic_ns
            navigation = navigate_when_ready(browser, listener.getsockname(), phases=phases)
        self.assertEqual(set(phases), {'web_listener_seen'})
        self.assertLessEqual(phases['web_listener_seen'], navigation)
        browser.navigate.assert_called_once_with()

    def test_capture_does_not_wait_for_mcp_or_probe_exit(self):
        identity = dict(sha256='b' * 64, utf8_bytes=32)
        receipt = dict(identity, browser='Chrome/120.0.0.0', visible_ns='1')
        # Stay alive until the parent closes stdin; awaiting process exit to read
        # the result would deadlock. Child monotonic ticks deliberately start at 1.
        script = ("import sys\nprint('READY', flush=True)\n"
                  "assert input() == 'GO'\n"
                  f"print({json.dumps(receipt)!r}, flush=True)\n"
                  "sys.stdin.read()\n")
        popen = subprocess.Popen

        def stub_probe(_args, **kwargs):
            return popen([sys.executable, '-u', '-c', script], **kwargs)

        with patch('tools.benchmark_browser_client.subprocess.Popen', side_effect=stub_probe):
            with prepared_browser('unused-private-settings.json') as browser:
                start = time.monotonic_ns()
                navigation = browser.navigate()
                # The main driver would be handling the Web and MCP here.
                deadline = time.monotonic() + 5
                while browser.messages.empty() and time.monotonic() < deadline:
                    time.sleep(.005)
                self.assertFalse(browser.messages.empty())
                after_mcp = time.monotonic_ns()
                result = browser_result(browser, identity, start, navigation)
                self.assertIsNone(browser.process.poll())
        self.assertLessEqual(result['browser_visible_ns'], after_mcp)
        self.assertGreaterEqual(result['browser_visible_ns'], navigation)
        self.assertEqual(result['start_to_browser_archive_s'], (result['browser_visible_ns'] - start) / 1e9)


class WindowsBrowserDiscoveryTest(unittest.TestCase):
    @unittest.skipUnless(shutil.which('node'), 'requires Node.js')
    def test_explicit_edge_and_chrome_paths(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            discovery_keys = {'programfiles', 'programfiles(x86)', 'localappdata', 'chrome_bin'}
            env = {k: v for k, v in os.environ.items() if k.lower() not in discovery_keys}
            env.update(ProgramFiles=tmp, LOCALAPPDATA=str(root/'user'))
            env['ProgramFiles(x86)'] = str(root/'x86')
            cmd = ['node', '-e', 'const {browserExecutable} = require("./tools/browser_launch");'
                   'Object.defineProperty(process, "platform", {value: "win32"});'
                   'console.log(browserExecutable())']
            def resolve():
                return subprocess.check_output(cmd, env=env, cwd=Path(__file__).resolve().parents[1],
                                               text=True).strip()
            chrome = root/'user/Google/Chrome/Application/chrome.exe'
            edge = root/'x86/Microsoft/Edge/Application/msedge.exe'
            chrome.parent.mkdir(parents=True)
            chrome.touch()
            self.assertEqual(resolve(), str(chrome))
            edge.parent.mkdir(parents=True)
            edge.touch()
            self.assertEqual(resolve(), str(edge))
            env['CHROME_BIN'] = str(chrome)
            self.assertEqual(resolve(), str(chrome))
