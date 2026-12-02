"""Use the station binary to skip or count ordinary text in large archives."""
from itertools import groupby
import json
import os
import subprocess

from .archive_io import open_archive
from .native_binary import bundled_gateway


# Starting a subprocess is more expensive than scanning a short terminal tail.
MIN_SCAN_BYTES = 2 * 1024 * 1024


def _run(source, arguments, env=None):
    try:
        result = subprocess.run(arguments, stdin=source, env=env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                creationflags=getattr(subprocess, 'CREATE_NO_WINDOW', 0))
    except FileNotFoundError:
        return None
    return json.loads(result.stdout) if not result.returncode else None


def boot_snapshot(source, start, end, previous_stamp):
    if end - start < MIN_SCAN_BYTES or not (executable := bundled_gateway()):
        return None
    return _run(source, [executable, 'archive-boots', str(start), str(end), previous_stamp])


def _spans(root, group, executable, needle, since, until, order):
    # Bound the argv size on Windows hosts with thousands of short boots.
    for index in range(0, len(group), 256):
        batch = group[index:index + 256]
        if sum(p['end'] - p['start'] for _, p in batch) < MIN_SCAN_BYTES:
            for epoch, part in batch:
                yield epoch, part, -1, None, None
            continue
        name = batch[0][1]['file']
        ranges = ','.join('%d:%d' % (p['start'], p['end']) for _, p in batch)
        with open_archive(os.path.join(root, name)) as file:
            blocks = _run(file, [executable, 'archive-search', since, until, ranges, order],
                          env={**os.environ, 'DECKLAB_ARCHIVE_QUERY': needle})
            if blocks is None:
                # A reader may span a package upgrade. The reference reader will
                # also detect a shortened archive rather than trusting partial counts.
                for epoch, part in batch:
                    yield epoch, part, -1, file, None
                continue
            if len(blocks) != len(batch):
                raise OSError('incomplete archive scan')
            for (epoch, part), spans in zip(batch, blocks):
                line_end = part['line_end']
                for span in reversed(spans):
                    start, end, lines, matches = span['span']
                    bounds = None
                    if order == 'clock':
                        times = [span[key] for key in ('lo', 'hi') if key in span]
                        if span.get('unstamped'):
                            times.append(epoch['started'])
                        bounds = min(times), max(times)
                    block = {**part, 'start': start, 'end': end, 'line_end': line_end}
                    yield epoch, block, matches, file, bounds
                    line_end -= lines


def scan_blocks(root, parts, executable, query, since, until, order='physical'):
    folded = query.casefold()
    needle = folded.encode('ascii').hex() if folded.isascii() else '-'
    for _, group in groupby(parts, key=lambda row: row[1]['file']):
        yield from _spans(root, list(group), executable, needle, since, until, order)


def scanner(parts):
    if sum(p['end'] - p['start'] for _, p in parts) >= MIN_SCAN_BYTES:
        return bundled_gateway()
    return None


def recent_slice(root, parts):
    """Cheap first-page trial on recent bytes, using the same row coordinates."""
    remaining = MIN_SCAN_BYTES
    for epoch, part in parts:
        size = part['end'] - part['start']
        if size <= remaining:
            yield epoch, part
            remaining -= size
            if remaining == 0:
                return
        else:
            with open_archive(os.path.join(root, part['file'])) as source:
                cut = part['end'] - remaining
                source.seek(cut - 1)
                if source.read(1) != b'\n':
                    cut += len(source.readline(remaining))
            if cut < part['end']:
                yield epoch, {**part, 'start': cut}
            return
