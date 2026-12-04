// Same-origin Web links and Streamable HTTP grants.
const deckLabSharing = (function (browser: Window) {
  'use strict';

  interface Board {
    key: string;
    serial?: string;
    dev?: string;
    label?: string;
    alive?: boolean;
    connection_id?: string;
  }
  interface Access {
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
  interface Grant {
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
  interface ShareLink {path: string; expires_in?: number}
  type Scope = 'device' | 'all';
  type LocationMode = 'local' | 'lan';
  type GrantRequest = {scope: Scope; serial: string}
    | {scope:'connection'; key: string; connection_id: string};
  type SelectChange = import('preact').TargetedEvent<HTMLSelectElement>;
  type AddressChange = import('preact').TargetedEvent<HTMLInputElement>;
  interface View {
    board: Board | null;
    scope: Scope;
    mode: LocationMode;
    address: string;
    notice: string;
    grants: Grant[] | null;
    listError: string;
    grantRequest: number;
    revoking: Set<string>;
    creating: boolean;
    issued: {token: string; id: string} | null;
    endpointField?: HTMLInputElement | null;
    configField?: HTMLTextAreaElement | null;
  }

  const global = browser as Window & {
    DeckLabShareSelection?: () => Board | null;
    DeckLabI18n: Window['DeckLabI18n'] & {setDefaultLocale?(locale?: string): void};
  };
  const {h, render, Fragment} = global.preact;
  const doc = global.document;
  const siteStatus = doc.getElementById('share-status') as HTMLElement;
  const deviceStatus = doc.getElementById('device-share-status') as HTMLElement;
  const host = doc.getElementById('agent-share-dialog') as HTMLDialogElement | null;
  if (!host) return;
  const dialog = host;
  if (dialog.firstChild) dialog.textContent = '';
  const platformActions = shareSlot('web-share-platform-controls', 'b-share', 'b-agent-share-all');
  const deviceAction = shareSlot('web-share-device-control', 'b-device-share');
  const agentAction = shareSlot('web-share-agent-control', 'b-agent-share');
  let access: Access = {};
  let accessLoaded = false;
  let view: View | null = null;
  type PageScope = 'site' | 'device';
  interface PageRequest {source: PageScope; board: string; target?: string}
  type PageFeedback = {text: string; url?: string};
  let pendingPage: PageRequest | null = null;
  let deviceSelection = selectedIdentity();
  const feedback: Record<PageScope, PageFeedback> = {site:{text:''}, device:{text:''}};

  function shareSlot(id: string, ...legacyIds: [string, ...string[]]) {
    const current = doc.getElementById(id);
    if (current) return current;
    const old = legacyIds.map(name => doc.getElementById(name)!);
    const slot = doc.createElement('span');
    slot.id = id;
    slot.style.display = 'contents';
    old[0].parentNode?.insertBefore(slot, old[0]);
    old.forEach(button => button.remove());
    return slot;
  }

  function selectedIdentity(board = global.DeckLabShareSelection?.()) {
    return board ? JSON.stringify([board.key, board.serial || '', board.connection_id || '']) : '';
  }

  const unavailable = '服务端 MCP 尚未启用，请联系上位机管理员。';

  function errorText(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }

  async function reply<T>(response: Response, error: string) {
    let result: unknown;
    try { result = await response.json(); }
    catch (_) { throw new Error(error); }
    if (!result || typeof result !== 'object' || Array.isArray(result)) throw new Error(error);
    const data = result as T & {error?: string};
    if (!response.ok) throw new Error(data.error || error);
    return data;
  }

  function localUrl() {
    if (access.local_origin) return access.local_origin;
    const url = new URL(global.location.origin);
    url.hostname = '127.0.0.1';
    return url.origin;
  }

  function lanUrl() {
    if (access.public_origin) return access.public_origin;
    if (access.dedicated_https) return '';
    if (access.share_host_allowed && !/^(localhost|127\.0\.0\.1|\[::1\])$/.test(global.location.hostname))
      return global.location.origin;
    const host = access.lan_hosts?.[0];
    if (!host) return '';
    const url = new URL(localUrl());
    url.hostname = host.includes(':') && !host.startsWith('[') ? '[' + host + ']' : host;
    return url.origin;
  }

  global.DeckLabPageShareOrigin = lanUrl;

  function baseUrl(current: View) {
    if (access.dedicated_https && current.mode !== 'local' && !access.public_origin)
      throw new Error('请先配置工位对外 HTTPS 地址');
    let url: URL;
    try { url = new URL(current.address.trim()); }
    catch (_) { throw new Error('服务地址应为 http(s)://上位机:端口'); }
    if (!/^https?:$/.test(url.protocol) || url.username || url.password || url.search || url.hash
        || url.pathname !== '/')
      throw new Error('服务地址应为 http(s)://上位机:端口');
    if (access.public_origin && url.origin !== (current.mode === 'local' ? localUrl() : access.public_origin))
      throw new Error('请使用管理员配置的工位地址');
    return url.origin;
  }

  function remoteEndpoint(current: View) {
    const path = access.mcp_url;
    if (!path || path[0] !== '/' || path.slice(0, 2) === '//')
      throw new Error('服务端未提供 MCP 地址，请联系上位机管理员。');
    const origin = baseUrl(current);
    const endpoint = new URL(path, origin);
    if (endpoint.origin !== origin || endpoint.search || endpoint.hash)
      throw new Error('服务端 MCP 地址无效，请联系上位机管理员。');
    return endpoint.href;
  }

  function connection(current: View) {
    if (access.mcp_enabled !== true) return {endpoint:'', error:access.mcp_error || unavailable};
    try { return {endpoint:remoteEndpoint(current), error:''}; }
    catch (error) { return {endpoint:'', error:errorText(error)}; }
  }

  function configText(current: View, endpoint: string) {
    return current.issued && endpoint ? JSON.stringify({mcpServers:{decklab:{
      type:'http', url:endpoint, headers:{Authorization:'Bearer ' + current.issued.token},
    }}}, null, 2) : '';
  }

  function deviceGrant(board: Board | null): GrantRequest | undefined {
    if (board?.serial) return {scope:'device', serial:board.serial};
    if (board?.alive && board.key && board.connection_id)
      return {scope:'connection', key:board.key, connection_id:board.connection_id};
  }

  function grantHint(current: View) {
    const board = current.board;
    let text = '允许访问当前和今后接入的全部设备。';
    if (current.scope === 'device') {
      text = board?.serial ? '仅允许访问 ' + board.label + '（SN ' + board.serial + '）；设备改标签后仍绑定此序列号。'
        : board?.alive && board.connection_id ? '仅允许访问当前串口连接 ' + (board.label || board.dev || board.key)
          + '；无需识别设备。拔插、准备换板或采集器重启后须重新授权。'
          : '请选择一个已识别设备或在线串口连接。';
    }
    return text + (access.open_access ? ' 当前网页允许免登录访问，MCP 调用仍需令牌。' : '');
  }

  function visible(current: View) { return view === current && dialog.open; }

  function paint(current: View) {
    if (view === current) render(h(AgentSharing, {current}), dialog);
  }

  function announce(current: View, text: string) {
    if (!visible(current)) return;
    current.notice = text;
    paint(current);
  }

  async function clipboard(text: string, current: ()=>boolean, source?: HTMLInputElement | HTMLTextAreaElement | null) {
    if (!current()) return;
    if (global.navigator.clipboard?.writeText) {
      try { await global.navigator.clipboard.writeText(text); return; }
      catch (_) { /* HTTP and denied browser permissions use native selection. */ }
    }
    // A rejected Clipboard API call may outlive its original grant or dialog.
    if (!current()) return;
    const target = source || doc.createElement('textarea');
    if (!source) {
      target.value = text;
      Object.assign(target.style, {position:'fixed', left:'0', top:'0'});
      doc.body.appendChild(target);
    }
    try {
      target.focus();
      target.select();
      if (!doc.execCommand('copy')) throw new Error('clipboard unavailable');
    } finally {
      if (!source) { target.value = ''; target.remove(); }
    }
  }

  function chooseAddress(current: View, mode: LocationMode) {
    current.mode = mode;
    current.address = mode === 'lan' ? lanUrl() : localUrl();
    current.notice = current.address ? '' : access.dedicated_https ? '请先配置工位对外 HTTPS 地址'
      : '未发现局域网地址，请在下方填写上位机 IP。';
    paint(current);
  }

  async function loadGrants(current: View) {
    if (!visible(current)) return;
    const id = ++current.grantRequest;
    const active = () => visible(current) && id === current.grantRequest;
    try {
      const result = await reply<{grants: Grant[]}>(
        await global.fetch('/api/agent-grants', {cache:'no-store'}), '读取授权失败');
      if (!active()) return;
      current.grants = result.grants;
      current.listError = '';
      paint(current);
    } catch (error) {
      if (!active()) return;
      current.listError = '读取授权失败：' + errorText(error);
      paint(current);
    }
  }

  async function revoke(current: View, grant: Grant) {
    if (!visible(current) || grant.revoked || current.revoking.has(grant.id)) return;
    current.revoking.add(grant.id);
    paint(current);
    try {
      const response = await global.fetch('/api/agent-revoke', {method:'POST',
        headers:{'Content-Type':'application/json'}, body:JSON.stringify({id:grant.id})});
      const result = await reply<{sessions_closed: boolean}>(response, '撤销失败');
      if (!visible(current)) return;
      if (current.issued?.id === grant.id) current.issued = null;
      announce(current, result.sessions_closed ? '授权已撤销，相关终端会话已关闭'
        : '授权已撤销；若 collector 暂不可用，请稍后关闭遗留终端会话');
      await loadGrants(current);
    } catch (error) {
      announce(current, errorText(error));
    } finally {
      current.revoking.delete(grant.id);
      paint(current);
    }
  }

  async function issue(current: View) {
    const request = current.scope === 'all' ? {scope:'all', serial:''} : deviceGrant(current.board);
    if (!visible(current) || !request || !connection(current).endpoint || current.creating || current.issued) return;
    current.creating = true;
    announce(current, '正在生成授权…');
    try {
      const response = await global.fetch('/api/agent-share', {method:'POST',
        headers:{'Content-Type':'application/json'}, body:JSON.stringify(request)});
      const result = await reply<{token: string; grant: Grant}>(response, '授权失败');
      if (!visible(current)) return;
      if (!result.token || !result.grant?.id) throw new Error('授权失败');
      current.issued = {token:result.token, id:result.grant.id};
      paint(current);
      const text = configText(current, connection(current).endpoint);
      if (text) {
        const active = () => visible(current) && configText(current, connection(current).endpoint) === text;
        try {
          await clipboard(text, active, current.configField);
          if (active()) announce(current, '已复制接入配置；令牌只显示这一次');
        } catch (_) {
          if (active()) announce(current, '已生成；请点击“再次复制”或手动复制下方文本');
        }
      } else announce(current, '授权已生成；请修正连接地址后复制配置。');
      await loadGrants(current);
    } catch (error) {
      announce(current, '生成失败：' + errorText(error));
    } finally {
      current.creating = false;
      paint(current);
    }
  }

  async function copyAgent(current: View, config: boolean) {
    const endpoint = connection(current).endpoint;
    const value = config ? configText(current, endpoint) : endpoint;
    if (!visible(current) || !value) return;
    const field = config ? current.configField : current.endpointField;
    const active = () => visible(current) && (config ? current.configField : current.endpointField)?.value === value;
    try {
      await clipboard(value, active, field);
      if (active()) announce(current, config ? '接入配置已复制' : 'MCP 地址已复制');
    } catch (_) {
      if (!active()) return;
      field?.focus();
      field?.select();
      announce(current, config ? '请手动复制选中的接入配置' : '请手动复制选中的 MCP 地址');
    }
  }

  function grantLabel(grant: Grant) {
    const identify = grant.scope === 'all' ? '全部设备' : grant.scope === 'connection'
      ? '串口连接 ' + (grant.key || '') + ' · ' + (grant.connection_id || '').slice(0, 12) : 'SN ' + (grant.serial || '');
    const lifetime = grant.revoked ? ' · 已撤销' : grant.expires
      ? ' · 有效期至 ' + new Date(grant.expires * 1000).toLocaleString('zh-CN') : ' · 不限期';
    return identify + ' · ' + grant.actor + ' · ' + new Date(grant.created * 1000).toLocaleString('zh-CN') + lifetime;
  }

  function GrantRows({current}: {current: View}) {
    return h('div', {id:'agent-share-grants', className:'agent-share-grants'},
      current.listError || (current.grants?.length === 0 ? '尚无 Agent 授权' : current.grants?.map(grant =>
        h('div', {key:grant.id, className:'agent-grant' + (grant.revoked ? ' revoked' : '')},
          h('span', null, grantLabel(grant)),
          !grant.revoked && h('button', {type:'button', disabled:current.revoking.has(grant.id),
            onClick:() => { void revoke(current, grant); }}, '撤销')))));
  }

  function AgentSharing({current}: {current: View}) {
    const {endpoint, error} = connection(current);
    const config = configText(current, endpoint);
    const createDisabled = !endpoint || current.creating || !!current.issued
      || current.scope === 'device' && !deviceGrant(current.board);
    return h(Fragment, null,
      h('div', {className:'agent-share-head'},
        h('div', null, h('strong', {id:'agent-share-title'}, 'AI 授权'), h('small', null, '生成独立令牌；默认不限期，可随时撤销')),
        h('button', {type:'button', id:'agent-share-close', onClick:() => { dismiss(); dialog.close(); }}, '关闭')),
      h('p', {id:'agent-share-hint'}, grantHint(current)),
      h('div', {className:'agent-share-fields'},
        h('label', null, '授权范围',
          h('select', {id:'agent-share-scope', value:current.scope, disabled:current.creating,
            onChange:(event: SelectChange) => {
              if (current.creating) { event.currentTarget.value = current.scope; return; }
              current.scope = event.currentTarget.value === 'device' ? 'device' : 'all';
              current.issued = null;
              announce(current, '');
            }}, h('option', {value:'device'}, '当前设备'), h('option', {value:'all'}, '全部设备'))),
        h('label', null, '连接位置',
          h('select', {id:'agent-share-address-mode', value:current.mode, onChange:(event: SelectChange) => {
            chooseAddress(current, event.currentTarget.value === 'local' ? 'local' : 'lan');
          }}, h('option', {value:'local'}, '本机'), h('option', {value:'lan'}, access.public_origin ? '工位对外地址' : '局域网'))),
        h('label', null, 'Agent 可访问的服务地址', h('input', {id:'agent-share-url', type:'url', spellcheck:false,
          placeholder:'http://上位机IP:8898', value:current.address, readOnly:!!(access.public_origin || access.dedicated_https),
          onInput:(event: AddressChange) => { current.address = event.currentTarget.value; paint(current); }}))),
      h('p', null, '在客户端选择 Streamable HTTP，填入下方地址。生成授权后，将配置中的 Bearer 令牌保存到客户端凭据设置。'),
      h('div', {className:'agent-share-endpoint'},
        h('label', {className:'agent-share-launcher'}, 'MCP 服务地址',
          h('input', {id:'agent-share-endpoint', type:'url', readOnly:true, spellcheck:false, 'data-i18n-ignore':'',
            value:endpoint, ref:(node: HTMLInputElement | null) => { current.endpointField = node; }})),
        h('button', {type:'button', id:'agent-share-copy-endpoint', disabled:!endpoint,
          onClick:() => { void copyAgent(current, false); }}, '复制地址')),
      h('p', {id:'agent-share-mcp-status', role:'status', hidden:!error}, error),
      h('div', {className:'agent-share-actions'},
        h('button', {className:'pri', type:'button', id:'agent-share-create', hidden:!!current.issued, disabled:createDisabled,
          onClick:() => { void issue(current); }}, '生成并复制'),
        h('button', {className:'pri', type:'button', id:'agent-share-copy', hidden:!current.issued, disabled:!config,
          onClick:() => { void copyAgent(current, true); }}, '再次复制'),
        h('span', {id:'agent-share-status', role:'status'}, current.notice)),
      h('textarea', {id:'agent-share-text', hidden:!config, readOnly:true, spellcheck:false,
        'aria-label':'Agent 接入配置', 'data-i18n-ignore':'', value:config,
        ref:(node: HTMLTextAreaElement | null) => { current.configField = node; }}),
      h('div', {className:'agent-share-head agent-share-list-head'},
        h('strong', null, '全站已有授权'),
        h('button', {id:'agent-share-refresh', type:'button', onClick:() => { void loadGrants(current); }}, '刷新')),
      h(GrantRows, {current}));
  }

  function dismiss() {
    if (!view) return;
    view.issued = null;
    if (view.configField) view.configField.value = '';
    view = null;
    render(null, dialog);
  }

  function openAgent(scope: Scope) {
    if (dialog.open || !access.agent_share_enabled) return;
    dismiss();
    const board = global.DeckLabShareSelection?.();
    const current: View = {board:board ? {...board} : null, scope, mode:'local', address:'', notice:'',
      grants:null, listError:'', grantRequest:0, revoking:new Set(), creating:false, issued:null};
    view = current;
    chooseAddress(current, access.dedicated_https || lanUrl() ? 'lan' : 'local');
    dialog.showModal();
    void loadGrants(current);
  }

  function canPageShare() { return !!(access.open_access || access.share_enabled); }

  function selectLink(field: HTMLInputElement | null) {
    if (field) { field.focus(); field.select(); }
  }

  function ShareLinkStatus({text, url}: PageFeedback) {
    return h(Fragment, null, text, url && h('input', {
      key:url, id:'share-link-copy', type:'url', readOnly:true, autoComplete:'off', spellcheck:false,
      'aria-label':'请手动复制文本框中的内容。', 'data-i18n-ignore':'', value:url, ref:selectLink,
    }));
  }

  function shareButton(id: string, icon: string, label: string, title: string, hidden: boolean,
      disabled: boolean, onClick: () => void) {
    return h('button', {id, type:'button', title, hidden, disabled, onClick},
      h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + icon})), label);
  }

  function paintPageShare() {
    render(h(ShareLinkStatus, feedback.site), siteStatus);
    render(h(ShareLinkStatus, feedback.device), deviceStatus);
    const page = canPageShare(), busy = !!pendingPage;
    const agent = !!access.agent_share_enabled;
    const noAgent = '当前访问凭证无权生成 Agent 授权';
    render(h(Fragment, null,
      shareButton('b-share', 'link', '网页链接（全部设备）', '创建可访问全部设备的网页链接',
        !page, busy || !page, () => { void sharePage('site'); }),
      shareButton('b-agent-share-all', 'robot', 'AI 授权（全部设备）',
        agent ? '默认授权全部设备，可在授权范围中更改' : noAgent, false, !agent, () => openAgent('all'))),
    platformActions);
    render(shareButton('b-device-share', 'link', '此设备链接（全站权限）',
      page ? '链接默认打开此设备；网页授权仍可访问全部设备' : '当前凭证无权创建网页分享链接',
      !accessLoaded, busy || !page, () => { void sharePage('device'); }), deviceAction);
    render(shareButton('b-agent-share', 'robot', 'AI 接入',
      agent ? '默认仅授权此设备，可在授权范围中更改' : noAgent, false, !agent, () => openAgent('device')), agentAction);
  }

  function selectionChanged() {
    const board = selectedIdentity();
    if (deviceSelection === board) return;
    deviceSelection = board;
    feedback.device = {text:''};
    if (pendingPage?.source === 'device') pendingPage = null;
    paintPageShare();
  }

  function linkNotice(copied: boolean, open: boolean, lifetime?: number) {
    if (open) return copied ? '工位链接已复制' : '工位链接已生成';
    if (lifetime && Number.isFinite(lifetime) && lifetime > 0 && lifetime !== 86400) {
      return (copied ? '链接已复制' : '链接已生成') + ' · 有效期至 ' + new Date(Date.now() + lifetime * 1000).toLocaleString('zh-CN');
    }
    return copied ? '链接已复制，24 小时有效' : '链接已生成，24 小时有效';
  }

  async function sharePage(source: PageScope) {
    selectionChanged();
    if (!canPageShare() || pendingPage) return;
    const board = source === 'device' ? global.DeckLabShareSelection?.() : null;
    const target = board?.serial || board?.key;
    if (source === 'device' && !target) return;
    const request: PageRequest = {source, target, board:selectedIdentity(board)};
    const current = () => pendingPage === request &&
      (request.source === 'site' || selectedIdentity() === request.board);
    const open = !!access.open_access;
    pendingPage = request;
    feedback.site = {text:''};
    feedback.device = {text:''};
    feedback[source] = {text:'正在创建分享链接…'};
    paintPageShare();
    try {
      const lan = lanUrl();
      if (!lan) throw new Error(access.dedicated_https ? '请先配置工位对外 HTTPS 地址'
        : '未发现局域网 IP，请先确认上位机已连接局域网');
      let url = new URL('/', lan), lifetime: number | undefined;
      if (!open) {
        const result = await reply<ShareLink>(await global.fetch('/api/share-link', {method:'POST'}), '创建失败');
        if (!current()) return;
        if (typeof result.path !== 'string' || !/^\/share\/[A-Za-z0-9_.-]+$/.test(result.path)) throw new Error('创建失败');
        url = new URL(result.path, lan);
        if (url.pathname !== result.path) throw new Error('创建失败');
        lifetime = result.expires_in;
      }
      if (!current()) return;
      if (request.target) url.hash = 'device=' + encodeURIComponent(request.target);
      try {
        await clipboard(url.href, current);
        if (current()) feedback[source] = {text:linkNotice(true, open, lifetime)};
      } catch (_) {
        if (current()) feedback[source] = {text:linkNotice(false, open, lifetime), url:url.href};
      }
    } catch (error) {
      if (current()) feedback[source] = {text:'分享失败：' + errorText(error)};
    } finally {
      if (pendingPage === request) {
        if (!current()) feedback[source] = {text:''};
        pendingPage = null;
        paintPageShare();
      }
    }
  }

  dialog.addEventListener('close', () => { if (!dialog.open) dismiss(); });

  async function loadAccess() {
    try {
      access = await reply<Access>(await global.fetch('/api/access', {cache:'no-store'}), '读取授权失败');
      accessLoaded = true;
      global.DeckLabI18n?.setDefaultLocale?.(access.default_language);
      if (view) paint(view);
    } catch (_) {
      access = {};
      accessLoaded = false;
    }
    paintPageShare();
  }
  const registered = {selectionChanged};
  Object.assign(global, {DeckLabSharing:registered});
  paintPageShare();
  void loadAccess();
  return registered;
})(window);
