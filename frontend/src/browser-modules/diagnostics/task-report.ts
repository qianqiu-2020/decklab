import type {TaskContext} from '../tasks/model';
import {time, translate, known, addTo, type Field, type Report, type Section} from './report-model';

export interface Task {
  id: string;
  kind: string;
  request_id?: string;
  actor?: string;
  state?: string;
  outcome?: string;
  cancel_requested?: boolean;
  error?: string;
  created?: number;
  updated?: number;
  progress?: {phase?: string; done?: number; total?: number; stages?: {phase: string; at_ms: number; endpoint?: string}[];
    channel?: string; source_channel?: string; destination_channel?: string;
    transfer?: {source?: {channel?: string; started_at?: number}; destination?: {channel?: string; started_at?: number}}};
  targets?: {resolved_serial?: string; serial?: string; connection_id?: string}[];
  flash_targets?: {target_id?: string; generation?: string}[];
  flash?: {slot_control?: object; identify_attachment?: object};
  result?: {
    code?: string;
    action?: string;
    sid?: string;
    channel?: string;
    source_channel?: string;
    destination_channel?: string;
    desktop_route?: string;
    serial_receipt?: {state?: string};
    adb_receipt?: {state?: string};
    ssh_receipt?: {state?: string};
    ssh_enable_receipt?: {state?: string};
    artifact?: {name?: string; size?: number; sha256?: string};
    download?: {name?: string; transport?: string; http_status?: number; redirects?: number;
      declared_bytes?: number; cache_reservation_bytes?: number; checksum?: string};
    image?: {name?: string};
    duration_ms?: number;
    control?: {provider?: string; controller?: string; driver?: string; slot?: number;
      acknowledged?: boolean; observation?: string; driver_receipt_id?: string; transport?: string};
    provider?: string;
    control_result?: string;
    driver_receipt_id?: string;
    identity_task_id?: string;
    note?: string;
    cleanup_confirmed?: boolean;
    recovery_confirmation?: import('../tasks/recovery').Confirmation;
  };
}

export interface TaskPresentation {
  phaseLabel(phase?: string): string | undefined;
  taskTransportRoute(task: Task): string;
  desktopActionLabel(task: Task): string;
  taskStageTransport(task: Task, phase: string): string;
}

const taskStates = {queued:'等待执行', running:'执行中', completed:'已完成', failed:'失败', cancelled:'已取消', interrupted:'已中断'};
const outcomes = {'not-issued':'尚未发出', issued:'请求已发出', acknowledged:'执行方已确认', observed:'已观察到结果', verified:'已校验', unknown:'结果未知'};

export function describeTask(ctx: Pick<TaskContext, 'key' | 'serial'> | null, t: Task,
    tasks: TaskPresentation, size: (value?: number) => string, allowRecovery: () => boolean): Report {
  const {id} = t, p = t.progress || {};
  const kindLabel = translate(tasks.desktopActionLabel(t) || (t.kind === 'serial-rescue' ? '重新连接串口' : t.kind));
  const sections: Section[] = [], section = addTo(sections);
  const {phaseLabel} = tasks;
  const route = tasks.taskTransportRoute(t);
  section('任务详情', [['任务编号', id], ['请求编号', t.request_id], ['操作', kindLabel],
    ['发起者', t.actor], ['任务通路', route],
    ['状态', known(taskStates, t.state)], ['执行结果', known(outcomes, t.outcome)],
    ['阶段', translate(phaseLabel(p.phase) || p.phase || '')], ['进度', p.total && p.total > 0 ? p.done + ' / ' + p.total : ''],
    ['提交时间', time(t.created)], ['最后更新', time(t.updated)],
    ['取消请求', t.cancel_requested ? translate('已请求取消') : ''],
    ['错误代码', t.result?.code], ['错误详情', t.error]]);
  const targets: Field[] = (t.targets || []).map(function (target) {
    return ['目标连接', [target.resolved_serial || target.serial, target.connection_id].filter(Boolean).join(' · ')];
  });
  (t.flash_targets || []).forEach(function (target) {
    targets.push(['刷机目标', [target.target_id, target.generation].filter(Boolean).join(' · ')]);
  });
  section('任务目标', targets);
  const result = t.result || {}, dl = result.download || {}, artifact = result.artifact || {};
  const confirmation = result.recovery_confirmation;
  const updated = t.updated;
  const slotIdentification = t.kind === 'hardware-enter-download' && !!t.flash?.slot_control;
  const uartIdentification = t.kind === 'identify' && !!t.flash?.identify_attachment;
  const serialRescue = t.kind === 'serial-rescue' && t.outcome === 'unknown';
  const canRecover = (slotIdentification || uartIdentification || serialRescue) && result.cleanup_confirmed === false
    && !confirmation && ['failed', 'cancelled', 'interrupted', 'completed'].includes(t.state || '')
    && updated != null && Number.isFinite(updated) && allowRecovery();
  if (t.kind === 'serial-rescue') {
    section('重新连接串口', [['最近一次恢复', result.note],
      ['恢复执行占用', confirmation?.confirmed_stopped === true
        ? [translate('已确认'), time(confirmation.confirmed_at), confirmation.actor].filter(Boolean).join(' · ') : ''],
      ['检查原因', confirmation?.reason]]);
  }
  if (t.kind === 'image-download' || t.kind === 'image-prepare') {
    section('镜像详情', [['文件名', artifact.name || dl.name || result.image?.name],
      ['下载连接', known({http:'HTTP', 'verified-https':'HTTPS（验证证书）',
        'organization-https':'组织镜像 HTTPS（允许自签名证书）'}, dl.transport)],
      ['最近的 HTTP 响应', dl.http_status], ['已跟随重定向', dl.redirects],
      ['服务器声明大小', size(dl.declared_bytes)], ['请求预留的缓存', size(dl.cache_reservation_bytes)],
      ['已处理', p.done && p.done > 0 ? size(p.done) : ''],
      ['文件大小', size(artifact.size)], ['SHA-256', artifact.sha256],
      ['散列核对', known({matched:'与提供的 SHA-256 一致', calculated:'已计算文件 SHA-256'}, dl.checksum)]]);
  }
  if (t.kind.startsWith('hardware-')) {
    const control = result.control || {};
    const controller = control.controller || control.driver;
    const acknowledged = control.acknowledged || result.control_result === 'acknowledged';
    const provider = control.provider || result.provider;
    section('控制与板卡证据', [['控制方式', known({command:'外部程序', external:'外部程序', bmc:'BMC',
      'home-assistant':'Home Assistant', 'esphome-board':'ESPHome'}, provider)],
      ['控制器槽位', controller && control.slot != null ? controller + ' / ' + control.slot : ''],
      ['控制器回执', acknowledged
        ? [translate('已确认'), control.driver_receipt_id || result.driver_receipt_id].filter(Boolean).join(' · ') : ''],
      ['板卡响应', known({'not-checked':'板卡响应未核对', waiting:'尚未核实刷机 USB 与串口的关联',
        'usb-identity-verified':'已确认刷机 USB 属于当前板卡'}, control.observation)],
      ['核对序列号的任务', result.identity_task_id],
      ['控制耗时', Number.isFinite(result.duration_ms) ? result.duration_ms + ' ms' : '']]);
  }
  if (Array.isArray(p.stages)) section('执行经过', p.stages.map(function (stage) {
    return [translate(phaseLabel(stage.phase) || stage.phase),
      [time(stage.at_ms / 1000), translate(tasks.taskStageTransport(t, stage.phase)), stage.endpoint].filter(Boolean).join(' · ')];
  }));
  const summary = [
    kindLabel + ' · ' + id,
    [known(taskStates, t.state), known(outcomes, t.outcome)].filter(Boolean).join(' · '),
    route && translate('任务通路') + ' · ' + route,
    [time(t.created), time(t.updated)].filter(Boolean).join(' → '),
    ...(p.stages || []).map(stage =>
      [time(stage.at_ms / 1000), translate(phaseLabel(stage.phase) || ''),
        translate(tasks.taskStageTransport(t, stage.phase))].filter(Boolean).join(' · ')),
  ].filter(Boolean).join('\n');
  const serialUrl = ctx?.serial ? '/api/logs?task_window=' + encodeURIComponent(id)
    + '&key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial) : undefined;
  return {sections, task:{id, running:t.state === 'running' || t.state === 'queued', summary, serialUrl,
    recovery:canRecover ? {id, updated, kind:t.kind, state:t.state, outcome:t.outcome} : undefined}};
}
