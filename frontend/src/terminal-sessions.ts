(function (browser: Window) {
  'use strict';

  interface Controller {actor?: string; client_id?: string; scope?: string}
  interface TerminalState {controller?: Controller | null; control_revision?: number; release_supported?: boolean}
  interface Session {
    sid: string;
    kind: 'serial' | 'log' | 'ssh' | 'adb';
    actor?: string;
    ip?: string;
    label?: string;
    log_error?: string;
    persistent?: boolean;
    terminal_state?: TerminalState;
  }
  interface View {
    key: string;
    serial?: string;
    connectionId?: string;
    sid: string;
    kind: Session['kind'];
    readonly?: boolean;
    canTakeover?: boolean;
    sessionController?: Controller | null;
    returnController?: Controller | null;
    inputOwner?: Controller | null;
    controllerRevision?: number;
    sessionsSeq: number;
    inputQueue: unknown[];
    controlPending?: boolean;
    releaseSupported?: boolean;
    adbConnecting?: boolean;
    connecting?: boolean;
  }
  interface ControlReceipt {
    ok?: boolean;
    error?: string;
    sid?: string;
    terminal_state?: TerminalState;
    terminal_writable?: boolean;
  }
  interface Options {
    current(): View | null;
    isCurrent(view: View | null): view is View;
    sessions(): Session[];
    setSessions(list: Session[]): void;
    open(sid: string): void;
    connectAdb(view: View): void;
    connectSsh(view: View): void;
    sshSaved(view: View): boolean;
    openSshSettings(view: View): void;
    setInputMode(view: View): void;
    updateState(view: View, receipt: ControlReceipt): void;
    loadSessions(): void;
    resize(): void;
  }

  const global = browser as Window & {
    DeckLabTerminalSessions: {create: typeof create};
    DeckLabUI: {clientId: string};
  };
  const {h, render, Fragment} = global.preact;
  const {byId: $, fetch} = global.DeckLabUI;
  const button = (id: string) => $(id) as HTMLButtonElement;

  function shared(kind: Session['kind']) { return kind === 'adb' || kind === 'ssh'; }
  function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }
  function owns(controller: Controller | null | undefined) {
    return controller?.actor === 'web' && controller.client_id === global.DeckLabUI.clientId;
  }
  function controllerName(controller: Controller | null | undefined) {
    const translate = global.DeckLabI18n?.translate || ((value: string) => value);
    if (!controller) return translate('空闲');
    const actor = controller.actor || '';
    if (actor === 'web') return translate(owns(controller) ? '当前页面' : '网页客户端')
      + (controller.client_id ? ' · ' + controller.client_id.slice(-6) : '');
    if (actor.startsWith('device-agent/')) return translate('设备助手') + ' · ' + actor.slice(-6);
    return actor;
  }
  function actionError(result: ControlReceipt) {
    const detail = result.error || '终端操作失败';
    const controller = result.terminal_state?.controller;
    return controller ? detail + ' · ' + controllerName(controller) : detail;
  }
  function controllerOn(view: View, session: Session) {
    return view.sid === session.sid && view.sessionController !== undefined
      ? view.sessionController : session.terminal_state?.controller;
  }

  function create(options: Options) {
    const takenOver = new Set<string>();
    const takeoverNotices = new WeakMap<View, string>();
    let closing = false;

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
      if (failures.length) $('d-status').textContent = '未能关闭 ' + failures.length + ' 个会话 · ' + failures[0];
    }

    function SessionTab({view, session}: {view: View; session: Session}) {
      const active = session.sid === view.sid;
      const readonly = session.kind === 'log' || (active && view.readonly)
        || (!active && session.actor && session.actor !== 'web' && !takenOver.has(session.sid));
      let label = session.kind === 'adb'
        ? 'ADB · ' + (session.actor?.startsWith('device-agent/') ? '设备助手 · ' : '') + session.sid.slice(-6)
        : session.kind === 'serial' ? '串口'
        : session.kind === 'log' ? session.label || ''
        : 'SSH ' + (session.actor ? session.actor + ' · ' : '') + (session.ip || session.sid);
      if (readonly) label += ' · 只读';
      if (session.log_error) label += ' · 日志写入失败';
      const hint = session.kind === 'adb' ? 'USB ADB · ' + (session.ip || '')
        : session.kind === 'serial' ? '板子控制台（实时输出）'
        : session.kind === 'log' ? '归档日志快照，只读显示在终端中'
        : session.persistent ? 'agent 持久 SSH 会话；同一 agent 后续命令复用此标签，直到手动关闭'
        : 'SSH 会话，独立记录到 ssh-*.log';
      const controller = controllerOn(view, session);
      const closeHint = session.kind === 'adb' ? '关闭 ADB 会话' : session.kind === 'log' ? '关闭这个归档标签'
        : session.persistent ? '关闭这个 agent 持久 SSH 会话' : '关闭这条 SSH 会话';
      return h(Fragment, null,
        h('button', {type:'button', className:active ? 'on' : '', 'data-kind':session.kind,
          title:hint + (controller ? ' · ' + controllerName(controller) : ''),
          onClick:() => { if (options.isCurrent(view)) options.open(session.sid); }}, label),
        (canClose(view, session) || shared(session.kind) && session.persistent) &&
        h('button', {type:'button', className:'x', title:closeHint, disabled:closing,
          onClick:(event: MouseEvent) => { event.stopPropagation(); void close(view, [session]); }}, '×'));
    }

    function SessionTabs({view}: {view: View}) {
      const sessions = options.sessions();
      const closable = sessions.filter(session => canClose(view, session));
      const saved = options.sshSaved(view);
      const adbEnabled = !!(view.serial && view.connectionId);
      return h(Fragment, null,
        sessions.map(session => h(SessionTab, {key:session.sid, view, session})),
        h('button', {type:'button', disabled:!adbEnabled || !!view.adbConnecting,
          title:adbEnabled || view.adbConnecting ? '打开独立的 USB ADB 终端' : '请先连接并识别板卡',
          onClick:() => options.connectAdb(view)}, sessions.some(session => session.kind === 'adb') ? '+ ADB 会话' : 'ADB'),
        h('span', {className:'sp'}, closable.length > 1 &&
          h('button', {type:'button', className:'session-close-all', disabled:closing,
            title:'关闭当前板卡的可操作终端和归档标签，保留串口和日志',
            onClick:() => { void close(view, closable); }}, '关闭全部会话'),
          h('button', {type:'button', disabled:!!view.connecting, onClick:() => options.connectSsh(view),
            title:'创建独立 SSH 会话；认证失败后可填写账号和密码'}, '+ SSH 会话'),
          h('button', {type:'button', disabled:!!view.connecting, onClick:() => options.openSshSettings(view),
            title:saved ? '修改服务端已保存的 SSH 账号和密码' : '填写 SSH 用户和密码'}, saved ? 'SSH 设置 · 已保存' : 'SSH 设置')));
    }

    function renderTabs() {
      const view = options.current();
      if (options.isCurrent(view)) render(h(SessionTabs, {view}), $('d-tabs'));
    }

    function renderControls(view: View) {
      const takeover = button('b-takeover');
      takeover.hidden = !view.canTakeover;
      takeover.disabled = !!view.controlPending;
      const notice = takeoverNotices.get(view);
      if (view.readonly && notice) {
        const status = $('d-status');
        if (status.textContent === notice || status.textContent === global.DeckLabI18n?.translate(notice)) {
          status.textContent = '';
        }
        takeoverNotices.delete(view);
      }
      const serial = view.sid === 'serial' && view.inputOwner?.scope !== 'board' ? view.inputOwner : null;
      const owner = $('terminal-control-owner');
      owner.hidden = !(shared(view.kind) && view.sessionController !== undefined || serial);
      if (!owner.hidden) {
        const label = $('terminal-control-label');
        const title = serial ? '串口控制者' : view.kind.toUpperCase() + ' 控制者';
        if (label.textContent !== title) label.textContent = title;
        const controller = $('terminal-controller');
        const name = controllerName(serial || view.sessionController);
        if (controller.textContent !== name) controller.textContent = name;
      }
      const release = button('b-release-session');
      release.hidden = !shared(view.kind) || !view.releaseSupported || !owns(view.sessionController);
      release.disabled = !!view.controlPending;
      const origin = options.sessions().find(session => session.sid === view.sid)?.actor;
      const handBack = view.returnController || (view.returnController === undefined && origin && origin !== 'web' ? {actor:origin} : null);
      $('release-session-label').textContent = handBack ? (handBack.actor === 'web' ? '交还原操作者' : '交还 Agent') : '释放终端控制权';
      $('release-session-icon').setAttribute('href', '/static/icons.svg#i-' + (handBack ? 'switch' : 'lock-open'));
      release.title = handBack ? '将此会话的输入控制权交回原操作者' : '释放此会话的输入控制权，保留会话和输出';
    }

    button('b-takeover').addEventListener('click', async () => {
      const view = options.current();
      if (!options.isCurrent(view) || !view.canTakeover || view.controlPending) return;
      try {
        const {receipt} = await post('/api/session-takeover', {key:view.key, serial:view.serial, sid:view.sid, actor:'web'});
        if (!options.isCurrent(view)) return;
        if (!receipt.ok) throw new Error(actionError(receipt));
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
          $('d-status').textContent = notice;
          takeoverNotices.set(view, notice);
        }
      } catch (error) {
        if (options.isCurrent(view)) $('d-status').textContent = ' 介入失败：' + errorMessage(error);
      }
    });

    button('b-release-session').addEventListener('click', async () => {
      const view = options.current();
      if (!options.isCurrent(view) || view.controlPending || !view.releaseSupported || !owns(view.sessionController)) return;
      view.controlPending = true;
      view.inputQueue = [];
      options.setInputMode(view);
      try {
        const {receipt} = await post('/api/session-release', {key:view.key, serial:view.serial,
          connection_id:view.connectionId, sid:view.sid, control_revision:view.controllerRevision});
        if (!options.isCurrent(view)) return;
        if (!receipt.ok) {
          options.loadSessions();
          throw new Error(actionError(receipt));
        }
        takenOver.delete(view.sid);
        options.updateState(view, receipt);
        renderTabs();
        const controller = receipt.terminal_state?.controller;
        $('d-status').textContent = controller ? '已交还输入控制权 · ' + controllerName(controller) : '已释放终端控制权';
      } catch (error) {
        if (options.isCurrent(view)) $('d-status').textContent = errorMessage(error);
      } finally {
        view.controlPending = false;
        if (options.isCurrent(view)) options.setInputMode(view);
      }
    });

    return {renderTabs, renderControls, controllerName, takenOver: (sid: string) => takenOver.has(sid)};
  }

  global.DeckLabTerminalSessions = {create};
})(window);
