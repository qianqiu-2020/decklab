import {createClient, errorMessage, stateLabel} from '../tasks/client';
import {phaseLabel} from '../tasks/presentation';
import {known, translate} from '../diagnostics/report-model';
import type {TaskFailure} from '../tasks/model';
import {bindingLabel, conflictingControllerEvidence, controllerConflict, diagnosisCode, number,
  type Inventory, type Slot, type WiringActions, type WiringState, type WiringDiagnosis} from './model';

const {h} = window.preact;

/* Archived and live shapes of a batch identification. They mirror
   native/mcp-gateway/internal/stationtask/identify_batch.go and the receipts
   in decklab_core/native_batch_identify.py. Only the fields the panel shows
   are typed; a server may add fields without breaking the page. */
export interface BatchUSB {endpoint?: string; target_id?: string; target_generation?: string; linked?: boolean}
export interface BatchSlotBinding {state?: string; reason?: string; revision?: string}
export interface BatchRestore {
  requested?: boolean; result?: string; error?: string; started_at?: number; finished_at?: number;
  verified?: boolean; verification?: string; verified_at?: number;
}
export type BatchDiagnosis = Partial<WiringDiagnosis>;
export interface BatchRotation {checked?: boolean; applied?: boolean; previous_serial?: string; blocked_by?: string[]}
export interface BatchReceipt {
  slot?: number; controller?: string; status?: string; code?: string; prior_serial?: string;
  serial?: string; identity?: {serial?: string; connection_id?: string}; uart_connection_id?: string;
  port?: string; port_alias?: string; usb?: BatchUSB; identity_task_id?: string; blocked_by?: string[];
  blocking_task_id?: string; message?: string; rotation?: BatchRotation; slot_binding?: BatchSlotBinding;
  restore?: BatchRestore; diagnosis?: BatchDiagnosis;
}
export interface BatchSummary {
  planned?: number; probed?: number; bound?: number; rotated?: number; mismatch?: number;
  skipped?: number; failed?: number; conflict?: number; not_run?: number;
}
export interface BatchProgressSlot {slot?: number; status?: string; serial?: string; port_alias?: string; restore?: BatchRestore}
export interface BatchProgress {
  phase?: string; done?: number; total?: number; slot?: number;
  stages?: {phase?: string; at_ms?: number; endpoint?: string}[];
  slots?: BatchProgressSlot[];
}
export interface BatchResult {
  operation?: string; controller?: string; allow_agent?: boolean; restore_os?: boolean;
  slots?: BatchReceipt[]; identity_conflicts?: string[]; summary?: BatchSummary;
  cleanup_confirmed?: boolean; _task_outcome?: string;
}
export interface BatchTask {
  id?: string; state?: string; kind?: string; error?: string; cancel_requested?: boolean; created?: number;
  progress?: BatchProgress; result?: BatchResult;
  /* The Go task document keeps the batch's own plan and current slot. */
  flash?: {identify_batch?: StoredBatch};
}

interface StoredBatchSlot {slot: number; prior_serial?: string}
interface StoredBatch {
  controller?: string; allow_agent?: boolean; restore_os?: boolean; slots?: StoredBatchSlot[];
}

interface BatchRequestSlot {slot: number; key: string; name: string; priorSerial: string}
interface BatchPlan {
  controller: string; origin: string; recheck?: boolean; slots: BatchRequestSlot[];
  allowAgent: boolean; restoreOS: boolean;
}

export interface BatchPanelState {
  plan: BatchPlan | null;
  task: BatchTask | null;
  /* Slot numbers ticked for this.controller; a new controller starts empty. */
  selected: number[];
  controller: string;
  allowAgent: boolean;
  restoreOS: boolean;
  busy: boolean;
  error: string;
  refusal?: {raw?: string; blocker?: string};
  startedAt: number;
  endedAt: number;
  cancelRequested: boolean;
  /* The slot whose failed automatic save is being retried, and the outcome. */
  repairing: BatchReceipt | null;
  repairStatus: string;
  repairError: string;
}

export interface BatchController {
  state: BatchPanelState;
  toggle(slot: number, checked: boolean, controller: string): void;
  setAllowAgent(value: boolean): void;
  setRestoreOS(value: boolean): void;
  start(wiring: WiringState): Promise<void>;
  cancel(): Promise<void>;
  repair(wiring: WiringState, receipt: BatchReceipt): Promise<void>;
  resume(inventory: Inventory, ended: (id: string) => boolean): Promise<void>;
  settle(task: BatchTask): void;
  clearSelection(): void;
  dispose(): void;
}

const phases: Record<string, string> = {
  'preparing-batch-slot': '准备槽位',
  'sending-board-control': '发送下载模式请求',
  'board-controller-acknowledged': '控制器已确认',
  'checking-usb-identity': '等待新 USB 并核对串口',
  'reading-board-serial': '读取板载序列号',
  'finishing-batch-slot': '结束本槽位',
  'committing-batch': '检查批内重复序列号',
  'binding-batch-slot': '绑定板卡身份',
  'saving-batch-slot': '保存槽位接线',
  'batch-finished': '批次结束',
};
const statuses: Record<string, string> = {
  waiting: '等待', probed: '已核实', bound: '已绑定', rotated: '已换板并绑定',
  mismatch: '换板被拒绝', skipped: '已跳过', failed: '失败',
  conflict: '序列号冲突', 'not-run': '未运行',
};
const codes: Record<string, string> = {
  ok: '八步接线检查全部通过。',
  'control-not-sent': '没有发出控制请求',
  'controller-offline': '控制器不在线',
  'controller-not-acknowledged': '控制器没有确认下载模式请求',
  'no-boot-output': '复位后没有读到启动输出',
  'boot-output-unmarked': '启动输出没有可识别的阶段标记',
  'no-new-usb': '没有新的下载 USB 设备',
  'ambiguous-new-usb': '同时出现多个新下载 USB 设备',
  'loader-unavailable': '临时加载器不可用',
  'loader-prepare-failed': '临时加载器未能启动',
  'executor-unavailable': '刷机执行器不可用',
  'uart-not-wired': '原串口没有回显',
  'uart-not-collected': '原串口没有在采集',
  'uart-ambiguous': '多根串口同时回显',
  'uart-already-identified': '这根串口已经属于另一块板卡',
  'echo-from-other-uart': '回显来自另一根已识别的串口',
  'eeprom-empty': '板载序列号为空',
  'eeprom-placeholder': '板载序列号是占位值',
  'eeprom-conflict': '板载序列号与其他板卡冲突',
  'eeprom-i2c-failure': '板载序列号读取失败',
  'identity-conflict': '板载序列号存在身份冲突',
  'serial-mismatch': '板载序列号与板卡身份不一致',
  'serial-on-other-usb': '这块板卡已在另一个下载 USB 上',
  'serial-online-elsewhere': '这块板卡已在另一根串口上在线',
  'resource-held': '槽位的刷机资源被其他任务占用',
  'prior-board-changed': '原板卡已不在登记中',
  'prior-board-busy': '原板卡仍被占用',
  'duplicate-serial-in-batch': '同一批里有两个槽位读到相同序列号',
  'console-changed': '回显串口已经不在线',
  'rotation-blocked': '换板被拒绝',
  'board-busy': '板卡仍被占用',
  'bind-not-run': '未进入绑定',
  'wiring-changed': '接线或槽位清单已变化',
  'batch-stopped': '批次已停止',
  'cleanup-unconfirmed': '占用释放未确认',
  ready: '已就绪',
  'ready-pair-only': '已就绪，仅配对',
  'pair-only-pending-serial': '已配对，等待序列号',
  unknown: '未知原因',
  cancelled: '已取消',
  'task cancelled': '任务已取消',
  'no-strong-serial': '没有可用的板载序列号',
};
const blockers: Record<string, string> = {
  'center-allocation': '中心已把这台工位分给其他任务',
  'pending-switch': '这个槽位有待处理的换板',
  'console-owned-by-other-board': '回显串口属于另一块板卡',
  lease: '板卡已有输入占用',
  task: '板卡有运行中的任务',
  resource: '槽位的刷机资源被其他任务占用',
  'previous-board-online': '原板卡仍在另一处在线',
  'previous-board-lease': '原板卡已有输入占用',
  'previous-board-task': '原板卡有运行中的任务',
  'previous-board-center-allocation': '中心已把原板卡分给其他任务',
  'previous-usb-busy': '原板卡的下载 USB 仍被占用',
  'connection-generation': '串口连接代次无效',
  'board-busy': '原板卡仍被占用',
  'task cancelled': '任务已取消',
};
const saveReasons: Record<string, string> = {
  'revision-conflict': '配置版本冲突',
  'wiring-changed': '接线或槽位清单已变化',
  'board-busy': '板卡仍被占用',
  'bound-elsewhere': '这块板已绑定在另一个槽位',
  'token-not-saved': '控制器的令牌还没有保存',
  'legacy-slot': '槽位由旧版命令配置',
  rejected: '保存被拒绝',
  unavailable: '保存暂不可用',
};
const restoreResults: Record<string, string> = {
  failed: '复位失败', skipped: '未复位', cancelled: '复位已取消',
};
const restoreErrors = {...blockers, 'controller-not-acknowledged':'控制器未确认复位请求',
  'control-not-sent':'没有发出复位请求', 'batch-stopped':'批次已停止'};
const passes = '第一遍逐个识别，不保存。第二遍每个槽位绑定成功后立即保存该槽位。';
const restoreNote = '回系统时各板依次复位，至少间隔 2 秒。复位后同时观察各板的串口，每块板最多等待约 90 秒。期间工位独占 USB 枚举，其他识别、核对和刷机探测会返回 423。';

function active(state?: string) { return state === 'queued' || state === 'running'; }
function text(value: unknown) { return typeof value === 'string' ? value : ''; }
export function codeText(code: string) { return known(codes, code) || ''; }
function blockText(code: string) { return known(blockers, code) || ''; }
function saveReasonText(reason?: string) { return known(saveReasons, reason) || ''; }

function saveText(receipt: BatchReceipt): string {
  if (receipt.status === 'conflict') return translate('冲突，未保存');
  const binding = receipt.slot_binding;
  if (binding?.state === 'saved') return translate('已保存');
  if (binding?.state === 'pending-save') return translate('身份已绑定，保存结果尚未记录');
  if (binding?.state === 'identity-bound-slot-unsaved') {
    const reason = saveReasonText(binding.reason);
    return translate('身份已绑定、槽位未保存') + (reason ? '（' + reason + '）' : '');
  }
  if (receipt.status === 'bound' || receipt.status === 'rotated') return translate('身份已绑定，保存结果未记录');
  return '';
}

function reasonText(receipt: BatchReceipt): string {
  const parts: string[] = [];
  if (receipt.message) parts.push(receipt.message);
  if (receipt.blocked_by?.length) parts.push(receipt.blocked_by.map(blockText).join('、'));
  if (receipt.blocking_task_id) parts.push(translate('阻塞任务') + ' ' + receipt.blocking_task_id);
  if (receipt.rotation?.blocked_by?.length) parts.push(receipt.rotation.blocked_by.map(blockText).join('、'));
  if (receipt.status === 'conflict') parts.push(codeText(receipt.code || 'duplicate-serial-in-batch'));
  if (!parts.length && receipt.status === 'skipped' && receipt.code) parts.push(codeText(receipt.code));
  return parts.join('；');
}

function diagnosisText(receipt: BatchReceipt, taskState?: string): string {
  const code = diagnosisCode(receipt);
  if (!receipt.code && code === 'ready' && receipt.status === 'probed') return translate(bindingLabel(taskState));
  const label = conflictingControllerEvidence(receipt) ? translate(controllerConflict) : codeText(code);
  return code ? label + '（' + code + '）' : '';
}

function linuxObserved(restore: BatchRestore): boolean {
  return restore.verification === 'linux' && restore.verified === true;
}

function restoreText(restore?: BatchRestore): string {
  if (!restore || !restore.result) return '';
  if (restore.result === 'reset') {
    if (linuxObserved(restore)) return translate('已复位，已看到 Linux 启动信息');
    switch (restore.verification) {
      case 'waiting': return translate('已复位，正在等待系统启动');
      case 'timeout': return translate('已复位，未看到系统启动（等待超时）');
      case 'uart-changed': return translate('已复位，串口连接已变化，未能核对系统启动');
      case 'not-watched': return translate('已复位，无法观察串口，未能核对系统启动');
      case 'cancelled': return translate('已复位，启动核对已取消');
      default: return translate('已复位（未核对系统启动）');
    }
  }
  let label = known(restoreResults, restore.result) || '';
  if (restore.error) label += '：' + known(restoreErrors, restore.error);
  return label;
}

/* The repair button appears only for a slot whose identity is bound while
   its wiring write is not confirmed. Conflict and failed slots carry no
   bound identity, so the button stays disabled and says why. A receipt
   whose save was recorded needs no button. */
function repairState(receipt: BatchReceipt, plan: BatchPlan, wiring: WiringState): {disabled: boolean; why: string; expected?: string} | null {
  if (receipt.status === 'conflict') {
    return {disabled: true, why: '序列号冲突，这个槽位没有绑定身份，不能补存。'};
  }
  if (receipt.status === 'failed') {
    return {disabled: true, why: '识别失败，这个槽位没有绑定身份，不能补存。'};
  }
  if (receipt.status !== 'bound' && receipt.status !== 'rotated') return null;
  const binding = receipt.slot_binding;
  if (binding?.state === 'saved') return null;
  if (binding && binding.state !== 'identity-bound-slot-unsaved' && binding.state !== 'pending-save') return null;
  const serial = text(receipt.serial) || text(receipt.identity?.serial);
  if (!serial) {
    return {disabled: true, why: '回执没有序列号，不能补存。'};
  }
  const {origin} = plan;
  if (!origin) return {disabled:true, why:'没有可用的 Home Assistant 地址，不能补存。'};
  if (plan.recheck && !wiring.degraded) {
    const key = plan.controller + '/' + receipt.slot;
    const slot = controllerRows(wiring).find(row => row.key === key);
    if (origin !== wiring.origin || plan.controller !== wiring.controller || !wiring.scanId
        || !wiring.controllers.some(item => item.id === plan.controller && item.origin === origin && item.credential_saved)
        || !slot || !supported(slot) || slot.suspended || slot.legacy) {
      return {disabled:true, why:'请重新选择原控制器并读取槽位，核对后才能补存。'};
    }
    if ((receipt.controller && receipt.controller !== plan.controller)
        || (receipt.identity?.serial && receipt.identity.serial !== serial) || (slot.serial && slot.serial !== serial)
        || !wiring.inventory?.boards.some(board => board.serial === serial && (board.uart || board.flash_usb))
        || wiring.inventory.bindings.some(row => row.serial === serial && (row.origin !== origin || row.key !== key))) {
      return {disabled:true, why:'无法核对原槽位和板号，不能补存。'};
    }
    return {disabled:false, why:'', expected:slot.serial};
  }
  return {disabled: false, why: ''};
}

/* The monitor's compact review line for one archived slot receipt. */
export function batchStatusLabel(status?: string): string {
  return status ? statuses[status] || status : '';
}

export function batchReceiptLine(receipt: BatchReceipt, taskState?: string, live?: BatchProgressSlot[]): string {
  const parts: string[] = [];
  const serial = text(receipt.serial) || text(receipt.identity?.serial);
  if (serial) parts.push(serial);
  const alias = text(receipt.port_alias);
  if (alias) parts.push(translate('接口别名 ') + alias);
  const port = text(receipt.port);
  if (port) parts.push(translate('串口 ') + port);
  const usb = receipt.usb ? (text(receipt.usb.endpoint) || text(receipt.usb.target_id)) : '';
  if (usb) parts.push('USB ' + usb);
  const save = saveText(receipt);
  if (save) parts.push(save);
  const reason = reasonText(receipt);
  if (reason) parts.push(translate('原因：') + reason);
  const diagnosis = diagnosisText(receipt, taskState);
  if (diagnosis) parts.push(translate('诊断：') + diagnosis);
  const restore = restoreText(receipt.restore ?? live?.find(row => row.slot === receipt.slot)?.restore);
  if (restore) parts.push(translate('复位：') + restore);
  if (receipt.identity_task_id) parts.push(translate('读序列号任务 ') + receipt.identity_task_id);
  return parts.join(' · ') || known(statuses, receipt.status) || '';
}

export function batchSummaryText(result?: Pick<BatchResult, 'summary' | 'slots'>): string {
  const summary = result?.summary;
  // Older receipts have no verification field. They cannot be counted as failed checks.
  const unchecked = Array.isArray(result?.slots) ? result.slots.filter(({restore}) =>
    restore?.result === 'reset' && restore.verification && restore.verification !== 'waiting'
    && !linuxObserved(restore)).length : 0;
  // An interrupted batch can have durable per-slot evidence without a final summary.
  if (!summary) return unchecked ? '复位未核对 ' + unchecked : '';
  const value = (field?: number) => String(field ?? 0);
  return '计划 ' + value(summary.planned) + ' 个槽位 · 绑定 ' + value(summary.bound)
    + ' · 换板 ' + value(summary.rotated) + (summary.mismatch ? ' · 换板被拒 ' + summary.mismatch : '')
    + ' · 跳过 ' + value(summary.skipped)
    + ' · 失败 ' + value(summary.failed) + ' · 冲突 ' + value(summary.conflict)
    + ' · 未运行 ' + value(summary.not_run) + (unchecked ? ' · 复位未核对 ' + unchecked : '');
}

/* The batch keeps the Home Assistant origin it scanned. The same controller
   ID can be configured under an old and a new URL, so a repair must not pick
   the first matching row from another origin. A resumed batch has no stored
   origin; then only the dialog's own origin or a unique match is used. */
/* Rebuild the panel's plan from a running task. The Go task document keeps
   the controller and the planned slots, so a reloaded page shows the batch it
   did not start. The result and progress cover a gateway that predates it. */
function planFromTask(task: BatchTask, inventory: Inventory): BatchPlan | null {
  const stored = task.flash?.identify_batch;
  const result = task.result || {};
  const controller = text(stored?.controller) || text(result.controller);
  if (!controller) return null;
  const slots: BatchRequestSlot[] = [];
  const seen = new Set<number>();
  const add = (slot: unknown, prior?: unknown) => {
    const number = Number(slot);
    if (!Number.isInteger(number) || number < 0 || number > 3 || seen.has(number)) return;
    seen.add(number);
    slots.push({slot: number, key: controller + '/' + number, name: '', priorSerial: text(prior)});
  };
  for (const item of stored?.slots || []) add(item.slot, item.prior_serial);
  if (!slots.length) for (const item of result.slots || []) add(item.slot, item.prior_serial);
  if (!slots.length) for (const item of task.progress?.slots || []) add(item.slot, '');
  slots.sort((left, right) => left.slot - right.slot);
  // The archived task has no origin. Never infer it from a later picker change.
  const matches = (inventory.controllers || []).filter(item => item.id === controller);
  return {controller, origin:matches.length === 1 ? matches[0].origin : '', recheck:true, slots,
    allowAgent: (stored?.allow_agent ?? result.allow_agent) === true,
    restoreOS: (stored?.restore_os ?? result.restore_os) === true};
}

function duration(seconds: number): string {
  const english = window.DeckLabI18n?.locale === 'en';
  if (seconds < 60) return seconds + (english ? ' s' : ' 秒');
  const minutes = Math.floor(seconds / 60), rest = seconds % 60;
  return english ? minutes + ' min' + (rest ? ' ' + rest + ' s' : '')
    : minutes + ' 分' + (rest ? ' ' + rest + ' 秒' : '');
}

function elapsed(state: BatchPanelState): string {
  if (!state.startedAt) return '';
  const end = state.endedAt || Date.now();
  return duration(Math.max(0, Math.round((end - state.startedAt) / 1000)));
}

function controllerRows(wiring: WiringState): Slot[] {
  return wiring.groups?.find(group => group.id === wiring.controller)?.rows || [];
}

function slotNumber(row: Slot): number { return Number(number(row)); }

function supported(row: Slot | undefined): boolean {
  return !!row && row.present !== false && !!row.entities?.['enter-download'];
}

function requestId(browser: Window): string {
  return Array.from(browser.crypto.getRandomValues(new Uint8Array(16)),
    byte => byte.toString(16).padStart(2, '0')).join('');
}

function failureText(error: unknown): string {
  const failure = error as TaskFailure;
  return errorMessage(failure?.message) || String(error);
}

class Panel implements BatchController {
  state: BatchPanelState = {
    plan: null, task: null, selected: [], controller: '', allowAgent: true, restoreOS: false,
    busy: false, error: '', startedAt: 0, endedAt: 0, cancelRequested: false,
    repairing: null, repairStatus: '', repairError: '',
  };
  private client: ReturnType<typeof createClient>;
  private disposed = false;
  private ended = false;

  constructor(private browser: Window, private redraw: () => void, private present: () => boolean,
              private wiringChanged: (stale?: boolean) => void | Promise<void>) {
    this.client = createClient(browser.DeckLabUI.fetch.bind(browser.DeckLabUI));
  }

  /* window.confirm bypasses the page's text translation. */
  private translate(value: string): string {
    return this.browser.DeckLabI18n?.translate(value) ?? value;
  }

  toggle(slot: number, checked: boolean, controller: string) {
    if (this.state.controller !== controller) {
      this.state.controller = controller;
      this.state.selected = [];
    }
    const selected = new Set(this.state.selected);
    if (checked) selected.add(slot); else selected.delete(slot);
    this.state.selected = [...selected].sort((left, right) => left - right);
    this.state.error = '';
    this.state.refusal = undefined;
    this.redraw();
  }

  setAllowAgent(value: boolean) { this.state.allowAgent = value; this.redraw(); }
  setRestoreOS(value: boolean) { this.state.restoreOS = value; this.redraw(); }

  async start(wiring: WiringState) {
    if (wiring.degraded || wiring.busy || !this.present() || this.state.busy || active(this.state.task?.state)) return;
    const controller = wiring.controller;
    const rows = controllerRows(wiring);
    const byNumber = new Map(rows.map(row => [slotNumber(row), row]));
    const picked = (this.state.controller === controller ? this.state.selected : [])
      .filter(slot => supported(byNumber.get(slot)));
    const scan = wiring.scanId, revision = wiring.inventory?.revision || '';
    if (!controller || !scan || !revision || !picked.length) return;
    const labels = picked.map(slot => this.translate('槽位 ') + slot).join('、');
    const confirm = [this.translate('确认按槽位顺序逐个复位，让所选板卡进入下载模式？'), labels, this.translate(passes)];
    if (this.state.restoreOS) confirm.push(this.translate(restoreNote));
    if (!this.browser.confirm(confirm.join('\n'))) return;
    const plan: BatchPlan = {
      controller, origin: wiring.origin,
      slots: picked.map(slot => ({slot, key: controller + '/' + slot,
        name: text(byNumber.get(slot)?.name), priorSerial: text(byNumber.get(slot)?.serial)})),
      allowAgent: this.state.allowAgent, restoreOS: this.state.restoreOS,
    };
    if (wiring.verifiedSlot) {
      wiring.verifiedSlot = undefined;
      wiring.status = '';
    }
    this.state.plan = plan;
    this.state.task = null;
    this.state.error = '';
    this.state.refusal = undefined;
    this.state.repairing = null;
    this.state.repairStatus = '';
    this.state.repairError = '';
    this.state.startedAt = Date.now();
    this.state.endedAt = 0;
    this.state.cancelRequested = false;
    this.state.busy = true;
    this.ended = false;
    this.redraw();
    let task: BatchTask;
    try {
      const started = await this.client.request<{task?: BatchTask}>('/api/identify-batch', {
        scan, slots: plan.slots.map(slot => slot.key), revision,
        allow_agent: plan.allowAgent, restore_os: plan.restoreOS, request_id: requestId(this.browser),
      });
      if (!started?.task?.id) throw new Error('批量识别没有返回任务号');
      task = started.task;
    } catch (error) {
      this.state.busy = false;
      this.state.endedAt = Date.now();
      if (this.present()) {
        /* A Web-only update can load this panel against a collector that
           predates the batch route; its fallback answers 404 not found. */
        const {status, result} = error as TaskFailure;
        this.state.error = status === 404
          ? '当前工位不支持批量识别，请升级工位后端。' : failureText(error);
        // A refused submission has no waiting slots. A timeout can still
        // represent a running task, so leave its plan intact.
        if (status && status >= 400 && status < 500 && status !== 408) {
          this.state.plan = null;
          this.state.refusal = {};
          if (status === 423) {
            const {error: raw, blocking_task_id: id} = (result || {}) as {error?: string; blocking_task_id?: string};
            if (raw === 'station USB enumeration is in use by another identification or flash task') {
              this.state.error = '其他任务正在使用 USB，本次批量识别未启动。';
              this.state.refusal.raw = raw;
            }
            if (typeof id === 'string' && /^[a-f0-9]{24}$/.test(id)) this.state.refusal.blocker = id;
          }
        }
        this.redraw();
      }
      return;
    }
    this.state.task = task;
    this.redraw();
    await this.watch(task);
  }

  private async watch(task: BatchTask) {
    const watching = () => !this.ended && this.state.task?.id === task.id;
    try {
      await this.client.watchResult<BatchTask, BatchResult>(task, {key: ''}, current => {
        this.state.task = current;
        if (!active(current.state)) {
          this.state.endedAt ||= Date.now();
          this.state.busy = false;
        }
        this.redraw();
      }, () => this.present() && !this.disposed && watching());
    } catch (error) {
      if (!watching()) return;
      const failure = error as TaskFailure;
      if (failure?.task) this.state.task = failure.task;
      if (this.present() && this.state.task?.state !== 'cancelled') {
        this.state.error = failureText(error);
      }
    } finally {
      if (watching()) {
        const current = this.state.task;
        if (current?.state && !active(current.state)) this.finish();
        this.state.busy = false;
        if (this.present()) this.redraw();
      }
    }
  }

  // A validated history response can finish the watch even when its next
  // poll is still pending or access to that poll has been revoked.
  settle(task: BatchTask) {
    if (!task.id || task.id !== this.state.task?.id || !active(this.state.task.state)) return;
    if (this.state.plan) this.state.plan.recheck = true;
    this.state.task = task;
    this.state.busy = false;
    this.state.endedAt = Date.now();
    this.finish();
  }

  /* A batch save moves the wiring revision. Refresh what the dialog and the
     other wiring views read before offering the next scan or batch. */
  private finish() {
    if (this.ended) return;
    this.ended = true;
    void this.wiringChanged();
  }

  async cancel() {
    const task = this.state.task;
    if (!task?.id || !active(task.state) || this.state.cancelRequested) return;
    this.state.cancelRequested = true;
    this.state.error = '';
    this.redraw();
    try {
      await this.client.request('/api/task-cancel', {id: task.id, actor: 'web'});
    } catch (error) {
      if (this.present() && this.state.task?.id === task.id) {
        this.state.cancelRequested = false;
        this.state.error = failureText(error);
      }
    }
    if (this.present()) this.redraw();
  }

  /* Retry the automatic slot save that failed after the identity was bound.
     The collector writes the same slot the automatic save would have written;
     this only shows the new record and never resets or rebinds anything. */
  async repair(wiring: WiringState, receipt: BatchReceipt) {
    const slot = receipt.slot;
    const {plan, task} = this.state;
    if (!plan || !task?.id || !task.result?.slots?.includes(receipt)) return;
    const planned = plan.slots.find(item => item.slot === slot);
    const serial = text(receipt.serial) || text(receipt.identity?.serial);
    const decision = repairState(receipt, plan, wiring);
    if (wiring.degraded || !wiring.inventory || !this.present() || !planned || !serial || !decision || decision.disabled
        || this.state.repairing !== null || this.state.busy || active(this.state.task?.state)) return;
    const {origin} = plan, scan = wiring.scanId;
    // A slot number is reused by later batches. Only the original receipt owns this request.
    this.state.repairing = receipt;
    const current = () => this.present() && this.state.plan === plan && this.state.task?.id === task.id
      && this.state.repairing === receipt;
    this.state.repairStatus = '正在补存这个槽位的接线…';
    this.state.repairError = '';
    this.redraw();
    try {
      const saved = await this.client.request<{state?: string; reason?: string; message?: string; revision?: string}>(
        '/api/control-slots', {action: 'retry-slot-save', origin, key: planned.key, serial,
          expected_serial: decision.expected ?? planned.priorSerial, allow_agent: plan.allowAgent});
      const record: BatchSlotBinding = {state: saved?.state, reason: saved?.reason, revision: saved?.revision};
      if (current()) {
        receipt.slot_binding = record;
        if (wiring.scanId === scan && (record.reason === 'wiring-changed' || record.reason === 'revision-conflict')) {
          void this.wiringChanged(true);
        }
        this.state.repairStatus = record.state === 'saved' ? '槽位接线已保存。'
          : '槽位接线仍未保存：' + (saveReasonText(record.reason) || saved?.message || '原因未知');
      }
      if (record.state === 'saved') void this.wiringChanged();
    } catch (error) {
      if (current()) this.state.repairError = failureText(error);
    } finally {
      if (current()) {
        this.state.repairing = null;
        this.redraw();
      }
    }
  }

  /* A reloaded page has no local plan. Find the batch that still holds the
     USB enumeration lock and follow it instead of offering a second start.
     A list failure only means no batch was reattached. */
  async resume(inventory: Inventory, ended: (id: string) => boolean) {
    if (this.disposed || this.state.task || this.state.busy) return;
    const startedAt = this.state.startedAt;
    let tasks: BatchTask[] = [];
    try {
      const data = await this.client.request<{tasks?: BatchTask[]}>('/api/tasks?limit=20&offset=0');
      tasks = Array.isArray(data?.tasks) ? data.tasks : [];
    } catch {
      return;
    }
    if (!this.present() || this.state.task || this.state.busy || this.disposed || this.state.startedAt !== startedAt) return;
    const running = tasks.find(task => task.id && !ended(task.id) && active(task.state) && task.kind === 'hardware-enter-download'
      && task.result?.operation === 'identify-batch');
    if (!running) return;
    const plan = planFromTask(running, inventory);
    if (!plan) return;
    this.state.plan = plan;
    this.state.allowAgent = plan.allowAgent;
    this.state.restoreOS = plan.restoreOS;
    this.state.task = running;
    this.state.refusal = undefined;
    this.state.startedAt = typeof running.created === 'number' && running.created > 0
      ? running.created * 1000 : Date.now();
    this.state.error = '';
    this.redraw();
    await this.watch(running);
  }

  // The draft can expire while the task and its per-slot receipts remain useful.
  clearSelection() {
    this.state.selected = [];
    this.state.controller = '';
    if (this.state.refusal) {
      this.state.refusal = undefined;
      this.state.error = '';
    }
    if (this.state.plan) this.state.plan.recheck = true;
  }

  dispose() { this.disposed = true; }
}

export function createBatchPanel(browser: Window, redraw: () => void, present: () => boolean,
                                 wiringChanged: (stale?: boolean) => void | Promise<void>): BatchController {
  return new Panel(browser, redraw, present, wiringChanged);
}

interface RowView {
  slot: number; name: string; status: string; serial: string; alias: string; usb: string;
  save: string; reason: string; diagnosis: string; restore: string;
  receipt: BatchReceipt; repair: {disabled: boolean; why: string} | null;
}

function rows(wiring: WiringState, state: BatchPanelState): RowView[] {
  const plan = state.plan;
  if (!plan) return [];
  const progress = new Map((state.task?.progress?.slots || []).map(row => [row.slot, row]));
  const receipts = new Map((state.task?.result?.slots || []).map(row => [row.slot, row]));
  return plan.slots.map(planned => {
    const live = progress.get(planned.slot);
    const receipt: BatchReceipt = receipts.get(planned.slot) || {
      slot: planned.slot, status: live?.status, serial: live?.serial, port_alias: live?.port_alias,
    };
    const status = receipt.status || 'waiting';
    const usb = receipt.usb?.endpoint || receipt.usb?.target_id || '';
    return {
      slot: planned.slot, name: planned.name, status,
      serial: text(receipt.serial) || text(receipt.identity?.serial),
      alias: text(receipt.port_alias),
      usb: text(usb),
      save: saveText(receipt),
      reason: reasonText(receipt),
      diagnosis: diagnosisText(receipt, state.task?.state),
      // An archived binding can coexist with a running boot check.
      restore: restoreText(receipt.restore ?? (active(state.task?.state) ? live?.restore : undefined)),
      receipt,
      repair: receipts.has(planned.slot) ? repairState(receipt, plan, wiring) : null,
    };
  });
}

function endingText(task?: BatchTask | null): string {
  if (!task?.state) return '';
  if (task.state === 'cancelled') {
    return '批量识别已取消。还没有运行的槽位没有复位，保持原状。';
  }
  if (task.state === 'failed' || task.state === 'interrupted') {
    return '批量识别已停止：' + (errorMessage(task.error) || stateLabel(task.state) || '任务失败');
  }
  if (task.state === 'completed') return '批量识别已结束。';
  return '';
}

function ProgressLine({state, wiring, batch}: {state: BatchPanelState; wiring: WiringState; batch: BatchController}) {
  const task = state.task;
  /* A failure keeps its summary and cleanup warning visible: the alert is one
     line above them, not a replacement for them. */
  const error = state.error ? h('p', {className:'wiring-batch-error', role:'alert'}, state.error) : null;
  if (!task) return error || (state.plan ? h('p', {className:'log-note', role:'status'}, '正在提交批量识别…') : null);
  if (active(task.state)) {
    const current = task.progress?.slot;
    const phase = phases[task.progress?.phase || ''] || phaseLabel(task.progress?.phase);
    const done = task.progress?.done, total = task.progress?.total;
    return h('div', {className:'wiring-batch-progress', role:'status'},
      error,
      h('span', null, current === undefined ? '正在批量识别。' : '当前槽位 ' + current + '。'),
      phase ? h('span', null, '阶段：' + phase + '。') : null,
      done !== undefined && total !== undefined ? h('span', null, '已探测 ' + done + '/' + total + ' 个槽位。') : null,
      state.startedAt ? h('span', null, '用时 ' + elapsed(state) + '。') : null,
      state.cancelRequested || task.cancel_requested ? h('span', null, '已请求取消，正在等待当前槽位停止。') : null);
  }
  const ending = state.error && task.state !== 'cancelled' ? '批量识别已停止。' : endingText(task);
  const summary = batchSummaryText(task.result);
  return h('div', {className:'wiring-batch-progress', role:'status'},
    error,
    h('span', null, ending),
    summary ? h('span', null, summary + '。') : null,
    state.startedAt ? h('span', null, '用时 ' + elapsed(state) + '。') : null,
    task.result?.cleanup_confirmed === false
      ? h('span', {className:'wiring-batch-warning'}, '有槽位的占用还没有确认释放，请在任务详情里核实。') : null);
}

function RepairLine({state}: {state: BatchPanelState}) {
  if (state.repairError) {
    return h('p', {className:'wiring-batch-error', role:'alert'}, '补存失败：' + state.repairError);
  }
  if (state.repairStatus) {
    return h('p', {className:'wiring-batch-progress', role:'status'}, state.repairStatus);
  }
  return null;
}

function SlotTable({state, wiring, batch}: {state: BatchPanelState; wiring: WiringState; batch: BatchController}) {
  const data = rows(wiring, state);
  if (!data.length) return null;
  /* A repair writes the settings and moves the revision the batch compares
     against, so it stays unavailable until the batch has stopped. */
  const running = state.busy || active(state.task?.state);
  return h('div', {className:'wiring-batch-table-wrap'},
    h('table', {className:'wiring-batch-table'},
      h('thead', null, h('tr', null,
        ['槽位', '状态', '序列号', '接口别名', 'USB 端口', '保存', '原因', '诊断', '复位', '补存']
          .map(label => h('th', {key:label}, label)))),
      h('tbody', null, data.map(row => h('tr', {key:row.slot, 'data-status':row.status},
        h('td', null, '槽位 ' + row.slot),
        h('td', null, statuses[row.status] || row.status),
        h('td', {'data-i18n-ignore':''}, row.serial || '—'),
        h('td', {'data-i18n-ignore':''}, row.alias || '—'),
        h('td', {'data-i18n-ignore':''}, row.usb || '—'),
        h('td', {'data-i18n-ignore':''}, row.save || '—'),
        h('td', {'data-i18n-ignore':''}, row.reason || '—'),
        h('td', {'data-i18n-ignore':''}, row.diagnosis || '—'),
        h('td', {'data-i18n-ignore':''}, row.restore || '—'),
        h('td', null, row.repair ? h('div', {className:'wiring-batch-repair'},
          h('button', {type:'button', id:'wiring-batch-repair-' + row.slot,
            disabled:wiring.degraded || !wiring.inventory || row.repair.disabled || state.repairing !== null || running,
            title:running ? '批量识别运行中不能补存' : row.repair.why || '重新保存这个槽位的接线',
            onClick:() => { void batch.repair(wiring, row.receipt); }}, '补存槽位'),
          row.repair.why ? h('span', {className:'log-note'}, row.repair.why) : null) : '—'))))));
}

export function BatchPanel({wiring, actions, batch}: {
  wiring: WiringState; actions: WiringActions; batch: BatchController;
}) {
  const state = batch.state;
  const rowsForController = controllerRows(wiring);
  const byNumber = new Map(rowsForController.map(row => [slotNumber(row), row]));
  const busy = state.busy || active(state.task?.state);
  const canPick = !wiring.degraded && !!wiring.scanId && !!wiring.inventory?.revision && !busy;
  const selected = state.controller === wiring.controller ? state.selected : [];
  const picked = selected.filter(slot => supported(byNumber.get(slot)));
  const startDisabled = !canPick || !wiring.controller || !picked.length;
  const detailId = state.task?.id || state.refusal?.blocker;
  return h('section', {className:'wiring-batch', 'aria-labelledby':'wiring-batch-title'},
    h('h3', {id:'wiring-batch-title'}, '批量识别'),
    h('p', {className:'log-note'}, passes),
    h('div', {className:'wiring-batch-picker'},
      h('label', {className:'ft-field'}, '控制器',
        h('select', {id:'wiring-batch-controller', value:wiring.controller,
          disabled:busy || !wiring.controllers.length,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) =>
            actions.controller(event.currentTarget.value)},
          h('option', {value:''}, '请选择控制器'),
          wiring.controllers.map(item => h('option', {key:item.id, value:item.id, 'data-i18n-ignore':''},
            [item.area, item.name || item.id].filter(Boolean).join(' · '))))),
      h('button', {type:'button', id:'wiring-batch-scan', disabled:busy || !wiring.controller,
        onClick:() => actions.scan('discover')}, '读取槽位')),
    !wiring.scanId
      ? h('p', {className:'log-note'}, '选择控制器并读取槽位后，可以勾选要批量识别的槽位。')
      : h('div', {className:'wiring-batch-slots'},
        [0, 1, 2, 3].map(slot => {
          const row = byNumber.get(slot);
          const usable = supported(row);
          const label = usable ? (row?.serial ? '槽位 ' + slot + '（当前 ' + row.serial + '）' : '槽位 ' + slot)
            : '槽位 ' + slot + (row ? '（不支持下载模式）' : '（未检测到）');
          return h('label', {key:slot}, h('input', {type:'checkbox', id:'wiring-batch-slot-' + slot,
            checked:usable && selected.includes(slot), disabled:!canPick || !usable,
            onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) =>
              batch.toggle(slot, event.currentTarget.checked, wiring.controller)}), ' ', label);
        })),
    h('div', {className:'wiring-batch-options'},
      h('label', null, h('input', {type:'checkbox', id:'wiring-batch-allow-agent', checked:state.allowAgent,
        disabled:busy, onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) =>
          batch.setAllowAgent(event.currentTarget.checked)}), ' 识别后允许 AI 访问新识别的板卡'),
      h('label', null, h('input', {type:'checkbox', id:'wiring-batch-restore-os', checked:state.restoreOS,
        disabled:busy, onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) =>
          batch.setRestoreOS(event.currentTarget.checked)}), ' 结束后把已绑定的板卡复位回系统')),
    h('p', {className:'log-note'}, '同一块板在同一槽位重新识别时，保留原来的 AI 访问设置。'),
    state.restoreOS ? h('p', {className:'log-note'},
      h('span', null, restoreNote), ' ', h('span', null, '复位失败或未核对到系统启动，都不会改变识别和保存结果。')) : null,
    h('div', {className:'ft-actions'},
      h('button', {type:'button', id:'wiring-batch-start', className:'pri', disabled:startDisabled,
        onClick:() => { void batch.start(wiring); }}, busy ? '批量识别进行中…' : '开始批量识别'),
      active(state.task?.state) ? h('button', {type:'button', id:'wiring-batch-cancel',
        disabled:state.cancelRequested, onClick:() => { void batch.cancel(); }},
        state.cancelRequested ? '正在取消…' : '取消批量识别') : null,
      detailId && actions.details ? h('button', {type:'button', id:'wiring-batch-details',
        onClick:() => actions.details?.(detailId)}, '任务详情') : null),
    h(ProgressLine, {state, wiring, batch}),
    state.refusal?.blocker ? h('p', {className:'log-note'}, '阻塞任务', ' ',
      h('code', {'data-i18n-ignore':''}, state.refusal.blocker)) : null,
    state.refusal?.raw ? h('details', null, h('summary', null, '技术详情'),
      h('code', {'data-i18n-ignore':''}, state.refusal.raw)) : null,
    h(RepairLine, {state}),
    h(SlotTable, {state, wiring, batch}));
}
