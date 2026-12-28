"""One ephemeral root for installer tests, with no keys or live store access."""
from functools import lru_cache
import os
from pathlib import Path
import shutil
import subprocess
import unittest


@lru_cache(maxsize=4)
def synthetic_pem(name='Station Test CA', *, ca=True):
    if not shutil.which('openssl'):
        raise unittest.SkipTest('requires openssl for an ephemeral certificate')
    config = ('[req]\ndistinguished_name=dn\nprompt=no\nx509_extensions=ext\n'
              f'[dn]\nCN={name}\n[ext]\nbasicConstraints=critical,CA:{"TRUE" if ca else "FALSE"}\n')
    return subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-days', '1', '-nodes',
                           '-keyout', os.devnull, '-config', '-'], input=config.encode('ascii'),
                          check=True, capture_output=True).stdout


def station_root(directory):
    path = Path(directory) / 'generated-test-root.pem'
    path.write_bytes(synthetic_pem())
    return path
