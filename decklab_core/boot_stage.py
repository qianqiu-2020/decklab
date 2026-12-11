"""Shared boot-stage marker constants for the collector-side modules.

Both this module and decklab_mcp.py carry an identical copy so that
web-only component updates can ship decklab_mcp.py against an older
collector that does not yet include this file.  A test verifies that
the two copies stay in sync.
"""
import re

# Lines that contain these patterns are likely command echoes or
# fastboot diagnostics, not genuine boot-stage banners.
BOARD_STAGE_NOISE = re.compile(
    r'fastboot_handle_command|unknown variable|usb_[rt]x_bytes|getvar', re.I
)

# Ordered list of (stage_name, compiled_pattern) pairs.  Matching
# is done at the start of a console line after stripping the
# collector timestamp prefix.
BOARD_STAGE_MARKERS = (
    ('bootrom', re.compile(r'ROM: usb download handler')),
    ('spl', re.compile(r'U-Boot SPL \d{4}\.|DDR training consume')),
    ('uboot-download', re.compile(r'U-Boot \d{4}\.\d\d')),
    ('linux', re.compile(r'(?:\[\s*\d+\.\d+\]\s*)?Linux version \d|\S+ login:\s*$|Welcome to .*Linux')),
)
