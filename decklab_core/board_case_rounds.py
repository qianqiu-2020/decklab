"""Read local board-test evidence by its original task and board."""
import json
import re

from .artifact_actions import ArtifactActions
from .tasks import TaskError


def round_summary(row):
    summary = {key: value for key, value in row.items()
               if key not in ('preflight', 'submit', 'last_readback', 'commands')}
    if row.get('commands'):
        summary['command_results'] = [
            {key: command[key] for key in ('index', 'status', 'expected_matched') if key in command}
            for command in row['commands']]
    return summary


def _artifact(artifacts, artifact_id, task_id, serial, actor):
    row = artifacts.get(artifact_id, actor=actor, serial=serial)
    if row['task_id'] != task_id or row['direction'] != 'download' or row['state'] != 'available':
        raise TaskError('原任务的归档文件已不可用', 404)
    return row


def _archived_round(artifacts, report, task_id, serial, number, actor):
    _artifact(artifacts, report, task_id, serial, actor)
    # Full reports contain one bounded observation per line, in round order.
    with artifacts.open(report, actor=actor, serial=serial) as source:
        while line := source.readline(1024 * 1024 + 1):
            if len(line) > 1024 * 1024:
                raise TaskError('轮次归档内容无效', 502)
            if not line.strip():
                continue
            try:
                row = json.loads(line)
                index = row['round']
                if type(index) is not int or index < 1:
                    raise ValueError
                if index == number:
                    return round_summary(row)
                if index > number:
                    break
            except (KeyError, TypeError, ValueError) as error:
                raise TaskError('轮次归档内容无效', 502) from error
    return None


def _serial_range(actions, task_id, serial, result, row, actor):
    independent = row.get('serial_artifact_id')
    artifact_id = independent or (result.get('serial_artifact_id') if row.get('serial_size') else None)
    if not artifact_id:
        return None
    artifact = _artifact(actions.artifacts, artifact_id, task_id, serial, actor)
    offset = 0 if independent else row.get('serial_offset', 0)
    size = artifact['size'] if independent else row.get('serial_size')
    if type(offset) is not int or type(size) is not int or offset < 0 or size < 1 or offset + size > artifact['size']:
        raise TaskError('轮次串口范围与归档文件不符', 502)
    return {'artifact_id': artifact_id, 'offset': offset, 'size': size, 'sha256': artifact['sha256']}


def local_round_evidence(manager, serial, task_id, raw_number, *, actor='web'):
    if not re.fullmatch(r'[1-9][0-9]{0,8}', raw_number):
        raise TaskError('轮次必须为正整数')
    number = int(raw_number)
    task = manager.tasks.store.get(task_id)
    result = task.get('result') or {}
    if (task['kind'] != 'board-test' or result.get('source') == 'titanx' or task.get('board_targets') != [serial]
            or actor != 'web' and task['actor'] != actor):
        raise TaskError('该板卡没有此本地用例任务', 404)

    rows = [result.get('first_issue'), *result.get('recent_rounds', [])]
    row = next((item for item in rows if item and item.get('round') == number), None)
    actions = ArtifactActions(manager)
    if row is None and result.get('report_artifact_id'):
        row = _archived_round(actions.artifacts, result['report_artifact_id'], task_id, serial, number, actor)
    if row is None:
        raise TaskError('该任务尚无此轮回执', 404)

    evidence = {'task_id': task_id, 'serial': serial, 'round': row, 'serial_artifact': None}
    try:
        evidence['serial_artifact'] = _serial_range(actions, task_id, serial, result, row, actor)
        if not evidence['serial_artifact']:
            problem = row.get('serial_artifact_error') or result.get('serial_artifact_error')
            if problem:
                evidence['serial_error'] = problem
    except (OSError, TaskError):
        evidence['serial_error'] = '原任务的串口归档暂不可用或与轮次不符。'
    return evidence
