/* Validate the write scope and bind prepared previews to the verified USB loader. */
(function (browser: Window) {
  interface Draft {
    mode?: string;
    verify?: 'none' | 'if-supported' | 'required';
    reset_after?: boolean;
    loader_source?: string;
    artifact_id?: string;
    firmware_table?: string;
    firmware_artifact_id?: string;
    target_storage?: string;
  }
  interface Artifact {id: string; name: string; size?: number}
  interface Plan extends Draft {
    id?: string;
    plan_id?: string;
    target_id?: string;
    target_generation?: string;
    binding_revision?: number;
    requires_prepare?: boolean;
    ready?: boolean;
    writes?: unknown[];
    write_layout?: boolean;
    confirm_after_prepare?: boolean;
    components?: (Artifact | {id?: undefined})[];
  }
  interface Result extends Plan {plan?: Plan; inspection?: {storages?: unknown[]}}
  interface PreviewProgress {phase?: string; done?: number; total?: number}
  interface Target {
    key?: string;
    target_id?: string;
    target_generation?: string;
    generation?: string;
    serial?: string;
    label?: string;
    chip?: string;
    serialIdentity?: string;
  }
  interface PreparedTarget {target_id: string; target_generation: string; serial: string}
  interface Task {
    id: string;
    kind?: string;
    state: string;
    request_id?: string;
    progress?: PreviewProgress;
    error?: string;
    flash_targets?: Target[];
    flash?: {
      bootrom_preview?: boolean;
      request_id?: string;
      request_serial?: string;
      target_id?: string;
      target_generation?: string;
      prepared_target_generation?: string;
      recovery_required?: boolean;
      preview_intent?: Draft;
      preview_source?: Artifact;
      preview_firmware?: Artifact;
      preview_progress?: PreviewProgress;
    };
  }
  interface Client {
    request<T extends object>(url: string, payload?: object): Promise<T>;
    watch(task: Task, scope: {key: string; serial: string; targetId?: string}, update: (current: Task) => void,
      current: () => boolean): Promise<Result | null>;
  }
  interface Failure {
    status?: number;
    permanent?: boolean;
    result?: {request_id?: string; recovery_required?: boolean; task_id?: string};
    task?: Task;
  }
  interface Capabilities {
    target_id?: string;
    target_generation?: string;
    board_serial?: string;
    binding_revision?: number;
    present?: boolean;
    supported?: boolean;
    mode?: string;
    label?: string;
    chip?: string;
    console_link?: unknown;
    usb?: unknown;
    device?: string;
    usb_location?: string;
    usb_link_speed?: number;
  }
  interface CapabilitiesReply extends Capabilities {capabilities?: Capabilities}
  type Review = {action: 'request'; mode: string; preparing: boolean} | {action: 'resume'; mode?: string};
  const changed = '原 USB 刷机连接已变化，请重新检测设备并提交刷机。';

  function createPreviewRequest(client: Client, selected: Target, query: string, requestId: string | undefined,
    isCurrent: () => boolean, update: (task: Task) => void) {
    const scope = {key: selected.key || '', serial: selected.serial || '', targetId: selected.target_id};
    let responseReceived = false;
    let latest: Task | null = null;

    function checked(task: Task | undefined): Task {
      const receiptRequest = task?.request_id || task?.flash?.request_id;
      if (!task?.id || (task.kind && task.kind !== 'flash-preview')
          || (requestId && receiptRequest && receiptRequest !== requestId))
        throw new Error('刷机预览回执与原请求不匹配。');
      return task;
    }

    function watch(task: Task): Promise<Result | null> {
      if (!isCurrent()) return Promise.resolve(null);
      return client.watch(checked(task), scope, current => {
        if (!isCurrent()) return;
        latest = checked(current);
        update(latest);
      }, isCurrent);
    }

    async function submit(payload: object): Promise<Result | null> {
      const result = await client.request<Result & {task?: Task}>('/api/flash-plan', payload);
      responseReceived = true;
      if (!isCurrent()) return null;
      return result.task ? watch(result.task) : result;
    }

    async function lookup(): Promise<Task | null> {
      if (!requestId) throw new Error('刷机预览缺少原请求编号。');
      const response = await client.request<{task?: Task}>('/api/task?request_id=' + encodeURIComponent(requestId) + query);
      return isCurrent() ? checked(response.task) : null;
    }

    async function readRetained(id: string): Promise<Task | null> {
      const response = await client.request<{task?: Task}>('/api/task?id=' + encodeURIComponent(id) + query);
      if (!isCurrent()) return null;
      if (response.task?.id !== id) throw new Error('恢复占用回执与原任务不匹配。');
      return response.task;
    }

    function failure(error: unknown) {
      const details = error && typeof error === 'object' ? error as Failure : {};
      const lostAdmission = (details.status || 0) >= 500 && !!requestId && details.result?.request_id === requestId;
      return {uncertain: lostAdmission || !responseReceived && !details.result && !details.permanent,
        retained: details.result?.recovery_required ? details.result.task_id : undefined,
        task: details.task};
    }

    return {submit, watch, lookup, readRetained, failure, validate:checked, receipt: () => latest};
  }

  function prepareOnly(value: Plan | null, mode: string): boolean {
    return !!value && value.ready === false && mode === 'partitions' && !(value.writes || []).length;
  }

  function normalizePreview(result: Result, review: Review, selected: Target): Plan & {id: string} {
    const value = result.plan || result;
    const generation = selected.target_generation || selected.generation;
    if (selected.target_id && ((value.target_id && value.target_id !== selected.target_id)
        || (generation && value.target_generation && value.target_generation !== generation)))
      throw new Error(changed);
    if (result.requires_prepare || value.requires_prepare) {
      value.requires_prepare = true;
      value.ready = false;
    }
    if (review.action === 'request' && review.preparing && review.mode === 'partitions'
        && (value.ready !== false || !Array.isArray(value.writes) || value.writes.length || value.write_layout !== false))
      throw new Error('刷机准备计划包含存储写入，不能执行。');
    const id = value.id || value.plan_id || result.plan_id;
    const mode = review.mode || value.mode;
    // Older live-inspection plans have an explicit empty partition scope and may omit preparation flags.
    const partitionPreparation = mode === 'partitions' && value.write_layout !== true
      && Array.isArray(value.writes) && value.writes.length === 0;
    const fullPreparation = mode === 'full' && value.requires_prepare === true && value.confirm_after_prepare === true;
    const valid = value.ready === false ? partitionPreparation || fullPreparation
      : Array.isArray(value.writes) && value.writes.length > 0;
    if (!id || !valid)
      throw new Error('刷机计划缺少写入范围，不能执行。');
    return Object.assign(value, {id});
  }

  async function verifyPreparedTarget(result: Result, task: Task | null, selected: Target, request: string,
      readCapabilities: (target: PreparedTarget) => Promise<CapabilitiesReply>, current: () => boolean) {
    const value = result.plan, details = task?.flash || {};
    const {target_id: targetId, target_generation: original, prepared_target_generation: prepared,
      request_serial: serial} = details;
    const generation = selected.target_generation || selected.generation;
    const sameBoard = selected.target_id ? selected.target_id === targetId && (!selected.serial || selected.serial === serial)
      : selected.serial === serial;
    if (task?.kind !== 'flash-preview' || task.state !== 'completed' || details.bootrom_preview !== true
        || !request || (task.request_id || details.request_id) !== request
        || !targetId || !original || !prepared || original === prepared || !serial
        || !Array.isArray(task.flash_targets)
        || !task.flash_targets.some(target => target?.target_id === targetId && target.generation === original)
        || !sameBoard || generation && generation !== original && generation !== prepared
        || !value || value.target_id !== targetId || value.target_generation !== prepared
        || result.requires_prepare || value.requires_prepare || value.ready === false || value.confirm_after_prepare
        || !(value.id || value.plan_id) || !Array.isArray(value.writes) || !value.writes.length)
      throw new Error(changed);
    const target = {target_id: targetId, target_generation: prepared, serial};
    const reply = await readCapabilities(target);
    if (!current()) return null;
    const latest = reply.capabilities || reply;
    if (latest.target_id !== targetId || latest.target_generation !== prepared || latest.board_serial !== serial
        || latest.binding_revision !== value.binding_revision || latest.present !== true
        || latest.supported !== true || latest.mode !== 'loader') throw new Error(changed);
    return {target, capabilities: latest};
  }

  interface RestoreOptions {
    client: Client;
    query(target: Target): string;
    current(target: Target, sequence: number): boolean;
    reference(target: Target, value?: null): string | null;
    mode(): string;
    pendingId(): string;
    enqueue(id: string): void;
    finish(): void;
    clearUnknown(): void;
    showProgress(task: Task, progress: PreviewProgress | null, active: boolean): void;
    restoreDraft(intent: Draft, source?: Artifact, companion?: Artifact): void;
    restorePlan(value: Plan & {id: string}, inspection?: Result['inspection']): void;
    needsDevicePreparation(value: Plan, mode?: string): boolean;
    prepareForReview(value: Plan): Promise<void>;
    hasCapabilities(): boolean;
    useCapabilities(value: Capabilities, target?: string): void;
    observe(task: Task, target: Target, sequence: number): void;
    status(message: string, failed?: boolean): void;
  }

  const running = (task: Task) => task.state === 'queued' || task.state === 'running';
  const message = (error: unknown) => error instanceof Error ? error.message : String(error);

  function createPreviewRestore(options: RestoreOptions) {
    function request(selected: Target, sequence: number, id?: string, wait?: string) {
      return createPreviewRequest(options.client, selected, options.query(selected), id,
        () => options.current(selected, sequence), task => {
          if (task.state === 'cancelled') {
            const original = options.pendingId();
            if (original && options.reference(selected) === original) options.reference(selected, null);
          }
          options.showProgress(task, running(task) ? task.flash?.preview_progress || null : null, running(task));
          if (wait) options.status(wait);
        });
    }

    function readCapabilities(selected: Target) {
      return options.client.request<CapabilitiesReply>('/api/flash-capabilities?' + options.query(selected).slice(1));
    }

    async function adopt(result: Result, task: Task | null, selected: Target, sequence: number, id: string) {
      const verified = await verifyPreparedTarget(result, task, selected, id, readCapabilities,
        () => options.current(selected, sequence));
      if (!verified || !options.current(selected, sequence)) return false;
      const {target, capabilities} = verified;
      if (!selected.target_id) selected.serialIdentity = selected.serial || selected.key;
      Object.assign(selected, target, {generation:target.target_generation, present:true, observingTask:false,
        mode:capabilities.mode, label:capabilities.label || selected.label, chip:capabilities.chip || selected.chip,
        console_link:capabilities.console_link, usb:capabilities.usb, device:capabilities.device,
        usb_location:capabilities.usb_location, usb_link_speed:capabilities.usb_link_speed});
      options.useCapabilities(capabilities, target.target_id);
      return true;
    }

    function show(result: Result, selected: Target, originalMode?: string) {
      const mode = originalMode || result.plan?.mode || result.mode || options.mode();
      const value = normalizePreview(result, {action:'resume', mode}, selected);
      options.restorePlan(value, result.inspection);
      return value;
    }

    function failed(error: unknown, selected: Target, sequence: number) {
      if (!options.current(selected, sequence)) return;
      const task = (error as Failure | null)?.task;
      if (task?.flash?.recovery_required) options.observe(task, selected, sequence);
      options.status(message(error), true);
    }

    async function restore(task: Task, selected: Target, sequence: number, pending: ReturnType<typeof request>,
      original?: string, continuing = false) {
      const details = pending.validate(task).flash;
      if (details?.recovery_required && !running(task)) {
        options.observe(task, selected, sequence);
        return;
      }
      const native = details?.bootrom_preview === true;
      const intent = details?.preview_intent || {};
      if (continuing || native || details?.preview_intent || details?.preview_source || details?.preview_firmware)
        options.restoreDraft(intent, details?.preview_source, details?.preview_firmware);
      if (!options.hasCapabilities() && !native) {
        const reply = await readCapabilities(selected);
        if (!options.current(selected, sequence)) return;
        options.useCapabilities(reply.capabilities || reply);
      }
      const result = await pending.watch(task);
      if (!result || !options.current(selected, sequence)) return;
      if (native && !await adopt(result, pending.receipt(), selected, sequence, original || '')) return;
      const plan = show(result, selected, intent.mode);
      if (!native && continuing && options.needsDevicePreparation(plan, intent.mode)) await options.prepareForReview(plan);
    }

    async function resume(task: Task, selected: Target, sequence: number, requested?: string) {
      if (!options.current(selected, sequence)) return;
      const reference = options.reference(selected);
      const original = requested || task.request_id || task.flash?.request_id;
      const continuing = running(task) && !!task.request_id && reference === task.request_id;
      options.enqueue(task.request_id || reference || '');
      try { await restore(task, selected, sequence, request(selected, sequence, original), original, continuing); }
      catch (error) { failed(error, selected, sequence); }
      finally { if (options.current(selected, sequence)) options.finish(); }
    }

    async function recover(requestId: string, selected: Target, sequence: number) {
      options.enqueue(requestId);
      const pending = request(selected, sequence, requestId);
      try {
        const original = await pending.lookup();
        if (!original || !options.current(selected, sequence)) return;
        options.clearUnknown();
        await restore(original, selected, sequence, pending, requestId);
      } catch (error) { failed(error, selected, sequence); }
      finally { if (options.current(selected, sequence)) options.finish(); }
    }

    return {request, adopt, show, resume, recover};
  }

  const evidence = (browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence;
  Object.assign(evidence, {planPreview: {prepareOnly, normalizePreview, createPreviewRestore}});
})(window);
