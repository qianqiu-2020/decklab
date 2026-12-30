/* Board control intent, capabilities and dialog state. */
export const actions = ['reset', 'enter-download', 'power-on', 'power-off', 'wake'] as const;
export type Action = typeof actions[number];
export interface View {registryDegraded?: boolean; key: string; serial?: string; connectionId?: string}
interface Wiring {
  name: string; number: number; revision?: string;
  controller_state?: 'connected' | 'offline' | 'replaced' | 'unverified' | 'duplicate';
}
export interface Management {
  provider: string;
  reachable?: boolean;
  identity_verified?: boolean;
  availability?: 'online' | 'offline' | 'unknown';
  checked_at?: number;
}
export interface DriverAction {id: string; label: string; unit: string}
export interface Driver {id: string; name: string; version: string; revision: string; actions: DriverAction[]}
export interface Hardware {
  serial_drivers?: Driver[];
  providers?: Partial<Record<Action, string>>;
  supported?: boolean;
  controlled_download_supported?: boolean;
  actions?: string[];
  wiring?: Wiring;
  slot_handoff?: boolean;
  management?: Management;
  routes?: Partial<Record<Action, string[]>>;
}
export interface Capability {
  scope: string;
  owner: boolean;
  actions: Action[];
  drivers?: Driver[];
  verifyUSB?: boolean;
  wiring?: Wiring;
  handoff?: boolean;
  management?: Management;
  routes?: Hardware['routes'];
}
export interface Selection {
  view: View & {connectionId: string}; capability: Capability; phase: 'ready' | 'running' | 'failed';
  verifyUSB: boolean;
  status: string; transport: string; taskId: string;
}
export interface FormActions {
  close(selection: Selection): void;
  bind(selection: Selection): void;
  details(selection: Selection): void;
  submit(selection: Selection, action: Action | DriverAction): void;
}


export function customActions(driver: Driver) {
  return driver.actions.filter(item => !actions.some(name => item.id === name));
}

export function canOperate(capability: Capability) {
  return capability.owner || !!capability.actions.length || !!capability.drivers?.some(d => customActions(d).length);
}

// Keep unrelated drivers usable. An absent controller can still have a
// network fallback, but a conflict on the saved USB port must not use it.
export function blockedByController(capability: Capability, action: Action) {
  const state = capability.wiring?.controller_state;
  return capability.routes?.[action]?.[0] === 'esphome-board'
    && (state === 'replaced' || state === 'unverified' || state === 'duplicate');
}

// A board can have an unrelated slot as well as a serial instrument. Keep a
// standard action on its advertised provider, including in the flash dialog.
export function actionDriver(data: Hardware, action: Action): Driver | null | undefined {
  if (data.providers?.[action] !== 'serial-driver') return undefined;
  const matches = data.serial_drivers?.filter(d => d.actions?.some(a => a.id === action));
  return matches?.length === 1 && /^[a-f0-9]{64}$/.test(matches[0].revision) ? matches[0] : null;
}
