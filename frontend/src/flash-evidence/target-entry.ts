/* Select a particular USB attachment, or restore the original task before probing it. */
(function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'ram' | 'fast';
  interface ConsoleLink {
    state?: string; serial?: string; serial_label?: string; usb_serial?: string; usb_label?: string; reason?: string;
  }
  interface Target {
    id?: string; target_id?: string; target_generation?: string; generation?: string;
    discoveryGeneration?: string; serialIdentity?: string | null;
    key?: string; connection_id?: string; serial?: string; label?: string; product?: string; present?: boolean; chip?: string; mode?: string;
    usb?: {port_path?: number[]}; device?: {port_path?: number[]}; usb_location?: string | number; usb_link_speed?: number;
    console_link?: ConsoleLink;
    stream_flash_extended?: boolean; eeprom_identity_supported?: boolean; eeprom_identity_write_supported?: boolean;
    controlled_download_supported?: boolean;
  }
  interface Capabilities {
    target_id?: string; target_generation?: string;
    chip?: string; supported?: boolean; reason?: string; diagnostic?: string; controlled_download_supported?: boolean;
    board_serial?: string; stream_flash_extended?: boolean; eeprom_identity_supported?: boolean;
  }
  interface Probe extends Capabilities {target?: Target; capabilities?: Capabilities}
  interface Task {id: string; state: string}
  interface Artifact {id: string; firmware?: Artifact}
  interface RememberedImage {id: string; firmware?: string; mode?: string}
  interface View {
    page: Target | null; flow: Flow; task: Task | null; busy: boolean; preparing: boolean; uncertain: boolean;
    transferring: boolean; open: boolean;
  }
  interface Options {
    request<T extends object>(path: string, payload?: object): Promise<T>;
    scope(target: Target): object;
    view(): View;
    current(target: Target, sequence: number): boolean;
    loadHistory(target: Target, sequence: number, existing?: Task | null, fresh?: boolean): Promise<boolean>;
    begin(target: Target): number;
    release(): void;
    restorePage(page: Target | null, original?: Target | null): void;
    detachManualPage(): void;
    beginManualChoice(): void;
    clearManualChoice(): void;
    manualAllowed(): boolean;
    eligible(target: Target, board: Target | null): boolean;
    linkedSerial(target: Target): string;
    showCapabilities(capabilities: Capabilities): void;
    showAttachment(target: Target): void;
    discover(): Promise<unknown>;
    paint(): void;
    readWiring(page: Target): Promise<object | null>;
    showWiring(wiring: object | null): void;
    hasTarget(): boolean;
    showUnselectedImage(target: Target, sequence: number): RememberedImage | null;
    selectedImage(): string;
    restoreImage(image: Artifact, saved: RememberedImage): void;
    status(message: string, error?: boolean): void;
    translate(message: string): string;
  }

  const idOf = (target: Target) => target.target_id || target.id;
  const generationOf = (target: Target) => target.target_generation || target.generation;
  const active = (task: Task | null) => task?.state === 'queued' || task?.state === 'running';
  const errorText = (error: unknown) => error && typeof error === 'object' && 'message' in error
    ? String(error.message) : String(error);
  const errorStatus = (error: unknown) => error && typeof error === 'object' && 'status' in error ? error.status : undefined;
  const linkConflicts = (link?: ConsoleLink) => link?.state === 'mismatch' || link?.state === 'ambiguous';
  function connectionChanged(targetId: string, generation: string | undefined, id?: string, received?: string) {
    return !!(id && id !== targetId || generation && received && received !== generation);
  }
  const reasons: Record<string, string> = {
    'target-unavailable': '无法打开 USB 下载连接。请检查数据线、驱动或其他刷机程序是否占用了设备。',
    'probe-protocol-failed': 'USB 数据传输失败，尚未读取芯片型号。请检查数据线和端口，重新进入下载模式后检测。',
    'download-capability-unavailable': '设备尚未提供下载能力，无法确认下载模式。请重新进入下载模式后检测。',
    'connection-generation-unavailable': '无法确认当前 USB 连接，请重新检测。',
    'layout-discovery-unavailable': '当前下载环境没有提供可识别的存储布局。',
    'live-layout-invalid': '现场存储布局校验失败，不能生成写入计划。',
    'live-gpt-unavailable': '尚未读取到有效的现场 GPT，不能指定分区刷写。',
  };

  function createTargetEntry(options: Options) {
    const {translate, status} = options;

    function capabilityReason(capabilities: Capabilities | null) {
      const reason = capabilities?.reason;
      const message = translate(reason ? reasons[reason] || reason : '此设备尚未配置刷机执行器。');
      return (reason === 'probe-protocol-failed' || reason === 'target-unavailable') && capabilities?.diagnostic
        ? message + ' (' + capabilities.diagnostic + ')' : message;
    }

    // A unique UART echo verifies the connection. Only pairing problems need a separate notice.
    function linkStatus(link?: ConsoleLink) {
      const name = (serial?: string, label?: string) => (label ? label + ' · ' : '') + 'SN ' + serial;
      if (link?.state === 'mismatch') {
        status(translate('该 USB 口对应的串口记录为') + ' ' + name(link.serial, link.serial_label) + '，'
          + translate('USB 读到') + ' ' + name(link.usb_serial, link.usb_label) + '。'
          + translate('若已换板，请在该串口设备上点“准备换板”后重新检测。'), true);
      } else if (link?.state === 'ambiguous') {
        status(translate('USB 配对暗号同时出现在多个串口上，未自动关联；请检查串口接线。'), true);
      } else if (link?.state === 'bind-failed') {
        status(translate('已找到对应串口，但未能自动绑定：') + (link.reason || ''), true);
      }
    }

    async function select(target?: Target, fresh = false, probed?: Probe | null, manualPage?: Target | null, automatic = false) {
      const view = options.view(), targetId = target && idOf(target), generation = target && generationOf(target);
      if (!target || !targetId || view.busy || view.transferring || active(view.task)) return;
      const selected: Target = {target_id:targetId, target_generation:generation, discoveryGeneration:generation,
        serial:target.serial || '', serialIdentity:view.page && view.page.serial, label:target.label, present:target.present,
        product:target.product, usb:target.usb, chip:target.chip, mode:target.mode, device:target.device,
        usb_location:target.usb_location, console_link:target.console_link, usb_link_speed:target.usb_link_speed,
        stream_flash_extended:target.stream_flash_extended, eeprom_identity_supported:target.eeprom_identity_supported,
        eeprom_identity_write_supported:target.eeprom_identity_write_supported};
      const sequence = options.begin(selected);
      const current = () => options.current(selected, sequence);
      const history = async () => await options.loadHistory(selected, sequence, null, fresh) || automatic && !options.view().open;
      try {
        // A running task owns the USB endpoint; avoid a competing capability probe after refresh.
        if (await history() || !current()) return;
        if (selected.present === false) { status('设备未连接，原任务待处理'); return; }
        const result = probed || await options.request<Probe>('/api/flash-target', options.scope(selected));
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
        if (page && serial !== page.serial || manualPage && (linkConflicts(resolved.console_link)
            || serial && manualPage.serial && serial !== manualPage.serial)) {
          options.restorePage(page, manualPage);
          status('USB 设备身份已变化，请检查当前开发板的接线。', true);
          return;
        }
        selected.serial = resolved.serial || '';
        selected.target_generation = resolvedGeneration || selected.target_generation;
        selected.label = resolved.label || selected.label;
        options.showCapabilities(capabilities);
        Object.assign(selected, {chip:capabilities.chip || resolved.chip, mode:resolved.mode, product:resolved.product || selected.product,
          console_link:resolved.console_link, usb_location:resolved.usb_location, usb:resolved.usb, device:resolved.device,
          usb_link_speed:resolved.usb_link_speed});
        options.showAttachment(selected);
        linkStatus(resolved.console_link);
      } catch (error) {
        if (current() && errorStatus(error) === 423) {
          try { if (await history()) return; } catch (_) { /* Preserve the original endpoint error. */ }
        }
        if (current()) status(errorText(error));
      } finally {
        if (current()) options.release();
      }
    }

    function choose(target?: Target) {
      const v = options.view();
      if (v.page) {
        if (!target || !options.manualAllowed() || !options.eligible(target, v.page) || v.busy || v.preparing || v.uncertain) return;
        options.detachManualPage();
      }
      options.beginManualChoice();
      if (target) void select(target, true, null, v.page);
      else if (!v.busy && !active(v.task)) options.clearManualChoice();
    }

    async function loadOpened(target: Target, sequence: number, existing?: Task | null, detect = false) {
      const current = () => options.current(target, sequence);
      if (target.target_id && existing) { await options.loadHistory(target, sequence, existing); return; }
      if (!target.key && !target.serial && !target.target_id && !detect) {
        const saved = options.showUnselectedImage(target, sequence);
        if (!saved) return;
        try {
          const library = await options.request<{artifacts: Artifact[]}>('/api/image-library');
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
        const result = await options.request<Probe>('/api/flash-capabilities?key=' + encodeURIComponent(String(target.key)));
        const page = options.view().page;
        if (!current() || !page) return;
        const capabilities = result.capabilities || result;
        page.controlled_download_supported = capabilities.controlled_download_supported === true && capabilities.board_serial === page.serial;
        page.stream_flash_extended = capabilities.stream_flash_extended === true;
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

    return {select, choose, loadOpened, capabilityReason};
  }

  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {createTargetEntry});
})(window);
