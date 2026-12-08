import type {Access, LocationMode} from './model';
import {errorText} from './transport';

interface ConnectionAddress {address: string; mode: LocationMode}

export function localOrigin(access: Access) {
  if (access.local_origin) return access.local_origin;
  const url = new URL(window.location.origin);
  url.hostname = '127.0.0.1';
  return url.origin;
}

export function shareOrigin(access: Access) {
  if (access.public_origin) return access.public_origin;
  if (access.dedicated_https) return '';
  const current = access.share_host_allowed &&
    !/^(localhost|127\.0\.0\.1|\[::1\])$/.test(window.location.hostname) ? new URL(window.location.origin) : null;
  if (current?.protocol === 'https:') return current.origin;
  const host = current?.hostname || access.lan_hosts?.[0];
  if (!host) return '';
  const url = current || new URL(localOrigin(access));
  url.hostname = host.includes(':') && !host.startsWith('[') ? '[' + host + ']' : host;
  const port = access.share_https_port;
  if (typeof port === 'number' && Number.isInteger(port) && port >= 1 && port <= 65535) {
    url.protocol = 'https:';
    url.port = String(port);
  }
  return url.origin;
}

function connectionOrigin(access: Access, {address, mode}: ConnectionAddress) {
  if (access.dedicated_https && mode !== 'local' && !access.public_origin)
    throw new Error('请先配置工位对外 HTTPS 地址');
  let url: URL;
  try { url = new URL(address.trim()); }
  catch (_) { throw new Error('服务地址应为 http(s)://上位机:端口'); }
  if (!/^https?:$/.test(url.protocol) || url.username || url.password || url.search || url.hash
      || url.pathname !== '/')
    throw new Error('服务地址应为 http(s)://上位机:端口');
  if (access.public_origin && url.origin !== (mode === 'local' ? localOrigin(access) : access.public_origin))
    throw new Error('请使用管理员配置的工位地址');
  return url.origin;
}

function remoteEndpoint(access: Access, address: ConnectionAddress) {
  const path = access.mcp_url;
  if (!path || path[0] !== '/' || path.slice(0, 2) === '//')
    throw new Error('服务端未提供 MCP 地址，请联系上位机管理员。');
  const origin = connectionOrigin(access, address);
  const endpoint = new URL(path, origin);
  if (endpoint.origin !== origin || endpoint.search || endpoint.hash)
    throw new Error('服务端 MCP 地址无效，请联系上位机管理员。');
  return endpoint.href;
}

export function connection(access: Access, address: ConnectionAddress) {
  if (access.mcp_enabled !== true) return {endpoint:'', error:access.mcp_error || '服务端 MCP 尚未启用，请联系上位机管理员。'};
  try { return {endpoint:remoteEndpoint(access, address), error:''}; }
  catch (error) { return {endpoint:'', error:errorText(error)}; }
}
