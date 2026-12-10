import type {Board, PortAliases, Sort} from './model';

const orderStorageKey = 'decklab.device-order.v1';
const sortModes: readonly Sort[] = ['status', 'manual', 'port'];
const collator = new Intl.Collator(undefined, {numeric: true, sensitivity: 'base'});

/** The serial attachment is where the board's console cable plugs in. */
export function portOf(device: Board) { return device.by_path || device.last_path || ''; }

/** Aliased ports first, in natural alias order, then unaliased paths, then boards without a port. */
export function comparePorts(a: string, b: string, aliases: PortAliases) {
  const rank = (port: string) => aliases[port] ? 0 : port ? 1 : 2;
  return rank(a) - rank(b) || collator.compare(aliases[a] || a, aliases[b] || b);
}

export function createDirectoryOrder(storage: () => Storage | undefined) {
  let deviceOrder: string[] = [], mode: Sort = 'status';
  let attachmentIds = new WeakMap<Board, string>();
  let primaryCounts = new Map<string, number>(), keyCounts = new Map<string, number>();
  try {
    const saved = JSON.parse(storage()?.getItem(orderStorageKey) || 'null');
    if (saved?.version === 1 && Array.isArray(saved.ids)) {
      mode = sortModes.includes(saved.mode) ? saved.mode : saved.manual === true ? 'manual' : 'status';
      const ids: unknown[] = saved.ids;
      deviceOrder = ids.filter((id, index): id is string => typeof id === 'string' && id.length <= 2048
        && /^(board|port|connection|key|attachment):/.test(id) && ids.indexOf(id) === index).slice(0, 4096);
    }
  } catch { /* Private browsing and damaged preferences do not block devices. */ }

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
      // Older pages read only `manual`, so keep it beside the newer mode.
      storage()?.setItem(orderStorageKey, JSON.stringify({version: 1, ids: deviceOrder, manual: mode === 'manual', mode}));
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

  function moveVisible(next: readonly string[], visibleOrder: readonly string[], directoryOrder: readonly string[]) {
    // Keep saved slots for filtered-out and currently absent attachments.
    const visible = new Set(visibleOrder), present = new Set(directoryOrder);
    let cursor = 0;
    const reordered = directoryOrder.map(item => visible.has(item) ? next[cursor++] : item);
    cursor = 0;
    deviceOrder = deviceOrder.map(item => present.has(item) ? reordered[cursor++] : item);
    setManual(true);
  }

  function setManual(value: boolean) { setMode(value ? 'manual' : 'status'); }

  function setMode(value: Sort) {
    mode = value;
    saveOrder();
  }

  function sort(devices: readonly Board[], priority: (board: Board) => number, aliases: PortAliases = {}) {
    const positions = new Map(deviceOrder.map((id, index) => [id, index]));
    return devices.slice().sort((a, b) => (mode === 'port' ? comparePorts(portOf(a), portOf(b), aliases) : 0)
      || (mode === 'manual' ? 0 : priority(a) - priority(b))
      || (positions.get(orderId(a)) ?? Infinity) - (positions.get(orderId(b)) ?? Infinity));
  }

  return {
    orderId, indexAttachments, reconcileOrder, moveVisible, setManual, setMode, sort,
    get manual() { return mode === 'manual'; },
    get mode() { return mode; },
    primaryCount: (id: string) => primaryCounts.get(id) ?? 0,
    keyCount: (key: string) => keyCounts.get(key) ?? 0,
  };
}
