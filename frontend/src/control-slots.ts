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
  interface Controller {
    id: string;
    origin: string;
    name: string;
    area: string;
    credential_saved: boolean;
  }
  interface Inventory {
    revision: string;
    connections: string[];
    controllers: Controller[];
    boards: Board[];
    bindings: Binding[];
    handoff?: {origin: string; key: string};
  }
  interface Scan {
    scan: string;
    origin: string;
    slots: Slot[];
    controllers: Controller[];
  }
  interface Delta {serial: string; allow_agent: boolean}
  interface Group {id: string; rows: Slot[]}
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
    controllers: Controller[];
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
    return [...groups].map(([id, slots]) => ({id, rows:slots}));
  }

  function slotCaption(row: Slot, inventory: Inventory): string {
    if (row.suspended) return inventory.handoff?.key === row.key ? '此串口已换板，待确认' : '换板待确认';
    if (!row.present) return '仅有已存记录';
    return Object.keys(row.entities).map(action => action === 'reset' ? '复位' : '下载模式').join('、');
  }

  function SlotSource({state, actions}: {state: WiringState; actions: WiringActions}) {
    const origins = state.inventory?.connections || [];
    const controller = state.controllers.find(item => item.id === state.controller);
    return h('fieldset', {className:'wiring-source', disabled:!state.inventory},
      h('label', {className:'ft-field'}, 'Home Assistant 地址',
        h('input', {type:'url', placeholder:'https://ha.example.com', list:'wiring-origins', value:state.origin,
          onChange:event => actions.origin(event.currentTarget.value)})),
      h('datalist', {id:'wiring-origins'}, origins.map(value => h('option', {key:value, value}, value))),
      h('label', {className:'ft-field'}, '板卡控制器',
        h('select', {value:state.controller, disabled:!state.controllers.length,
          onChange:(event: SelectChange) => actions.controller(event.currentTarget.value)},
          h('option', {value:''}, state.controllers.length ? '请选择控制器' : '检测后选择控制器'),
          state.controllers.map(item => h('option', {key:item.id, value:item.id, 'data-i18n-ignore':''},
            [item.area, item.name || item.id].filter(Boolean).join(' · '))))),
      h('label', {className:'ft-field'}, controller ? '此控制器的访问令牌' : '用于检测的访问令牌',
        h('input', {type:'password', autocomplete:'new-password', value:state.token,
          placeholder:controller?.credential_saved ? '已保存，留空沿用' : '填写此控制器所属账号的令牌',
          onInput:event => actions.token(event.currentTarget.value)})),
      h('button', {type:'button', onClick:() => actions.scan('discover')}, controller ? '读取槽位' : '检测控制器'),
      h('button', {type:'button', disabled:!state.controller || !!state.token || !origins.includes(state.origin),
        onClick:() => actions.scan('saved')}, '查看已存接线'),
      !controller && state.controllers.length ? h('small', {className:'wiring-source-help'},
        '请选择要绑定的控制器。Home Assistant 单独校验每次控制操作的权限。') : null);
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
    if (!groups.length) return state.controller ? h('p', null, '未发现板控槽位') : null;
    const rows = groups.find(group => group.id === state.controller)?.rows || [];
    const showHandoff = handoff && confirmingHandoff(state) && rows.includes(handoff);
    return h(Fragment, null,
      state.serial || unrecognized ? null : h('label', {className:'ft-field'}, '查找板卡',
        h('input', {type:'search', placeholder:'标签、序列号、串口或刷机 USB',
          onInput:event => actions.filter(event.currentTarget.value)})),
      h('div', null,
        showHandoff ? h('p', {className:'wiring-handoff'}, '已选槽位 ' + number(handoff) + '。请核对新板接在同一控制槽位。',
          h('small', {'data-i18n-ignore':''}, handoff.serial + ' → ' + state.serial)) : null,
        rows.map(row => h(SlotRow, {key:row.key, row, inventory, state, actions, unrecognized}))));
  }

  function WiringDialog({title, state, actions, unrecognized, targetPort}: {
    title: string; state: WiringState; actions: WiringActions; unrecognized: boolean; targetPort?: string;
  }) {
    const taskId = state.details, details = actions.details;
    return h(Fragment, null,
      h('div', {className:'agent-share-head'},
        h('strong', {id:'wiring-title'}, title),
        h('button', {type:'button', onClick:actions.close}, '关闭')),
      h('div', {className:'wiring-body', inert:state.busy},
        unrecognized ? h('p', null,
          targetPort ? h('strong', {'data-i18n-ignore':''}, targetPort + ' · ') : null,
          '请确认当前串口接的是目标板，并核对目标板的刷机 USB 与控制槽位。') : null,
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
    const result: T & {error?: string; blocking_task_id?: string} = await response.json();
    if (!response.ok) {
      throw Object.assign(new Error(result.error || '工位请求失败'), {
        status:response.status, blockingTask:result.blocking_task_id,
      });
    }
    return result;
  }

  async function open(serial?: string | null, unrecognized?: PendingDevice | null,
    openTaskDetails?: (id: string) => void, targetPort?: string) {
    if (active) return;
    const dialog = document.createElement('dialog');
    active = dialog;
    dialog.className = 'wiring-dialog';
    dialog.setAttribute('aria-labelledby', 'wiring-title');
    document.body.appendChild(dialog);
    const title = serial ? '绑定控制槽位 · ' + serial : '工位接线';
    const state: WiringState = {inventory:null, serial:serial || '', origin:'', token:'', scanId:'',
      groups:null, changes:new Map(), controller:'', controllers:[], query:'', handoff:null, busy:false, status:''};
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
        const result = await api<Scan>({action, revision:state.inventory.revision, origin:state.origin.trim(),
          token:state.token, controller:state.controller});
        if (!present() || generation !== sequence) return;
        state.origin = result.origin;
        const controllers = new Map(state.controllers.map(item => [item.id, item]));
        // A scoped response can contain just the selected controller.
        for (const item of result.controllers) controllers.set(item.id, item);
        state.controllers = [...controllers.values()].sort((left, right) =>
          (left.area + left.name).localeCompare(right.area + right.name));
        state.groups = groupSlots(result.slots);
        state.scanId = result.scan;
        const handoff = state.inventory.handoff;
        state.handoff = state.serial && handoff?.origin === state.origin
          ? result.slots.find(row => row.key === handoff.key && row.present && row.suspended) || null : null;
        if (state.handoff) bind(state.handoff);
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
      const slot = row.name + ' · 槽位 ' + number(row);
      if (!global.confirm('确认让 ' + slot + ' 进入下载模式？板卡会复位。'
        + (targetPort ? '\n目标板串口：' + targetPort : ''))) return;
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
        if (present()) {
          const blocker = (error as {blockingTask?: string} | null)?.blockingTask;
          if (blocker && /^[a-f0-9]{24}$/.test(blocker)) id = blocker;
          state.status = errorText(error);
        }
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
      origin: value => {
        if (state.origin === value.trim()) return;
        state.origin = value.trim();
        state.token = '';
        state.controller = '';
        state.controllers = (state.inventory?.controllers || []).filter(item => item.origin === state.origin);
        clearScan();
        state.status = '';
        draw();
      },
      token: value => { state.token = value; clearScan(); state.status = ''; draw(); },
      scan,
      controller: value => {
        if (state.controller === value) return;
        // The token entered for the first discovery must be explicitly assigned.
        // Switching from an already selected controller never carries its token.
        if (state.controller) state.token = '';
        state.controller = value;
        clearScan();
        state.status = '';
        draw();
        if (value && (state.token || state.controllers.some(item => item.id === value && item.credential_saved))) {
          void scan('discover');
        }
      },
      filter: value => { state.query = value.trim().toLowerCase(); draw(); },
      pending: (row, selected, allowed) => { pending(row, selected, allowed); updateDraft(); draw(); },
      bind: row => { bind(row); updateDraft(); draw(); },
      undo: () => { state.changes.clear(); updateDraft(); draw(); },
      identify,
      save,
      details: openTaskDetails,
    };
    function draw() {
      render(h(WiringDialog, {title, state, actions, unrecognized:!!unrecognized, targetPort}), dialog);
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
      const bound = inventory.bindings.find(row => state.serial && row.serial === state.serial)
        || inventory.handoff;
      state.origin = bound?.origin || inventory.connections[0] || '';
      state.controller = bound?.key.split('/')[0] || '';
      state.controllers = (inventory.controllers || []).filter(item => item.origin === state.origin);
      draw();
      if (state.origin && (state.controller || !state.controllers.length)) await scan('discover');
    } catch (error) {
      if (present()) {
        state.status = errorText(error);
        draw();
      }
    }
  }
  global.DeckLabControlSlots = {open};
})(window);
