"""Run Linux board command fixtures on a Linux or Windows development host."""

import functools
import os
from pathlib import Path
import shutil
import subprocess


@functools.lru_cache(maxsize=1)
def _shell_executable():
    if os.name != 'nt':
        return '/bin/sh'
    git = shutil.which('git')
    if git:
        for parent in Path(git).resolve().parents:
            shell = parent / 'usr' / 'bin' / 'sh.exe'
            if shell.is_file():
                return str(shell)
    raise FileNotFoundError('Git for Windows is required for the Linux board shell fixtures')


def board_shell(script, *arguments):
    # Starting sh.exe directly skips Git Bash's PATH initialization.
    if os.name == 'nt':
        script = 'export PATH="/usr/bin:$PATH"\n' + script
    return [_shell_executable(), '-c', script, *arguments]


def board_path(path):
    if os.name != 'nt':
        return str(path)
    return subprocess.run(
        board_shell('cygpath -u "$1"', 'decklab-fixture', str(path)),
        capture_output=True, encoding='utf-8', check=True, timeout=5,
    ).stdout.rstrip('\r\n')
