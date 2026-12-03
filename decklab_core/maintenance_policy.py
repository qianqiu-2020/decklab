"""Authorize a collector board/USB resource snapshot through the station worker."""
from pathlib import Path
import sys

from .tasks import TaskError


class MaintenancePolicyUnavailable(TaskError):
    def __init__(self):
        super().__init__('工位的设备占用组件无法确认本次请求', 503)


def _source_plan(snapshot):
    operation = snapshot['operation']
    resources = snapshot['resources']
    for row in resources:
        if row['held']:
            return {'code': 'held', 'resource': row['name']}
    for row in resources:
        if operation == 'exclusive' and row['exclusive']:
            return {'code': 'exclusive-active', 'resource': row['name']}
        if row['active']:
            return {'code': 'local-activity', 'resource': row['name']}
    if operation == 'lease-idle' and snapshot['background_task']:
        return {'code': 'background-task'}
    target = snapshot.get('target')
    if target and (not target['present'] or not target['generation']
                   or target['generation'] != target['expected_generation']
                   or target['serial'] != target['expected_serial']):
        return {'code': 'stale-target'}
    return {'code': 'allow', 'resources': [row['name'] for row in resources]}


def plan_maintenance(snapshot):
    from .adb_native import decide_board_maintenance
    from .native_binary import bundled_gateway

    try:
        binary = bundled_gateway()
        if binary is None and (getattr(sys, 'frozen', False)
                               or (Path(__file__).resolve().parents[1] / 'installation.json').is_file()):
            raise MaintenancePolicyUnavailable()
        plan = decide_board_maintenance(binary, snapshot) if binary is not None else None
    except (OSError, RuntimeError, ValueError):
        raise MaintenancePolicyUnavailable() from None
    if plan is None:
        plan = _source_plan(snapshot)
    if not isinstance(plan, dict):
        raise MaintenancePolicyUnavailable()
    codes = {'held': 'held', 'local-activity': 'active', 'exclusive-active': 'exclusive'}
    code = plan.get('code')
    if not isinstance(code, str):
        raise MaintenancePolicyUnavailable()
    if code == 'allow' and set(plan) == {'code', 'resources'} and (
            plan['resources'] == [row['name'] for row in snapshot['resources']]):
        return plan
    if code in codes and set(plan) == {'code', 'resource'} and (
            code != 'exclusive-active' or snapshot['operation'] == 'exclusive'):
        if any(row['name'] == plan['resource'] and row[codes[code]] for row in snapshot['resources']):
            return plan
    if (set(plan) == {'code'} and (code == 'stale-target' and snapshot.get('target') is not None
            or code == 'background-task' and snapshot['operation'] == 'lease-idle' and snapshot['background_task'])):
        return plan
    raise MaintenancePolicyUnavailable()
