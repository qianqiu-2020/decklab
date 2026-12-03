"""Use the Go station planner for one durable Fastboot registry snapshot."""
import re
import secrets

from . import adb_native
from .native_binary import bundled_gateway
from .tasks import TaskError


_IDENTIFIER = re.compile(r'[a-f0-9]{24}')


def _source_snapshot(observed, stored):
    """Support older installed workers before any state is written."""
    if len({row['endpoint'] for row in observed}) != len(observed):
        return {'error': 'duplicate-selector'}
    attachments = []
    for row in observed:
        previous = stored.get(row['endpoint'])
        reuse = bool(previous and previous['present'] and previous['fingerprint'] == row['fingerprint'])
        attachments.append({
            'id': previous['id'] if previous else secrets.token_hex(12),
            'generation': previous['generation'] if reuse else secrets.token_hex(12),
            'reuse': reuse,
        })
    return {'attachments': attachments}


def plan_flash_snapshot(observed, stored):
    try:
        binary = bundled_gateway()
        if binary is not None and adb_native._worker.supports_flash_snapshot(binary):
            plan = adb_native.decide_flash_snapshot(binary, {'observed': observed, 'stored': list(stored.values())})
        else:
            plan = _source_snapshot(observed, stored)
    except (OSError, RuntimeError, ValueError):
        raise TaskError('flashing discovery cannot reconcile the USB snapshot', 503) from None
    if plan == {'error': 'duplicate-selector'}:
        raise TaskError('multiple flashing devices occupy the same physical selector', 409)
    if not isinstance(plan, dict):
        raise TaskError('invalid flashing discovery attachment plan', 502)
    attachments = plan.get('attachments')
    if set(plan) != {'attachments'} or not isinstance(attachments, list) or len(attachments) != len(observed):
        raise TaskError('invalid flashing discovery attachment plan', 502)
    ids, generations = set(), set()
    for found, entry in zip(observed, attachments):
        if (not isinstance(entry, dict) or set(entry) != {'id', 'generation', 'reuse'}
                or type(entry['reuse']) is not bool or any(not isinstance(entry[key], str)
                or not _IDENTIFIER.fullmatch(entry[key]) for key in ('id', 'generation'))):
            raise TaskError('invalid flashing discovery attachment plan', 502)
        target_id, generation = entry['id'], entry['generation']
        previous = stored.get(found['endpoint'])
        if (target_id in ids or generation in generations or previous and target_id != previous['id']
                or entry['reuse'] and (not previous or not previous['present'] or generation != previous['generation']
                                       or previous['fingerprint'] != found['fingerprint'])
                or not entry['reuse'] and previous and generation == previous['generation']):
            raise TaskError('flashing discovery attachment plan conflicts with stored identity', 502)
        ids.add(target_id)
        generations.add(generation)
    return attachments
