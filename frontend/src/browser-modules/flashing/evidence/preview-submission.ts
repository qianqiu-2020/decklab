import type {FlashImageMode} from './image-inputs';
import {k1VerifiedDisk, k1Writable, k3PriorityDisk} from './storage-inventory';

/* Submit an ordinary flash preview and keep the original task when admission is uncertain. */
export const {createPreviewSubmission, needsDevicePreparation} = (function (browser: Window) {
  'use strict';

  type Target = Pick<FlashBoard, 'key' | 'serial' | 'target_id' | 'target_generation' | 'diskInventory'>;
  interface Capabilities extends Pick<FlashCapabilities, 'chip' | 'k1_disk_write' | 'storage_inventory_supported' | 'storage_inventory_preferred'> {
    supported?: boolean;
    bootrom_preview_supported?: boolean;
    binding_revision?: number;
    reset_after_supported?: boolean;
  }
  type Plan = FlashPlanReceipt;
  type Inspection = FlashInspectionReceipt;
  type Result = FlashPreviewReceipt;
  type Task = FlashTaskReceipt;
  interface Selection {storage: string; partition: string; artifact_id?: string}
  interface Firmware {skip_ec?: boolean; firmware_table?: string; firmware_artifact_id?: string; loader_source?: string}
  interface Fields {
    card?: {mode: FlashCardMode; selected?: string}; artifactId: string; mode: FlashImageMode; verify: string; reset: boolean; disk: string; norOnly: boolean;
  }
  interface View {
    board: Target | null; page: Target | null; capabilities: Capabilities | null; sequence: number; flow: string;
    allowed: boolean; preparing: boolean; hasTarget: boolean;
  }
  interface PreviewRequest {
    submit(payload: object): Promise<Result | null>;
    receipt(): Task | null;
    failure(error: unknown): {uncertain: boolean; task?: Task; retained?: string};
    readRetained(id: string): Promise<Task | null>;
  }
  interface Options {
    view(): View;
    fields(): Fields;
    choose(): Selection[];
    firmware(mode: FlashImageMode): Firmware;
    prepare(description: string): Promise<boolean>;
    autoRead(): boolean;
    readStorage(afterRead: () => void): Promise<unknown>;
    scope(target: Target): object;
    requestId(): string;
    begin(id: string): void;
    finish(): void;
    current(board: Target, sequence: number): boolean;
    remember(board: Target, id: string): unknown;
    request(board: Target, sequence: number, id: string, message: string): PreviewRequest;
    readyToWait(message: string): void;
    normalize(result: Result, options: {action: 'request'; mode: string; verify?: string; preparing: boolean}, target: Target): Plan;
    adoptLoader(result: Result, task: Task | null, target: Target, sequence: number, id: string): Promise<boolean>;
    showPrepared(result: Result, target: Target): void;
    inspection(value: Inspection): void;
    accept(plan: Plan): void;
    prepareForReview(plan: Plan): Promise<unknown>;
    renderPlan(plan: Plan): void;
    prepareOnly(plan: Plan, mode: string): boolean;
    reject(uncertain: boolean): void;
    observe(task: Task, board: Target, sequence: number): void;
    status(message: string, error?: boolean, task?: Task): void;
  }

  function needsDevicePreparation(plan: Plan, mode: string): boolean {
    return mode === 'full' && plan.requires_prepare === true && plan.ready === false && plan.confirm_after_prepare === true;
  }

  function errorText(error: unknown): string {
    return error && typeof error === 'object' && 'message' in error && typeof error.message === 'string'
      ? error.message : String(error);
  }

  function createPreviewSubmission(options: Options) {
    const waitMessage = '正在核对镜像和现场布局…';
    const enabled = (view: View) => view.flow === 'normal' && view.allowed;

    async function start() {
      let view = options.view();
      if (!view.board || !enabled(view)) return;
      const page = view.page;
      let justPrepared = false;
      if (page && !view.hasTarget && (!view.capabilities || view.capabilities.supported === false)) {
        const {artifactId, mode} = options.fields();
        if (!await options.prepare('当前开发板还未进入下载模式。确认后将重启此板、核对 USB 连接，再预览写入范围。')) return;
        view = options.view();
        const prepared = options.fields();
        if (view.page !== page || view.flow !== 'normal' || prepared.artifactId !== artifactId || prepared.mode !== mode) return;
        justPrepared = true;
      }
      const {board, capabilities, sequence} = view;
      if (!board || !capabilities || !enabled(view)) return;
      const fields = options.fields(), nativeBootrom = !fields.card && capabilities.bootrom_preview_supported === true;
      // Background discovery pauses while board tools are open. A deliberate
      // preview can still request the lightweight inventory. Never replace
      // an explicitly selected package loader with the station loader.
      const readK1 = capabilities.chip === 'k1' && capabilities.k1_disk_write === true;
      const readK3 = capabilities.chip === 'k3' && capabilities.storage_inventory_preferred === true;
      const readDisks = (readK1 || readK3) && capabilities.storage_inventory_supported === true && board.target_id && !board.diskInventory
        && !fields.card && fields.mode === 'full' && !fields.norOnly && !fields.disk
        && (!nativeBootrom || options.firmware(fields.mode).loader_source === 'builtin');
      if (readDisks || justPrepared && options.autoRead()) {
        const intent = () => {
          const {artifactId, mode, verify, reset, norOnly, card} = options.fields();
          const {loader_source, ...firmware} = options.firmware(mode);
          // The built-in loader selector disappears when the inventory read starts it.
          const loader = readDisks && loader_source === 'builtin' ? undefined : loader_source;
          return JSON.stringify([artifactId, mode, verify, reset, norOnly, card, firmware, loader]);
        };
        const expected = intent();
        await options.readStorage(() => {
          if (!options.current(board, sequence) || !enabled(options.view()) || intent() !== expected) return;
          if (readDisks && readK1) {
            const inventory = board.diskInventory, disks = inventory?.storages;
            if (!k1Writable(inventory, options.view().capabilities) || disks?.length !== 1
                || !k1VerifiedDisk(disks[0]) || options.fields().disk !== disks[0].id) return;
          }
          if (readDisks && readK3) {
            const inv = board.diskInventory, disk = options.fields().disk, current = options.view().capabilities;
            if (current?.chip !== 'k3' || !current.storage_inventory_supported || !current.storage_inventory_preferred) {
              options.status('加载器的选盘能力已变化，请重新检测 USB。', true);
              return;
            }
            if (!inv || !disk) return;
            if (inv.read_only === true ? disk !== k3PriorityDisk(inv)
              : inv.storages.length !== 1 || inv.storages[0].id !== disk || !inv.storages[0].capacity_verified) return;
          }
          void start();
        });
        return;
      }
      if (fields.card && (!fields.card.selected || !fields.disk)) { options.status('请选择制卡介质'); return; }
      const preparing = !fields.card && view.preparing && !nativeBootrom;
      const selections = preparing || fields.card || fields.mode === 'full' ? [] : options.choose();
      if (selections.some(item => !item.artifact_id)) {
        options.status('请选择至少一个分区及其载荷。');
        return;
      }
      const id = options.requestId(), current = () => options.current(board, sequence);
      const payload = fields.card ? {...options.scope(board), artifact_id:fields.artifactId, mode:fields.card.mode,
        binding_revision:capabilities.binding_revision, media_id:fields.card.selected, verify:fields.verify,
        target_storage:fields.disk, request_id:id}
        : {...options.scope(board), artifact_id:fields.artifactId, mode:fields.mode, selections,
        binding_revision:capabilities.binding_revision, verify:fields.verify,
        reset_after:!!capabilities.reset_after_supported && fields.reset,
        ...(fields.mode === 'full' && !fields.norOnly && fields.disk ? {target_storage:fields.disk} : {}),
        request_id:id, ...options.firmware(fields.mode)};
      options.begin(id);
      options.remember(board, id);
      const pending = options.request(board, sequence, id, waitMessage);
      options.readyToWait(waitMessage);
      try {
        const result = await pending.submit(payload);
        if (!result || !current()) return;
        if (nativeBootrom) {
          if (await options.adoptLoader(result, pending.receipt(), board, sequence, id) && current())
            options.showPrepared(result, board);
          return;
        }
        const value = options.normalize(result, {action:'request', mode:fields.card?.mode || fields.mode, preparing,
          ...(fields.card ? {verify:fields.verify} : {})}, board);
        if (result.inspection && Array.isArray(result.inspection.storages)) options.inspection(result.inspection);
        options.accept(value);
        if (needsDevicePreparation(value, fields.mode)) {
          await options.prepareForReview(value);
          return;
        }
        options.renderPlan(value);
        options.status(options.prepareOnly(value, fields.mode) ? '需要先准备临时刷机环境，读取布局后再选择实际写入范围。'
          : '计划已准备，请核对板卡和全部写入范围后开始。');
      } catch (error) {
        if (!current()) return;
        const failure = pending.failure(error);
        options.reject(failure.uncertain);
        options.status(failure.uncertain ? '预览提交结果未确认，请查询原任务；不会自动重新提交。' : errorText(error), true, failure.task);
        if (failure.task?.flash?.recovery_required) options.observe(failure.task, board, sequence);
        else if (failure.retained) {
          try {
            const retained = await pending.readRetained(failure.retained);
            if (retained && current()) options.observe(retained, board, sequence);
          } catch (readError) { if (current()) options.status(errorText(readError)); }
        }
      } finally { if (current()) options.finish(); }
    }

    return {start};
  }

  return {createPreviewSubmission, needsDevicePreparation};
})(window);
