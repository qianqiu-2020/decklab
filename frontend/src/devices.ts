/* Device directory state and coordination with the terminal and Preact views. */
const deckLabDevices = (function (global: Window) {
  'use strict';

  type ById = (id: string) => HTMLElement;
  type BrowserFetch = typeof window.fetch;
  type Translate = (label: string) => string;
  type Filter = 'all' | 'active' | 'pending' | 'online' | 'offline';
  type Sort = 'status' | 'manual';
  interface Filters {query: string; filter: Filter; sort: Sort}
  interface Overview extends Filters {online: number; offline: number; pending: number}
  interface Info {
    ts?: number;
    serial_source?: string;
    identity_status?: string;
    ips?: string[];
  }
  type InputOwner = TerminalInputLease;
  interface Wire {state: string; path?: string; device?: string; attachment?: string; mode?: string; speed_mbps?: number}
  type Wiring = Partial<Record<'serial' | 'adb' | 'flash', Wire>>;
  interface Link {state: string; label?: string; capabilities?: string[]; location?: string}
  interface Board {
    key: string;
    label?: string;
    attachment_label?: string;
    serial?: string;
    state?: string;
    alive?: boolean;
    connection_id?: string;
    by_path?: string;
    last_path?: string;
    dev?: string;
    last_dev?: string;
    hostname?: string;
    info?: Info;
    identity_error?: string;
    reported_serial?: string;
    needs_provisioning?: boolean;
    controller?: {provider: string} | null;
    input_owner?: InputOwner | null;
    management?: {reachable: boolean; power_state?: string};
    management_observation?: DeviceBmcObservation;
    flash_connected?: boolean;
    flash_mode?: string;
    flash_last_seen?: number;
    last_health_check?: number;
    serial_health?: {status?: string; reason?: string; last_success?: number};
    rescue_note?: string;
    log_error?: string;
    usb_wiring?: Wiring;
    links?: Record<string, Link>;
    recent_output?: {text?: string; at?: number; archived?: boolean}[];
    last_line?: string;
    last_rx?: number;
    system_usage?: DeviceUsage;
  }
  interface SerialWarning {chip: string; port: string; brltty_rule?: boolean}
  interface DeviceReply {
    devices?: Board[];
    storage?: {warning?: boolean; available?: boolean};
    usb_serial_warnings?: SerialWarning[];
  }
  interface TerminalView {
    key: string;
    serial?: string;
    connectionId?: string;
    byPath?: string;
    ownerPending?: boolean;
    inputOwner?: InputOwner | null;
  }
  interface Options {
    byId: ById;
    fetch: BrowserFetch;
    age(timestamp: number | undefined): string;
    open(key: string, followLink?: boolean): void;
    getView(): TerminalView | null;
    isCurrent(view: TerminalView | null): boolean;
    followArchive?(view: TerminalView | null, board: Board): void;
    updateBoardHeading?(view: TerminalView, board: Board): void;
    updateInputOwner?(view: TerminalView, owner: InputOwner | null | undefined): void;
    renderInfo(info: Info | undefined, board: Board | undefined): void;
    showUsage?(key: string): void;
    updateUsageHistory?(board: Board | undefined): void;
    loadSessions(): void;
    loadActivity(): void;
  }

  // These are the values supplied to the existing Preact directory renderer.
  interface CardContent {name: string; status: string; tone: string}
  interface Telemetry {
    outputSignature: string;
    usageSignature: string;
    activity: import('preact').ComponentChild;
    usage: import('preact').ComponentChild;
  }
  interface DirectoryRow {
    id: string;
    deviceKey: string;
    reachable: boolean;
    title: string;
    ambiguous: boolean;
    dragLabel: string;
    ref(card: HTMLDivElement | null): void;
    content: CardContent;
    telemetry: Telemetry;
  }
  interface RowView {
    node: HTMLDivElement | null;
    connection?: string;
    identity?: string;
    props?: DirectoryRow;
    ref(card: HTMLDivElement | null): void;
    showUsage(event: MouseEvent): void;
  }
  interface OrderDirectory {
    order(): readonly string[];
    card(id: string): HTMLElement | undefined;
    paint(): void;
    commit(order: readonly string[], id: string): void;
    refresh(id: string): void;
  }
  interface DeviceOrder {
    order(): readonly string[];
    bind(card: HTMLElement): void;
    ignoreClick(event: MouseEvent): boolean;
    handleKey(event: KeyboardEvent, id: string): boolean;
    pressed(): boolean;
    dragging(): string;
    deferRefresh(): boolean;
  }
  interface WiringCheck {pending?: boolean; error?: string}
  type Jump = (direction: number, position: number | null) => void;
  interface Components {
    DeckLabI18n?: {locale?: string; translate: Translate};
    DeckLabDeviceOverview: {
      mount(byId: ById, onChange: (changes: Partial<Filters>) => void): (view: Overview) => void;
      mountConnection(host: HTMLElement | null): (status: DeviceConnectionStatus) => void;
      mountUsageHistory(host: HTMLElement, fetch: BrowserFetch): (board: Board | null | undefined) => void;
    };
    DeckLabDeviceCard: {
      mountDirectory(grid: HTMLElement): (rows: DirectoryRow[], empty: string, selected: string | null, dragging: string) => void;
      cardContent(board: Board, options: {
        name: string; pending: boolean; healthFailed: boolean; flashOnly: boolean; flashAge: string; translate: Translate;
      }): CardContent;
      cardTelemetry(board: Board, previous: Telemetry | undefined, options: {
        now: number; language?: string; lightTheme?: boolean; ambiguous: boolean;
        onHistory(event: MouseEvent): void; translate: Translate;
      }): Telemetry;
    };
    DeckLabDeviceOrder: {mount(grid: HTMLElement, directory: OrderDirectory): DeviceOrder};
    DeckLabBoardLinks: {bindUsbTopology(byId: ById, fetch: BrowserFetch, open: (key: string) => void): void};
    DeckLabDeviceShortcuts: {bind(byId: ById, jump: Jump): () => void};
  }
  const components = global as Window & Components;
  const orderStorageKey = 'decklab.device-order.v1';

  function SerialWarningContent({rows}: {rows: SerialWarning[]}) {
    const {h, Fragment} = global.preact;
    const matched = rows.filter(row => row.brltty_rule);
    const ports = (items: SerialWarning[]) => items.map(row => row.chip + ' · USB ' + row.port).join(' / ');
    return h(Fragment, null,
      h('summary', null, h('strong', null, 'USB 串口未就绪'), ' ',
        h('span', {id:'serial-warning-ports', 'data-i18n-ignore':''}, ports(rows))),
      h('p', null, '控制机已识别转接器，但串口驱动未绑定。可在控制机查看内核日志：'),
      h('code', {'data-i18n-ignore':''}, "journalctl -k -b | grep -Ei 'ttyUSB|brltty|ch341|ftdi_sio' | tail -40"),
      h('div', {id:'serial-warning-brltty', hidden:!matched.length},
        h('p', null, h('span', null, '以下转接器匹配了盲文设备规则：'), ' ',
          h('span', {id:'serial-brltty-ports', 'data-i18n-ignore':''}, ports(matched))),
        h('p', null, '若日志显示 brltty 接管了接口，且控制机不使用 USB 盲文显示器，可临时停用该服务，然后重新插拔转接器。重启后恢复自动识别盲文设备。'),
        h('code', {'data-i18n-ignore':''}, 'sudo systemctl mask --runtime --now brltty-udev.service')));
  }

  function create(options: Options) {
    const {byId: $, fetch, age: ago} = options;
    const translate = components.DeckLabI18n?.translate ?? ((value: string) => value);
    const warningPanel = $('serial-warning') as HTMLDetailsElement | null;
    // A web-only update can run inside an older page with pre-rendered warning children.
    if (warningPanel) warningPanel.textContent = '';
    let selKey: string | null = null;
    let lastDevices: Board[] = [], lastInfoIdentity = '';
    let ownershipRevision = 0, pollSeq = 0, requestedDevice = '';
    let deviceOrder: string[] = [], visibleOrder: string[] = [], directoryOrder: string[] = [];
    let manualOrder = false, rowViews = new Map<string, RowView>(), emptyMessage = '';
    let attachmentIds = new WeakMap<Board, string>();
    let primaryCounts = new Map<string, number>(), keyCounts = new Map<string, number>();
    const wiringExpanded = new Set<string>(), wiringChecks = new Map<string | undefined, WiringCheck>();
    const {DeckLabDeviceOverview: overview, DeckLabDeviceCard: card} = components;
    const renderConnection = overview.mountConnection($('b-system-diagnostics'));
    const renderUsageHistory = overview.mountUsageHistory($('d-usage-history'), fetch);
    const grid = $('grid'), renderDirectory = card.mountDirectory(grid);
    const reorder = components.DeckLabDeviceOrder.mount(grid, {
      order: () => visibleOrder,
      card: cardAt,
      paint: paintDirectory,
      commit: applyVisibleOrder,
      refresh(id) {
        renderDevices(lastDevices);
        if (id) focusOrder(id);
      },
    });
    try {
      const saved = JSON.parse(global.localStorage?.getItem(orderStorageKey) || 'null');
      if (saved?.version === 1 && Array.isArray(saved.ids)) {
        manualOrder = saved.manual === true;
        const ids: unknown[] = saved.ids;
        deviceOrder = ids.filter((id, index): id is string => typeof id === 'string' && id.length <= 2048
          && /^(board|port|connection|key|attachment):/.test(id) && ids.indexOf(id) === index).slice(0, 4096);
      }
    } catch { /* Private browsing and damaged preferences do not block devices. */ }

    function readDeviceLink() {
      try {
        const match = /^#device=([^&]*)/.exec(global.location?.hash || '');
        requestedDevice = match ? decodeURIComponent(match[1]) : '';
      } catch { requestedDevice = ''; }
    }

    function openLinkedDevice() {
      if (!requestedDevice) return;
      const matches = lastDevices.filter(item => item.serial === requestedDevice);
      const board = matches.length === 1 ? matches[0] : lastDevices.find(item => item.key === requestedDevice);
      if (board && keyCounts.get(board.key) === 1) options.open(board.key, true);
    }

    readDeviceLink();
    global.addEventListener?.('hashchange', () => {
      readDeviceLink();
      openLinkedDevice();
    });
    let searchText = '', statusFilter: Filter = 'all';
    const renderOverview = overview.mount($, changes => {
      if (changes.query !== undefined) searchText = changes.query;
      if (changes.filter !== undefined) statusFilter = changes.filter;
      if (changes.sort !== undefined) {
        manualOrder = changes.sort === 'manual';
        saveOrder();
      }
      renderDevices(lastDevices);
    });

    function updateOverview(list: Board[]) {
      const view: Overview = {query: searchText, filter: statusFilter, sort: manualOrder ? 'manual' : 'status',
        online: 0, offline: 0, pending: 0};
      for (const device of list) {
        if (device.serial || device.controller) {
          if (reachable(device)) view.online++;
          else view.offline++;
        }
        if (device.state === 'pending') view.pending++;
      }
      renderOverview(view);
    }

    updateOverview([]);

    function primaryOrderId(device: Board) {
      return device.serial ? 'board:' + device.serial : device.by_path ? 'port:' + device.by_path
        : device.connection_id ? 'connection:' + device.connection_id : 'key:' + device.key;
    }

    function orderId(device: Board) { return attachmentIds.get(device) || primaryOrderId(device); }

    function indexAttachments(devices: Board[]) {
      attachmentIds = new WeakMap();
      primaryCounts = new Map();
      keyCounts = new Map();
      for (const device of devices) {
        const id = primaryOrderId(device);
        primaryCounts.set(id, (primaryCounts.get(id) || 0) + 1);
        keyCounts.set(device.key, (keyCounts.get(device.key) || 0) + 1);
      }
      const repeats = new Map<string, number>();
      for (const device of devices) {
        const id = primaryOrderId(device);
        if ((primaryCounts.get(id) || 0) < 2) continue;
        const attachment = JSON.stringify([id, device.key, device.connection_id, device.by_path, device.dev]);
        const ordinal = repeats.get(attachment) || 0;
        repeats.set(attachment, ordinal + 1);
        attachmentIds.set(device, 'attachment:' + attachment + ':' + ordinal);
      }
    }

    function saveOrder() {
      try {
        global.localStorage?.setItem(orderStorageKey, JSON.stringify({version: 1, ids: deviceOrder, manual: manualOrder}));
      } catch { /* The current page still keeps its layout when storage is unavailable. */ }
    }

    function reconcileOrder(devices: Board[]) {
      const known = new Set(deviceOrder);
      let changed = false;
      // Only a proven live board may adopt the pending attachment's saved position.
      for (const device of devices) {
        if (!device.serial || !device.alive || !device.by_path) continue;
        const pendingId = 'port:' + device.by_path;
        if (primaryCounts.has(pendingId) || !known.delete(pendingId)) continue;
        const position = deviceOrder.indexOf(pendingId), identifiedId = orderId(device);
        if (!known.has(identifiedId)) {
          deviceOrder[position] = identifiedId;
          known.add(identifiedId);
        } else deviceOrder.splice(position, 1);
        changed = true;
      }
      for (const device of devices) {
        const id = orderId(device);
        if (known.has(id)) continue;
        const base = primaryOrderId(device);
        if (id !== base && known.has(base)) deviceOrder.splice(deviceOrder.indexOf(base), 0, id);
        else {
          deviceOrder.push(id);
          if (id !== base) { deviceOrder.push(base); known.add(base); }
        }
        known.add(id);
        changed = true;
      }
      if (deviceOrder.length > 4096) {
        const current = new Set(devices.map(orderId)), oldLength = deviceOrder.length;
        deviceOrder = deviceOrder.filter(id => current.has(id));
        changed = changed || deviceOrder.length !== oldLength;
      }
      if (changed) saveOrder();
    }

    function cardAt(id: string) { return rowViews.get(id)?.node ?? undefined; }

    function paintDirectory() {
      const rows: DirectoryRow[] = [];
      for (const id of reorder.order()) {
        const row = rowViews.get(id)?.props;
        if (row) rows.push(row);
      }
      renderDirectory(rows, emptyMessage, selKey, reorder.dragging());
    }

    function focusOrder(id: string) { cardAt(id)?.focus(); }

    function applyVisibleOrder(next: readonly string[], id: string) {
      // Keep saved slots for filtered-out and currently absent attachments.
      const visible = new Set(visibleOrder), present = new Set(directoryOrder);
      let cursor = 0;
      const reordered = directoryOrder.map(item => visible.has(item) ? next[cursor++] : item);
      cursor = 0;
      deviceOrder = deviceOrder.map(item => present.has(item) ? reordered[cursor++] : item);
      manualOrder = true;
      saveOrder();
      renderDevices(lastDevices);
      focusOrder(id);
    }

    function describeWiring(device: Board | null | undefined) {
      const rows = device?.usb_wiring;
      if (!device || (!rows?.serial && !rows?.adb && !rows?.flash)) return;
      const id = orderId(device), {serial, connection_id: connection} = device;
      return {id, rows, expanded: wiringExpanded.has(id), translate,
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
      if (!current || (keyCounts.get(current.key) || 0) > 1) return;
      if (!current.serial && current.connection_id !== view.connection) return;
      return current;
    }

    function bindCard(element: HTMLDivElement, id: string) {
      element.addEventListener('click', event => {
        if (reorder.ignoreClick(event)) return;
        const selection = global.getSelection?.(), target = event.target as Element | null;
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
      const ambiguous = (keyCounts.get(device.key) || 0) > 1;
      let title = (device.by_path || device.last_path || '') + (device.alive ? '\n采集检查：' + ago(device.last_health_check)
        + '\n串口收发验证：' + ago(health.last_success) + (health.reason ? '\n' + health.reason : '') : '');
      if (ambiguous) title += '\n' + translate('设备标识重复，请重新识别设备');
      const flashAge = device.serial && !device.alive && !flashOnly && device.flash_last_seen ? ago(device.flash_last_seen) : '';
      const identity = JSON.stringify([language, device.key, device.label, device.attachment_label, device.hostname,
        device.state, device.alive, device.serial, device.dev, device.last_dev, device.by_path,
        !!device.management, device.management?.reachable, device.management?.power_state, flashOnly, flashAge,
        device.management_observation?.reachable, device.management_observation?.identity_verified,
        device.management_observation?.availability,
        device.rescue_note, device.log_error, healthFailed && health.reason, healthFailed,
        device.identity_error, device.reported_serial, device.needs_provisioning && Object.keys(info).length > 0,
        device.controller?.provider,
        info.identity_status, info.serial_source, info.ips]);
      let content = view.props?.content, dragLabel = view.props?.dragLabel ?? '';
      if (!content || view.identity !== identity) {
        view.identity = identity;
        const pending = device.state === 'pending' && !device.attachment_label;
        const name = (pending ? device.hostname || (device.dev || '').split('/').pop() : device.attachment_label || device.label) ?? '';
        dragLabel = pending ? translate('待识别 · ') + name : name;
        content = card.cardContent(device, {name, pending, healthFailed, flashOnly, flashAge, translate});
      }
      const telemetry = card.cardTelemetry(device, view.props?.telemetry, {
        now, language, lightTheme, ambiguous, onHistory: view.showUsage, translate,
      });
      view.props = {id, deviceKey: device.key, reachable: reachable(device), title, ambiguous,
        dragLabel, ref: view.ref, content, telemetry};
    }

    function renderDevices(list: Board[]) {
      updateOverview(list);
      if (reorder.deferRefresh()) return;
      reconcileOrder(list);
      const query = searchText.trim().toLowerCase(), filter = statusFilter;
      const positions = new Map(deviceOrder.map((id, index) => [id, index]));
      function state(device: Board) { return device.management?.reachable ? 'online' : device.state; }
      function priority(device: Board) { return device.state === 'pending' ? 0 : state(device) === 'online' ? 1 : 2; }
      const sorted = list.slice().sort((a, b) => (manualOrder ? 0 : priority(a) - priority(b))
        || (positions.get(orderId(a)) ?? Infinity) - (positions.get(orderId(b)) ?? Infinity));
      directoryOrder = sorted.map(orderId);
      const visible = sorted.filter(device => {
        if (filter !== 'all' && state(device) !== filter && !(filter === 'active' && priority(device) < 2)) return false;
        if (!query) return true;
        const usbPaths = Object.values(device.usb_wiring || {}).map(row => row.path);
        return [device.attachment_label, device.label, device.key, device.serial, device.hostname,
          device.by_path, device.last_path, device.dev, device.last_dev, ...usbPaths].join(' ').toLowerCase().includes(query);
      });
      visibleOrder = visible.map(orderId);
      emptyMessage = query || filter !== 'all' ? '没有符合当前搜索和筛选条件的设备。' : '等待连接开发板串口。';
      const now = Date.now(), language = components.DeckLabI18n?.locale;
      const lightTheme = global.matchMedia?.('(prefers-color-scheme: light)').matches;
      const previous = rowViews;
      rowViews = new Map();
      for (const [index, device] of visible.entries()) {
        const id = visibleOrder[index], view = previous.get(id) || createRow(id);
        updateRow(view, id, device, now, language, lightTheme);
        rowViews.set(id, view);
      }
      paintDirectory();
    }

    function showSerialWarnings(rows: SerialWarning[]) {
      if (!warningPanel) return;
      const {h, render} = global.preact;
      // Keep the native disclosure and the user's choice through polling.
      warningPanel.hidden = !rows.length;
      if (warningPanel.hidden) warningPanel.open = false;
      render(rows.length ? h(SerialWarningContent, {rows}) : null, warningPanel);
    }

    function refreshSelection(ownerRevision: number) {
      let view = options.getView();
      const {serial, key, connectionId, byPath} = view || {};
      let current = lastDevices.find(board => serial ? board.serial === serial &&
        (primaryCounts.get('board:' + serial) === 1 ||
          (board.key === key && keyCounts.get(board.key) === 1 && (!connectionId || board.connection_id === connectionId)))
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
      if (current && view && options.isCurrent(view)) {
        if (options.updateBoardHeading) options.updateBoardHeading(view, current);
        else if (current.state === 'pending') $('d-name').textContent = current.label || current.key;
        if (ownerRevision === ownershipRevision && !view.ownerPending) options.updateInputOwner?.(view, current.input_owner);
        else current.input_owner = view.inputOwner;
      }
      // Do not recreate the details (and its text selection) on an unchanged poll.
      const identity = infoFingerprint(current);
      if (identity !== lastInfoIdentity) {
        lastInfoIdentity = identity;
        options.renderInfo(current?.info, current);
      }
      options.updateUsageHistory?.(current);
    }

    function pollDevices() {
      const seq = ++pollSeq, ownerRevision = ownershipRevision;
      void fetch('/api/devices', {cache: 'no-store'}).then(response => {
        if (!response.ok) throw new Error('inventory unavailable');
        return response.json();
      }).then((reply: DeviceReply) => {
        if (seq !== pollSeq) return;
        const list = reply.devices || [];
        const storage = reply.storage?.warning ? reply.storage.available ? 'low' : 'unavailable' : undefined;
        renderConnection({kind:'connected', devices:list.length, checkedAt:Date.now(), storage});
        showSerialWarnings(reply.usb_serial_warnings || []);
        lastDevices = list;
        indexAttachments(list);
        const liveConnections = new Set(list.map(device => device.connection_id));
        for (const connection of wiringChecks.keys()) if (!liveConnections.has(connection)) wiringChecks.delete(connection);
        renderDevices(list);
        openLinkedDevice();
        if (selKey) refreshSelection(ownerRevision);
        options.loadSessions();
        options.loadActivity();
      }).catch(() => {
        if (seq !== pollSeq) return;
        renderConnection({kind:'unreachable'});
        showSerialWarnings([]);
      });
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
          device.flash_last_seen = 0;
          device.usb_wiring = {};
          device.links = {};
          device.state = 'pending';
        }
      }
      options.open(key);
    }

    function infoFingerprint(board: Board | null | undefined) {
      return board ? [board.key, board.connection_id, board.info?.ts || 0,
        board.info?.serial_source || '', board.info?.identity_status || '',
        JSON.stringify(board.usb_wiring), JSON.stringify(board.links)].join('|') : '';
    }

    global.addEventListener('decklab-language-change', () => {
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
      jump, poll: pollDevices, markSelected, adopt: adoptKey,
      selectionChanged(key: string | null) { selKey = key; requestedDevice = ''; },
      rememberInfo(board: Board | null | undefined) { lastInfoIdentity = infoFingerprint(board); },
      renderUsageHistory, describeWiring,
      advanceOwnership() { ownershipRevision++; },
      find(key: string | null) { return lastDevices.find(board => board.key === key); },
      get items() { return lastDevices; },
      get selected() { return selKey; },
    };
    return Object.defineProperties(controller, {
      items: {enumerable:false, configurable:false},
      selected: {enumerable:false, configurable:false},
    });
  }

  function bindUsbTopology(byId: ById, fetch: BrowserFetch, openDevice: (key: string) => void) {
    return components.DeckLabBoardLinks.bindUsbTopology(byId, fetch, openDevice);
  }

  function bindShortcuts(byId: ById, jump: Jump) {
    return components.DeckLabDeviceShortcuts.bind(byId, jump);
  }

  const registered = {create, bindShortcuts, bindUsbTopology};
  Object.assign(global, {DeckLabDevices:registered});
  return registered;
})(window);
