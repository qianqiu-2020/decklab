import type {Board, TerminalView} from '../device-directory/model';
import {boardAvailability} from '../device-directory/availability';
import {channelConflicts, channelRules, channelState, deviceChannels} from '../extension-channels/model';
import {controlTransportLabel} from '../tasks/presentation';
const t = (label: string) => window.DeckLabI18n?.translate(label) ?? label;

type Lease = TerminalInputLease;
type Row = {
  path?: string;
  name: string;
  icon: string;
  state: string;
  tone: 'idle' | 'used' | 'warn' | 'unknown' | 'restricted';
  detail: string[];
  hint?: string;
  count?: number;
};

const taskState = {running:'执行中', queued:'排队中', recovery:'待恢复', held:'已占用'};

// A presence hint is not proof of reachability, and an open PTY does not
// mean that the entire transport is exclusive. Never enable actions here.
export function renderResources(host: HTMLElement, board: Board | null | undefined, view: TerminalView | null,
  controller: (owner: Lease) => string, tasks: () => void, openChannel?: (board:Board, id:string) => void) {
  const {h, render, Fragment} = window.preact;
  const port = board?.management_mode === 'port';
  const hasExtensions = !!openChannel && deviceChannels(board).length > 0 || board?.extension_blocks?.includes('serial');
  const unavailable = !board || (port ? !hasExtensions : !board.serial) || !view || board.registry_degraded || view.registryDegraded ||
    (port && (!board.alive || view.key !== board.key || view.connectionId !== board.connection_id)) ||
    (view.connectionId && board.connection_id !== view.connectionId) || (view.serial && view.serial !== board.serial) ||
    (!board.alive && !board.flash_connected && !board.management?.reachable && !board.input_owner && !board.channel_owners && !hasExtensions);
  host.hidden = !!unavailable;
  if (unavailable) {
    render(null, host);
    delete host.dataset.board;
    return;
  }
  const key = board.serial + '/' + board.connection_id;
  if (host.dataset.board !== key) {
    render(null, host);
    host.dataset.board = key;
  }
  const sessions: Row[] = [];
  const operations: Row[] = [];
  function describe(owner: Lease) {
    const expiry = owner.expires && new Date(owner.expires * 1000);
    return [controller(owner), owner.session_name, owner.state === 'recovery' ? t('待恢复') :
      expiry ? t('到期') + ' ' + expiry.toLocaleString() : ''].filter(Boolean).join(' · ');
  }
  const {owners, whole, keyboard, serial, counts, busy, sharing, writing, occupied, badge, state:boardState,
    known, desktop, transfer, serialTransfer, paths, extensions, active:activeExtensions, blocksBoard, blocked,
    recovery:boardRecovery} = boardAvailability(board);
  const tone = occupied === '待恢复' ? 'warn' : 'used';
  const connected = (name: string) => board.links?.[name]?.state === 'connected';
  function work(path: keyof typeof paths) {
    const value = paths[path];
    return value ? taskState[value] : '';
  }
  const serialStatus = work('serial') || (serialTransfer ? (work('transfer') || '文件传输中') : serial ? serial.state === 'recovery' ? '待恢复' : '已预约' :
    keyboard ? '已占用' : occupied || (writing ? '可输入' : '待核实'));
  sessions.push({name:'串口', path:'serial', icon:'terminal', state:serialStatus, tone:
    serial || keyboard || serialTransfer || occupied || paths.serial ? tone : writing ? 'idle' : 'unknown',
    detail:[...(serialTransfer ? [t('传输期间不能向串口输入。')] : []), ...(keyboard ? [t('串口输入') + ' · ' + describe(keyboard)] : []),
      ...(serial ? [t('命令预约') + ' · ' + describe(serial)] : [])],
    hint:t('日志可同时查看，输入由一人控制。')});
  for (const channel of ['adb', 'ssh'] as const) {
    const leases = owners[channel] || [];
    const open = counts?.[channel] || 0;
    const active = open + leases.length;
    const ready = connected(channel) || open > 0;
    const recovery = paths[channel] === 'recovery' || leases.some(l => l.state === 'recovery');
    const state = recovery ? '待恢复' : work(channel) || occupied || (known && (ready || active) ? '可并行' :
      board.links?.[channel]?.state === 'configured' ? '已配置' : '待核实');
    sessions.push({name:channel.toUpperCase(), path:channel, icon:channel === 'adb' ? 'usb' : 'link', state, count:active,
      tone:occupied || active || paths[channel] ? tone : known && ready ? 'idle' : 'unknown',
      detail:[...(open ? [t('终端会话') + ' × ' + open] : []), ...leases.map(l => t('命令预约') + ' · ' + describe(l))],
      hint:!ready ? t('尚未确认连接。') : !occupied && known ? t('可新建独立会话。') : ''});
  }
  const desk = desktop && {control:'键鼠控制', view:'仅查看', connected:'已连接', busy:'会话中'}[desktop.mode];
  sessions.push({name:'远程桌面', path:'desktop', icon:'device-desktop',
    state:work('desktop') || desk || (counts?.desktop ? '已连接' : occupied || (known ? '未占用' : '待核实')),
    tone:desktop || counts?.desktop || paths.desktop || occupied ? tone : known ? 'idle' : 'unknown',
    detail:[desktop ? [describe(desktop), desktop.provider?.toUpperCase(), desktop.transport?.toUpperCase()].filter(Boolean).join(' · ') : ''],
    hint:t('桌面与串口独立控制。旁观不占用键鼠。')});
  const sending = transfer || counts?.transfer || paths.transfer;
  operations.push({name:'文件传输', icon:'transfer', state:work('transfer') || (sending ? '执行中' : occupied || (known ? '未占用' : '待核实')),
    tone:sending || occupied ? tone : known ? 'idle' : 'unknown',
    detail:[transfer ? [transfer.channel === 'serial' ? t('串口') : transfer.channel?.toUpperCase(), describe(transfer)]
      .filter(Boolean).join(' · ') : ''], hint:t('可通过串口、ADB 或 SSH 传输。')});
  const usb = connected('fastboot') || board.flash_connected;
  const flash = work('flash') || (board.operation?.kind === 'hardware-flash' ? '执行中' : '');
  operations.push({name:'刷机 USB', path:'flash', icon:'device-usb', state:flash || occupied || (sharing ? '需独占' : usb ? '已连接' : '待核实'),
    tone:flash || occupied ? tone : sharing ? 'restricted' : usb ? 'idle' : 'unknown',
    detail:flash || occupied || sharing ? [t(usb ? '已检测到刷机 USB。' : '尚未确认刷机 USB。')] : [],
    hint:t('刷写或复位前需核对其他通路的占用。')});
  const control = board.links?.control;
  const providers = (control?.providers || []).map(provider => provider === 'esphome-board' ?
    'ESP32 USB' : t(controlTransportLabel({provider}))).filter(Boolean);
  if (board.management?.reachable && !providers.some(name => /BMC|Redfish/.test(name))) providers.push('BMC');
  const linked = connected('control') || board.management?.reachable;
  const controls = work('control');
  operations.push({name:'板控', path:'control', icon:'bolt', state:controls || occupied || (linked ? '已连接' :
    control?.state === 'configured' ? '已配置' : '待核实'),
    tone:controls || occupied ? tone : linked ? 'idle' : 'unknown',
    detail:[providers.join(' · ')], hint:t('电源、复位和下载模式共用板控。')});
  const boardTone = occupied || sharing || blocksBoard ? tone : boardState === '可预约' ? 'idle' : 'unknown';
  const recovery = boardRecovery || [...sessions, ...operations].some(row => row.state === '待恢复');
  const extensionBusy = !!(activeExtensions.length || blocked.length);
  const summary = recovery || extensions.some(c => c.state === 'recovery') ? '待恢复' : port ?
    extensionBusy ? '使用中' : '接口模式' : badge === '通路使用中' ? '使用中' :
    badge || (boardState === '可预约' ? '整板可预约' : boardState);
  const icon = (name: string) => h('svg', {className:'icon', 'aria-hidden':'true'},
    h('use', {href:'/static/icons.svg#i-' + name}));
  function entry(row: Row) {
    const blockers = activeExtensions.filter(channel => row.path && channelConflicts(channel).includes(row.path));
    if ((blockers.length || row.path && blocked.includes(row.path)) && row.state !== '待恢复') {
      const reason = openChannel && blockers.length ? blockers.map(c => c.label || c.id) : [t('扩展通路')];
      row = {...row, tone:'used', state:'已占用', hint:'', detail:[...row.detail, ...reason]};
    }
    const status = t(row.state) + (row.count ? ' · ' + row.count : '');
    const style = row.state === '待恢复' ? 'warn' : row.tone;
    return h('div', {key:row.name, className:'transport-row', title:row.hint, 'data-state':style},
      icon(row.icon), h('span', {className:'transport-name'}, t(row.name)),
      h('span', {className:'transport-state transport-' + style}, style === 'restricted' && icon('lock'), status),
      row.detail.filter(Boolean).map(line => h('span', {className:'transport-note', 'data-i18n-ignore':''}, line)));
  }
  function close() {
    window.DeckLabUI.hideActionMenu?.(window.DeckLabUI.byId('transport-panel'));
    window.DeckLabUI.byId('b-transport').focus();
  }
  render(h(Fragment, null,
    h('button', {id:'b-transport', type:'button', className:'menu-trigger', popovertarget:'transport-panel',
      // Some browsers keep the terminal focused when a button is clicked.
      onClick:(event: import('preact').TargetedMouseEvent<HTMLButtonElement>) => event.currentTarget.focus({preventScroll:true}),
      'aria-controls':'transport-panel', 'aria-expanded':'false', 'aria-label':t('通路状态') + ' · ' + t(summary)},
      t('通路'), h('span', {className:'transport-state transport-' + (summary === '待恢复' ? 'warn' : extensionBusy ? 'used' : boardTone)},
        h('span', null, t(summary)))),
    h('section', {id:'transport-panel', className:'action-menu', popover:'auto', 'aria-labelledby':'transport-title'},
      h('div', {className:'transport-head'},
        h('strong', {id:'transport-title'}, t('通路状态')),
        (busy || recovery) && h('button', {type:'button', className:'transport-tasks', onClick:() => { close(); tasks(); }}, t('查看任务')),
        h('button', {type:'button', className:'icon-button', 'aria-label':t('关闭'), onClick:close}, icon('close'))),
      h('div', {className:'transport-body'},
        h('div', {className:'transport-group'}, sessions.filter(row => !port || row.path === 'serial').map(entry)),
        openChannel && extensions.length > 0 && h('div', {className:'transport-group'}, extensions.map(channel => {
          const status = channelState(channel);
          return h('button', {key:channel.id, className:'transport-row transport-channel', type:'button',
            'aria-haspopup':'dialog', 'data-state':status.tone, 'data-channel':channel.id,
            onClick:() => { close(); openChannel(board, channel.id); }},
          icon('plug-connected'), h('span', {className:'transport-name', 'data-i18n-ignore':''}, channel.label || channel.id),
          h('span', {className:'transport-state transport-' + status.tone}, t(status.label)),
          h('span', {className:'transport-note', 'data-i18n-ignore':''}, [channel.type, channel.protocol, channelRules(channel, t)].join(' · ')),
          channel.sessions?.map(s => h('span', {className:'transport-note', 'data-i18n-ignore':''}, s.actor)));
        })),
        !port && h('div', {className:'transport-group'}, operations.map(entry))),
      !port && h('div', {className:'transport-board'},
        entry({name:'整板', icon:occupied ? 'lock' : 'cpu-2', state:boardState, tone:boardTone,
          detail:whole ? [describe(whole)] : blocksBoard ? [t('扩展通路')] : [],
          hint:t('本机预约到期且通路空闲时自动归还。中心分配请到中心管理。')}),
        recovery && h('p', null, t(board.task_activity?.recovery || Object.values(paths).includes('recovery')
          ? '点「查看任务」，在原任务详情中核对结果和恢复操作。'
          : whole?.state === 'recovery' || serial?.state === 'recovery'
            ? '请在串口下方核对并恢复预约。'
            : '请在串口下方的「输入选项」中核对并恢复通路预约。'))))), host);
}
