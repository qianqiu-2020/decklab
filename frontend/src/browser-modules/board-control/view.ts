/* Preact views for the board control dialog and its workbench buttons. */
import {actions as supportedActions, canOperate, customActions, type Action, type Capability, type FormActions, type Management, type Selection} from './model';

const labels: Record<Action, {label: string; icon: string}> = {
  'reset': {label:'复位板子', icon:'refresh'},
  'enter-download': {label:'进入下载模式', icon:'device-usb'},
  'power-on': {label:'上电', icon:'power'},
  'power-off': {label:'断电', icon:'power-off'},
  'wake': {label:'唤醒', icon:'bolt'},
};
const {h, Fragment, render} = window.preact;
const glyph = (name: string) => h('svg', {class:'icon', 'aria-hidden':'true'},
  h('use', {href:'/static/icons.svg#i-' + name}));

function BmcObservation({status}: {status: Management}) {
  if (status.reachable === undefined) return h('p', {id:'board-control-management'}, '等待 BMC 观测');
  const controller = !status.reachable ? '未确认 BMC 可达'
    : status.identity_verified ? 'BMC 可达，管理记录已匹配' : 'BMC 可达，未能匹配管理记录';
  const availability = status.availability === 'online' ? '管理代理在线'
    : status.availability === 'offline' ? '管理代理离线' : '管理代理状态未知';
  return h('p', {id:'board-control-management'}, h('span', null, controller), ' · ',
    h('span', null, availability), status.checked_at ? h('span', {'data-i18n-ignore':''},
      ' · ' + new Date(status.checked_at * 1000).toLocaleString()) : null);
}

function ControlForm({selection, actions, showDetails, routeLabel}: {
  selection: Selection; actions: FormActions; showDetails: boolean; routeLabel(providers?: string[]): string;
}) {
  const {capability, view, phase, status} = selection;
  const wiring = capability.wiring;
  return h(Fragment, null,
    h('div', {class:'agent-share-head'}, h('strong', {id:'board-control-title'}, '板卡控制'),
      h('button', {id:'board-control-close', type:'button', onClick:() => actions.close(selection)}, '关闭')),
    h('p', {id:'board-control-target', 'data-i18n-ignore':''},
      (view.serial || view.key) + (wiring ? ' · ' + wiring.name + ' / ' + wiring.number : '')),
    capability.management?.provider === 'bmc' ? h(BmcObservation, {status:capability.management}) : null,
    h('button', {id:'board-slot-bind', type:'button', hidden:!capability.owner,
      onClick:() => actions.bind(selection)}, capability.handoff ? '确认换板接线' : '绑定控制槽位'),
    h('div', {id:'board-control-actions', role:'group', 'aria-label':'电源与启动'},
      supportedActions.map(action => {
        const {label, icon} = labels[action];
        const id = 'board-control-' + action;
        const driver = capability.drivers?.find(d => d.actions.some(item => item.id === action));
        const route = driver?.name || routeLabel(capability.routes?.[action]);
        return h('button', {key:action, id, type:'button', 'aria-labelledby':id + '-label',
          'aria-describedby':route ? id + '-route' : undefined,
          hidden:!capability.actions.includes(action), disabled:phase !== 'ready', onClick:() => actions.submit(selection, action)},
          glyph(icon),
          h('span', {id:id + '-label'}, label),
          route ? h('small', {id:id + '-route', class:'board-control-route', 'data-i18n-ignore':driver ? '' : undefined}, route) : null);
      })),
    capability.drivers?.map(driver => {
      const custom = customActions(driver);
      return custom.length ? h('fieldset', {key:driver.id, class:'board-driver-actions'},
        h('legend', {'data-i18n-ignore':''}, driver.name),
        custom.map(item => h('button', {key:item.id, type:'button', disabled:phase !== 'ready',
          'data-driver-action':item.id, 'data-i18n-ignore':'', onClick:() => actions.submit(selection, item)},
          glyph('plug-connected'), h('span', null, item.label), item.unit ? h('small', null, item.unit) : null))) : null;
    }),
    capability.verifyUSB ? h('label', {class:'board-control-verify'},
      h('input', {id:'board-control-verify-usb', type:'checkbox', checked:selection.verifyUSB, disabled:phase !== 'ready',
        onChange:(event: Event) => { selection.verifyUSB = (event.currentTarget as HTMLInputElement).checked; }}),
      '进入下载模式时自动核对刷机 USB') : null,
    h('p', {id:'board-control-status', role:'status'},
      selection.transport ? h('span', {id:'board-control-used-route'}, '实际通路 · ' + selection.transport + ' · ') : null,
      status,
      phase === 'failed' && selection.taskId && showDetails ? h('button', {type:'button',
        onClick:() => actions.details(selection)}, '任务详情') : null));
}
export function draw(host: HTMLDialogElement, selection: Selection | null, actions: FormActions,
                     showDetails: boolean, routeLabel: (providers?: string[]) => string) {
  render(selection ? h(ControlForm, {selection, actions, showDetails, routeLabel}) : null, host);
}

export function launchers(power: HTMLElement, slot: HTMLElement, capability: Capability | null, loaded: boolean,
                          open: () => void, bind: () => void) {
  const canBind = !!(capability?.scope && capability.owner);
  const showPower = loaded && !!capability && canOperate(capability);
  render(h('button', {id:'b-board-control', type:'button', hidden:!showPower, title:'电源与启动',
    'aria-label':'电源与启动', onClick:open}, glyph('power'), '电源与启动'), power);
  render(h('button', {id:'b-board-slot-bind', type:'button', hidden:!canBind || !!capability?.wiring && !capability.handoff,
    onClick:bind}, glyph('device-usb'), '绑定控制槽位'), slot);
}
