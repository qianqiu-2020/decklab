import {time} from '../diagnostics/report-model';
import {errorMessage, stateLabel} from '../tasks/client';
import {batchStatusLabel, codeText} from './batch';
import {bindingLabel, conflictingControllerEvidence, controllerConflict, diagnosisCode, DIAGNOSIS_STEPS,
  type SlotDiagnosis, type DiagnosisCheck, type WiringDiagnosis} from './model';

const {h} = window.preact;

/* The eight wiring steps in the order the Go classifier fixes them. */
export {DIAGNOSIS_STEPS};

const STEP_TEXT: Record<string, string> = {
  controller: '控制器', control: '控制命令', 'boot-output': '启动输出', usb: '下载 USB',
  loader: '加载器', echo: '串口回显', identity: '板号', binding: '绑定',
};
const STATUS_TEXT: Record<string, string> = {
  ok: '通过', warn: '警告', fail: '失败', skip: '跳过', pending: '待运行',
};
const SEVERITY_TEXT: Record<string, string> = {ok: '通过', warning: '警告', error: '失败'};

/* One Chinese sentence for each stable diagnosis code. The Go classifier and
   the collector keep this list; only new codes are added, never renamed. */
const CODE_TEXT: Record<string, string> = {
  ok: '八步接线检查全部通过。',
  ready: '接线预检通过，可以开始识别。',
  'ready-pair-only': '接线预检通过，执行器只能配对，板号待定。',
  'pair-only-pending-serial': 'USB 和串口已配对，板号待定，串口登录识别会补上板号。',
  'boot-output-unmarked': '串口有输出，但没有识别出启动阶段，继续检查新 USB。',
  'echo-from-other-uart': '回显来自另一根已识别串口，没有绑定这块板。',
  'control-not-sent': '发送前的检查未通过，没有向控制器发出请求。',
  'controller-offline': '控制器不在线，没有发出复位。',
  'controller-not-acknowledged': '控制器没有确认收到复位命令。',
  'no-boot-output': '复位后所有串口都没有输出。',
  'no-new-usb': '复位后没有出现新的下载 USB。',
  'ambiguous-new-usb': '同时出现了多个新下载 USB，无法确定是哪一块。',
  'loader-unavailable': '下载 USB 出现了，但加载器没有准备好。',
  'loader-prepare-failed': '准备 RAM 加载器失败。',
  'uart-not-wired': '选中的串口在采集，但没有收到回显。',
  'uart-not-collected': '选中的串口没有在采集。',
  'uart-ambiguous': '多根串口同时回显，无法确定是哪一根。',
  'serial-mismatch': '板载序列号与这块板已记录的身份不一致。',
  'eeprom-empty': '板载 EEPROM 没有序列号。',
  'eeprom-placeholder': '板载 EEPROM 是占位序列号。',
  'eeprom-i2c-failure': '读不到板载 EEPROM。',
  'eeprom-conflict': '这个序列号与其他板卡冲突。',
  'executor-unavailable': '刷机执行器不可用。',
  'uart-already-identified': '选中的串口已经识别过板卡。',
  cancelled: '识别被取消。',
  unknown: '识别没有留下足够的证据，请查看任务记录。',
};

/* Short labels for the check code of a passing or warning step. A failing
   step reuses the top-level diagnosis sentence. */
const CHECK_TEXT: Record<string, string> = {
  'controller-online': '控制器在线',
  'controller-acknowledged': '控制器已确认',
  'boot-output-observed': '收到启动输出',
  'usb-enumerated': '出现唯一的新下载 USB',
  'loader-ready': '加载器已准备好',
  'uart-echo-matched': '回显来自选中的串口',
  'identity-confirmed': '板载序列号已确认',
  'identity-pending': '板号待定',
  'binding-requested': '正在绑定串口',
  'binding-done': '串口已绑定',
  'binding-not-requested': '不需要绑定',
  'loader-not-required': '只配对，不需要加载器',
};

const ACTION_TEXT: Record<string, string> = {
  'check-board-status': '核对原板是否在线或被占用',
  'check-controller-usb': '检查控制器的 USB 连接',
  'check-reset-wire': '检查复位线',
  'check-uart-cable': '检查串口线',
  'check-uart-tx-rx': '检查串口 TX/RX 是否接反',
  'check-usb-cable': '检查刷机 USB 线',
  'identify-one-board': '只接一块板再识别',
  'check-executor': '检查刷机执行器',
  'start-uart-collection': '打开这根串口的采集',
  'select-echoing-uart': '选择回显的串口',
  'check-board-identity': '核对板载身份',
  'initialise-eeprom': '初始化板载 EEPROM',
  'check-eeprom-bus': '检查 EEPROM 总线',
  'resolve-serial-conflict': '处理序列号冲突',
  'install-executor': '安装刷机执行器',
  'select-pending-uart': '选择未识别的串口',
  'check-task-receipt': '查看任务记录',
  'retry': '重试',
};

export function diagnosisText(code: string): string {
  return CODE_TEXT[code] || '未知诊断代码：' + code + '。';
}

export function stepText(step: string): string {
  return STEP_TEXT[step] || step;
}

export function statusText(status: string): string {
  return STATUS_TEXT[status] || status;
}

export function severityText(severity: string): string {
  return SEVERITY_TEXT[severity] || severity;
}

export function checkText(check: DiagnosisCheck): string {
  return CHECK_TEXT[check.code] || CODE_TEXT[check.code] || '';
}

export function actionText(action: string): string {
  return ACTION_TEXT[action] || '';
}

/* Keep the fixed eight rows even if a stored diagnosis is short or carries an
   unknown step: the page must not change its height with the evidence. */
export function orderedChecks(diagnosis: Partial<WiringDiagnosis>): DiagnosisCheck[] {
  const byStep = new Map<string, DiagnosisCheck>();
  for (const check of diagnosis.checks || []) byStep.set(check.step, check);
  return DIAGNOSIS_STEPS.map(step => byStep.get(step) || {step, status:'pending', code:''});
}

/* Diagnosis of one slot task: the eight steps, one sentence for the code and
   the suggested actions. It renders only stored result data, never console
   text or a token. */
export function WiringDiagnosisPanel({record, details}: {record: SlotDiagnosis; details?: (id: string) => void}) {
  const {taskId, updated} = record;
  const diagnosis = record.diagnosis || {};
  const code = diagnosisCode(record);
  if (!code && diagnosis.code === 'unknown') return null;
  const failed = ['failed', 'skipped', 'conflict', 'mismatch', 'not-run'].includes(record.status || '');
  const message = errorMessage(record.message) || (!code && failed ? batchStatusLabel(record.status) : '');
  const blocker = record.blocking_task_id;
  if (!code && !message && !blocker) return null;
  const taskLink = (id: string) => details && /^[a-f0-9]{24}$/.test(id)
    ? h('button', {type:'button', onClick:() => details(id)}, '任务详情') : null;
  const checks = orderedChecks(diagnosis);
  const probe = !record.code && code === 'ready' && record.status === 'probed';
  const stopped = probe && record.taskState !== 'running';
  const binding = stopped ? '结果未知' : code === 'bind-not-run' ? '未运行'
    : code === 'console-changed' || record.status === 'conflict' || record.status === 'mismatch' ? '未绑定' : '';
  const actions = (diagnosis.actions || []).map(action => ({action, text:actionText(action)}))
    .filter(item => item.text && !(probe && item.action === 'check-task-receipt'));
  const pairOnly = diagnosis.mode === 'pair-only' || code === 'pair-only-pending-serial' || code === 'ready-pair-only';
  const summary = probe ? bindingLabel(record.taskState) : conflictingControllerEvidence(record) ? controllerConflict + '（' + code + '）'
    : code === diagnosis.code ? diagnosisText(code) : codeText(code);
  const severity = stopped || code === 'unknown' ? 'warning' : probe ? 'ok'
    : diagnosis.code === 'ready' && code !== 'ready' ? 'error'
    : diagnosis.severity || (record.status === 'failed' ? 'error' : 'warning');
  return h('section', {className:'wiring-diagnosis', 'data-code':code,
      'data-severity':severity, 'aria-label':'接线诊断'},
    h('p', {className:'log-note'}, '最近一次识别或核对', updated ? ' · ' + time(updated) : '',
      ' · ', '任务编号', ' ', taskId, ' ', taskLink(taskId)),
    code ? h('p', {className:'wiring-diagnosis-summary'},
      h('strong', {className:'wiring-diagnosis-severity', 'data-severity':severity},
        stopped ? stateLabel(record.taskState) : probe ? '已核实' : severityText(severity)),
      h('span', null, summary)) : null,
    message ? h('p', null, message) : null,
    blocker ? h('p', null, '阻塞任务', ' ', blocker, ' ', taskLink(blocker)) : null,
    record.diagnosis ? h('ol', {className:'wiring-diagnosis-steps'},
      checks.map(check => h('li', {key:check.step, 'data-status':check.status, 'data-step':check.step},
        h('span', {className:'wiring-diagnosis-step'}, stepText(check.step)),
        h('span', {className:'wiring-diagnosis-status'}, binding && check.step === 'binding' && check.status === 'pending'
          ? binding : statusText(check.status)),
        checkText(check) ? h('small', null, checkText(check)) : null))) : null,
    pairOnly ? h('p', {className:'log-note'},
      '社区版执行器不读取板载序列号，板号由串口登录识别补上。') : null,
    diagnosis.rotation ? h('p', {className:'log-note'},
      h('span', null, '回显来自另一根已识别串口：'),
      h('span', {'data-i18n-ignore':''}, diagnosis.rotation.from_serial)) : null,
    actions.length ? h('div', {className:'wiring-diagnosis-actions'},
      h('strong', null, '建议动作'),
      h('ul', null, actions.map(item => h('li', {key:item.action}, item.text)))) : null);
}
