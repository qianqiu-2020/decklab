import type {RackPreferences, RackStorage} from './rack-storage';

export interface Slot {
  slot_digest?: string;
  key: string;
  name: string;
  area: string;
  entities: Record<string, string>;
  timed_power?: boolean;
  present: boolean;
  serial: string;
  occupied_online?: boolean;
  suspended?: boolean;
  legacy?: boolean;
  allow_agent: boolean;
}
interface Board {
  serial: string;
  label?: string;
  uart?: string;
  flash_usb?: string;
}
export interface Binding {origin: string; key: string; serial: string; suspended_on?: string; allow_agent?: boolean}
interface Controller {
  id: string;
  origin: string;
  name: string;
  area: string;
  credential_saved: boolean;
}
interface SerialController {
  key: string;
  connection_id: string;
  label: string;
  port: string;
  slots: number[];
  power_slots: number[];
  number?: number;
  replacement_slots?: Record<string, string>;
}
interface SerialBinding {
  serial: string;
  controller_current?: boolean;
  controller_key: string;
  slot: number;
  allow_agent: boolean;
  fallback?: boolean;
}
export interface PendingUART {key: string; connection_id: string; port: string}
interface ManagedPort {key: string; connection_id: string; port_ref: string; label: string; uart: string}
export interface Inventory extends RackPreferences {
  revision: string;
  connections: string[];
  controllers: Controller[];
  boards: Board[];
  bindings: Binding[];
  serial_controllers?: SerialController[];
  serial_bindings?: SerialBinding[];
  serial_slot_control?: boolean;
  pending_uarts?: PendingUART[];
  managed_ports?: ManagedPort[];
  handoff?: {origin: string; key: string};
}
// Only the wiring form uses the opaque reference as an option value.
// Keep it out of the board inventory used by identification and USB.
export function wiringOptions(inventory: Inventory): Board[] {
  return [...inventory.boards, ...(inventory.managed_ports || []).map(port =>
    ({serial:port.port_ref, label:port.label, uart:port.uart}))];
}
export function fixedPort(ref: string) {
  return /^@port:[0-9a-f]{24}$/.test(ref);
}
export function wiringLabel(inventory: Inventory, ref: string) {
  if (!fixedPort(ref)) return ref;
  const port = inventory.managed_ports?.find(item => item.port_ref === ref);
  return port ? [...new Set([port.label, port.uart])].join(' · ') :
    (window.DeckLabI18n?.translate('离线接口') ?? '离线接口');
}
export function portConnections(inventory: Inventory) {
  return inventory.managed_ports?.length ? {port_connections:Object.fromEntries(
    inventory.managed_ports.map(port => [port.port_ref, port.connection_id]))} : {};
}
interface SerialDraft {
  serial: string;
  controller: string;
  slot: number | null;
  allowAgent: boolean;
  controllerNumber: string;
}
export interface Scan {
  boards?: Board[];
  scan: string;
  origin: string;
  slots: Slot[];
  controllers: Controller[];
}
interface Delta {serial: string; allow_agent: boolean; move_from?: {origin: string; key: string}}
interface Group {id: string; rows: Slot[]}
/** One step of a wiring diagnosis. The collector's Go owner fixes the order. */
export interface DiagnosisCheck {
  step: string;
  status: 'ok' | 'warn' | 'fail' | 'skip' | 'pending';
  code: string;
}
/** The stored diagnosis of one identification, verification or pairing task. */
export interface WiringDiagnosis {
  version: number;
  code: string;
  severity: 'ok' | 'warning' | 'error';
  step: string;
  mode: string;
  identity_status: string;
  serial: string;
  uart_port: string;
  usb_path: string;
  target_id: string;
  target_generation: string;
  checks: DiagnosisCheck[];
  actions: string[];
  rotation: {from_serial: string} | null;
}
export interface SlotDiagnosis {
  taskId: string;
  taskState?: string;
  serial?: string;
  uart_connection_id?: string;
  usb?: {endpoint?: string};
  updated?: number;
  diagnosis?: Partial<WiringDiagnosis>;
  code?: string;
  status?: string;
  message?: string;
  blocking_task_id?: string;
  origin: string;
  rowSerial?: string;
  rowDigest?: string;
  connectionId?: string;
}

export const DIAGNOSIS_STEPS = ['controller', 'control', 'boot-output', 'usb', 'loader', 'echo', 'identity', 'binding'];
export function bindingLabel(taskState?: string) {
  return taskState === 'running' ? '待绑定' : '未记录绑定结果';
}

/** Pass one is only a wiring snapshot. A later slot outcome takes precedence
    until pass two replaces the snapshot with its final diagnosis. */
export function diagnosisCode(receipt: Partial<SlotDiagnosis>) {
  const {diagnosis, status} = receipt;
  const code = diagnosis?.code;
  // The stored code can be unknown until binding. Interpret it for display
  // only when the reader and the wiring checks agree on the probe.
  if (status === 'probed' && (code === 'ready' || code === 'unknown')) {
    if (receipt.code) return receipt.code;
    const checks = diagnosis?.checks;
    return diagnosis?.mode === 'identity' && diagnosis.identity_status === 'confirmed' && !diagnosis.step
      && diagnosis.serial && diagnosis.serial === receipt.serial && diagnosis.uart_port
      && /^[a-f0-9]{24}$/.test(receipt.uart_connection_id || '')
      && diagnosis.usb_path && diagnosis.usb_path === receipt.usb?.endpoint
      && checks?.length === DIAGNOSIS_STEPS.length && checks[5]?.code === 'uart-echo-matched'
      && checks[6]?.code === 'identity-confirmed' && DIAGNOSIS_STEPS.every((step, i) => checks[i]?.step === step
        && (step === 'binding' ? checks[i].status === 'pending' && checks[i].code === '' : checks[i].status === 'ok'))
      ? 'ready' : 'unknown';
  }
  if (code === 'ready' && status && (receipt.code || diagnosis?.identity_status === 'confirmed')) return receipt.code || '';
  if (code && code !== 'unknown') return code;
  if (code === 'unknown' && (receipt.status === 'bound' || receipt.status === 'rotated')) return '';
  return receipt.code || code || '';
}

// Older batches sometimes recorded offline despite observing a live
// controller. Keep the recorded code without inferring a dispatch outcome.
export function conflictingControllerEvidence(receipt: {diagnosis?: Partial<WiringDiagnosis>; code?: string}) {
  return diagnosisCode(receipt) === 'controller-offline' && receipt.diagnosis?.checks?.some(
    check => check.step === 'controller' && check.status === 'ok' && check.code === 'controller-online');
}

export const controllerConflict = '控制器检查与诊断码矛盾，无法确认是否发出控制请求。';

/** A pair-only result: USB and serial belong together, but the board serial is unknown. */
export interface Pairing {
  slot_digest?: string;
  connection_id?: string;
  by_path?: string;
  usb_endpoint?: string;
  target_id?: string;
  target_generation?: string;
}
/** The pair-only record shown for the UART selected on this page. */
export interface LocalPairing extends Pairing {
  slot?: number;
  provider?: string;
  controller?: string;
}

export interface WiringGuide {
  first?: import('./first-board').FirstSnapshot;
  rackStorage?: RackStorage;
  step: 'access' | 'overview' | 'rack' | 'connect' | 'identify';
  multiple?: boolean;
  photo?: 'place' | 'uart' | 'controller' | 'control' | 'usb';
  plan?: import('./station-planner').PlanSettings;
  /** Illustrations only. Zero is standalone, positive numbers are physical bays. */
  diagramBay?: number;
  diagramChanges?: Partial<Record<number, {board: WiringBoard; mode: WiringMode}>>;
  watchRack?: import('./station-status').WatchRack;
  showRackStatus?: boolean;
  rackController?: import('./station-status').RackChoice;
  rackPort?: import('./station-status').Target;
  accessStatus: string;
  accessChecked?: boolean;
  accessFailed?: boolean;
  httpsOrigin: string;
  httpsHandoff?: boolean;
  httpsReady?: boolean;
  httpsStandalone?: boolean;
  httpsUnavailable?: 'failed' | 'disabled';
  selfEnrollment?: boolean;
  enrolled?: boolean;
  enrolling?: boolean;
  stationName?: string;
  registeredName?: string;
  selfEnrolled?: boolean;
  fleetRevision?: number;
  /** The rename form is open; the draft holds the new name. */
  renameDraft?: string;
  renaming?: boolean;
  renameError?: string;
  /** Keep reading the certificate for a while after a rename reissues it. */
  refreshUntil?: number;
  certificateAttention?: boolean;
  httpsLocalOnly?: boolean;
  firewallPort?: number;
  httpsBindPending?: boolean;
  enrollmentError?: string;
  /** Move to the HTTPS origin once this browser reaches it: only the first-run guide, until wiring starts. */
  firstSetup?: boolean;
  /** The page already runs on the station's HTTPS origin. */
  secure?: boolean;
  /** Failed attempts to open the HTTPS origin from this browser. */
  secureTries?: number;
  /** The page is navigating to the HTTPS origin. */
  leaving?: boolean;
  /** The origin a rename retired; its name stops resolving. */
  retiredOrigin?: string;
  /** A signed IP from the same certificate as the current station domain. */
  previousIP?: string;
  reopenStation?: 'renamed' | 'unknown';
  wiringMode?: WiringMode;
  pendingKey: string;
  verified?: {serial: string; uart?: string; usb?: string};
  /** The latest pair-only result: USB and serial paired, the board serial still unknown. */
  paired?: Pairing;
}
export type WiringBoard = 'pico' | 'com260' | 'muse-pi-pro';
export type WiringMode = 'serial' | 'power' | 'reset';

export interface WiringState {
  degraded?: boolean;
  inventory: Inventory | null;
  origin: string;
  token: string;
  scanId: string;
  serial: string;
  controller: string;
  controllers: Controller[];
  query: string;
  groups: Group[] | null;
  handoff: Slot | null;
  changes: Map<string, Delta>;
  busy: boolean;
  status: string;
  details?: string;
  /** Only the current successful verification may offer a return to the system. */
  verifiedSlot?: {row: Slot};
  /** This read-only receipt outlives the scan and its write permissions. */
  resetReceipt?: {serial: string; requestId: string; taskId?: string; status: string; unknown?: boolean};
  local: SerialDraft;
  networkOpen: boolean;
  stationOverview: boolean;
  controlOnly: boolean;
  guide?: WiringGuide;
  /** Diagnosis of the latest slot task, keyed by slot row or by local slot. */
  diagnoses?: Map<string, SlotDiagnosis>;
  diagnosisUnavailable?: boolean;
  /** Pair-only results, keyed like diagnoses. */
  pairings?: Map<string, Pairing>;
  /** Pair-only record of the pending UART selected on this page. */
  localPairing?: LocalPairing;
}
export type ScanSource = 'discover' | 'saved';
export interface WiringActions {
  close: () => void;
  origin: (value: string) => void;
  token: (value: string) => void;
  scan: (source: ScanSource) => void;
  controller: (value: string) => void;
  filter: (value: string) => void;
  pending: (row: Slot, serial: string, agent: boolean) => void;
  bind: (row: Slot) => void;
  undo: () => void;
  identify: (row: Slot) => void;
  identifyLocal: () => void;
  controlLocal: (command: 'reset' | 'enter-download') => void;
  verify: (row: Slot) => void;
  restoreOS: (verified: {row: Slot}) => void;
  save: () => void;
  local: (patch: Partial<SerialDraft>) => void;
  saveLocal: () => void;
  replaceController: () => void;
  saveNumber: () => void;
  removeLocal: () => void;
  network: (open: boolean) => void;
  editSerial: (serial: string) => void;
  editNetwork: (binding: Binding) => void;
  details?: (id: string) => void;
  guideStep: (step: WiringGuide['step']) => void;
  guideOpenConsole: (port: import('./first-board').FirstPort) => void;
  guideOpenUSB: (view:'topology'|'flashing') => void;
  guideRefreshConsole: () => void;
  guideRetryHTTPS: () => void;
  guideMultiple: (multiple: boolean) => void;
  guidePhoto: (photo: NonNullable<WiringGuide['photo']>) => void;
  guideIdentify?: () => void;
  guideStationName: (name: string) => void;
  guideEnroll: () => void;
  guideRenameDraft: (name: string | null) => void;
  guideRename: () => void;
  guideBay: (layer: number, start?: boolean) => void;
  guideDiagram: (boardType: WiringBoard, mode: WiringMode, standalone?: boolean) => void;
  guideRestore: () => void;
  guideRefresh: () => void;
  guideChoose: (key: string) => void;
}

export function controllerId(row: Slot): string { return row.key.split('/')[0]; }
export function number(row: Slot): string { return row.key.split('/')[1]; }

/** Diagnosis and pairing key of the USB serial form, which has no slot row. */
export function localSlotKey(controller: string, slot: number | null): string {
  return controller && slot !== null ? 'local:' + controller + '/' + slot : '';
}

export function savedLocal(inventory: Inventory, serial: string) {
  return inventory.serial_bindings?.find(binding => binding.serial === serial);
}

export function initialAllowAgent(serial: string, binding?: SerialBinding | Slot | null): boolean {
  if (!serial) return false;
  if (binding?.serial === serial) return binding.allow_agent === true;
  return !fixedPort(serial);
}

export function localDraft(inventory: Inventory | null, serial: string): SerialDraft {
  const binding = inventory && savedLocal(inventory, serial);
  const controllers = inventory?.serial_controllers;
  const controller = binding?.controller_key || (controllers?.length === 1 ? controllers[0].key : '');
  const number = controllers?.find(item => item.key === controller)?.number;
  return {serial, controller, controllerNumber:number?.toString() || '',
    slot:binding?.slot ?? null, allowAgent:initialAllowAgent(serial, binding)};
}

export function networkFallback(inventory: Inventory, draft: SerialDraft) {
  const matches = inventory.bindings.filter(binding => binding.serial === draft.serial && !binding.suspended_on);
  return matches.length === 1 ? matches[0] : null;
}

export function localSlotAvailable(inventory: Inventory, draft: SerialDraft, slot: number) {
  return !inventory.serial_bindings?.some(binding =>
    binding.controller_key === draft.controller && binding.slot === slot && binding.serial !== draft.serial);
}

// The wiring editor still needs a free slot. Physical buttons only need a
// current controller and an unambiguous assignment, even with all slots full.
export function controlSlot(inventory: Inventory, draft: SerialDraft, slot = draft.slot) {
  if (inventory.serial_slot_control !== true || slot === null) return null;
  const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
  if (!controller?.connection_id || !controller.slots.includes(slot)) return null;
  const matches = inventory.serial_bindings?.filter(row => row.controller_key === controller.key && row.slot === slot);
  if (!matches || matches.length > 1 || matches.length && (!matches[0].serial || matches[0].controller_current !== true)) return null;
  const serial = matches[0]?.serial || '';
  if (draft.serial && draft.serial !== serial) return null;
  const board = wiringOptions(inventory).find(item => item.serial === serial);
  if (serial && (!board || fixedPort(serial) && !board.uart)) return null;
  return {controller, slot, serial, online:!!board?.uart,
    ready:!draft.controllerNumber || draft.controllerNumber === controller.number?.toString()};
}

export function canIdentifyLocal(inventory: Inventory, draft: SerialDraft) {
  if (draft.serial) return false;
  if (inventory.serial_slot_control !== true) return canUseLocalSlot(inventory, draft);
  const target = controlSlot(inventory, draft);
  return !!target?.ready && !target.online && !fixedPort(target.serial);
}

export function canUseLocalSlot(inventory: Inventory, draft: SerialDraft) {
  const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
  const numberSaved = !draft.controllerNumber || draft.controllerNumber === controller?.number?.toString();
  return !!(numberSaved && controller?.connection_id && draft.slot !== null
    && controller.slots.includes(draft.slot) && localSlotAvailable(inventory, draft, draft.slot));
}

export function canSaveLocal(inventory: Inventory, draft: SerialDraft) {
  const board = wiringOptions(inventory).find(item => item.serial === draft.serial);
  return !!(board && (board.uart || board.flash_usb) && canUseLocalSlot(inventory, draft));
}

// Offer the group only for an untouched row from the station's preview.
// In particular, a USB key alone never identifies the controller.
export function replacementGroup(inventory: Inventory, draft: SerialDraft) {
  const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
  const slots = controller?.replacement_slots;
  if (!controller || !slots || !canSaveLocal(inventory, draft) || draft.slot === null
      || draft.controllerNumber !== (controller.number?.toString() || '')
      || slots[draft.slot] !== draft.serial || savedLocal(inventory, draft.serial)?.allow_agent !== draft.allowAgent) return;
  const rows = Object.entries(slots);
  if (rows.length < 2 || rows.length > 4) return;
  for (const [slot, serial] of rows) {
    const binding = savedLocal(inventory, serial);
    if (!binding || binding.controller_current !== false || binding.controller_key !== controller.key
        || String(binding.slot) !== slot || !controller.slots.includes(binding.slot)
        || !inventory.boards.some(board => board.serial === serial && board.uart)) return;
  }
  const labels = rows.map(([slot, serial]) => {
    const label = inventory.boards.find(board => board.serial === serial)?.label;
    return 'Board' + slot + ' · ' + (label && label !== serial ? label + ' · ' : '') + serial;
  });
  return {controller, slots, labels};
}

export function replacementConfirmed(before: Inventory, after: Inventory, group: NonNullable<ReturnType<typeof replacementGroup>>) {
  const {controller, slots} = group;
  return !!after.revision && after.revision !== before.revision &&
    after.serial_controllers?.some(c => c.key === controller.key && c.connection_id === controller.connection_id)
    && Object.entries(slots).every(([slot, serial]) => {
      const old = savedLocal(before, serial), current = savedLocal(after, serial);
      return old && current?.controller_current === true && current.controller_key === controller.key
        && String(current.slot) === slot && current.allow_agent === old.allow_agent && current.fallback === old.fallback;
    });
}

/** Slots on attached USB controllers that no board is bound to. */
export function freeSlots(inventory: Inventory) {
  return (inventory.serial_controllers ?? []).reduce((total, controller) => total + controller.slots.filter(slot =>
    !inventory.serial_bindings?.some(binding => binding.controller_key === controller.key && binding.slot === slot)).length, 0);
}

export function wiringMode({guide, inventory}: WiringState): WiringMode {
  if (guide?.wiringMode) return guide.wiringMode;
  const edit = guide?.diagramChanges?.[guide.diagramBay ?? 0];
  if (edit) return edit.mode;
  // Without any controller there is only the board's console to wire.
  const controlled = !inventory?.serial_controllers || inventory.serial_controllers.length > 0
    || inventory.connections.length > 0;
  return controlled ? 'reset' : 'serial';
}

export function confirmingHandoff(state: WiringState): boolean {
  return !!state.handoff && state.changes.get(state.handoff.key)?.serial === state.serial;
}

export function groupSlots(rows: Slot[]): Group[] {
  const groups = new Map<string, Slot[]>();
  for (const row of rows) {
    const id = controllerId(row);
    if (!groups.has(id)) groups.set(id, []);
    groups.get(id)?.push(row);
  }
  return [...groups].map(([id, slots]) => ({id, rows:slots}));
}
