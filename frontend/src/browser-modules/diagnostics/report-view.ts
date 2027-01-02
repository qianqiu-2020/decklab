/* Render the shared diagnostics dialog from an already loaded report. */
import {time, translate, type Report, type Section, type TaskReport, type View} from './report-model';
import {SupportLogChoices} from './support-logs';

const {h, render, Fragment} = window.preact;
interface ReportProps {
  report: Report;
  copyText(text: string): void;
  loadSerial(report: Report): void;
  recoverTask(report: Report): void;
  showImageTask(id: string): void;
  terminateTask(report: Report): void;
}
interface DialogProps extends Omit<ReportProps, 'report'> {
  view: View | null;
  close(): void;
  refresh(): void;
  copy(): void;
  support(action: 'share' | 'report' | 'stop'): void;
  toggleLogs(): void;
  redraw(): void;
}

function ReportSection({title, fields}: Section) {
  return h(Fragment, null, h('h3', null, title), h('dl', null,
    fields.map(([label, value, tone], index) => h(Fragment, {key: index},
      h('dt', null, label), h('dd', {'data-i18n-ignore':'', 'data-tone':tone}, String(value))))));
}

function TaskOverview({task}: {task: TaskReport}) {
  const progress = task.progress;
  return h('section', {className:'task-report-overview', 'data-tone':task.tone, 'aria-labelledby':'diagnostics-task-name'},
    h('div', {className:'task-report-heading'},
      h('h2', {id:'diagnostics-task-name', 'data-i18n-ignore':task.literalTitle ? '' : undefined}, task.title),
      h('span', {className:'task-report-state'}, task.state)),
    task.error ? h('p', {className:'task-report-message'}, task.error) : null,
    task.phase ? h('p', {className:'task-report-phase'},
      h('strong', null, task.running ? '当前阶段' : '最后阶段'), task.phase) : null,
    progress ? h('div', {className:'task-report-progress'},
      h('progress', {value:Math.min(progress.done, progress.total), max:progress.total, 'aria-label':'任务进度'}),
      h('span', null, Math.min(100, Math.floor(progress.done / progress.total * 100)) + '%')) : null,
    h('div', {className:'task-report-facts'}, task.facts.filter(([, value]) => value != null && value !== '')
      .map(([label, value, tone]) => h('div', {key:label, 'data-tone':tone},
        h('span', null, label), h('strong', label === '仪表读数' ? {'data-i18n-ignore':''} : null, value)))));
}

function TaskTimeline({steps}: {steps: TaskReport['steps']}) {
  if (!steps.length) return null;
  return h('section', {className:'task-report-timeline', 'aria-labelledby':'diagnostics-task-timeline-title'},
    h('h3', {id:'diagnostics-task-timeline-title'}, '执行经过'),
    h('ol', null, steps.map((step, index) => h('li', {key:index},
      h('div', {className:'task-report-step-summary'},
        h('strong', null, step.label),
        step.at ? h('time', {title:time(step.at)}, new Date(step.at * 1000).toLocaleTimeString(
          window.DeckLabI18n?.locale, {hourCycle:'h23'})) : null),
      step.transport || step.endpoint ? h('div', {className:'task-report-step-route'},
        [step.transport, step.endpoint].filter(Boolean).join(' · ')) : null))));
}

function downloadSerial(id: string, data: string) {
  const url = URL.createObjectURL(new Blob([data], {type:'text/plain;charset=utf-8'}));
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = 'serial-' + id + '.log';
  anchor.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function TaskReportActions({task, report, copyText, loadSerial, recoverTask, terminateTask, showImageTask}: ReportProps & {task: TaskReport}) {
  const log = report.windowLog;
  const raw = log?.data;
  return h(Fragment, null,
    h('div', {className:'ft-actions task-report-actions'},
      task.linkedImage ? h('button', {type:'button', onClick:() => task.linkedImage && showImageTask(task.linkedImage)},
        task.originalImage ? '查看原准备任务' : '查看重新准备任务') : null,
      task.recovery ? h('button', {type:'button', disabled:task.recovery.submitted,
        onClick: () => recoverTask(report)}, task.recovery.kind === 'image-prepare' ? '释放镜像占用' :
        task.recovery.driverHold || task.recovery.kind === 'serial-rescue' || task.recovery.kind === 'ssh-enable'
        ? '确认停止并释放板卡' : task.recovery.kind === 'identify'
          ? '确认停止并释放串口' : '确认停止并释放控制槽位') : null,
      task.termination ? h('button', {type:'button', disabled:task.termination.submitted,
        onClick: () => terminateTask(report)}, '强制终止') : null,
      task.serialUrl ? h('button', {type:'button', disabled:report.readingWindow || !!log,
        onClick: () => loadSerial(report)}, '查看任务时段串口') : null,
      raw ? h('button', {type:'button', onClick: () => downloadSerial(task.id, raw)}, '下载串口片段') : null,
      h('button', {type:'button', onClick: () => copyText(task.summary)}, '复制脱敏摘要')),
    log ? h(Fragment, null,
      h('p', null, [time(log.from), time(log.to), log.limited ? translate('只显示可读取的末段日志') : '']
        .filter(Boolean).join(' · ')),
      h('pre', {className:'diagnostics-serial', 'data-i18n-ignore':''},
        raw || translate('这个时段没有可用串口归档'))) : null);
}

function ReportContent(props: ReportProps) {
  const {sections, task} = props.report;
  if (!task) return h(Fragment, null, sections.map(section => h(ReportSection, {...section, key:section.title})));
  return h(Fragment, {key:task.id},
    h(TaskOverview, {task}),
    h(TaskReportActions, {...props, task}),
    h(TaskTimeline, {steps:task.steps}),
    h('details', {id:'diagnostics-task-technical'},
      h('summary', null, '技术详情'),
      sections.filter(section => section.title !== '执行经过').map(section =>
        h(ReportSection, {...section, key:section.title}))));
}

function SupportActions({view, support, toggleLogs, redraw}: {view:View} & Pick<DialogProps, 'support'|'toggleLogs'|'redraw'>) {
  const state = view.support;
  if (!state) return null;
  const logs = state.logs;
  const button = (action:'share'|'report'|'stop', label:string) =>
    h('button', {id:'diagnostics-support-' + action, type:'button',
      disabled:view.supportBusy || action === 'share' && !!view.picker && !view.picker.selection, onClick:() => support(action)}, label);
  return h('section', {className:'diagnostics-support'},
    h('h3', null, '远程排查'),
    h('p', null, '脱敏报告包含版本、服务和证书状态、当前占用任务的编号与状态，以及最近失败任务的编号与错误代码。'),
    state.available ? h('p', null, state.id
      ? [translate('只读链接有效至'), ' ', time(state.expires)]
      : '持链接者可在 30 分钟内刷新查看，随时可以停止共享。')
      : h('p', null, '工位 HTTPS 地址暂不可用，请复制脱敏报告。'),
    logs?.task_id && h('p', null, translate('刷机日志') + ' · ' + logs.task_id),
    (logs?.serial || logs?.connection_id) && h('p', null, [translate('串口日志'), logs.serial || logs.connection_id,
      logs.file || translate('整个刷机任务时段')].join(' · ')),
    state.id && h('p', null, logs ? '链接含日志。更改范围前请先停止共享。' : '当前仅共享脱敏报告。附带日志前请先停止共享。'),
    state.available && !state.id && h('label', {className:'diagnostics-log-toggle'},
      h('input', {type:'checkbox', id:'diagnostics-support-logs', checked:!!view.picker, disabled:view.supportBusy, onChange:toggleLogs}),
      '附带刷机或串口日志'),
    view.picker && h(SupportLogChoices, {picker:view.picker, disabled:view.supportBusy, redraw}),
    h('div', {className:'agent-share-actions'},
      state.available && button('share', view.picker || logs ? '复制含日志的诊断链接' : '复制临时诊断链接'),
      button('report', '复制脱敏报告'),
      state.id && button('stop', '停止诊断共享')),
    view.manualCopy && h('textarea', {readOnly:true, value:view.manualCopy, 'aria-label':'手动复制', onFocus:(e:Event) => (e.currentTarget as HTMLTextAreaElement).select()}));
}

function DiagnosticsDialog({view, close, refresh, copy, support, toggleLogs, redraw, copyText, loadSerial, recoverTask, terminateTask, showImageTask}: DialogProps) {
  const report = view?.report;
  return h(Fragment, null,
    h('div', {className:'agent-share-head'},
      h('strong', {id:'diagnostics-title'}, view?.label || '诊断详情'),
      h('button', {id:'diagnostics-close', type:'button', onClick:close}, '关闭')),
    h('div', {id:'diagnostics-body'}, view?.support && h(SupportActions, {view, support, toggleLogs, redraw}), report
      ? h(ReportContent, {report, copyText, loadSerial, recoverTask, terminateTask, showImageTask}) : null),
    h('p', {id:'diagnostics-status', role:'status'}, view?.status || ''),
    h('div', {className:'agent-share-actions'},
      h('button', {id:'diagnostics-refresh', type:'button', disabled:!view || view.busy,
        onClick:refresh}, '刷新详情'),
      h('button', {id:'diagnostics-copy', type:'button', disabled:!!view?.busy || !report?.sections.length,
        onClick:copy}, '复制详情')));
}

export function draw(host: HTMLElement, view: View | null, actions: Omit<DialogProps, 'view'>) {
  render(h(DiagnosticsDialog, {view, ...actions}), host);
}
