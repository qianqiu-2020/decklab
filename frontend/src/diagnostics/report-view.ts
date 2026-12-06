/* Render the shared diagnostics dialog from an already loaded report. */
namespace deckLabDiagnosticReport {
  const {h, render, Fragment} = window.preact;
  const translate = (value: string) => window.DeckLabI18n?.translate(value) ?? value;

  type Value = string | number | boolean | null | undefined;
  export type Field = readonly [label: string | undefined, value: Value];
  export type Section = {title: string; fields: Field[]};
  export interface WindowLog {from?: number; to?: number; data?: string; limited?: boolean}
  interface TaskActions {
    id: string;
    running: boolean;
    summary: string;
    serialUrl?: string;
    recovery?: DeckLabTaskRecovery.Snapshot & {submitted?: boolean};
  }
  export interface Report {
    sections: Section[];
    task?: TaskActions;
    readingWindow?: boolean;
    windowLog?: WindowLog;
  }
  export interface View {
    label: string;
    status: string;
    busy: boolean;
    report: Report | null;
  }

  interface ReportProps {
    report: Report;
    copyText(text: string): void;
    loadSerial(report: Report): void;
    recoverTask(report: Report): void;
  }
  interface DialogProps extends Omit<ReportProps, 'report'> {
    view: View | null;
    close(): void;
    refresh(): void;
    copy(): void;
  }

  export function time(value?: number): string {
    return value != null && value > 0 ? new Date(value * 1000).toLocaleString() : '';
  }

  function ReportSection({title, fields}: Section) {
    return h(Fragment, null, h('h3', null, title), h('dl', null,
      fields.map(([label, value], index) => h(Fragment, {key: index},
        h('dt', null, label), h('dd', {'data-i18n-ignore':''}, String(value))))));
  }

  function downloadSerial(id: string, data: string) {
    const url = URL.createObjectURL(new Blob([data], {type:'text/plain;charset=utf-8'}));
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = 'serial-' + id + '.log';
    anchor.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  function TaskReportActions({task, report, copyText, loadSerial, recoverTask}: ReportProps & {task: TaskActions}) {
    const log = report.windowLog;
    const raw = log?.data;
    return h(Fragment, null,
      h('div', {className:'ft-actions'},
        h('button', {type:'button', onClick: () => copyText(task.summary)}, '复制脱敏摘要'),
        task.serialUrl ? h('button', {type:'button', disabled:report.readingWindow || !!log,
          onClick: () => loadSerial(report)}, '查看任务时段串口') : null,
        raw ? h('button', {type:'button', onClick: () => downloadSerial(task.id, raw)}, '下载串口片段') : null,
        task.recovery ? h('button', {type:'button', disabled:task.recovery.submitted,
          onClick: () => recoverTask(report)}, task.recovery.kind === 'serial-rescue'
          ? '确认停止并释放板卡' : task.recovery.kind === 'identify'
            ? '确认停止并释放串口' : '确认停止并释放控制槽位') : null),
      log ? h(Fragment, null,
        h('p', null, [time(log.from), time(log.to), log.limited ? translate('只显示可读取的末段日志') : '']
          .filter(Boolean).join(' · ')),
        h('pre', {className:'diagnostics-serial', 'data-i18n-ignore':''},
          raw || translate('这个时段没有可用串口归档'))) : null);
  }

  function ReportContent(props: ReportProps) {
    const {sections, task} = props.report;
    return h(Fragment, null, sections.map(section => h(ReportSection, {...section, key:section.title})),
      task ? h(TaskReportActions, {...props, task}) : null);
  }

  function DiagnosticsDialog({view, close, refresh, copy, copyText, loadSerial, recoverTask}: DialogProps) {
    const report = view?.report;
    return h(Fragment, null,
      h('div', {className:'agent-share-head'},
        h('strong', {id:'diagnostics-title'}, view?.label || '诊断详情'),
        h('button', {id:'diagnostics-close', type:'button', onClick:close}, '关闭')),
      h('p', {id:'diagnostics-status', role:'status'}, view?.status || ''),
      h('div', {id:'diagnostics-body'}, report ? h(ReportContent, {report, copyText, loadSerial, recoverTask}) : null),
      h('div', {className:'agent-share-actions'},
        h('button', {id:'diagnostics-refresh', type:'button', disabled:!view || view.busy,
          onClick:refresh}, '刷新详情'),
        h('button', {id:'diagnostics-copy', type:'button', disabled:!!view?.busy || !report?.sections.length,
          onClick:copy}, '复制详情')));
  }

  export function draw(host: HTMLElement, view: View | null, actions: Omit<DialogProps, 'view'>) {
    render(h(DiagnosticsDialog, {view, ...actions}), host);
  }
}
