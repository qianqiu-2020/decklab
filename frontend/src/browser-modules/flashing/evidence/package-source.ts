import {requireFlashImageArtifact} from './image-inputs';
import type {FlashImageArtifact, FlashImageStoreOpen} from './image-inputs';

/* Read package contents for the current task and USB attachment before reviewing a write plan. */
export const {createPackageSource} = (function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'fast' | 'ram';
  interface Board {
    card?: FlashBoard['card']; key?: string; serial?: string; connection_id?: string; target_id?: string; target_generation?: string; generation?: string;
  }
  type Artifact = FlashImageArtifact;
  type ImageName = Pick<Artifact, 'name'>;
  interface Table {name?: string; format?: string}
  type Inspection = FlashInspectionReceipt & {storages: FlashInspectionDiskReceipt[]};
  type Catalogue = FlashPlanReceipt & {requestedStorage?: string};
  type Candidate = FlashPayloadCandidate;
  interface Task {
    id: string;
    flash?: {attempt_id?: string; inspection?: FlashInspectionReceipt; operation?: string; source_url?: string; source_sha256?: string};
  }
  interface FirmwareIntent {skip_ec?: boolean; firmware_table?: string; firmware_artifact_id?: string; loader_source?: string}
  interface Fields {
    artifact?: Artifact; companion: string; mode: string; verify: string; reset: boolean; disk: string; firmware: FirmwareIntent;
  }
  interface View {
    board: Board | null; page: Board | null; sequence: number; epoch: number; workspace: object; flow: Flow;
    open: boolean; task: Task | null; selecting: boolean; reading: boolean; nor: boolean; norOnly: boolean;
    busy: boolean; transferring: boolean; canPick: boolean; imageReady: boolean; needsDisk: boolean;
    hasCapabilities: boolean; canPlan: boolean; awaitingSelection: boolean;
  }
  interface Options {
    openFastbootSequence?: NonNullable<Parameters<FlashImageStoreOpen>[1]>['openFastbootSequence'];
    request<T extends object>(url: string, payload: object): Promise<T>;
    scope(board: Board): object;
    current(board: Board, sequence: number): boolean;
    view(): View;
    fields(): Fields;
    busy(value: boolean): void;
    paint(): void;
    status(message: string, error?: boolean): void;
    progress(phase: string, done: number, total: number, active: boolean): void;
    show(inspected: Inspection, catalogue: Catalogue, candidates: Candidate[]): void;
    openStore?: FlashImageStoreOpen;
    select(artifact: Artifact): void;
    fullMode(): void;
    ramStatus(): string;
    waitingStatus(): string;
    diskStatus(artifact: Artifact): string;
    capabilityReason(): string;
    translate(message: string): string;
    canFallback(): boolean;
    openNormal(board: Board): Promise<unknown>;
    download(url: string, sha?: string): Promise<void>;
  }
  interface Receipt {inspection?: Inspection; plan?: Catalogue; payload_candidates?: Candidate[]}

  const errorText = (error: unknown) => error && typeof error === 'object' && 'message' in error
    ? String(error.message) : String(error);
  const isPackage = (artifact?: ImageName | null) => !!artifact && /\.(tar(?:\.(?:gz|xz|bz2|zst))?|tgz|zip|7z|directory)$/i.test(artifact.name || '');
  const isRamImage = (artifact?: ImageName | null) => !!artifact && /\.(?:tar\.gz|tgz|tar|zip)$/i.test(artifact.name || '')
    && !/[-_]firmware[-_.]/i.test(artifact.name);
  function isNorOnly(artifact?: ImageName | null, tables?: Table[]) {
    if (!artifact || !isPackage(artifact)) return false;
    if (!tables?.length) return /(?:^|[-_])firmware(?:[-_.]|$)/i.test(artifact.name);
    return tables.some(table => table.format === 'mtd' && table.name !== 'partition_flash.json')
      && !tables.some(table => table.format === 'gpt' && table.name !== 'partition_flash.json');
  }
  const attachment = (board: Board | null) => [board?.key, board?.serial, board?.connection_id, board?.target_id,
    board?.target_generation || board?.generation];
  const authority = (v: View) => JSON.stringify([v.sequence, v.epoch, v.flow, attachment(v.board), v.task?.id, v.task?.flash?.attempt_id,
    v.task?.flash?.inspection?.layout_digest]);

  function createPackageSource(options: Options) {
    let inspection: Inspection | null = null, catalogue: Catalogue | null = null;
    let analysed = '', catalogueAuthority = '', revision = 0;

    function destination(view: View, fields: Fields) {
      return view.norOnly || inspection && !inspection.storages.some(item => item.physical_device) ? '' : fields.disk;
    }
    function scopeKey(v: View, fields: Fields) {
      return JSON.stringify([authority(v), fields.artifact?.id, fields.artifact?.sha256, fields.companion, fields.mode, fields.verify,
        fields.reset, destination(v, fields), fields.firmware.firmware_artifact_id, fields.firmware.firmware_table,
        fields.firmware.skip_ec, fields.firmware.loader_source]);
    }
    function identity() { return scopeKey(options.view(), options.fields()); }
    function clear() { inspection = null; catalogue = null; analysed = catalogueAuthority = ''; ++revision; }
    function expire() { catalogue = null; catalogueAuthority = ''; ++revision; }

    function checkTaskScope() {
      if (!catalogueAuthority || catalogueAuthority === authority(options.view())) return false;
      clear();
      return true;
    }

    function taskInspection(value?: FlashInspectionReceipt, plan?: Catalogue) {
      if (!Array.isArray(value?.storages) || !value.storages.some(item => item.physical_device)) return false;
      inspection = {...value, storages:value.storages};
      if (!catalogue && plan) catalogue = plan;
      return true;
    }

    function canInspect(v: View, fields: Fields) {
      return v.open && v.selecting && !v.busy && !v.transferring && v.imageReady && isPackage(fields.artifact);
    }

    function inspectIfNeeded() {
      const v = options.view(), fields = options.fields();
      if (!catalogue && canInspect(v, fields) && analysed !== scopeKey(v, fields)) void inspect();
    }

    async function inspect() {
      const view = options.view(), fields = options.fields(), {board, sequence, task} = view;
      const artifactId = fields.artifact?.id, layoutDigest = task?.flash?.inspection?.layout_digest;
      if (!board || !task || !artifactId || !layoutDigest || !canInspect(view, fields)) return;
      const draft = scopeKey(view, fields), run = ++revision;
      analysed = draft;
      // Keep the storage kind during reinspection so NOR never inherits the system disk selection.
      const disk = destination(view, fields);
      catalogue = null;
      catalogueAuthority = '';
      if (view.needsDisk) {
        options.status('请选择底部的目标系统盘，再预览写入范围。');
        options.paint();
        return;
      }
      const current = () => {
        const latest = options.view();
        return run === revision && options.current(board, sequence) && latest.open && latest.selecting
          && latest.workspace === view.workspace && draft === scopeKey(latest, options.fields());
      };
      options.busy(true);
      options.paint();
      options.status('正在解析包内目标分区并核对板上布局…');
      options.progress('解析镜像包', 0, 0, true);
      const started = Date.now();
      let timer = setTimeout(function tick() {
        if (!current()) return;
        options.status('正在解压、校验并读取包内文件系统信息… 已用 ' + Math.floor((Date.now() - started) / 1000)
          + ' 秒；当前执行器不提供解压百分比，大镜像可能需要数分钟。');
        timer = setTimeout(tick, 1000);
      }, 1000);
      try {
        const result = await options.request<Receipt>('/api/flash-selection', Object.assign(options.scope(board), {
          id:task.id, preview:true, artifact_id:artifactId, mode:fields.mode, verify:fields.verify, selections:[],
          layout_digest:layoutDigest, reset_after:fields.reset, ...(disk ? {target_storage:disk} : {}), ...fields.firmware
        }));
        if (!current()) return;
        if (!Array.isArray(result.inspection?.storages) || !result.plan) throw new Error('镜像目标布局响应不完整');
        catalogue = {...result.plan, requestedStorage:disk};
        catalogueAuthority = authority(view);
        inspection = result.inspection;
        options.show(inspection, catalogue, Array.isArray(result.payload_candidates) ? result.payload_candidates : []);
        // Applying the receipt can resolve the automatic disk and update verification controls.
        analysed = identity();
        options.status('已按刷机配置识别包内目标分区；整包方式无需逐项勾选，确认前仍需预览。');
      } catch (error) { if (current()) options.status(errorText(error), true); }
      finally {
        clearTimeout(timer);
        if (options.current(board, sequence)) {
          if (options.view().task?.id === task.id && options.view().selecting) options.progress('', 0, 0, false);
          options.busy(false);
          options.paint();
        }
      }
    }

    function showChoice(artifact: Artifact, view: View) {
      const {status} = options;
      if (view.reading) return status('镜像已选择，正在读取板上存储…');
      if (view.nor && options.fields().mode === 'partitions' && !view.task)
        return status('镜像已选择；请先读取设备存储，再核对实际分区与替换内容。');
      if (view.task?.flash?.operation === 'nor-workspace') return status('镜像已选择；请核对分区与替换内容。');
      if (!view.hasCapabilities) return status(options.waitingStatus());
      const disk = options.diskStatus(artifact);
      if (disk) return status(disk);
      if (view.board?.card) return status('已选择制卡镜像。准备完成后请预览并核对介质。');
      if (!view.canPlan && !view.imageReady) return status('镜像准备完成后可预览写入范围。');
      if (!view.canPlan && !view.awaitingSelection) return status('镜像已选择；当前设备尚不能预览：' + options.capabilityReason(), true);
      status('已选择控制机缓存中的镜像；请核对写入范围并预览。');
    }

    function chooseSource(filter?: Pick<NonNullable<Parameters<FlashImageStoreOpen>[1]>, 'source'>) {
      const selected = options.view(), {board, sequence, task} = selected;
      if (!board || !selected.open || !selected.canPick) return;
      const purpose = board.card?.mode, connection = JSON.stringify(attachment(board)), inInventory = task?.flash?.operation === 'storage-inventory';
      options.openStore?.(item => {
        const current = options.view(), inventoryCompleted = inInventory && !current.task;
        if (!options.current(board, sequence) || selected.workspace !== current.workspace || selected.epoch !== current.epoch
            || purpose !== current.board?.card?.mode || selected.flow !== current.flow || !current.open || !current.canPick
            || !inventoryCompleted && (current.task?.id !== task?.id || connection !== JSON.stringify(attachment(current.board))))
          throw new Error('当前设备或任务状态已变化，请重新选择。');
        const artifact = requireFlashImageArtifact(item);
        if (current.flow === 'ram' && !isRamImage(artifact))
          throw new Error(options.translate('请选择一个原始系统镜像包（tar.gz、tgz、tar 或 zip）。'));
        options.select(artifact);
        const after = options.view();
        if (after.flow === 'ram') { options.status(options.ramStatus()); return; }
        if (after.selecting && isPackage(artifact)) { options.fullMode(); return inspect(); }
        showChoice(artifact, after);
      }, {...filter, serial:board.serial || '', ramBoot:selected.flow === 'ram',
        openFastbootSequence:selected.flow === 'normal' && !purpose ? options.openFastbootSequence : undefined});
    }

    async function useNormalFlash() {
      if (!options.canFallback()) return;
      const view = options.view(), origin = view.page || view.board, source = view.task?.flash;
      if (!origin || !source?.source_url) return;
      const connection = JSON.stringify(attachment(origin)), opening = options.openNormal(origin), workspace = options.view().workspace;
      await opening;
      const next = options.view(), target = origin.key ? next.page : next.board;
      if (!next.open || next.epoch !== view.epoch || next.flow !== 'normal' || next.workspace !== workspace
          || JSON.stringify(attachment(target)) !== connection) return;
      await options.download(source.source_url, source.source_sha256);
    }

    return {inspect, inspectIfNeeded, chooseSource, useNormalFlash, identity, clear, expire, checkTaskScope, taskInspection, isPackage, isRamImage, isNorOnly,
      get inspection() { return inspection; }, get catalogue() { return catalogue; }};
  }
  return {createPackageSource};
})(window);
