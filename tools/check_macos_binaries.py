"""Validate the Apple Silicon binaries on a Mac before starting package tests."""
import json
import os
import re
import subprocess
import sys

from tools import bundle_manifest


def check_commands(commands, minimum):
    # otool -L also lists each library's own install name. Only dependencies
    # are looked up by dyld; the two bundled libraries are opened by path.
    builds = 0
    for block in re.split(r'(?m)^Load command \d+$', commands):
        command = re.search(r'(?m)^\s*cmd (LC_\w+)$', block)
        if not command:
            continue
        name = command.group(1)
        if name == 'LC_BUILD_VERSION':
            builds += 1
            if not re.search(r'(?im)^\s*platform (?:1|macos)$', block):
                raise ValueError('Expected a macOS build')
            version = re.search(r'(?m)^\s*minos (\d+(?:\.\d+){0,2})$', block)
            if not version or tuple(map(int, version.group(1).split('.'))) > (minimum, 0, 0):
                raise ValueError('Native component requires a newer macOS')
        elif name.endswith('_DYLIB') and name != 'LC_ID_DYLIB':
            dependency = re.search(r'(?m)^\s*name (.+) \(offset \d+\)$', block)
            if not dependency or not dependency.group(1).startswith(('/usr/lib/', '/System/Library/')):
                raise ValueError('Unbundled native dependency')
    if builds != 1:
        raise ValueError('Expected one arm64 deployment target')


def check_binary(path, minimum=14):
    if sys.platform != 'darwin':
        return
    if path.suffix != '.dylib' and not os.access(path, os.X_OK):
        raise ValueError(f'Missing execute permission on {path.name}')
    subprocess.run(['/usr/bin/codesign', '--verify', '--strict', '--arch', 'arm64', path],
                   check=True, timeout=15)
    commands = subprocess.check_output(['/usr/bin/otool', '-arch', 'arm64', '-l', path],
                                       text=True, timeout=15)
    try:
        check_commands(commands, minimum)
    except ValueError as error:
        raise ValueError(f'{path.name}: {error}') from error


def check_bundle(root):
    inventory = bundle_manifest.verify(root)
    profile = json.loads((root / 'installation.json').read_bytes())['profile']
    minimum = {'macos-complete': 14, 'macos-usb-preview': 14, 'macos-preview': 12}[profile]
    native = [name for name, entry in inventory['files'].items() if entry['kind'] == 'native']
    for name in native:
        check_binary(root / name, minimum)
    if sys.platform == 'darwin':
        print(f'OK: {len(native)} Apple Silicon binaries, signature integrity, dependencies and macOS {minimum} target')
