/* Device controls are shared with discovery and translation. */
import {reconnection, serialWarning, type ReconnectedPort, type SerialConflict} from '../device-directory/serial-conflict';
import {errorMessage} from '../tasks/client';

interface View {key: string; serial?: string; connectionId?: string; byPath?: string}
interface Board extends ReconnectedPort {
  registry_degraded?: boolean;
  serial_conflict?: SerialConflict;
  serial_health?: {no_rx_since?: number};
  management_mode?: 'port' | 'board'; by_path?: string; controller?: unknown; port_alias?: string;
  key: string; serial?: string; connection_id?: string; label?: string; dev?: string; attachment_label?: string; alive?: boolean;
}
type Action = 'label' | 'switch-mode' | 'rescue';
interface Replacement {key: string; connection: string; ms: number; restored?: boolean}
interface Heading extends View {
  missing: boolean; degraded?: boolean; label: string; port: string; alive: boolean; silent: boolean;
  conflict?: SerialConflict; reconnect?: string; replacement?: Replacement;
}

function noSerialData(view: View, board?: Board) {
  return !!(board?.alive && board.connection_id === view.connectionId && board.serial_health?.no_rx_since);
}

interface Options {
  openBlockingTask(id: string): void;
  managePorts(): boolean;
  identify(): void;
  setPortMode(enabled: boolean): void;
  renamePort(path: string, connection: string, alias: string): Promise<void>;
  current(): View | null;
  isCurrent(view: View): boolean;
  board(key: string): Board | undefined;
  replacement(view: View): Replacement | undefined;
  adopt(view: View, key: string, serial?: string, connectionId?: string): void;
  select(key: string): void;
  refreshDevices(): void | Promise<void>;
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
  blocking_task_id?: string;
  management_mode?: string; by_path?: string;
  ok?: boolean; error?: string; label?: string; attachment_label?: string; device_key?: string;
  serial?: string; old_serial?: string; connection_id?: string; recovered?: boolean; note?: string; hint?: string;
}
interface RescueTask {
  id: string; kind: string; request_id: string; state: string; outcome?: string; result?: Receipt; error?: string;
}
interface RescueReply extends Receipt {task?: RescueTask}
const {byId, fetch, showTerminalStatus} = window.DeckLabUI;
const {h, render, Fragment} = window.preact;
const translate = (text: string) => window.DeckLabI18n?.translate(text) ?? text;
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
    await new Promise<void>(resolve => window.setTimeout(resolve, 1000));
  } while (current());
  return {task, finished:false};
}

function actionKey(action: Action, view: View) {
  return JSON.stringify([action, view.key, view.serial, view.connectionId]);
}

const icon = (name: string) => h('svg', {className:'icon', 'aria-hidden':'true'},
  h('use', {href:'/static/icons.svg#i-' + name}));

function DeviceMenu({options, infoAvailable, infoExpanded, degraded, portMode}: {
  degraded: boolean; portMode: boolean;
  options: DeviceMenuOptions; infoAvailable: boolean; infoExpanded: boolean;
}) {
  return h(Fragment, null,
    h('button', {id:'b-device-menu', type:'button', className:'menu-trigger', popovertarget:'device-menu',
      'aria-controls':'device-menu', 'aria-expanded':'false'}, icon('devices'), '设备'),
    h('div', {id:'device-menu', className:'action-menu', popover:'auto', 'aria-label':'设备',
      onClick:(event: import('preact').TargetedMouseEvent<HTMLDivElement>) => {
        const menu = event.currentTarget;
        if ((event.target as Element | null)?.closest?.('button')) window.DeckLabUI.hideActionMenu?.(menu);
      }},
      h('button', {id:'b-info', type:'button', disabled:!infoAvailable,
        'aria-controls':'d-info', 'aria-expanded':String(infoExpanded), onClick:options.toggleInfo}, icon('info'), '设备信息'),
      h('button', {id:'b-identify', type:'button', hidden:portMode, disabled:degraded || portMode, title:'自动登录并读取板子序列号 / IP / sshd',
        onClick:options.identify}, icon('scan'), '识别设备'),
      h('span', {id:'web-share-device-control', style:'display:contents'}),
      h('hr', null),
      h('button', {id:'b-probe-settings', type:'button', hidden:portMode, disabled:degraded || portMode, onClick:options.probeSettings}, icon('adjustments-horizontal'), '探测设置'),
      h('span', {id:'terminal-board-reconnect', style:'display:contents'}),
      h('button', {id:'b-device-diagnostics', type:'button', 'aria-haspopup':'dialog', onClick:() => {
        const view = options.current();
        if (view && options.isCurrent(view)) options.diagnostics(view);
      }}, icon('radar'), '设备诊断')));
}

function mountMenu(options: DeviceMenuOptions) {
  const host = byId('terminal-device-actions');
  const panel = byId('d-info');
  let infoAvailable = false, infoExpanded = false, degraded = false, portMode = false;
  const paint = () => render(h(DeviceMenu, {options, infoAvailable, infoExpanded, degraded, portMode}), host);
  paint();
  return {
    setPortMode(value: boolean) {
      if (value === portMode) return;
      portMode = value;
      paint();
    },
    setDegraded(value: boolean) {
      if (value === degraded) return;
      degraded = value;
      paint();
    },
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
  const conflictHost = byId('terminal-serial-conflict');
  const identityHost = byId('terminal-board-identity');
  const switchHost = byId('terminal-board-switch');
  const reconnectHost = byId('terminal-board-reconnect');
  const pending = new Set<string>();
  let heading: Heading | null = null;
  const matchesHeading = (view: View) => heading?.key === view.key && (heading.serial || '') === (view.serial || '')
    && heading.connectionId === view.connectionId;

  function identifyAgain(shown: Heading) {
    const view = options.current();
    if (shown !== heading || !view || !matchesHeading(view) || !options.isCurrent(view)
        || !view.connectionId || !options.managePorts() || shown.degraded || shown.missing) return;
    const live = options.board(view.key);
    if (live?.connection_id === view.connectionId && reconnection(live)) options.identify();
  }

  // Never attach the old terminal to another reader. Navigation starts a
  // new view only if the replacement is still the one shown to the user.
  function viewReplacement(shown: Heading, target: Replacement) {
    const view = options.current();
    if (shown !== heading || !view || !matchesHeading(view) || !options.isCurrent(view)
        || !options.managePorts() || shown.degraded || shown.missing) return;
    const current = options.replacement(view);
    if (current?.key === target.key && current.connection === target.connection &&
        current.restored === target.restored) options.select(current.key);
  }

  // A pending port's fallback key identifies a connection, not a label to
  // display or propose when the operator wants to give it a name.
  function unnamedPort(current?: Board) {
    return current?.state === 'pending' && !current.serial && !current.controller &&
      current.management_mode !== 'port' && !current.attachment_label && !!heading?.port &&
      heading.connectionId === current.connection_id && heading.label === current.key;
  }

  function paint() {
    const board = heading;
    const current = board ? options.board(board.key) : undefined;
    const unnamed = unnamedPort(current);
    const managed = current?.management_mode === 'port';
    const canManage = !!(options.managePorts() && current?.management_mode && current.by_path && current.alive
      && !current.controller && current.connection_id && current.connection_id === board?.connectionId);
    options.setPortMode(managed);
    const warning = board && serialWarning({serial_conflict:board.conflict, alive:board.alive}, translate);
    const target = board?.replacement;
    render(warning ? h(Fragment, null,
      h('strong', null, warning.label), ' · ', warning.detail,
      h('button', {type:'button', onClick:() => options.refreshDevices()}, translate('刷新状态')))
      : board && target && !board.degraded && options.managePorts() ? h(Fragment, null,
        translate('串口已重连'), ' · ', target.ms, ' ms', target.restored ? '' : ' · ' + translate('板号待核'),
        h('button', {id:'b-view-reconnect', type:'button', onClick:() => viewReplacement(board, target)}, translate('查看新连接')))
      : board?.reconnect && !board.degraded && options.managePorts() ? h(Fragment, null,
        translate(board.reconnect), ' · ', translate('确认接线后，重新读取板号。'),
        h('button', {id:'b-reidentify', type:'button', onClick:() => identifyAgain(board),
          title:translate('点击「识别设备」后，工位通过串口登录，读取设备身份和系统信息。')}, translate('识别设备')))
      : null, conflictHost);
    const busy = (action: Action) => !board || !!board.missing || !!board.degraded || pending.has(actionKey(action, board));
    render(h(Fragment, null,
      h('button', {id:'d-name', className:'nm', type:'button', title:'点击修改设备名称',
        disabled:busy('label') || managed && !canManage, onClick:rename}, unnamed ? translate('待识别') : board?.label || '—'),
      h('span', {id:'d-dev', className:board?.degraded ? 'k degraded-port' : unnamed ? 'k pending-port' : 'k', title:unnamed ? board?.key : undefined}, board?.degraded ? translate('注册库响应慢，暂时无法写入，请等待恢复') : board ? board.port : '—'),
      board?.silent && h('span', {id:'d-serial-warning', className:'pill pending', role:'status',
        title:translate('采集器在线，串口命令发出后一直未收到数据。')}, translate('串口无回传')),
      h('span', {id:'d-key', className:'k', hidden:unnamed}, managed ? '接口模式' : board ? board.serial ? 'SN ' + board.serial : board.key : '—')), identityHost);
    render(h('button', {id:'b-switch', type:'button', hidden:managed ? !canManage : !board?.serial || !board.alive, disabled:busy('switch-mode'),
      title:managed ? '在同一接口上换板并开始新的连接记录' : '在同一串口位置更换开发板前点击；旧身份立即离线，新日志先进入待识别目录',
      onClick:() => switchBoard()},
      icon('switch'), '换板'), switchHost);
    render(h(Fragment, null,
      h('button', {id:'b-management-mode', type:'button', hidden:!canManage, disabled:!canManage || busy('switch-mode'),
        onClick:() => switchBoard(managed ? 'board' : 'port')},
        icon('switch'), managed ? '切换为板卡模式' : '切换为接口模式'),
      h('button', {id:'b-rescue', type:'button', disabled:busy('rescue'),
        title:board?.port.startsWith('/dev/cu.') ? translate('在原设备上重新打开串口，期间会暂停采集')
          : '执行 USB 软解绑与重新绑定，会暂时中断该设备连接', onClick:rescueSerial},
        icon('plug-connected'), '重新连接串口')), reconnectHost);
  }

  function show(view: View, board?: Board) {
    if (!options.isCurrent(view)) return;
    const {key, serial, connectionId} = view;
    heading = {key, serial, connectionId, missing:!board, degraded:board?.registry_degraded,
      conflict:connectionId && connectionId === board?.connection_id ? board.serial_conflict : undefined,
      reconnect:connectionId && connectionId === board?.connection_id && options.managePorts() ? reconnection(board) : undefined,
      replacement:options.managePorts() ? options.replacement(view) : undefined,
      label:board?.label || key, port:board?.dev || '', alive:!!board?.alive, silent:noSerialData(view, board)};
    paint();
  }

  function updateBoard(view: View, board: Board | undefined, degraded = !!board?.registry_degraded) {
    if (!heading || !matchesHeading(view) || !options.isCurrent(view)) return;
    const missing = !board;
    const matches = board && board.key === view.key && (board.serial || '') === (view.serial || '') && board.connection_id === view.connectionId;
    const label = matches ? board.label || board.key : heading.label, alive = matches ? !!board.alive : heading.alive;
    const silent = !!matches && noSerialData(view, board);
    const conflict = matches ? board.serial_conflict : undefined;
    const reconnect = matches && view.connectionId && options.managePorts() ? reconnection(board) : undefined;
    const replacement = board && options.managePorts() ? options.replacement(view) : undefined;
    if (heading.label === label && heading.alive === alive && heading.degraded === degraded && heading.missing === missing
      && heading.replacement?.connection === replacement?.connection && heading.replacement?.key === replacement?.key
      && heading.replacement?.restored === replacement?.restored && heading.replacement?.ms === replacement?.ms
      && heading.silent === silent && heading.reconnect === reconnect && JSON.stringify(heading.conflict) === JSON.stringify(conflict)) return replacement;
    heading.conflict = conflict;
    heading.reconnect = reconnect;
    heading.replacement = replacement;
    heading.silent = silent;
    heading.missing = missing;
    heading.degraded = degraded;
    heading.label = label;
    heading.alive = alive;
    paint();
    return replacement;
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
        && !!board && !board.registry_degraded && board.serial === serial && board.connection_id === connectionId && (action !== 'switch-mode' || board.alive);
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
    const board = options.board(key);
    const managed = board?.management_mode === 'port';
    const question = managed ? '修改接口别名，换板后仍沿用' : serial ? '修改设备标签（日志目录仍为设备序列号）'
      : '修改串口标签（1–64 位字母、数字、点、下划线或连字符，不改变设备身份）';
    const initial = managed ? board.port_alias : unnamedPort(board) ? '' : heading?.label || board?.label;
    const label = window.prompt(translate(question), initial || '');
    if (label === null || !label && !managed || !target.matches()) return;
    pending.add(lock);
    paint();
    try {
      if (managed) {
        if (!options.managePorts() || !board.by_path || !connectionId) return;
        await options.renamePort(board.by_path, connectionId, label.trim());
        options.refreshDevices();
        return;
      }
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

  async function switchBoard(mode?: 'port' | 'board') {
    const target = snapshot('switch-mode');
    if (!target) return;
    const {view, key, serial, connectionId, lock} = target;
    const board = options.board(key);
    const managed = board?.management_mode === 'port';
    const portAction = !!mode || managed;
    const path = board?.by_path;
    if (portAction ? !options.managePorts() || !path || board.controller || !connectionId : !serial) return;
    const message = mode === 'port'
      ? '切换为接口模式？此接口将停止识别板号，按连接分开记录日志。原板卡离线，固定控制槽位跟随接口，需重新授权自动控制。'
      : mode === 'board' ? '切换为板卡模式？将解除接口的控制槽位绑定。请重新识别当前板卡。'
      : managed ? '确认此接口已换板？将保留别名和固定接线，开始新的连接记录。'
      : '确认换板？当前板卡的串口和刷机关联将解除。';
    let question = translate(message) + '\n' + (heading?.label || board?.label || key);
    if (serial) question += ' · SN ' + serial;
    if (portAction) question += '\n' + path;
    if (mode === 'port' && /^COM\d+$/i.test(path || '')) question += '\n' + translate('此工位仅提供 COM 号，系统复用该号码时设置也会沿用。');
    if (!window.confirm(question) || !target.matches()) return;
    if (portAction && (!options.managePorts() || options.board(key)?.by_path !== path)) return;
    pending.add(lock);
    paint();
    const waiting = showTerminalStatus(portAction ? translate('正在更新接口…') : ' 正在解除串口和刷机关联…');
    try {
      const result = await post('/api/switch-mode', {key, serial, connection_id:connectionId, actor:'web',
        ...(portAction ? {by_path:path, management_mode:mode} : {})});
      if (!options.isCurrent(view)) return;
      if (!result.ok || !result.device_key) {
        if (!target.matches()) return;
        const blocker = result.blocking_task_id;
        if (blocker && /^[a-f0-9]{24}$/.test(blocker)) {
          showTerminalStatus(h('span', null, translate('原任务仍占用板卡或 USB。'), ' ',
            h('button', {type:'button', onClick:() => options.openBlockingTask(blocker)}, translate('查看占用任务'))));
        } else showTerminalStatus(' 进入换板模式失败：' + translate(errorMessage(result.error) || ''));
        return;
      }
      if (portAction) {
        // A rotation can keep the same key. Reopen only the exact new
        // connection returned by the collector, never the old terminal.
        await options.refreshDevices();
        const next = options.board(result.device_key);
        if (!options.isCurrent(view)) return;
        if (result.by_path !== path || result.management_mode !== (mode || 'port') ||
            !next?.alive || next.by_path !== path || !result.connection_id || result.connection_id === connectionId ||
            next.connection_id !== result.connection_id || next.management_mode !== result.management_mode) {
          showTerminalStatus(changed);
          return;
        }
        options.select(next.key);
        showTerminalStatus(translate(mode === 'board' ? '已切换为板卡模式，请识别设备' : '已按接口管理，新的连接记录已开始'));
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
    const waiting = showTerminalStatus(heading?.port.startsWith('/dev/cu.')
      ? ' ' + translate('正在重新打开串口…') : ' 正在重新连接串口（USB 软拔插）…');
    const requestId = Array.from(window.crypto.getRandomValues(new Uint8Array(16)),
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
  return {show, updateBoard, updatePort, clear, refreshAccess:paint};
}

export const boardActions = {bind, mountMenu};
