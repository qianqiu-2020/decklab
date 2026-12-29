"""Inventory Python runtime dependencies in a Debian package or installed Windows tree."""
import argparse
from collections import Counter
from hashlib import sha256
import io
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import tempfile
import zipfile


# Check the installed files, including DLLs with unrelated names and the actual
# targets of launchers. Build tooling and interpreter names in notices are fine.
RUNTIME = re.compile(r'(?:lib)?(?:pythonw?|pypy)(?:[0-9_.]*[0-9])?[dtm]?(?:\.dll|\.exe|\.zip|\.so(?:\.[0-9.]+)?|\.dylib)?$', re.I)
LAUNCH = re.compile(rb'''(?:^|[\s"'=/\\!;|&])(?:pythonw?|pypy)(?:[0-9]+(?:\.\d+)*)?(?:\.exe)?(?:\s|["';]|$)''', re.M | re.I)
DYNAMIC = (rb'libpython\d[\d.]*[dtm]?\.so[\d.]*\x00',
           rb'py(?:thon\d+[dtm]?\.dll|_initialize(?:ex|fromconfig)?|run_simplestringflags)\x00')
FOLD_LIMIT = 8 << 20
DEPENDENCY = re.compile(rb'(?mi)^(?:pre-)?depends:[^\n]*(?:\n[ \t][^\n]*)*')
PYTHON_PACKAGE = re.compile(rb'(?i)\b(?:lib)?(?:python|pypy)\d*[\w.+-]*\b')
ARCHIVE_LIMIT = 512 << 20


def _component(name):
    name = name.lower()
    if RUNTIME.fullmatch(name) or name in ('pyvenv.cfg', '__pycache__', 'site-packages', 'dist-packages'):
        return 'runtime'
    if name.endswith(('.py', '.pyw', '.pyc', '.pyo', '.pyd', '.whl', '.pyz', '.egg')):
        return 'python_module'
    return ''


def _has_python_symbols(content):
    # A match ends at its first NUL. Cut only there, so even an arbitrarily
    # long version suffix is intact. Keep ASCII folding bounded on large hosts.
    start = 0
    while start < len(content):
        end = content.rfind(b'\0', start, start + FOLD_LIMIT) + 1
        if end:
            folded = content[start:end].lower()
            if any(re.search(pattern, folded) for pattern in DYNAMIC):
                return True
        else:
            end = content.find(b'\0', start + FOLD_LIMIT) + 1
            if not end:
                return False
            # One oversized string. Search in place without copying it.
            segment = memoryview(content)[start:end]
            if any(re.search(pattern, segment, re.I) for pattern in DYNAMIC):
                return True
        start = end
    return False


def _inspect(name, content, executable, budget, depth=0):
    for part in name.replace('\\', '/').split('/'):
        if kind := _component(part):
            return kind
    if (b'MEI\014\013\012\013\016' in content or b'PYZ\0' in content and b'_MEIPASS' in content
            or _has_python_symbols(content)):
        return 'embedded_or_linked'
    if name.endswith(('.ps1', '.cmd', '.bat')):
        if content.startswith((b'\xff\xfe', b'\xfe\xff')):
            content = content.decode('utf-16').encode()
    if (content.startswith(b'#!') or executable or name.endswith(('.service', '.desktop', '.sh', '.ps1', '.cmd', '.bat'))):
        if b'\0' not in content and LAUNCH.search(content):
            return 'launcher'
    if content.startswith(b'PK\x03\x04') or name.endswith(('.zip', '.jar')):
        if depth >= 4:
            raise ValueError('Nested install archive exceeds scan depth')
        with zipfile.ZipFile(io.BytesIO(content)) as archive:
            for member in archive.infolist():
                budget[0] -= member.file_size
                if budget[0] < 0:
                    raise ValueError('Install archive exceeds inspection budget')
                kind = _inspect(member.filename, archive.read(member), member.external_attr >> 16 & 0o111, budget, depth+1)
                if kind:
                    return kind
    return ''


def inventory(root, *, control=None):
    root = Path(root)
    counts = Counter()
    files = 0
    budget = [ARCHIVE_LIMIT]
    if root.is_symlink() or not root.is_dir():
        raise ValueError('Missing installation tree')
    if control is not None:
        data = (control / 'control').read_bytes()
        for field in DEPENDENCY.findall(data):
            counts['package_dependency'] += len(PYTHON_PACKAGE.findall(field))
    for directory in (root, control):
        if directory is None:
            continue
        for parent, dirs, names in os.walk(directory, onerror=_unreadable):
            for name in dirs + names:
                path = Path(parent) / name
                mode = path.lstat().st_mode
                if stat.S_ISDIR(mode):
                    continue
                if stat.S_ISLNK(mode):
                    if any(_component(part) for part in [name, *Path(os.readlink(path)).parts]):
                        counts['runtime_link'] += 1
                    continue
                if not stat.S_ISREG(mode):
                    raise ValueError('Unexpected special file in install tree')
                if directory is root:
                    files += 1
                relative = path.relative_to(directory).as_posix().lower()
                if kind := _inspect(relative, path.read_bytes(), mode & 0o111, budget):
                    counts[kind] += 1
    if not files:
        raise ValueError('Empty installation tree')
    return {'schema': 1, 'files': files, 'findings': {key: counts[key] for key in sorted(counts) if counts[key]}}


def _unreadable(error):
    raise error


def deb_inventory(package):
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory) / 'root'
        control = Path(directory) / 'metadata'
        for option, target in (('--control', control), ('--extract', root)):
            subprocess.run(['dpkg-deb', option, str(package), str(target)], check=True)
        return inventory(root, control=control)


def _require_clean(result, minimum, platform):
    if (not isinstance(result, dict) or result.get('schema') != 1
            or type(result.get('files')) is not int or result['files'] < minimum or result.get('findings') != {}):
        raise ValueError(f'{platform} requires a clean installed Python dependency scan')


def upgraded_windows(report, *, migrating=False):
    upgrade = report.get('running_upgrade')
    if (not isinstance(upgrade, dict) or upgrade.get('version') != report['version']
            or not all(upgrade.get(key) is True for key in (
                'https_same_port_before_and_after', 'saved_tls_configuration_retained',
                'verified_direct_and_proxy', 'https_restart_with_launch_bind'))):
        raise ValueError('Missing Windows running upgrade verification')
    if migrating and (upgrade.get('previous_version') != '1.19.185'
                      or not re.fullmatch('[a-f0-9]{64}', str(upgrade.get('previous_setup_sha256')))
                      or upgrade['previous_setup_sha256'] == report['sha256']):
        raise ValueError('The first native release needs a Windows upgrade from 1.19.185')
    result = upgrade.get('python_inventory')
    _require_clean(result, report['bundle_files'], 'Windows upgrade')
    return result


def check_release(directory, assets, version, edition, receipt_name):
    windows = json.loads((directory / receipt_name).read_text(encoding='utf-8'))
    if (windows.get('version') != version or windows.get('edition') != edition
            or windows.get('sha256') != assets['windows']['sha256']
            or type(windows.get('bundle_files')) is not int or windows['bundle_files'] < 1):
        raise ValueError('Windows installation scan does not match this build')
    result = {'windows': windows.get('python_inventory')}
    _require_clean(result['windows'], windows['bundle_files'], 'Windows')
    # The first native candidate was tagged before its hardware checks finished.
    # Both builds must exercise the last published Python installer.
    migrating = version in ('1.19.186', '1.19.187')
    if migrating or 'running_upgrade' in windows:
        result['windows_upgrade'] = upgraded_windows(windows, migrating=migrating)
    linux = directory / assets['linux']['name']
    if linux.is_symlink() or sha256(linux.read_bytes()).hexdigest() != assets['linux']['sha256']:
        raise ValueError('Linux package changed before runtime check')
    result['linux'] = deb_inventory(linux)
    _require_clean(result['linux'], 1, 'Linux')
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('path', type=Path)
    args = parser.parse_args()
    result = inventory(args.path) if args.path.is_dir() else deb_inventory(args.path)
    print(json.dumps(result, sort_keys=True))
    return int(bool(result['findings']))


if __name__ == '__main__':
    raise SystemExit(main())
