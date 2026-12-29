export interface Board {
  key: string;
  serial?: string;
  dev?: string;
  label?: string;
  alive?: boolean;
  connection_id?: string;
}
export interface Access {
  windows_firewall?: import('../windows-firewall').WindowsFirewall;
  open_access?: boolean;
  default_language?: string;
  mcp_enabled?: boolean;
  mcp_url?: string;
  mcp_error?: string;
  lan_hosts?: string[];
  share_local_only?: boolean;
  public_origin?: string;
  share_https_port?: number | null;
  dedicated_https?: boolean;
  local_origin?: string;
  share_host_allowed?: boolean;
  share_enabled?: boolean;
  agent_share_enabled?: boolean;
  collaboration_enabled?: boolean;
  log_share_role?: 'observer' | 'operator';
  managed_auth?: boolean;
  admin_signed_in?: boolean;
  admin_browser_session?: boolean;
  maintenance_browser_session?: boolean;
  case_library_admin?: boolean;
  case_library_owner?: boolean;
  collaborator?: {id: string; name: string; role: Role; delegate: boolean} | null;
}
export type Role = 'observer' | 'operator' | 'maintainer';
export interface ShareLink {path: string; expires_in?: number}
export type GrantRequest = {scope: Scope; serial: string}
  | {scope:'connection'; key: string; connection_id: string};

export type Scope = 'device' | 'all';
export type LocationMode = 'local' | 'lan';
export interface Grant {
  id: string;
  scope: 'all' | 'device' | 'connection' | 'team-cases';
  serial?: string;
  key?: string;
  connection_id?: string;
  actor: string;
  name?: string;
  issuer?: string;
  issuer_name?: string | null;
  role?: Role | 'author' | 'debugger' | '';
  case_code?: string;
  pc_script_sha256?: string;
  created: number;
  expires?: number | null;
  revoked?: number | null;
}

export type SelectedBoard = () => Board | null | undefined;
