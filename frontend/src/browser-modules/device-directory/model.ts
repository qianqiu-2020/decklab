import type {DeviceUsage} from './usage-model';

interface DeviceBmcObservation {
  provider: 'bmc';
  reachable: boolean;
  identity_verified: boolean;
  availability: 'online' | 'offline' | 'unknown';
}

export type ById = (id: string) => HTMLElement;
export type BrowserFetch = typeof window.fetch;
export type Translate = (label: string) => string;
export type Filter = 'all' | 'active' | 'pending' | 'online' | 'offline';
export type Sort = 'status' | 'manual';
export interface Filters {query: string; filter: Filter; sort: Sort}
export interface Overview extends Filters {online: number; offline: number; pending: number}
export interface Info {
  ts?: number;
  serial_source?: string;
  identity_status?: string;
  ips?: string[];
}
type InputOwner = TerminalInputLease;
interface Wire {state: string; path?: string; device?: string; attachment?: string; mode?: string; speed_mbps?: number}
type Wiring = Partial<Record<'serial' | 'adb' | 'flash', Wire>>;
interface Link {state: string; label?: string; capabilities?: string[]; location?: string}
export interface Board {
  key: string;
  label?: string;
  attachment_label?: string;
  serial?: string;
  state?: string;
  alive?: boolean;
  connection_id?: string;
  by_path?: string;
  last_path?: string;
  dev?: string;
  last_dev?: string;
  hostname?: string;
  info?: Info;
  identity_error?: string;
  reported_serial?: string;
  needs_provisioning?: boolean;
  controller?: {provider: string} | null;
  input_owner?: InputOwner | null;
  management?: {reachable: boolean; power_state?: string};
  management_observation?: DeviceBmcObservation;
  flash_connected?: boolean;
  flash_mode?: string;
  flash_last_seen?: number;
  last_health_check?: number;
  serial_health?: {status?: string; reason?: string; last_success?: number};
  rescue_note?: string;
  log_error?: string;
  usb_wiring?: Wiring;
  links?: Record<string, Link>;
  recent_output?: {text?: string; at?: number; archived?: boolean}[];
  last_line?: string;
  last_rx?: number;
  system_usage?: DeviceUsage;
}
export interface SerialWarning {chip: string; port: string; brltty_rule?: boolean}
export interface DeviceReply {
  devices?: Board[];
  storage?: {warning?: boolean; available?: boolean};
  usb_serial_warnings?: SerialWarning[];
}
export interface TerminalView {
  key: string;
  serial?: string;
  connectionId?: string;
  byPath?: string;
  ownerPending?: boolean;
  inputOwner?: InputOwner | null;
}
