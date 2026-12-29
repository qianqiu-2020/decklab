import {firewallNotice} from '../windows-firewall';
import {shareOrigin, shareUnavailable} from './address';
import type {Access, Role} from './model';
import {copyShareText, errorText, reply} from './transport';

interface Member {id: string; name: string; role: Role; delegate: boolean; created: number; expires: number; revoked?: number | null}
export const roles: Record<Role, string> = {observer:'旁观者', operator:'操作者', maintainer:'维护者'};
export const caseGrantNotice = '维护者可以修改团队用例和本地用例。即使只授权一块板，上位机脚本也会直接在工位执行，请仅授予可信人员或客户端。';
export const stationGrantNotice = '全部设备的维护者令牌可批量执行命令、刷机、切换接口管理模式、修改本地用例和管理 TitanX 板卡接入。';
const summaries: Record<Role, string> = {
  observer:'查看设备、终端、桌面预览和日志。',
  operator:'可创建 ADB、SSH 和桌面会话，使用串口、板控和文件传输。',
  maintainer:'包含操作权限，并可读取存储、上传镜像、刷机和内存启动。',
};

async function changeMembership(body: object) {
  return reply<{members?: Member[]; member?: Member; path?: string}>(await window.fetch('/api/collaborators', {
    method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(body),
  }), '无法保存协作权限');
}

export type LogRole = NonNullable<Access['log_share_role']>;

export async function inviteLogReader(role: LogRole, board: string, offset: number) {
  const ttl = 7 * 86400;
  const name = '日志分享 · ' + Array.from(board).slice(0, 36).join('') + ' · ' + offset;
  const {path, member} = await changeMembership({action:'invite', name, role, delegate:false, ttl});
  if (!path || !/^\/share\/member-[A-Za-z0-9_-]+$/.test(path) || !member || member.role !== role
      || member.delegate !== false || member.revoked != null || member.expires - member.created !== ttl) {
    throw new Error('无法核实日志分享权限');
  }
  return path;
}

export function createCollaboration(dialog: HTMLDialogElement, access: () => Access, openAgent: () => void) {
  const {h, render, Fragment} = window.preact;
  let members: Member[] = [], generation = 0, busy = false, notice = '', link = '', board = '';
  let editing: Member | undefined, name = '', role: Role = 'operator', delegate = true, days = 7;
  let output: HTMLInputElement | null = null;
  function reset() { editing = undefined; name = ''; role = 'operator'; delegate = true; link = ''; }
  function paint() {
    if (!dialog.open) return;
    render(h(Fragment, null,
      h('div', {className:'agent-share-head'}, h('strong', {id:'collaboration-title'}, '协作与授权'),
        h('button', {type:'button', id:'collaboration-close', onClick:() => dialog.close()}, '关闭')),
      h('div', {className:'agent-share-actions'},
        h('button', {type:'button', className:'pri', 'aria-current':'page'}, '网页协作者'),
        access().agent_share_enabled && h('button', {type:'button', id:'collaboration-agent', onClick:() => {
          dialog.close(); openAgent();
        }}, 'Agent 授权')),
      firewallNotice(access().windows_firewall?.port),
      h('p', null, '每人一条邀请链接。权限适用于此工位的全部设备。'),
      h('div', {className:'agent-share-fields'},
        h('label', null, '协作者备注名', h('input', {id:'collaboration-name', maxLength:64, value:name, disabled:busy,
          onInput:(event: import('preact').TargetedEvent<HTMLInputElement>) => { name = event.currentTarget.value; paint(); }})),
        h('label', null, '设备操作权限', h('select', {id:'collaboration-role', value:role, disabled:busy,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
            role = event.currentTarget.value as Role;
            if (!editing) delegate = role !== 'observer';
            paint();
          }}, Object.entries(roles).map(([value,label]) => h('option', {value, key:value}, label)))),
        !editing && h('label', null, '邀请有效期', h('select', {id:'collaboration-days', value:String(days), disabled:busy,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => { days = Number(event.currentTarget.value); }},
          [1,7,30].map(value => h('option', {key:value, value:String(value)}, `${value} 天`))))),
      h('p', null, summaries[role]),
      role === 'maintainer' && h('p', null, caseGrantNotice),
      h('label', null, h('input', {id:'collaboration-delegate', type:'checkbox', checked:delegate, disabled:busy,
        onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) => { delegate = event.currentTarget.checked; paint(); }}),
      '允许发放 Agent 授权'),
      role === 'maintainer' && delegate && h('p', null, stationGrantNotice),
      h('div', {className:'agent-share-actions'},
        h('button', {id:'collaboration-save', type:'button', className:'pri', disabled:busy || !name.trim(),
          onClick:() => { void submit(editing ? 'update' : 'invite'); }}, editing ? '保存权限' : '创建邀请'),
        editing && h('button', {type:'button', disabled:busy, onClick:() => { reset(); paint(); }}, '取消编辑'),
        h('span', {id:'collaboration-status', role:'status'}, notice)),
      link && h('div', {className:'agent-share-endpoint'},
        h('label', {className:'agent-share-launcher'}, '邀请链接', h('input', {id:'collaboration-link', value:link, readOnly:true,
          ref:(element: HTMLInputElement | null) => { output = element; }})),
        h('button', {type:'button', onClick:() => { void copyLink(); }}, '复制邀请链接')),
      h('div', {className:'agent-share-head agent-share-list-head'}, h('strong', null, '工位协作者')),
      h('div', {className:'agent-share-grants'}, members.map(member => {
        const inactive = !!member.revoked || member.expires <= Date.now()/1000;
        const expires = member.revoked ? '已撤销' : inactive ? '已过期' : new Date(member.expires * 1000).toLocaleString();
        return h('div', {key:member.id, className:'agent-grant'},
          h('span', null, h('strong', null, member.name), ' · ' + roles[member.role] + (member.delegate ? ' · 可发放 Agent 授权' : '') + ' · ' + expires),
          !inactive && h('button', {type:'button', disabled:busy, onClick:() => {
            editing = member; name = member.name; role = member.role; delegate = member.delegate; notice = ''; link = ''; paint();
          }}, '编辑权限'),
          !inactive && h('button', {type:'button', disabled:busy, onClick:() => { void submit('revoke', member); }}, '撤销'));
      }), !members.length && '暂无协作者')), dialog);
  }

  async function copyLink() {
    const value = link;
    const current = () => dialog.open && link === value;
    try { await copyShareText(value, current, output); if (current()) notice = '邀请链接已复制'; }
    catch (_) { if (current()) { output?.focus(); output?.select(); notice = '请手动复制邀请链接'; } }
    if (current()) paint();
  }

  async function load(request: number) {
    try {
      const result = await reply<{members: Member[]}>(await window.fetch('/api/collaborators'), '无法读取协作者');
      if (dialog.open && request === generation) members = result.members;
    } catch (error) { if (dialog.open && request === generation) notice = errorText(error); }
    if (request === generation) paint();
  }

  async function submit(action: 'invite' | 'update' | 'revoke', remove?: Member) {
    if (busy || !dialog.open) return;
    const origin = action === 'invite' ? shareOrigin(access()) : '';
    if (action === 'invite' && !origin) { notice = shareUnavailable(access(), '请先配置工位的可访问地址'); paint(); return; }
    const request = ++generation;
    busy = true; notice = ''; link = ''; paint();
    try {
      const body = {action, ...(action === 'revoke' ? {id:remove?.id} : {id:editing?.id, name, role, delegate, ttl:days * 86400})};
      const result = await changeMembership(body);
      if (!dialog.open || request !== generation) return;
      reset();
      if (result.members) members = result.members;
      if (result.member && result.path && /^\/share\/member-[A-Za-z0-9_-]+$/.test(result.path)) {
        const url = new URL(result.path, origin);
        if (board) url.hash = 'device=' + encodeURIComponent(board);
        link = url.href; members = [result.member, ...members];
        paint(); void copyLink();
      } else notice = action === 'revoke' ? '邀请已撤销' : '权限已更新';
    } catch (error) { if (dialog.open && request === generation) notice = errorText(error); }
    finally { if (request === generation) { busy = false; paint(); } }
  }

  dialog.addEventListener('close', () => { if (!dialog.open) { generation++; reset(); render(null, dialog); } });
  return {
    open(target = '') {
      if (!access().collaboration_enabled || dialog.open) return;
      board = target; busy = false; notice = ''; members = []; reset();
      dialog.showModal(); paint(); void load(++generation);
    },
    accessChanged() {
      if (!dialog.open) return;
      if (!access().collaboration_enabled) dialog.close();
      else paint();
    },
  };
}
