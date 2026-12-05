/* Owner-only wiring editor. A draft belongs to a single scan and controller origin. */
(function (browser: Window) {
  'use strict';

  interface Slot {
    key: string;
    name: string;
    area: string;
    entities: Record<string, string>;
    timed_power?: boolean;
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
  interface Binding {origin: string; key: string; serial: string; suspended_on?: string}
  interface Controller {
    id: string;
    origin: string;
    name: string;
    area: string;
    credential_saved: boolean;
  }
  interface SerialController {
    key: string;
    connection_id: string;
    label: string;
    port: string;
    slots: number[];
    power_slots: number[];
    number?: number;
  }
  interface SerialBinding {
    serial: string;
    controller_key: string;
    slot: number;
    allow_agent: boolean;
    fallback: boolean;
  }
  interface Inventory {
    revision: string;
    connections: string[];
    controllers: Controller[];
    boards: Board[];
    bindings: Binding[];
    serial_controllers?: SerialController[];
    serial_bindings?: SerialBinding[];
    handoff?: {origin: string; key: string};
  }
  interface SerialDraft {
    serial: string;
    controller: string;
    slot: number | null;
    allowAgent: boolean;
    fallback: boolean;
    controllerNumber: string;
  }
  interface Scan {
    scan: string;
    origin: string;
    slots: Slot[];
    controllers: Controller[];
  }
  interface Delta {serial: string; allow_agent: boolean; move_from?: {origin: string; key: string}}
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
    local: SerialDraft;
    networkOpen: boolean;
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
    identifyLocal: () => void;
    save: () => void;
    local: (patch: Partial<SerialDraft>) => void;
    saveLocal: () => void;
    saveNumber: () => void;
    removeLocal: () => void;
    network: (open: boolean) => void;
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

  function savedLocal(inventory: Inventory, serial: string) {
    return inventory.serial_bindings?.find(binding => binding.serial === serial);
  }

  function localDraft(inventory: Inventory | null, serial: string): SerialDraft {
    const binding = inventory && savedLocal(inventory, serial);
    const controllers = inventory?.serial_controllers;
    const controller = binding?.controller_key || (controllers?.length === 1 ? controllers[0].key : '');
    const number = controllers?.find(item => item.key === controller)?.number;
    return {serial, controller, controllerNumber:number?.toString() || '',
      slot:binding?.slot ?? null, allowAgent:binding?.allow_agent || false, fallback:binding?.fallback || false};
  }

  function networkFallback(inventory: Inventory, draft: SerialDraft) {
    const matches = inventory.bindings.filter(binding => binding.serial === draft.serial && !binding.suspended_on
      && draft.slot !== null && binding.key.slice(binding.key.lastIndexOf('/') + 1) === String(draft.slot));
    return matches.length === 1 ? matches[0] : null;
  }

  function localSlotAvailable(inventory: Inventory, draft: SerialDraft, slot: number) {
    return !inventory.serial_bindings?.some(binding =>
      binding.controller_key === draft.controller && binding.slot === slot && binding.serial !== draft.serial);
  }

  function canUseLocalSlot(inventory: Inventory, draft: SerialDraft) {
    const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
    const numberSaved = !draft.controllerNumber || draft.controllerNumber === controller?.number?.toString();
    return !!(numberSaved && controller?.connection_id && draft.slot !== null
      && controller.slots.includes(draft.slot) && localSlotAvailable(inventory, draft, draft.slot));
  }

  function canSaveLocal(inventory: Inventory, draft: SerialDraft) {
    const board = inventory.boards.find(item => item.serial === draft.serial);
    return !!(board && (board.uart || board.flash_usb) && canUseLocalSlot(inventory, draft));
  }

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
    const labels: Record<string, string> = {reset:'复位', 'enter-download':'下载模式', 'power-on':'上电', 'power-off':'断电'};
    const actions = Object.keys(row.entities).map(action => labels[action]).filter(Boolean);
    if (row.timed_power) actions.push('电源按键');
    return actions.join('、');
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

  function SerialSource({state, actions, unrecognized}: {
    state: WiringState; actions: WiringActions; unrecognized: boolean;
  }) {
    const inventory = state.inventory;
    const controllers = inventory?.serial_controllers;
    if (!inventory || !controllers) return null;
    const draft = state.local;
    const binding = savedLocal(inventory, draft.serial);
    const controller = controllers.find(item => item.key === draft.controller);
    const fallback = networkFallback(inventory, draft);
    const fallbackController = fallback && inventory.controllers?.find(
      item => item.origin === fallback.origin && item.id === fallback.key.split('/')[0]);
    const recognizing = unrecognized && !state.serial;
    const validNumber = /^[1-9][0-9]{0,3}$/.test(draft.controllerNumber);
    return h('section', {className:'wiring-local', 'aria-labelledby':'wiring-local-title'},
      h('h3', {id:'wiring-local-title'}, 'USB 串口接线'),
      h(Fragment, null,
          h('fieldset', {className:'wiring-source'},
            h('label', {className:'ft-field'}, '串口控制器',
              h('select', {id:'wiring-local-controller', value:draft.controller,
                disabled:!controllers.length,
                onChange:(event: SelectChange) => actions.local({controller:event.currentTarget.value, slot:null, fallback:false,
                  controllerNumber:controllers.find(item => item.key === event.currentTarget.value)?.number?.toString() || ''})},
              h('option', {value:''}, '请选择控制器'),
              draft.controller && !controller ? h('option', {value:draft.controller, disabled:true}, '已绑定的控制器未连接') : null,
              controllers.map(item => h('option', {key:item.key, value:item.key, 'data-i18n-ignore':''},
                [item.label || item.key, item.port].filter(Boolean).join(' · '))))),
            controller ? h(Fragment, null,
              h('label', {className:'ft-field'}, '控制板本地编号',
                h('input', {id:'wiring-controller-number', type:'number', min:1, max:9999, step:1,
                  value:draft.controllerNumber, onInput:event => actions.local({controllerNumber:event.currentTarget.value})})),
              h('button', {type:'button', disabled:!validNumber || Number(draft.controllerNumber) === controller.number
                || state.busy || !!state.changes.size, onClick:actions.saveNumber}, '保存编号')) : null),
          h('fieldset', {className:'wiring-source'},
            !state.serial && !recognizing ? h('label', {className:'ft-field'}, '开发板',
              h('select', {id:'wiring-local-board', value:draft.serial,
                onChange:(event: SelectChange) => actions.local({serial:event.currentTarget.value})},
              h('option', {value:''}, '请选择开发板'),
              inventory.boards.filter(board => board.uart || board.flash_usb || savedLocal(inventory, board.serial))
                .map(board => h('option', {key:board.serial, value:board.serial, 'data-i18n-ignore':''},
                  [board.label, board.serial, board.uart].filter(Boolean).join(' · '))))) : null,
            h('label', {className:'ft-field'}, '槽位',
              h('select', {id:'wiring-local-slot', value:draft.slot === null ? '' : String(draft.slot), disabled:!controller,
                onChange:(event: SelectChange) => {
                  const value = event.currentTarget.value;
                  actions.local({slot:value === '' ? null : Number(value), fallback:false});
                }},
              h('option', {value:''}, '请选择槽位'),
              !controller && draft.slot !== null ? h('option', {value:String(draft.slot)}, '槽位 ' + draft.slot) : null,
              (controller?.slots || []).map(slot => h('option', {key:slot, value:String(slot),
                disabled:!localSlotAvailable(inventory, draft, slot)}, '槽位 ' + slot))))),
          !controllers.length ? h('p', {className:'log-note'}, '未检测到可绑定的 USB 串口控制器。') : null,
          controller?.power_slots.includes(0) ? h('p', {className:'log-note'},
            '槽位 0 电源键按 1 秒唤醒、3 秒开机、8 秒关机。') : null,
          !recognizing ? h('div', {className:'wiring-local-options'},
            h('label', null, h('input', {type:'checkbox', checked:draft.allowAgent, disabled:!draft.serial || !controller,
              onChange:event => actions.local({allowAgent:event.currentTarget.checked})}), ' 允许 AI'),
            fallback && controller ? h('label', null,
              h('input', {id:'wiring-local-fallback', type:'checkbox', checked:draft.fallback,
                onChange:event => actions.local({fallback:event.currentTarget.checked})}),
              ' 确认为同一控制器并启用 Home Assistant 兜底',
              h('small', {className:'log-note', 'data-i18n-ignore':''},
                [fallbackController?.area, fallbackController?.name || fallback.key, fallback.origin].filter(Boolean).join(' · '))) : null)
            : h('p', {className:'log-note'}, '选择接线槽位，DeckLab 会让板卡进入下载模式，核对刷机 USB 与原串口后读取板号。'),
          h('div', {className:'ft-actions'},
            state.changes.size ? h('small', {className:'log-note'}, '请先保存或撤销网络接线变更。') : null,
            binding ? h('button', {type:'button', disabled:!!state.changes.size,
              onClick:actions.removeLocal}, '移除串口接线') : null,
            recognizing
              ? h('button', {type:'button', className:'pri', disabled:!canUseLocalSlot(inventory, draft),
                  onClick:actions.identifyLocal}, '进入下载模式并识别')
              : h('button', {type:'button', className:'pri', disabled:!canSaveLocal(inventory, draft) || !!state.changes.size,
                  onClick:actions.saveLocal}, '保存串口接线'))));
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
        h(SerialSource, {state, actions, unrecognized}),
        state.inventory?.serial_controllers
          ? h('details', {className:'wiring-network', open:state.networkOpen,
              onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => actions.network(event.currentTarget.open)},
              h('summary', null, 'Home Assistant 网络接线'),
              h(SlotSource, {state, actions}), h(SlotInventory, {state, actions, unrecognized}))
          : h(Fragment, null, h(SlotSource, {state, actions}), h(SlotInventory, {state, actions, unrecognized}))),
      h('div', {className:'ft-actions wiring-footer'},
        h('span', {role:'status'}, state.status,
          taskId && details ? h('button', {type:'button', onClick:() => details(taskId)}, '任务详情') : null),
        state.networkOpen ? h('button', {type:'button', className:'pri',
          disabled:state.busy || !state.scanId || (unrecognized && !state.serial),
          onClick:actions.save}, confirmingHandoff(state) ? '确认换板接线' : '保存接线') : null));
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
      groups:null, changes:new Map(), controller:'', controllers:[], query:'', handoff:null, busy:false, status:'',
      local:localDraft(null, serial || ''), networkOpen:true};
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

    async function identify(row?: Slot) {
      const {inventory, local:draft} = state;
      if (!present() || state.busy || !inventory || !unrecognized || state.serial) return;
      let selection: object, confirmation: string;
      if (row) {
        if (!state.scanId || row.occupied_online || !row.entities['enter-download']) return;
        selection = {action:'identify-slot', scan:state.scanId, slot:row.key};
        confirmation = '确认让 ' + row.name + ' · 槽位 ' + number(row) + ' 进入下载模式？板卡会复位。';
      } else {
        if (!canUseLocalSlot(inventory, draft)) return;
        const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
        if (!controller) return;
        selection = {action:'identify-serial-slot', controller_key:controller.key,
          controller_connection_id:controller.connection_id, slot:draft.slot};
        confirmation = '确认让 ' + (controller.label || controller.key) + ' · 槽位 ' + draft.slot + ' 进入下载模式？板卡会复位。';
      }
      if (!global.confirm(confirmation + (targetPort ? '\n目标板串口：' + targetPort : ''))) return;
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
          started = await api({...selection, revision:inventory.revision, request_id:requestId, ...unrecognized});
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
          } else if (task.progress?.phase === 'checking-usb-identity') {
            state.status = '控制器已确认，正在等待下载 USB 并核对原串口…';
            draw();
          }
        }, present);
        if (!present()) return;
        if (!result?.serial) throw new Error('未取得已核验的板卡序列号');
        state.serial = result.serial;
        if (!inventory.boards.some(board => board.serial === state.serial)) {
          inventory.boards.push({serial:state.serial, uart:targetPort});
        }
        if (row) {
          state.local = localDraft(inventory, state.serial);
          bind(row);
          state.status = '已识别 ' + state.serial + '。核对槽位后点击保存接线。';
        } else {
          state.local = {...draft, serial:state.serial};
          state.status = '已识别 ' + state.serial + '。核对槽位后点击保存串口接线。';
        }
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
      const changes = new Map(state.changes);
      const lines = rows.flatMap(row => {
        const change = changes.get(row.key);
        if (!change) return [];
        const prior = state.inventory?.bindings.find(binding => binding.serial === change.serial
          && (binding.origin !== state.origin || binding.key !== row.key));
        const line = row.name + ' / ' + number(row) + '：' + (row.serial || '未绑定') + ' → ' + (change.serial || '未绑定');
        const priorChange = prior?.origin === state.origin && changes.get(prior.key);
        if (!prior || priorChange && priorChange.serial !== change.serial) return [line];
        const controller = state.inventory?.controllers.find(item => item.origin === prior.origin
          && item.id === prior.key.split('/')[0]);
        changes.set(row.key, {...change, move_from:{origin:prior.origin, key:prior.key}});
        return [line, '解除旧接线 · ' + (controller?.name || prior.key.split('/')[0])
          + ' / ' + prior.key.split('/')[1] + ' · ' + change.serial];
      });
      const moving = [...changes.values()].some(change => change.move_from);
      if (lines.length && (moving || !(confirmingHandoff(state) && changes.size === 1))
        && !global.confirm(lines.join('\n') + '\n\n保存并立即应用这些接线？')) return;
      state.busy = true;
      draw();
      try {
        await api({action:'save', revision:state.inventory.revision, scan:state.scanId, changes:Object.fromEntries(changes)});
        global.dispatchEvent(new Event('decklab-wiring-saved'));
        if (present()) dialog.close();
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    async function applyLocal(remove: boolean) {
      const {inventory, local: draft} = state;
      if (!present() || !inventory || state.busy || state.changes.size) return;
      let payload: object;
      if (remove) {
        if (!savedLocal(inventory, draft.serial) || !global.confirm('移除开发板 ' + draft.serial + ' 的串口接线？')) return;
        payload = {action:'remove-serial', revision:inventory.revision, serial:draft.serial};
      } else {
        if (!canSaveLocal(inventory, draft)) return;
        const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
        if (!controller) return;
        payload = {action:'save-serial', revision:inventory.revision, controller_key:controller.key,
          connection_id:controller.connection_id, serial:draft.serial, slot:draft.slot, allow_agent:draft.allowAgent,
          fallback:!!networkFallback(inventory, draft) && draft.fallback};
      }
      sequence++;
      state.busy = true;
      state.status = '';
      draw();
      try {
        await api(payload);
        global.dispatchEvent(new Event('decklab-wiring-saved'));
        if (present()) dialog.close();
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    async function saveNumber() {
      const {inventory, local: draft} = state;
      const controller = inventory?.serial_controllers?.find(item => item.key === draft.controller);
      if (!present() || !inventory || !controller || state.busy || state.changes.size
        || !/^[1-9][0-9]{0,3}$/.test(draft.controllerNumber)) return;
      const number = Number(draft.controllerNumber);
      state.busy = true;
      draw();
      try {
        const saved = await api<{revision: string}>({action:'number-serial', revision:inventory.revision,
          controller_key:controller.key, connection_id:controller.connection_id, number});
        if (!present()) return;
        inventory.revision = saved.revision;
        controller.number = number;
        controller.label = 'ESPHome #' + number;
        clearScan();
        state.status = '已保存控制板编号';
        global.dispatchEvent(new Event('decklab-wiring-saved'));
      } catch (error) {
        if (present()) state.status = errorText(error);
      } finally {
        state.busy = false;
        if (present()) draw();
      }
    }

    function autoScan() {
      if (state.origin && (state.controller || !state.controllers.length)) return scan('discover');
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
      identifyLocal: () => identify(),
      save,
      local: patch => {
        if (patch.serial === undefined) state.local = {...state.local, ...patch};
        else {
          const draft = localDraft(state.inventory, patch.serial);
          const {controller, controllerNumber} = state.local;
          state.local = controller ? {...draft, controller, controllerNumber,
            slot:draft.controller === controller ? draft.slot : null,
            fallback:draft.controller === controller && draft.fallback} : draft;
        }
        state.status = '';
        draw();
      },
      saveLocal: () => applyLocal(false),
      saveNumber,
      removeLocal: () => applyLocal(true),
      network: open => {
        if (open === state.networkOpen) return;
        state.networkOpen = open;
        draw();
        if (open && !state.scanId) void autoScan();
      },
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
      state.local = localDraft(inventory, state.serial);
      const attachedController = inventory.serial_controllers?.find(item => item.key === unrecognized?.key
        && item.connection_id === unrecognized?.connection_id);
      if (attachedController) {
        unrecognized = null;
        state.local.controller = attachedController.key;
        state.local.controllerNumber = attachedController.number?.toString() || '';
      }
      state.networkOpen = !!unrecognized || !(inventory.serial_controllers?.length || inventory.serial_bindings?.length);
      const bound = inventory.bindings.find(row => state.serial && row.serial === state.serial)
        || inventory.handoff;
      state.origin = bound?.origin || inventory.connections[0] || '';
      state.controller = bound?.key.split('/')[0] || '';
      state.controllers = (inventory.controllers || []).filter(item => item.origin === state.origin);
      draw();
      if (state.networkOpen) await autoScan();
    } catch (error) {
      if (present()) {
        state.status = errorText(error);
        draw();
      }
    }
  }
  global.DeckLabControlSlots = {open};
})(window);
