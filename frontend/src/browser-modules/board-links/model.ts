export interface BoardLink {
  state: string;
  label?: string;
  capabilities?: string[];
  location?: string;
  routes?: Record<string, string[]>;
  providers?: string[];
}

export type WireKind = 'serial' | 'adb' | 'flash';
export interface Wire {
  current?: boolean;
  state: string;
  path?: string;
  device?: string;
  attachment?: string;
  mode?: string;
  speed_mbps?: number;
}
export type UsbWiring = Partial<Record<WireKind, Wire>>;

export interface DeviceInfo {
  model?: string;
  serial?: string;
  serial_source?: string;
  identity_status?: string;
  reported_serial?: string;
  hostname?: string;
  ips?: string[];
  sshd?: string;
  ts?: number;
  raw?: string;
}
