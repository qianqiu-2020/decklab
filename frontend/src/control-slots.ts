/* Owner-only wiring editor. A draft belongs to a single scan and controller origin. */
(function (browser: Window) {
  'use strict';

  interface Slot {
    key: string;
    name: string;
    area: string;
    entities: Record<string, string>;
    present: boolean;
    serial: string;
    occupied_online?: boolean;
    suspended?: boolean;
    legacy?: boolean;
    allow_agent: boolean;
  }
  interface Board {
    serial: string;
    label?: string;
    uart?: string;
    flash_usb?: string;
  }
  interface Binding {origin: string; key: string; serial: string}
  interface Inventory {
    revision: string;
    connections: string[];
    boards: Board[];
    bindings: Binding[];
    handoff?: {origin: string; key: string};
  }
  interface Scan {scan: string; slots: Slot[]}
  interface Delta {serial: string; allow_agent: boolean}
  interface Group {id: string; label: string; rows: Slot[]}
  interface PendingDevice {key: string; connection_id: string}
  interface Task {
    id: string;
    state: string;
    progress?: {phase?: string};
  }
  interface TaskClient {
    request<T>(url: string): Promise<T>;
    watch(task: Task, context: {key: string}, onUpdate: (task: Task) => void,
      stillWatching: () => boolean): Promise<{serial?: string} | null>;
  }
  interface WiringState {
    inventory: Inventory | null;
    origin: string;
    token: string;
    scanId: string;
    serial: string;
    controller: string;
    query: string;
    groups: Group[] | null;
    handoff: Slot | null;
    changes: Map<string, Delta>;
    busy: boolean;
    status: string;
    details?: string;
  }
  type ScanSource = 'discover' | 'saved';
  type SelectChange = import('preact').TargetedEvent<HTMLSelectElement>;
  interface WiringActions {
    close: () => void;
    origin: (value: string) => void;
    token: (value: string) => void;
    scan: (source: ScanSource) => void;
    controller: (value: string) => void;
    filter: (value: string) => void;
    pending: (row: Slot, serial: string, agent: boolean) => void;
    bind: (row: Slot) => void;
    undo: () => void;
    identify: (row: Slot) => void;
    save: () => void;
    details?: (id: string) => void;
  }
  const global = browser as Window & {
    DeckLabTasks: {createClient(fetch: typeof browser.fetch): TaskClient};
    DeckLabControlSlots: {open: typeof open};
  };
  const {h, render, Fragment} = global.preact;
  let active: HTMLDialogElement | null = null;

  function controllerId(row: Slot): string { return row.key.split('/')[0]; }
  function number(row: Slot): string { return row.key.split('/')[1]; }

  function confirmingHandoff(state: WiringState): boolean {
    return !!state.handoff && state.changes.get(state.handoff.key)?.serial === state.serial;
  }

  function groupSlots(rows: Slot[]): Group[] {
    const groups = new Map<string, Slot[]>();
    for (const row of rows) {
      const id = controllerId(row);
      if (!groups.has(id)) groups.set(id, []);
      groups.get(id)?.push(row);
    }
    return [...groups]
      .sort(([, left], [, right]) => (left[0].area + left[0].name).localeCompare(right[0].area + right[0].name))
      .map(([id, slots]) => ({id, rows: slots, label:[slots[0].area, slots[0].name].filter(Boolean).join(' · ')}));
  }

  function slotCaption(row: Slot, inventory: Inventory): string {
    if (row.suspended) return inventory.handoff?.key === row.key ? '此串口已换板，待确认' : '换板待确认';
    if (!row.present) return '仅有已存记录';
    return Object.keys(row.entities).map(action => action === 'reset' ? '复位' : '下载模式').join('、');
  }

  function SlotSource({state, actions}: {state: WiringState; actions: WiringActions}) {
    const origins = state.inventory?.connections || [];
    return h('fieldset', {className:'wiring-source', disabled:!state.inventory},
      h('label', {className:'ft-field'}, 'Home Assistant 地址',
        h('input', {type:'url', placeholder:'https://ha.example.com', list:'wiring-origins', value:state.origin,
          onInput:event => actions.origin(event.currentTarget.value)})),
      h('datalist', {id:'wiring-origins'}, origins.map(value => h('option', {key:value, value}, value))),
      h('label', {className:'ft-field'}, '访问令牌',
        h('input', {type:'password', autocomplete:'off', value:state.token,
          placeholder:origins.includes(state.origin.trim()) ? '已保存，留空沿用' : '首次连接时填写',
          onInput:event => actions.token(event.currentTarget.value)})),
      h('button', {type:'button', onClick:() => actions.scan('discover')}, '检测槽位'),
      h('button', {type:'button', onClick:() => actions.scan('saved')}, '查看已存接线'));
  }

  function SlotRow({row, inventory, state, actions, unrecognized}: {
    row: Slot; inventory: Inventory; state: WiringState; actions: WiringActions; unrecognized: boolean;
  }) {
    const delta = state.changes.get(row.key);
    const selected = delta ? delta.serial : row.serial;
    const allowed = delta ? delta.allow_agent : row.allow_agent;
    const current = !!state.serial && selected === state.serial;
    const identifying = unrecognized && !state.serial;
    const title = '槽位 ' + number(row);
    let action = null;
    if (identifying && !row.occupied_online && row.present && row.entities['enter-download']) {
      action = h('button', {type:'button', disabled:state.busy, onClick:() => actions.identify(row)}, '进入下载模式并识别');
    } else if (!identifying && state.serial) {
      if (current && !delta && !row.suspended) {
        action = h('button', {type:'button', className:'wiring-remove', onClick:() => actions.pending(row, '', false)}, '移除接线');
      } else if (delta) {
        action = h('button', {type:'button', onClick:actions.undo}, '撤销变更');
      } else {
        action = h('button', {type:'button', disabled:!row.present || !!row.occupied_online, onClick:() => actions.bind(row)},
          row.suspended ? '选为换板接线' : row.serial ? '改绑到此槽' : '绑定到空槽');
      }
    } else if (!identifying && (row.suspended || row.legacy)) {
      action = h('button', {type:'button', onClick:() => actions.pending(row, selected, allowed)},
        row.suspended ? '确认当前板' : '接管旧接线');
    }

    const choices = inventory.boards.map(board => ({serial:board.serial,
      label:[board.label, board.serial, board.uart, board.flash_usb && 'USB ' + board.flash_usb].filter(Boolean).join(' · ')}))
      .filter(board => !state.query || board.serial === selected || board.label.toLowerCase().includes(state.query));
    if (selected && !choices.some(board => board.serial === selected)) choices.push({serial:selected, label:selected});
    return h('div', {className:'wiring-row', 'data-current':current ? '' : undefined},
      h('div', null,
        h('strong', null, title),
        h('small', null, slotCaption(row, inventory)),
        current && !delta && !row.suspended ? h('small', null, '当前板卡') : null,
        identifying && row.occupied_online ? h('small', null, '原板卡在线，换板请先在原设备页操作') : null),
      h('select', {'aria-label':title + ' 的板卡', value:selected, disabled:identifying || !!state.serial,
        onChange:(event: SelectChange) => {
          const serial = event.currentTarget.value;
          actions.pending(row, serial, !!serial && (serial === row.serial ? row.allow_agent : true));
        }},
      h('option', {value:''}, '未绑定板卡'),
      choices.map(board => h('option', {key:board.serial, value:board.serial, 'data-i18n-ignore':''}, board.label))),
      h('label', null,
        h('input', {type:'checkbox', checked:allowed,
          disabled:identifying || !selected || (!!state.serial && !current),
          onChange:event => actions.pending(row, selected, event.currentTarget.checked)}), ' 允许 AI'),
      action);
  }

  function SlotInventory({state, actions, unrecognized}: {
    state: WiringState; actions: WiringActions; unrecognized: boolean;
  }) {
    const {groups, inventory, handoff} = state;
    if (!groups || !inventory) return null;
    if (!groups.length) return h('p', null, '未发现板控槽位');
    const rows = groups.find(group => group.id === state.controller)?.rows || [];
    const showHandoff = handoff && confirmingHandoff(state) && rows.includes(handoff);
    return h(Fragment, null,
      h('select', {'aria-label':'控制器', value:state.controller,
        onChange:(event: SelectChange) => actions.controller(event.currentTarget.value)},
        groups.map(group => h('option', {key:group.id, value:group.id, 'data-i18n-ignore':''}, group.label))),
      state.serial || unrecognized ? null : h('label', {className:'ft-field'}, '查找板卡',
        h('input', {type:'search', placeholder:'标签、序列号、串口或刷机 USB',
          onInput:event => actions.filter(event.currentTarget.value)})),
      h('div', null,
        showHandoff ? h('p', {className:'wiring-handoff'}, '已选槽位 ' + number(handoff) + '。请核对新板接在同一控制槽位。',
          h('small', {'data-i18n-ignore':''}, handoff.serial + ' → ' + state.serial)) : null,
        rows.map(row => h(SlotRow, {key:row.key, row, inventory, state, actions, unrecognized}))));
  }

  function WiringDialog({title, state, actions, unrecognized}: {
    title: string; state: WiringState; actions: WiringActions; unrecognized: boolean;
  }) {
    const taskId = state.details, details = actions.details;
    return h(Fragment, null,
      h('div', {className:'agent-share-head'},
        h('strong', {id:'wiring-title'}, title),
        h('button', {type:'button', onClick:actions.close}, '关闭')),
      h('div', {className:'wiring-body', inert:state.busy},
        unrecognized ? h('p', null, '确认串口、刷机 USB 和控制线都接到同一块板，然后选择接线槽位。DeckLab 会让该槽位进入下载模式并读取序列号。') : null,
        h(SlotSource, {state, actions}),
        h('div', null, h(SlotInventory, {state, actions, unrecognized}))),
      h('div', {className:'ft-actions wiring-footer'},
        h('span', {role:'status'}, state.status,
          taskId && details ? h('button', {type:'button', onClick:() => details(taskId)}, '任务详情') : null),
        h('button', {type:'button', className:'pri', disabled:state.busy || !state.scanId || (unrecognized && !state.serial),
          onClick:actions.save}, confirmingHandoff(state) ? '确认换板接线' : '保存接线')));
  }

  function errorText(error: unknown): string {
    return error instanceof Error ? error.message : String(error);
  }

  async function api<T>(data: object): Promise<T> {
    const response = await global.DeckLabUI.fetch('/api/control-slots', {method:'POST',
      headers:{'Content-Type':'application/json'}, body:JSON.stringify(data)});
    const result: T & {error?: string} = await response.json();
    if (!response.ok) throw Object.assign(new Error(result.error || '工位请求失败'), {status:response.status});
    return result;
  }

  async function open(serial?: string | null, unrecognized?: PendingDevice | null, openTaskDetails?: (id: string) => void) {
    if (active) return;
    const dialog = document.createElement('dialog');
    active = dialog;
    dialog.className = 'wiring-dialog';
    dialog.setAttribute('aria-labelledby', 'wiring-title');
    document.body.appendChild(dialog);
    const title = serial ? '绑定控制槽位 · ' + serial : '工位接线';
    const state: WiringState = {inventory:null, serial:serial || '', origin:'', token:'', scanId:'',
      groups:null, changes:new Map(), controller:'', query:'', handoff:null, busy:false, status:''};
    let sequence = 0;
    const present = () => active === dialog && dialog.open;
    const allRows = () => state.groups?.flatMap(group => group.rows) || [];

    function clearScan() {
      sequence++;
      state.scanId = '';
      state.groups = null;
      state.handoff = null;
      state.query = '';
      state.changes.clear();
      state.details = undefined;
    }

    function updateDraft() {
      const count = state.changes.size;
      state.status = count && !confirmingHandoff(state) ? '待保存 ' + count + ' 个槽位' : '';
      state.details = undefined;
    }

    function pending(row: Slot, selected: string, allowed: boolean) {
      if (selected === row.serial && allowed === row.allow_agent && !row.legacy && !row.suspended) state.changes.delete(row.key);
      else state.changes.set(row.key, {serial:selected, allow_agent:allowed});
    }

    function bind(row: Slot) {
      for (const other of allRows()) {
        if (other.key === row.key) continue;
        if (other.serial === state.serial) pending(other, '', false);
        else if (state.changes.get(other.key)?.serial === state.serial) state.changes.delete(other.key);
      }
      pending(row, state.serial, row.serial === state.serial ? row.allow_agent : true);
    }

    async function scan(action: ScanSource) {
      if (!present() || state.busy || !state.inventory) return;
      clearScan();
      const generation = sequence;
      state.status = '正在读取接线…';
      draw();
      try {
        const result = await api<Scan>({action, revision:state.inventory.revision, origin:state.origin.trim(), token:state.token});
        if (!present() || generation !== sequence) return;
        state.groups = groupSlots(result.slots);
        state.scanId = result.scan;
        const handoff = state.inventory.handoff;
        state.handoff = state.serial && handoff?.origin === state.origin
          ? result.slots.find(row => row.key === handoff.key && row.present && row.suspended) || null : null;
        if (state.handoff) bind(state.handoff);
        const own = state.handoff || result.slots.find(row => state.serial && row.serial === state.serial)
          || result.slots.find(row => row.serial);
        if (!state.groups.some(group => group.id === state.controller)) {
          state.controller = own ? controllerId(own) : state.groups[0]?.id || '';
        }
        updateDraft();
      } catch (error) {
        if (present() && generation === sequence) state.status = errorText(error);
      } finally {
        if (present() && generation === sequence) draw();
      }
    }

    async function identify(row: Slot) {
      if (!present() || state.busy || !state.inventory || !unrecognized || state.serial
        || !state.scanId || row.occupied_online || !row.entities['enter-download']) return;
      if (!global.confirm('确认让 ' + row.name + ' · 槽位 ' + number(row) + ' 进入下载模式？板卡会复位。')) return;
      const client = global.DeckLabTasks.createClient(global.DeckLabUI.fetch);
      const requestId = Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
        byte => byte.toString(16).padStart(2, '0')).join('');
      state.busy = true;
      state.details = undefined;
      state.status = '正在等待板卡进入下载模式并核对串口…';
      draw();
      let id: string | undefined;
      try {
        let started: {task: Task};
        try {
          started = await api({action:'identify-slot', revision:state.inventory.revision, scan:state.scanId,
            slot:row.key, request_id:requestId, ...unrecognized});
        } catch (error) {
          const status = (error as {status?: number} | null)?.status;
          if (status && status < 500) throw error;
          started = await client.request<{task: Task}>('/api/task?request_id=' + encodeURIComponent(requestId))
            .catch(() => { throw new Error('控制回执未收到，请查看原任务和板卡状态。'); });
        }
        id = started.task?.id;
        const result = await client.watch(started.task, {key:''}, task => {
          if (task.progress?.phase === 'reading-board-serial') {
            state.status = 'USB 和串口已核对，正在读取板载序列号…';
            draw();
          }
        }, present);
        if (!present()) return;
        if (!result?.serial) throw new Error('未取得已核验的板卡序列号');
        state.serial = result.serial;
        if (!state.inventory.boards.some(board => board.serial === state.serial)) state.inventory.boards.push({serial:state.serial});
        bind(row);
        state.status = '已识别 ' + state.serial + '。核对槽位后点击保存接线。';
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) {
          state.details = id;
          draw();
        }
      }
    }

    async function save() {
      if (!present() || state.busy || !state.inventory || !state.scanId || (unrecognized && !state.serial)) return;
      const rows = allRows();
      const lines = rows.filter(row => state.changes.has(row.key)).map(row =>
        row.name + ' / ' + number(row) + '：' + (row.serial || '未绑定') + ' → ' + (state.changes.get(row.key)?.serial || '未绑定'));
      if (lines.length && !(confirmingHandoff(state) && state.changes.size === 1)
        && !global.confirm(lines.join('\n') + '\n\n保存并立即应用这些接线？')) return;
      state.busy = true;
      draw();
      try {
        await api({action:'save', revision:state.inventory.revision, scan:state.scanId, changes:Object.fromEntries(state.changes)});
        global.dispatchEvent(new Event('decklab-wiring-saved'));
        if (present()) dialog.close();
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    const actions: WiringActions = {
      close: () => dialog.close(),
      origin: value => { state.origin = value; state.token = ''; clearScan(); state.status = ''; draw(); },
      token: value => { state.token = value; clearScan(); state.status = ''; draw(); },
      scan,
      controller: value => { state.controller = value; draw(); },
      filter: value => { state.query = value.trim().toLowerCase(); draw(); },
      pending: (row, selected, allowed) => { pending(row, selected, allowed); updateDraft(); draw(); },
      bind: row => { bind(row); updateDraft(); draw(); },
      undo: () => { state.changes.clear(); updateDraft(); draw(); },
      identify,
      save,
      details: openTaskDetails,
    };
    function draw() {
      render(h(WiringDialog, {title, state, actions, unrecognized:!!unrecognized}), dialog);
    }

    dialog.addEventListener('close', () => {
      state.token = '';
      if (active === dialog) active = null;
      render(null, dialog);
      dialog.remove();
    });
    draw();
    dialog.showModal();
    try {
      const inventory = await api<Inventory>({action:'list', serial:state.serial});
      if (!present()) return;
      state.inventory = inventory;
      const bound = inventory.bindings.find(row => state.serial && row.serial === state.serial);
      state.origin = (bound || inventory.handoff)?.origin || inventory.connections[0] || '';
      if (state.origin) await scan('discover');
      else draw();
    } catch (error) {
      if (present()) {
        state.status = errorText(error);
        draw();
      }
    }
  }
  global.DeckLabControlSlots = {open};
})(window);
