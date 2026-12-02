"""Content negotiation for local Web assets served by the control plane."""
from collections import OrderedDict
import gzip
import re
import threading

MAX_ASSET_BYTES = 512 * 1024
CACHE_BYTES = 1024 * 1024
_cache = OrderedDict()
_cache_lock = threading.Lock()


def header_list(headers, name):
    if hasattr(headers, 'get_all'):
        return ','.join(headers.get_all(name, []))
    return headers.get(name, '')


def encoding(header, gzip_available=True):
    qualities = {}
    for item in header.lower().split(','):
        coding, *params = (part.strip() for part in item.split(';'))
        if coding == 'x-gzip':
            coding = 'gzip'
        if coding not in ('gzip', '*', 'identity'):
            continue
        quality = '1'
        for param in params:
            key, _, value = param.partition('=')
            if key.strip() == 'q':
                quality = value.strip()
        valid = re.fullmatch(r'(?:0(?:\.\d{0,3})?|1(?:\.0{0,3})?)', quality)
        qualities[coding] = float(quality) if valid else 0
    wildcard = qualities.get('*')
    packed = qualities.get('gzip', wildcard or 0)
    plain = qualities.get('identity')
    if gzip_available and packed > 0 and (plain is None or packed >= plain):
        return 'gzip'
    if (plain is None and wildcard != 0) or (plain is not None and plain > 0):
        return 'identity'
    return None


def matches(tags, etag):
    return (tags.strip() == '*'
            or any(tag.strip().removeprefix('W/') == etag[2:] for tag in tags.split(',')))


def gzip_body(key, data):
    with _cache_lock:
        packed = _cache.get(key)
        if packed is not None:
            _cache.move_to_end(key)
            return packed
    packed = gzip.compress(data, compresslevel=1, mtime=0)
    with _cache_lock:
        if key not in _cache and len(packed) <= CACHE_BYTES:
            size = sum(map(len, _cache.values())) + len(packed)
            while _cache and (size > CACHE_BYTES or len(_cache) >= 128):
                size -= len(_cache.popitem(last=False)[1])
            _cache[key] = packed
    return packed
