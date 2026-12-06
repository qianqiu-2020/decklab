export interface Board {
  key: string;
  serial?: string;
  dev?: string;
  label?: string;
  alive?: boolean;
  connection_id?: string;
}
export interface Access {
  open_access?: boolean;
  default_language?: string;
  mcp_enabled?: boolean;
  mcp_url?: string;
  mcp_error?: string;
  lan_hosts?: string[];
  public_origin?: string;
  dedicated_https?: boolean;
  local_origin?: string;
  share_host_allowed?: boolean;
  share_enabled?: boolean;
  agent_share_enabled?: boolean;
}
export interface ShareLink {path: string; expires_in?: number}
export type GrantRequest = {scope: Scope; serial: string}
  | {scope:'connection'; key: string; connection_id: string};

export type Scope = 'device' | 'all';
export type LocationMode = 'local' | 'lan';
export interface Grant {
  id: string;
  scope: 'all' | 'device' | 'connection';
  serial?: string;
  key?: string;
  connection_id?: string;
  actor: string;
  created: number;
  expires?: number | null;
  revoked?: number | null;
}

export type SelectedBoard = () => Board | null | undefined;
