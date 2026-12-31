import type {BoardLink, DeviceInfo, UsbWiring} from '../board-links/model';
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
export type Sort = 'status' | 'manual' | 'port';
/** Station-wide aliases keyed by the serial attachment path (by-path). */
export type PortAliases = Readonly<Record<string, string>>;
export interface Filters {query: string; filter: Filter; sort: Sort}
export interface Overview extends Filters {online: number; offline: number; pending: number; canNumber?: boolean}
type InputOwner = TerminalInputLease;
interface PreviousBoard {serial: string; label: string; observed_at: number}
export interface EthernetLink {
  name: string;
  state: 'up' | 'down' | 'disabled' | 'unknown';
  speed_mbps?: number;
}
export interface RuntimeObservation {
  sampled_at: number;
  source: 'adb' | 'ssh' | 'serial';
  ethernet?: EthernetLink[];
}
export interface Board {
  archive_keys?: string[];
  management_mode?: 'board' | 'port';
  registry_degraded?: boolean;
  port_candidate?: PreviousBoard & {others: PreviousBoard[]; reconnected?: boolean; reconnect_ms?: number};
  key: string;
  label?: string;
  attachment_label?: string;
  serial?: string;
  state?: string;
  alive?: boolean;
  probe_mode?: string;
  busy?: boolean;
  capture_paused?: boolean;
  fail_count?: number;
  connection_id?: string;
  by_path?: string;
  last_path?: string;
  port_alias?: string;
  port_addressable?: boolean;
  dev?: string;
  last_dev?: string;
  hostname?: string;
  info?: DeviceInfo;
  identity_error?: string;
  reported_serial?: string;
  needs_provisioning?: boolean;
  controller?: {provider: string; controller_identity?: string} | null;
  input_owner?: InputOwner | null;
  serial_input_owner?: InputOwner | null;
  session_counts?: Partial<Record<'adb' | 'ssh' | 'desktop' | 'transfer', number>>;
  desktop_activity?: Pick<InputOwner, 'actor' | 'client_id'> & {
    mode: 'control' | 'view' | 'connected' | 'busy';
    transport?: string;
    provider?: string;
  };
  transfer_activity?: Pick<InputOwner, 'actor' | 'client_id' | 'channel'>;
  task_busy?: boolean;
  task_activity?: {
    exclusive: boolean;
    recovery: boolean;
    paths?: Partial<Record<'serial' | 'adb' | 'ssh' | 'desktop' | 'flash' | 'transfer' | 'control',
      'running' | 'queued' | 'held' | 'recovery'>> | null;
  };
  session_active?: boolean;
  operation?: {kind?: string};
  channel_owners?: ChannelOwners;
  extension_channels?: import('../extension-channels/model').ChannelSummary[];
  extension_blocks?: string[];
  management?: {reachable: boolean; power_state?: string};
  management_observation?: DeviceBmcObservation;
  flash_connected?: boolean;
  flash_mode?: string;
  flash_mode_current?: string;
  flash_last_seen?: number;
  last_health_check?: number;
  serial_conflict?: import('./serial-conflict').SerialConflict;
  serial_health?: {status?: string; reason?: string; last_attempt?: number; last_success?: number;
    no_rx_since?: number; wiring_hint?: string; wiring_off?: number};
  rescue_note?: string;
  log_error?: string;
  usb_wiring?: UsbWiring;
  links?: Record<string, BoardLink>;
  recent_output?: {text?: string; at?: number; archived?: boolean}[];
  last_line?: string;
  bytes?: number;
  last_rx?: number;
  capture_started?: number;
  capture_events?: CaptureEvent[];
  runtime_observation?: RuntimeObservation;
  system_usage?: DeviceUsage;
}
export interface CaptureEvent {
  event: string;
  at: number;
  reconnect_ms?: number;
  disconnected_at?: number;
  connection_id?: string;
  received?: number;
  from?: number;
  to?: number;
}
export interface SerialWarning {chip: string; port: string; brltty_rule?: boolean; platform?: string}
export interface DeviceReply {
  extension_channels_enabled?: boolean;
  server_time?: number;
  registry_degraded?: boolean;
  devices?: Board[];
  storage?: {warning?: boolean; available?: boolean};
  usb_serial_warnings?: SerialWarning[];
}
export interface TerminalView {
  key: string;
  serial?: string;
  connectionId?: string;
  byPath?: string;
  registryDegraded?: boolean;
  ownerPending?: boolean | 'stale';
  inputOwner?: InputOwner | null;
  channelOwners?: ChannelOwners;
}
