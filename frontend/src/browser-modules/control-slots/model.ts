export interface Slot {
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
}
interface SerialBinding {
  serial: string;
  controller_key: string;
  slot: number;
  allow_agent: boolean;
}
export interface PendingUART {key: string; connection_id: string; port: string}
export interface Inventory {
  revision: string;
  connections: string[];
  controllers: Controller[];
  boards: Board[];
  bindings: Binding[];
  serial_controllers?: SerialController[];
  serial_bindings?: SerialBinding[];
  pending_uarts?: PendingUART[];
  handoff?: {origin: string; key: string};
}
interface SerialDraft {
  serial: string;
  controller: string;
  slot: number | null;
  allowAgent: boolean;
  controllerNumber: string;
}
export interface Scan {
  scan: string;
  origin: string;
  slots: Slot[];
  controllers: Controller[];
}
interface Delta {serial: string; allow_agent: boolean; move_from?: {origin: string; key: string}}
interface Group {id: string; rows: Slot[]}
export interface WiringGuide {
  step: 'access' | 'wiring';
  accessStatus: string;
  accessChecked?: boolean;
  accessFailed?: boolean;
  httpsOrigin: string;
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
  enrollmentError?: string;
  /** Move to the HTTPS origin once this browser reaches it: only the first-run guide, until wiring starts. */
  autoSecure?: boolean;
  /** The page already runs on the station's HTTPS origin. */
  secure?: boolean;
  /** Failed attempts to open the HTTPS origin from this browser. */
  secureTries?: number;
  /** The page is navigating to the HTTPS origin. */
  leaving?: boolean;
  /** The origin a rename retired; its name stops resolving. */
  retiredOrigin?: string;
  boardType?: WiringBoard;
  wiringMode?: WiringMode;
  pendingKey: string;
  verified?: {serial: string; uart?: string; usb?: string};
}
export type WiringBoard = 'pico' | 'com260' | 'muse-pi-pro';
export type WiringMode = 'serial' | 'power' | 'reset';

export interface WiringState {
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
  local: SerialDraft;
  networkOpen: boolean;
  stationOverview: boolean;
  guide?: WiringGuide;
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
  verify: (row: Slot) => void;
  save: () => void;
  local: (patch: Partial<SerialDraft>) => void;
  saveLocal: () => void;
  saveNumber: () => void;
  removeLocal: () => void;
  network: (open: boolean) => void;
  editSerial: (serial: string) => void;
  editNetwork: (binding: Binding) => void;
  details?: (id: string) => void;
  guideWiring: () => void;
  guideStationName: (name: string) => void;
  guideEnroll: () => void;
  guideRenameDraft: (name: string | null) => void;
  guideRename: () => void;
  guideDiagram: (boardType: WiringBoard, mode: WiringMode) => void;
  guideAccess: () => void;
  guideRefresh: () => void;
  guideChoose: (key: string) => void;
}

function controllerId(row: Slot): string { return row.key.split('/')[0]; }
export function number(row: Slot): string { return row.key.split('/')[1]; }

export function savedLocal(inventory: Inventory, serial: string) {
  return inventory.serial_bindings?.find(binding => binding.serial === serial);
}

export function localDraft(inventory: Inventory | null, serial: string): SerialDraft {
  const binding = inventory && savedLocal(inventory, serial);
  const controllers = inventory?.serial_controllers;
  const controller = binding?.controller_key || (controllers?.length === 1 ? controllers[0].key : '');
  const number = controllers?.find(item => item.key === controller)?.number;
  return {serial, controller, controllerNumber:number?.toString() || '',
    slot:binding?.slot ?? null, allowAgent:binding?.allow_agent || false};
}

export function networkFallback(inventory: Inventory, draft: SerialDraft) {
  const matches = inventory.bindings.filter(binding => binding.serial === draft.serial && !binding.suspended_on);
  return matches.length === 1 ? matches[0] : null;
}

export function localSlotAvailable(inventory: Inventory, draft: SerialDraft, slot: number) {
  return !inventory.serial_bindings?.some(binding =>
    binding.controller_key === draft.controller && binding.slot === slot && binding.serial !== draft.serial);
}

export function canUseLocalSlot(inventory: Inventory, draft: SerialDraft) {
  const controller = inventory.serial_controllers?.find(item => item.key === draft.controller);
  const numberSaved = !draft.controllerNumber || draft.controllerNumber === controller?.number?.toString();
  return !!(numberSaved && controller?.connection_id && draft.slot !== null
    && controller.slots.includes(draft.slot) && localSlotAvailable(inventory, draft, draft.slot));
}

export function canSaveLocal(inventory: Inventory, draft: SerialDraft) {
  const board = inventory.boards.find(item => item.serial === draft.serial);
  return !!(board && (board.uart || board.flash_usb) && canUseLocalSlot(inventory, draft));
}

/** Slots on attached USB controllers that no board is bound to. */
export function freeSlots(inventory: Inventory) {
  return (inventory.serial_controllers ?? []).reduce((total, controller) => total + controller.slots.filter(slot =>
    !inventory.serial_bindings?.some(binding => binding.controller_key === controller.key && binding.slot === slot)).length, 0);
}

export function wiringMode({guide, inventory}: WiringState): WiringMode {
  if (guide?.wiringMode) return guide.wiringMode;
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
