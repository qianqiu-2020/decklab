/* Board control intent, capabilities and dialog state. */
export const actions = ['reset', 'enter-download', 'power-on', 'power-off', 'wake'] as const;
export type Action = typeof actions[number];
export interface View {registryDegraded?: boolean; key: string; serial?: string; connectionId?: string}
interface Wiring {name: string; number: number; revision?: string}
export interface Management {
  provider: string;
  reachable?: boolean;
  identity_verified?: boolean;
  availability?: 'online' | 'offline' | 'unknown';
  checked_at?: number;
}
export interface Hardware {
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
  submit(selection: Selection, action: Action): void;
}
