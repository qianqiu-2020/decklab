import {Tabs} from './tabs';
import {sessionIdentity} from './model';
import type {Controller, Session, TerminalState, View} from './model';

const {h, render, Fragment} = window.preact;
const {byId: $, fetch, showTerminalStatus} = window.DeckLabUI;

interface ControlReceipt {
  ok?: boolean;
  error?: string;
  sid?: string;
  terminal_state?: TerminalState;
  terminal_writable?: boolean;
}
interface ControlButtons {
  mayTakeOver: boolean;
  mayRelease: boolean;
  busy: boolean;
  owner?: {label: string; name: string};
  returnTo?: Controller | null;
}
interface Options {
  current(): View | null;
  managedPort(key: string, connectionId?: string): boolean;
  isCurrent(view: View | null): view is View;
  sessions(): Session[];
  setSessions(list: Session[]): void;
  open(sid: string): void;
  connectAdb(view: View): void;
  supportsAdb?(): boolean;
  canConnectAdb?(view: View): boolean;
  owns(controller: Controller | null | undefined): boolean;
  connectSsh(view: View): void;
  sshSettings(view: View): {saved: boolean; key?: string};
  openSshSettings(view: View): void;
  setInputMode(view: View): void;
  updateState(view: View, receipt: ControlReceipt): void;
  loadSessions(): void;
  resize(): void;
}

function shared(kind: Session['kind']) { return kind === 'adb' || kind === 'ssh'; }
function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }
function controllerOn(view: View, session: Session) {
  return view.sid === session.sid && view.sessionController !== undefined
    ? view.sessionController : session.terminal_state?.controller;
}

function SessionControls({state, takeOver, release}: {
  state: ControlButtons; takeOver(): void; release(): void;
}) {
  const {mayTakeOver, mayRelease, busy, owner, returnTo} = state;
  const icon = (name: string, id?: string) =>
    h('svg', {className:'icon', 'aria-hidden':'true'}, h('use', {id, href:'/static/icons.svg#i-' + name}));
  return h(Fragment, null,
    h('button', {id:'b-takeover', type:'button', hidden:!mayTakeOver, disabled:busy,
      title:'获得此共享终端会话的输入与尺寸控制权，并记录介入事件', onClick:takeOver},
    icon('lock'), '介入此会话'),
    h('button', {id:'b-release-session', type:'button', hidden:!mayRelease, disabled:busy, onClick:release,
      title:returnTo ? '将此会话的输入控制权交回原操作者' : '释放此会话的输入控制权，保留会话和输出'},
    icon(returnTo ? 'switch' : 'lock-open', 'release-session-icon'),
    h('span', {id:'release-session-label'}, returnTo ? returnTo.actor === 'web' ? '交还原操作者' : '交还 Agent' : '释放终端控制权')),
    h('span', {id:'terminal-control-owner', className:'log-note', role:'status', hidden:!owner},
      h('span', {id:'terminal-control-label'}, owner?.label || '控制者'), ' ',
      h('strong', {id:'terminal-controller'}, owner?.name || '')));
}

export function create(options: Options) {
  const {owns} = options;
  const takenOver = new Set<string>();
  const pendingControl = new Set<string>();
  const takeoverNotices = new WeakMap<View, () => boolean>();
  const controls = $('terminal-session-controls');
  let closing = false;

  function controllerName(controller: Controller | null | undefined) {
    const translate = window.DeckLabI18n?.translate || ((value: string) => value);
    if (!controller) return translate('空闲');
    const actor = controller.actor || '';
    if (actor === 'web') {
      const label = owns(controller) ? '当前页面'
        : controller.client_id?.startsWith('mcp-') ? '远程 MCP' : '网页客户端';
      return translate(label) + (controller.client_id ? ' · ' + controller.client_id.slice(-6) : '');
    }
    if (owns(controller)) return translate('当前维护会话');
    if (actor.startsWith('device-agent/')) return translate('设备助手') + ' · ' + actor.slice(-6);
    return actor;
  }

  function actionError(result: ControlReceipt) {
    const detail = result.error || '终端操作失败';
    const controller = result.terminal_state?.controller;
    return controller ? detail + ' · ' + controllerName(controller) : detail;
  }

  function canClose(view: View, session: Session) {
    if (session.kind === 'log') return true;
    if (!shared(session.kind)) return false;
    const controller = controllerOn(view, session);
    if (controller !== undefined) return owns(controller);
    return !session.actor || session.actor === 'web' || takenOver.has(session.sid);
  }

  async function post(route: string, payload: object) {
    const response = await fetch(route, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
    const receipt: ControlReceipt = await response.json();
    return {receipt, status: response.status};
  }

  async function close(view: View, targets: Session[]) {
    if (closing || !options.isCurrent(view) || !targets.length) return;
    closing = true;
    view.sessionsSeq++;
    renderTabs();
    const closed = new Set<string>();
    const failures: string[] = [];
    // Close by the original attachment. Responses may arrive after switching tabs or devices.
    await Promise.all(targets.map(async session => {
      if (session.kind === 'log') { closed.add(session.sid); return; }
      try {
        const {receipt, status} = await post('/api/session-close',
          {key:view.key, serial:view.serial, connection_id:view.connectionId, sid:session.sid});
        if (!receipt.ok && status !== 404) throw new Error(actionError(receipt));
        closed.add(session.sid);
      } catch (error) { failures.push(errorMessage(error)); }
    }));
    closing = false;
    const current = options.current();
    if (!options.isCurrent(current)) return;
    if (view.key !== current.key || view.serial !== current.serial || view.connectionId !== current.connectionId) {
      renderTabs(); return;
    }
    current.sessionsSeq++;
    options.setSessions(options.sessions().filter(session => !closed.has(session.sid)));
    if (closed.has(current.sid)) options.open('serial'); else renderTabs();
    if (failures.length) showTerminalStatus('未能关闭 ' + failures.length + ' 个会话 · ' + failures[0]);
  }

  function describeTab(view: View, session: Session, multipleSSH: boolean) {
    const active = session.sid === view.sid;
    const controller = controllerOn(view, session);
    const remote = controller ? !owns(controller) : session.actor && session.actor !== 'web' && !takenOver.has(session.sid);
    const readonly = session.kind === 'log' || (active ? view.readonly ?? remote : remote);
    const guest = window.DeckLabI18n?.translate('分享访客') || '分享访客';
    const adbCreator = session.collaborator?.name || (session.share_creator ? guest + ' ' + session.share_creator.slice(-6)
      : session.actor?.startsWith('device-agent/') ? '设备助手'
      : session.actor?.startsWith('shared-agent/') ? '远程 MCP ' + session.actor.slice(-6) : '');
    const sshCreator = session.collaborator?.name || session.actor;
    let label = session.kind === 'adb'
      ? 'ADB · ' + (adbCreator ? adbCreator + ' · ' : '') + session.sid.slice(-6)
      : session.kind === 'serial' ? '串口'
      : session.kind === 'log' ? session.label || ''
      : 'SSH ' + (sshCreator ? sshCreator + ' · ' : '') + (session.ip || session.sid);
    if (session.kind === 'ssh' && session.ip && (multipleSSH || session.dedicated)) label += ' · ' + session.sid.slice(-6);
    if (readonly) label += ' · 只读';
    if (session.log_error) label += ' · 日志写入失败';
    const hint = session.kind === 'adb' ? 'USB ADB · ' + (session.ip || '')
      : session.kind === 'serial' ? '板子控制台（实时输出）'
      : session.kind === 'log' ? '归档日志快照，只读显示在终端中'
      : session.dedicated ? '独立 SSH 终端，默认连接不会复用此标签'
      : session.persistent ? 'agent 持久 SSH 会话；同一 agent 后续命令复用此标签，直到手动关闭'
      : 'SSH 会话，独立记录到 ssh-*.log';
    const closeHint = session.kind === 'adb' ? '关闭 ADB 会话' : session.kind === 'log' ? '关闭这个归档标签'
      : session.persistent ? '关闭这个 agent 持久 SSH 会话' : '关闭这条 SSH 会话';
    return {id:session.sid, kind:session.kind, label, active,
      hint:hint + (controller ? ' · ' + controllerName(controller) : ''),
      closeHint:canClose(view, session) || shared(session.kind) && session.persistent ? closeHint : undefined};
  }

  function renderTabs() {
    const view = options.current();
    if (!options.isCurrent(view)) return;
    const serialOnly = options.managedPort(view.key, view.connectionId);
    // A port never inherits a board's remote sessions, even if the last
    // directory update and the session list arrive in different orders.
    const sessions = options.sessions().filter(session => !serialOnly || !shared(session.kind));
    const multipleSSH = sessions.filter(session => session.kind === 'ssh').length > 1;
    const closable = sessions.filter(session => canClose(view, session));
    const adbEnabled = !!(view.serial && view.connectionId);
    render(h(Tabs, {
      tabs:sessions.map(session => describeTab(view, session, multipleSSH)), closing, closable:closable.length,
      serialOnly,
      adbSupported:options.supportsAdb?.() !== false,
      adbEnabled:adbEnabled || !!view.adbConnecting,
      adbAvailable:options.canConnectAdb?.(view) ?? (adbEnabled && !view.adbConnecting),
      ssh:options.sshSettings(view), sshBusy:!!view.connecting,
      open(id) { if (options.isCurrent(view)) options.open(id); },
      close(id) {
        const session = sessions.find(item => item.sid === id);
        if (session) void close(view, [session]);
      },
      closeAll() { void close(view, closable); },
      connectAdb:() => options.connectAdb(view),
      connectSsh:() => options.connectSsh(view),
      configureSsh:() => options.openSshSettings(view),
    }), $('d-tabs'));
  }

  function renderControls(view: View) {
    const notice = takeoverNotices.get(view);
    if (view.readonly && notice) {
      if (notice()) showTerminalStatus('');
      takeoverNotices.delete(view);
    }
    const serial = view.sid === 'serial' && view.inputOwner?.scope !== 'board' ? view.inputOwner : null;
    const hasOwner = shared(view.kind) && view.sessionController !== undefined || serial;
    const owner = hasOwner ? {label:serial ? '串口控制者' : view.kind.toUpperCase() + ' 控制者',
      name:controllerName(serial || view.sessionController)} : undefined;
    const origin = options.sessions().find(session => session.sid === view.sid)?.actor;
    const returnTo = view.returnController || (view.returnController === undefined && origin && origin !== 'web' ? {actor:origin} : null);
    render(h(SessionControls, {
      state:{mayTakeOver:!!view.canTakeover, mayRelease:shared(view.kind) && !!view.releaseSupported && owns(view.sessionController),
        busy:pendingControl.has(sessionIdentity(view)), owner, returnTo},
      takeOver:() => { void takeOverSession(view); }, release:() => { void releaseSession(view); },
    }), controls);
  }

  function beginControl(view: View) {
    const identity = sessionIdentity(view);
    if (!options.isCurrent(view) || pendingControl.has(identity)) return;
    pendingControl.add(identity);
    renderControls(view);
    return identity;
  }

  function controlCurrent(view: View, identity: string) {
    return options.isCurrent(view) && sessionIdentity(view) === identity;
  }

  function finishControl(view: View, identity: string) {
    pendingControl.delete(identity);
    const current = options.current();
    if (!options.isCurrent(current) || sessionIdentity(current) !== identity) return;
    renderControls(current);
    if (current !== view) options.loadSessions();
  }

  async function takeOverSession(view: View) {
    if (!view.canTakeover) return;
    const identity = beginControl(view);
    if (!identity) return;
    try {
      const {receipt} = await post('/api/session-takeover', {key:view.key, serial:view.serial,
        connection_id:view.connectionId, sid:view.sid,
        control_revision:view.releaseSupported ? view.controllerRevision : undefined});
      if (!controlCurrent(view, identity)) return;
      if (!receipt.ok) {
        options.loadSessions();
        throw new Error(actionError(receipt));
      }
      options.updateState(view, receipt);
      if (typeof receipt.terminal_writable !== 'boolean') {
        view.readonly = false; view.canTakeover = false;
      }
      if (view.readonly) takenOver.delete(view.sid); else takenOver.add(view.sid);
      options.setInputMode(view);
      renderTabs();
      options.resize();
      if (!view.readonly) {
        const notice = (view.kind === 'adb' ? '已接管 ADB 输入' : '已接管 SSH 输入') + '，输入和输出继续记录';
        takeoverNotices.set(view, showTerminalStatus(notice));
      }
    } catch (error) {
      if (controlCurrent(view, identity)) showTerminalStatus(' 介入失败：' + errorMessage(error));
    } finally {
      finishControl(view, identity);
    }
  }

  async function releaseSession(view: View) {
    if (!shared(view.kind) || !view.releaseSupported || !owns(view.sessionController)) return;
    const identity = beginControl(view);
    if (!identity) return;
    view.inputQueue = [];
    try {
      const {receipt} = await post('/api/session-release', {key:view.key, serial:view.serial,
        connection_id:view.connectionId, sid:view.sid, control_revision:view.controllerRevision});
      if (!controlCurrent(view, identity)) return;
      if (!receipt.ok) {
        options.loadSessions();
        throw new Error(actionError(receipt));
      }
      takenOver.delete(view.sid);
      options.updateState(view, receipt);
      renderTabs();
      const controller = receipt.terminal_state?.controller;
      showTerminalStatus(controller ? '已交还输入控制权 · ' + controllerName(controller) : '已释放终端控制权');
    } catch (error) {
      if (controlCurrent(view, identity)) showTerminalStatus(errorMessage(error));
    } finally {
      finishControl(view, identity);
    }
  }

  return {renderTabs, renderControls, controllerName, takenOver: (sid: string) => takenOver.has(sid)};
}
