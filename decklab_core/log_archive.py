"""Index daily serial logs into boot epochs without rewriting the archives."""
import hashlib
import heapq
import os
import re
from contextlib import nullcontext
from datetime import datetime
from itertools import islice
from .archive_io import open_archive
from .archive_scan import boot_snapshot, recent_slice, scan_blocks, scanner


STAMP = re.compile(br'^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)  ')
BOOT_MARKERS = (
    (re.compile(br'(?:^|\x00)sys:\s*0x[0-9a-f]+', re.I), 'Boot ROM'),
    (re.compile(br'^U-Boot SPL \d{4}\.\d{2}', re.I), 'U-Boot SPL'),
    (re.compile(br'^U-Boot \d{4}\.\d{2}', re.I), 'U-Boot'),
    (re.compile(br'^(?:<\d+>)?(?:\[\s*\d+(?:\.\d+)?\]\s*)?Linux version \d', re.I), 'Linux'),
    (re.compile(br'^(?:ROM: usb download handler|fastboot_handle_command: continue)\b', re.I), 'firmware handoff'),
    (re.compile(br'^(?:Starting kernel \.\.\.|EFI stub: Booting Linux\b|'
                br'(?:<\d+>)?\[\s*0(?:\.0+)?\]\s*Booting Linux on\b)', re.I), 'kernel handoff'),
)


def _marker(line):
    # Remove our host timestamp and terminal paint codes, but never search
    # arbitrary text: journalctl pages and shell commands can quote banners.
    line = STAMP.sub(b'', line, count=1)
    if b'\x1b' in line:
        line = re.sub(br'\x1b\[[0-?]*[ -/]*[@-~]', b'', line)
    line = line.lstrip(b' \t\r\x00')
    for pattern, label in BOOT_MARKERS:
        if pattern.search(line):
            return label
    return ''


def _timestamp(line):
    match = STAMP.match(line)
    return match.group(1).decode('ascii') if match else ''


def _stamp_seconds(value):
    try:
        return datetime.strptime(value, '%Y-%m-%d %H:%M:%S').timestamp()
    except (TypeError, ValueError):
        return None


def _archive_date(entry):
    date = entry.get('date') or ''
    return '%s-%s-%s' % (date[:4], date[4:6], date[6:]) if re.fullmatch(r'\d{8}', date) else date


def _boot_id(name, offset):
    return 'boot-' + hashlib.sha256(f'{name}:{offset}'.encode()).hexdigest()[:16]


def boot_ids(boot):
    """Canonical ID, then only the former segment starts folded into this boot."""
    return (boot['id'], *boot.get('_legacy_ids', ()))


def boot_parts(boot, requested):
    """Keep a saved preview or MCP byte cursor relative to its original banner."""
    if requested == boot['id']:
        return boot['parts']
    name, offset = boot['_legacy_ids'][requested]
    for i, part in enumerate(boot['parts']):
        if part['file'] == name and part['start'] <= offset < part['end']:
            return [dict(part, start=offset, size=part['end'] - offset), *boot['parts'][i + 1:]]
    raise OSError('no such boot')


def boot_epochs(root, files, cache=None):
    """Return boot ranges spanning one or more chronological daily files.

    Boot ROM followed immediately by U-Boot/SPL is one boot, rather than two.
    Ranges use byte offsets so the original logs remain the source of truth.
    """
    ordered = sorted((entry for entry in files if entry.get('kind') == 'serial'),
                     key=lambda entry: (_archive_date(entry), entry.get('mtime', 0),
                                        entry.get('name', '')))
    snapshots = []
    candidates = []
    last_stamp = ''
    last_marker_kind = ''
    last_marker_time = None
    handoffs = {}
    for index, entry in enumerate(ordered):
        path = os.path.join(root, entry['name'])
        stat = os.stat(path)
        size = stat.st_size
        fingerprint = (root, stat.st_dev, stat.st_ino, size, stat.st_mtime_ns)
        cached = cache.get(entry['name']) if cache is not None else None
        if cached is not None and cached[0] == fingerprint:
            markers, file_last_stamp, resume, line_count, time_low, time_high, time_ordered = cached[1:]
        else:
            # Growing daily logs are indexed from the last complete line.
            # An incomplete trailing line is re-read once more bytes arrive.
            same_file = (cached is not None and cached[0][:3] == fingerprint[:3]
                         and cached[0][3] < size)
            markers = list(cached[1]) if same_file else []
            file_last_stamp = cached[2] if same_file else ''
            resume = cached[3] if same_file else 0
            line_count = cached[4] if same_file else 0
            time_low, time_high, time_ordered = cached[5:] if same_file else (b'', b'', True)
            with open_archive(path) as source:
                summary = boot_snapshot(source, resume, size, file_last_stamp)
                if summary is not None:
                    for offset, number in summary['candidates'] or ():
                        source.seek(offset)
                        line = source.readline(size - offset)
                        if not line.endswith(b'\n'):
                            raise OSError('archive changed while indexing boot markers')
                        if kind := _marker(line):
                            markers.append((offset, _timestamp(line), kind, line_count + number))
                    resume = summary['end']
                    line_count += summary['lines']
                    file_last_stamp = summary['last']
                    low = summary['low'].encode('ascii')
                    if low and (not time_low or low < time_low):
                        time_low = low
                    time_high = max(time_high, summary['high'].encode('ascii'))
                    time_ordered = time_ordered and summary['ordered']
                else:
                    source.seek(resume)
                    latest_stamp = file_last_stamp.encode('ascii')
                    while resume < size:
                        line = source.readline(size - resume)
                        if not line.endswith(b'\n'):
                            break
                        stamp = STAMP.match(line)
                        if stamp:
                            at = stamp.group(1)
                            time_ordered = time_ordered and latest_stamp <= at
                            if not time_low or at < time_low:
                                time_low = at
                            if at > time_high:
                                time_high = at
                            latest_stamp = at
                        lower = line.lower()
                        if (b'sys:' in lower or b'u-boot' in lower or b'linux' in lower or b'\x1b' in lower
                                or b'starting kernel' in lower or b'rom: usb download handler' in lower
                                or b'fastboot_handle_command: continue' in lower):
                            kind = _marker(line)
                            if kind:
                                markers.append((resume, latest_stamp.decode('ascii') if stamp else '', kind, line_count))
                        line_count += 1
                        resume += len(line)
                    file_last_stamp = latest_stamp.decode('ascii')
            if cache is not None:
                cache[entry['name']] = (fingerprint, markers, file_last_stamp, resume, line_count,
                                        time_low, time_high, time_ordered)
        # A snapshot ending in a line fragment can still match that line, so
        # only use timestamp bounds for files that ended at a newline.
        times = (time_low.decode('ascii'), time_high.decode('ascii'), time_ordered) if resume == size else None
        snapshots.append((entry['name'], size, _archive_date(entry), line_count + (resume < size), times))
        if file_last_stamp:
            last_stamp = file_last_stamp
        for offset, stamp, kind, line_index in markers:
            # Firmware banners and the first Linux banner form one boot.
            marker_time = _stamp_seconds(stamp)
            if kind in ('firmware handoff', 'kernel handoff'):
                if marker_time is not None:
                    handoffs[kind] = marker_time
                continue
            hint = handoffs.get('kernel handoff' if kind == 'Linux' else 'firmware handoff')
            handoffs.clear()
            elapsed = (marker_time - last_marker_time
                       if marker_time is not None and last_marker_time is not None else -1)
            close_chain = 0 <= elapsed <= (120 if kind == 'Linux' else 10)
            delayed = (0 <= elapsed <= 3600 and hint is not None and last_marker_time <= hint <= marker_time
                       and (kind != 'Linux' or marker_time - hint <= 10))
            same_chain = ((last_marker_kind == 'Boot ROM' and kind in ('U-Boot SPL', 'U-Boot'))
                          or (last_marker_kind == 'U-Boot SPL' and kind == 'U-Boot')
                          or (last_marker_kind in ('Boot ROM', 'U-Boot SPL', 'U-Boot')
                              and kind == 'Linux'))
            if candidates and same_chain and (close_chain or delayed):
                if not close_chain:
                    candidates[-1]['_legacy_ids'][_boot_id(entry['name'], offset)] = (entry['name'], offset)
                # Advance the phase even when it belongs to the same boot;
                # a later Linux-only restart must not chain to stale firmware.
                last_marker_kind, last_marker_time = kind, marker_time
                continue
            candidates.append({'file_index': index, 'offset': offset, 'line_index': line_index,
                               'started': stamp, 'marker': kind, '_legacy_ids': {}})
            last_marker_kind, last_marker_time = kind, marker_time

    epochs = []
    for number, start in enumerate(candidates):
        end = candidates[number + 1] if number + 1 < len(candidates) else None
        end_index = end['file_index'] if end else len(snapshots) - 1
        end_offset = end['offset'] if end else snapshots[end_index][1]
        parts = []
        line_end = 0
        for index in range(start['file_index'], end_index + 1):
            name, size, date, lines, times = snapshots[index]
            begin = start['offset'] if index == start['file_index'] else 0
            finish = end_offset if index == end_index else size
            if finish > begin:
                first_line = start['line_index'] if index == start['file_index'] else 0
                last_line = end['line_index'] if end and index == end_index else lines
                line_end += last_line - first_line
                parts.append({'file': name, 'date': date, 'start': begin, 'end': finish,
                              'size': finish - begin, 'line_end': line_end, 'file_index': index, 'times': times})
        dates = list(dict.fromkeys(part['date'] for part in parts))
        dates = [date for date in dates if date]
        epochs.append({
            'id': _boot_id(snapshots[start['file_index']][0], start['offset']),
            'number': number + 1,
            'started': start['started'],
            'ended': (end['started'] if end else last_stamp),
            'marker': start['marker'],
            'files': len(parts),
            'dates': dates,
            'cross_day': len(dates) > 1,
            'size': sum(part['size'] for part in parts),
            'parts': parts,
        })
        if start['_legacy_ids']:
            epochs[-1]['_legacy_ids'] = start['_legacy_ids']
    return list(reversed(epochs))


def read_epoch(root, epoch):
    data = bytearray()
    for part in epoch['parts']:
        path = os.path.join(root, part['file'])
        with open_archive(path) as source:
            source.seek(part['start'])
            remaining = part['end'] - part['start']
            while remaining:
                chunk = source.read(min(65536, remaining))
                if not chunk:
                    break
                data += chunk
                remaining -= len(chunk)
    return bytes(data)


ANSI = re.compile(r'\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07]*(?:\x07|\x1b\\))')


def read_line_context(path, anchor):
    """Read a bounded page around a byte offset in an append-only archive."""
    with open_archive(path) as source:
        size = os.fstat(source.fileno()).st_size
        if anchor is None:
            anchor = max(0, size - 1)
        if not 0 <= anchor <= max(0, size - 1):
            raise ValueError('日志定位已超出文件范围')
        start = max(0, anchor - 8192)
        source.seek(max(0, start - 1))
        starts_on_line = start == 0 or source.read(1) == b'\n'
        data = source.read(32768)
    if not data:
        return {'lines': [], 'focus': None, 'previous_off': None, 'next_off': None}
    offsets, rows = [], []
    offset = start
    for index, raw in enumerate(data.removesuffix(b'\n').split(b'\n')):
        offsets.append(offset)
        rows.append({'off': offset if index or starts_on_line else None,
                     'text': ANSI.sub('', raw.decode('utf-8', 'replace')).rstrip('\r')})
        offset += len(raw) + 1
    focus = max(index for index, offset in enumerate(offsets) if offset <= anchor)
    first, last = max(0, focus - 14), min(len(rows), focus + 43)
    previous = offsets[first] - 1 if offsets[first] else None
    next_offset = offsets[last] if last < len(rows) else start + len(data)
    return {'lines': rows[first:last], 'focus': rows[focus]['off'],
            'previous_off': previous, 'next_off': next_offset if next_offset < size else None}


def _preview_rows(records, start):
    at = start
    for line in records:
        yield {'off': at, 'text': ANSI.sub('', line.decode('utf-8', 'replace')).rstrip('\r')}
        at += len(line) + 1


def read_complete_preview(root, parts):
    """Read a small archive in one response, preserving the file behind each row."""
    byte_limit, line_limit = 512 * 1024, 4096
    total, count, buffers = 0, 0, []
    for part in parts:
        with open_archive(os.path.join(root, part['file'])) as source:
            size = os.fstat(source.fileno()).st_size
            start = part['start']
            end = size if part['end'] is None else part['end']
            length = end - start
            if length < 0 or end > size or total + length > byte_limit:
                return None
            source.seek(start)
            raw = source.read(length)
        if len(raw) != length:
            return None
        count += raw.count(b'\n') + bool(raw and not raw.endswith(b'\n'))
        if count > line_limit:
            return None
        buffers.append((part['file'], start, total, raw))
        total += length
    rows = []
    for name, start, base, raw in buffers:
        if raw:
            for row in _preview_rows(raw.removesuffix(b'\n').split(b'\n'), start):
                rows.append(dict(row, file=name, archive_off=base + row['off'] - start))
    return rows, total


def read_preview_page(path, start, end, offset=None, before=False, *, seek=False):
    """Read one bounded page using boundaries that can be followed in both directions."""
    with open_archive(path) as source:
        size = os.fstat(source.fileno()).st_size
        end = min(size, end) if end is not None else size
        cursor = (end if before else start) if offset is None else offset
        if seek:
            cursor = min(cursor, end)
            before = cursor == end
            if start < cursor < end:
                # An arbitrary byte position can fall inside a line or UTF-8 character.
                # Align to a nearby newline without scanning the whole file.
                left = max(start, cursor - 32768)
                source.seek(left)
                boundary = source.read(cursor - left).rfind(b'\n')
                if boundary >= 0 or left == start:
                    cursor = left + boundary + 1
                else:
                    source.seek(cursor)
                    for byte in source.read(min(3, end - cursor)):
                        if not 0x80 <= byte <= 0xBF:
                            break
                        cursor += 1
        if not start <= cursor <= end:
            raise ValueError('archive offset is outside the selected range')
        left = max(start, cursor - 32768) if before else cursor
        right = cursor if before else min(end, cursor + 32768)
        source.seek(left)
        raw = source.read(right - left)
        if before and left > start:
            skip = 0
            while skip < min(3, len(raw)) and 0x80 <= raw[skip] <= 0xBF:
                skip += 1
            left += skip
            raw = raw[skip:]
        elif not before and right < end and raw and b'\n' not in raw:
            lookahead = source.read(1)
            if lookahead and 0x80 <= lookahead[0] <= 0xBF:
                cut = len(raw) - 1
                while cut > max(0, len(raw) - 3) and 0x80 <= raw[cut] <= 0xBF:
                    cut -= 1
                raw = raw[:cut]
    if before and left > start and (boundary := raw.find(b'\n')) != -1 and boundary + 1 < len(raw):
        left += boundary + 1
        raw = raw[boundary + 1:]
    if not before and right < end and (boundary := raw.rfind(b'\n')) != -1:
        raw = raw[:boundary + 1]
    records = raw.removesuffix(b'\n').split(b'\n') if raw else []
    if len(records) > 128:
        if before:
            left += sum(len(line) + 1 for line in records[:-128])
            records = records[-128:]
        else:
            records = records[:128]
        right = left + sum(len(line) + 1 for line in records)
    else:
        right = left + len(raw)
    right = min(right, cursor if before else end)
    return list(_preview_rows(records, left)), left, right, end


def reversed_archive_lines(source, start, end):
    """Read newest lines first, preserving byte offsets across block boundaries."""
    fragments = []
    at_end = True
    cursor = end
    while cursor > start:
        right = cursor
        cursor = max(start, right - 65536)
        source.seek(cursor)
        block = source.read(right - cursor)
        if len(block) != right - cursor:
            raise OSError('archive changed while reading')
        records = block.split(b'\n')
        if len(records) == 1:
            fragments.append(block)
            continue
        tail = records.pop()
        position = right - len(tail)
        if not at_end or tail or fragments:
            yield position, tail + b''.join(reversed(fragments))
        at_end = False
        fragments.clear()
        for line in reversed(records[1:]):
            position -= len(line) + 1
            yield position, line
        fragments.append(records[0])
    if fragments:
        yield start, b''.join(reversed(fragments))


def _search_parts(epochs, since, until):
    for epoch in epochs:
        for part in reversed(epoch['parts']):
            times = part.get('times')
            if times and ((since and times[1] < since) or (until and times[0] > until)):
                continue
            yield epoch, part


def _ordered_by_time(parts):
    newer_start = ''
    previous_file = None
    for _, part in parts:
        if part['file'] == previous_file:
            continue
        previous_file = part['file']
        times = part.get('times')
        if not times or not times[0]:
            continue
        earliest, latest, ordered = times
        if not ordered or (newer_start and latest > newer_start):
            return False
        newer_start = earliest
    return True


def _search_matches(root, parts, query, since, until, anchor=None, source=None):
    needle = query.casefold()
    ascii_needle = needle.encode('ascii') if needle.isascii() else None
    time_filtered = bool(since or until)
    for epoch, part in parts:
        if anchor and (part['file'] != anchor[0] or not part['start'] <= anchor[1] < part['end']):
            continue
        file = nullcontext(source) if source is not None else open_archive(os.path.join(root, part['file']))
        with file as stream:
            lines = reversed_archive_lines(stream, part['start'], part['end'])
            for index, (file_offset, raw) in enumerate(lines):
                if anchor:
                    if file_offset > anchor[1]:
                        continue
                    anchor = None
                stamp = _timestamp(raw) if time_filtered else ''
                if time_filtered and (not stamp or (since and stamp < since) or (until and stamp > until)):
                    continue
                # Count ordinary serial output without decoding every line.
                if ascii_needle is not None and raw.isascii() and b'\x1b' not in raw:
                    text = None
                    position = raw.rstrip(b'\r').lower().find(ascii_needle)
                else:
                    text = ANSI.sub('', raw.decode('utf-8', 'replace')).rstrip('\r')
                    position = text.casefold().find(needle)
                if position >= 0:
                    yield (epoch, part, part['line_end'] - index, file_offset, stamp, text, position, raw)


def _search_row(match):
    epoch, part, number, file_offset, stamp, text, position, raw = match
    if text is None:
        text = raw.decode('ascii').rstrip('\r')
    start = max(0, position - 80)
    return {'id': epoch['id'], 'number': epoch['number'], 'at': stamp or _timestamp(raw),
            'started': epoch['started'], 'date': part.get('date', ''),
            'file': part['file'], 'line': number, 'file_off': file_offset,
            'excerpt': ('…' if start else '') + text[start:start + 320]
            + ('…' if start + 320 < len(text) else '')}


def _search_out_of_order(root, parts, query, offset, limit, since, until, anchor, count_all, executable):
    """Read overlapping capture times in order, stopping before provably older files."""
    file_order = {part['file']: part.get('file_index', 0) for _, part in parts}

    upper = None
    if anchor:
        span = next(((epoch, part) for epoch, part in parts
                     if part['file'] == anchor[0] and part['start'] <= anchor[1] < part['end']), None)
        if span is None:
            return [], 0
        epoch, part = span
        with open_archive(os.path.join(root, part['file'])) as source:
            source.seek(anchor[1])
            stamp = _timestamp(source.readline(part['end'] - anchor[1]))
        upper = (stamp or epoch['started'], file_order[anchor[0]], anchor[1])

    by_file = {}
    latest = {}
    for epoch, part in parts:
        name = part['file']
        by_file.setdefault(name, []).append((epoch, part))
        times = part.get('times')
        latest[name] = max(latest.get(name, ''), epoch['started'] or '', times[1] if times else '9999')

    prefix, matched = [], 0
    cap = offset + limit + (not count_all)
    for name in sorted(by_file, key=latest.get, reverse=True):
        if not count_all and len(prefix) == cap and prefix[0][0][0] > latest[name]:
            break
        if executable:
            blocks = scan_blocks(root, by_file[name], executable, query, since, until, order='clock')
        else:
            blocks = ((epoch, part, -1, None, None) for epoch, part in by_file[name])
        for epoch, part, hits, source, bounds in blocks:
            if hits == 0:
                continue
            if bounds:
                low = (bounds[0], file_order[name], part['start'])
                high = (bounds[1], file_order[name], part['end'] - 1)
                if upper is not None and low > upper:
                    continue
                if hits >= 0 and len(prefix) == cap and high < prefix[0][0] and (upper is None or high <= upper):
                    matched += hits
                    continue
            for match in _search_matches(root, [(epoch, part)], query, since, until, source=source):
                # Render an excerpt only when this row enters the requested page prefix.
                at = match[4] or _timestamp(match[-1]) or epoch['started']
                position = (at, file_order[name], match[3])
                if upper is not None and position > upper:
                    continue
                matched += 1
                if len(prefix) < cap:
                    heapq.heappush(prefix, (position, _search_row(match)))
                elif position > prefix[0][0]:
                    heapq.heapreplace(prefix, (position, _search_row(match)))
    else:
        return [row for _, row in sorted(prefix, reverse=True)[offset:offset + limit]], matched
    return [row for _, row in sorted(prefix, reverse=True)[offset:offset + limit]], None


def _search_indexed(root, parts, executable, query, offset, limit, since, until, anchor, count_all):
    if anchor:
        parts = next((parts[i:] for i, (_, p) in enumerate(parts)
                      if p['file'] == anchor[0] and p['start'] <= anchor[1] < p['end']), [])
    # The next page often shares this short tail with the first one. Keep
    # both interactive, including searches anchored while a live log grows.
    if not count_all:
        head = _search_matches(root, recent_slice(root, parts), query, since, until, anchor)
        page = list(islice((match for index, match in enumerate(head) if index >= offset), limit + 1))
        if len(page) > limit:
            return [_search_row(m) for m in page[:limit]], None

    results, matched = [], 0
    for epoch, part, hits, source, _ in scan_blocks(root, parts, executable, query, since, until):
        if anchor and part['start'] > anchor[1]:
            continue
        block_anchor, anchor = anchor, None
        if block_anchor:
            hits = -1
        previous = matched
        if hits >= 0 and (hits == 0 or matched + hits <= offset or len(results) == limit):
            matched += hits
        else:
            for match in _search_matches(root, [(epoch, part)], query, since, until, block_anchor, source):
                matched += 1
                if matched > offset and len(results) < limit:
                    results.append(_search_row(match))
                if not count_all and matched > offset + limit:
                    return results, None
                if hits >= 0 and len(results) == limit:
                    # The rest of this block has an exact count already.
                    matched = previous + hits
                    break
        if not count_all and matched > offset + limit:
            return results, None
    return results, matched


def search_epochs(root, epochs, query, offset=0, limit=20, *, since='', until='', count_all=False, anchor=None):
    """Page newest matching lines first, optionally computing the exact total."""
    parts = list(_search_parts(epochs, since, until))
    ordered = _ordered_by_time(parts)
    executable = scanner(parts)
    if ordered and executable:
        results, matched = _search_indexed(root, parts, executable, query, offset, limit, since, until, anchor, count_all)
    elif ordered:
        results = []
        matched = 0
        matches = _search_matches(root, parts, query, since, until, anchor)
        for matched, match in enumerate(matches, 1):
            if matched <= offset:
                continue
            if len(results) < limit:
                results.append(_search_row(match))
            elif not count_all:
                return {'results': results, 'offset': offset, 'next_offset': offset + limit, 'more': True}
    else:
        results, matched = _search_out_of_order(root, parts, query, offset, limit, since, until, anchor, count_all, executable)
    if matched is None:
        return {'results': results, 'offset': offset, 'next_offset': offset + limit, 'more': True}
    more = matched > offset + limit
    return {'results': results, 'offset': offset, 'next_offset': offset + limit if more else None,
            'more': more, 'total': matched}
