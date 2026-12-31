import type {Board} from '../device-directory/model';
import type {Command, Receipt} from './client';
import {actionForm, bindingForm, deviceName} from './forms';
import {channelRules, channelState, matchesDevice, type Channel, type Inventory} from './model';

export interface View {
  inventory?: Inventory;
  board?: Board;
  selected: string;
  operation: string;
  receipt?: Receipt;
  progress: string;
  error: string;
}

interface Actions {
  refresh: () => void;
  pick: (id: string) => void;
  select: (operation: string) => void;
  send: (command:Command) => void;
  check: () => void;
  acknowledge: () => void;
}

const t = (value: string) => window.DeckLabI18n?.translate(value) ?? value;

function channelContent(channel: Channel, boards: Board[], view: View, actions: Actions) {
  const {h, Fragment} = window.preact;
  const {send} = actions;
  const status = channelState(channel);
  const board = boards.find(b => matchesDevice(channel, b));
  const title = [channel.type, channel.protocol, channel.usb_path && 'USB ' + channel.usb_path].filter(Boolean).join(' · ');
  const sessions = channel.sessions ?? [];
  const own = sessions.find(s => s.own && s.session_id && s.state === 'active');
  const operation = channel.actions?.find(a => a.id === view.operation) ?? channel.actions?.[0];
  const manage = view.inventory?.can_manage === true;
  const enabled = channel.state === 'available' || channel.state === 'busy';
  const ready = channel.state === 'available' && (channel.mode === 'shared' || !sessions.length) && !!channel.generation && !!channel.revision &&
    (channel.binding === 'standalone' || !!channel.serial || channel.management_mode === 'port' && !!channel.connection_id);
  const binding = channel.binding === 'auto' ? '自动识别' : channel.binding === 'manual' ? '手动绑定' : '独立通路';
  function open() {
    if (!ready || !channel.generation) return;
    send({action:'open', channel:channel.id, revision:channel.revision, generation:channel.generation,
      serial:channel.serial || undefined, connection_id:channel.connection_id || undefined});
  }
  return h(Fragment, null,
    h('div', {className:'channel-info'},
      h('strong', {'data-i18n-ignore':''}, channel.label || channel.id),
      h('span', {className:'transport-state transport-' + status.tone}, status.label),
      h('div', {'data-i18n-ignore':''}, title),
      h('div', {'data-i18n-ignore':''}, channelRules(channel, t)),
      h('div', null, binding, ' · ', h('span', {'data-i18n-ignore':''},
        board ? deviceName(board) : channel.serial || channel.device || channel.id)),
      manage && typeof channel.allow_agent === 'boolean' && h('div', null,
        channel.allow_agent ? '已开启 MCP，仍需对应授权' : '未启用 MCP 访问')),
    channel.state === 'changed' && h('p', null, '通路连接已变化，请核对设备后重新检测。'),
    channel.state === 'offline' && h('p', null, '检测不到通路，请检查接线。'),
    channel.state === 'unbound' && channel.binding === 'auto' &&
      h('p', null, '未能自动匹配设备，请核对连接后重新检测。'),
    sessions.map(s => h('div', {className:'channel-session', key:s.session_id || s.actor},
      h('div', null, s.own ? '当前页面' : h('span', {className:'actor'}, s.actor),
        h('small', null, s.state === 'recovery' ? '待恢复' : s.expires ?
          t('到期') + ' ' + new Date(1000 * s.expires).toLocaleTimeString() : '已占用')),
      s.state === 'recovery' ? manage && s.session_id && h('form', {className:'channel-restore',
        onSubmit:(event:import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
          event.preventDefault();
          if (s.session_id && new FormData(event.currentTarget).has('stopped')) {
            send({action:'recover', session_id:s.session_id, process_stopped_confirmed:true});
          }
        }}, h('label', {className:'channel-check'}, h('input', {name:'stopped', type:'checkbox', required:true}),
          '已核实原进程停止'), h('button', {type:'submit'}, '释放占用')) :
        s.own && s.session_id && h(Fragment, null,
          h('button', {type:'button', disabled:!enabled, onClick:() => send({action:'renew', session_id:s.session_id!})}, '续期'),
          h('button', {type:'button', onClick:() => send({action:'close', session_id:s.session_id!})}, '关闭通路')))),
    own?.session_id && enabled && operation && channel.actions?.length ?
      actionForm(channel.actions, operation, own.session_id, send, actions.select) : null,
    !own && ready && h('div', {className:'channel-open'},
      h('button', {type:'button', className:'pri', onClick:open}, '打开通路'), h('small', null, '默认占用 5 分钟，可续期。')),
    manage && channel.binding === 'manual' && !sessions.length && bindingForm(channel, boards, send));
}

function receiptLine(receipt: Receipt, actions: Actions) {
  const {h} = window.preact;
  const {state, result, request_id} = receipt;
  const pending = state === 'unknown' || state === 'running';
  const label = {unknown:'结果未确认，请查询原请求。', running:'执行中', completed:'已完成', failed:'失败'}[state];
  return h('div', {className:'channel-receipt', 'data-state':state, role:'status'},
    h('span', null, label), h('code', null, request_id),
    receipt.error && h('span', {role:'alert'}, receipt.error),
    pending && h('button', {type:'button', onClick:actions.check}, '查询结果'),
    state === 'unknown' && h('button', {type:'button', onClick:actions.acknowledge}, '已核实现场'),
    receipt.action === 'bind' && state === 'completed' && h('span', null, '设备绑定已更新'),
    receipt.action === 'call' && result != null && h('pre', {'data-i18n-ignore':''}, JSON.stringify(result, null, 2)));
}

export function renderDialog(dialog: HTMLDialogElement, view: View, boards: Board[], actions: Actions) {
  const {h, render, Fragment} = window.preact;
  const busy = !!view.progress;
  const channels = view.inventory?.channels ?? [];
  const current = channels.find(c => c.id === view.selected);
  const pending = view.receipt?.state === 'unknown' || view.receipt?.state === 'running';
  render(h(Fragment, null,
    h('div', {className:'board-tests-head'},
      h('h2', {id:'extension-channels-title'}, '扩展通路'),
      h('button', {type:'button', disabled:busy, onClick:actions.refresh}, '重新检测'),
      h('button', {type:'button', onClick:() => dialog.close()}, '收起')),
    h('div', {className:'channel-body'},
      !view.board && (channels.length > 1 || channels.length === 1 && !current) && h('nav', {'aria-label':t('扩展通路')},
        channels.map(channel => {
          const status = channelState(channel);
          return h('button', {key:channel.id, type:'button', disabled:busy,
            'aria-pressed':channel.id === view.selected, onClick:() => actions.pick(channel.id)},
          h('span', {'data-i18n-ignore':''}, channel.label || channel.id),
          h('span', {className:'transport-state transport-' + status.tone}, status.label));
        })),
      h('div', {className:'channel-detail'},
        pending && !current && h('strong', {'data-i18n-ignore':''}, view.selected),
        view.inventory?.warning && h('p', {role:'alert'}, view.inventory.warning),
        current && h('fieldset', {key:[current.id, current.revision, current.generation].join(':'), disabled:busy || pending || !!view.error},
          channelContent(current, boards, view, actions)),
        view.progress && h('p', {role:'status'}, view.progress),
        view.error && h('p', {role:'alert'}, view.error),
        !current && !busy && !view.error && !view.receipt && h('p', null, channels.length ? '通路已变化，请重新选择。' : '未检测到扩展通路'),
        !busy && view.receipt && receiptLine(view.receipt, actions)))), dialog);
}
