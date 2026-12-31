import type {TargetedEvent, TargetedSubmitEvent} from 'preact';
import type {Board} from '../device-directory/model';
import type {Command} from './client';
import type {Channel, Operation} from './model';
import {matchesDevice} from './model';

type Submit = TargetedSubmitEvent<HTMLFormElement>;
type Send = (command: Command) => void;
const t = (value: string) => window.DeckLabI18n?.translate(value) ?? value;

export function deviceName(board: Board) {
  const port = board.management_mode === 'port';
  const name = port ? board.port_alias || board.label : board.attachment_label || board.label;
  return [...new Set([port ? t('接口模式') : '', name, port ? board.dev || board.key : board.serial,
    !port && !board.alive ? t('无串口连接') : ''])].filter(Boolean).join(' · ');
}

export function canBind(b: Board) {
  if (b.controller || b.registry_degraded || b.serial_conflict || b.identity_error) return false;
  if (b.management_mode === 'port') return !!(b.alive && b.connection_id);
  return !!b.serial && !b.needs_provisioning && (!b.alive || !!b.connection_id);
}

export function bindingForm(channel: Channel, boards: Board[], send: Send) {
  const {h} = window.preact;
  const devices = boards.filter(canBind);
  const selected = devices.find(board => matchesDevice(channel, board));
  const identity = (board: Board) => JSON.stringify([board.key, board.serial, board.connection_id]);
  function submit(event: Submit) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const board = devices.find(board => identity(board) === data.get('target'));
    if (!board) return;
    send({action:'bind', channel:channel.id, revision:channel.revision,
      serial:board.management_mode === 'port' ? undefined : board.serial, connection_id:board.alive ? board.connection_id : undefined,
      display:data.has('display') ? 'device' : 'station'});
  }
  const bound = Boolean(channel.serial || channel.management_mode === 'port');
  function unbind() {
    if (window.confirm(t('解除当前设备与通路的绑定？') + '\n' + (channel.label || channel.id))) {
      send({action:'bind', channel:channel.id, revision:channel.revision, serial:'', display:channel.display});
    }
  }
  return h('details', {className:'channel-binding', open:!bound},
    h('summary', null, bound ? '修改绑定' : '绑定设备'),
    h('form', {onSubmit:submit, className:'channel-fields'},
      h('label', null, '目标设备', h('select', {name:'target', required:true},
        h('option', {value:'', selected:!selected}, devices.length ? '请选择设备' : '暂无可绑定的设备'),
        devices.map(b => h('option', {key:identity(b), value:identity(b), selected:b === selected, 'data-i18n-ignore':''}, deviceName(b))))),
      h('label', {className:'channel-check'}, h('input', {name:'display', type:'checkbox', defaultChecked:channel.display === 'device'}),
        '显示在设备上'),
      h('button', {type:'submit', disabled:!devices.length}, '保存绑定'),
      bound && h('button', {type:'button', onClick:unbind}, '解除绑定')));
}

// No shell, command string, or arbitrary JSON input. Only submit the fields
// of the chosen operation, after applying its declared primitive types.
export function actionForm(actions: Operation[], operation: Operation, session_id: string, send: Send, select: (id:string) => void) {
  const {h} = window.preact;
  const fields = Object.entries(operation.params ?? {});
  const supported = fields.every(([, spec]) => spec.type === 'integer' || spec.type === 'boolean' ||
    spec.type === 'string' && spec.enum?.length);
  function submit(event: Submit) {
    event.preventDefault();
    if (!supported) return;
    const data = new FormData(event.currentTarget);
    const params: Record<string, string | number | boolean> = Object.create(null);
    for (const [key, spec] of fields) {
      const value = data.get('field-' + key);
      if (value === '' || value === null) {
        if (spec.required) return;
        continue;
      }
      if (typeof value !== 'string') return;
      if (spec.type === 'integer') {
        const n = Number(value);
        if (!Number.isSafeInteger(n) || spec.min != null && n < spec.min || spec.max != null && n > spec.max) return;
        params[key] = n;
      } else if (spec.type === 'boolean' && (value === 'true' || value === 'false')) {
        params[key] = value === 'true';
      } else if (spec.type === 'string' && spec.enum?.includes(value)) {
        params[key] = value;
      } else return;
    }
    send({action:'call', operation:operation.id, session_id, params});
  }
  return h('form', {className:'channel-fields', onSubmit:submit},
    h('label', null, '通路动作', h('select', {name:'operation', value:operation.id, 'data-i18n-ignore':'',
      onChange:(event:TargetedEvent<HTMLSelectElement>) => select(event.currentTarget.value)},
    actions.map(a => h('option', {value:a.id}, a.label || a.id)))),
    supported ? fields.map(([key, spec]) => {
      const props = {name:'field-' + key, required:spec.required};
      const range = spec.min != null && spec.max != null ? spec.min + ' – ' + spec.max : '';
      return h('label', {key:operation.id + ':' + key}, h('span', {'data-i18n-ignore':''}, key, spec.required && ' *'),
        spec.type === 'integer' ? h('input', {...props, type:'number', step:1, min:spec.min, max:spec.max, placeholder:range}) :
          h('select', props, h('option', {value:''}, spec.required ? '请选择' : '默认'),
            spec.type === 'boolean' ? [h('option', {value:'true'}, '是'), h('option', {value:'false'}, '否')] :
              spec.enum?.map(value => h('option', {value, 'data-i18n-ignore':''}, value))));
    }) : h('span', {role:'alert'}, '此动作包含不支持的参数'),
    h('button', {type:'submit', className:'pri', disabled:!supported}, '执行动作'));
}
