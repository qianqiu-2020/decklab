import type {FlashCataloguePreparation} from './catalogue';
import type {FlashFirmwareJob} from './firmware-inputs';
import type {FlashImageArtifact} from './image-inputs';
import {errorMessage} from '../../tasks/client';
import {checkImageRetry, confirmAttempt, linkedImageRetry, type Attempt, type ImageAttempt} from '../../tasks/recovery';

/* Present the preparation task shared by every board using this image. */
export interface FlashImagePreparationJob extends FlashFirmwareJob {
  image_recovery_pending?: boolean;
  kind?: string;
  outcome?: string;
  cancel_requested?: boolean;
  progress?: {phase?: string; done?: number; total?: number};
  flash?: ImageAttempt & {preview_progress?: FlashStageProgress};
  result?: NonNullable<Attempt['result']> & {artifact?: Pick<FlashImageArtifact, 'id' | 'name' | 'sha256'>; preparation?: FlashCataloguePreparation};
}

export const {createImagePreparation, mountImagePreparation} = (function (browser: Window) {
  'use strict';
  const {h, Fragment, Component, render} = browser.preact;
  const tr = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;
  type Job = FlashImagePreparationJob;
  interface View {artifactId: string; job: Job; directory: boolean; cancelling: boolean}
  interface Presentation {
    byId(id: string): HTMLElement;
    format(bytes: number): string;
    timing(model: FlashStageProgress, names: Record<string, string>, title: string, compact: boolean):
      {rows: import('preact').ComponentChildren; percent: number; label: string};
    cancel(artifactId: string): void;
    retry(artifactId: string): void;
    copy(error: string): void;
    storage?(): (() => void) | undefined;
    recover(artifactId: string, job: Job, reason: string): Promise<void>;
  }
  const active = (job?: {state: string} | null) => job?.state === 'queued' || job?.state === 'running';
  function outdatedMetadata(info?: FlashCataloguePreparation) {
    const version = info?.metadata_version || 0;
    if (version >= 3) return false;
    const needsRefresh = (fs: FlashPayloadFactsReceipt) => fs.kernels?.length || fs.boot?.kernel_files?.length ||
      (version < 2 && (fs.boot || fs.filesystem?.type?.startsWith('fat')));
    return info?.payload_metadata?.some(({content}) => content &&
      (needsRefresh(content) || content.partitions?.some(needsRefresh)));
  }
  const recoveryKey = ({artifactId, job}: View) => JSON.stringify([artifactId, job.id, job.flash?.attempt_id]);

  type Image = FlashImageArtifact;
  interface PreparationOptions {
    request<T extends object>(url: string, payload?: object): Promise<T>;
    watch(job: Job, scope: {key: string}, report: (job: Job) => void): Promise<object | null>;
    requestId(): string;
    canPrepare(hasReceipt: boolean): boolean;
    selected(id: string): boolean;
    visible(id: string): boolean;
    open(): boolean;
    recoveryErrorVisible(id: string): () => boolean;
    paint(): void;
    completed(artifact: Image): void;
    status(message: string, error: boolean): void;
  }

  function errorText(error: unknown): string {
    return typeof error === 'object' && error && 'message' in error ? String(error.message) : String(error);
  }

  function isJob(value: unknown): value is Job {
    return typeof value === 'object' && !!value && 'state' in value && typeof value.state === 'string';
  }

  function createImagePreparation(options: PreparationOptions) {
    const jobs = new Map<string, Job>(), cancelling = new Set<string>();
    function isCancelling(job?: Job) {
      return !!job && (!!job.cancel_requested || !!job.id && cancelling.has(job.id));
    }

    async function prepare(artifact?: Image, receipt?: Job | null, retry = false) {
      if (!artifact || !options.canPrepare(!!receipt) || (!retry && jobs.has(artifact.id))) return;
      const id = artifact.id;
      let marker: Job = {state:'queued'};
      jobs.set(id, marker);
      options.paint();
      try {
        const info = receipt?.result?.preparation;
        if (receipt?.state === 'completed' && outdatedMetadata(info)) receipt = null;
        if (info?.catalogue?.length && (!info.layout_version || info.layout_version < 2 && info.catalogue.some(t => t.format === 'mtd')))
          receipt = null;
        const latest = receipt || (await options.request<{task: Job}>('/api/image-prepare',
          {id, ...(retry ? {request_id:options.requestId()} : {})})).task;
        if (jobs.get(id) !== marker) return;
        const watch = (job: Job, original?: Job) => options.watch(job, {key:''}, value => {
          if (original) checkImageRetry(original, value);
          const known = jobs.get(id);
          if (!known || (known !== marker && known.id !== value.id)) return;
          if (known.id === value.id && active(value)) {
            if (!active(known)) return;
            if (known.cancel_requested) value.cancel_requested = true;
          }
          marker = value;
          jobs.set(id, value);
          if (options.selected(id)) options.paint();
        });
        try {
          await watch(latest);
        } catch (error) {
          if (jobs.get(id) !== marker) return;
          const next = await linkedImageRetry(options.request, marker, artifact);
          if (!next) throw error;
          if (jobs.get(id) !== marker) return;
          await watch(next, marker);
        }
      } catch (error) {
        const latest = jobs.get(id);
        if (!latest || (latest !== marker && (latest.id !== marker.id || !active(latest)))) return;
        marker = typeof error === 'object' && error && 'task' in error && isJob(error.task)
          ? error.task : {...latest, state:'failed', error:errorText(error)};
        jobs.set(id, marker);
      }
      if (jobs.get(id) === marker && options.selected(id)) {
        options.paint();
        if (marker.state === 'completed') options.completed(artifact);
      }
    }

    async function cancel(artifactId: string) {
      const current = jobs.get(artifactId), id = current?.id;
      if (!id || !active(current) || isCancelling(current)) return;
      cancelling.add(id);
      options.paint();
      try {
        const result = await options.request<{task?: Job}>('/api/task-cancel', {id});
        const latest = jobs.get(artifactId);
        if (latest?.id === id && active(latest) && result.task?.id === id) jobs.set(artifactId, result.task);
      } catch (error) {
        if (options.visible(artifactId)) options.status(errorText(error), true);
      } finally {
        cancelling.delete(id);
        options.paint();
      }
    }

    async function recover(artifactId: string, current: Job, reason: string) {
      const original = jobs.get(artifactId), id = current.id, attempt = current.flash?.attempt_id;
      if (original?.kind !== 'image-prepare' || !id || !attempt || original.id !== id ||
          original.image_recovery_pending || original.flash?.attempt_id !== attempt || !original.flash.recovery_required) return;
      const errorVisible = options.recoveryErrorVisible(artifactId);
      try {
        const reviewed = {...original, id, kind:original.kind};
        const task = await confirmAttempt(options.request, reviewed, {},
          '/api/task?id=' + encodeURIComponent(id), reason);
        const latest = jobs.get(artifactId);
        if (latest?.id === id && latest.flash?.attempt_id === attempt) jobs.set(artifactId, task);
        if (options.open() && options.visible(artifactId)) options.paint();
      } catch (error) {
        if (errorVisible()) options.status(errorText(error), true);
      }
    }

    return {prepare, cancel, recover, active, isCancelling, get: (id?: string) => id ? jobs.get(id) : undefined,
      forget: (id: string) => jobs.delete(id)};
  }

  function Preparation({view, presentation}: {view: View; presentation: Presentation}) {
    const {artifactId, job, directory, cancelling} = view;
    const {state, error, progress = {}} = job;
    const recovering = state === 'interrupted' && job.image_recovery_pending === true;
    const running = active(job);
    const phases: Record<string, string> = {
      'checking-image-sha256':'校验镜像 SHA-256', 'expanding-image':directory ? '建立目录快照' : '解压镜像',
      'checking-payloads':'校验包内文件', 'reading-payload-metadata':'读取文件系统与版本信息',
      'reclaiming-image-cache':'正在释放闲置的镜像准备缓存',
    };
    const trouble = !recovering && !running && state !== 'completed' && state !== 'cancelled';
    const copyAvailable = !recovering && !running && state !== 'cancelled' && !!error;
    const retryable = !job.image_recovery_pending && !running && state !== 'completed' && !job.flash?.recovery_required;
    const status = recovering ? '正在自动恢复镜像准备…' : state === 'completed' ? '镜像已准备，可复用于其他板卡' : running
      ? cancelling ? '正在取消镜像准备…' : phases[progress.phase || ''] || '等待准备镜像'
      : state === 'cancelled' ? '已取消镜像准备，可更换镜像。' : '镜像准备未完成';
    const elapsed = running && job.flash?.preview_progress;
    const timing = elapsed && presentation.timing(elapsed, phases, '总体', true);
    const total = progress.total || 0, done = progress.done || 0;
    const bytes = running && total ? presentation.format(done) + ' / ' + presentation.format(total)
      + (timing ? '' : ' · ' + Math.floor(100 * done / total) + '%') : '';
    const {artifact, preparation} = job.result || {};
    // A reused workspace can retain the decoder settings from its original import.
    const parallel = job.kind === 'image-prepare' && state === 'completed' && job.outcome === 'acknowledged'
      && !error && !job.flash?.recovery_required && !directory && artifact?.id === artifactId
      && /^[^/\\]+\.tar\.gz$/i.test(artifact.name)
      && preparation?.reused === false && preparation.decoder === 'pgzip' && preparation.parallel_readback === true;
    const receipt = trouble && error ? tr(errorMessage(error) || error) : tr(status) + (parallel ? ' · ' + tr('已并行校验') : '');
    const storage = trouble && error && /磁盘|额度|空间不足|quota|free space/i.test(error) && presentation.storage?.();
    return h(Fragment, null,
      h('div', {class:'fl-preparation-head'},
        h('div', null, h('strong', {id:'fl-image-preparation-status', 'data-i18n-ignore':''}, receipt),
          h('span', {id:'fl-image-preparation-bytes'}, bytes),
          storage && h('button', {id:'fl-image-storage', type:'button', onClick:storage}, tr('磁盘占用')),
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
    const summary = presentation.byId('fl-image-preparation-summary');
    const recovery = presentation.byId('fl-image-preparation-recovery');
    let current: View | null = null;
    const pending = new Set<string>();

    function paint() {
      root.hidden = !current;
      root.dataset.state = current?.job.state || '';
      render(current ? h(Preparation, {view:current, presentation}) : null, summary);
      const view = current, key = view ? recoveryKey(view) : '';
      const action = view && !view.job.image_recovery_pending && view.job.flash?.recovery_required === true && !!view.job.id && !!view.job.flash.attempt_id;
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
  return {createImagePreparation, mountImagePreparation};
})(window);
