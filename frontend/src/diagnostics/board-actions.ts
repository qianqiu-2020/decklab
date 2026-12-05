/* Device controls are shared with discovery and translation. */
const deckLabBoardActions = (function (browser: Window) {
  'use strict';

  interface View {key: string; serial?: string; connectionId?: string}
  interface Board {
    key: string; serial?: string; connection_id?: string; label?: string; dev?: string; attachment_label?: string; alive?: boolean;
  }
  type Action = 'label' | 'switch-mode' | 'rescue';
  interface Heading extends View {label: string; port: string; alive: boolean}

  interface Options {
    current(): View | null;
    isCurrent(view: View): boolean;
    board(key: string): Board | undefined;
    adopt(view: View, key: string, serial?: string, connectionId?: string): void;
    select(key: string): void;
    refreshDevices(): void;
  }
  interface DeviceMenuOptions {
    current(): View | null;
    isCurrent(view: View): boolean;
    toggleInfo(): void;
    identify(): void;
    probeSettings(): void;
    diagnostics(view: View): void;
  }
  interface Receipt {
    ok?: boolean; error?: string; label?: string; attachment_label?: string; device_key?: string;
    serial?: string; old_serial?: string; connection_id?: string; recovered?: boolean; note?: string; hint?: string;
  }
  interface RescueTask {
    id: string; kind: string; request_id: string; state: string; outcome?: string; result?: Receipt; error?: string;
  }
  interface RescueReply extends Receipt {task?: RescueTask}
  const {byId, fetch, showTerminalStatus} = browser.DeckLabUI;
  const {h, render, Fragment} = browser.preact;
  const translate = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;
  const describe = (error: unknown) => error instanceof Error ? error.message : String(error);
  const changed = '设备连接已变化，请重新选择设备';

  function rescueTask(task: RescueTask | undefined, requestId: string): RescueTask | undefined {
    if (task?.kind === 'serial-rescue' && task.id && task.request_id === requestId
        && ['queued', 'running', 'completed', 'failed', 'cancelled', 'interrupted'].includes(task.state)) return task;
  }

  async function readRescue(requestId: string, accepted: RescueTask | undefined, current: () => boolean) {
    let misses = 0;
    let task = accepted;
    do {
      let found;
      try {
        const response = await fetch('/api/task?request_id=' + encodeURIComponent(requestId), {cache:'no-store'});
        if (response.ok) found = rescueTask((await response.json()).task, requestId);
      } catch (_) { /* The task may still be recorded while the Web service is unavailable. */ }
      if (found && (!task || task.id === found.id)) {
        task = found;
        misses = 0;
      } else {
        misses++;
      }
      if (task && task.state !== 'queued' && task.state !== 'running') return {task, finished:true};
      if (misses >= 3 || !current()) break;
      await new Promise<void>(resolve => browser.setTimeout(resolve, 1000));
    } while (current());
    return {task, finished:false};
  }

  function actionKey(action: Action, view: View) {
    return JSON.stringify([action, view.key, view.serial, view.connectionId]);
  }

  const icon = (name: string) => h('svg', {className:'icon', 'aria-hidden':'true'},
    h('use', {href:'/static/icons.svg#i-' + name}));

  function mountSlot(id: string, ...legacyIds: [string, ...string[]]) {
    const existing = byId(id);
    if (existing) return existing;
    // Adopt the original controls in previously installed Web shells.
    const legacy = legacyIds.map(byId);
    const host = document.createElement('span');
    host.id = id;
    host.style.display = 'contents';
    legacy[0].parentNode?.insertBefore(host, legacy[0]);
    legacy.forEach(node => node.remove());
    return host;
  }

  function DeviceMenu({options, infoAvailable, infoExpanded}: {
    options: DeviceMenuOptions; infoAvailable: boolean; infoExpanded: boolean;
  }) {
    return h(Fragment, null,
      h('button', {id:'b-device-menu', type:'button', className:'menu-trigger', popovertarget:'device-menu',
        'aria-controls':'device-menu', 'aria-expanded':'false'}, icon('devices'), '设备'),
      h('div', {id:'device-menu', className:'action-menu', popover:'auto', 'aria-label':'设备',
        onClick:(event: import('preact').TargetedMouseEvent<HTMLDivElement>) => {
          const menu = event.currentTarget;
          if ((event.target as Element | null)?.closest?.('button') && menu.matches(':popover-open')) menu.hidePopover();
        }},
        h('button', {id:'b-info', type:'button', disabled:!infoAvailable,
          'aria-controls':'d-info', 'aria-expanded':String(infoExpanded), onClick:options.toggleInfo}, icon('info'), '设备信息'),
        h('button', {id:'b-identify', type:'button', title:'自动登录并读取板子序列号 / IP / sshd',
          onClick:options.identify}, icon('scan'), '识别设备'),
        h('span', {id:'web-share-device-control', style:'display:contents'}),
        h('hr', null),
        h('button', {id:'b-probe-settings', type:'button', onClick:options.probeSettings}, icon('adjustments-horizontal'), '探测设置'),
        h('span', {id:'terminal-board-reconnect', style:'display:contents'}),
        h('button', {id:'b-device-diagnostics', type:'button', 'aria-haspopup':'dialog', onClick:() => {
          const view = options.current();
          if (view && options.isCurrent(view)) options.diagnostics(view);
        }}, icon('radar'), '设备诊断')));
  }

  function mountMenu(options: DeviceMenuOptions) {
    const host = byId('terminal-device-actions');
    const panel = byId('d-info');
    let infoAvailable = false, infoExpanded = false;
    const paint = () => render(h(DeviceMenu, {options, infoAvailable, infoExpanded}), host);
    paint();
    return {
      setInfoAvailable(visible: boolean) {
        panel.hidden = !visible;
        if (infoAvailable === visible) return;
        infoAvailable = visible;
        paint();
      },
      setInfoExpanded(expanded: boolean) {
        if (infoExpanded === expanded) return;
        infoExpanded = expanded;
        paint();
      },
    };
  }

  function bind(options: Options) {
    const hint = byId('d-hint');
    const identityHost = mountSlot('terminal-board-identity', 'd-name', 'd-dev', 'd-key');
    const switchHost = mountSlot('terminal-board-switch', 'b-switch');
    const reconnectHost = mountSlot('terminal-board-reconnect', 'b-rescue');
    const pending = new Set<string>();
    let heading: Heading | null = null;
    const matchesHeading = (view: View) => heading?.key === view.key && heading.serial === view.serial
      && heading.connectionId === view.connectionId;

    function paint() {
      const board = heading;
      const busy = (action: Action) => !board || pending.has(actionKey(action, board));
      render(h(Fragment, null,
        h('button', {id:'d-name', className:'nm', type:'button', title:'点击修改设备名称',
          disabled:busy('label'), onClick:rename}, board?.label || '—'),
        h('span', {id:'d-dev', className:'k'}, board ? board.port : '—'),
        h('span', {id:'d-key', className:'k'}, board ? board.serial ? 'SN ' + board.serial : board.key : '—')), identityHost);
      render(h('button', {id:'b-switch', type:'button', hidden:!board?.serial || !board.alive, disabled:busy('switch-mode'),
        title:'在同一串口位置更换开发板前点击；旧身份立即离线，新日志先进入待识别目录', onClick:switchBoard},
        icon('switch'), '换板'), switchHost);
      render(h('button', {id:'b-rescue', type:'button', disabled:busy('rescue'),
        title:'执行 USB 软解绑与重新绑定，会暂时中断该设备连接', onClick:rescueSerial},
        icon('plug-connected'), '重新连接串口'), reconnectHost);
    }

    function show(view: View, board?: Board) {
      if (!options.isCurrent(view)) return;
      const {key, serial, connectionId} = view;
      heading = {key, serial, connectionId, label:board?.label || key, port:board?.dev || '', alive:!!board?.alive};
      paint();
    }

    function updateBoard(view: View, board: Board) {
      if (!heading || !matchesHeading(view) || !options.isCurrent(view) || board.key !== view.key
          || board.serial !== view.serial || board.connection_id !== view.connectionId) return;
      const label = board.label || board.key, alive = !!board.alive;
      if (heading.label === label && heading.alive === alive) return;
      heading.label = label;
      heading.alive = alive;
      paint();
    }

    function updatePort(view: View, port: string) {
      if (!heading || !matchesHeading(view) || !options.isCurrent(view) || heading.port === port) return;
      heading.port = port;
      paint();
    }

    function clear() {
      heading = null;
      paint();
    }

    function snapshot(action: Action) {
      const view = options.current();
      if (!view || !options.isCurrent(view)) return;
      const {key, serial, connectionId} = view;
      const lock = actionKey(action, view);
      if (pending.has(lock)) return;
      const matches = () => {
        const board = options.board(key);
        return options.isCurrent(view) && view.key === key && view.serial === serial && view.connectionId === connectionId
          && !!board && board.serial === serial && board.connection_id === connectionId && (action !== 'switch-mode' || board.alive);
      };
      if (!matches()) { showTerminalStatus(changed); return; }
      return {view, key, serial, connectionId, lock, matches};
    }

    async function post(route: string, payload: object): Promise<Receipt> {
      const response = await fetch(route, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
      return response.json();
    }

    async function rename() {
      // A confirmed archive may be renamed even while its board is offline.
      const target = snapshot('label');
      if (!target) return;
      const {view, key, serial, connectionId, lock} = target;
      const question = serial ? '修改设备标签（日志目录仍为设备序列号）'
        : '修改串口标签（1–64 位字母、数字、点、下划线或连字符，不改变设备身份）';
      const label = browser.prompt(translate(question), heading?.label || options.board(key)?.label || '');
      if (!label || !target.matches()) return;
      pending.add(lock);
      paint();
      try {
        const result = await post('/api/label', {key, serial, connection_id:connectionId, label});
        if (!target.matches()) return;
        if (!result.ok) { showTerminalStatus(' 改名失败：' + (result.error || '')); return; }
        if (!serial && !result.serial && result.label) {
          const board = options.board(key);
          if (!board) return;
          board.label = result.label;
          board.attachment_label = result.attachment_label || result.label;
          updateBoard(view, board);
        } else {
          const nextKey = result.device_key || result.label;
          if (nextKey) options.adopt(view, nextKey, result.serial);
        }
        options.refreshDevices();
      } catch (error) {
        if (target.matches()) showTerminalStatus(' 改名失败：' + describe(error));
      } finally {
        pending.delete(lock);
        paint();
      }
    }

    async function switchBoard() {
      const target = snapshot('switch-mode');
      if (!target?.serial) return;
      const {view, key, serial, connectionId, lock} = target;
      const question = translate('确认换板？当前板卡的串口和刷机关联将解除。');
      if (!browser.confirm(question + '\n' + (heading?.label || options.board(key)?.label || key) + ' · SN ' + serial) || !target.matches()) return;
      pending.add(lock);
      paint();
      const waiting = showTerminalStatus(' 正在解除串口和刷机关联…');
      try {
        const result = await post('/api/switch-mode', {key, serial, connection_id:connectionId, actor:'web'});
        if (!options.isCurrent(view)) return;
        if (!result.ok || !result.device_key) {
          if (target.matches()) showTerminalStatus(' 进入换板模式失败：' + (result.error || ''));
          return;
        }
        if (result.old_serial && result.old_serial !== serial) {
          showTerminalStatus(changed);
          options.refreshDevices();
          return;
        }
        const replacement = options.board(result.device_key);
        if (replacement?.alive && !replacement.serial && result.connection_id && replacement.connection_id === result.connection_id
            && (target.matches() || !options.board(key)?.alive)) {
          // Discovery may already show the old archive and the new pending attachment.
          options.select(replacement.key);
        } else if (target.matches() && !replacement?.alive) {
          options.adopt(view, result.device_key, '', result.connection_id);
        } else {
          options.refreshDevices();
          return;
        }
        if (options.current()?.key === result.device_key) {
          showTerminalStatus(' 串口和刷机关联已解除。接好新板后可绑定控制槽位，或启动到登录提示后自动识别');
        }
        options.refreshDevices();
      } catch (error) {
        if (target.matches()) showTerminalStatus(' 进入换板模式失败：' + describe(error));
      } finally {
        pending.delete(lock);
        paint();
        if (options.isCurrent(view) && waiting()) showTerminalStatus(changed);
      }
    }

    async function rescueSerial() {
      // A present adapter can need recovery before the collector has an open file descriptor.
      const target = snapshot('rescue');
      if (!target) return;
      const {view, key, serial, connectionId, lock} = target;
      pending.add(lock);
      paint();
      const waiting = showTerminalStatus(' 正在重新连接串口（USB 软拔插）…');
      const requestId = Array.from(browser.crypto.getRandomValues(new Uint8Array(16)),
        value => value.toString(16).padStart(2, '0')).join('');
      try {
        let reply: RescueReply | undefined;
        let code = 0;
        try {
          const response = await fetch('/api/rescue', {method:'POST', headers:{'Content-Type':'application/json'},
            body:JSON.stringify({key, serial, connection_id:connectionId, mode:'rebind', request_id:requestId})});
          code = response.status;
          reply = await response.json();
        } catch (_) { /* Read the original request; the POST may already have taken effect. */ }

        let result: Receipt | undefined;
        let task: RescueTask | undefined;
        const legacyReceipt = code === 200 && typeof reply?.ok === 'boolean';
        const refusal = code >= 400 && code < 500 && typeof reply?.error === 'string';
        if ((legacyReceipt || refusal) && !reply?.task) {
          result = reply;
        } else {
          const observed = await readRescue(requestId, rescueTask(reply?.task, requestId), () => options.isCurrent(view));
          task = observed.task;
          if (observed.finished && task && task.outcome !== 'unknown'
              && (task.state !== 'interrupted' || task.outcome === 'not-issued')) {
            result = {...task.result, ok:task.state === 'completed' && task.result?.ok !== false,
              error:task.result?.error || task.error};
          }
        }
        if (!target.matches()) return;
        if (!result) {
          const reference = task ? translate('任务编号') + ' ' + task.id : translate('请求编号') + ' ' + requestId;
          const detail = task?.result?.note || task?.error;
          showTerminalStatus(' ' + [translate('结果未知'), reference, detail, translate('请先查看原任务并确认恢复。')]
            .filter(Boolean).join(' · '));
          hint.hidden = true;
          return;
        }
        const detail = result.note || result.error;
        const message = task?.state === 'cancelled' ? '已取消'
          : result.ok && result.recovered ? '采集已恢复' : result.ok ? '步骤完成，尚未确认采集恢复' : '自愈失败';
        showTerminalStatus(' ' + translate(message) + (detail ? '：' + detail : ''));
        hint.hidden = !result.hint;
        if (result.hint) hint.textContent = result.hint;
      } finally {
        options.refreshDevices();
        pending.delete(lock);
        paint();
        if (options.isCurrent(view) && waiting()) showTerminalStatus(changed);
      }
    }
    paint();
    return {show, updateBoard, updatePort, clear};
  }
  const api = {bind, mountMenu};
  Object.assign(browser, {DeckLabBoardActions:api});
  return api;
})(window);
