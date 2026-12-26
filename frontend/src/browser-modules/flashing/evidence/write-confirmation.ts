import {cardMode, matchesCardPlan, matchesCardRequest} from './media';

/* Carry the reviewed write scope and original request through normal-flash confirmation. */
export const {createWriteConfirmation} = (function (browser: Window) {
  'use strict';

  interface Target {
    card?: FlashBoard['card'];
    id?: string;
    key?: string;
    serial?: string;
    target_id?: string;
    target_generation?: string;
  }
  type Plan = FlashPlanReceipt;
  interface Catalogue extends Plan {
    skip_ec?: boolean;
    firmware_table?: string;
    firmware_artifact_id?: string;
    requestedStorage?: string;
  }
  type Task = FlashTaskReceipt;
  interface Selection {storage?: string; partition: string; artifact_id?: string}
  interface FirmwareIntent {skip_ec?: boolean; firmware_table?: string; firmware_artifact_id?: string}
  interface SelectionFields {
    artifactId: string;
    mode: string;
    choose(): Selection[];
    verify: string;
    reset: boolean;
    skipEC?: boolean;
    firmware: FirmwareIntent;
    disk: string;
  }
  interface SelectionRequest extends FirmwareIntent {
    id: string;
    layout_digest?: string;
    selections?: Selection[];
    preview?: true;
    reset_after?: boolean;
    verify?: string;
    artifact_id?: string;
    mode?: string;
    plan_id?: string;
    target_storage?: string;
    retain_backup?: true;
    request_id?: string;
  }
  interface View {
    board: Target | null;
    sequence: number;
    task: Task | null;
    plan: Plan | null;
    busy: boolean;
    uploading: boolean;
    submissionUnknown: boolean;
    requestId: string;
    selectionPlan: Plan | null;
    selectionRequestId: string;
    awaitingSelection: boolean;
    inspection: FlashInspectionReceipt | null;
    catalogue: Catalogue | null;
    workspace: boolean;
    fullConfirmation: boolean;
    packageSelected: boolean;
    resetSupported: boolean;
    retainBackup: boolean;
    mode: string;
    bindingRevision?: number;
  }
  interface ConfirmationOptions {
    request<T extends object>(url: string, payload: object): Promise<T>;
    scope(target: Target): object;
    current(target: Target, sequence: number): boolean;
    view(): View;
    operationReference(target: Target, value: string): void;
    requestId(): string;
    status(message: string, error?: boolean): void;
    busy(value: boolean): void;
    planRequestId(value: string): void;
    uncertain(): void;
    planSubmitted(task: Task, forReview: boolean): void;
    inspectSource(): Promise<void>;
    selectionFields(): SelectionFields;
    selectionScope(): string;
    selectionRequestId(value: string): void;
    selectionPlan(plan: Plan): void;
    confirmSelection(task: Task): void;
    expireCatalogue(): void;
    observe(task: Task, target: Target, sequence: number): void;
  }
  type RequestError = Error & {status?: number; result?: object};

  function createWriteConfirmation(options: ConfirmationOptions) {
    async function start() {
      const view = options.view();
      if (view.busy || !view.board || !view.plan || view.submissionUnknown) return;
      await submitPlan(view.plan, view.plan.ready === false && view.plan.confirm_after_prepare === true);
    }

    async function submitPlan(plan: Plan, forReview: boolean) {
      const view = options.view(), {board, sequence} = view;
      if (!board) return;
      const card = cardMode(plan.mode);
      if ((card || plan.media || plan.media_id) && (!board.card || plan.verify !== options.selectionFields().verify || !matchesCardPlan(plan, board, board.card))) {
        options.status('制卡介质或 USB 连接已变化，请重新查找并预览。');
        return;
      }
      const requestId = forReview ? 'prepare-' + plan.id : view.requestId;
      options.planRequestId(requestId);
      options.busy(true);
      options.status(forReview ? '准备设备并核对现场写入范围…' : '正在提交刷机任务…');
      try {
        options.operationReference(board, 'write/' + requestId);
        const response = await options.request<{task?: Task}>('/api/task-start', Object.assign(options.scope(board), {
          kind:'flash', ...(forReview ? {prepare_for_review:true} : {}), ...(!card && view.mode === 'partitions' ? {temporary_snapshot:true} : {}),
          ...(!card && view.retainBackup ? {retain_backup:true} : {}), plan_id:plan.id,
          binding_revision:plan.binding_revision === undefined ? view.bindingRevision : plan.binding_revision, request_id:requestId
        }));
        if (!options.current(board, sequence)) return;
        const task = response.task, echoed = task?.request_id || task?.flash?.request_id;
        if (!task?.id || echoed && echoed !== requestId || !matchesCardRequest(task, plan, requestId)) throw new Error('任务响应与请求不匹配');
        options.planSubmitted(task, forReview);
        options.status('');
        options.observe(task, board, sequence);
      } catch (caught) {
        if (!options.current(board, sequence)) return;
        const error = caught as RequestError;
        if (!error.result || (error.status ?? 0) >= 500) {
          options.uncertain();
          options.status('提交结果未确认；请查询原任务，勿重新刷写。');
        } else options.status(error.message);
      } finally {
        if (options.current(board, sequence)) options.busy(false);
      }
    }

    async function submitSelection(previewOnly?: boolean) {
      let view = options.view();
      const {board, sequence, task} = view;
      const current = () => !!board && options.current(board, sequence);
      const ownsTask = () => current() && options.view().task?.id === task?.id;
      if (!board || !task || view.busy || view.uploading || view.submissionUnknown
          || !view.awaitingSelection || !view.inspection) return;
      if (view.workspace && !view.catalogue && view.packageSelected) {
        await options.inspectSource();
        view = options.view();
        if (!ownsTask() || !view.workspace || !view.catalogue || !view.inspection
            || view.busy || view.uploading || view.submissionUnknown || !view.awaitingSelection) return;
      }
      const fields = options.selectionFields(), catalogue = view.workspace ? view.catalogue : null;
      const wholeImage = view.fullConfirmation || !!catalogue && fields.mode === 'full';
      const chosen = wholeImage ? [] : fields.choose();
      if (!wholeImage && (!chosen.length || chosen.some(entry => !entry.artifact_id))) {
        options.status('请选择至少一个分区及其载荷。'); return;
      }
      options.busy(true);
      options.status('正在提交分区选择…');
      const preview = !view.selectionPlan || previewOnly === true;
      const reviewedScope = preview ? options.selectionScope() : '';
      const ownsResponse = () => ownsTask() && (!preview || reviewedScope === options.selectionScope());
      try {
        const payload: SelectionRequest = {id:task.id,
          layout_digest:catalogue ? task.flash?.inspection?.layout_digest : view.inspection.layout_digest || task.flash?.layout_digest};
        if (preview) {
          payload.selections = chosen;
          payload.preview = true;
          if (fields.skipEC !== undefined) payload.skip_ec = fields.skipEC;
          if (view.workspace || view.resetSupported) payload.reset_after = view.resetSupported && fields.reset;
          payload.verify = fields.verify;
          if (catalogue) {
            payload.artifact_id = fields.artifactId;
            payload.mode = fields.mode;
            Object.assign(payload, fields.firmware);
            if (!!catalogue.skip_ec === !!payload.skip_ec && catalogue.firmware_table === payload.firmware_table
                && catalogue.firmware_artifact_id === payload.firmware_artifact_id && (!catalogue.verify || catalogue.verify === payload.verify))
              payload.plan_id = catalogue.id || catalogue.plan_id;
            // Revalidate the input, including a single disk resolved automatically.
            const requested = payload.plan_id ? catalogue.requestedStorage : fields.disk;
            if (requested) payload.target_storage = requested;
          }
        } else {
          payload.plan_id = view.selectionPlan?.id || view.selectionPlan?.plan_id;
          if (view.retainBackup) payload.retain_backup = true;
          payload.request_id = view.selectionRequestId || options.requestId();
          options.selectionRequestId(payload.request_id);
        }
        const response = await options.request<{task?: Task; plan?: Plan}>('/api/flash-selection',
          Object.assign(options.scope(board), payload));
        if (!ownsResponse()) return;
        if (response.plan) {
          if (!options.view().awaitingSelection) return;
          if (!(response.plan.id || response.plan.plan_id) || !Array.isArray(response.plan.writes) || !response.plan.writes.length)
            throw new Error('刷机计划缺少写入范围，不能执行。');
          options.selectionPlan(response.plan);
        } else {
          if (response.task?.id !== task.id) throw new Error('任务响应与请求不匹配');
          if (!['queued', 'running'].includes(options.view().task?.state ?? '') && ['queued', 'running'].includes(response.task.state)) return;
          if (payload.plan_id && !preview) options.confirmSelection(task);
          options.observe(response.task, board, sequence);
        }
      } catch (caught) {
        if (!ownsResponse()) return;
        const error = caught as RequestError;
        if (preview && error.status === 409 && error.message.includes('source image preview changed or expired')) {
          options.expireCatalogue();
          options.status('镜像预览已失效，请重新预览写入范围。', true);
        } else options.status(error.result ? error.message : '选择提交结果未确认；正在查询原任务，请勿创建新任务。', true);
      } finally {
        if (current()) options.busy(false);
      }
    }

    return {start, submitPlan, submitSelection};
  }

  return {createWriteConfirmation};
})(window);
