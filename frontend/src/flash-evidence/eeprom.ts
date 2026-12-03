// EEPROM actions use the selected physical USB attachment and its recorded state.
(function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  const saving = '正在保存 EEPROM…', verified = '已回读校验，下次启动生效。';
  const uncertain = '保存结果未确认，请重新读取设备存储。', reread = '请重新检测 USB 后读取板载身份。';
  type Field = 'mac' | 'serial';
  type IdentityAction = 'eeprom-read' | 'eeprom-save';
  interface USB {port_path?: number[]}
  interface Board {target_id?: string; target_generation?: string; usb?: USB; present?: boolean; serial?: string;
    priorityInventory?: Task}
  interface Reading {operation: string; target_id: string; target_generation: string; usb: USB; mac: string; serial: string; verify_result?: string}
  interface ReadTask {id: string}
  interface PendingIdentity {request: string; target: string; generation: string; port?: string;
    action: IdentityAction; field: Field; value: string}
  interface Priority {state: string; verify_result?: string}
  interface Task {id: string; state: string; result?: {target_generation?: string};
    flash?: {resolved_serial?: string; native_prepare?: string; native_priority?: string; source_inventory_task_id?: string;
      target_id?: string; operation?: string; native_execute?: string; boot_priority_change?: Priority; recovery_required?: boolean;
      storage_inventory?: {priority_source?: string; boot_priority_editable?: boolean}}}
  interface Context {board: Board | null; sequence: number; busy: boolean; task: Task | null; flow: string;
    identitySupported: boolean; identityWriteSupported: boolean; identityTaskResume: boolean; selecting: boolean}
  interface Options {
    byId(id: string): HTMLElement;
    context(): Context;
    port(board: Board): string;
    scope(board: Board): object;
    requestId(): string;
    current(board: Board, sequence: number): boolean;
    busy(value: boolean): void;
    invalidate(): void;
    observe(job: Task, board: Board, sequence: number): void;
    status(message: string, failed?: boolean): void;
    client: {
      request(route: '/api/flash-target', payload: object): Promise<{task: ReadTask}>;
      request(route: `/api/task?${string}`): Promise<{task: Task; change?: Priority}>;
      request(route: '/api/flash-selection', payload: object): Promise<{task?: Task; change?: Priority}>;
      watch(task: ReadTask, context: {key: string}, update: null, current: () => boolean): Promise<Reading | null>;
    };
  }
  interface IdentityProps {
    location: string; disabled: boolean; writeSupported: boolean; pending?: IdentityAction; current?: Reading;
    field: Field; value: string; hint: string; note: string;
    input(): void; change(): void; read(): void; save(): void;
  }
  function IdentityEditor(p: IdentityProps) {
    return h(Fragment,null,
      h('summary',null,p.writeSupported ? '修改板载序列号或 MAC' : '板载序列号与 MAC'),
      h('p',{id:'fl-identity-location',class:'fl-hint'},p.location),
      h('button',{type:'button',id:'fl-identity-read',disabled:p.disabled,onClick:p.read},p.pending === 'eeprom-save' ? '查询原修改任务'
        : p.pending === 'eeprom-read' ? '查询原读取任务' : '读取板载身份'),
      h('div',{id:'fl-identity-editor',hidden:!p.current},
        h('p',{id:'fl-identity-current',class:'log-note','data-i18n-ignore':''},p.current ? 'SN '+(p.current.serial||'—')+' · MAC '+(p.current.mac||'—') : ''),
        h('div',{class:'fl-discovery',hidden:!p.writeSupported},
          h('label',{class:'ft-field'},'修改字段',h('select',{id:'fl-identity-field',value:p.field,onChange:p.change},
            h('option',{value:'serial'},'板卡序列号'), h('option',{value:'mac'},'以太网基础 MAC'))),
          h('label',{class:'ft-field'},'新值',h('input',{id:'fl-identity-value',type:'text',autoComplete:'off',spellcheck:false,maxLength:32,
            'aria-describedby':'fl-identity-current fl-identity-hint',value:p.value,onInput:p.input}))),
        h('button',{type:'button',id:'fl-identity-save',class:'pri',hidden:!p.writeSupported,
          disabled:!p.writeSupported || !p.current || p.disabled || !!p.hint,onClick:p.save},'确认修改'),
        h('span',{id:'fl-identity-hint',class:'log-note',role:'status',hidden:!p.hint},tr(p.hint))),
      h('p',{id:'fl-identity-status',class:'log-note',role:'status'},p.note));
  }
  interface BootProps {disabled: boolean; value: string; saved: string; note: string; lookup: boolean;
    change(): void; save(): void}
  function BootEditor(p: BootProps) {
    return h(Fragment,null,h('summary',null,'修改板上启动介质'),
      h('label',{class:'ft-field'},'EEPROM 优先启动介质',h('select',{id:'fl-boot-priority',value:p.value,disabled:p.disabled || p.lookup,onChange:p.change},
        h('option',{value:''},'请选择'),h('option',{value:'UFS'},'UFS'),h('option',{value:'SSD'},'SSD / NVMe'),
        h('option',{value:'MMC'},'eMMC / SD'),h('option',{value:'USB'},'USB'))),
      h('button',{type:'button',id:'fl-boot-save',disabled:p.disabled || !p.lookup && (!p.value || p.saved===p.value),onClick:p.save},
        p.lookup ? '查询原修改任务' : '保存到 EEPROM'),
      h('span',{id:'fl-boot-status',class:'log-note',role:'status'},tr(p.note)));
  }
  function mountEEPROM(options: Options) {
    const $ = options.byId, identity = $('fl-identity'), boot = $('fl-boot-config');
    const valueOf = (id: string) => ($(id) as HTMLInputElement).value;
    let attachment: Board | null = null, generation: string | undefined;
    let receipt: {id: string; result: Reading} | undefined, note = '', draft = '', field: Field = 'serial';
    let pending: PendingIdentity | undefined;
    let bootValue = '', bootSourceId = '';
    let bootRequest: {job: string; value: string; expected: string; request_id: string; lookup?: boolean} | undefined;
    function showIdentity() {
      const {board,flow,identitySupported,identityWriteSupported,busy,task} = options.context();
      if (attachment !== board || generation !== board?.target_generation) {
        attachment = board; generation = board?.target_generation; receipt = undefined; draft = note = '';
        if (pending && (pending.target !== board?.target_id || pending.port !== board?.usb?.port_path?.join('.'))) pending = undefined;
      }
      const active = task?.state === 'running' || task?.state === 'queued';
      const location = board?.target_id && options.port(board);
      identity.hidden = flow !== 'normal' || !identitySupported;
      const disabled = identity.hidden || busy || active || !location || !generation || board?.present === false;
      const current = receipt?.result, value = draft.trim();
      const unchanged = current && (field === 'mac' ? current.mac.toLowerCase() === value.toLowerCase() : current.serial === value);
      const hint = !identityWriteSupported || !current || disabled ? '' : !value ? '请输入新的序列号或 MAC 地址。' : unchanged ? '新值与板上当前值相同，无需写入。' : '';
      render(h(IdentityEditor,{location:location ? location+' · '+tr(active ? '请先结束当前刷机准备或等待任务完成。'
        : identityWriteSupported ? '修改仅作用于此 USB 口上的板卡。' : '读取此 USB 口上的板载身份。')
        : tr('请让目标板进入下载模式，再按物理 USB 位置选择设备。'),
        disabled, writeSupported:identityWriteSupported, pending:pending?.action, current, field, value:draft, hint, note,
        input:() => { draft = valueOf('fl-identity-value'); showIdentity(); },
        change:() => { field = valueOf('fl-identity-field') === 'mac' ? 'mac' : 'serial'; draft=''; showIdentity(); },
        read:() => editIdentity(pending?.action === 'eeprom-save'), save:() => editIdentity(true)}), identity);
    }
    async function editIdentity(writing: boolean) {
      const {board,sequence,identityTaskResume} = options.context(), previous = receipt, original = pending;
      if (!board?.target_id || !board.target_generation || !($('flash-dialog') as HTMLDialogElement).open
          || ($(writing && !original ? 'fl-identity-save' : 'fl-identity-read') as HTMLButtonElement).disabled) return;
      const target = board.target_id, before = board.target_generation, action = writing ? 'eeprom-save' : 'eeprom-read';
      const payload = {actor:'web',target_id:target,target_generation:before,action,request_id:original?.request || options.requestId()};
      const port = board.usb?.port_path?.join('.'), changedField = original?.field ?? field, value = original?.value ?? draft.trim();
      if (writing && !original) {
        if (!previous || previous.result.target_generation !== before) return;
        const label = tr(changedField === 'serial' ? '板卡序列号' : '以太网基础 MAC');
        if (!browser.confirm(options.port(board)+'\n'+label+'  '+(previous.result[changedField]||'—')+' → '+value)) return;
        Object.assign(payload,{field:changedField,value,read_id:previous.id});
      }
      if (identityTaskResume && !original) pending = {request:payload.request_id,target,port,action,field:changedField,value,generation:before};
      receipt = undefined; note = tr(original ? writing ? '正在查询原修改任务…' : '正在查询原读取任务…'
        : writing ? saving : '正在读取板载身份…'); options.busy(true);
      const current = () => options.current(board,sequence) && board.target_generation === before;
      try {
        const {task} = original ? await options.client.request(
          `/api/task?request_id=${encodeURIComponent(original.request)}&target_id=${encodeURIComponent(target)}`
        ) : await options.client.request('/api/flash-target',payload);
        if (!current()) return;
        const result = await options.client.watch(task,{key:''},null,current);
        if (!result || !current()) return;
        if (!task.id || result.operation !== action || result.target_id !== target || !result.target_generation
            || typeof result.mac !== 'string' || typeof result.serial !== 'string' || !Array.isArray(result.usb?.port_path)
            || !result.usb.port_path.length || port && result.usb.port_path.join('.') !== port
            || writing && (result.verify_result !== 'verified' || result[changedField] !== (changedField === 'mac' ? value.toLowerCase() : value)))
          throw new Error(tr(writing ? uncertain : '任务响应与请求不匹配'));
        pending = undefined;
        if (original && original.generation !== before && result.target_generation !== before) {
          note = tr(writing ? '原修改已校验。请重新读取当前 USB 连接。' : reread);
          return;
        }
        board.target_generation = generation = result.target_generation; board.usb = result.usb; draft = '';
        if (writing || before !== generation) { board.serial = ''; options.invalidate(); }
        if (writing) note = tr('已回读校验。请重启板卡并重新识别。');
        else { receipt = {id:task.id,result}; note = ''; }
      } catch (error) {
        if (current()) {
          const failure = error as {status?: number; task?: Task};
          if (failure.task || failure.status && failure.status < 500) pending = undefined;
          const recovery = (identityTaskResume || original) && failure.task?.flash?.recovery_required;
          if (recovery) options.observe(failure.task!, board, sequence);
          const next = recovery ? '请先查看原任务并确认恢复。'
            : pending ? writing ? '请查询原修改任务。' : '请查询原读取任务。' : reread;
          note = (error instanceof Error ? error.message : String(error))+' · '+tr(next);
        }
      } finally { if (options.current(board,sequence)) options.busy(false); }
    }
    function priority(task: Task | null) {
      const source = task?.flash?.storage_inventory?.priority_source || '';
      return source.startsWith('eeprom:') ? source.slice(7) : '';
    }
    function bootTask({task, board}: Context) {
      return task || board?.priorityInventory || null;
    }
    function nativeBootSource(task: Task | null, board: Board | null) {
      return task?.state === 'completed' && task.flash?.native_prepare === 'native-storage-inventory-v1'
        && !!board?.target_id && task.flash.target_id === board.target_id
        && !!task.result?.target_generation && task.result.target_generation === board.target_generation;
    }
    function showBoot(resetValue = false) {
      const context = options.context(), {board,flow,selecting,busy} = context, task = bootTask(context);
      const change = task?.flash?.boot_priority_change, saved = priority(task);
      if (resetValue || bootSourceId !== (task?.id || '')) {
        bootValue = saved; bootSourceId = task?.id || '';
      }
      const protectedWorkspace = task?.flash?.native_execute === 'native-ready-flash-v1'
        && task.flash.operation === 'nor-workspace';
      boot.hidden = flow === 'fast' || protectedWorkspace || !task?.flash?.storage_inventory?.boot_priority_editable;
      const confirmed = change?.state === 'completed' && change.verify_result === 'verified';
      const lookup = bootRequest?.job === task?.id && bootRequest?.lookup === true;
      const disabled = boot.hidden || busy || !(selecting && (!change || confirmed) || nativeBootSource(task, board));
      const bootNote = lookup ? '请查询原修改任务。' : !change ? '下次启动生效。'
        : confirmed ? verified : change.state === 'running' ? saving : uncertain;
      render(h(BootEditor,{disabled,lookup,value:bootValue,saved,note:bootNote,
        change:() => { bootValue = valueOf('fl-boot-priority'); showBoot(); },save:savePriority}),boot);
      const serial = task?.flash?.resolved_serial || board?.serial;
      const label = $('fl-eeprom-identity'); label.hidden = !serial; label.textContent = serial ? 'SN '+serial : ''; label.dataset.i18nIgnore='';
    }
    async function savePriority() {
      const context = options.context(), {board,sequence} = context, task = bootTask(context);
      if (!board || !task || !($('flash-dialog') as HTMLDialogElement).open || ($('fl-boot-save') as HTMLButtonElement).disabled) return;
      const expected = priority(task) || '-', native = nativeBootSource(task, board);
      if (!bootRequest || bootRequest.job !== task.id || bootRequest.value !== bootValue || bootRequest.expected !== expected)
        bootRequest = {job:task.id,value:bootValue,expected,request_id:options.requestId()};
      const original = bootRequest, {value,request_id} = original;
      const current = () => options.current(board,sequence) && bootTask(options.context())?.id === task.id;
      options.busy(true); options.status(saving);
      try {
        const result = original.lookup && native ? await options.client.request(
          `/api/task?request_id=${encodeURIComponent(request_id)}&target_id=${encodeURIComponent(board.target_id!)}`
        ) : await options.client.request('/api/flash-selection',Object.assign(options.scope(board),
          {id:task.id,action:'boot-priority',value,expected,request_id}));
        if (!current()) return;
        if (!result.task || (native ? result.task.flash?.native_priority !== 'native-boot-priority-v1'
            || result.task.flash?.source_inventory_task_id !== task.id
            || result.task.flash?.target_id !== board.target_id : result.task.id !== task.id))
          throw new Error(tr(uncertain));
        const change = result.change || result.task.flash?.boot_priority_change;
        bootRequest = undefined;
        options.observe(result.task,board,sequence);
        if (native && (result.task.state === 'queued' || result.task.state === 'running')) return;
        if (change?.state !== 'completed' || change.verify_result !== 'verified') throw new Error(tr(uncertain));
        options.status(verified);
      } catch (error) {
        if (current()) {
          const http = (error as {status?: number}).status;
          if (native && (!http || http >= 500)) original.lookup = true;
          else if (native) bootRequest = undefined;
          options.status(error instanceof Error ? error.message : String(error),true);
        }
      }
      finally { if (options.current(board,sequence)) options.busy(false); }
    }
    function resetBoot() { bootRequest = undefined; bootSourceId = bootValue = ''; boot.hidden = true; }
    return {showIdentity,showBoot,resetBoot};
  }
  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence,{mountEEPROM});
})(window);
