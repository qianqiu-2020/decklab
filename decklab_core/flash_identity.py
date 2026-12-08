"""Read and correct a physical download target without binding a duplicate serial."""
from dataclasses import replace
import hashlib
import json
import re
import secrets

from .request_client import request_client_id, request_with_legacy_client_field
from .board_maintenance import maintenance_for
from .flash_discovery import _profile, _selector
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint, executor_capabilities
from .identity import usable_serial
from .tasks import TaskError


def validate_change(field, value):
    if field not in ('serial', 'mac') or not isinstance(value, str):
        raise TaskError('请选择序列号或以太网 MAC')
    if field == 'serial' and (not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]{5,31}', value)
                              or not usable_serial(value)):
        raise TaskError('序列号需要 6–32 位字母、数字、点、横线或下划线')
    if field == 'mac' and (not re.fullmatch(r'(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}', value)
                           or int(value[:2], 16) & 1 or value == '00:00:00:00:00:00'):
        raise TaskError('请输入有效的单播 MAC，例如 02:00:00:00:00:01')


def start(actions, discovery, payload, actor):
    if actor != 'web':
        raise TaskError('修改板载身份需要主访问身份', 403)
    if set(payload) - {'action', 'target_id', 'target_generation', 'client_id', 'actor', 'request_id',
                       'read_id', 'field', 'value'}:
        raise TaskError('invalid EEPROM request')
    writing = payload['action'] == 'eeprom-save'
    target, generation = payload.get('target_id'), payload.get('target_generation')
    if not isinstance(generation, str) or not generation:
        raise TaskError('请重新选择物理 USB 端口', 409)
    field, value = payload.get('field'), payload.get('value')
    digest = hashlib.sha256(json.dumps(request_with_legacy_client_field(payload), sort_keys=True).encode()).hexdigest()
    previous = actions.store.find_request(actor, payload.get('request_id'), digest)
    if previous:
        return actions.manager.tasks.store.get(previous)
    row = discovery.get(target, generation)
    selector = row['document']['device']
    if not discovery.argv or 'eeprom_identity' not in (executor_capabilities(discovery.argv) or ()):
        raise TaskError('请安装支持板载身份维护的刷机执行器', 409)
    if not selector.get('usb_address') or selector.get('vendor_id') != 0x361c:
        raise TaskError('请选择带 USB 位置的进迭时空下载设备', 409)
    if not writing and any(key in payload for key in ('read_id', 'field', 'value')):
        raise TaskError('读取操作不能携带写入字段')
    expected = {}
    if writing:
        validate_change(field, value)
        receipt = actions.manager.tasks.store.get(payload.get('read_id'))
        expected = (receipt or {}).get('result') or {}
        if (not receipt or receipt['state'] != 'completed' or receipt['actor'] != actor
                or expected.get('operation') != 'eeprom-read' or expected.get('target_id') != target
                or expected.get('target_generation') != generation or expected.get('usb') != selector
                or not re.fullmatch(r'[0-9a-f]{64}', expected.get('digest', ''))):
            raise TaskError('请先读取此 USB 端口的当前 EEPROM 内容', 409)
    maintenance = maintenance_for(actions.manager)
    attempt = secrets.token_hex(12)
    binding = FlashBinding(row.get('serial') or '', 1, '', {}, BoardControl(), SerialEndpoint('none'),
                           'auto-' + target, discovery.argv, selector, target_id=target, target_generation=generation)

    def run(context):
        clean = True
        try:
            current = discovery.get(target, generation)
            if current['document']['device'] != selector:
                raise TaskError('USB 连接已变化，请重新读取', 409)
            selected, current_generation = binding, generation
            if not writing:
                context.stage('reading-eeprom')
                detected = discovery.executor.discover(discovery.argv, probe=True, device=selector,
                                                       check=context.check)['devices']
                if len(detected) != 1 or _selector(detected[0]['device']) != selector:
                    raise TaskError('USB 连接已变化，请重新读取', 409)
                if detected[0].get('mode') == 'bootrom':
                    profile = _profile(detected[0].get('profile'))
                    selected = replace(binding, profile=profile['id'], profile_data=profile)
                    context.stage('preparing-loader')
                    prepared = discovery.executor.prepare_identity_reader(selected, context, attempt)
                    final_device = _selector(prepared['final_device'])
                    if final_device['port_path'] != selector['port_path']:
                        raise TaskError('下载设备已重新枚举到其他 USB 位置，请重新选择端口', 409)
                    current_generation = discovery.accept_prepared_target(target, generation, final_device,
                                                                          context.id, attempt, '', '')
                    selected = replace(selected, device=final_device)
            else:
                if field == 'serial' and value != expected['serial']:
                    with actions.manager.lock:
                        board = actions.manager.boards.get(value)
                        online = board and board.connection and board.connection.present
                    if online or any(other['id'] != target and other['present'] and other['serial'] == value
                                     for other in discovery._rows()):
                        raise TaskError('此序列号已用于其他在线板卡，请核对新编号', 409)
                context.issued()
                # Even an interrupted write invalidates old plans and read receipts.
                with discovery.lock:
                    current = discovery.get(target, generation)
                    current_generation = secrets.token_hex(12)
                    current.update(generation=current_generation, serial=None)
                    current['document'] = {key: current['document'][key] for key in
                                           ('device', 'endpoint', 'fingerprint', 'mode', 'usb_link_speed')
                                           if key in current['document']}
                    discovery._save(current)
            result = discovery.executor.board_eeprom(selected, field, value, expected.get('digest'), context.check)
            if (not isinstance(result.get('serial'), str) or not isinstance(result.get('mac'), str)
                    or not re.fullmatch(r'[0-9a-f]{64}', result.get('digest', '')) or writing and (
                        result.get('verify_result') != 'verified' or result[field] != (value.lower() if field == 'mac' else value))):
                raise TaskError('EEPROM 回读未确认，请重新读取', 502)
            context.mark_outcome('verified' if writing else 'observed')
            return dict(result, operation=payload['action'], target_id=target, target_generation=current_generation,
                        usb=selected.device)
        except BaseException as error:
            clean = getattr(error, 'cleanup_confirmed', True)
            raise
        finally:
            if clean:
                maintenance.release(context.id, confirmed=True)
            else:
                maintenance.keep_recovery(context.id)

    details = {'operation': payload['action'], 'attempt_id': attempt, 'usb': selector}
    if writing:
        details.update(field=field, before=expected[field], after=value, read_id=payload['read_id'])
    return actions.manager.tasks.start_board('flash-inspect', actor, request_client_id(payload), binding.serial, run,
            request_id=payload.get('request_id'), input_digest=digest, details=details,
            resources=binding.resources, maintenance=maintenance, target_id=target,
            target_generation=generation, tracks_outcome=True)
