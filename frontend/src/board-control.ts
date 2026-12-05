/* Board power and boot controls. Capabilities and wiring revisions come from the station. */
const deckLabBoardControl = (function (browser: Window) {
  'use strict';

  const buttons = [
    {action:'reset', label:'复位板子', icon:'refresh'},
    {action:'enter-download', label:'进入下载模式', icon:'device-usb'},
    {action:'power-on', label:'上电', icon:'power'},
    {action:'power-off', label:'断电', icon:'power-off'},
    {action:'wake', label:'唤醒', icon:'bolt'},
  ] as const;
  type Action = typeof buttons[number]['action'];
  interface View {key: string; serial?: string; connectionId?: string}
  interface Wiring {name: string; number: number; revision?: string}
  interface Management {
    provider: string;
    reachable?: boolean;
    identity_verified?: boolean;
    availability?: 'online' | 'offline' | 'unknown';
    checked_at?: number;
  }
  interface Hardware {supported?: boolean; actions?: string[]; wiring?: Wiring; slot_handoff?: boolean; management?: Management;
    routes?: Partial<Record<Action, string[]>>}
  interface Capability {scope: string; owner: boolean; actions: Action[]; wiring?: Wiring; handoff?: boolean; management?: Management;
    routes?: Hardware['routes']}
  interface Selection {
    view: View & {connectionId: string}; capability: Capability; phase: 'ready' | 'running' | 'failed';
    status: string; transport: string; taskId: string;
  }
  interface Options<CurrentView extends View> {
    byId(id: string): HTMLElement;
    getView(): CurrentView | null;
    fetch: typeof browser.fetch;
    canBind?(): boolean;
    portName?(key: string): string | undefined;
    onTask?(): void;
    notice?(message: string, view: CurrentView | null, taskId: string): void;
    openTaskDetails?(view: CurrentView | null, id: string): void;
  }
  interface ControlReceipt {
    control_result?: string;
    control?: {provider?: string; transport?: string};
  }
  interface Client {
    request(url: string): Promise<Hardware>;
    start(payload: {key: string; serial?: string; connection_id?: string; kind: string; actor: 'web'; request_id: string; wiring_revision: string},
      update: (task: ControlTask) => void): Promise<ControlReceipt>;
  }
  interface ControlTask {id: string; kind: string; state: string; outcome?: string; result?: ControlReceipt}
  interface FormActions {
    close(selection: Selection): void;
    bind(selection: Selection): void;
    details(selection: Selection): void;
    submit(selection: Selection, action: Action): void;
  }
  const global = browser as Window & {
    DeckLabTasks: {createClient(fetch: typeof browser.fetch): Client;
      taskControlTransport(task: ControlTask): string;
      configuredControlRoute(providers?: string[]): string;
      controlTransportLabel(control?: ControlReceipt['control']): string};
    DeckLabControlSlots: {open(serial?: string, pending?: {key: string; connection_id: string} | null,
      details?: ((id: string) => void) | null, targetPort?: string): void};
  };
  const {h, Fragment, render} = global.preact;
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

  function ControlForm({selection, actions, showDetails}: {selection: Selection; actions: FormActions; showDetails: boolean}) {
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
        buttons.map(({action, label, icon}) => {
          const id = 'board-control-' + action;
          const route = global.DeckLabTasks.configuredControlRoute?.(capability.routes?.[action]);
          return h('button', {key:action, id, type:'button', 'aria-labelledby':id + '-label',
            'aria-describedby':route ? id + '-route' : undefined,
            hidden:!capability.actions.includes(action), disabled:phase !== 'ready', onClick:() => actions.submit(selection, action)},
            glyph(icon),
            h('span', {id:id + '-label'}, label),
            route ? h('small', {id:id + '-route', class:'board-control-route'}, route) : null);
        })),
      h('p', {id:'board-control-status', role:'status'},
        selection.transport ? h('span', {id:'board-control-used-route'}, '实际通路 · ' + selection.transport + ' · ') : null,
        status,
        phase === 'failed' && selection.taskId && showDetails ? h('button', {type:'button',
          onClick:() => actions.details(selection)}, '任务详情') : null));
  }
  function scope(view: View | null) {
    return view?.connectionId ? JSON.stringify([view.key, view.serial || '', view.connectionId]) : '';
  }

  function create<CurrentView extends View>(options: Options<CurrentView>) {
    const $ = options.byId, client = global.DeckLabTasks.createClient(options.fetch);
    const dialog = $('board-control-dialog') as HTMLDialogElement;
    const powerLauncher = $('board-power-launcher'), slotLauncher = $('board-slot-launcher');
    const pending = new Set<string>();
    let observed: Capability | null = null, active: Selection | null = null, retryCapabilities = false;
    dialog.textContent = '';

    function owner() { return !!options.canBind?.(); }
    function current(capability: Capability) {
      return observed === capability && !!capability.scope && scope(options.getView()) === capability.scope
        && owner() === capability.owner;
    }
    function present(selection: Selection) {
      return active === selection && current(selection.capability);
    }
    function clear() {
      if (active?.phase === 'failed') retryCapabilities = true;
      active = null;
      render(null, dialog);
    }
    function close() {
      if (active) clear();
      if (dialog.open) dialog.close();
    }
    function draw(selection: Selection) {
      render(h(ControlForm, {selection, actions, showDetails:!!options.openTaskDetails}), dialog);
    }
    function readHardware(view: View) {
      const query = new URLSearchParams({key:view.key, serial:view.serial || '', connection_id:view.connectionId || ''});
      return client.request('/api/hardware?' + query);
    }
    function drawLaunchers(capability: Capability | null, loaded = false) {
      const canBind = !!(capability?.scope && capability.owner);
      const showPower = loaded && (!!capability?.actions.length || canBind);
      render(h('button', {id:'b-board-control', type:'button', hidden:!showPower, title:'电源与启动',
        'aria-label':'电源与启动', onClick:open}, glyph('power'), '电源与启动'), powerLauncher);
      render(h('button', {id:'b-board-slot-bind', type:'button', hidden:!canBind || !!capability?.wiring && !capability.handoff,
        onClick:() => bind(options.getView())}, glyph('device-usb'), '绑定控制槽位'), slotLauncher);
    }
    function refresh(view: View | null) {
      const key = scope(view), canBind = owner();
      if (!retryCapabilities && observed?.scope === key && observed.owner === canBind) return;
      close();
      const capability: Capability = {scope:key, owner:canBind, actions:[]};
      observed = capability;
      retryCapabilities = false;
      drawLaunchers(capability);
      if (!view?.serial || !view.connectionId) return;
      readHardware(view).then(data => {
        if (!current(capability)) return;
        capability.wiring = data.wiring;
        capability.handoff = data.slot_handoff;
        capability.management = data.management;
        capability.routes = data.routes;
        capability.actions = data.supported ? buttons.map(item => item.action).filter(action => data.actions?.includes(action)) : [];
        drawLaunchers(capability, true);
      }).catch(() => { if (observed === capability) retryCapabilities = true; });
    }
    function open() {
      const view = options.getView(), capability = observed;
      if (!view?.connectionId || !capability || active || !current(capability) || pending.has(view.connectionId)
          || (!capability.actions.length && !capability.owner)) return;
      active = {view:{key:view.key, serial:view.serial, connectionId:view.connectionId}, capability,
        phase:'ready', status:'', transport:'', taskId:''};
      draw(active);
      dialog.showModal();
      if (capability.management?.provider === 'bmc') {
        const selection = active;
        void readHardware(view).then(data => {
          if (!present(selection)) return;
          capability.management = data.management;
          draw(selection);
        }).catch(() => {});
      }
    }
    function bind(view: View | null) {
      const currentView = options.getView();
      if (!view?.connectionId || scope(currentView) !== scope(view) || !owner()) return;
      const details = options.openTaskDetails;
      global.DeckLabControlSlots.open(view.serial, view.serial ? null : {key:view.key, connection_id:view.connectionId},
        details ? id => details(null, id) : null, options.portName?.(view.key));
    }
    async function submit(selection: Selection, action: Action) {
      const {view, capability} = selection;
      if (!present(selection) || selection.phase !== 'ready' || pending.has(view.connectionId) || !capability.actions.includes(action)) return;
      selection.phase = 'running';
      selection.status = '正在执行…';
      pending.add(view.connectionId);
      draw(selection);
      try {
        // The browser may resend a POST after a dropped HTTP connection. Both copies must address one task.
        const requestId = Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
          byte => byte.toString(16).padStart(2, '0')).join('');
        const receipt = await client.start({key:view.key, serial:view.serial, connection_id:view.connectionId,
          kind:'hardware-' + action, actor:'web', request_id:requestId, wiring_revision:capability.wiring?.revision || ''}, task => {
          selection.taskId = task.id;
          if (current(capability)) options.onTask?.();
          const transport = global.DeckLabTasks.taskControlTransport(task);
          if (transport && transport !== selection.transport && present(selection)) {
            selection.transport = transport;
            draw(selection);
          }
        });
        if (!present(selection)) return;
        close();
        let message = '操作已完成。';
        if (receipt.control_result === 'acknowledged') message = '控制请求已确认，请查看终端启动输出。';
        if (receipt.control_result === 'written') message = '串口命令已写入，尚未收到控制器确认。';
        const label = global.DeckLabTasks.controlTransportLabel(receipt.control) || selection.transport;
        options.notice?.(label ? label + ' · ' + message : message, options.getView(), selection.taskId);
      } catch (error) {
        if (!present(selection)) return;
        const failure = error as {submissionUnknown?: boolean; message?: string} | null;
        selection.phase = 'failed';
        selection.status = failure?.submissionUnknown ? '提交结果未知，请先在任务中检查记录。' : failure?.message || String(error);
        draw(selection);
      } finally {
        pending.delete(view.connectionId);
      }
    }
    const actions: FormActions = {
      close(selection) { if (active === selection) close(); },
      bind(selection) { if (present(selection)) bind(selection.view); },
      details(selection) { if (present(selection) && selection.taskId) options.openTaskDetails?.(options.getView(), selection.taskId); },
      submit,
    };
    drawLaunchers(null);
    dialog.addEventListener('cancel', close);
    dialog.addEventListener('close', () => { if (!dialog.open && active) clear(); });
    return {refresh, close, bind, invalidate() { retryCapabilities = true; refresh(options.getView()); }};
  }
  const api = {create};
  Object.assign(global, {DeckLabBoardControl:api});
  return api;
})(window);
