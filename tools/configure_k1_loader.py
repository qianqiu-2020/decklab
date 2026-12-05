#!/usr/bin/env python3
"""Use documentation addresses in a K1 U-Boot source copy before building."""
import argparse
from pathlib import Path
import re


DOCUMENTATION_ADDRESSES = {
    'ipaddr': '192.0.2.2',
    'serverip': '192.0.2.3',
    'gatewayip': '192.0.2.1',
}


def replace_setting(text, pattern, value):
    updated, count = re.subn(pattern, lambda match: match[1] + value, text, flags=re.M)
    if count != 1:
        raise ValueError(f'Expected one K1 setting matching {pattern}')
    return updated


def configure(source):
    header = source / 'include/configs/k1-x.h'
    environment = source / 'board/spacemit/k1-x/k1-x.env'
    header_text, env_text = header.read_text(), environment.read_text()
    for name, address in DOCUMENTATION_ADDRESSES.items():
        header_text = replace_setting(header_text, rf'^(#define CONFIG_{name.upper()}[ \t]+)[^\n]*$', address)
        env_text = replace_setting(env_text, rf'^({name}=)[^\n]*$', address)
    env_text = replace_setting(env_text, r'^(mac_mapping_file=)[^\n]*$', '')
    header.write_text(header_text)
    environment.write_text(env_text)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('source', type=Path)
    configure(parser.parse_args().source)
