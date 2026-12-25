/* Convert the desktop settings form into the collector's connection contract. */
import type {Detection, Setup, Scope, SavedConnection} from './connection';

type Provider = NonNullable<SavedConnection['provider']>;
type Policy = NonNullable<SavedConnection['certificate_policy']>;
type Protocol = Provider | Detection;
export interface Draft {
  protocol: Protocol;
  host: string;
  port: string;
  username: string;
  password: string;
  policy: Policy;
  certificate: string;
  trust: boolean;
  allowAgent: boolean;
  candidate: string;
}
type Configure = Scope & {revision: string; provider: Provider; allow_agent: boolean;
  transport?: Detection; host?: string; port?: number; username?: string; password?: string; reuse_password?: boolean;
  certificate_policy?: Policy | ''; certificate_sha256?: string; trust_certificate?: boolean; candidate_id?: string};

export function isAutomatic(method: Protocol): method is Detection { return method === 'auto' || method === 'usb'; }
export function emptyDraft(): Draft {
  return {protocol:'rdp', host:'', port:'3389', username:'', password:'', policy:'accept',
    certificate:'', trust:true, allowAgent:true, candidate:''};
}
export function credentialTarget(draft: Draft): string {
  return JSON.stringify([draft.protocol, draft.host.trim(), Number(draft.port),
    draft.protocol === 'rdp' ? draft.username : '']);
}

export function fromSetup(setup: Setup): Draft {
  const saved = setup.connection || {};
  const preferUSB = setup.os_family === 'bianbu' || (setup.quick_connect && !setup.hosts?.length);
  const protocol = saved.transport === 'usb' || saved.transport === 'auto' ? saved.transport
    : saved.provider || (setup.auto_detect ? 'auto' : preferUSB ? 'usb' : 'rdp');
  return {protocol, host:saved.host || setup.hosts?.[0] || '', port:String(saved.port || 3389),
    username:saved.username || setup.suggested_user || '', password:'',
    policy:saved.certificate_policy || (saved.certificate_sha256 ? 'pin' : 'accept'),
    certificate:saved.certificate_sha256 || '', trust:true, allowAgent:saved.allow_agent !== false, candidate:''};
}

export function configure(setup: Setup, draft: Draft, scope: Scope): {payload: Configure} | {error: string} {
  const saved = setup.connection || {};
  const base = {...scope, revision:setup.revision, allow_agent:draft.allowAgent};
  if (isAutomatic(draft.protocol)) {
    if (draft.protocol === 'auto' && !setup.auto_detect) return {error:'请刷新页面并重新确认板卡连接'};
    // Keep the previous provider as a hint. The actual protocol is
    // determined by the collector on every automatic connection.
    const provider = (saved.transport === 'usb' || saved.transport === 'auto') && saved.provider ? saved.provider
      : setup.os_family === 'bianbu' ? 'vnc' : 'rdp';
    return {payload:{...base, provider, transport:draft.protocol}};
  }

  const provider = draft.protocol === 'rdp' ? 'rdp' : 'vnc';
  const host = draft.host.trim(), port = Number(draft.port), username = provider === 'rdp' ? draft.username : '';
  const policy = provider === 'rdp' ? draft.policy : '';
  const certificate = policy === 'pin' ? draft.certificate.trim() : '';
  const trust = policy === 'pin' && draft.trust;
  if (policy === 'pin' && !/^[0-9a-f]{64}$/i.test(certificate)) {
    return {error:'RDP 证书指纹必须是完整的 SHA256'};
  }
  const sameHost = saved.provider === provider && saved.host === host && saved.port === port;
  if (certificate && !trust && (!sameHost || (saved.certificate_sha256 || '').toLowerCase() !== certificate.toLowerCase())) {
    return {error:'请核对并确认首次观察到的 RDP 证书指纹'};
  }
  const request: Configure = {...base, provider, host, port, username,
    certificate_policy:policy, certificate_sha256:certificate, trust_certificate:trust};
  if (draft.password) request.password = draft.password;
  else if (sameHost && saved.username === username && saved.password_saved) request.reuse_password = true;
  if (draft.candidate) request.candidate_id = draft.candidate;
  return {payload:request};
}
