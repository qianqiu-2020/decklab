/* Start and observe the Go owner's USB-only controlled download.
 *
 * A bound board whose serial console is offline is reset by its slot
 * controller. Only a new enumeration on the board's verified USB port becomes
 * a candidate, a BootROM candidate is read through an EEPROM child by the Go
 * task itself, and the task publishes the flashing target only after the
 * loader reports the strong serial of this board. The page never retries a
 * failed or unconfirmed controller action.
 */

export interface USBOnlyTaskResult {
  flash_target?: {serial?: string; target_id?: string; target_generation?: string};
  download_error?: string;
  control_result?: string;
  control?: {acknowledged?: boolean; observation?: string};
}

export interface USBOnlyTask {
  id?: string;
  kind?: string;
  state?: string;
  actor?: string;
  request_id?: string;
  board_targets?: string[];
  outcome?: string;
  error?: string;
  progress?: {phase?: string; done?: number; total?: number};
  result?: USBOnlyTaskResult;
}

interface ResolveReply {
  ok?: boolean;
  available?: boolean;
  mode?: string;
  serial?: string;
  task?: USBOnlyTask;
  error?: string;
  reason?: string;
}

interface CapabilityReply extends Partial<FlashCapabilities> {
  capabilities?: FlashCapabilities;
}

export interface USBOnlyRun {
  mode: 'console' | 'usb-only' | 'observed' | 'failed';
  target?: FlashBoard;
  error?: string;
  code?: string;
  unknown?: boolean;
  task?: USBOnlyTask;
}

export interface USBOnlyRunOptions {
  request<T extends object>(url: string, payload?: object): Promise<T>;
  /** Watch one task to its terminal state; the context scopes the poll to the serial. */
  watch(task: USBOnlyTask, serial: string, onUpdate: (task: USBOnlyTask) => void, current: () => boolean):
    Promise<USBOnlyTaskResult | null>;
  requestId: string;
  watching(): boolean;
  clientId(): string;
  current(): boolean;
  progress(task: USBOnlyTask): void;
  select(target: FlashBoard, capabilities: FlashCapabilities): Promise<unknown>;
}

const errorText = (error: unknown) =>
  error && typeof error === 'object' && 'message' in error ? String(error.message) : String(error);

const UNKNOWN_HINT = '控制器结果未确认。请核对控制器接线、复位线和刷机 USB；这次操作不会自动重试。';

function downloadFailure(error: unknown): USBOnlyRun {
  const failure = error as {result?: {code?: unknown}; task?: USBOnlyTask} | null;
  const code = failure?.result?.code;
  const task = failure?.task;
  const unknown = task?.outcome === 'unknown';
  // The Go fail receipt keeps the collector's own reason in download_error.
  const reason = typeof task?.result?.download_error === 'string' ? task.result.download_error : '';
  return {mode:'failed', error:unknown ? UNKNOWN_HINT : reason || errorText(error), task, unknown,
    code:typeof code === 'string' ? code : undefined};
}

export async function runUSBOnlyDownload(serial: string, options: USBOnlyRunOptions): Promise<USBOnlyRun> {
  const requestId = options.requestId;
  const mismatch = '任务响应与请求不匹配';
  const uncertain = (reason: string, task?: USBOnlyTask): USBOnlyRun => ({
    mode:'failed', unknown:true, error:reason + '。控制请求结果未确认，请先查看原任务。', task,
  });
  let reply: ResolveReply;
  try {
    reply = await options.request<ResolveReply>('/api/usb-download-resolve',
      {serial, request_id:requestId, client_id:options.clientId(), actor:'web'});
  } catch (error) {
    const status = (error as {status?: number})?.status;
    if (status && status >= 400 && status < 500 && status !== 408) return downloadFailure(error);
    // A lost response can hide an accepted reset. Only look up the original.
    if (!options.watching()) return uncertain(errorText(error));
    try {
      const lookup = await options.request<ResolveReply>('/api/task?' + new URLSearchParams({request_id:requestId, serial}));
      reply = {mode:'usb-only', task:lookup.task};
    } catch { return uncertain(errorText(error)); }
  }
  if (!reply || reply.available === false || reply.serial !== undefined && reply.serial !== serial) return uncertain(mismatch);
  if (reply.mode === 'console' && reply.serial === serial && !reply.task) return {mode:'console'};
  const task = reply.task;
  function matches(value: USBOnlyTask) {
    return value.kind === 'hardware-enter-download' && value.actor === 'web' && value.request_id === requestId
      && (value.board_targets === undefined || Array.isArray(value.board_targets)
        && value.board_targets.length === 1 && value.board_targets[0] === serial);
  }
  if (reply.mode !== 'usb-only' || !task || typeof task.id !== 'string' || !task.id || !matches(task))
    return uncertain(mismatch);
  let result: USBOnlyTaskResult | null;
  try {
    result = await options.watch(task, serial, value => {
      if (value.id !== task.id || !matches(value)) throw new Error(mismatch);
      options.progress(value);
    }, options.watching);
  } catch (error) {
    const failure = downloadFailure(error);
    return failure.task ? failure : uncertain(failure.error || mismatch, task);
  }
  if (!result) return uncertain(mismatch, task);
  const confirmed = result.flash_target;
  if (!confirmed || typeof confirmed.target_id !== 'string' || !confirmed.target_id
      || typeof confirmed.target_generation !== 'string' || !confirmed.target_generation
      || confirmed.serial !== serial) return {mode: 'failed', error: '任务响应与请求不匹配', task};
  if (!options.current()) return {mode:'observed', task};
  let replyCapabilities: CapabilityReply;
  try {
    const params = new URLSearchParams({target_id:confirmed.target_id,
      target_generation:confirmed.target_generation, serial});
    replyCapabilities = await options.request<CapabilityReply>('/api/flash-capabilities?' + params.toString());
  } catch (error) {
    return {mode: 'failed', error: errorText(error), task};
  }
  if (!options.current()) return {mode:'observed', task};
  const latest = replyCapabilities.capabilities || replyCapabilities;
  // The published target is only usable while the same USB attachment still
  // reports this board; a swapped cable must not be flashed.
  if (latest.target_id !== confirmed.target_id || latest.target_generation !== confirmed.target_generation
      || latest.board_serial !== serial || latest.serial && latest.serial !== serial || latest.present !== true)
    return {mode: 'failed', error: 'USB 刷机连接与目标板卡不一致，请检查刷机线后重新操作。', task};
  const selected: FlashBoard = {...latest, ...confirmed, target_id:confirmed.target_id,
    target_generation:confirmed.target_generation, serial};
  try {
    await options.select(selected, latest);
  } catch (error) {
    return {mode: 'failed', error: errorText(error), task};
  }
  return {mode: 'usb-only', target: selected, task};
}
