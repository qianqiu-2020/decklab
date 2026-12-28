"""Exercise the actual panel protocol on a private desktop, with a fake launcher."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
TRAY = ROOT / 'packaging/decklab-tray'


class UbuntuTrayTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which('gjs'), 'requires GJS')
    def test_headless_and_remote_do_nothing(self):
        for display in ({}, {'DISPLAY': 'localhost:10'}, {'DISPLAY': ':0', 'SSH_CONNECTION': 'test'}):
            with self.subTest(display=display):
                result = subprocess.run(['gjs', TRAY], env={'PATH': '/usr/bin:/bin', **display},
                                        capture_output=True, check=True, timeout=5)
                self.assertEqual(result.stderr + result.stdout, b'')

    @unittest.skipUnless(all(shutil.which(name) for name in ('gjs', 'xvfb-run', 'dbus-run-session', 'xauth'))
                         and hasattr(os, 'geteuid') and os.geteuid(), 'requires an unprivileged Ubuntu desktop')
    def test_panel(self):
        if subprocess.call(['gjs', '-c', 'imports.gi.versions.Gtk="3.0"; imports.gi.Gtk; imports.gi.Dbusmenu;'],
                           stderr=subprocess.DEVNULL):
            self.skipTest('requires GTK 3 and DBusMenu introspection')
        if subprocess.call(['/usr/bin/python3', '-c', 'import gi;gi.require_version("Gtk","3.0")'],
                           stderr=subprocess.DEVNULL):
            self.skipTest('requires python3-gi for the fake panel')
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            source = TRAY.read_text()
            for original, fixture in [('/usr/bin/decklab-open', 'launcher'), ('/run/decklab-web/listener', 'listener'),
                                      ('/usr/lib/decklab/installation.json', 'installation.json')]:
                self.assertIn(original, source)
                source = source.replace(original, str(directory / fixture))
            (directory / 'tray').write_text(source)
            launcher = directory / 'launcher'
            launcher.write_text('''#!/bin/sh
set -eu
case "$#" in
  0) echo open >>calls ;;
  1) test "$1" = --print-url
     if test -f override; then cat override; else cat listener; fi
     if test -f hold; then
       touch in-flight
       timeout 5 sh -c 'while test -f hold; do sleep 0.02; done'
     fi ;;
  *) exit 1 ;;
esac
''')
            launcher.chmod(0o700)
            for language in ('zh_CN', 'en'):
                with self.subTest(language=language):
                    env = dict(PATH='/usr/bin:/bin', HOME=tmp, XDG_RUNTIME_DIR=tmp, LANGUAGE=language,
                               LANG='C.UTF-8', NO_AT_BRIDGE='1', GIO_USE_VFS='local', GSETTINGS_BACKEND='memory')
                    subprocess.run(['dbus-run-session', '--', 'xvfb-run', '-a', '/usr/bin/python3',
                                    ROOT / 'tests/ubuntu/tray_panel.py'], check=True, cwd=tmp, env=env, timeout=35)
