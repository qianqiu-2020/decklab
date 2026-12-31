import {shareOrigin, shareUnavailable} from './address';
import {roles} from './collaboration';
import type {Access, Scope, SelectedBoard, ShareLink} from './model';
import {copyShareText, errorText, reply} from './transport';

export function createPageSharing(access: () => Access, accessLoaded: () => boolean, selected: SelectedBoard,
    openAgent: (scope: Scope) => void, openCollaboration: (target?: string) => void) {
  const {h, render, Fragment} = window.preact;
  const {byId} = window.DeckLabUI;
  const siteStatus = byId('share-status'), deviceStatus = byId('device-share-status');
  const platformActions = byId('web-share-platform-controls');
  const deviceAction = byId('web-share-device-control');
  const agentAction = byId('web-share-agent-control');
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
    const member = access().collaborator;
    const memberRole = member && (window.DeckLabI18n?.translate?.(roles[member.role]) ?? roles[member.role]);
    render(member ? h('span', {className:'collaboration-access'},
      h('span', {'data-i18n-ignore':true}, member.name), ' · ' + memberRole) : h(ShareLinkStatus, feedback.site), siteStatus);
    render(h(ShareLinkStatus, feedback.device), deviceStatus);
    const page = canPageShare(), busy = !!pendingPage;
    const agent = !!access().agent_share_enabled;
    const collaboration = !!access().collaboration_enabled;
    const noAgent = '当前访问凭证无权生成 Agent 授权';
    render(h(Fragment, null,
      shareButton('b-share', 'link', collaboration ? '管理协作与授权' : '网页链接（全部设备）',
        '管理工位协作者和授权', !page, busy || !page, () => {
          if (collaboration) openCollaboration(); else void sharePage('site');
        }),
      shareButton('b-agent-share-all', 'robot', 'AI 授权（全部设备）',
        agent ? '默认授权全部设备，可在授权范围中更改' : noAgent, collaboration || !agent, !agent, () => openAgent('all')),
      access().managed_auth && !access().admin_signed_in && shareButton('b-admin-sign-in', 'lock', '管理员登录',
        '管理员登录', false, false, () => window.location.assign('/login')),
      (access().maintenance_browser_session || access().managed_auth && access().admin_browser_session) && h('form', {method:'post', action:'/logout'},
        h('button', {type:'submit'}, access().maintenance_browser_session ? '退出板卡维护' : '退出管理员登录'))),
    platformActions);
    render(shareButton('b-device-share', 'link', collaboration ? '邀请协作者打开此设备' : '此设备链接（全站权限）',
      page ? '链接默认打开此设备；网页授权适用于工位全部设备' : '当前凭证无权创建网页分享链接',
      !accessLoaded(), busy || !page, () => {
        const board = selected();
        if (collaboration) { if (board) openCollaboration(board.serial || board.key); }
        else void sharePage('device');
      }), deviceAction);
    render(shareButton('b-agent-share', 'robot', 'AI 接入',
      agent ? '复用工位授权并复制当前设备的任务提示' : noAgent, false, !agent, () => openAgent('device')), agentAction);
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
      if (!lan) throw new Error(shareUnavailable(access(), '未发现局域网 IP，请先确认上位机已连接局域网'));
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
