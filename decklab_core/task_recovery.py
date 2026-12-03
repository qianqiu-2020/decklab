"""Resolve a confirmed task cleanup before changing its durable holds."""
from .tasks import TaskError, TaskPolicyUnavailable, _native_task_policy


_TERMINAL = ('failed', 'cancelled', 'interrupted', 'completed')
_FLASH_KINDS = ('flash', 'flash-inspect', 'image-prepare', 'ram-boot', 'board-test', 'team-plan')
_ERRORS = {
    'operation': {
        'changed': ('operation changed or its worker has not stopped', 409),
        'missing': ('task has no operation cleanup recovery', 409),
        'unready': ('operation recovery resources changed', 409),
    },
    'flash': {
        'changed': ('flash recovery execution attempt changed', 409),
        'active': ('flash task is still active; cancel and confirm it stopped before recovery', 409),
        'missing': ('flash task has no recovery reservation', 409),
        'unready': ('flash resources have not entered recovery state', 409),
        'artifact-service': ('artifact cleanup service is required to confirm recovery', 503),
    },
}


def _source_recovery(snapshot):
    kind, holds = snapshot['kind'], snapshot['holds']
    active = snapshot['worker_active'] or snapshot['state'] not in _TERMINAL
    resources = [hold['resource'] for hold in holds]
    claims = []
    if 'operation' in snapshot:
        operation = snapshot['operation']
        expected = operation['expected_updated']
        if expected is not None and operation['previous_updated'] == expected and operation['same_reason']:
            return {'action': 'replay'}
        if active or operation['updated'] != expected:
            return {'action': 'changed'}
        remote = kind in ('adb-command', 'ssh-command')
        if not operation['needs_cleanup'] or not (remote or kind == 'serial-command' or kind.startswith('hardware-')):
            return {'action': 'missing'}
        allowed = ('board:', 'board-test-usb:') if remote else ('board:',)
        if not holds or any(hold['state'] != 'recovery' or not hold['resource'].startswith(allowed) for hold in holds):
            return {'action': 'unready'}
        audit = [resource[6:] for resource in resources if resource.startswith('board:')]
    else:
        flash = snapshot['flash']
        expected = flash['expected_attempt']
        if kind not in _FLASH_KINDS or not expected or flash['attempt'] != expected:
            return {'action': 'changed'}
        if active:
            return {'action': 'active'}
        if not holds:
            return {'action': 'replay' if flash['previous_attempt'] == expected else 'missing'}
        if any(hold['state'] != 'recovery' for hold in holds):
            return {'action': 'unready'}
        if flash['claims'] and not flash['artifact_service']:
            return {'action': 'artifact-service'}
        claims, audit = flash['claims'], flash['audit_targets']
    plan = {'action': 'release', 'resources': resources}
    if claims:
        plan['claims'] = claims
    if audit:
        plan['audit'] = audit
    return plan


def plan_recovery(snapshot):
    plan = _native_task_policy({'event': 'recover-holds', 'recovery': snapshot})
    if plan is None:
        plan = _source_recovery(snapshot)
    action = plan.get('action')
    if not isinstance(action, str):
        raise TaskPolicyUnavailable()
    errors = _ERRORS['operation' if 'operation' in snapshot else 'flash']
    if action in errors and set(plan) == {'action'}:
        raise TaskError(*errors[action])
    flash = snapshot.get('flash')
    if plan == {'action': 'replay'}:
        if flash:
            # The caller may remove its temporary workspace after a replay.
            # Only an already released original attempt can take that path.
            if (not snapshot['holds'] and not snapshot['worker_active'] and snapshot['state'] in _TERMINAL
                    and flash['expected_attempt'] and flash['expected_attempt'] == flash['attempt'] == flash['previous_attempt']):
                return None
        else:
            operation = snapshot['operation']
            if (operation['expected_updated'] is not None and operation['same_reason']
                    and operation['previous_updated'] == operation['expected_updated']):
                return None
        raise TaskPolicyUnavailable()
    resources = [hold['resource'] for hold in snapshot['holds']]
    claims = flash['claims'] if flash else []
    audit = flash['audit_targets'] if flash else [resource[6:] for resource in resources if resource.startswith('board:')]
    if (action != 'release' or set(plan) - {'action', 'resources', 'claims', 'audit'}
            or snapshot['worker_active'] or not resources
            or claims and not flash['artifact_service']
            or plan.get('resources') != resources or plan.get('claims', []) != claims
            or plan.get('audit', []) != audit or any(hold['state'] != 'recovery' for hold in snapshot['holds'])):
        raise TaskPolicyUnavailable()
    return plan
