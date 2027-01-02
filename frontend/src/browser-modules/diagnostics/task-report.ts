import {imageRetryId} from '../tasks/recovery';
import {flashPhaseLabels} from '../flashing/evidence/phase-labels';
import {active, errorMessage, lookup, stateLabel} from '../tasks/client';
import {taskName, driverReceipt, phaseLabel, serialWaitLabel, taskStageTransport, taskTransportRoute} from '../tasks/presentation';
import type {ControlResult, SshEnableReceipt, SshKeyRestore, TaskContext} from '../tasks/model';
import {sshRestoreText} from '../tasks/ssh-restore';
import {diagnosisCode} from '../control-slots/model';
import {batchReceiptLine, batchStatusLabel, batchSummaryText,
  type BatchProgressSlot, type BatchReceipt, type BatchSummary} from '../control-slots/batch';
import {time, translate, known, addTo, type Field, type Report, type Section} from './report-model';


export interface Task {
  image_recovery_pending?: boolean;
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
  progress?: {phase?: string; done?: number; total?: number; slot?: number; stages?: {phase: string; at_ms: number; endpoint?: string}[];
    slots?: BatchProgressSlot[];
    channel?: string; source_channel?: string; destination_channel?: string;
    transfer?: {source?: {channel?: string; started_at?: number}; destination?: {channel?: string; started_at?: number}}};
  targets?: {resolved_serial?: string; serial?: string; connection_id?: string}[];
  flash_targets?: {target_id?: string; generation?: string}[];
  flash?: {slot_control?: object; identify_attachment?: object; identify_batch?: object; ssh_key_restore?: SshKeyRestore;
    write_result?: FlashOperationOutcome; verify_result?: FlashOperationOutcome;
    operation?: string; retry_of?: string; cleanup_confirmed?: boolean; native_image_prepare?: boolean; attempt_id?: string; recovery_required?: boolean;
    recovery_confirmation?: import('../tasks/recovery').Confirmation};
  result?: ControlResult & {
    code?: string;
    diagnosis?: {code?: string};
    collaborator?: {name: string};
    write_result?: FlashOperationOutcome;
    verify_result?: FlashOperationOutcome;
    operation?: string;
    controller?: string;
    allow_agent?: boolean;
    restore_os?: boolean;
    slots?: BatchReceipt[];
    summary?: BatchSummary;
    identity_conflicts?: string[];
    sid?: string;
    channel?: string;
    source_channel?: string;
    destination_channel?: string;
    desktop_route?: string;
    serial_receipt?: {state?: string; wait_rx_bytes?: number};
    adb_receipt?: {state?: string};
    ssh_receipt?: {state?: string};
    ssh_enable_receipt?: SshEnableReceipt;
    ssh_key_restore?: SshKeyRestore;
    artifact?: {name?: string; size?: number; sha256?: string};
    download?: {name?: string; transport?: string; http_status?: number; redirects?: number;
      declared_bytes?: number; cache_reservation_bytes?: number; checksum?: string};
    image?: {name?: string};
    duration_ms?: number;
    driver_receipt_id?: string;
    identity_task_id?: string;
    note?: string;
    cleanup_confirmed?: boolean;
    recovery_confirmation?: import('../tasks/recovery').Confirmation;
  };
}

const outcomes = {'not-issued':'尚未发出', issued:'请求已发出', acknowledged:'执行方已确认', observed:'已观察到结果',
  verified:'已校验', unknown:'结果未知'};
const writes = {'not-started':'未写盘', completed:'写入完成', partial:'部分写入', failed:'写入失败',
  unknown:'写入结果待核实', 'unknown-or-partial':'可能部分写入，结果待确认', 'partial-or-unknown':'可能部分写入，结果待确认'};
const verification = {verified:'校验通过', 'not-requested':'未请求', 'not-started':'未开始',
  'not-completed':'未完成', failed:'校验失败', unavailable:'无法校验', skipped:'用户跳过，校验未完成'};
const stageLabel = (phase?: string, kind?: string) => {
  const label = phaseLabel(phase, kind) || lookup(flashPhaseLabels, phase);
  return label ? translate(label) : phase;
};
const outcomeStatus = (value?: FlashOperationOutcome) => typeof value === 'string' ? value : value?.status;

export function describeTask(ctx: Pick<TaskContext, 'key' | 'serial'> | null, t: Task,
    size: (value?: number) => string, allowRecovery: (kind?: string) => boolean): Report {
  const {id} = t, p = t.progress || {};
  const kindLabel = taskName(t);
  const sections: Section[] = [], section = addTo(sections);
  const recovering = t.kind === 'image-prepare' && t.image_recovery_pending === true;
  const running = active(t) || recovering;
  const route = taskTransportRoute(t);
  const state = stateLabel(t.state) || t.state || '状态未知';
  const outcome = known(outcomes, t.outcome);
  const phase = stageLabel(p.phase, t.kind);
  const result = t.result || {}, dl = result.download || {}, artifact = result.artifact || {};
  const batch = result.operation === 'identify-batch' || !!t.flash?.identify_batch;
  const tone = t.state === 'failed' ? 'error' : t.outcome === 'unknown' || t.state === 'interrupted' ? 'warning'
    : running ? 'active' : t.state === 'completed' ? 'success' : 'neutral';
  const progress = typeof p.done === 'number' && Number.isFinite(p.done) && p.done >= 0 &&
      typeof p.total === 'number' && Number.isFinite(p.total) && p.total > 0 ? {done:p.done, total:p.total} : undefined;
  const boards = [...new Set((t.targets || []).map(target => target.resolved_serial || target.serial).filter(Boolean))];
  const writeResult = outcomeStatus(result.write_result) || outcomeStatus(t.flash?.write_result);
  const verifyResult = outcomeStatus(result.verify_result) || outcomeStatus(t.flash?.verify_result);
  const restore = result.ssh_key_restore || t.flash?.ssh_key_restore;
  const custom = t.kind === 'hardware-driver';
  const driverHold = t.kind.startsWith('hardware-') && result.control?.provider === 'serial-driver'
    && !t.flash?.slot_control && result.cleanup_confirmed === false && t.outcome === 'unknown' && !running;
  const confirmation = result.recovery_confirmation;
  const image = t.kind === 'image-prepare' && t.flash?.native_image_prepare === true ? t.flash : undefined;
  const imageHeld = image?.recovery_required === true && !image.recovery_confirmation;
  const automatic = image?.operation === 'image-preparation' && image.recovery_confirmation?.actor === 'collector'
    && image.recovery_confirmation.process_stopped_confirmed && image.cleanup_confirmed && !image.recovery_required;
  const retry = imageRetryId({id, kind:t.kind, state:t.state, flash:{...image, write_result:writeResult}});
  const parent = image?.operation === 'image-preparation' && /^[0-9a-f]{24}$/.test(image.retry_of || '') ? image.retry_of : undefined;
  const imageOwner = !recovering && imageHeld && allowRecovery(t.kind);
  const observation = custom ? '' : known({'not-checked':'板卡响应未核对', waiting:'尚未核实刷机 USB 与串口的关联',
    'usb-identity-verified':'已确认刷机 USB 属于当前板卡'}, result.control?.observation);
  const serialWait = serialWaitLabel(result.serial_receipt?.wait_rx_bytes);
  const driver = driverReceipt(t);
  const facts: Field[] = [
    ['镜像缓存', recovering ? '正在自动恢复镜像准备…' : imageHeld ? '待恢复' : automatic ? '已自动释放' : image?.recovery_confirmation ? '已释放' : '', imageHeld ? 'warning' : undefined],
    ['重新准备任务', retry], ['原准备任务', parent],
    ['仪表读数', driver.reading],
    ['恢复执行占用', driverHold ? confirmation?.confirmed_stopped ? '已人工释放，原结果不变' : '待确认恢复' : ''],
    ['执行结果', outcome], ['板卡序列号', boards.join(' → ')], ['任务通路', route],
    ['串口接收', serialWait, 'warning'],
    ['批量识别', batch ? translate(batchSummaryText(result)) : ''],
    ['探测进度', batch && progress ? progress.done + ' / ' + progress.total : ''],
    ['发起者', result.collaborator?.name || (t.actor === 'web' ? '网页' : t.actor)],
    ['提交时间', time(t.created)], ['板卡响应', observation],
    ['取消请求', t.cancel_requested ? '已请求取消' : ''],
    ['最近一次恢复', t.kind === 'serial-rescue' ? result.note : ''],
    ['写入结果', running && writeResult === 'not-started' ? '' : known(writes, writeResult)],
    ['校验结果', running && verifyResult === 'not-started' ? '' : known(verification, verifyResult)],
    ['刷机后免密登录', restore ? sshRestoreText(restore) : '',
      restore?.status === 'failed' ? 'error' : restore?.status === 'unconfirmed' ? 'warning' : undefined],
    ['文件名', artifact.name || dl.name || result.image?.name],
  ];
  const uncertainGuidance = t.targets?.length || t.flash_targets?.length || t.kind.startsWith('hardware-')
    ? '请先核对板卡当前状态和本次回执，再继续操作。' : '请先核对本次任务回执，再决定是否重试。';
  const error = recovering || automatic ? '' : errorMessage(t.error) || (t.outcome === 'unknown' && !image ? uncertainGuidance : '');
  if (!recovering && automatic && !retry && !t.cancel_requested) facts.push(['下一步', '可在「已下载」重新准备原包，无需重下。']);
  if (!recovering && imageHeld && !imageOwner) facts.push(['下一步', '请工位管理员核对原任务并释放镜像占用。']);
  section('任务记录', [['任务编号', id], ['请求编号', t.request_id], ['操作', kindLabel],
    ['状态', state], ...facts, ['发起来源', result.collaborator?.name ? t.actor : ''],
    ['阶段', phase], ['进度', !batch && progress ? progress.done + ' / ' + progress.total : ''],
    ['最后更新', time(t.updated)],
    ['接线诊断', t.kind === 'hardware-enter-download' && !batch ? diagnosisCode(result) : ''],
    ['错误代码', t.result?.code], ['错误详情', recovering || automatic ? '' : t.error]]);
  const targets: Field[] = (t.targets || []).map(function (target) {
    return ['目标连接', [target.resolved_serial || target.serial, target.connection_id].filter(Boolean).join(' · ')];
  });
  (t.flash_targets || []).forEach(function (target) {
    targets.push(['刷机目标', [target.target_id, target.generation].filter(Boolean).join(' · ')]);
  });
  section('任务目标', targets);
  const setup = result.ssh_enable_receipt;
  if (setup?.key_action) {
    const keyState = known({verified:'已验证', removed:'已移除', saved:'已保存', 'verification-failed':'登录验证失败',
      'identity-changed':'板卡身份已变化', 'write-failed':'写入失败', 'permission-denied':'权限不足',
      'unknown-user':'板上账号不存在', unsupported:'缺少系统工具', 'storage-error':'工位存储异常', modified:'公钥记录已变化'}, setup.key_status);
    facts.push(['板上账号', setup.key_user], ['密钥状态', keyState]);
    const savedSetting = setup.key_action === 'preference' ? setup.key_status === 'saved' : setup.key_status === 'verified';
    const autoRestore = savedSetting && typeof setup.key_auto_restore === 'boolean' ? translate(setup.key_auto_restore ? '已开启' : '已关闭') : '';
    if (autoRestore) facts.push(['刷机后自动恢复免密登录', autoRestore]);
    section('SSH 免密登录', [['板上账号', setup.key_user], ['公钥指纹', setup.key_fingerprint],
      ['配置通道', known({adb:'USB ADB', uart:'串口', station:'本工位'}, setup.channel)], ['密钥状态', keyState],
      ['刷机后自动恢复免密登录', autoRestore]]);
  }
  const updated = t.updated;
  const slotIdentification = t.kind === 'hardware-enter-download' && !!t.flash?.slot_control;
  const uartIdentification = t.kind === 'identify' && !!t.flash?.identify_attachment;
  const serialRescue = t.kind === 'serial-rescue' && t.outcome === 'unknown';
  const keySetup = t.kind === 'ssh-enable' && (setup?.key_action === 'install' || setup?.key_action === 'remove') && t.outcome === 'unknown';
  const canRecover = ['failed', 'cancelled', 'interrupted', 'completed'].includes(t.state || '') &&
    (image ? imageOwner && !!image.attempt_id :
      (slotIdentification || uartIdentification || serialRescue || keySetup || driverHold) && result.cleanup_confirmed === false
        && !confirmation && updated != null && Number.isFinite(updated) && allowRecovery());
  // A record that still reads as running although its worker has stopped can
  // be neither cancelled nor recovered; the collector decides whether a worker
  // remains before it accepts the termination.
  const canTerminate = !recovering && running && updated != null && Number.isFinite(updated) && allowRecovery();
  if (t.kind === 'serial-rescue') {
    section('重新连接串口', [['恢复执行占用', confirmation?.confirmed_stopped === true
        ? [translate('已确认'), time(confirmation.confirmed_at), confirmation.actor].filter(Boolean).join(' · ') : ''],
      ['检查原因', confirmation?.reason]]);
  }
  if (t.kind === 'image-download' || t.kind === 'image-prepare') {
    section('镜像详情', [['文件名', artifact.name || dl.name || result.image?.name],
      ['执行编号', image?.attempt_id], ['检查原因', automatic ? '工位已确认原解包进程退出。' : image?.recovery_confirmation?.reason],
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
    section(custom ? '自制串口驱动' : '控制与板卡证据', [['控制方式', known({command:'外部程序', external:'外部程序', bmc:'BMC',
      'home-assistant':'Home Assistant', 'esphome-board':'ESPHome', 'serial-driver':'自制串口驱动'}, provider)],
      ['驱动标识', custom ? control.driver : ''], ['动作标识', driver.action],
      ['控制器槽位', custom ? control.slot : controller && control.slot != null ? controller + ' / ' + control.slot : ''],
      ['设备地址', provider === 'serial-driver' ? control.unit : ''],
      ['检查原因', driverHold ? confirmation?.reason : ''],
      ['控制器回执', acknowledged
        ? [translate('已确认'), control.driver_receipt_id || result.driver_receipt_id].filter(Boolean).join(' · ') : ''],
      ['核对序列号的任务', result.identity_task_id],
      ['控制耗时', Number.isFinite(result.duration_ms) ? result.duration_ms + ' ms' : '']]);
  }
  if (result.operation === 'identify-batch') {
    /* The archived per-slot receipts are the record of a finished batch; the
       panel may already be closed. Each slot line keeps its serial, port,
       save outcome, reason, diagnosis and restore result. */
    const receipts = Array.isArray(result.slots) ? result.slots : [];
    section('批量识别回执', [
      ['结果统计', translate(batchSummaryText(result))],
      ['批内冲突序列号', (result.identity_conflicts || []).join('、')],
      ...receipts.map(receipt => [
        '槽位 ' + (receipt.slot ?? '?') + ' · ' + (batchStatusLabel(receipt.status) || '状态未知'),
        batchReceiptLine(receipt, t.state, running && Array.isArray(p.slots) ? p.slots : undefined)] as Field),
    ]);
  }
  const steps = (Array.isArray(p.stages) ? p.stages : []).map(stage => ({
    label: stageLabel(stage.phase, t.kind) || stage.phase,
    at: stage.at_ms > 0 && Number.isFinite(stage.at_ms) ? stage.at_ms / 1000 : undefined,
    transport: taskStageTransport(t, stage.phase),
    endpoint: stage.endpoint,
  }));
  section('执行经过', steps.map(step => [step.label, [time(step.at), translate(step.transport), step.endpoint]
    .filter(Boolean).join(' · ')]));
  const summary = [
    translate(kindLabel) + ' · ' + id,
    [translate(state), outcome].filter(Boolean).join(' · '),
    route && translate('任务通路') + ' · ' + route,
    serialWait,
    [time(t.created), time(t.updated)].filter(Boolean).join(' → '),
    ...steps.map(step => [time(step.at), translate(step.label), translate(step.transport)].filter(Boolean).join(' · ')),
  ].filter(Boolean).join('\n');
  const serialUrl = ctx?.serial ? '/api/logs?task_window=' + encodeURIComponent(id)
    + '&key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial) : undefined;
  return {sections, task:{id, title:driver.name || kindLabel, literalTitle:!!driver.name,
    state, running, tone, facts, phase, error, steps, summary, serialUrl,
    linkedImage:retry || parent, originalImage:!!parent,
    // Batch counters finish at the first pass. Binding and boot checks can still be running.
    progress: !batch && running && progress && progress.total > 1 ? progress : undefined,
    recovery:canRecover ? {id, updated, kind:t.kind, state:t.state, outcome:t.outcome, driverHold, flash:image} : undefined,
    termination:canTerminate ? {id, updated} : undefined}};
}
