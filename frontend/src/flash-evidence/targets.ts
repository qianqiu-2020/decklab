/* Target identity, USB attachment and selection shared by all flash workspace modes. */
(function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const tr = (label: string) => browser.DeckLabI18n?.translate(label) ?? label;

  interface Target {
    id?: string; target_id?: string; generation?: string; target_generation?: string;
    key?: string; label?: string; product?: string; serial?: string; chip?: string; mode?: string; present?: boolean;
    usb?: {port_path?: number[]}; device?: {port_path?: number[]}; usb_location?: string | number; usb_link_speed?: number;
    console_link?: {state?: string; serial?: string};
  }
  interface View {
    board: Target | null; pageBoard: Target | null; discovered: Target[]; manual: boolean; linked: boolean;
    chip?: string; loaderSpeed: number | null; ram: boolean; busy: boolean; preparing: boolean;
    locked: boolean; canDiscover: boolean; offerBinding: boolean; bindLocked: boolean;
  }
  interface Options {
    byId: (id: string) => HTMLElement;
    select(target?: Target): void; discover(): void; bind(): void;
  }
  const speeds: Record<number, string> = {1:'USB Low Speed · 1.5 Mb/s', 2:'USB Full Speed · 12 Mb/s',
    3:'USB 2.0 · 480 Mb/s', 4:'USB 3.0 · 5 Gb/s', 5:'USB 3.x · 10 Gb/s', 6:'USB 3.x · 20 Gb/s'};
  const speedLabel = (speed?: number) => speed === undefined ? undefined : speeds[speed];
  const idOf = (target: Target) => target.target_id || target.id;
  const chipLabel = (chip?: string) => chip && /^(k1|k3)$/i.test(chip) ? chip.toUpperCase() : '';
  function portOf(target?: Target | null) {
    const ports = target?.usb?.port_path || target?.device?.port_path;
    return Array.isArray(ports) && ports.length ? ports.join('.') : String(target?.usb_location || '').replace(/^USB\s*(?=\d)/i, '');
  }
  function portLabel(target?: Target | null) {
    const port = portOf(target);
    return port ? tr('USB 端口') + ' ' + port : '';
  }
  function targetName(target: Target, withSpeed = false) {
    const link = target.console_link;
    const serial = target.serial ? 'SN ' + target.serial : link?.state === 'linked' && link.serial
      ? 'SN ' + link.serial + ' · ' + tr('串口已配对') : tr('序列号待识别');
    return [target.label || target.product || tr('下载模式设备'), chipLabel(target.chip), serial,
      target.mode === 'unknown' ? tr('模式待确认') : target.mode, portLabel(target),
      withSpeed && target.present !== false && speedLabel(target.usb_link_speed),
      target.present === false && tr('设备未连接，原任务待处理')].filter(Boolean).join(' · ');
  }
  function linkedSerial(target: Target) {
    const link = target.console_link;
    if (link?.state === 'mismatch' || link?.state === 'ambiguous') return '';
    return target.serial || (link?.state === 'linked' ? link.serial || '' : '');
  }
  function eligible(target: Target, page: Target | null) {
    const serial = linkedSerial(target), state = target.console_link?.state;
    return target.present !== false && state !== 'mismatch' && state !== 'ambiguous'
      && (!serial || !page?.serial || serial === page.serial);
  }
  // Enumeration order is unstable. Port, link speed and mode can change without replacing the attachment.
  function inventoryKey(targets: Target[]) {
    return JSON.stringify(targets.map(t => JSON.stringify([idOf(t), t.target_generation || t.generation,
      t.present !== false, linkedSerial(t), t.console_link?.state, t.serial, t.chip, t.mode,
      t.label || t.product, portOf(t), t.usb_link_speed])).sort());
  }
  function Picker({view, select}: {view: View; select: Options['select']}) {
    const {discovered, board, pageBoard} = view;
    const choices = pageBoard ? discovered.filter(t => eligible(t, pageBoard)) : discovered.slice();
    if (board?.target_id && !discovered.some(t => idOf(t) === board.target_id)) choices.push(board);
    const hidden = !!pageBoard && !view.manual;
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
        value:idOf(t), 'data-i18n-ignore':''}, targetName(t, true)))));
  }
  function Identity({view}: {view: View}) {
    const page = view.pageBoard;
    const chip = chipLabel(view.chip || view.board?.chip || page?.chip);
    const state = view.linked ? '已连接刷机 USB' : view.preparing ? '正在准备开发板…' : view.busy ? '正在核对刷机 USB…' : '等待刷机 USB 连接';
    return h(Fragment, null,
      h('strong', {id:'fl-board-name', 'data-i18n-ignore':''}, page?.label || page?.key || ''),
      h('small', {id:'fl-board-identity', 'data-i18n-ignore':''}, [chip, page?.serial ? 'SN ' + page.serial : tr('序列号待识别')].filter(Boolean).join(' · ')),
      h('span', {id:'fl-board-link', role:'status', 'data-connected':view.linked ? 'true' : ''}, tr(state)));
  }
  function Link({view}: {view: View}) {
    const initial = view.loaderSpeed == null && view.board?.mode === 'bootrom';
    const speed = view.loaderSpeed ?? view.board?.usb_link_speed;
    const fast = !initial && !view.ram && speed !== undefined && speed >= 4 && speed <= 6;
    return h(Fragment, null,
      h('span', {id:'fl-usb-speed'}, tr(speedLabel(speed) || 'USB 速率待确认')),
      h('span', {id:'fl-usb-fast', hidden:!fast || !linkVisible(view)}, tr('不压缩传输')),
      h('span', {id:'fl-usb-hint'}, [initial && 'BootROM', view.pageBoard && portLabel(view.board)].filter(Boolean).join(' · ')));
  }
  function linkVisible(v: View) { return v.loaderSpeed != null || !!v.board?.target_id && v.board.present !== false; }
  function icon(name: string) { return h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name})); }

  function mountTargets(options: Options) {
    const $ = options.byId, picker = $('fl-target-picker'), link = $('fl-usb-link'), binding = $('fl-fast-connect');
    const identity = $('fl-board-name').parentNode as HTMLElement;
    // The preinstalled Web shells expose these same slots, including a standalone rediscovery button.
    picker.textContent = ''; link.textContent = ''; identity.textContent = ''; binding.textContent = '';
    const old = $('fl-discover'), discovery = document.createElement('span');
    discovery.style.display = 'contents'; old.parentNode!.insertBefore(discovery, old); old.remove();
    function show(v: View) {
      const page = v.pageBoard;
      picker.hidden = !!page && !v.manual;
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
      render(h('button', {id:'fl-discover', type:'button', class:'icon-button', title:tr('重新检测 USB'),
        'aria-label':tr('重新检测 USB'), hidden:!v.canDiscover, disabled:v.locked,
        onClick:() => { if (!v.locked) options.discover(); }}, icon('refresh')), discovery);
    }
    return {show, targetName, portLabel, eligible, linkedSerial, inventoryKey, speedLabel};
  }
  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {mountTargets});
})(window);
