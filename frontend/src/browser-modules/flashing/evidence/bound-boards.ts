/* Bound boards of this station, ordered by serial-port interface.
 *
 * Each row comes from a saved slot binding. A row with a live
 * console opens the existing flash workspace and its controlled download; a
 * row with only USB is reset through /api/usb-download-resolve and waits for
 * the Go owner to publish the flashing target. USB-only is offered only when
 * the collector advertises the capability and the caller is the owner.
 */
import type {Binding as NetworkBinding} from '../../control-slots/model';
import {comparePorts} from '../../device-directory/directory-order';
import {phaseLabel} from '../../tasks/presentation';
import {runUSBOnlyDownload} from './usb-only-download';
import type {USBOnlyRun, USBOnlyTask} from './usb-only-download';

interface DeviceRow {
  key?: string;
  serial?: string;
  label?: string;
  by_path?: string;
  last_path?: string;
  port_alias?: string;
  port_addressable?: boolean;
  alive?: boolean;
  present?: boolean;
  connection_id?: string;
  controller?: unknown;
  registry_degraded?: boolean;
}
interface DevicesReply {devices?: DeviceRow[]; registry_degraded?: boolean}
interface Binding {
  serial?: string;
  slot?: number;
  controller_key?: string;
  key?: string;
  origin?: string;
  suspended_on?: string;
}
interface WiringReply {bindings?: Binding[]; serial_bindings?: Binding[]; serial_slot_control?: boolean}
interface CapabilityReply {features?: {usb_only_download?: boolean}}

export interface BoundBoard {
  serial: string;
  label?: string;
  portAlias: string;
  portPath: string;
  slot: number | null;
  live: boolean;
  network?: NetworkBinding;
  controllerKey: string;
  suspended: boolean;
  device?: DeviceRow;
}

const errorText = (error: unknown) =>
  error && typeof error === 'object' && 'message' in error ? String(error.message) : String(error);

function live(device?: DeviceRow) {
  return !!(device?.alive && device.present !== false && device.connection_id);
}

function deviceRank(device: DeviceRow) {
  return (live(device) ? 8 : 0) + (device.alive === true ? 4 : 0) + (device.present !== false ? 2 : 0)
    + (device.by_path || device.last_path ? 1 : 0);
}

function safeOrigin(value?: string) {
  try {
    const origin = new URL(value || '');
    return origin.origin === value && ['https:', 'http:'].includes(origin.protocol) ? value : '';
  } catch { return ''; }
}

/** One row per bound serial, with the live attachment preferred over history. */
export function mergeBoundBoards(devices: readonly DeviceRow[], wiring: WiringReply): BoundBoard[] {
  const bySerial = new Map<string, DeviceRow>();
  for (const device of devices) {
    const serial = typeof device.serial === 'string' ? device.serial.trim() : '';
    if (!serial || device.controller) continue;
    const known = bySerial.get(serial);
    if (!known || deviceRank(device) > deviceRank(known)) bySerial.set(serial, device);
  }
  const slots = new Map<string, Binding>();
  // A serial controller takes precedence over its network fallback.
  for (const binding of [...(wiring.bindings || []), ...(wiring.serial_bindings || [])]) {
    const serial = binding.serial?.trim();
    if (serial && (!binding.suspended_on || !slots.has(serial))) slots.set(serial, binding);
  }
  const rows: BoundBoard[] = [];
  for (const [serial, binding] of slots) {
    const device = bySerial.get(serial);
    const portPath = device?.by_path || device?.last_path || '';
    const key = binding.key && /^[a-zA-Z0-9_-]{1,100}\/[0-4]$/.test(binding.key) ? binding.key : '';
    const network = binding.slot == null ? {serial, key, origin:safeOrigin(binding.origin)} : undefined;
    rows.push({serial, label:device?.label, portAlias:device?.port_alias || '', portPath,
      slot:binding.slot ?? (key ? Number(key.slice(-1)) : null), network,
      controllerKey:binding.controller_key || '',
      suspended:!!binding.suspended_on, live:live(device), device});
  }
  const aliases: Record<string, string> = {};
  for (const row of rows) if (row.portAlias && row.portPath) aliases[row.portPath] = row.portAlias;
  return rows.sort((a, b) => comparePorts(a.portPath, b.portPath, aliases)
    || a.serial.localeCompare(b.serial));
}

export interface BoundBoardsOptions {
  byId(id: string): HTMLElement;
  request<T extends object>(url: string, payload?: object): Promise<T>;
  requestId(): string;
  clientId(): string;
  isOwner(): boolean;
  currentTarget(): FlashBoard | null;
  targetSerial(): string | undefined;
  degraded?(): boolean;
  openPendingPorts?(hint: string): void;
  openWiring?(binding?: NetworkBinding | {controlOnly:true}): void;
  dialogOpen(): boolean;
  entryOpen(includeBusy?: boolean): boolean;
  status(message: string, error?: boolean): void;
  openBoard(board: FlashBoard): Promise<unknown>;
  select(target: FlashBoard, capabilities: FlashCapabilities, stillBound: () => boolean): Promise<unknown>;
  watch(task: USBOnlyTask, serial: string, onUpdate: (task: USBOnlyTask) => void, current: () => boolean):
    Promise<import('./usb-only-download').USBOnlyTaskResult | null>;
  translate(label: string): string;
}

export function mountBoundBoards(options: BoundBoardsOptions) {
  const {h, render} = window.preact;
  const tr = options.translate;
  const host = options.byId('fl-bound-boards');
  let rows: BoundBoard[] = [];
  let loaded = false, loading = false, loadError = '';
  let usbOnlySupported = false, slotControl = false, degraded = false;
  let activeSerial = '', activeTask: USBOnlyTask | null = null;
  let wiringChanged = false;
  const receipt = options.byId('fl-bound-run');
  let adopting: FlashBoard | undefined;
  let lastError = '', lastNotice = '', lastTask = '';
  let missingPort: BoundBoard | undefined;
  let generation = 0, painted = '', scheduled = false, shown = false;

  function boardOf(device?: DeviceRow): FlashBoard | null {
    if (!live(device) || !device?.key) return null;
    const {key, serial, label, connection_id} = device;
    return {key, serial, label, connection_id};
  }

  function taskSuffix() { return lastTask ? ' · ' + tr('任务') + ' ' + lastTask : ''; }

  function message() {
    if (lastError) return lastError + taskSuffix();
    if (lastNotice) return lastNotice;
    if (activeSerial) {
      const phase = activeTask && phaseLabel(activeTask.progress?.phase);
      return tr('正在让') + ' SN ' + activeSerial + ' ' + tr('进入下载模式…') + (phase ? ' · ' + tr(phase) : '')
        + (activeTask?.id ? ' · ' + tr('任务') + ' ' + activeTask.id : '');
    }
    return '';
  }

  function currentTarget(row: Pick<BoundBoard, 'serial' | 'device'>) {
    const target = options.currentTarget();
    return target?.serial === row.serial || options.targetSerial() === row.serial
      || !!target?.key && target.key === row.device?.key;
  }

  function signature() {
    return JSON.stringify([loaded, loading, loadError, degraded, usbOnlySupported, slotControl, activeSerial,
      missingPort?.serial, lastError, lastNotice, lastTask,
      activeTask?.progress?.phase, activeTask?.progress?.done, activeTask?.progress?.total, activeTask?.id,
      rows.map(row => [row.serial, row.label, row.portAlias, row.portPath, row.slot, row.live, row.network, row.controllerKey, row.suspended, currentTarget(row)])]);
  }

  function action(row: BoundBoard) {
    if (activeSerial === row.serial) {
      const phase = activeTask && phaseLabel(activeTask.progress?.phase);
      const done = activeTask?.progress?.done, total = activeTask?.progress?.total;
      const counted = typeof done === 'number' && typeof total === 'number' && total > 0
        ? ' · ' + done + '/' + total : '';
      return h('span', {role:'status'}, tr(phase || '正在进入下载模式…') + counted);
    }
    if (row.suspended) return tr('换板待确认');
    if (currentTarget(row)) return h('button', {type:'button', disabled:true}, tr('当前目标'));
    if (!row.live && row.network) return [
      h('button', {type:'button', disabled:true}, tr('进入下载')),
      h('small', null, tr('此页面不支持仅通过网络槽位进入下载。请接上日志串口。')),
      options.openWiring && h('button', {type:'button', disabled:!!activeSerial || degraded || loading, onClick:() => {
        if (available() && !loading && !degraded && !activeSerial && rows.includes(row) && row.network) options.openWiring?.(row.network);
      }}, tr('打开管理接线查看批量识别'))];
    if (!row.live && !usbOnlySupported) return tr('当前工位后端不支持只有 USB 的下载');
    return h('button', {type:'button', disabled:!!activeSerial || loading || degraded,
      onClick:() => { void choose(row); }}, tr('进入下载'));
  }

  async function checkSerialBinding(row: BoundBoard, navigate: boolean) {
    const mine = generation;
    const reason = lastError;
    lastError = '';
    missingPort = undefined;
    loading = true;
    paint();
    const wiring = await options.request<WiringReply>('/api/control-slots', {action:'list'}).catch(() => null);
    if (generation !== mine || !available()) return;
    loading = false;
    const matches = wiring?.serial_bindings?.filter(item => item.serial === row.serial) || [];
    const fresh = matches[0];
    if (matches.length !== 1 || !row.controllerKey || fresh.controller_key !== row.controllerKey
        || fresh.slot !== row.slot || fresh.suspended_on || !rows.includes(row)) {
      rows = [];
      loadError = tr('无法确认原接线。请刷新列表，重新选择控制器和槽位。');
      options.status(loadError, true);
    } else if (navigate) {
      options.openPendingPorts?.('SN ' + row.serial + ' · ESPHome ' + row.controllerKey + ' · ' + tr('槽位')
        + ' ' + row.slot + ' · ' + tr('请选择这块板的待识别串口，再点击“绑定控制槽位”。'));
    } else {
      missingPort = row;
      lastError = reason;
      options.status(lastError, true);
    }
    paint();
  }

  function pendingEntry(row: BoundBoard) {
    return h('button', {type:'button', onClick:() => {
      if (missingPort !== row || !available() || degraded || !rows.includes(row)) return;
      void checkSerialBinding(row, true);
    }}, tr('查看待识别串口'));
  }

  function paint() {
    if (host.hidden) return;
    const next = signature();
    if (next === painted) return;
    painted = next;
    const table = rows.length ? h('table', {class:'fl-image-table fl-bound-table'},
      h('tr', null, h('th', null, tr('接口')), h('th', null, tr('控制槽位')), h('th', null, tr('序列号')),
        h('th', null, tr('串口')), h('th', null, tr('操作'))),
      rows.map(row => h('tr', {key:row.serial, 'data-serial':row.serial},
        h('td', null, h('span', null, row.portAlias || tr('未编号接口')),
          row.portPath ? h('small', {'data-i18n-ignore':''}, row.portPath) : null),
        h('td', null, row.network ? 'Home Assistant ' : 'ESPHome ',
          row.slot === null ? tr('槽位未编号') : tr('槽位') + ' ' + row.slot,
          h('small', {'data-i18n-ignore':''}, row.network
            ? [row.network.origin, row.network.key].filter(Boolean).join(' · ') : row.controllerKey)),
        h('td', null, h('strong', {'data-i18n-ignore':''}, row.serial), row.label ? h('small', null, row.label) : null),
        h('td', null, row.live ? tr('串口在线') : tr('只有 USB')),
        h('td', null, action(row))))) : null;
    render(h('div', null,
      h('div', {class:'fl-board-heading fl-bound-heading'},
        h('h3', {id:'fl-bound-boards-title'}, tr('已绑定的板卡')),
        slotControl && options.openWiring && h('button', {type:'button', class:'fl-slot-control', disabled:loading || degraded || !!activeSerial,
          onClick:() => {
            if (available() && !loading && !degraded && slotControl && !activeSerial) options.openWiring?.({controlOnly:true});
          }}, tr('按槽位复位或进入下载模式')),
        h('button', {type:'button', disabled:loading || !!activeSerial, onClick:() => { void load(true); }},
          tr('刷新列表'))),
      h('p', {class:'fl-hint'},
        tr('按串口接口顺序排列。串口在线的板打开现有刷机工作区；只有 USB 的板由槽位控制器进入下载模式，失败后不会自动重试。')),
      loadError ? h('p', {class:'fl-hint', role:'status'}, loadError)
        : degraded ? h('p', {class:'fl-hint', role:'status'}, tr('注册库响应慢，暂时无法写入，请等待恢复'))
        : !loaded ? h('p', {class:'fl-hint', role:'status'}, tr('正在读取已绑定的板卡…'))
          : !rows.length ? h('p', {class:'fl-hint', role:'status'}, tr('还没有已绑定的板卡。请在“管理接线”中绑定控制槽位。未绑定的板卡仍可从设备列表打开。')) : null,
      table,
      h('p', {class:'fl-hint', role:'status', 'aria-live':'polite'}, message(),
        missingPort && options.openPendingPorts ? pendingEntry(missingPort) : null)
    ), host);
  }

  function available(includeBusy = false) {
    return options.isOwner() && !options.degraded?.() && options.dialogOpen()
      && (options.entryOpen(includeBusy) || !!adopting && options.currentTarget()?.target_id === adopting.target_id);
  }

  async function load(force = false, consoleSerial = '') {
    if (!available() || !force && (loading || loaded)) return;
    const mine = ++generation;
    if (missingPort) { lastError = ''; options.status(''); }
    missingPort = undefined;
    loading = true;
    loadError = '';
    rows = [];
    paint();
    const [devices, wiring, features] = await Promise.allSettled([
      options.request<DevicesReply>('/api/devices'),
      options.request<WiringReply>('/api/control-slots', {action:'list'}),
      options.request<CapabilityReply>('/api/capabilities'),
    ]);
    if (mine !== generation || !available(!consoleSerial)) return;
    loading = false;
    loaded = true;
    usbOnlySupported = features.status === 'fulfilled' && features.value.features?.usb_only_download === true;
    slotControl = wiring.status === 'fulfilled' && wiring.value.serial_slot_control === true && devices.status === 'fulfilled';
    const errors = [];
    if (devices.status === 'rejected') errors.push(tr('读取设备列表失败：') + errorText(devices.reason));
    if (wiring.status === 'rejected') errors.push(tr('读取槽位绑定失败：') + errorText(wiring.reason));
    loadError = errors.join(' · ');
    if (devices.status === 'fulfilled') {
      const list = devices.value.devices || [];
      degraded = !!devices.value.registry_degraded || list.some(row => row.registry_degraded)
        || degraded && !list.length && devices.value.registry_degraded == null;
      if (wiring.status === 'fulfilled') rows = mergeBoundBoards(list, wiring.value);
      if (consoleSerial && !degraded) {
        // A failed wiring read must not block a newly opened console. Never
        // use this fallback to populate the list or start a USB action.
        const device = wiring.status === 'fulfilled'
          ? rows.find(row => row.serial === consoleSerial && !row.suspended)?.device
          : list.find(item => item.serial === consoleSerial && !item.controller && live(item));
        const board = boardOf(device);
        if (board && !currentTarget({serial:consoleSerial, device})) { void options.openBoard(board); return; }
        lastNotice = tr('服务端报告这块板的串口已上线，但列表里仍没有打开的串口。请刷新列表后再试。');
      }
    }
    paint();
  }

  // An immediate USB discovery opens the same home entry. Let it claim the
  // workspace first so the two entries do not both start reading the station.
  function scheduleLoad() {
    if (scheduled || loaded || loading || wiringChanged) return;
    scheduled = true;
    Promise.resolve().then(() => {
      scheduled = false;
      if (host.hidden || wiringChanged) return;
      paint();
      void load();
    });
  }

  function reset() {
    generation++;
    adopting = missingPort = undefined;
    shown = loading = slotControl = false;
    // Visibility never cancels a hardware operation already sent.
    lastError = lastNotice = lastTask = painted = '';
    if (!options.isOwner()) receipt.hidden = true;
    host.hidden = true;
  }

  function sync() {
    if (!available()) {
      // A USB probe can briefly hide this same home panel. Keep its initial
      // read or idle rows, never a pending action, across that busy interval.
      if (shown && !activeSerial && (!loaded || !loading) && available(true)) {
        host.hidden = true;
        return;
      }
      return reset();
    }
    // Each return to the home entry reads the current station state again.
    if (!shown) { shown = true; loaded = false; loadError = ''; rows = []; }
    host.hidden = !options.entryOpen();
    paint();
    scheduleLoad();
  }

  async function choose(row: BoundBoard) {
    if (!available() || activeSerial || loading || degraded || !rows.includes(row)
        || row.suspended || currentTarget(row) || !row.live && row.network) return;
    if (row.live) {
      const board = boardOf(row.device);
      if (!board) { lastError = tr('这块板没有当前串口连接，请刷新列表后重试。'); paint(); return; }
      await options.openBoard(board);
      return;
    }
    if (!usbOnlySupported) {
      lastError = tr('当前工位后端不支持只有 USB 的下载');
      paint();
      return;
    }
    await start(row);
  }

  async function start(row: BoundBoard) {
    const mine = ++generation;
    const requestId = options.requestId();
    const original = options.currentTarget();
    const current = () => mine === generation && available() && options.currentTarget() === original;
    missingPort = undefined;
    activeSerial = row.serial;
    activeTask = null;
    lastError = '';
    lastNotice = '';
    lastTask = '';
    paint();
    function report(text: string, task?: USBOnlyTask | null) {
      receipt.hidden = !options.isOwner();
      receipt.textContent = 'SN ' + row.serial + ' · ' + tr('请求编号') + ' ' + requestId
        + (task?.id ? ' · ' + tr('任务') + ' ' + task.id : '') + ' · ' + text;
    }
    report(tr('正在进入下载模式…'));
    const outcome: USBOnlyRun = await runUSBOnlyDownload(row.serial, {
      request: options.request,
      requestId,
      watching:options.isOwner,
      clientId: options.clientId,
      current,
      progress(value) {
        activeTask = value;
        report(tr(phaseLabel(value.progress?.phase) || '正在进入下载模式…'), value);
        paint();
      },
      watch: options.watch,
      // Selecting this result temporarily makes the workspace busy while
      // it reads task history. Retain this run until adoption finishes.
      select(target, capabilities) {
        adopting = target;
        return options.select(target, capabilities, () => mine === generation && available());
      },
    });
    const stale = mine !== generation || !available() || (adopting
      ? options.currentTarget()?.target_id !== adopting.target_id : !current());
    adopting = undefined;
    activeSerial = '';
    activeTask = null;
    if (wiringChanged) {
      wiringChanged = false;
      // Keep the receipt, but never adopt a target or reuse rows from the
      // previous wiring. Coalesce all changes during this run into one read.
      if (outcome.task || outcome.error) report(tr(outcome.error || '下载任务已结束，请查看原任务。'), outcome.task);
      else receipt.hidden = true;
      if (!host.hidden && available()) await load(true);
      else reset();
      return;
    }
    if (stale || outcome.mode === 'observed') {
      if (outcome.task || outcome.unknown) report(tr(outcome.error || '下载任务已结束，请查看原任务。'), outcome.task);
      else receipt.hidden = true;
      paint();
      return;
    }
    if (outcome.unknown) report(tr(outcome.error || '控制请求结果未确认，请先查看原任务。'), outcome.task);
    else receipt.hidden = true;
    if (outcome.mode === 'console') {
      await load(true, row.serial);
      return;
    }
    if (outcome.mode === 'failed') {
      lastError = tr(outcome.error || '下载任务失败');
      if (outcome.code === 'usb-download-no-known-port' && !outcome.task) {
        await checkSerialBinding(row, false);
        return;
      }
      lastTask = typeof outcome.task?.id === 'string' ? outcome.task.id : '';
      options.status(lastError + taskSuffix(), true);
      paint();
      return;
    }
    lastNotice = tr('已进入下载模式，已核对板卡序列号，可以选择镜像继续刷机。');
    options.status(lastNotice);
    paint();
  }

  host.hidden = true;
  return {sync, reset, active:() => !!activeSerial, refresh() {
    if (activeSerial) {
      wiringChanged = true;
      generation++;
      return;
    }
    if (!host.hidden) void load(true);
    else if (shown) reset();
  }};
}
