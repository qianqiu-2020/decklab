import {BootEditor, IdentityEditor, type IdentityAction, type IdentityField} from './eeprom-view';

export interface EEPROMHandoff {
  previous_usb_endpoint?: string;
  previous_target_generation?: string;
}

export function matchesEEPROMPort(result: EEPROMHandoff & FlashTargetSnapshot, port: string, generation: string) {
  const path = result.usb?.port_path;
  if (!Array.isArray(path) || !path.length || !port) return false;
  if (path.join('.') === port) return true;
  // Only the collector can attest a move between USB 2 and USB 3 buses.
  return result.previous_usb_endpoint === port && result.previous_target_generation === generation
    && !!result.serial && !!result.target_generation && result.target_generation !== generation;
}

// EEPROM actions use the selected physical USB attachment and its recorded state.
export const {mountEEPROM} = (function (browser: Window) {
  'use strict';
  const {h, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;
  const saving = '正在保存 EEPROM…', verified = '已回读校验，下次启动生效。';
  const uncertain = '保存结果未确认，请重新读取设备存储。', reread = '请重新检测 USB 后读取板载身份。';
  interface USB {port_path?: number[]}
  type Board = FlashBoard;
  interface Reading extends EEPROMHandoff {operation: string; target_id: string; target_generation: string; usb: USB; mac: string; serial: string;
    priority_source?: string; verify_result?: string}
  interface ReadWatch {
    board: Board; sequence: number; generation: string;
    cancel?: () => void; stopping?: boolean; cancelUnknown?: boolean;
  }
  interface PendingIdentity {request: string; target: string; generation: string; port?: string;
    action: IdentityAction; field: IdentityField; value: string}
  interface Priority {state: string; verify_result?: string}
  type Task = FlashTaskReceipt;
  type ReadTask = Pick<Task, 'id' | 'kind' | 'state' | 'request_id' | 'progress' | 'flash' | 'cancel_requested'>;
  interface Context {board: Board | null; sequence: number; busy: boolean; task: Task | null; flow: string;
    identitySupported: boolean; identityWriteSupported: boolean; prioritySupported: boolean;
    identityTaskResume: boolean; needsIdentity: boolean; selecting: boolean}
  interface Options {
    byId(id: string): HTMLElement;
    context(): Context;
    port(board: Board): string;
    scope(board: Board): object;
    requestId(): string;
    current(board: Board, sequence: number): boolean;
    busy(value: boolean): void;
    invalidate(): void;
    readPriority(): void;
    refreshIdentity(board: Board, sequence: number, serial: string): Promise<boolean>;
    observe(job: Task, board: Board, sequence: number): void;
    status(message: string, failed?: boolean): void;
    copyText(text: string, silent?: boolean, container?: HTMLElement): boolean;
    client: {
      request(route: '/api/flash-target' | '/api/task-cancel', payload: object): Promise<{task: Task}>;
      request(route: `/api/task?${string}`): Promise<{task: Task; change?: Priority}>;
      request(route: '/api/flash-selection', payload: object): Promise<{task?: Task; change?: Priority}>;
      watch(task: ReadTask, context: {key: string; targetId: string}, update: ((job: Task) => void) | null, current: () => boolean): Promise<Reading | null>;
    };
  }
  function mountEEPROM(options: Options) {
    const $ = options.byId, identity = $('fl-identity'), boot = $('fl-boot-config');
    let attachment: Board | null = null, generation: string | undefined;
    let receipt: {id: string; result: Reading} | undefined, note = '', draft = '', field: IdentityField = 'serial';
    let pending: PendingIdentity | undefined;
    let reading: ReadWatch | undefined;
    let bootValue = '', bootSourceId = '', editingBoot = false;
    let bootRequest: {job: string; value: string; expected: string; request_id: string; lookup?: boolean} | undefined;
    function showIdentity() {
      const context = options.context();
      const {board,sequence,flow,identitySupported,identityWriteSupported,needsIdentity,busy,task} = context;
      if (reading && (reading.board !== board || reading.sequence !== sequence || reading.generation !== board?.target_generation)) reading = undefined;
      if (attachment !== board || generation !== board?.target_generation) {
        attachment = board; generation = board?.target_generation; receipt = undefined; draft = note = '';
        editingBoot = false;
        if (pending && (pending.target !== board?.target_id || pending.port !== board?.usb?.port_path?.join('.'))) pending = undefined;
      }
      const active = task?.state === 'running' || task?.state === 'queued';
      const location = board?.target_id && options.port(board);
      identity.hidden = !identitySupported || flow !== 'normal' && !needsIdentity;
      identity.dataset.required = String(needsIdentity);
      if (needsIdentity) (identity as HTMLDetailsElement).open = true;
      const disabled = identity.hidden || busy || active || !location || !generation || board?.present === false;
      const current = receipt?.result, value = draft.trim();
      const bootAvailable = !!(context.prioritySupported && current?.serial && current.serial === board?.serial
        && current.target_id === board.target_id && current.target_generation === generation);
      if (!identitySupported || flow !== 'normal' || board?.card) editingBoot = false;
      const unchanged = current && (field === 'mac' ? current.mac.toLowerCase() === value.toLowerCase() : current.serial === value);
      const hint = !identityWriteSupported || !current || disabled ? '' : !value ? '请输入新的序列号或 MAC 地址。' : unchanged ? '新值与板上当前值相同，无需写入。' : '';
      const instruction = reading ? '请保持供电和 USB 连接。'
        : pending ? pending.action === 'eeprom-read' ? '请查询原读取任务。' : '请查询原修改任务。'
        : active ? '请先结束当前刷机准备或等待任务完成。'
        : needsIdentity ? note ? '' : '请点击「读取板载身份」后继续。'
        : identityWriteSupported ? '修改仅作用于此 USB 口上的板卡。' : '读取此 USB 口上的板载身份。';
      render(h(IdentityEditor,{location:location ? instruction ? location+' · '+tr(instruction) : location
        : tr('请让目标板进入下载模式，再按物理 USB 位置选择设备。'),
        required:needsIdentity, disabled, writeSupported:identityWriteSupported, pending:pending?.action, current, field, value:draft, hint, note,
        k3:board?.chip === 'k3', bootAvailable, editingBoot,
        reading:!!reading, cancelRead:reading?.cancel, stopping:reading?.stopping,
        copyTarget:!disabled && current?.serial && current.serial === board?.serial ? () => {
          const {target_id, target_generation, serial} = current;
          const copied = options.copyText(JSON.stringify({target_id, target_generation, serial}, null, 2), true, identity);
          note = tr(copied ? 'USB 目标信息已复制' : '无法复制 USB 目标信息，请重试。');
          showIdentity();
        } : undefined,
        input:value => { draft = value; showIdentity(); },
        change:value => {
          if (disabled || (value === 'boot' ? !bootAvailable : !identityWriteSupported)) return;
          editingBoot = value === 'boot';
          if (value !== 'boot') field = value;
          draft = '';
          showIdentity(); showBoot(true);
          // A normal identity read is not a write ticket for the loader.
          if (editingBoot && !nativeBootSource(bootTask(context), board)) options.readPriority();
        },
        read:() => editIdentity(pending?.action === 'eeprom-save'), save:() => editIdentity(true)}), identity);
    }
    function readProgress(watch: ReadWatch, job: Task) {
      if (reading !== watch || !options.current(watch.board, watch.sequence)
          || watch.board.target_generation !== watch.generation) return;
      if (job.cancel_requested) {
        watch.stopping = true;
        watch.cancelUnknown = false;
      }
      const {phase, done = -1, total = 0} = job.progress || {};
      const count = Number.isSafeInteger(done) && Number.isSafeInteger(total) && done >= 0 && total > 0 && done <= total
        ? ' ('+done+'/'+total+')' : '';
      note = watch.cancelUnknown ? tr('取消结果未确认，将继续查询原任务。')
        : watch.stopping ? tr('正在取消读取，等待 USB 释放…')
        : phase === 'preparing-loader' ? tr('正在准备临时加载器…')+count
        : tr(job.state === 'queued' ? '等待读取板载身份…' : '正在读取板载身份…');
      options.status(note);
      showIdentity();
    }
    async function cancelRead(watch: ReadWatch, job: Task) {
      if (reading !== watch || watch.stopping || !options.current(watch.board, watch.sequence)
          || watch.board.target_generation !== watch.generation) return;
      watch.stopping = true;
      readProgress(watch, job);
      // A cancel response is not proof of cleanup. Only the original watcher
      // can complete this read or release the form for a new request.
      try {
        const reply = await options.client.request('/api/task-cancel',{...options.scope(watch.board),id:job.id});
        if (reply.task?.id !== job.id) throw new Error();
      } catch {
        watch.cancelUnknown = true;
        readProgress(watch, job);
      }
    }
    async function editIdentity(writing: boolean) {
      const {board,sequence,identityTaskResume,identityWriteSupported,needsIdentity,prioritySupported} = options.context(), previous = receipt, original = pending;
      if (!board?.target_id || !board.target_generation || !($('flash-dialog') as HTMLDialogElement).open
          || writing && !original && (!identityWriteSupported || editingBoot)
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
      const watch: ReadWatch | undefined = writing ? undefined : {board,sequence,generation:before};
      reading = watch; editingBoot = false;
      receipt = undefined; note = tr(original ? writing ? '正在查询原修改任务…' : '正在查询原读取任务…'
        : writing ? saving : '正在读取板载身份…');
      if (watch) options.status(note);
      options.busy(true);
      const current = () => options.current(board,sequence) && board.target_generation === before;
      let cancelled = false;
      try {
        const {task} = original ? await options.client.request(
          `/api/task?request_id=${encodeURIComponent(original.request)}&target_id=${encodeURIComponent(target)}`
        ) : await options.client.request('/api/flash-target',payload);
        if (!current()) return;
        const result = await options.client.watch(task,{key:'',targetId:target},watch ? job => {
          if (!current() || reading !== watch) return;
          const details = job.flash;
          if (job.kind === 'flash-inspect' && details?.operation === 'eeprom-read'
              && details.target_id === target && details.target_generation === before
              && job.request_id === payload.request_id
              && (job.state === 'running' || job.state === 'queued')) {
            watch.cancel = () => cancelRead(watch, job);
          } else watch.cancel = undefined;
          readProgress(watch, job);
        } : null,current);
        if (!current()) return;
        if (!result || !task.id || result.operation !== action || result.target_id !== target || !result.target_generation
            || typeof result.mac !== 'string' || typeof result.serial !== 'string' || !port
            || !matchesEEPROMPort(result, port, original?.generation ?? before)
            || writing && result.usb.port_path?.join('.') !== port
            || writing && (result.verify_result !== 'verified' || result[changedField] !== (changedField === 'mac' ? value.toLowerCase() : value)))
          throw new Error(tr(writing ? uncertain : '任务响应与请求不匹配'));
        pending = undefined;
        if (watch) { reading = undefined; options.status(''); }
        if (original && original.generation !== before && result.target_generation !== before) {
          note = tr(writing ? '原修改已校验。请重新读取当前 USB 连接。' : reread);
          return;
        }
        board.target_generation = generation = result.target_generation; board.usb = result.usb; draft = '';
        const recheckLoader = prioritySupported && before !== generation && !!board.serial && board.serial === result.serial;
        if (before !== generation) delete board.usb_link_speed;
        if (writing || before !== generation) { board.serial = ''; options.invalidate(); }
        if (writing) note = tr('已回读校验。请重启板卡并重新识别。');
        else {
          receipt = {id:task.id,result}; note = '';
          if ((needsIdentity || recheckLoader) && !await options.refreshIdentity(board, sequence, result.serial)
              && options.current(board, sequence) && receipt?.id === task.id) {
            receipt = undefined;
            note = tr('请重新检测下载设备后继续。');
          }
        }
      } catch (error) {
        if (current()) {
          const failure = error as {status?: number; task?: Task};
          if (failure.task || failure.status && failure.status < 500 && failure.status !== 408) pending = undefined;
          const message = error instanceof Error ? error.message : String(error);
          if (failure.status === 403 && !failure.task) { note = message; return; }
          const recovery = failure.task?.flash?.recovery_required;
          cancelled = failure.task?.state === 'cancelled' && !recovery;
          if (recovery) options.observe(failure.task!, board, sequence);
          const failedRead = !writing && failure.task?.state === 'failed';
          const detail = failedRead ? tr(message.replace(/^flashing executor reported failure(?=(?:（诊断 [a-f0-9]{12}）)?$)/,
            '读取板载身份失败。')) : message;
          const next = recovery ? '请先查看原任务并确认恢复。'
            : pending ? writing ? '请查询原修改任务。' : '请查询原读取任务。'
            : failedRead ? '请在「刷机记录」查看本次读取。确认 USB 已释放后，让板卡重新进入下载模式并重新检测。'
            : reread;
          note = detail+' · '+tr(next);
        }
      } finally {
        if (options.current(board,sequence)) {
          if (watch && reading === watch) { reading = undefined; options.status(note, !cancelled); }
          options.busy(false);
        }
      }
    }
    function priority(task: Task | null) {
      const source = task?.flash?.storage_inventory?.priority_source || '';
      return source.startsWith('eeprom:') ? source.slice(7) : '';
    }
    function bootTask({task, board}: Context) {
      return task || board?.priorityInventory || null;
    }
    function nativeBootSource(task: Task | null, board: Board | null) {
      // Adoption follows the post-read USB and capability checks. A completed
      // task alone must not enable edits while that probe is still in flight.
      return task?.state === 'completed' && task.flash?.native_prepare === 'native-storage-inventory-v1'
        && !!task.id && board?.priorityInventory?.id === task.id && task.flash.storage_inventory?.boot_priority_editable === true
        && !!board?.target_id && task.flash.target_id === board.target_id
        && (!task.flash.request_serial || task.flash.request_serial === board.serial)
        && (!task.flash.resolved_serial || task.flash.resolved_serial === board.serial)
        && !task.flash.recovery_required && board.present !== false
        && !!task.result?.target_generation && task.result.target_generation === board.target_generation;
    }
    function showBoot(resetValue = false) {
      const context = options.context(), {board,flow,selecting,busy} = context, task = bootTask(context);
      const change = task?.flash?.boot_priority_change, saved = priority(task);
      const submitted = bootRequest && bootRequest.job === task?.id ? bootRequest : undefined;
      if (resetValue || bootSourceId !== (task?.id || '')) {
        bootValue = submitted?.value || saved; bootSourceId = task?.id || '';
      }
      const protectedWorkspace = task?.flash?.native_execute === 'native-ready-flash-v1'
        && task.flash.operation === 'nor-workspace';
      const inline = editingBoot && !identity.hidden;
      const unavailable = flow === 'fast' || protectedWorkspace || !task?.flash?.storage_inventory?.boot_priority_editable;
      boot.hidden = inline || unavailable;
      const confirmed = change?.state === 'completed' && change.verify_result === 'verified';
      const lookup = submitted?.lookup === true;
      const ready = nativeBootSource(task, board);
      const disabled = unavailable || busy || !(inline ? ready && context.prioritySupported
        : selecting && (!change || confirmed) || ready);
      const bootNote = lookup ? '请查询原修改任务。' : change ? confirmed ? verified : change.state === 'running' ? saving : uncertain
        : inline && busy ? bootRequest ? saving : '正在核对启动介质…'
        : inline && disabled ? '当前无法修改启动介质，请核对设备并重新读取磁盘列表。' : '下次启动生效。';
      const editor = h(BootEditor,{inline,disabled,lookup,value:bootValue,saved,note:bootNote,
        change:value => { bootValue = value; showBoot(); },save:savePriority});
      const panel = $('fl-identity-boot');
      const other = inline ? boot : panel;
      if (other?.childElementCount) render(null,other);
      render(editor,inline ? panel : boot);
      const serial = task?.flash?.resolved_serial || board?.serial;
      const label = $('fl-eeprom-identity'); label.hidden = !serial; label.textContent = serial ? 'SN '+serial : ''; label.dataset.i18nIgnore='';
    }
    async function savePriority() {
      const context = options.context(), {board,sequence} = context, task = bootTask(context);
      if (!board || !task || !($('flash-dialog') as HTMLDialogElement).open || ($('fl-boot-save') as HTMLButtonElement).disabled) return;
      const expected = priority(task) || '-', native = nativeBootSource(task, board);
      if (task.flash?.native_prepare === 'native-storage-inventory-v1' && !native) return;
      // A repaint can reset the selector. An unresolved request for this
      // inventory is always a lookup, independent of the displayed draft.
      if (bootRequest?.job === task.id && bootRequest.lookup) {
        if (!native) return;
      } else if (!bootRequest || bootRequest.job !== task.id || bootRequest.value !== bootValue || bootRequest.expected !== expected)
        bootRequest = {job:task.id,value:bootValue,expected,request_id:options.requestId()};
      const original = bootRequest, {value,request_id} = original;
      const current = () => options.current(board,sequence) && bootTask(options.context())?.id === task.id;
      // A priority change can invalidate both the displayed value and the
      // identity digest, even when the acknowledgement is lost.
      receipt = undefined; draft = note = '';
      options.busy(true); options.status(saving);
      try {
        const result = original.lookup && native ? await options.client.request(
          `/api/task?request_id=${encodeURIComponent(request_id)}&target_id=${encodeURIComponent(board.target_id!)}`
        ) : await options.client.request('/api/flash-selection',Object.assign(options.scope(board),
          {id:task.id,action:'boot-priority',value,expected,request_id}));
        if (!current()) return;
        if (!result.task || (native ? result.task.flash?.native_priority !== 'native-boot-priority-v1'
            || result.task.request_id && result.task.request_id !== request_id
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
          // A missed acknowledgement or inconclusive lookup never authorizes another save.
          if (native && (original.lookup || !http || http === 408 || http >= 500)) original.lookup = true;
          else if (native) bootRequest = undefined;
          options.status(error instanceof Error ? error.message : String(error),true);
        }
      }
      finally { if (options.current(board,sequence)) options.busy(false); }
    }
    function resetBoot() { bootRequest = undefined; editingBoot = false; bootSourceId = bootValue = ''; boot.hidden = true; }
    return {showIdentity,showBoot,resetBoot};
  }
  return {mountEEPROM};
})(window);
