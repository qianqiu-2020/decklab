"""Explicit software identity provisioning; ordinary probes only read the marker."""
import re
import shlex

MARKER_PATH = '/boot/decklab-id'
LEGACY_MARKER_PATH = '/boot/seriald-id'
UUID_PATTERN = '[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}'
MARKER_PATTERN = 'boot-' + UUID_PATTERN


def marker_serial(info):
    value = str(info.get('boot_marker') or '').strip()
    return value if re.fullmatch(MARKER_PATTERN, value) else ''


def read_command(path=MARKER_PATH):
    # Use the same bounded, symlink-rejecting read for both marker names.
    if path != MARKER_PATH:
        target = shlex.quote(str(path))
        return f"if [ -f {target} ] && [ ! -L {target} ]; then head -c 80 {target} 2>/dev/null | tr '\\r\\n' '  '; fi"
    return ("p=/boot/decklab-id;[ -e $p ]||[ -L $p ]||p=/boot/seriald-id;"
            "if [ -f $p ]&&[ ! -L $p ];then head -c80 $p 2>/dev/null|tr '\\r\\n' '  '; fi")


def init_command(path=MARKER_PATH, uuid_path='/proc/sys/kernel/random/uuid', *, marker=None, allow_create=True):
    """Create once using exclusive redirection (also works on FAT /boot partitions).

    A crash can leave a partial file: reject it on retry instead of replacing an identity.
    Paths are configurable only for isolated tests, never through the HTTP API.
    """
    legacy = 'l=/boot/seriald-id;[ -e $p ]||[ -L $p ]||{ [ ! -e $l ]&&[ ! -L $l ];}||p=$l;' if path == MARKER_PATH else ''
    if marker is not None and not re.fullmatch(MARKER_PATTERN, marker):
        raise ValueError('invalid boot marker attempt')
    if not allow_create and marker is None:
        raise ValueError('a retained marker must have an expected identity')
    generated = [
        'u=$(cat ' + shlex.quote(str(uuid_path)) + ' 2>/dev/null);',
        'if [ "${#u}" -ne 36 ] || ! printf "%s\\n" "$u" | LC_ALL=C grep -Eq '
        + shlex.quote('^' + UUID_PATTERN + '$') + '; then',
        'echo BOOT_MARKER_ERROR=random-uuid-unavailable; exit 1; fi;',
        'u=boot-"$u";',
    ] if marker is None else ['u=' + shlex.quote(marker) + ';']
    create = [
        *generated,
        '(umask 022; set -C; printf "%s\\n" "$u" > "$p") 2>/dev/null ||',
        '{ echo BOOT_MARKER_ERROR=create-failed; exit 1; };',
        'sync "$p" 2>/dev/null || { echo BOOT_MARKER_ERROR=sync-failed; exit 1; };',
        *(['state=created;'] if marker is not None else []),
    ] if allow_create else ['echo BOOT_MARKER_ERROR=registered-marker-missing; exit 1;']
    report = ('echo BOOT_MARKER_STATUS=ready' if marker is None else
              'printf "BOOT_MARKER_STATUS=%s\\nBOOT_MARKER_RECEIPT=%s\\n" "$state" "$v"')
    invalid = 'echo BOOT_MARKER_ERROR=invalid-existing-marker'
    if marker is not None:
        invalid = ('if [ "$state" = created ]; then echo BOOT_MARKER_ERROR=created-marker-readback-failed; else '
                   + invalid + '; fi')
    parts = [
        '(', 'p=' + shlex.quote(str(path)) + ';', legacy,
        *(['state=retained;'] if marker is not None else []),
        'if [ -L "$p" ] || { [ -e "$p" ] && [ ! -f "$p" ]; }; then',
        'echo BOOT_MARKER_ERROR=not-a-regular-file; exit 1; fi;',
        'if [ ! -e "$p" ]; then',
        *create, 'fi;',
        'v=$(head -c 80 "$p" 2>/dev/null);',
        'if [ "${#v}" -ne 41 ] || ! printf "%s\\n" "$v" | LC_ALL=C grep -Eq '
        + shlex.quote('^' + MARKER_PATTERN + '$') + '; then',
        invalid + '; exit 1; fi;',
        report, ')',
    ]
    return ' '.join(parts)


def attempt_receipt(raw, expected, observed):
    statuses, markers = [], []
    for line in raw.splitlines():
        if line.startswith('BOOT_MARKER_STATUS='):
            statuses.append(line.removeprefix('BOOT_MARKER_STATUS='))
        if line.startswith('BOOT_MARKER_RECEIPT='):
            markers.append(line.removeprefix('BOOT_MARKER_RECEIPT='))
    if (len(statuses) != 1 or statuses[0] not in ('created', 'retained')
            or len(markers) != 1 or not observed or markers[0] != observed
            or statuses[0] == 'created' and observed != expected):
        raise ValueError('无法核对原 /boot 标记写入回执')
    return {'status': statuses[0], 'marker': observed}
