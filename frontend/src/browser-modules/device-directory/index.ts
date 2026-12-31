import {boardAvailability} from './availability';
import type {DeviceInfo} from '../board-links/model';
import {linkedArchive} from '../archives/model';
import type {Board, BrowserFetch, ById, DeviceReply, Overview, PortAliases, SerialWarning, TerminalView} from './model';
import {cardContent, cardTelemetry, mountDirectory, type DirectoryRow, type EmptyPortRow} from './card';
import {loadStatusFilter, mountConnection, mountOverview, saveStatusFilter} from './overview';
import {mountUsageHistory} from './usage-history';
import {mountOrder} from './order';
import {comparePorts, createDirectoryOrder, portOf} from './directory-order';
import {bindDeviceShortcuts} from './shortcuts';
import {SerialWarningContent} from './serial-warning';
import {previousBoard, reconnection, shortGap} from './serial-conflict';

interface Options {
  byId: ById;
  fetch: BrowserFetch;
  age(timestamp: number | undefined): string;
  open(key: string, followLink?: boolean): void;
  getView(): TerminalView | null;
  isCurrent(view: TerminalView | null): boolean;
  followArchive?(view: TerminalView | null, board: Board): void;
  updateBoardHeading?(view: TerminalView, board?: Board): void;
  updateInputOwner?(view: TerminalView, owner: TerminalInputLease | null | undefined, transition: boolean): void;
  renderInfo(info: DeviceInfo | undefined, board: Board | undefined): void;
  showUsage?(key: string): void;
  updateUsageHistory?(board: Board | undefined): void;
  devicesChanged?(boards: Board[], serverTime?: number, warnings?: SerialWarning[], channelsEnabled?: boolean): void;
  devicesUnavailable?(): void;
  loadSessions(): void;
  loadActivity(): void;
}

interface RowView {
  node: HTMLDivElement | null;
  connection?: string;
  identity?: string;
  props?: DirectoryRow;
  ref(card: HTMLDivElement | null): void;
  showUsage(event: MouseEvent): void;
  openArchive(event: MouseEvent): void;
}
interface AliasReply {ports: PortAliases; revision: string; guarded?: boolean; error?: string}
interface WiringCheck {pending?: boolean; error?: string}
type Jump = (direction: number, position: number | null) => void;

function create(options: Options) {
  const {byId: $, fetch, age: ago} = options;
  const translate = window.DeckLabI18n?.translate ?? ((value: string) => value);
  const warningPanel = $('serial-warning') as HTMLDetailsElement | null;
  if (warningPanel) warningPanel.textContent = '';
  let selKey: string | null = null;
  let lastDevices: Board[] = [], lastInfoIdentity = '', registryDegraded = false;
  let ownershipRevision = 0, pollSeq = 0, applied = 0, failed = 0, polling = 0, requestedDevice = '';
  let visibleOrder: string[] = [], directoryOrder: string[] = [];
  let visibleDevices = new Map<string, Board>();
  let rowViews = new Map<string, RowView>(), emptyMessage = '', flashingEnabled = false;
  // Port aliases are owner-only. Other viewers see only aliases carried by the
  // device rows their grant already exposes.
  let ownerAliases: PortAliases = {};
  let aliasRevision = '', aliasSeq = 0, aliasSaving = false;
  let portAliases: PortAliases = {}, aliasesReadable = false, aliasesCheckedAt = -Infinity, aliasesLoading = false;
  let emptyPorts: EmptyPortRow[] = [];
  const order = createDirectoryOrder(() => window.localStorage);
  const {orderId} = order;
  const wiringExpanded = new Set<string>(), wiringChecks = new Map<string | undefined, WiringCheck>();
  const renderConnection = mountConnection($('b-system-diagnostics'));
  const renderUsageHistory = mountUsageHistory($('d-usage-history'), fetch);
  const grid = $('grid'), renderDirectory = mountDirectory(grid);
  const reorder = mountOrder(grid, {
    order: () => visibleOrder,
    card: cardAt,
    paint: paintDirectory,
    commit: applyVisibleOrder,
    refresh(id) {
      renderDevices(lastDevices);
      if (id) focusOrder(id);
    },
  });

  function readDeviceLink() {
    try {
      const match = /^#device=([^&]*)/.exec(window.location?.hash || '');
      requestedDevice = match ? decodeURIComponent(match[1]) : '';
    } catch { requestedDevice = ''; }
  }

  function openLinkedDevice() {
    if (!requestedDevice) return false;
    const matches = lastDevices.filter(item => item.serial === requestedDevice);
    let board = matches.length === 1 ? matches[0] : lastDevices.find(item => item.key === requestedDevice);
    // A board label can equal a former interface key. A pinned capture must
    // never fall back to that board's same-day file or open its live terminal.
    const params = new URLSearchParams(window.location.hash.slice(1));
    if (params.has('connection') && params.has('log')) {
      const ports = lastDevices.filter(item => item.archive_keys?.includes(requestedDevice));
      if (ports.length > 1) return false;
      board = ports[0] || board;
      if (!board || !linkedArchive(board)) return false;
    }
    if (!board || order.keyCount(board.key) !== 1) return false;
    options.open(board.key, true);
    return true;
  }

  readDeviceLink();
  window.addEventListener?.('hashchange', () => {
    readDeviceLink();
    openLinkedDevice();
  });
  let searchText = '', statusFilter = loadStatusFilter();
  const renderOverview = mountOverview($, changes => {
    if (changes.query !== undefined) searchText = changes.query;
    if (changes.filter !== undefined) {
      statusFilter = changes.filter;
      saveStatusFilter(statusFilter);
    }
    if (changes.sort !== undefined) {
      order.setMode(changes.sort);
      if (changes.sort === 'port') loadPortAliases();
    }
    renderDevices(lastDevices);
  }, () => numberPorts());

  // Number only ports explicitly marked addressable for this connection.
  function numberablePort(device: Board): device is Board & {by_path: string; connection_id: string} {
    return !!device.by_path && !!device.connection_id && device.port_addressable === true;
  }

  function updateOverview(list: Board[], numberable?: boolean) {
    const view: Overview = {query: searchText, filter: statusFilter, sort: order.mode,
      online: 0, offline: 0, pending: 0};
    for (const device of list) {
      if (device.serial || device.controller) {
        if (reachable(device)) view.online++;
        else view.offline++;
      }
      if (device.state === 'pending') view.pending++;
    }
    // Numbering acts on the rows the filters leave visible, so the button must
    // follow that same set instead of the whole inventory.
    view.canNumber = !!aliasRevision && !registryDegraded && !aliasSaving && order.mode === 'port'
      && (numberable ?? list.some(numberablePort));
    renderOverview(view);
  }

  updateOverview([]);

  function cardAt(id: string) { return rowViews.get(id)?.node ?? undefined; }

  function paintDirectory() {
    const rows: (DirectoryRow | EmptyPortRow)[] = [];
    // Empty ports keep their physical position, but cannot be dragged.
    const empties = reorder.dragging() || order.mode !== 'port' ? [] : emptyPorts;
    let next = 0;
    for (const id of reorder.order()) {
      const row = rowViews.get(id)?.props;
      if (!row) continue;
      if (next < empties.length) {
        const device = visibleDevices.get(id);
        const port = device ? portOf(device) : '';
        while (next < empties.length && comparePorts(empties[next].port, port, portAliases) < 0) rows.push(empties[next++]);
      }
      rows.push(row);
    }
    rows.push(...empties.slice(next));
    renderDirectory(rows, emptyMessage, selKey, reorder.dragging());
  }

  function composePortAliases(list: Board[]): PortAliases {
    if (aliasesReadable) return ownerAliases;
    const found: Record<string, string> = Object.create(null);
    for (const device of list) {
      const port = portOf(device);
      if (port && device.port_alias) found[port] = device.port_alias;
    }
    return found;
  }

  function loadPortAliases(force = false) {
    // A refused read (non-owner viewer) is retried at the same pace as a refresh.
    if (aliasSaving || !force && (aliasesLoading || Date.now() - aliasesCheckedAt < 30000)) return;
    const seq = ++aliasSeq;
    aliasesLoading = true;
    aliasesCheckedAt = Date.now();
    void fetch('/api/port-aliases', {cache: 'no-store'}).then(async response => {
      const reply: AliasReply = await response.json();
      if (seq !== aliasSeq) return;
      if (!response.ok || !reply.ports || typeof reply.ports !== 'object') throw new Error('port aliases unavailable');
      acceptPortAliases(reply);
    }).catch(() => {
      if (seq !== aliasSeq) return;
      aliasRevision = '';
      aliasesReadable = false;
      ownerAliases = {};
      // A scoped viewer still gets row-level aliases from the device list.
      renderDevices(lastDevices);
      redrawSelectedInfo();
    }).finally(() => { if (seq === aliasSeq) aliasesLoading = false; });
  }

  function acceptPortAliases({ports, revision, guarded}: AliasReply) {
    aliasRevision = guarded === true && typeof revision === 'string' ? revision : '';
    const accepted: Record<string, string> = Object.create(null);
    for (const [port, alias] of Object.entries(ports)) if (typeof alias === 'string' && alias) accepted[port] = alias;
    ownerAliases = accepted;
    portAliases = ownerAliases;
    aliasesReadable = true;
    aliasesCheckedAt = Date.now();
    renderDevices(lastDevices);
    redrawSelectedInfo();
  }

  function redrawSelectedInfo() {
    const selected = lastDevices.find(row => row.key === selKey);
    if (!selected) return;
    lastInfoIdentity = infoFingerprint(selected);
    options.renderInfo(selected.info, selected);
  }

  async function saveAliases(revision: string, change: object) {
    if (aliasSaving || registryDegraded || !revision || revision !== aliasRevision) throw new Error('请刷新接口别名后重试');
    ++aliasSeq; // Ignore a poll that read the file before this write.
    aliasesLoading = false;
    aliasSaving = true;
    try {
      const response = await fetch('/api/port-aliases', {method: 'POST', cache: 'no-store',
        headers: {'Content-Type': 'application/json'}, body: JSON.stringify({...change, revision})});
      const reply: AliasReply = await response.json();
      if (!response.ok || !reply.ports) throw new Error(reply.error || '接口别名保存失败');
      aliasSaving = false;
      acceptPortAliases(reply);
    } catch (error) {
      aliasSaving = false;
      loadPortAliases(true);
      throw error;
    }
  }

  function aliasFailure(error: unknown) {
    window.alert(error instanceof Error ? error.message : String(error));
  }

  function numberPorts() {
    const revision = aliasRevision;
    if (!revision || registryDegraded || aliasSaving || order.mode !== 'port') return;
    const selected = new Map<string, string>();
    for (const id of visibleOrder) {
      const device = visibleDevices.get(id);
      if (device && numberablePort(device)) selected.set(device.by_path, device.connection_id);
    }
    if (!selected.size) return;
    // Hidden and pending attachments still occupy their ports.
    const occupied = new Set(lastDevices.map(device => device.by_path));
    const history = new Set(lastDevices.filter(device => !device.by_path).map(device => device.last_path));
    const remove = Object.keys(ownerAliases).filter(port => !occupied.has(port) && history.has(port));
    const lines = ['将当前列表接线的 ' + selected.size + ' 个接口编号为 0–' + (selected.size - 1) + '？'];
    if (remove.length) {
      lines.push('同时移除以下历史接口别名');
      for (const port of remove) lines.push('「' + ownerAliases[port] + '」 · ' + port);
    }
    if (!window.confirm(lines.join('\n'))) return;
    void saveAliases(revision, {action: 'number', ports: [...selected.keys()],
      connection_ids: [...selected.values()], remove_ports: remove}).catch(aliasFailure);
  }

  function focusOrder(id: string) { cardAt(id)?.focus(); }

  function applyVisibleOrder(next: readonly string[], id: string) {
    order.moveVisible(next, visibleOrder, directoryOrder);
    renderDevices(lastDevices);
    focusOrder(id);
  }

  function describeWiring(device: Board | null | undefined) {
    const rows = device?.usb_wiring;
    if (!device || (!rows?.serial && !rows?.adb && !rows?.flash)) return;
    const id = orderId(device), {serial, connection_id: connection} = device;
    loadPortAliases();
    const port = device.by_path, revision = aliasRevision;
    // Replacing a cable must also discard the previous attachment's draft.
    return {id: JSON.stringify([id, connection]), rows, expanded: wiringExpanded.has(id), translate,
      portAlias: revision && !registryDegraded && port && connection && rows.serial ? {port, value: portAliases[port] || '',
        save: (alias: string) => saveAliases(revision, {port, alias, connection_id: connection})} : undefined,
      setExpanded(open: boolean) { if (open) wiringExpanded.add(id); else wiringExpanded.delete(id); },
      check: wiringChecks.get(connection),
      verify: rows.adb && serial && connection ? () => checkAdbWiring(device.key, serial, connection) : undefined,
    };
  }

  function checkAdbWiring(key: string, serial: string, connection: string) {
    if (wiringChecks.get(connection)?.pending) return;
    function redraw() {
      const selected = lastDevices.find(row => row.key === selKey && row.connection_id === connection);
      if (selected) options.renderInfo(selected.info, selected);
    }
    wiringChecks.set(connection, {pending: true});
    redraw();
    void fetch('/api/hardware?key=' + encodeURIComponent(key) + '&serial=' + encodeURIComponent(serial)
      + '&connection_id=' + encodeURIComponent(connection) + '&adb_binding=1', {cache: 'no-store'})
      .then(async response => {
        const data: {error?: string; adb_binding?: {connection_id: string}} = await response.json();
        if (!response.ok || data.adb_binding?.connection_id !== connection) {
          throw new Error(data.error || '未能核实 ADB');
        }
        wiringChecks.delete(connection);
        redraw();
        pollDevices();
      }).catch((error: unknown) => {
        if (!lastDevices.some(row => row.connection_id === connection && row.serial === serial)) return;
        wiringChecks.set(connection, {error: error instanceof Error ? error.message : String(error)});
        redraw();
      });
  }

  function reachable(device: Board) { return !!(device.alive || device.management?.reachable); }

  function currentCardBoard(element: HTMLElement) {
    // A held pointer can defer rendering while the current snapshot changes.
    const id = element.dataset.orderId || '', view = rowViews.get(id);
    if (view?.node !== element) return;
    const current = lastDevices.find(board => orderId(board) === id);
    if (!current || order.keyCount(current.key) > 1) return;
    if (!current.serial && current.connection_id !== view.connection) return;
    return current;
  }

  function bindCard(element: HTMLDivElement, id: string) {
    element.addEventListener('click', event => {
      if (reorder.ignoreClick(event)) return;
      const selection = window.getSelection?.(), target = event.target as Element | null;
      if (event.detail && target?.closest?.('.device-output-line') && selection && !selection.isCollapsed &&
          element.contains(selection.anchorNode)) return;
      const board = currentCardBoard(element);
      if (board) options.open(board.key);
    });
    element.addEventListener('keydown', event => {
      if (reorder.pressed() || (event.target && event.target !== element)) return;
      if (reorder.handleKey(event, id)) return;
      if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); element.click(); }
    });
    reorder.bind(element);
  }

  // Group a plain history row visually only. Keep its own key, filters,
  // terminal and log access independent from the pending attachment.
  function previousArchive(board: Board) {
    const prior = previousBoard(board);
    if (!prior || !board.by_path || order.primaryCount('board:' + prior.serial) !== 1 || order.keyCount(board.key) !== 1) return;
    return lastDevices.find(row => row.serial === prior.serial && row.last_path === board.by_path
      && row.state === 'offline' && !row.alive && !row.controller && !row.management && !row.management_observation
      && !row.flash_connected && !row.busy && !row.identity_error && order.keyCount(row.key) === 1);
  }

  function replacement(view: TerminalView) {
    if (!view.serial && !(view.connectionId && view.byPath)) return;
    // The collector already restored this board. Keep the old terminal
    // pinned until the user opens a fresh view for the new connection.
    if (view.serial && view.connectionId && view.byPath && order.primaryCount('board:' + view.serial) === 1
        && order.keyCount(view.key) === 1) {
      const live = lastDevices.find(row => row.key === view.key && row.serial === view.serial && row.by_path === view.byPath);
      if (live?.alive && live.state === 'online' && live.connection_id && live.connection_id !== view.connectionId
          && !live.registry_degraded && !live.identity_error && !live.serial_conflict && !live.controller) {
        const event = live.capture_events?.find(e => e.event === 'serial-capture-started' && e.connection_id === live.connection_id);
        if (shortGap(event?.reconnect_ms)) {
          return {key:live.key, connection:live.connection_id, ms:event.reconnect_ms, restored:true};
        }
      }
    }
    const candidates = lastDevices.filter(row => {
      const prior = previousBoard(row);
      if (!prior || row.connection_id === view.connectionId) return false;
      if (view.serial) return prior.serial === view.serial && previousArchive(row)?.key === view.key;
      return row.key === view.key && order.keyCount(row.key) === 1 && row.by_path === view.byPath;
    });
    if (candidates.length !== 1) return;
    const row = candidates[0];
    if (row.connection_id && row.port_candidate?.reconnect_ms)
      return {key:row.key, connection:row.connection_id, ms:row.port_candidate.reconnect_ms};
  }

  function createRow(id: string): RowView {
    const view: RowView = {
      node: null,
      ref(element) {
        view.node = element;
        if (element) bindCard(element, id);
      },
      showUsage(event) {
        event.stopPropagation();
        const board = view.node && currentCardBoard(view.node);
        if (board) options.showUsage?.(board.key);
      },
      openArchive(event) {
        event.stopPropagation();
        const current = view.node && currentCardBoard(view.node);
        const archive = current && previousArchive(current);
        if (archive) options.open(archive.key);
      },
    };
    return view;
  }

  function updateRow(view: RowView, id: string, device: Board, now: number, language?: string, lightTheme?: boolean) {
    const health = device.serial_health || {}, info = device.info || {};
    const healthFailed = !!device.alive && health.status === 'error';
    const flashWire = device.usb_wiring?.flash;
    const flashOnly = !!(device.serial && device.flash_connected && !device.alive
      && (!flashWire || flashWire.state === 'verified'));
    view.connection = device.connection_id;
    const ambiguous = order.keyCount(device.key) > 1;
    let title = (device.by_path || device.last_path || '') + (device.alive ? '\n采集检查：' + ago(device.last_health_check)
      + '\n串口收发验证：' + ago(health.last_success) + (health.reason ? '\n' + health.reason : '') : '');
    if (device.alive && health.no_rx_since) title += '\n' + translate('采集器在线，串口命令发出后一直未收到数据。');
    if (ambiguous) title += '\n' + translate('设备标识重复，请重新识别设备');
    if (device.port_addressable === false && portOf(device)) {
      title += '\n' + translate('Windows 仅以 COM 名定位，此接口不能按别名寻址');
    }
    const flashAge = device.serial && !device.alive && !flashOnly && device.flash_last_seen ? ago(device.flash_last_seen) : '';
    const portAlias = portAliases[portOf(device)] || '';
    const prior = previousBoard(device), archive = previousArchive(device);
    const identity = JSON.stringify([language, boardAvailability(device).badge, portAlias, prior?.serial, archive?.key, device.key, device.label, device.attachment_label, device.hostname,
      device.state, device.management_mode, device.alive, device.serial, device.dev, device.last_dev, device.by_path,
      !!device.management, device.management?.reachable, device.management?.power_state, flashOnly, flashAge,
      device.management_observation?.reachable, device.management_observation?.identity_verified,
      device.management_observation?.availability,
      device.serial_conflict, (device.fail_count ?? 0) > 0, device.rescue_note, device.log_error,
      healthFailed && health.reason, healthFailed, !!health.no_rx_since,
      device.identity_error, device.reported_serial, device.needs_provisioning && Object.keys(info).length > 0,
      device.controller?.provider, device.port_candidate, reconnection(device), device.registry_degraded,
      info.identity_status, info.serial_source, info.ips]);
    let content = view.props?.content, dragLabel = view.props?.dragLabel ?? '';
    if (!content || view.identity !== identity) {
      view.identity = identity;
      const pending = device.state === 'pending' && !device.attachment_label && !prior;
      const managed = device.management_mode === 'port';
      const name = (managed ? portAlias || device.label || device.dev
        : pending ? device.hostname || (device.dev || '').split('/').pop() : device.attachment_label || prior?.label || device.label) ?? '';
      dragLabel = pending ? translate('待识别 · ') + name : name;
      content = cardContent(device, {name, pending, healthFailed, flashOnly, flashAge, portAlias:managed ? '' : portAlias, translate,
        openArchive:archive ? view.openArchive : undefined});
    }
    const telemetry = cardTelemetry(device, view.props?.telemetry, {
      now, language, lightTheme, ambiguous, onHistory: view.showUsage, translate,
    });
    view.props = {id, deviceKey: device.key, reachable: reachable(device), title, ambiguous,
      dragLabel, ref: view.ref, content, telemetry};
  }

  function emptyAliases(list: Board[], query: string): EmptyPortRow[] {
    if (!aliasesReadable || order.mode !== 'port' || statusFilter !== 'all' && statusFilter !== 'offline') return [];
    const occupied = new Set(list.map(device => device.by_path)), revision = aliasRevision;
    return Object.entries(portAliases)
      .filter(([port, alias]) => !occupied.has(port) && (!query || (alias + ' ' + port).toLowerCase().includes(query)))
      .sort(([a], [b]) => comparePorts(a, b, portAliases))
      .map(([port, alias]) => ({id: 'empty-port:' + port, port, alias,
        remove: !revision || registryDegraded ? undefined : () => {
          void saveAliases(revision, {port, alias: '', connection_id: ''}).catch(aliasFailure);
        }}));
  }

  function renderDevices(list: Board[]) {
    portAliases = composePortAliases(list);
    if (reorder.deferRefresh()) {
      updateOverview(list);
      return;
    }
    order.reconcileOrder(list);
    const query = searchText.trim().toLowerCase(), filter = statusFilter;
    function state(device: Board) { return device.management?.reachable ? 'online' : device.state; }
    function priority(device: Board) { return device.state === 'pending' ? 0 : state(device) === 'online' ? 1 : 2; }
    const sorted = order.sort(list, priority, portAliases);
    directoryOrder = sorted.map(orderId);
    const grouped = new Set<Board>();
    if (filter === 'all' && !query) {
      for (const device of list) {
        const archive = previousArchive(device);
        if (archive) grouped.add(archive);
      }
    }
    const visible = sorted.filter(device => {
      if (grouped.has(device)) return false;
      if (filter !== 'all' && state(device) !== filter && !(filter === 'active' && priority(device) < 2)) return false;
      if (!query) return true;
      const usbPaths = Object.values(device.usb_wiring || {}).map(row => row.path);
      const prior = previousBoard(device);
      return [device.attachment_label, device.label, prior?.label, prior?.serial, device.key, device.serial, device.hostname, portAliases[portOf(device)],
        device.by_path, device.last_path, device.dev, device.last_dev, ...usbPaths].join(' ').toLowerCase().includes(query);
    });
    updateOverview(list, visible.some(numberablePort));
    visibleOrder = visible.map(orderId);
    emptyPorts = emptyAliases(list, query);
    emptyMessage = query || filter !== 'all' ? '没有符合当前搜索和筛选条件的设备。' :
      !flashingEnabled ? '未检测到日志串口，接入后会自动显示。' :
      '只接了刷机线？让开发板进入下载模式，点「仅接 USB 刷机」即可刷写或制卡。要看日志，请接好串口（UART / Debug）并给板卡供电。';
    const now = Date.now(), language = window.DeckLabI18n?.locale;
    const lightTheme = window.matchMedia?.('(prefers-color-scheme: light)').matches;
    const previous = rowViews;
    rowViews = new Map();
    visibleDevices = new Map();
    for (const [index, device] of visible.entries()) {
      const id = visibleOrder[index], view = previous.get(id) || createRow(id);
      updateRow(view, id, device, now, language, lightTheme);
      rowViews.set(id, view);
      visibleDevices.set(id, device);
    }
    paintDirectory();
  }

  function showSerialWarnings(rows: SerialWarning[]) {
    if (!warningPanel) return;
    const {h, render} = window.preact;
    // Keep the native disclosure and the user's choice through polling.
    warningPanel.hidden = !rows.length;
    if (warningPanel.hidden) warningPanel.open = false;
    render(rows.length ? h(SerialWarningContent, {rows}) : null, warningPanel);
  }

  function refreshSelection(ownerRevision: number) {
    let view = options.getView();
    const {serial, key, connectionId, byPath} = view || {};
    let current = lastDevices.find(board => serial ? board.serial === serial &&
      (order.primaryCount('board:' + serial) === 1 ||
        (board.key === key && order.keyCount(board.key) === 1 && (!connectionId || board.connection_id === connectionId)))
      : connectionId ? board.connection_id === connectionId : board.key === selKey);
    // A pending attachment may be promoted while the collector restarts.
    if (!current && !serial && byPath) {
      const samePath = lastDevices.filter(board => board.alive && board.by_path === byPath);
      if (samePath.length === 1) current = samePath[0];
    }
    if (current && current.key !== selKey) {
      if (options.followArchive) options.followArchive(view, current);
      else adoptKey(view, current.key, current.serial);
    }
    view = options.getView(); // Identity adoption can replace the terminal.
    if (view && options.isCurrent(view)) {
      // A replacement UART cannot authorize input in the old terminal.
      const blocked = registryDegraded || !current || !!view.connectionId && current.connection_id !== view.connectionId;
      if (blocked || ownerRevision === ownershipRevision && view.ownerPending !== true) {
        const transition = !!view.registryDegraded !== blocked;
        view.registryDegraded = blocked;
        view.channelOwners = blocked ? undefined : current?.channel_owners;
        options.updateInputOwner?.(view, blocked ? null : current?.input_owner, transition);
      } else if (current) {
        current.input_owner = view.inputOwner;
        current.channel_owners = view.channelOwners;
        current.serial_input_owner = !view.inputOwner?.scope ? view.inputOwner : undefined;
        current.session_counts = undefined;
        current.desktop_activity = undefined;
        current.transfer_activity = undefined;
        current.task_activity = undefined;
        current.task_busy = undefined;
        current.session_active = undefined;
      }
      if (options.updateBoardHeading) options.updateBoardHeading(view, current);
      else if (current?.state === 'pending') $('d-name').textContent = current.label || current.key;
    }
    // Do not recreate the details (and its text selection) on an unchanged poll.
    const identity = infoFingerprint(current);
    if (identity !== lastInfoIdentity) {
      lastInfoIdentity = identity;
      options.renderInfo(current?.info, current);
    }
    options.updateUsageHistory?.(current);
  }

  function pollDevices(periodic = false) {
    // Allow a slow read to be overtaken, without piling up periodic reads.
    if (periodic && polling >= 2) return;
    polling++;
    const seq = ++pollSeq, ownerRevision = ownershipRevision;
    return fetch('/api/devices?session_activity=1', {cache: 'no-store'}).then(response => {
      if (!response.ok) throw new Error('inventory unavailable');
      return response.json();
    }).then((reply: DeviceReply) => {
      if (seq <= applied) return;
      const rows = reply.devices || [];
      // A later failure owns the connection warning. An older success can
      // still revoke writes, but cannot restore them or replace the directory.
      const late = seq < failed;
      const slow = reply.registry_degraded || rows.some(row => row.registry_degraded);
      applied = seq;
      if (late && (!slow || registryDegraded)) return;
      const warnings = !late && Array.isArray(reply.usb_serial_warnings) ? reply.usb_serial_warnings : [];
      if (!late) {
        if (order.mode === 'port') loadPortAliases();
        const storage = reply.storage?.warning ? reply.storage.available ? 'low' : 'unavailable' : undefined;
        renderConnection({kind:'connected', devices:rows.length, checkedAt:Date.now(), storage});
        showSerialWarnings(warnings);
      }
      // Empty legacy inventories have no recovery signal.
      registryDegraded = slow || (!rows.length && reply.registry_degraded == null && registryDegraded);
      const source = late ? lastDevices : rows;
      const list = registryDegraded ? source.map(row => ({...row, registry_degraded:true, input_owner:null,
        serial_input_owner:null, channel_owners:undefined, extension_channels:undefined, extension_blocks:undefined,
        session_counts:undefined, task_busy:undefined,
        task_activity:undefined, desktop_activity:undefined, transfer_activity:undefined, session_active:undefined})) : source;
      lastDevices = list;
      order.indexAttachments(list);
      if (wiringChecks.size) {
        const liveConnections = new Set(list.map(device => device.connection_id));
        for (const connection of wiringChecks.keys()) if (!liveConnections.has(connection)) wiringChecks.delete(connection);
      }
      renderDevices(list);
      options.devicesChanged?.(list, reply.server_time, warnings, !registryDegraded && reply.extension_channels_enabled === true);
      const opened = !late && openLinkedDevice();
      if (selKey) refreshSelection(ownerRevision);
      // Opening a linked workspace already loads its sessions and activity.
      if (late || opened) return;
      options.loadSessions();
      options.loadActivity();
    }).catch(() => {
      if (seq < applied || seq <= failed) return;
      failed = seq;
      options.devicesUnavailable?.();
      renderConnection({kind:'unreachable'});
      showSerialWarnings([]);
    }).finally(() => { polling--; });
  }

  function markSelected() {
    // Update the highlight without waiting for the next device poll.
    if (rowViews.size) paintDirectory();
  }

  function adoptKey(view: TerminalView | null, key: string, serial?: string, connectionId?: string) {
    if (!view || !options.isCurrent(view) || !key || key === view.key) return;
    // A confirmation can beat discovery. Preserve the live connection and the archive label.
    const pending = serial && !view.serial && lastDevices.find(device =>
      device.key === view.key && device.alive && device.connection_id === view.connectionId);
    const archive = pending && lastDevices.find(device => device.key === key && device.serial === serial && !device.alive);
    if (archive) lastDevices = lastDevices.filter(device => device !== archive);
    for (const device of lastDevices) {
      if (device.key !== view.key) continue;
      device.key = key;
      device.label = device === pending && archive && archive.label || key;
      device.extension_channels = undefined;
      device.extension_blocks = undefined;
      device.serial = serial;
      if (connectionId) device.connection_id = connectionId;
      if (!serial) {
        // Switch-board detaches the previous board immediately.
        device.info = {};
        device.hostname = '';
        device.reported_serial = '';
        device.identity_error = '';
        device.needs_provisioning = true;
        device.flash_connected = false;
        device.flash_mode = '';
        device.flash_mode_current = '';
        device.flash_last_seen = 0;
        device.usb_wiring = {};
        device.links = {};
        device.state = 'pending';
      }
    }
    options.open(key);
  }

  function infoFingerprint(board: Board | null | undefined) {
    return board ? [board.key, board.connection_id, board.registry_degraded, board.info?.ts || 0, aliasRevision, registryDegraded, portAliases[portOf(board)] || '',
      board.info?.serial_source || '', board.info?.identity_status || '',
      JSON.stringify(board.usb_wiring), JSON.stringify(board.links)].join('|') : '';
  }

  window.addEventListener('decklab-language-change', () => {
    if (lastDevices.length) renderDevices(lastDevices);
  });

  function jump(direction: number, position: number | null) {
    if (reorder.dragging() || !visibleOrder.length) return false;
    const current = visibleOrder.findIndex(id => cardAt(id)?.dataset.key === selKey);
    const count = visibleOrder.length;
    const index = position ?? (current < 0 ? (direction > 0 ? 0 : count - 1) : (current + direction + count) % count);
    if (index < 0 || index >= count || index === current) return false;
    const element = cardAt(visibleOrder[index]);
    const board = element && currentCardBoard(element);
    if (!element || !board) return false;
    options.open(board.key);
    element.scrollIntoView?.({block: 'nearest', inline: 'nearest'});
    return true;
  }

  const controller = {
    async renamePort(port: string, connection: string, alias: string) {
      if (!aliasRevision) {
        loadPortAliases(true);
        throw new Error('请刷新接口别名后重试');
      }
      await saveAliases(aliasRevision, {port, connection_id: connection, alias});
    },
    jump, degraded: () => registryDegraded, poll: pollDevices, markSelected, adopt: adoptKey, replacement,
    setFlashing(enabled: boolean) {
      flashingEnabled = enabled;
      if (applied && !lastDevices.length) renderDevices(lastDevices);
    },
    showPending() {
      requestedDevice = searchText = '';
      // The flashing shortcut is temporary. Only explicit filter choices persist.
      statusFilter = 'pending';
      renderDevices(lastDevices);
    },
    selectionChanged(key: string | null) { selKey = key; requestedDevice = ''; },
    rememberInfo(board: Board | null | undefined) { lastInfoIdentity = infoFingerprint(board); },
    renderUsageHistory, describeWiring,
    advanceOwnership() { ownershipRevision++; },
    find(key: string | null) { return lastDevices.find(board => board.key === key); },
    visible: () => Array.from(visibleDevices.values()),
    get items() { return lastDevices; },
    get selected() { return selKey; },
  };
  return Object.defineProperties(controller, {
    items: {enumerable:false, configurable:false},
    selected: {enumerable:false, configurable:false},
  });
}

function bindShortcuts(byId: ById, jump: Jump) {
  return bindDeviceShortcuts(byId, jump);
}

export const deviceDirectory = {create, bindShortcuts};
