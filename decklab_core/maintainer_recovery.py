"""Board maintainers confirm recovery of holds on boards in their scope.

The Web edge authenticates the caller and sends RECOVERY_HEADER only for a
maintainer; it never copies the header from the request. The collector checks
the board scope and the center exclusion here, then runs the existing owner
recovery so its revision, attempt, stop and reason checks stay unchanged.
Holds created under a center allocation remain with the center.
"""
import json
import logging
import re
import sqlite3

from .tasks import TaskError

RECOVERY_HEADER = 'X-DeckLab-Recovery-Maintainer'
RECOVERY_ROUTES = frozenset(('/api/task-recovery', '/api/input-release', '/api/flash-recovery', '/api/image-prepare'))
_ACTOR = re.compile(r'(?:shared-agent|collaborator)/[0-9a-f]{16}')
CENTER_HOLD = '此占用来自中心分配，请在中心处理'
_LOG = logging.getLogger(__name__)


def edge_principal(grant, member):
    """The maintainer a recovery is attributed to, or None for other callers.

    A device grant (including a center grant) is pinned to its board; an
    all-devices grant and a named Web invitation cover the whole station.
    """
    if grant:
        if grant.get('role') == 'maintainer' and grant.get('scope') in ('device', 'all'):
            return {'actor': grant['actor'], 'serial': grant['serial'] if grant['scope'] == 'device' else ''}
        return None
    if member and member.get('role') == 'maintainer':
        return {'actor': 'collaborator/' + member['id'], 'serial': ''}
    return None


def header_value(principal):
    return json.dumps(principal, separators=(',', ':'), ensure_ascii=True)


def principal_from(headers, actor):
    """Read the edge assertion; it must name the actor of this request."""
    raw = headers.get(RECOVERY_HEADER)
    if raw is None:
        return None
    try:
        value = json.loads(raw)
    except ValueError:
        value = None
    if (not isinstance(value, dict) or set(value) != {'actor', 'serial'}
            or not isinstance(value['actor'], str) or not _ACTOR.fullmatch(value['actor'])
            or not isinstance(value['serial'], str) or len(value['serial']) > 100):
        raise TaskError('invalid recovery maintainer', 400)
    member = actor == 'web' and value['actor'].startswith('collaborator/')
    if actor != value['actor'] and not member:
        raise TaskError('recovery maintainer does not match the request actor', 403)
    return value


def task_serials(task):
    return sorted({serial for serial in task.get('board_targets') or [] if isinstance(serial, str) and serial})


def awaits_recovery(task):
    """A finished task whose cleanup or USB hold still needs a recovery confirmation."""
    if task.get('state') in ('queued', 'running'):
        return False
    result = task.get('result') if isinstance(task.get('result'), dict) else {}
    flash = task.get('flash') if isinstance(task.get('flash'), dict) else {}
    confirmed = (result.get('recovery_confirmation') or flash.get('recovery_confirmation'))
    return not confirmed and (result.get('cleanup_confirmed') is False or flash.get('recovery_required') is True
                              or flash.get('cleanup_confirmed') is False)


def authorize(manager, principal, serials, *, task=None, lease=None):
    """Allow only boards in scope and holds that no center allocation owns."""
    serials = sorted(set(serials))
    if not serials:
        raise TaskError('只有管理员可以恢复不属于具体板卡的占用', 403)
    if principal['serial'] and serials != [principal['serial']]:
        raise TaskError('只能恢复授权板卡上的占用', 403)
    if (task and str(task.get('actor') or '').startswith('fleet/')
            or lease and str(lease.get('actor') or '').startswith('fleet/')):
        raise TaskError(CENTER_HOLD, 403)
    # A maintainer the center delegated through a ticket recovers its own work;
    # the station's other maintainers leave that work to the center.
    grants = getattr(manager, 'agent_grants', None)
    for holder in {str((task or {}).get('actor') or ''), str((lease or {}).get('actor') or '')} - {'', principal['actor']}:
        if not holder.startswith('shared-agent/'):
            continue
        if grants is None:
            raise TaskError('无法核对占用是否来自中心分配，请稍后重试', 503)
        if grants.center_actor(holder):
            raise TaskError(CENTER_HOLD, 403)
    store = getattr(manager, 'store', None)
    if store is None:
        return _authorize_native(manager, serials, task)
    try:
        with store.lock:
            db = store.db
            for serial in serials:
                # While an allocation holds the board, every hold on it stays with the center.
                if db.execute("SELECT 1 FROM board_input_owners WHERE serial=? AND state!='released' "
                              "AND actor LIKE 'fleet/%' LIMIT 1", (serial,)).fetchone():
                    raise TaskError(CENTER_HOLD, 403)
            leases = []
            if lease and lease.get('id'):
                leases.append(lease['id'])
            if task:
                # A delegated task records the allocation's lease it ran under.
                leases += [row[0] for row in db.execute(
                    "SELECT json_extract(document,'$.board_lease_id') FROM flash_details "
                    'WHERE task_id=? AND json_valid(document) '
                    "UNION SELECT json_extract(result,'$.reservation_id') FROM tasks "
                    'WHERE id=? AND json_valid(result)', (task['id'], task['id']))]
            for lease_id in leases:
                if isinstance(lease_id, str) and lease_id and db.execute(
                        'SELECT 1 FROM fleet_claims WHERE id=?', (lease_id,)).fetchone():
                    raise TaskError(CENTER_HOLD, 403)
    except sqlite3.Error as error:
        raise TaskError('无法核对占用是否来自中心分配，请稍后重试', 503) from error
    return serials


def _authorize_native(manager, serials, task):
    """The Go registry owns the center claims, so it answers whether one holds the board or the task."""
    owner = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
    if owner is None:
        raise TaskError('无法核对占用是否来自中心分配，请稍后重试', 503)
    fields = {'task_id': task['id']} if task and task.get('id') else {}
    try:
        for serial in serials:
            if owner.board_lease('status', serial=serial, actor='web', client_id='', center_hold=True,
                                 **fields).get('center_hold') is True:
                raise TaskError(CENTER_HOLD, 403)
    except TaskError as error:
        if str(error) == CENTER_HOLD:
            raise
        raise TaskError('无法核对占用是否来自中心分配，请稍后重试', 503) from error
    return serials


def audit(manager, principal, serials, kind, identity, reason):
    """Record who confirmed the recovery; the registry receipt names the owner path."""
    from .native_terminal_journal import terminal_journal
    detail = '%s %s: %s' % (kind, identity, str(reason or '').strip())
    journal = terminal_journal(manager)
    for serial in serials:
        try:
            journal.event(serial, principal['actor'], 'maintainer-recovery', detail[:2048])
        except Exception:
            # The recovery already happened; a lost audit row must not report it as failed.
            _LOG.exception('Cannot record the maintainer recovery event')
