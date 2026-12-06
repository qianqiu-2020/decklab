import {shareOrigin} from './address';
import type {Access, Scope, SelectedBoard, ShareLink} from './model';
import {copyShareText, errorText, reply} from './transport';

function shareSlot(id: string, ...legacyIds: [string, ...string[]]) {
  const current = document.getElementById(id);
  if (current) return current;
  const old = legacyIds.map(name => document.getElementById(name)!);
  const slot = document.createElement('span');
  slot.id = id;
  slot.style.display = 'contents';
  old[0].parentNode?.insertBefore(slot, old[0]);
  old.forEach(button => button.remove());
  return slot;
}

export function createPageSharing(access: () => Access, accessLoaded: () => boolean, selected: SelectedBoard,
    openAgent: (scope: Scope) => void) {
  const {h, render, Fragment} = window.preact;
  const {document} = window;
  const siteStatus = document.getElementById('share-status') as HTMLElement;
  const deviceStatus = document.getElementById('device-share-status') as HTMLElement;
  const platformActions = shareSlot('web-share-platform-controls', 'b-share', 'b-agent-share-all');
  const deviceAction = shareSlot('web-share-device-control', 'b-device-share');
  const agentAction = shareSlot('web-share-agent-control', 'b-agent-share');
  type PageScope = 'site' | 'device';
  interface PageRequest {source: PageScope; board: string; target?: string}
  type PageFeedback = {text: string; url?: string};
  let pendingPage: PageRequest | null = null;
  let deviceSelection = selectedIdentity();
  const feedback: Record<PageScope, PageFeedback> = {site:{text:''}, device:{text:''}};

  function selectedIdentity(board = selected()) {
    return board ? JSON.stringify([board.key, board.serial || '', board.connection_id || '']) : '';
  }

  function canPageShare() { return !!(access().open_access || access().share_enabled); }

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
    const agent = !!access().agent_share_enabled;
    const noAgent = '当前访问凭证无权生成 Agent 授权';
    render(h(Fragment, null,
      shareButton('b-share', 'link', '网页链接（全部设备）', '创建可访问全部设备的网页链接',
        !page, busy || !page, () => { void sharePage('site'); }),
      shareButton('b-agent-share-all', 'robot', 'AI 授权（全部设备）',
        agent ? '默认授权全部设备，可在授权范围中更改' : noAgent, false, !agent, () => openAgent('all'))),
    platformActions);
    render(shareButton('b-device-share', 'link', '此设备链接（全站权限）',
      page ? '链接默认打开此设备；网页授权仍可访问全部设备' : '当前凭证无权创建网页分享链接',
      !accessLoaded(), busy || !page, () => { void sharePage('device'); }), deviceAction);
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
    const board = source === 'device' ? selected() : null;
    const target = board?.serial || board?.key;
    if (source === 'device' && !target) return;
    const request: PageRequest = {source, target, board:selectedIdentity(board)};
    const current = () => pendingPage === request &&
      (request.source === 'site' || selectedIdentity() === request.board);
    const open = !!access().open_access;
    pendingPage = request;
    feedback.site = {text:''};
    feedback.device = {text:''};
    feedback[source] = {text:'正在创建分享链接…'};
    paintPageShare();
    try {
      const lan = shareOrigin(access());
      if (!lan) throw new Error(access().dedicated_https ? '请先配置工位对外 HTTPS 地址'
        : '未发现局域网 IP，请先确认上位机已连接局域网');
      let url = new URL('/', lan), lifetime: number | undefined;
      if (!open) {
        const result = await reply<ShareLink>(await window.fetch('/api/share-link', {method:'POST'}), '创建失败');
        if (!current()) return;
        if (typeof result.path !== 'string' || !/^\/share\/[A-Za-z0-9_.-]+$/.test(result.path)) throw new Error('创建失败');
        url = new URL(result.path, lan);
        if (url.pathname !== result.path) throw new Error('创建失败');
        lifetime = result.expires_in;
      }
      if (!current()) return;
      if (request.target) url.hash = 'device=' + encodeURIComponent(request.target);
      try {
        await copyShareText(url.href, current);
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

  return {paint:paintPageShare, selectionChanged, accessChanged() {
    if (!canPageShare()) {
      pendingPage = null;
      feedback.site = {text:''};
      feedback.device = {text:''};
    }
    paintPageShare();
  }};
}
