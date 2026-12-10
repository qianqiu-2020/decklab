"""Go toolchain pins stay on releases that include the Windows stdio fix.

Go 1.25.0 through 1.26.8 and 1.27.0 through 1.27.1 change the completion mode of
an inherited overlapped stdout or stderr pipe while the os package starts. A
PowerShell build that later writes a large block to the same pipe then blocks
forever (golang/go#80979). The Windows build runs go.exe from these pins.
"""
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
FIRST_FIXED_PATCH = {(1, 26): 9, (1, 27): 2}


def includes_stdio_fix(version):
    parts = [int(part) for part in version.split('.')]
    major, minor, patch = (parts + [0, 0])[:3]
    if (major, minor) < (1, 25):
        return True
    if (major, minor) == (1, 25):
        return False
    return patch >= FIRST_FIXED_PATCH.get((major, minor), 0)


def pinned_versions():
    pins = []
    for path in sorted((ROOT / 'native').glob('*/*.mod')):
        for version in re.findall(r'^go (\d+\.\d+(?:\.\d+)?)$', path.read_text(encoding='utf-8'), re.MULTILINE):
            pins.append((path.relative_to(ROOT).as_posix(), version))
    for name in ('tools/build_go_fleet_center.py', 'packaging/kubernetes/fleet-center/Dockerfile',
                 *(p.relative_to(ROOT).as_posix() for p in sorted((ROOT / '.github/workflows').glob('*.yml')))):
        text = (ROOT / name).read_text(encoding='utf-8')
        for version in re.findall(r"GO(?:_)?TOOLCHAIN\s*=\s*'?go(\d+\.\d+(?:\.\d+)?)", text):
            pins.append((name, version))
        for version in re.findall(r'golang:(\d+\.\d+(?:\.\d+)?)', text):
            pins.append((name, version))
    return pins


class GoToolchainTest(unittest.TestCase):
    def test_fix_boundary(self):
        self.assertTrue(includes_stdio_fix('1.24.13'))
        self.assertFalse(includes_stdio_fix('1.25.0'))
        self.assertFalse(includes_stdio_fix('1.26.8'))
        self.assertTrue(includes_stdio_fix('1.26.9'))
        self.assertFalse(includes_stdio_fix('1.27.1'))
        self.assertTrue(includes_stdio_fix('1.27.2'))
        self.assertTrue(includes_stdio_fix('1.28'))

    def test_pins_include_windows_stdio_fix(self):
        pins = pinned_versions()
        self.assertTrue(any(name == 'native/mcp-gateway/go.mod' for name, _ in pins))
        self.assertTrue(any(name == 'tools/build_go_fleet_center.py' for name, _ in pins))
        stale = [f'{name}: go{version}' for name, version in pins if not includes_stdio_fix(version)]
        self.assertEqual(stale, [])


if __name__ == '__main__':
    unittest.main()
