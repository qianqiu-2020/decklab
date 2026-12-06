/* Board power and boot controls. Capabilities and wiring revisions come from the station. */
import type {taskModule} from '../tasks';
import {actions as supportedActions, type Action, type Capability, type FormActions,
  type Hardware, type Selection, type View} from './model';
import {draw as drawControls, launchers} from './view';

const browser: Window = window;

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
const global = browser as Window & {
  DeckLabTasks: typeof taskModule;
  DeckLabControlSlots: {open(serial?: string, pending?: {key: string; connection_id: string} | null,
    details?: ((id: string) => void) | null, targetPort?: string): void};
};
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
    draw(null);
  }
  function close() {
    if (active) clear();
    if (dialog.open) dialog.close();
  }
  function draw(selection: Selection | null) {
    drawControls(dialog, selection, actions, !!options.openTaskDetails,
      providers => global.DeckLabTasks.configuredControlRoute?.(providers) || '');
  }
  function readHardware(view: View) {
    const query = new URLSearchParams({key:view.key, serial:view.serial || '', connection_id:view.connectionId || ''});
    return client.request<Hardware>('/api/hardware?' + query);
  }
  function drawLaunchers(capability: Capability | null, loaded = false) {
    launchers(powerLauncher, slotLauncher, capability, loaded, open, () => bind(options.getView()));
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
      capability.actions = data.supported ? supportedActions.filter(action => data.actions?.includes(action)) : [];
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
    // The transport may repeat a POST when its connection drops. Each click has one request ID.
    const requestId = Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
      byte => byte.toString(16).padStart(2, '0')).join('');
    const query = new URLSearchParams({key:view.key, serial:view.serial || '', connection_id:view.connectionId});
    try {
      const receipt = await client.start({key:view.key, serial:view.serial, connection_id:view.connectionId,
        kind:'hardware-' + action, actor:'web', request_id:requestId, wiring_revision:capability.wiring?.revision || ''}, task => {
        selection.taskId = task.id;
        if (current(capability)) options.onTask?.();
        const transport = global.DeckLabTasks.taskControlTransport(task);
        if (transport && transport !== selection.transport && present(selection)) {
          selection.transport = transport;
          draw(selection);
        }
      }, view, {query, requireMatchingSubmission:true, matches:task => {
        const target = task.targets?.[0];
        return task.targets?.length === 1 && target?.serial === view.serial && target?.connection_id === view.connectionId;
      }});
      if (!present(selection)) return;
      close();
      let message = '操作已完成。';
      if (receipt?.control_result === 'acknowledged') message = '控制请求已确认，请查看终端启动输出。';
      if (receipt?.control_result === 'written') message = '串口命令已写入，尚未收到控制器确认。';
      const label = global.DeckLabTasks.controlTransportLabel(receipt?.control) || selection.transport;
      options.notice?.(label ? label + ' · ' + message : message, options.getView(), selection.taskId);
    } catch (error) {
      if (!present(selection)) return;
      const failure = error as {submissionUnknown?: boolean; message?: string} | null;
      selection.phase = 'failed';
      selection.status = failure?.submissionUnknown
        ? '提交结果未知，请先在任务中检查记录。请求编号 ' + requestId : failure?.message || String(error);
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

export const boardControl = {create};
Object.assign(window, {DeckLabBoardControl: boardControl});
