import {matchesDiskRead} from './storage-inventory';

/* Start URL flashing or RAM boot from the reviewed device and recover the original request. */
export const {createDeviceLaunch} = (function (browser: Window) {
  'use strict';

  type Mode = 'fast' | 'ram';
  type Family = 'debian' | 'bianbu' | 'buildroot';
  type Target = FlashBoard;
  interface Draft {url: string; media: FlashStreamMedium[]; verify_archive: boolean}
  type Task = FlashTaskReceipt;
  type StreamPayload = Partial<Draft> & {
    binding_revision?: number; prepare_only?: boolean; target_generation?: string;
    system_storage?: string; reset_after?: boolean; sha256?: string; memory_budget?: number;
    builtin_layout_from?: string; builtin_layout_sha256?: string; prepared_stream_from?: string;
  };
  interface View {
    board: Target | null; pageBoard: Target | null; sequence: number; epoch: number; flow: Mode | 'normal';
    requestId: string; task: Task | null; busy: boolean; open: boolean;
    hasTarget: boolean; ramSupported: boolean; streamSupported: boolean; streamPrepare: boolean; streamPreferUSB3: boolean;
    needsFastInventory: boolean; inventoryBeforeWrite: boolean;
    bindingRevision?: number;
  }
  interface LaunchOptions {
    request<T extends object>(path: string, payload?: object): Promise<T>;
    scope(target: Target): object;
    query(target: Target): string;
    current(target: Target, sequence: number): boolean;
    view(): View;
    requestId(): string;
    clientId: string;
    setRequestId(id: string): void;
    busy(busy: boolean, render?: boolean): void;
    status(message: string, error?: boolean): void;
    uncertain(value: boolean): void;
    observe(task: Task, target: Target, sequence: number): void;
    operationReference(target: Target, ref?: string | null): string | null;
    prepareDevice(mode: Mode, action: string): Promise<boolean>;
    reprepareStream(target: Target): Promise<boolean>;
    readStorage(expected?: Target['fastDiskCheck']): Promise<unknown>;
    preparedStream(task: Task | null, target: Target): FlashStreamPreparationReceipt | null;
    invalidatePlan(): void;
    artifactId(): string;
    disabled(mode: Mode): boolean;
    ramImageStatus(): string;
    values(): Draft;
    limitation(disk: string, draft: Draft): string;
    disk(): string;
    resetAfter(): boolean;
    canChooseLayout(): boolean;
    chooseLayout(title: string, description: string, label: string, choices: {value: string; text: string}[],
      fieldLabel?: string): Promise<string | null>;
    translate(message: string): string;
  }
  type RequestError = Error & {status?: number; result?: object};
  type Action = {mode: 'ram'; artifactId: string} | {mode: 'fast'; payload: StreamPayload};

  function createDeviceLaunch(options: LaunchOptions) {
    let pending: {id: string; view: View; scope: Target} | null = null;
    let chosenSpeed: {epoch: number; targetId?: string} | null = null;
    const changed = '当前设备或任务状态已变化，请重新选择。';

    function visible(view: View, mode: Mode) {
      return view.open && view.flow === mode && view.board && !options.disabled(mode);
    }

    function confirmedTarget(view: View, mode: Mode, reprepare = false) {
      const latest = options.view();
      // Board controls can replace the serial view with a verified USB connection.
      if (!latest.open || latest.epoch !== view.epoch || latest.flow !== mode || latest.pageBoard !== view.pageBoard || !latest.board) return null;
      if ((!view.pageBoard || view.hasTarget && !reprepare) && latest.board !== view.board) return null;
      if (reprepare && latest.board.serial !== view.pageBoard?.serial) return null;
      return latest;
    }

    async function startRam() {
      const view = options.view();
      if (!visible(view, 'ram')) return;
      const artifactId = options.artifactId();
      if (view.pageBoard && !view.hasTarget && !await options.prepareDevice('ram',
        '当前开发板还未进入下载模式。确认后将重启此板、核对 USB 连接，再从所选镜像内存启动。')) return;
      const latest = confirmedTarget(view, 'ram');
      if (!latest) return;
      if (!latest.ramSupported || options.disabled('ram') || artifactId !== options.artifactId()) {
        options.status(options.ramImageStatus(), true); return;
      }
      options.invalidatePlan();
      await submit(latest, {mode:'ram', artifactId});
    }

    async function startFast() {
      const view = options.view();
      if (!view.board || !visible(view, 'fast')) return;
      const prepared = options.preparedStream(view.task, view.board);
      if (view.task && prepared) {
        await submit(view, {mode:'fast', payload:{prepared_stream_from:view.task.id, target_generation:prepared.target_generation,
          url:prepared.source_url, sha256:prepared.source_sha256, system_storage:prepared.system_storage,
          media:prepared.media, reset_after:prepared.reset_after, memory_budget:prepared.memory_budget, verify_archive:prepared.verify_archive}});
        return;
      }
      const draft = options.values(), disk = options.disk();
      const sameDraft = () => {
        const current = options.values();
        return current.url === draft.url && current.verify_archive === draft.verify_archive
          && current.media.join() === draft.media.join();
      };
      let reprepare = false;
      if (view.hasTarget && view.streamPreferUSB3 && view.pageBoard?.controlled_download_supported === true
          && (chosenSpeed?.epoch !== view.epoch || chosenSpeed.targetId !== view.board.target_id)) {
        const reset = options.resetAfter();
        const original = view.board.fastInventory?.storages.find(item => item.id === disk);
        const choice = await options.chooseLayout('选择刷机 USB 速率',
          '当前加载器使用 USB 2.0。尝试 USB 3.0 会重启此板并重新核对 USB 身份，准备完成后再确认写入。',
          '继续', [{value:'usb3', text:'尝试 USB 3.0'}, {value:'usb2', text:'继续使用 USB 2.0'}], 'USB 速率');
        if (!choice || !confirmedTarget(view, 'fast') || options.disabled('fast')) return;
        if (!sameDraft() || options.resetAfter() !== reset || draft.media.includes('system') && disk !== options.disk()) {
          options.status(changed, true); return;
        }
        reprepare = choice === 'usb3';
        if (reprepare && !await options.reprepareStream(view.board)) return;
        const connected = confirmedTarget(view, 'fast', reprepare);
        if (!connected?.hasTarget || !connected.board || connected.task || connected.busy) return;
        chosenSpeed = {epoch:view.epoch, targetId:connected.board.target_id};
        if (reprepare && draft.media.includes('system') && disk && disk !== 'auto') {
          // Reading the new inventory also prepares the K3 loader. A separate
          // click on the verified loader must authorize the actual write.
          await options.readStorage({id:disk, size:original?.size, physical_device:original?.physical_device});
          return;
        }
      }
      if (view.pageBoard && !view.hasTarget && !await options.prepareDevice('fast',
        '确认后将重启此板、核对 USB 连接，然后返回核对写入范围。')) return;
      const latest = confirmedTarget(view, 'fast', reprepare);
      if (!latest) return;
      const selectedDisk = options.disk();
      if (!sameDraft()) {
        options.status(changed, true); return;
      }
      const limitation = options.limitation(selectedDisk, draft);
      if (limitation) { options.status(limitation, true); return; }
      if (draft.media.includes('system') && disk !== selectedDisk) {
        options.status('目标磁盘选项已变化，请重新确认后再提交。', true); return;
      }
      if (options.disabled('fast')) {
        if (latest.board?.target_id && !latest.streamSupported) options.status('当前设备不支持 URL 极速刷机。', true);
        return;
      }
      const storage = draft.media.includes('system') ? selectedDisk : 'auto';
      if (!storage) { options.status('请选择要覆盖的系统盘。', true); return; }
      const readFirst = draft.media.includes('system') && latest.needsFastInventory;
      if (!latest.streamPrepare && (!view.hasTarget || reprepare || readFirst && latest.inventoryBeforeWrite)) {
        if (readFirst) {
          await options.readStorage();
        } else {
          options.status('USB 已核实，请核对目标介质后确认刷写。');
        }
        return;
      }
      await submit(latest, {mode:'fast', payload:{...draft, system_storage:storage, reset_after:options.resetAfter(),
        ...(latest.streamPrepare ? {prepare_only:true, binding_revision:latest.bindingRevision} : {})}});
    }

    async function useBuiltinLayout() {
      const view = options.view(), original = view.task, layout = original?.flash?.builtin_layout;
      if (!view.board || !original || !layout || !options.canChooseLayout()) return;
      const {translate} = options;
      const disk = layout.system_disk === 'auto' ? translate('自动选择唯一可用系统盘') : layout.system_disk;
      const names: Record<Family, string> = {debian:'Debian', bianbu:'Bianbu', buildroot:'Buildroot'};
      const recommended = layout.choices.find(item => item.archive_sha256 === layout.recommended_sha256);
      const choices = [{value:recommended ? 'auto' : '', text:recommended
        ? translate('自动（按镜像名）') + ' · ' + names[recommended.family] : translate('请选择内置分区表')}];
      choices.push(...layout.choices.map(item => ({value:item.archive_sha256, text:names[item.family] + ' · ' + item.name})));
      const selected = await options.chooseLayout('使用内置分区表？',
        translate('将继续使用原镜像，覆盖系统盘的分区表和镜像所含系统分区。') + '\n' + translate('目标系统盘') + ' · ' + disk
          + (original.flash?.media?.includes('nor') ? '\n' + translate('同时按 NOR 分区表写入启动固件。') : ''),
        '确认覆盖并刷写', choices);
      if (!selected || !options.current(view.board, view.sequence) || !options.canChooseLayout()) return;
      const latest = options.view(), latestLayout = latest.task?.flash?.builtin_layout;
      if (latest.task?.id !== original.id || !latestLayout || latestLayout.system_disk !== layout.system_disk) return;
      const confirmed = selected === 'auto' ? layout.recommended_sha256 : selected;
      if (!confirmed || selected === 'auto' && confirmed !== latestLayout.recommended_sha256
          || !latestLayout.choices.some(item => item.archive_sha256 === confirmed)) return;
      await submit(latest, {mode:'fast', payload:{builtin_layout_from:original.id, builtin_layout_sha256:confirmed}});
    }

    async function submit(view: View, action: Action) {
      const board = view.board, latest = options.view();
      if (!board || !options.current(board, view.sequence) || !latest.open || latest.flow !== action.mode || latest.busy) return;
      const payload = action.mode === 'fast' ? action.payload : null;
      const originalReference = payload?.prepared_stream_from ? options.operationReference(board) : null;
      const requestId = options.requestId();
      // Prepared URL writes override the BootROM scope with the confirmed loader generation.
      const scope = payload?.target_generation ? {...board, target_generation:payload.target_generation} : {...board};
      pending = {id:requestId, view, scope};
      options.setRequestId(requestId);
      options.busy(true);
      options.status(action.mode === 'ram' ? '正在提交内存启动任务…'
        : payload?.prepare_only ? '正在准备刷机环境…' : '正在提交极速刷写任务…');
      try {
        options.operationReference(board, 'write/' + requestId);
        const intent = action.mode === 'ram'
          ? {kind:'ram-boot', artifact_id:action.artifactId, binding_revision:view.bindingRevision} : payload;
        const response = await options.request<{task?: Task}>(action.mode === 'ram' ? '/api/task-start' : '/api/flash-stream',
          Object.assign(options.scope(scope), intent, {request_id:requestId, client_id:options.clientId}));
        if (!options.current(board, view.sequence)) return;
        const task = response.task, echoed = task?.request_id || task?.flash?.request_id;
        if (!task?.id || echoed && echoed !== requestId) throw new Error(options.translate('任务响应与请求不匹配'));
        if (payload) options.busy(false, false);
        options.observe(task, board, view.sequence);
        if (payload && !payload.prepare_only) options.status('极速刷写已开始：边下载边写入所选介质。');
      } catch (caught) {
        if (!options.current(board, view.sequence)) return;
        const error = caught as RequestError;
        if (!error.result || (error.status ?? 0) >= 500) {
          options.uncertain(true);
          options.status('提交结果未确认；请查询原任务。', action.mode === 'fast');
        } else {
          options.operationReference(board, originalReference);
          options.status(payload && error.message === 'prepared USB loader requires the original URL flash confirmation'
            ? '这块板正在等待确认原 URL 刷机。请打开原准备记录。' : error.message, action.mode === 'fast');
        }
      } finally {
        if (options.current(board, view.sequence)) options.busy(false);
      }
    }

    async function recover() {
      const view = options.view(), {board, requestId, sequence, flow} = view;
      if (!board || view.busy || !requestId || flow === 'normal') return;
      const scope = pending?.id === requestId && pending.view.board === board && pending.view.sequence === sequence
        ? pending.scope : board;
      options.busy(true);
      try {
        const response = await options.request<{task?: Task}>('/api/task?request_id=' + encodeURIComponent(requestId) + options.query(scope));
        if (!options.current(board, sequence)) return;
        const task = response.task, echoed = task?.request_id || task?.flash?.request_id;
        const matches = flow === 'ram' ? task?.kind === 'ram-boot'
          : ['stream', 'stream-prepare', 'storage-inventory'].includes(task?.flash?.operation ?? '');
        if (!task?.id || !matches || echoed && echoed !== requestId
            || task.flash?.operation === 'storage-inventory' && !matchesDiskRead(task, scope, requestId))
          throw new Error(options.translate('任务响应与请求不匹配'));
        options.uncertain(false);
        options.observe(task, board, sequence);
      } catch (caught) {
        if (options.current(board, sequence)) options.status((caught as Error).message, true);
      } finally {
        if (options.current(board, sequence)) options.busy(false);
      }
    }

    return {startRam, startFast, useBuiltinLayout, recover};
  }

  return {createDeviceLaunch};
})(window);
