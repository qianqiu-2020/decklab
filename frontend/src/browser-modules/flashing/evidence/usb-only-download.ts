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
  mode: 'console' | 'usb-only' | 'aborted' | 'failed';
  target?: FlashBoard;
  error?: string;
  unknown?: boolean;
  task?: USBOnlyTask;
}

export interface USBOnlyRunOptions {
  request<T extends object>(url: string, payload?: object): Promise<T>;
  /** Watch one task to its terminal state; the context scopes the poll to the serial. */
  watch(task: USBOnlyTask, serial: string, onUpdate: (task: USBOnlyTask) => void, current: () => boolean):
    Promise<USBOnlyTaskResult | null>;
  requestId(): string;
  clientId(): string;
  current(): boolean;
  progress(task: USBOnlyTask): void;
  select(target: FlashBoard, capabilities: FlashCapabilities): Promise<unknown>;
}

const errorText = (error: unknown) =>
  error && typeof error === 'object' && 'message' in error ? String(error.message) : String(error);

const UNKNOWN_HINT = '控制器结果未确认。请核对控制器接线、复位线和刷机 USB；这次操作不会自动重试。';

function downloadFailure(error: unknown): {message: string; task?: USBOnlyTask; unknown: boolean} {
  const failure = error as {message?: string; task?: USBOnlyTask} | null;
  const task = failure?.task;
  const unknown = task?.outcome === 'unknown';
  // The Go fail receipt keeps the collector's own reason in download_error.
  const reason = typeof task?.result?.download_error === 'string' ? task.result.download_error : '';
  return {message: unknown ? UNKNOWN_HINT : reason || errorText(error), task, unknown};
}

export async function runUSBOnlyDownload(serial: string, options: USBOnlyRunOptions): Promise<USBOnlyRun> {
  let reply: ResolveReply;
  try {
    reply = await options.request<ResolveReply>('/api/usb-download-resolve',
      {serial, request_id: options.requestId(), client_id: options.clientId(), actor: 'web'});
  } catch (error) {
    return {mode: 'failed', error: errorText(error)};
  }
  if (!options.current()) return {mode: 'aborted'};
  // A live console keeps the stronger existing controlled download; nothing was reset.
  if (reply.mode === 'console') return {mode: 'console'};
  const task = reply.task;
  if (!task || typeof task.id !== 'string' || !task.id || task.kind !== 'hardware-enter-download' || task.actor !== 'web')
    return {mode: 'failed', error: '任务响应与请求不匹配'};
  let result: USBOnlyTaskResult | null;
  try {
    result = await options.watch(task, serial, value => options.progress(value), options.current);
  } catch (error) {
    const failure = downloadFailure(error);
    return {mode: 'failed', error: failure.message, unknown: failure.unknown, task: failure.task};
  }
  if (!result || !options.current()) return {mode: 'aborted', task};
  const confirmed = result.flash_target;
  if (!confirmed || typeof confirmed.target_id !== 'string' || !confirmed.target_id
      || typeof confirmed.target_generation !== 'string' || !confirmed.target_generation
      || confirmed.serial !== serial) return {mode: 'failed', error: '任务响应与请求不匹配', task};
  let replyCapabilities: CapabilityReply;
  try {
    const params = new URLSearchParams({target_id:confirmed.target_id,
      target_generation:confirmed.target_generation, serial});
    replyCapabilities = await options.request<CapabilityReply>('/api/flash-capabilities?' + params.toString());
  } catch (error) {
    return {mode: 'failed', error: errorText(error), task};
  }
  if (!options.current()) return {mode: 'aborted', task};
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
