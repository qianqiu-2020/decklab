import type {FlashWorkspaceView} from './workspace';

interface DiscoveryError extends Error {
  status?: number;
  result?: {targets?: FlashBoard[]; devices?: FlashBoard[]; reason?: string; available?: boolean;
    recovery_required?: boolean; task_id?: string};
}
export type FlashProbeResults = Map<string, FlashTargetProbe | {error: DiscoveryError}>;

/* Target identity, USB attachment and selection shared by all flash workspace modes. */
export interface FlashStorageView {
  flow: FlashWorkspaceView['flow']; devicePage: boolean; targetPresent: boolean; canResolve: boolean; enterDownload: boolean;
  preparing: boolean; targetMissing: boolean; probeReason?: string; preparable: boolean;
  partitionSetup: boolean; readPartitions: boolean; inventorySupported: boolean; preferBackup: boolean;
  k1: boolean; k1List: boolean; norUnavailable: boolean;
  normal: {available: boolean; prepareLocked: boolean; readLocked: boolean; reading: boolean; readout: boolean;
    listOnly: boolean; versions: boolean};
  fast: {system: boolean; locked: boolean; ready: boolean; manualSupported: boolean; manualOpen: boolean; readout: boolean};
}

export const {mountTargets, mountStorageControls, createTargetDiscovery} = (function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;

  type View = FlashTargetPickerView;
  interface Options {
    byId: (id: string) => HTMLElement;
    select(target?: FlashBoard): void; discover(): void; bind(): void;
  }
  const speeds: Record<number, string> = {1:'USB Low Speed · 1.5 Mb/s', 2:'USB Full Speed · 12 Mb/s',
    3:'USB 2.0 · 480 Mb/s', 4:'USB 3.0 · 5 Gb/s', 5:'USB 3.x · 10 Gb/s', 6:'USB 3.x · 20 Gb/s'};
  const speedLabel = (speed?: number | null) => speed == null ? undefined : speeds[speed];
  const idOf = (target: FlashBoard) => target.target_id || target.id;
  const chipLabel = (chip?: string) => chip && /^(k1|k3)$/i.test(chip) ? chip.toUpperCase() : '';
  function portOf(target?: FlashBoard | null) {
    const ports = target?.usb?.port_path || target?.device?.port_path;
    return Array.isArray(ports) && ports.length ? ports.join('.') : String(target?.usb_location || '').replace(/^USB\s*(?=\d)/i, '');
  }
  function portLabel(target?: FlashBoard | null) {
    const port = portOf(target);
    return port ? tr('USB 端口') + ' ' + port : '';
  }
  function targetName(target: FlashBoard, forPicker = false) {
    const link = target.console_link;
    const serial = target.serial ? 'SN ' + target.serial : link?.state === 'linked' && link.serial
      ? 'SN ' + link.serial + ' · ' + tr('串口已配对') : tr('序列号待识别');
    const port = portLabel(target), label = target.label || target.product;
    const caption = forPicker && port && (label === 'USB ' + portOf(target) || label === port) ? '' : label;
    // The collapsed picker on phones clips the end of an option. Show the
    // physical port first, even when two boards have identical product names.
    return [forPicker && port || label || tr('下载模式设备'), chipLabel(target.chip), serial,
      target.mode === 'unknown' ? tr('模式待确认') : target.mode, forPicker && port ? caption : port,
      forPicker && target.present !== false && speedLabel(target.usb_link_speed),
      target.present === false && tr('设备未连接，原任务待处理')].filter(Boolean).join(' · ');
  }
  function linkedSerial(target: FlashBoard) {
    const link = target.console_link;
    if (link?.state === 'mismatch' || link?.state === 'ambiguous') return '';
    return target.serial || (link?.state === 'linked' ? link.serial || '' : '');
  }
  function eligible(target: FlashBoard, page: FlashBoard | null) {
    const serial = linkedSerial(target), state = target.console_link?.state;
    return target.present !== false && state !== 'mismatch' && state !== 'ambiguous'
      && (!serial || !page?.serial || serial === page.serial);
  }
  // Enumeration order is unstable. Port, link speed and mode can change without replacing the attachment.
  function inventoryKey(targets: FlashBoard[]) {
    return JSON.stringify(targets.map(t => JSON.stringify([idOf(t), t.target_generation || t.generation,
      t.present !== false, linkedSerial(t), t.console_link?.state, t.serial, t.chip, t.mode,
      t.label || t.product, portOf(t), t.usb_link_speed, t.last_verified_serial, t.usb_companion_path])).sort());
  }
  interface DiscoveryView {board: FlashBoard | null; page: FlashBoard | null; sequence: number; epoch: number}
  interface TargetInventory {targets: FlashBoard[]; reason?: string; available?: boolean}
  interface DiscoveryOptions {
    request<T extends object>(url: string, payload?: object): Promise<T>;
    probe(target: FlashBoard): Promise<FlashTargetProbe>;
    view(): DiscoveryView;
    current(board: FlashBoard | null, sequence: number): boolean;
    canRefresh(): boolean;
    canDiscover(): boolean;
    isOpen(): boolean;
    canBind(): boolean;
    hasTarget(): boolean;
    reset(keepWiring: boolean): void;
    setBusy(busy: boolean): void;
    setWiring(wiring: object | null): void;
    readWiring(target: FlashBoard): Promise<object | null>;
    verifyIdentity(target: FlashBoard, serial: string, current: () => boolean): Promise<FlashTargetProbe | null>;
    select(target: FlashBoard, fresh: boolean, probe?: FlashTargetProbe, manual?: null, automatic?: boolean): Promise<void>;
    draw(): void;
    controls(): void;
    status(message: string, error?: boolean): void;
  }
  const generationOf = (target: FlashBoard) => target.target_generation || target.generation;
  const attachmentKey = (target: FlashBoard) => JSON.stringify([idOf(target), generationOf(target)]);

  function createTargetDiscovery(options: DiscoveryOptions) {
    let targets: FlashBoard[] = [], preferred = '', reason = '', manual = false;
    let refresh: {view: DiscoveryView} | null = null;
    let rejected: {serial: string | undefined; id: string | undefined; generation: string | undefined} | null = null;
    const attemptedIdentity = new WeakMap<FlashBoard, Map<string, string>>();
    const verifiedPorts = new WeakMap<FlashBoard, string[]>();
    const automaticProbes = new WeakMap<FlashBoard, FlashProbeResults>();

    function rememberVerifiedPort(target: FlashBoard) {
      const page = options.view().page;
      const port = portOf(target);
      if (!page?.serial || target.serial !== page.serial || linkedSerial(target) !== page.serial || !port) return;
      // Keep both paths when the same board has answered on both USB buses.
      // A port match is only a hint for choosing what to inspect.
      const ports = (verifiedPorts.get(page) || []).filter(previous => previous !== port);
      verifiedPorts.set(page, [...ports.slice(-1), port]);
    }

    function probesFor(page: FlashBoard, entries: FlashBoard[]) {
      let probes = automaticProbes.get(page);
      if (!probes) automaticProbes.set(page, probes = new Map());
      const observed = new Set(entries.map(attachmentKey));
      for (const attachment of probes.keys()) if (!observed.has(attachment)) probes.delete(attachment);
      return probes;
    }

    function rejectIdentity(target: FlashBoard, board: FlashBoard) {
      rejected = {serial:board.serial, id:idOf(target), generation:generationOf(target)};
    }

    function rejectedFor(target: FlashBoard, page: FlashBoard) {
      return !!rejected && rejected.serial === page.serial && rejected.id === idOf(target) && rejected.generation === generationOf(target);
    }

    function resetHints() { manual = false; reason = ''; }

    function current(view: DiscoveryView) {
      return options.isOpen() && options.current(view.board, view.sequence) && options.view().epoch === view.epoch;
    }

    function manualMessage(preserveBootROM = false) {
      const page = options.view().page;
      if (reason) return reason;
      const attached = targets.filter(target => target.present !== false);
      if (preserveBootROM && page?.serial && attached.some(target => target.mode === 'bootrom' && eligible(target, page)))
        return '请绑定控制槽位，或从工位刷机入口按实际接线选择 BootROM 设备。';
      if (page && attached.some(target => rejectedFor(target, page)))
        return 'USB 尚未核实为当前开发板，请重新准备设备。';
      if (manual && page?.serial && options.canBind()) {
        const pending = attached.filter(target => !linkedSerial(target) && eligible(target, page));
        if (pending.length === 1 && pending[0].mode === 'bootrom' && pending[0].eeprom_identity_supported
            && (!pending[0].last_verified_serial || pending[0].last_verified_serial === page.serial))
          return '检测到一个启动下载设备，准备设备时会自动核对板载序列号。';
      }
      if (!manual && attached.length)
        return '已检测到下载设备，但与当前板卡身份不匹配。请核对串口和刷机线。';
      if (manual) return 'USB 下载设备已出现。请选择本次要刷写的 USB 设备。';
      return page?.connection_id && options.canBind()
        ? '尚未连接下载设备。绑定控制槽位后可在这里进入下载模式，也可以手动进入，页面会自动识别。'
        : '尚未连接下载设备。请手动进入下载模式，页面会自动识别。';
    }

    async function enumerate(): Promise<TargetInventory> {
      let result: Partial<TargetInventory> & {devices?: FlashBoard[]};
      try { result = await options.request('/api/flash-discover'); }
      catch (caught) {
        const reported = (caught as DiscoveryError).result;
        if (!Array.isArray(reported?.targets) || !reported.targets.length) throw caught;
        result = reported;
      }
      const entries = result.targets || result.devices || [];
      if (!Array.isArray(entries)) throw new Error('下载设备列表格式无效。');
      return {targets:entries, reason:result.reason, available:result.available !== false};
    }

    async function findBoard(entries: FlashBoard[], context: FlashBoard, attempted: FlashProbeResults, stillWaiting: () => boolean,
                             {prepare = false, allowIdentityRead = true, preserveBootROM = false} = {}) {
      if (!stillWaiting()) return null;
      // Keep the inventory snapshot intact so the next scan can notice a
      // board identified during this scan and reconsider the remaining ports.
      const candidates = entries.filter(target => target.present !== false).map(target => ({...target}));
      function conflicts(target: FlashBoard) {
        const link = target.console_link;
        return (link?.state === 'mismatch' || link?.state === 'ambiguous')
          && [target.serial, link.serial, link.usb_serial].includes(context.serial);
      }
      const identityConflict = () => new Error(tr('USB 与串口身份冲突，请核对当前开发板接线。'));
      if (candidates.some(conflicts)) throw identityConflict();
      const matched = candidates.filter(target => !rejectedFor(target, context) && linkedSerial(target) === context.serial);
      if (matched.length === 1) return {target:matched[0], probe:undefined};
      if (matched.length > 1) throw new Error(tr('同一序列号对应多个 USB 设备，请检查接线。'));

      // A known socket only decides which connection to inspect first.
      const wiring = context.usb_wiring?.flash;
      const savedPort = wiring?.state === 'verified' || wiring?.state === 'last_verified'
        ? wiring.path?.replace('-', '.') : '';
      const workspacePorts = verifiedPorts.get(context);
      const atPort = (target: FlashBoard, port?: string) =>
        !!port && (portOf(target) === port || target.usb_companion_path?.join('.') === port);
      const portPriority = (target: FlashBoard) => {
        if (target.last_verified_serial && target.last_verified_serial !== context.serial) return 0;
        if (workspacePorts?.some(port => atPort(target, port))) return 2;
        return target.last_verified_serial || atPort(target, savedPort) ? 1 : 0;
      };
      const unverified = candidates.filter(target => eligible(target, context)
        && (!linkedSerial(target) || rejectedFor(target, context)));
      const remaining = new Set(unverified);
      const canIdentify = (target: FlashBoard) => {
        const pending = [...remaining];
        const bestPriority = Math.max(0, ...pending.map(portPriority));
        const known = pending.filter(candidate => bestPriority > 0 && portPriority(candidate) === bestPriority);
        if (known.length) return known.length === 1 && known[0] === target;
        if (remaining.size !== 1 || !remaining.has(target)) return false;
        // A loader can prove its own identity even if the cable was moved.
        // Preparing BootROM changes its stage, so keep that action explicit.
        return target.mode === 'loader' || prepare && !target.last_verified_serial;
      };
      const canReadIdentity = (target: FlashBoard) => allowIdentityRead && !!context.serial && options.canBind()
        && target.eeprom_identity_supported && (target.mode === 'loader'
          || (prepare && target.mode === 'bootrom' && !preserveBootROM));
      candidates.sort((left, right) => portPriority(right) - portPriority(left));

      // BootROM may have no serial in its USB descriptor. Identity must come
      // from a probe of this exact attachment, never from the number of devices.
      let probeFailure: DiscoveryError | undefined;
      const identityCandidates: FlashBoard[] = [];
      for (const candidate of candidates) {
        if (!stillWaiting() || options.view().page !== context) return null;
        if (!unverified.includes(candidate)) continue;
        const id = idOf(candidate), generation = generationOf(candidate);
        if (!id || !generation) continue;
        if (rejectedFor(candidate, context)) {
          // The normal capability probe already failed for this attachment.
          // An explicit Prepare may verify it in place, if the wiring points here.
          if (!prepare) continue;
        } else {
          const attachment = attachmentKey(candidate);
          let probe = attempted.get(attachment);
          if (probe && 'error' in probe) {
            const error = probe.error;
            if (error.result?.recovery_required || error.result?.task_id) throw error;
            if (!prepare) continue;
            // A prior lock rejection issued no probe. An explicit Prepare can
            // check that attachment again before considering a board reset.
            if (error.status !== 423 && error.status !== 429) {
              probeFailure ??= error;
              continue;
            }
            probe = undefined;
          }
          if (!probe) {
            try {
              probe = await options.probe({target_id:id, target_generation:generation});
            } catch (caught) {
              const error = caught as DiscoveryError;
              attempted.set(attachment, {error});
              if (!stillWaiting()) return null;
              const result = error.result;
              if (result?.recovery_required || result?.task_id) throw error;
              if (prepare) probeFailure ??= error;
              continue;
            }
            if (probe.target && (idOf(probe.target) !== id || generationOf(probe.target) !== generation))
              throw new Error(tr('原 USB 刷机连接已变化，请重新检测设备并提交刷机。'));
            attempted.set(attachment, probe);
          }
          if (!stillWaiting() || options.view().page !== context) return null;
          if (!probe?.target) continue;
          if (conflicts(probe.target)) throw identityConflict();
          if (linkedSerial(probe.target) === context.serial) return {target:probe.target, probe};
          Object.assign(candidate, probe.target);
          if (linkedSerial(candidate)) {
            remaining.delete(candidate);
            continue;
          }
          if (probe.capabilities?.reason !== 'board-identity-read-required') continue;
        }
        if (canReadIdentity(candidate)) {
          identityCandidates.push(candidate);
          if (canIdentify(candidate)) break;
        }
      }
      // Classify other attachments in the same scan before falling back to the
      // only device still awaiting identity. Do not wait for another poll.
      for (const candidate of identityCandidates) {
        if (!stillWaiting() || options.view().page !== context) return null;
        if (!canIdentify(candidate) || !context.serial) continue;
        const id = idOf(candidate), generation = generationOf(candidate);
        if (!id || !generation) continue;
        let tried = attemptedIdentity.get(context);
        if (!tried) { tried = new Map(); attemptedIdentity.set(context, tried); }
        // A failed read must not repeat on each poll, but a reconnect at the
        // same port supplies a new attachment to verify.
        if (tried.get(id) === generation) continue;
        tried.set(id, generation);
        options.status('正在自动核对板载序列号…');
        const verified = await options.verifyIdentity(candidate, context.serial,
          () => stillWaiting() && options.view().page === context);
        if (!stillWaiting() || options.view().page !== context) return null;
        if (verified?.target && verified.target.serial === context.serial) {
          tried.delete(id);
          if (rejectedFor(candidate, context)) rejected = null;
          Object.assign(candidate, verified.target);
          return {target:candidate, probe:verified};
        }
      }
      if (probeFailure) throw probeFailure;
      return null;
    }

    async function refreshUSB() {
      if (!options.canRefresh() || refresh && current(refresh.view)) return;
      const scan = {view:options.view()};
      refresh = scan;
      const waiting = () => refresh === scan && current(scan.view) && options.canRefresh();
      try {
        const result = await enumerate();
        if (!waiting() || !result.available) return;
        const selected = scan.view.board;
        const live = result.targets.find(target => target.present !== false && idOf(target) === selected?.target_id);
        const stable = !!(live && selected && generationOf(live) === selected.target_generation);
        if ((!selected?.target_id || stable) && inventoryKey(result.targets) === inventoryKey(targets)) return;
        if (selected?.target_id && !stable) {
          options.reset(true);
          scan.view = options.view();
        }
        targets = result.targets;
        reason = result.reason || '';
        const present = targets.filter(target => target.present !== false);
        const page = scan.view.page;
        if (page) manual = !stable && present.some(target => !rejectedFor(target, page) && eligible(target, page));
        if (stable && selected && live) {
          // Negotiated speed and stage can change on an unchanged connection.
          if ('usb_link_speed' in live) selected.usb_link_speed = live.usb_link_speed;
          if (live.usb?.port_path || live.device?.port_path || live.usb_location) {
            selected.usb = live.usb; selected.device = live.device; selected.usb_location = live.usb_location;
          }
          if (live.mode) selected.mode = live.mode;
        }
        options.draw();
        if (stable) return;

        let match;
        if (page?.serial) {
          match = await findBoard(present, page, probesFor(page, present), waiting);
        } else if (!page) {
          const target = preferred ? present.find(entry => idOf(entry) === preferred)
            : present.length === 1 ? present[0] : undefined;
          if (target) match = {target, probe:undefined};
        }
        if (!waiting()) return;
        if (match) await options.select(match.target, true, match.probe, null, true);
        else {
          options.status(page ? manualMessage() : reason || (present.length
            ? '请选择本次要刷写的 USB 设备。' : '等待开发板进入下载模式并连接 USB。'));
          options.controls();
        }
      } catch (caught) {
        if (waiting() && !options.hasTarget()) options.status((caught as Error).message, true);
      } finally {
        if (refresh === scan) refresh = null;
      }
    }

    async function discover(expectedTargetId?: string, prepare = false, preserveBootROM = false) {
      if (!options.canDiscover()) return;
      options.setBusy(true);
      options.reset(false);
      let view = options.view();
      const waiting = () => current(view);
      options.status('正在检测下载模式设备…');
      try {
        const result = await enumerate();
        if (!waiting()) return;
        targets = result.targets;
        options.draw();
        if (view.page) {
          const page = view.page;
          const candidates = expectedTargetId ? targets.filter(target => idOf(target) === expectedTargetId) : targets;
          // Prepare may read EEPROM for the already inspected BootROM.
          // Reuse its probe as long as the connection generation is current.
          const match = page.serial && await findBoard(candidates, page, probesFor(page, targets),
            waiting, {prepare, allowIdentityRead:!expectedTargetId, preserveBootROM});
          if (!waiting()) return;
          if (match) {
            options.setBusy(false);
            await options.select(match.target, true, match.probe);
            const selected = options.view();
            if (selected.page !== page || selected.epoch !== view.epoch || !options.isOpen()) return;
            if (options.hasTarget()) {
              // A UART pairing identifies the port, but a staged sequence needs
              // a verified USB serial and must not leave BootROM to read EEPROM.
              if (!preserveBootROM || selected.board?.mode !== 'bootrom' || selected.board.serial) return true;
              if (!options.canDiscover()) return false;
              options.setBusy(true);
              options.controls();
            } else if (selected.board !== page || preserveBootROM && !rejectedFor(match.target, page)) return false;
            // Keep the selection while checking the original board's controller.
            view = selected;
          }
          if (prepare) options.status('正在核对当前开发板的控制槽位…');
          const wiring = page.serial ? await options.readWiring(page).catch(error => {
            if (prepare) throw error;
            return null;
          }) : null;
          if (!waiting()) return;
          options.setWiring(wiring);
          manual = !options.hasTarget() && targets.some(target => !rejectedFor(target, page) && eligible(target, page));
          reason = result.reason || '';
          options.draw();
          options.status(wiring && (preserveBootROM || !manual && !reason && !targets.some(target => rejectedFor(target, page)))
            ? '' : manualMessage(preserveBootROM && !wiring));
          return true;
        }
        if (!targets.length) options.status(result.reason || '未检测到下载模式设备，请检查 USB 数据线和下载模式。');
        else if (targets.length > 1) options.status('检测到多个下载设备，请按 USB 位置选择本次刷写目标。');
        options.setBusy(false);
        options.controls();
        const original = expectedTargetId && targets.find(target => target.present !== false && idOf(target) === expectedTargetId);
        if (original) await options.select(original, true);
        else if (!expectedTargetId && targets.length === 1) await options.select(targets[0], true);
        else if (expectedTargetId) options.status('准备已结束。请重新选择原来的 USB 刷机设备。');
      } catch (caught) {
        if (waiting()) options.status((caught as Error).message, true);
      } finally {
        // A hidden workspace can discard a result and still release its busy flag.
        if (options.current(view.board, view.sequence)) {
          options.setBusy(false);
          options.controls();
        }
      }
    }

    return {discover, refreshUSB, enumerate, findBoard, manualMessage, resetHints, rejectIdentity, rememberVerifiedPort,
      invalidateUSB() { refresh = null; },
      get targets() { return targets; },
      get manual() { return manual; },
      allowManual(value: boolean) { manual = value; },
      prefer(id: string) { preferred = id; },
      replace(entries: FlashBoard[]) { targets = entries; },
      update(id: string, patch: FlashBoard) {
        targets = targets.map(target => idOf(target) === id ? {...target, ...patch} : target);
      },
      remember(target: FlashBoard) {
        targets = targets.filter(entry => idOf(entry) !== idOf(target)).concat(target);
      }};
  }

  function Picker({view, select}: {view: View; select: Options['select']}) {
    const {discovered, board, pageBoard} = view;
    const choices = pageBoard ? discovered.filter(t => eligible(t, pageBoard)) : discovered.slice();
    if (board?.target_id && !discovered.some(t => idOf(t) === board.target_id)) choices.push(board);
    const hidden = !!pageBoard && !view.manual;
    function optionText(target: FlashBoard) {
      // A lightweight inventory can omit the serial that the selected connection just reported.
      // Use it for display only. Never transfer it into discovery or a different attachment.
      if (view.linked && board?.target_id && board.target_generation && board.serial
          && board.target_id === idOf(target) && board.target_generation === generationOf(target)
          && !linkedSerial(target) && eligible(target, board)) {
        return targetName({...target, serial:board.serial, label:board.label || target.label}, true);
      }
      return targetName(target, true);
    }
    function change(event: Event) {
      if (view.locked || hidden) return;
      const id = (event.currentTarget as HTMLSelectElement).value;
      const target = discovered.find(t => idOf(t) === id);
      if (id && !target || pageBoard && (!target || !eligible(target, pageBoard))) return;
      select(target);
    }
    return h('label', {class:'ft-field'}, tr('下载模式设备'),
      h('select', {id:'fl-device', 'aria-label':tr('选择下载模式设备'), value:board?.target_id || '',
        disabled:view.locked, onChange:change},
      h('option', {value:''}, tr('选择下载模式设备')),
      choices.map(t => h('option', {key:JSON.stringify([idOf(t), t.target_generation || t.generation]),
        value:idOf(t), 'data-i18n-ignore':''}, optionText(t)))));
  }
  function Identity({view}: {view: View}) {
    const page = view.pageBoard;
    const chip = chipLabel(view.chip || view.board?.chip || page?.chip);
    const state = view.linked ? '已连接刷机 USB' : view.preparing ? '正在准备开发板…' : view.busy ? '正在核对刷机 USB…' : '等待刷机 USB 连接';
    return h(Fragment, null,
      h('strong', {id:'fl-board-name', 'data-i18n-ignore':''}, page?.label || page?.key || ''),
      h('div', {class:'fl-board-meta'},
        h('small', {id:'fl-board-identity', 'data-i18n-ignore':''}, [chip, page?.serial ? 'SN ' + page.serial : tr('序列号待识别')].filter(Boolean).join(' · ')),
        h('span', {id:'fl-board-link', role:'status', 'data-connected':view.linked ? 'true' : ''}, tr(state))));
  }
  function Link({view}: {view: View}) {
    const initial = view.loaderSpeed == null && view.board?.mode === 'bootrom';
    const speed = view.loaderSpeed ?? view.board?.usb_link_speed;
    const fast = !initial && !view.ram && speed != null && speed >= 4 && speed <= 6;
    return h(Fragment, null,
      h('span', {id:'fl-usb-speed'}, tr(speedLabel(speed) || 'USB 速率待确认')),
      h('span', {id:'fl-usb-fast', hidden:!fast || !linkVisible(view)}, tr('不压缩传输')),
      h('span', {id:'fl-usb-hint'}, [initial && 'BootROM', view.pageBoard && portLabel(view.board)].filter(Boolean).join(' · ')));
  }
  function linkVisible(v: View) { return v.loaderSpeed != null || !!v.board?.target_id && v.board.present !== false; }
  function icon(name: string) { return h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name})); }

  function buttonSlot($: Options['byId'], id: string) {
    const slot = $(id + '-slot');
    if (slot) return slot;
    const original = $(id), host = document.createElement('span');
    host.style.display = 'contents';
    original.parentNode!.insertBefore(host, original);
    original.remove();
    return host;
  }

  function mountTargets(options: Options) {
    const $ = options.byId, picker = $('fl-target-picker'), link = $('fl-usb-link'), binding = $('fl-fast-connect');
    const identity = $('fl-board-details') || $('fl-board-name').parentElement!;
    picker.textContent = ''; link.textContent = ''; identity.textContent = ''; binding.textContent = '';
    const discovery = buttonSlot($, 'fl-discover');
    function show(v: View) {
      const page = v.pageBoard;
      picker.hidden = !!page && !v.manual;
      $('fl-usb-direct-hint').hidden = !!page || !!v.board?.serial;
      render(h(Picker, {view:v, select:options.select}), picker);
      $('fl-board-context').hidden = !page;
      render(h(Identity, {view:v}), identity);
      const header = v.board?.target_id ? targetName(v.board) : page
        ? (page.label || page.key) + ' · SN ' + (page.serial || tr('序列号待识别')) : tr('尚未选择刷机设备');
      render(header, $('fl-board'));
      link.hidden = !linkVisible(v);
      render(h(Link, {view:v}), link);
      $('fl-fast-attach-hint').hidden = !page || !v.manual;
      binding.hidden = !v.offerBinding || v.linked;
      render(h('button', {id:'fl-fast-bind', type:'button', hidden:!v.offerBinding, disabled:v.bindLocked,
        onClick:() => { if (v.offerBinding && !v.linked && !v.bindLocked) options.bind(); }},
      icon('device-usb'), tr('绑定控制槽位')), binding);
      render(h('button', {id:'fl-discover', type:'button', title:tr('重新检测 USB'),
        'aria-label':tr('重新检测 USB'), hidden:!v.canDiscover, disabled:v.locked,
        onClick:() => { if (!v.locked) options.discover(); }}, icon('refresh'), tr('重新检测 USB')), discovery);
    }
    return {show, targetName, portOf, portLabel, eligible, linkedSerial, inventoryKey, speedLabel};
  }

  type StorageView = FlashStorageView;
  interface StorageActions {
    prepare(inline: boolean): void;
    readNormal(): void;
    readVersions(): void;
    readFast(includeVersions: boolean): void;
    toggleSlots(): void;
    lockFastDisk(locked: boolean): void;
  }
  function partitionNote(v: StorageView) {
    if (v.normal.reading || v.preparing) return '正在准备设备并读取分区布局…';
    if (v.targetMissing) return '重新检测设备后可继续读取分区。';
    if (v.enterDownload) return '进入下载模式后会自动读取分区。';
    if (v.canResolve) return '请让当前开发板进入下载模式并连接 USB。';
    if (v.readPartitions) return '先读取板上的分区布局，再选择要写入的分区和文件。';
    if (!v.devicePage && !v.targetPresent) return '请先在上方选择下载模式设备。';
    if (['target-unavailable', 'probe-protocol-failed', 'download-capability-unavailable'].includes(v.probeReason || ''))
      return 'USB 连接尚未就绪，尚未读取存储和分区；请先恢复连接并重新检测。';
    return v.preparable ? '选择待刷镜像后，点「预览刷机准备步骤」读取现场分区布局。' : '当前下载环境无法读取分区布局。';
  }
  function mountStorageControls($: Options['byId'], actions: StorageActions) {
    const ids = ['fl-prepare-board', 'fl-partition-read', 'fl-read-nor', 'fl-read-versions', 'fl-fast-read-disks', 'fl-fast-manual-disks'] as const;
    type Id = (typeof ids)[number];
    const slots = new Map(ids.map(id => [id, buttonSlot($, id)]));
    const partition = $('fl-partition-setup'), note = $('fl-partition-setup-note');
    const details = $('fl-storage-details'), summary = $('fl-storage-summary'), limit = $('fl-storage-limit');
    summary.textContent = note.textContent = limit.textContent = '';
    const fastDisk = $('fl-fast-disk');
    const fastTools = $('fl-fast-disk-tools') as HTMLDetailsElement;
    const toolsSummary = $('fl-fast-tools-summary');
    const options = $('fl-fast-inventory-options');
    const versions = $('fl-fast-read-versions') as HTMLInputElement;
    let latest: StorageView | undefined;
    function action(id: Id, label: string, hidden: boolean, disabled: boolean, run: () => void, expanded?: boolean) {
      const header = id === 'fl-prepare-board';
      const primary = id === 'fl-partition-read';
      // The two dedicated read actions already check the backend admission on invocation.
      const mustBeVisible = header || primary || id === 'fl-fast-manual-disks' || id === 'fl-read-versions';
      render(h('button', {id, type:'button', class:primary ? 'pri' : undefined, hidden, disabled,
        'aria-expanded':expanded === undefined ? undefined : String(expanded),
        'aria-controls':expanded === undefined ? undefined : 'fl-fast-storage',
        onClick:() => { if (!disabled && (!mustBeVisible || !hidden)) run(); }},
      header ? [icon('device-usb'), h('span', {id:'fl-prepare-label'}, tr(label))] : tr(label)), slots.get(id)!);
    }
    function show(v: StorageView) {
      latest = v;
      const normal = v.flow === 'normal', fast = v.flow === 'fast';
      const k1Read = v.k1 && v.inventorySupported;
      const k1Label = v.k1List ? '读取磁盘列表' : '读取当前系统盘分区表';
      const label = v.enterDownload ? '进入下载模式' : v.preferBackup ? '读取并备份 NOR'
        : k1Read ? k1Label : v.normal.listOnly ? '读取磁盘列表' : '读取设备存储';
      const listHidden = v.k1 && !v.inventorySupported, listLocked = v.fast.locked || !(v.canResolve || v.fast.ready || k1Read);
      const readHidden = !normal || v.devicePage || !v.normal.available || v.readPartitions;
      const disksHidden = !fast || !v.fast.system;
      const includeVersions = !v.k1 && versions.checked;
      const readLabel = k1Read ? k1Label : includeVersions ? '读取分区与系统版本' : '读取磁盘列表';
      const fastLabel = v.enterDownload ? (includeVersions ? '进入下载模式并读取版本' : '进入下载模式并读盘')
        : v.canResolve ? '检测 USB 并读取设备存储' : readLabel;
      action('fl-prepare-board', label, !normal || !v.devicePage || !(v.enterDownload || v.normal.available && !v.readPartitions),
        v.normal.prepareLocked, () => actions.prepare(false));
      action('fl-partition-read', label, !v.readPartitions || !v.normal.available, v.normal.prepareLocked,
        () => actions.prepare(true));
      action('fl-read-nor', v.inventorySupported && !v.preferBackup ? label : '读取并备份 NOR',
        readHidden, v.normal.readLocked || !normal, actions.readNormal);
      action('fl-read-versions', '读取分区与系统版本',
        !normal || !v.normal.versions || !v.normal.available || !v.targetPresent, v.normal.readLocked, actions.readVersions);
      action('fl-fast-read-disks', fastLabel, !fast || listHidden, listLocked, () => actions.readFast(includeVersions));
      action('fl-fast-manual-disks', v.fast.manualOpen ? '收起手动槽位' : '手动指定槽位',
        disksHidden || !v.fast.manualSupported, listLocked, actions.toggleSlots, v.fast.manualOpen);
      actions.lockFastDisk(v.fast.locked);
      if (!fast) fastTools.open = false;
      fastTools.hidden = !fast || listHidden && (disksHidden || !v.fast.manualSupported);
      render(tr(v.fast.manualSupported && !disksHidden ? '存储详情与手动槽位' : '存储详情'), toolsSummary);
      fastDisk.hidden = disksHidden;
      $('fl-fast-disk-field').hidden = disksHidden;
      $('fl-fast-disk-status').hidden = disksHidden;
      options.hidden = !fast || v.k1;
      versions.disabled = listLocked || v.k1;
      details.hidden = fast ? !v.fast.readout : readHidden && !v.normal.readout;
      const k1Title = v.k1List ? '磁盘列表与分区' : '当前系统盘分区表';
      render(tr(k1Read && (fast || !v.preferBackup) ? k1Title : fast ? '板上分区与系统版本' : '板上已有内容与备份'), summary);
      limit.hidden = !normal || !v.norUnavailable || k1Read && !v.partitionSetup;
      render(tr(k1Read ? '当前 K1 加载器不支持 NOR 备份和单分区替换。'
        : '当前 K1 加载器不支持此处的设备存储读取和 NOR 单分区替换。'), limit);
      partition.hidden = !v.partitionSetup;
      $('fl-partition-list').hidden = v.partitionSetup;
      if (v.partitionSetup) render(tr(partitionNote(v)), note);
    }
    versions.addEventListener('change', () => { if (latest) show(latest); });
    return show;
  }
  return {mountTargets, mountStorageControls, createTargetDiscovery};
})(window);
