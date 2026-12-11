/* Bound boards of this station, ordered by serial-port interface.
 *
 * Every row is a board the station already knows by serial. A row with a live
 * console opens the existing flash workspace and its controlled download; a
 * row with only USB is reset through /api/usb-download-resolve and waits for
 * the Go owner to publish the flashing target. USB-only is offered only when
 * the collector advertises the capability and the caller is the owner.
 */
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
}
interface DevicesReply {devices?: DeviceRow[]}
interface SerialBinding {serial?: string; slot?: number; controller_key?: string}
interface WiringReply {serial_bindings?: SerialBinding[]}
interface CapabilityReply {features?: {usb_only_download?: boolean}}

export interface BoundBoard {
  serial: string;
  label?: string;
  portAlias: string;
  portPath: string;
  slot: number | null;
  live: boolean;
  device?: DeviceRow;
}

const errorText = (error: unknown) =>
  error && typeof error === 'object' && 'message' in error ? String(error.message) : String(error);

function deviceRank(device: DeviceRow) {
  return (device.alive === true ? 4 : 0) + (device.present !== false ? 2 : 0)
    + (device.by_path || device.last_path ? 1 : 0);
}

/** One row per bound serial, with the live attachment preferred over history. */
export function mergeBoundBoards(devices: readonly DeviceRow[], bindings: readonly SerialBinding[]): BoundBoard[] {
  const bySerial = new Map<string, DeviceRow>();
  for (const device of devices) {
    const serial = typeof device.serial === 'string' ? device.serial.trim() : '';
    if (!serial || device.controller) continue;
    const known = bySerial.get(serial);
    if (!known || deviceRank(device) > deviceRank(known)) bySerial.set(serial, device);
  }
  const slots = new Map<string, number>();
  for (const binding of bindings) {
    if (typeof binding.serial === 'string' && binding.serial && typeof binding.slot === 'number')
      slots.set(binding.serial, binding.slot);
  }
  const rows: BoundBoard[] = [];
  for (const serial of new Set([...bySerial.keys(), ...slots.keys()])) {
    const device = bySerial.get(serial);
    const portPath = device?.by_path || device?.last_path || '';
    const slot = slots.get(serial);
    rows.push({serial, label: device?.label, portAlias: device?.port_alias || '', portPath,
      slot: typeof slot === 'number' ? slot : null,
      live: !!(device && device.alive === true && device.present !== false && device.connection_id),
      device});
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
  /** The workspace is open at its free home entry, with no board or task selected. */
  entryOpen(): boolean;
  dialogOpen(): boolean;
  status(message: string, error?: boolean): void;
  openBoard(board: FlashBoard): Promise<unknown>;
  select(target: FlashBoard, capabilities: FlashCapabilities): Promise<unknown>;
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
  let usbOnlySupported: boolean | null = null;
  let activeSerial = '', activeTask: USBOnlyTask | null = null;
  let lastError = '', lastNotice = '', lastTask = '';
  let generation = 0, painted = '', scheduled = false, shown = false;

  function boardOf(row: BoundBoard): FlashBoard | null {
    if (!row.live || !row.device?.key) return null;
    return {key: row.device.key, serial: row.serial, label: row.label,
      connection_id: row.device.connection_id};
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

  function signature() {
    return JSON.stringify([loaded, loading, loadError, usbOnlySupported, activeSerial, lastError, lastNotice, lastTask,
      activeTask?.progress?.phase, activeTask?.progress?.done, activeTask?.progress?.total, activeTask?.id,
      rows.map(row => [row.serial, row.label, row.portAlias, row.portPath, row.slot, row.live])]);
  }

  function action(row: BoundBoard) {
    if (activeSerial === row.serial) {
      const phase = activeTask && phaseLabel(activeTask.progress?.phase);
      const done = activeTask?.progress?.done, total = activeTask?.progress?.total;
      const counted = typeof done === 'number' && typeof total === 'number' && total > 0
        ? ' · ' + done + '/' + total : '';
      return h('span', {role:'status'}, tr(phase || '正在进入下载模式…') + counted);
    }
    const busy = !!activeSerial || loading;
    if (row.live) return h('button', {type:'button', disabled:busy, onClick:() => { void choose(row); }},
      tr('进入下载'));
    if (usbOnlySupported === false) return h('span', null, tr('当前工位后端不支持只有 USB 的下载'));
    return h('button', {type:'button', disabled:busy, onClick:() => { void choose(row); }}, tr('进入下载'));
  }

  function paint() {
    if (host.hidden) return;
    const next = signature();
    if (next === painted) return;
    painted = next;
    const table = rows.length ? h('table', {class:'fl-image-table fl-bound-table'},
      h('tr', null, h('th', null, tr('接口')), h('th', null, tr('ESPHome 槽位')), h('th', null, tr('序列号')),
        h('th', null, tr('串口')), h('th', null, tr('操作'))),
      rows.map(row => h('tr', {key:row.serial, 'data-serial':row.serial},
        h('td', null, h('span', null, row.portAlias || tr('未编号接口')),
          row.portPath ? h('small', {'data-i18n-ignore':''}, row.portPath) : null),
        h('td', null, row.slot === null ? tr('未绑定') : tr('槽位') + ' ' + row.slot),
        h('td', null, h('strong', {'data-i18n-ignore':''}, row.serial), row.label ? h('small', null, row.label) : null),
        h('td', null, row.live ? tr('串口在线') : tr('只有 USB')),
        h('td', null, action(row))))) : null;
    render(h('div', null,
      h('div', {class:'fl-board-heading'},
        h('h3', {id:'fl-bound-boards-title'}, tr('已绑定的板卡')),
        h('button', {type:'button', disabled:loading || !!activeSerial, onClick:() => { void load(true); }},
          tr('刷新列表'))),
      h('p', {class:'fl-hint'},
        tr('按串口接口顺序排列。串口在线的板打开现有刷机工作区；只有 USB 的板由槽位控制器进入下载模式，失败后不会自动重试。')),
      loadError ? h('p', {class:'fl-hint', role:'status'}, tr('读取已绑定的板卡失败：') + loadError)
        : !loaded ? h('p', {class:'fl-hint', role:'status'}, tr('正在读取已绑定的板卡…'))
          : !rows.length ? h('p', {class:'fl-hint', role:'status'}, tr('还没有已绑定的板卡。请先识别板卡并保存槽位。')) : null,
      table,
      h('p', {class:'fl-hint', role:'status', 'aria-live':'polite'}, message())
    ), host);
  }

  async function load(force = false) {
    if (loading || !force && (loaded || loadError)) return;
    loading = true;
    loadError = '';
    paint();
    try {
      // A slot list is optional detail: a refused or unavailable wiring view
      // must not hide boards the device list already returned.
      const [devices, wiring, features] = await Promise.all([
        options.request<DevicesReply>('/api/devices'),
        options.request<WiringReply>('/api/control-slots', {action:'list'}).catch(() => null),
        options.request<CapabilityReply>('/api/capabilities').catch(() => null),
      ]);
      rows = mergeBoundBoards(devices.devices || [], wiring?.serial_bindings || []);
      if (features) usbOnlySupported = features.features?.usb_only_download === true;
      loaded = true;
    } catch (error) {
      loadError = errorText(error);
    } finally {
      loading = false;
      paint();
    }
  }

  // An immediate USB discovery opens the same home entry. Let it claim the
  // workspace first so the two entries do not both start reading the station.
  function scheduleLoad() {
    if (scheduled) return;
    scheduled = true;
    Promise.resolve().then(() => {
      scheduled = false;
      if (!options.isOwner() || !options.entryOpen() || host.hidden) return;
      paint();
      void load();
    });
  }

  function sync() {
    const visible = options.isOwner() && options.entryOpen();
    if (!visible) { shown = false; host.hidden = true; painted = ''; return; }
    // Each return to the home entry reads the current station state again.
    if (!shown) { shown = true; loaded = false; loadError = ''; }
    host.hidden = false;
    paint();
    scheduleLoad();
  }

  async function choose(row: BoundBoard) {
    if (activeSerial) return;
    if (row.live) {
      const board = boardOf(row);
      if (!board) { lastError = tr('这块板没有当前串口连接，请刷新列表后重试。'); paint(); return; }
      await options.openBoard(board);
      return;
    }
    if (usbOnlySupported === false) {
      lastError = tr('当前工位后端不支持只有 USB 的下载');
      paint();
      return;
    }
    await start(row);
  }

  async function start(row: BoundBoard) {
    const mine = ++generation;
    const current = () => mine === generation && options.dialogOpen();
    activeSerial = row.serial;
    activeTask = null;
    lastError = '';
    lastNotice = '';
    lastTask = '';
    paint();
    options.status(tr('正在让') + ' SN ' + row.serial + ' ' + tr('进入下载模式…'));
    const outcome: USBOnlyRun = await runUSBOnlyDownload(row.serial, {
      request: options.request,
      requestId: options.requestId,
      clientId: options.clientId,
      current,
      progress(value) { if (current()) { activeTask = value; paint(); } },
      watch: options.watch,
      select: options.select,
    });
    if (mine !== generation) return;
    activeSerial = '';
    activeTask = null;
    if (outcome.mode === 'aborted') { paint(); return; }
    if (outcome.mode === 'console') {
      // The console came online after the list was read: keep the stronger flow.
      lastNotice = tr('这块板的串口已上线，已切换为现有受控下载。');
      // The row was painted from an older device list, so its live flag alone
      // cannot open the board. Read the station again and open the board only
      // when the fresh list proves an open serial connection.
      loaded = false;
      paint();
      await load(true);
      if (mine !== generation) return;
      const fresh = rows.find(item => item.serial === row.serial);
      const board = fresh ? boardOf(fresh) : null;
      if (board) { void options.openBoard(board); return; }
      lastNotice = tr('服务端报告这块板的串口已上线，但列表里仍没有打开的串口。请刷新列表后再试。');
      paint();
      return;
    }
    if (outcome.mode === 'failed') {
      lastError = outcome.error || tr('下载任务失败');
      lastTask = typeof outcome.task?.id === 'string' ? outcome.task.id : '';
      options.status(lastError + taskSuffix(), true);
      paint();
      return;
    }
    lastNotice = tr('已进入下载模式，已核对板卡序列号，可以选择镜像继续刷机。');
    options.status(lastNotice);
    loaded = false;
    paint();
  }

  host.hidden = true;
  return {sync, refresh: () => load(true)};
}
