/* Validate the write scope and bind prepared previews to the verified USB loader. */
(function (browser: Window) {
  interface Plan {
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
  }
  interface Result extends Plan {plan?: Plan}
  interface Target {
    key?: string;
    target_id?: string;
    target_generation?: string;
    generation?: string;
    serial?: string;
  }
  interface PreparedTarget {target_id: string; target_generation: string; serial: string}
  interface Task {
    id: string;
    kind?: string;
    state: string;
    request_id?: string;
    flash_targets?: Target[];
    flash?: {
      bootrom_preview?: boolean;
      request_id?: string;
      request_serial?: string;
      target_id?: string;
      target_generation?: string;
      prepared_target_generation?: string;
    };
  }
  interface Client {
    request<T extends object>(url: string, payload?: object): Promise<T>;
    watch(task: Task, scope: {key: string; serial: string}, update: (current: Task) => void,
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
  }
  interface CapabilitiesReply extends Capabilities {capabilities?: Capabilities}
  type Review = {action: 'request'; mode: string; preparing: boolean} | {action: 'resume'};
  const changed = '原 USB 刷机连接已变化，请重新检测设备并提交刷机。';

  function createPreviewRequest(client: Client, selected: Target, query: string, requestId: string | undefined,
    isCurrent: () => boolean, update: (task: Task) => void) {
    const scope = {key: selected.key || '', serial: selected.serial || ''};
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

    function failure(error: unknown, bootrom: boolean) {
      const details = error && typeof error === 'object' ? error as Failure : {};
      const lostAdmission = bootrom && (details.status || 0) >= 500 && !!requestId && details.result?.request_id === requestId;
      return {uncertain: lostAdmission || !responseReceived && !details.result && !details.permanent,
        retained: details.result?.recovery_required ? details.result.task_id : undefined,
        task: details.task};
    }

    return {submit, watch, lookup, readRetained, failure, receipt: () => latest};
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
    const needsWrites = review.action === 'request' ? !prepareOnly(value, review.mode) : value.ready !== false;
    if (!id || needsWrites && (!Array.isArray(value.writes) || !value.writes.length))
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

  const evidence = (browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence;
  Object.assign(evidence, {planPreview: {prepareOnly, normalizePreview, verifyPreparedTarget, createPreviewRequest}});
})(window);
