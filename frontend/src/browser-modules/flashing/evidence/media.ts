/* Card targets never share the selector or default for an installed OS. */
interface CardView {
  board: FlashBoard | null;
  capabilities: FlashCapabilities | null;
  flow: string;
  locked: boolean;
  available: boolean;
}
const tr = (s: string) => window.DeckLabI18n?.translate(s) ?? s;

export function cardMode(mode?: string): mode is FlashCardMode {
  return mode === 'boot-card' || mode === 'production-card';
}
export function cardLabel(mode: FlashCardMode) {
  // Keep the source strings in review and history. The page translator
  // must be able to switch languages again without reissuing the preview.
  return mode === 'production-card' ? '制作量产卡' : '制作启动卡';
}
export function cardName(disk: FlashCardDisk) {
  if (disk.kind === 'sd') return 'SD 卡';
  const label = 'U 盘 ' + disk.id.split(':')[1];
  if (!disk.usb_hint || !validHint(disk.usb_hint)) return label;
  const [product, suffix] = disk.usb_hint.split('/');
  return label + ' · ' + product + (suffix ? ' · 尾号 ' + suffix : '');
}
export function cardWarning(mode: FlashCardMode, disk?: FlashCardDisk) {
  if (mode === 'boot-card' && disk?.kind === 'usb')
    return '用 U 盘启动需要板载固件支持。制卡不会测试能否启动。';
  return mode === 'production-card'
    ? '用它启动可能自动覆盖板内系统和固件。制卡完成后先取下介质，再给板卡上电。'
    : '用于从外接介质运行系统。启动方式取决于板卡和固件。';
}

function validHint(value: string) {
  return typeof value === 'string' && /^[0-9a-f]{4}:[0-9a-f]{4}(\/[a-zA-Z0-9]{4})?$/.test(value);
}

function sameMedium(a?: FlashCardDisk, b?: FlashCardDisk) {
  return !!a && !!b && a.id === b.id && a.media_id === b.media_id && a.size === b.size && a.kind === b.kind
    && a.usb_hint === b.usb_hint && a.capacity_verified === b.capacity_verified && a.sector_size === b.sector_size;
}

function validMedium(item?: FlashCardDisk, kinds?: string[]) {
  return !!item && (item.kind === 'sd' && item.id === 'mmc:0' || item.kind === 'usb' && /^usb:[0-6]$/.test(item.id))
    && (item.usb_hint === undefined || item.kind === 'usb' && validHint(item.usb_hint))
    && (!kinds || kinds.includes(item.kind)) && item.capacity_verified === true && item.sector_size === 512
    && Number.isSafeInteger(item.size) && item.size >= 64 * 1024 * 1024 && item.size < 0xffffffff * 512 && item.size % 512 === 0
    && typeof item.media_id === 'string' && /^[0-9a-f]{64}$/.test(item.media_id);
}

function inventory(board?: FlashBoard | null, caps?: FlashCapabilities | null) {
  const data = caps?.removable_media;
  if (!board?.target_id || !board.serial || !board.target_generation || !caps?.removable_media_supported
      || data?.board_serial !== board.serial || data.target_generation !== board.target_generation
      || data.read_only !== true || data.removable !== true || data.full_backup !== false || !Array.isArray(data.media)) return;
  const kinds = caps.removable_media_kinds || [];
  if (Array.isArray(kinds) && data.media.length <= 8 && data.media.every(disk => validMedium(disk, kinds))
      && new Set(data.media.map(d => d.id)).size === data.media.length
      && new Set(data.media.map(d => d.media_id)).size === data.media.length) return data.media;
}
export function selectedMedium(board?: FlashBoard | null, caps?: FlashCapabilities | null) {
  return inventory(board, caps)?.find(disk => board?.card?.selected === disk.media_id);
}

// Recheck the restored public preview as well as a freshly submitted one.
// Unknown purposes or a missing medium cannot turn a card preview into an OS write.
export function matchesCardPlan(plan: FlashPlanReceipt, board: Pick<FlashBoard,'target_id'|'target_generation'|'serial'>,
    expected?: FlashBoard['card']) {
  if (!cardMode(plan.mode) || !plan.media || !validMedium(plan.media) || !board.serial
      || plan.board_serial !== board.serial || !board.target_id || plan.target_id !== board.target_id
      || !board.target_generation || plan.target_generation !== board.target_generation
      || plan.target_storage !== plan.media.id || plan.physical_storage !== plan.media.id
      || plan.media_id !== plan.media.media_id || !(plan.verify === 'none' || plan.verify === 'if-supported' || plan.verify === 'required') || plan.reset_after
      || plan.can_backup_nor || plan.ready !== true || plan.write_layout !== true || plan.requires_prepare
      || plan.image_type !== 'card' || !plan.artifact_id || plan.artifact?.id !== plan.artifact_id
      || !/^[0-9a-f]{64}$/.test(plan.artifact.sha256 || '') || !plan.total_bytes || !Number.isSafeInteger(plan.total_bytes)
      || plan.total_bytes > plan.media.size || !Array.isArray(plan.writes) || !plan.writes.length
      || plan.firmware_artifact_id || plan.firmware_table || plan.ec || plan.skip_ec || plan.erase_ranges?.length) return false;
  let bytes = 0;
  for (const write of plan.writes) {
    if (write?.storage !== plan.media.id || write.target !== plan.media.id || !write.size
        || !Number.isSafeInteger(write.size) || write.size <= 0 || write.size % 512 !== 0
        || write.write_size !== write.size || !/^[0-9a-f]{64}$/.test(write.write_sha256 || '')) return false;
    bytes += write.size;
  }
  if (bytes !== plan.total_bytes) return false;
  return !expected || plan.mode === expected.mode && expected.selected === plan.media_id && sameMedium(plan.media, expected.inspected);
}

export function isCardTask(task: FlashTaskReceipt) {
  const flash = task.flash, plan = task.result?.plan || flash?.plan;
  return cardMode(flash?.preview_intent?.mode) || cardMode(plan?.mode) || !!plan?.media_id || !!task.result?.media_result;
}

// A target key can survive a disconnect. Require the original attachment
// and request even when reopening the dialog through automatic USB discovery.
function matchesFlashRequest(task: FlashTaskReceipt, board: FlashBoard, request?: string) {
  const f = task.flash, ids = [task.request_id, f?.request_id].filter(Boolean);
  return !!request && !!ids.length && ids.every(id => id === request)
    && !!board.serial && !!board.target_id && !!board.target_generation
    && f?.request_serial === board.serial && f.target_id === board.target_id;
}

export function matchesFlashOrigin(task: FlashTaskReceipt, board: FlashBoard, request?: string) {
  return matchesFlashRequest(task, board, request) && task.flash?.target_generation === board.target_generation;
}

// BootROM may detach during this request. Only a loader observed by this
// very task can account for the second generation. Never infer it by port.
export function matchesRamBootOrigin(task: FlashTaskReceipt, board: FlashBoard, request: string) {
  const f = task.flash;
  if (task.kind !== 'ram-boot' || f?.operation !== 'ram-boot' || !matchesFlashRequest(task, board, request)) return false;
  if (board.target_generation === f.target_generation) return true;
  return board.mode === 'loader' && f.bootrom_ram_boot === true && f.ram_loader_issued === true
    && f.prepared_loader_observed === true && /^[0-9a-f]{24}$/.test(f.target_generation || '')
    && /^[0-9a-f]{24}$/.test(f.prepared_target_generation || '') && board.target_generation === f.prepared_target_generation;
}

// Never adopt another operation in place of the original write. For queued
// tasks the collector may not have attached the full preview yet.
export function matchesCardRequest(task: FlashTaskReceipt, expected: FlashPlanReceipt | null | undefined, request: string) {
  if (!expected || !cardMode(expected.mode)) return true;
  const {flash, result} = task;
  const refs = [task.request_id, flash?.request_id].filter(Boolean);
  const ids = [flash?.plan_id, flash?.plan?.id, result?.plan_id].filter(Boolean);
  if (task.kind !== 'flash' || !refs.length || refs.some(id => id !== request)
      || !expected.id || !ids.length || ids.some(id => id !== expected.id)) return false;
  if (!flash || flash.target_id !== expected.target_id || flash.target_generation !== expected.target_generation
      || flash.request_serial !== expected.board_serial) return false;
  const plan = flash.plan;
  if (!plan) return flash.plan_id === expected.id;
  return plan.id === expected.id && plan.mode === expected.mode && plan.verify === expected.verify && plan.media_id === expected.media_id
    && sameMedium(plan.media, expected.media) && plan.artifact_id === expected.artifact_id
    && plan.artifact?.sha256 === expected.artifact?.sha256 && plan.total_bytes === expected.total_bytes
    && matchesCardPlan(plan, {target_id:flash.target_id, target_generation:flash.target_generation, serial:flash.request_serial || ''});
}

// A completed task after a reconnect may come from an abbreviated or older
// history response. Never report readback from the state string alone.
export function unconfirmedCardTask(task: FlashWorkspaceTask) {
  if (task.kind !== 'flash' || task.state !== 'completed') return false;
  const {flash, result} = task as FlashTaskReceipt;
  const plan = flash?.plan, card = result?.media_result;
  if (!card && !flash?.media_result && !cardMode(plan?.mode) && !plan?.media_id && plan?.image_type !== 'card') return false;
  if (!flash || !result || !plan || !card || !validMedium(card.media) || !plan.media
      || !matchesCardPlan(plan, {target_id:flash.target_id, target_generation:flash.target_generation, serial:flash.request_serial || ''}))
    return true;
  const readback = plan.verify !== 'none';
  const checked = readback ? plan.total_bytes : 0;
  return !plan.id || result.plan_id !== plan.id || card.mode !== plan.mode || card.board_serial !== plan.board_serial
    || card.target_generation !== plan.target_generation || card.artifact_sha256 !== plan.artifact?.sha256
    || !sameMedium(card.media, plan.media)
    // Older, verified card receipts only included verified_bytes in media_result.
    || card.written_bytes !== plan.total_bytes && !(readback && card.written_bytes === undefined)
    || card.verified_bytes !== checked || result.verified_bytes !== checked || result.written_bytes !== plan.total_bytes
    || result.write_result !== 'completed' || result.verify_result !== (readback ? 'verified' : 'not-requested')
    || result.boot_result !== 'not-requested';
}

export function mountMedia(host: HTMLElement, options: {
  view(): CardView; format(bytes: number): string;
  change(newPurpose: boolean): void; scan(): void;
}) {
  const {h, render, Fragment} = window.preact;
  function choose(mode?: FlashCardMode, disk?: FlashCardDisk) {
    const {locked, board, capabilities, flow, available} = options.view();
    if (!board || locked || !available || flow !== 'normal' || mode && !capabilities?.removable_media_supported) return;
    if (disk && !inventory(board, capabilities)?.includes(disk)) return;
    if (!disk && mode === board.card?.mode) return;
    const newPurpose = board.card?.mode !== mode;
    board.card = mode ? {mode, selected:disk?.media_id, inspected:disk && {...disk}} : undefined;
    options.change(newPurpose);
  }
  function draw() {
    const {board, flow, capabilities:c, locked, available} = options.view();
    const card = flow === 'normal' ? board?.card : undefined;
    host.hidden = flow !== 'normal' || !available || !card && !c?.removable_media_supported;
    if (host.hidden || !board) return;
    const choices: [FlashCardMode | undefined, string][] = [[undefined, tr('刷写板卡')], ['boot-card', cardLabel('boot-card')],
      ['production-card', cardLabel('production-card')]];
    const disks = inventory(board, c), usb = c?.removable_media_kinds?.includes('usb');
    render(h(Fragment, null,
      h('div', {class:'fl-purpose-switch', role:'group', 'aria-label':tr('写入用途')},
        choices.map(([mode, label]) => h('button', {key:mode || 'board', type:'button', id:'fl-use-' + (mode || 'board'),
          'aria-pressed':String(card?.mode === mode), disabled:locked || !!mode && !c?.removable_media_supported,
          onClick:() => choose(mode)}, label))),
      card && h('section', {class:'fl-card-setup', 'aria-labelledby':'fl-card-heading'},
        h('div', {class:'fl-card-intro'},
          h('strong', {id:'fl-card-heading'}, tr(usb ? '把 SD 卡或 U 盘插到开发板上' : '把 SD 卡插到开发板上')),
          h('button', {id:'fl-card-scan', type:'button', disabled:locked || !c?.removable_media_supported, onClick:options.scan},
            tr(disks ? '重新查找' : '查找介质'))),
        usb && !disks?.some(disk => disk.kind === 'usb') && h('p', {class:'fl-hint'},
          tr('U 盘请在首次查找前插到板上 USB 主机口。晚插或换盘后，请重新进入下载模式。')),
        h('p', {class:card.mode === 'production-card' ? 'fl-card-warning' : 'fl-hint'}, cardWarning(card.mode, card.inspected)),
        h('p', {class:'fl-hint'}, tr(card.mode === 'boot-card'
          ? '选择完整镜像包或启动盘镜像（.img、.img.gz 或只含一个 .img 的 ZIP、tar.gz）。'
          : '选择包含 partition_flash.json 的完整镜像包。')),
        !disks ? null
          : !disks.length ? h('p', {class:'fl-card-warning', role:'status'},
            tr(usb ? '未发现可写介质。请检查插卡和写保护。U 盘需有唯一序列号。'
              : '未发现可写的 SD 卡。请检查插卡和写保护后重新查找。'))
            : h('div', {class:'fl-card-choices', role:'group', 'aria-label':tr('选择要覆盖的介质')},
              disks.map(disk => h('button', {type:'button', id:'fl-card-' + disk.id.replace(':','-'), key:disk.media_id, disabled:locked,
                'aria-pressed':String(card.selected === disk.media_id), onClick:() => choose(card.mode, disk)},
                h('strong', null, cardName(disk) + ' · ' + options.format(disk.size)),
                h('small', {'data-i18n-ignore':''}, disk.id + ' · ' + disk.media_id.slice(-8))))),
        !!disks && disks.filter(d => d.kind === 'usb').length > 1 && h('p', {class:'fl-card-warning'},
          tr('发现多只 U 盘。编号只代表本次识别顺序。无法区分时，请断电，只留目标 U 盘，再进入下载模式。')),
        !!disks?.length && h('p', {class:'fl-hint'}, tr('所选介质上的数据将被覆盖。制卡后不自动重启。')))), host);
  }
  return {draw};
}
