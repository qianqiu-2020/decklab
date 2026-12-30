import type {FlashImageMode} from './image-inputs';
import {sameFlashImage} from './firmware-inputs';
import {pairingHint, query} from '../target-scope';

export function streamTargetHint(capabilities: FlashCapabilities | null) {
  if (capabilities?.stream_prepare_only && (capabilities.stream_active_only || capabilities.k1_disk_write))
    return '点击「准备刷机环境」会加载临时 U-Boot 并核对板号。选中系统盘时会读取磁盘列表。确认覆盖后才会写入。';
  if (capabilities?.stream_flash_supported) return '';
  return capabilities?.chip === 'k1' && capabilities.storage_inventory_supported && capabilities.preparable
    ? capabilities.storage_inventory_scope === 'physical'
      ? '点击「读取磁盘列表」可加载临时 U-Boot，不会写盘。'
      : '点击「读取当前系统盘分区表」可加载临时 U-Boot，不会写盘。'
    : '当前设备不支持 URL 极速刷机。';
}

/* Select a particular USB attachment, or restore the original task before probing it. */
export const {createTargetEntry, createConnectedTarget} = (function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'ram' | 'fast';
  interface Task {id: string; state: string}
  interface RememberedImage {id?: string; firmware?: string; mode?: FlashImageMode; loader_source?: string}
  interface View {
    page: FlashBoard | null; flow: Flow; task: Task | null; busy: boolean; preparing: boolean; uncertain: boolean;
    transferring: boolean; open: boolean;
  }
  interface Options {
    request<T extends object>(path: string, payload?: object): Promise<T>;
    scope(target: FlashBoard): object;
    view(): View;
    current(target: FlashBoard, sequence: number): boolean;
    loadHistory(target: FlashBoard, sequence: number, existing?: Task | null, fresh?: boolean): Promise<boolean>;
    begin(target: FlashBoard): number;
    release(): void;
    restorePage(page: FlashBoard | null, original?: FlashBoard | null): void;
    rejectIdentity(target: FlashBoard, page: FlashBoard): void;
    detachManualPage(): void;
    beginManualChoice(): void;
    clearManualChoice(): void;
    manualAllowed(): boolean;
    eligible(target: FlashBoard, board: FlashBoard | null): boolean;
    linkedSerial(target: FlashBoard): string;
    showCapabilities(capabilities: FlashCapabilities): void;
    showAttachment(target: FlashBoard): void;
    discover(): Promise<unknown>;
    paint(): void;
    readWiring(page: FlashBoard): Promise<object | null>;
    showWiring(wiring: object | null): void;
    hasTarget(): boolean;
    showUnselectedImage(target: FlashBoard, sequence: number): RememberedImage | null;
    selectedImage(): string;
    restoreImage(image: FlashCapabilityArtifact, saved: RememberedImage): void;
    status(message: string, error?: boolean): void;
    translate(message: string): string;
  }
  interface ConnectedView {
    board: FlashBoard | null; page: FlashBoard | null; capabilities: FlashCapabilities | null; flow: Flow; sequence: number;
    task: Task | null; busy: boolean; preparing: boolean; uncertain: boolean; transferring: boolean;
    loaderSpeed: number | null; wired: boolean;
  }
  type Verification = 'none' | 'if-supported' | 'required';
  interface ConnectedOptions {
    byId(id: string): HTMLElement;
    view(): ConnectedView;
    picker(view: FlashTargetPickerView): void;
    targets: {targets: FlashBoard[]; manual: boolean; prefer(id: string): void; update(id: string, details: Partial<FlashBoard>): void};
    canBind?(): boolean;
    preparationPending(): boolean;
    capabilityReason(): string;
    ramStatus(): string;
    writeOptions: {verify: Verification; reset_after: boolean};
    savedImage(): RememberedImage | null;
    image: {artifactId: string; mode(): string; setArtifacts(items: FlashCapabilityArtifact[], preferred?: string): void;
      applyWrite(verify: Verification, resetAfter: boolean): void; setWriteModes(modes: string[], value: string): void};
    firmware: {choice: string; restoreLoader(source: string): void};
    setArtifacts(items: FlashCapabilityArtifact[]): void;
    showFirmware(selected?: string): void;
    prepareImage(artifact: FlashCapabilityArtifact): void;
    resumeDownload(board: FlashBoard, sequence: number): void;
    renderSystem(): void;
    renderPartitions(): void;
    renderStorages(): void;
    clearDestination(): void;
    replaceBoard(board: FlashBoard): number;
    stopPolling(): void;
    clearFastDisks(): void;
    clearPackage(): void;
    clearAttachmentEvidence(): void;
    restoreFastDisks(board: FlashBoard): void;
    paint(): void;
    status(message: string, error?: boolean): void;
  }

  const idOf = (target: FlashBoard) => target.target_id || target.id;
  const generationOf = (target: FlashBoard) => target.target_generation || target.generation;
  const active = (task: Task | null) => task?.state === 'queued' || task?.state === 'running';
  const errorText = (error: unknown) => error && typeof error === 'object' && 'message' in error
    ? String(error.message) : String(error);
  const errorStatus = (error: unknown) => error && typeof error === 'object' && 'status' in error ? error.status : undefined;
  const linkConflicts = (link?: FlashConsoleLink | null) => link?.state === 'mismatch' || link?.state === 'ambiguous';
  function connectionChanged(targetId: string, generation: string | undefined, id?: string, received?: string) {
    return !!(id && id !== targetId || generation && received && received !== generation);
  }
  // Older collectors kept the board serial but invalidated the BootROM inspection
  // when a storage task handed the USB connection over to its temporary loader.
  const pendingLoader = 'task prepared this loader; detect again after the task finishes';
  const verifyingLoader = 'verifying the prepared USB loader';
  const reasons: Record<string, string> = {
    [pendingLoader]: '临时加载器尚未核实。请等原任务结束后点击「重新检测 USB」。',
    [verifyingLoader]: '正在核对临时加载器的 USB 身份和刷机能力，请稍候。若原任务已结束，请点击「重新检测 USB」。',
    'target-unavailable': '无法打开 USB 下载连接。请检查数据线、驱动或其他刷机程序是否占用了设备。',
    'probe-protocol-failed': 'USB 数据传输失败，尚未读取芯片型号。请检查数据线和端口，重新进入下载模式后检测。',
    'download-capability-unavailable': '设备尚未提供下载能力，无法确认下载模式。请重新进入下载模式后检测。',
    'board-identity-reader-unavailable': '当前刷机组件无法读取板号。请更新工位的刷机组件后重新检测 USB。',
    'board-identity-read-required': '请点击「读取板载身份」后继续。',
    'connection-generation-unavailable': '无法确认当前 USB 连接，请重新检测。',
    'layout-discovery-unavailable': '当前下载环境没有提供可识别的存储布局。',
    'live-layout-invalid': '现场存储布局校验失败，不能生成写入计划。',
    'live-gpt-unavailable': '尚未读取到有效的现场 GPT，不能指定分区刷写。',
  };

  function createTargetEntry(options: Options) {
    const {translate, status} = options;
    const pendingProbes = new Map<string, Promise<FlashTargetProbe>>();
    const probeKey = (target: FlashBoard) => JSON.stringify([idOf(target), generationOf(target)]);

    function probe(target: FlashBoard) {
      const key = probeKey(target);
      const pending = pendingProbes.get(key);
      if (pending) return pending;
      const started = options.request<FlashTargetProbe>('/api/flash-target', options.scope(target))
        .finally(() => pendingProbes.delete(key));
      pendingProbes.set(key, started);
      return started;
    }

    async function waitForProbe(target: FlashBoard) {
      // The original selection reports probe errors. History still verifies the live attachment.
      try { await pendingProbes.get(probeKey(target)); } catch (_) {}
    }

    function capabilityReason(capabilities: FlashCapabilities | null) {
      const reason = capabilities?.reason;
      const message = translate(reason ? reasons[reason] || reason : '此设备尚未配置刷机执行器。');
      return (reason === 'probe-protocol-failed' || reason === 'target-unavailable') && capabilities?.diagnostic
        ? message + ' (' + capabilities.diagnostic + ')' : message;
    }

    // A unique UART echo verifies the connection. Only pairing problems need a separate notice.
    function linkStatus(link?: FlashConsoleLink | null) {
      const name = (serial?: string, label?: string) => (label ? label + ' · ' : '') + 'SN ' + serial;
      if (link?.state === 'mismatch') {
        status(translate('该 USB 口对应的串口记录为') + ' ' + name(link.serial, link.serial_label) + '，'
          + translate('USB 读到') + ' ' + name(link.usb_serial, link.usb_label) + '。'
          + translate('若已换板，请在对应串口点「换板」，再重新检测 USB。'), true);
      } else if (link?.state === 'ambiguous') {
        status(translate('USB 配对暗号同时出现在多个串口上，未自动关联；请检查串口接线。'), true);
      } else if (link?.state === 'bind-failed') {
        status(translate('已找到对应串口，但未能自动绑定：') + (link.reason || ''), true);
      }
    }

    async function select(target?: FlashBoard, fresh = false, probed?: FlashTargetProbe | null,
                          manualPage?: FlashBoard | null, automatic = false, stillBound?: () => boolean) {
      const view = options.view(), targetId = target && idOf(target), generation = target && generationOf(target);
      if (!target || !targetId || view.busy || view.transferring || active(view.task)) return;
      const selected: FlashBoard = {target_id:targetId, target_generation:generation, discoveryGeneration:generation,
        serial:target.serial || '', serialIdentity:view.page && view.page.serial, label:target.label, present:target.present,
        product:target.product, usb:target.usb, chip:target.chip, mode:target.mode, device:target.device,
        usb_location:target.usb_location, console_link:target.console_link, usb_link_speed:target.usb_link_speed,
        stream_flash_extended:target.stream_flash_extended, stream_nor_supported:target.stream_nor_supported,
        eeprom_identity_supported:target.eeprom_identity_supported,
        eeprom_identity_write_supported:target.eeprom_identity_write_supported};
      const sequence = options.begin(selected);
      const current = () => options.current(selected, sequence);
      const history = async () => await options.loadHistory(selected, sequence, null, fresh) || automatic && !options.view().open;
      // A genuine unsupported result is also an inspection. Only a pending
      // loader needs a fresh probe after checking the original task.
      const recheck = target.mode === 'loader' && target.supported === false
        && (target.reason === pendingLoader || target.reason === verifyingLoader);
      const alreadyInspected = !!generation && !!selected.serial && typeof target.supported === 'boolean'
        && !linkConflicts(target.console_link) && (!view.page || view.page.serial === selected.serial);
      try {
        // A running task owns the USB endpoint; avoid a competing capability probe after refresh.
        if (await history() || !current() || stillBound && !stillBound()) return;
        if (selected.present === false) { status('设备未连接，原任务待处理'); return; }
        if (recheck && !probed) {
          if (!options.view().open) return;
          if (!alreadyInspected) { status('USB 设备身份已变化，请检查当前开发板的接线。', true); return; }
          status('正在重新核对临时加载器的 USB 身份和刷机能力…');
        }
        const result = probed || (alreadyInspected && !recheck ? {
          target, capabilities:await options.request<FlashCapabilities>('/api/flash-capabilities?' + query(selected).slice(1))
        } : await probe(selected));
        if (!current()) return;
        const resolved = result.target || target, resolvedGeneration = generationOf(resolved);
        const capabilities = result.capabilities || result;
        // Older releases may return only capabilities, with no separate target snapshot.
        if (connectionChanged(targetId, generation, idOf(resolved), resolvedGeneration)
            || connectionChanged(targetId, generation, capabilities.target_id, capabilities.target_generation)) {
          options.restorePage(options.view().page, manualPage);
          status('USB 刷机连接已变化，请重新检测设备。', true);
          return;
        }
        const page = options.view().page, serial = options.linkedSerial(resolved);
        const canReadIdentity = !serial && !linkConflicts(resolved.console_link) && capabilities.reason === 'board-identity-read-required';
        if (recheck && (resolved.serial !== selected.serial || serial !== selected.serial || resolved.present === false
            || capabilities.board_serial && capabilities.board_serial !== serial || capabilities.serial && capabilities.serial !== serial)
            || page && serial !== page.serial && !canReadIdentity || manualPage && (linkConflicts(resolved.console_link)
            || serial && manualPage.serial && serial !== manualPage.serial)) {
          options.restorePage(page, manualPage);
          status('USB 设备身份已变化，请检查当前开发板的接线。', true);
          return;
        }
        selected.serial = resolved.serial || '';
        selected.serialIdentity = page?.serial || manualPage?.serial;
        selected.target_generation = resolvedGeneration || selected.target_generation;
        selected.label = resolved.label || selected.label;
        options.showCapabilities(capabilities);
        Object.assign(selected, {chip:capabilities.chip || resolved.chip, mode:resolved.mode, product:resolved.product || selected.product,
          console_link:resolved.console_link, usb_location:resolved.usb_location, usb:resolved.usb, device:resolved.device,
          usb_link_speed:resolved.usb_link_speed});
        options.showAttachment(selected);
        linkStatus(resolved.console_link);
      } catch (error) {
        if (stillBound && !stillBound()) return;
        if (current() && errorStatus(error) === 423) {
          try { if (await history()) return; } catch (_) { /* Preserve the original endpoint error. */ }
        }
        if (current()) {
          const page = options.view().page || manualPage;
          const hint = pairingHint(errorText(error));
          if (page?.serial && errorStatus(error) === 409
              && (alreadyInspected || errorText(error) === 'USB probe did not verify the selected board serial')) {
            // A returned BootROM attachment may still carry the registry's previous serial.
            options.rejectIdentity(selected, page);
            options.restorePage(page, manualPage);
            status(hint || 'USB 尚未核实为当前开发板，请重新准备设备。', !!hint);
          } else if (hint) {
            // Image preparation and EEPROM reads may finish independently.
            // Neither confirms the console link for this USB attachment.
            selected.pairingIssue = {generation, hint};
            status(options.view().flow === 'normal' ? '' : hint, true);
          } else status(errorText(error));
        }
      } finally {
        if (current()) {
          // The tentative USB selection belongs to this exact workspace.
          // A restored running task owns its target and must remain visible.
          if (stillBound && !stillBound() && !options.view().task) options.clearManualChoice();
          options.release();
        }
      }
    }

    function choose(target?: FlashBoard) {
      const v = options.view();
      if (v.page) {
        if (!target || !options.manualAllowed() || !options.eligible(target, v.page) || v.busy || v.preparing || v.uncertain) return;
        options.detachManualPage();
      }
      options.beginManualChoice();
      if (target) void select(target, true, null, v.page);
      else if (!v.busy && !active(v.task)) options.clearManualChoice();
    }

    async function loadOpened(target: FlashBoard, sequence: number, existing?: Task | null, detect = false) {
      const current = () => options.current(target, sequence);
      if (target.target_id && existing) { await options.loadHistory(target, sequence, existing); return; }
      if (!target.key && !target.serial && !target.target_id && !detect) {
        const saved = options.showUnselectedImage(target, sequence);
        if (!saved) return;
        try {
          const library = await options.request<{artifacts: FlashCapabilityArtifact[]}>('/api/image-library');
          if (!current() || options.view().transferring || options.selectedImage()) return;
          const image = library.artifacts.find(item => item.id === saved.id);
          if (image) {
            image.firmware = library.artifacts.find(item => item.id === saved.firmware);
            options.restoreImage(image, saved);
          }
        } catch (error) { if (current() && !options.selectedImage()) status(errorText(error), true); }
        return;
      }
      if (!target.serial || target.target_id) {
        options.paint();
        if (target.target_id) await select(target);
        else await options.discover();
        return;
      }
      try {
        const result = await options.request<FlashTargetProbe>('/api/flash-capabilities?key=' + encodeURIComponent(String(target.key)));
        const page = options.view().page;
        if (!current() || !page) return;
        const capabilities = result.capabilities || result;
        page.controlled_download_supported = capabilities.controlled_download_supported === true && capabilities.board_serial === page.serial;
        page.stream_flash_extended = capabilities.stream_flash_extended === true;
        page.stream_nor_supported = capabilities.stream_nor_supported;
        page.eeprom_identity_supported = capabilities.eeprom_identity_supported === true;
        options.showCapabilities(capabilities);
        await options.loadHistory(target, sequence, existing);
        if (!current() || options.view().task) return;
        if (capabilities.supported === false || options.view().flow !== 'normal') await options.discover();
        else if (page.connection_id) {
          const wiring = await options.readWiring(page).catch(() => null);
          if (current() && !options.hasTarget()) options.showWiring(wiring);
        }
      } catch (error) { if (current()) status(errorText(error)); }
    }

    return {select, choose, loadOpened, capabilityReason, probe, waitForProbe};
  }

  function createConnectedTarget(options: ConnectedOptions) {
    const {image, firmware, targets, status} = options;

    function hasAttachment(view = options.view()) {
      return !!view.board?.target_id && view.board.present !== false && !!view.capabilities;
    }

    function renderTarget() {
      const view = options.view();
      const {board, page, capabilities, loaderSpeed, busy, preparing, uncertain, task} = view;
      const pending = busy || preparing || uncertain;
      options.picker({board, pageBoard:page, discovered:targets.targets, manual:targets.manual,
        linked:hasAttachment(view), chip:capabilities?.chip, loaderSpeed, ram:view.flow === 'ram', busy, preparing,
        locked:pending || active(task) || view.transferring,
        // A failed probe or preview can leave a selected USB target with a stale generation.
        canDiscover:(!page && (!board?.target_id || !task) || !!board?.target_id && capabilities?.supported === false)
          && !uncertain && !options.preparationPending(),
        offerBinding:!!page?.connection_id && !view.wired && !!options.canBind?.(), bindLocked:pending || !!task});
    }

    function showAttachment(board: FlashBoard) {
      if (board.target_id) targets.update(board.target_id, {chip:board.chip, mode:board.mode, usb_link_speed:board.usb_link_speed});
      renderTarget();
      options.restoreFastDisks(board);
    }

    function renderCapabilities(capabilities: FlashCapabilities) {
      const {board, sequence, flow} = options.view(), {verify, reset_after} = options.writeOptions;
      const {chip} = capabilities;
      if (board && chip && /^(k1|k3)$/i.test(chip)) board.chip = chip;
      options.renderSystem();
      // A removable inventory refresh keeps the current card selection.
      if (!board?.card) image.applyWrite(verify, capabilities.reset_after_supported === true && reset_after);
      const saved = options.savedImage(), artifacts = (capabilities.artifacts || []).slice();
      options.setArtifacts(artifacts);
      image.setArtifacts(artifacts, saved?.id);
      options.showFirmware(saved && saved.id === image.artifactId ? saved.firmware : '');
      const retained = artifacts.find(item => item.id === image.artifactId);
      const companion = artifacts.find(item => item.id === firmware.choice);
      if (companion && !sameFlashImage(retained, companion)) options.prepareImage(companion);
      if (board) options.resumeDownload(board, sequence);
      options.renderPartitions();
      options.renderStorages();
      const pending = options.preparationPending();
      const modes = capabilities.modes || (pending ? ['partitions'] : ['full', 'partitions']);
      const initialMode = modes.includes('full') ? 'full' : modes[0] || 'full';
      image.setWriteModes(modes, !board?.card && saved?.mode && modes.includes(saved.mode) ? saved.mode : initialMode);
      if (saved && image.artifactId === saved.id) firmware.restoreLoader(saved.loader_source || '');
      if (retained) options.prepareImage(retained);
      (options.byId('fl-storage-details') as HTMLDetailsElement).open = image.mode() === 'partitions';
      const unsupported = capabilities.supported === false && !pending;
      if (unsupported) status(options.capabilityReason(),
        capabilities.reason !== verifyingLoader && capabilities.reason !== 'board-identity-read-required');
      else if (flow === 'ram') status(options.ramStatus());
      else if (flow === 'fast') {
        if (chip === 'k1' && capabilities.storage_inventory_supported && capabilities.preparable)
          (options.byId('fl-fast-disk-tools') as HTMLDetailsElement).open = !!capabilities.k1_disk_write || !capabilities.stream_prepare_only;
        status(streamTargetHint(capabilities));
      }
      else if (capabilities.nor_workspace_supported) status('');
      else if (pending) status('已检测到 BootROM；上传刷机包后可准备临时环境并读取布局，此阶段不写存储。');
      else if (capabilities.reason === 'live-gpt-unavailable' && modes.includes('full')) status('可选择整包刷写，由镜像重建 GPT。');
      else status('');
      options.paint();
    }

    function beginSelection(board: FlashBoard) {
      targets.prefer(board.target_id || '');
      options.clearDestination();
      const sequence = options.replaceBoard(board);
      options.stopPolling();
      if (options.view().flow === 'fast') options.clearFastDisks();
      options.clearPackage();
      options.clearAttachmentEvidence();
      options.paint();
      status('正在读取下载设备身份和刷机能力…');
      return sequence;
    }

    return {hasAttachment, renderTarget, showAttachment, renderCapabilities, beginSelection};
  }

  return {createTargetEntry, createConnectedTarget};
})(window);
