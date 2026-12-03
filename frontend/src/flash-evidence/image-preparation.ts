/* Present the preparation task shared by every board using this image. */
(function (browser: Window) {
  'use strict';
  const {h, Fragment, Component, render} = browser.preact;
  const tr = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;
  interface Job {
    id?: string; state: string; error?: string;
    progress?: {phase?: string; done?: number; total?: number};
    flash?: {preview_progress?: FlashStageProgress; recovery_required?: boolean; attempt_id?: string};
  }
  interface View {artifactId: string; job: Job; directory: boolean; cancelling: boolean}
  interface Presentation {
    byId(id: string): HTMLElement;
    format(bytes: number): string;
    timing(model: FlashStageProgress, names: Record<string, string>, title: string, compact: boolean):
      {rows: import('preact').ComponentChildren; percent: number; label: string};
    cancel(artifactId: string): void;
    retry(artifactId: string): void;
    copy(error: string): void;
    recover(artifactId: string, job: Job, reason: string): Promise<void>;
  }
  const active = (job: Job) => ['queued', 'running'].includes(job.state);
  const recoveryKey = ({artifactId, job}: View) => JSON.stringify([artifactId, job.id, job.flash?.attempt_id]);

  function Preparation({view, presentation}: {view: View; presentation: Presentation}) {
    const {artifactId, job, directory, cancelling} = view;
    const {state, error, progress = {}} = job;
    const running = active(job);
    const phases: Record<string, string> = {
      'checking-image-sha256':'校验镜像 SHA-256', 'expanding-image':directory ? '建立目录快照' : '解压镜像',
      'checking-payloads':'校验包内文件', 'reading-payload-metadata':'读取文件系统与版本信息',
      'reclaiming-image-cache':'正在释放闲置的镜像准备缓存',
    };
    const trouble = !running && state !== 'completed' && state !== 'cancelled';
    const copyAvailable = !running && state !== 'cancelled' && !!error;
    const retryable = !running && state !== 'completed' && !job.flash?.recovery_required;
    const status = state === 'completed' ? '镜像已准备，可复用于其他板卡' : running
      ? cancelling ? '正在取消镜像准备…' : phases[progress.phase || ''] || '等待准备镜像'
      : state === 'cancelled' ? '已取消镜像准备，可更换镜像。' : '镜像准备未完成';
    const elapsed = running && job.flash?.preview_progress;
    const timing = elapsed && presentation.timing(elapsed, phases, '总体', true);
    const total = progress.total || 0, done = progress.done || 0;
    const bytes = running && total ? presentation.format(done) + ' / ' + presentation.format(total)
      + (timing ? '' : ' · ' + Math.floor(100 * done / total) + '%') : '';
    const receipt = trouble && error ? error : tr(status);
    return h(Fragment, null,
      h('div', {class:'fl-preparation-head'},
        h('div', null, h('strong', {id:'fl-image-preparation-status', 'data-i18n-ignore':''}, receipt),
          h('span', {id:'fl-image-preparation-bytes'}, bytes),
          h('button', {id:'fl-image-error-copy', type:'button', hidden:!copyAvailable,
            onClick:() => { if (copyAvailable) presentation.copy(error); }}, tr('复制错误详情'))),
        h('button', {id:'fl-image-preparation-cancel', type:'button', hidden:!running || !job.id, disabled:cancelling,
          onClick:() => { if (running && job.id && !cancelling) presentation.cancel(artifactId); }}, tr('取消镜像准备')),
        h('button', {id:'fl-image-preparation-retry', type:'button', hidden:!retryable,
          onClick:() => { if (retryable) presentation.retry(artifactId); }},
        tr('重新准备镜像'))),
      h('progress', {id:'fl-image-preparation-progress', hidden:!running, max:timing ? 100 : total || 1,
        value:timing ? timing.percent : total ? Math.min(done, total) : undefined, 'aria-label':'镜像准备进度'}),
      h('div', {id:'fl-image-overall', hidden:!timing},
        h('p', {id:'fl-image-overall-text'}, timing ? timing.label : ''), h('ol', {id:'fl-image-stages'}, timing ? timing.rows : null)));
  }

  interface RecoveryProps {busy: boolean; submit(reason: string): void}
  interface RecoveryState {stopped: boolean; reason: string}
  class Recovery extends Component<RecoveryProps, RecoveryState> {
    state = {stopped:false, reason:''};
    render({busy, submit}: RecoveryProps, {stopped, reason}: RecoveryState) {
      return h(Fragment, null,
        h('label', null, h('input', {id:'fl-image-stopped', type:'checkbox', checked:stopped,
          disabled:busy, onChange:(event) => this.setState({stopped:event.currentTarget.checked})}),
        tr('已检查并确认原镜像准备进程停止')),
        h('input', {id:'fl-image-recovery-reason', type:'text', placeholder:'确认依据', 'aria-label':'镜像准备恢复依据',
          disabled:busy, value:reason, onInput:(event) => this.setState({reason:event.currentTarget.value})}),
        h('button', {id:'fl-image-recover', type:'button', disabled:busy || !stopped || !reason.trim(),
          onClick:() => { if (!busy && stopped && reason.trim()) submit(reason.trim()); }},
        tr(busy ? '正在释放恢复占用…' : '释放占用')));
    }
  }

  function mountImagePreparation(presentation: Presentation) {
    const root = presentation.byId('fl-image-preparation');
    const catalogue = presentation.byId('fl-image-information-details');
    const summary = document.createElement('div'), recovery = document.createElement('div');
    // Preserve the catalogue root when replacing older installed form markup.
    for (const child of Array.from(root.children)) if (child !== catalogue) child.remove();
    root.insertBefore(summary, catalogue.parentNode === root ? catalogue : null);
    root.appendChild(recovery);
    let current: View | null = null;
    const pending = new Set<string>();

    function paint() {
      root.hidden = !current;
      root.dataset.state = current?.job.state || '';
      render(current ? h(Preparation, {view:current, presentation}) : null, summary);
      const view = current, key = view ? recoveryKey(view) : '';
      const action = view && view.job.flash?.recovery_required === true && !!view.job.id && !!view.job.flash.attempt_id;
      render(h('div', {id:'fl-image-recovery', hidden:!action},
        action && h(Recovery, {key, busy:pending.has(key), submit:reason => { void release(view, reason); }})), recovery);
    }
    async function release(view: View, reason: string) {
      const key = recoveryKey(view);
      if (view !== current || pending.has(key)) return;
      pending.add(key);
      paint();
      try { await presentation.recover(view.artifactId, view.job, reason); }
      finally { pending.delete(key); paint(); }
    }
    return function show(view: View | null) { current = view; paint(); };
  }
  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {mountImagePreparation});
})(window);
