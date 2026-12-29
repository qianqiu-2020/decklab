import {connection, localOrigin, shareOrigin} from './address';
import {AgentSharing} from './agent-view';
import type {Access, Board, Grant, GrantRequest, LocationMode, Role, Scope, SelectedBoard} from './model';
import {copyShareText, errorText, reply} from './transport';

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
  issued: {token: string; id: string; serviceName: string; canFlash: boolean} | null;
  name: string;
  role: Role;
  fromDevice: boolean;
  promptOnly: boolean;
  promptCopyId: number;
  copiedPrompt: string;
  endpointField?: HTMLInputElement | null;
  configField?: HTMLTextAreaElement | null;
  promptField?: HTMLTextAreaElement | null;
}

export function createAgentGrantDialog(dialog: HTMLDialogElement, access: () => Access, selected: SelectedBoard, openCollaboration: () => void) {
  const {h, render} = window.preact;
  let view: View | null = null;
  dialog.textContent = '';

  function configText(current: View, endpoint: string) {
    return current.issued && endpoint ? JSON.stringify({mcpServers:{[current.issued.serviceName]:{
      type:'http', url:endpoint, headers:{Authorization:'Bearer ' + current.issued.token},
    }}}, null, 2) : '';
  }

  function serviceName(current: View, id: string) {
    const board = current.board;
    const label = current.scope === 'all' ? 'all' : [board?.label, board?.serial, board?.key]
      .map(value => (value || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').slice(0, 16).replace(/^-|-$/g, ''))
      .find(Boolean) || 'board';
    return 'decklab-' + label + '-' + id;
  }

  function deviceGrant(board: Board | null): GrantRequest | undefined {
    if (board?.serial) return {scope:'device', serial:board.serial};
    if (board?.alive && board.key && board.connection_id)
      return {scope:'connection', key:board.key, connection_id:board.connection_id};
  }

  function targetPrompt(board: Board | null) {
    const target = deviceGrant(board);
    if (!board || !target) return '';
    const identity = 'serial' in target ? {name:board.label || board.key, serial:target.serial}
      : {name:board.label || board.key, key:target.key, connection_id:target.connection_id};
    const text = '使用已配置的 DeckLab MCP。先调用 list_devices 核对目标 {target}。本次只操作匹配的设备。找不到目标时，停止并告诉我。';
    return (window.DeckLabI18n?.translate?.(text) ?? text).replace('{target}', () => JSON.stringify(identity));
  }

  function agentPrompt(current: View, config: string) {
    // The device entry can suggest one board even with a station-wide grant.
    // The station entry must not silently choose the board open in the background.
    const task = current.fromDevice || current.scope === 'device' ? targetPrompt(current.board) : '';
    if (!config) return task;
    const text = task ? '如果已有可用的 DeckLab MCP 连接，请复用。否则将下方配置按名称加入客户端，再核对目标设备。'
      : '请按下方名称接入 DeckLab MCP，保留其他服务配置。先调用 list_devices，告诉我哪些设备在线，等我指定目标设备和任务后再操作。请勿在回复中显示令牌。';
    const setup = window.DeckLabI18n?.translate?.(text) ?? text;
    return [setup, task, '```json\n' + config + '\n```'].filter(Boolean).join('\n\n');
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
    return text + (access().open_access ? ' 当前网页允许免登录访问，MCP 调用仍需令牌。' : '');
  }

  function visible(current: View) { return view === current && dialog.open; }

  function paint(current: View) {
    if (view !== current) return;
    const {endpoint, error} = connection(access(), current);
    const config = configText(current, endpoint);
    const prompt = agentPrompt(current, current.promptOnly ? '' : config);
    if (!prompt && current.promptField) current.promptField.value = '';
    const {scope, mode, address, notice, grants, listError, revoking, creating, issued} = current;
    const levels: Role[] = ['observer', 'operator', 'maintainer'];
    const maxRole = access().collaborator?.role ?? 'maintainer';
    const availableRoles = access().collaboration_enabled || access().collaborator
      ? levels.slice(0, levels.indexOf(maxRole) + 1) : [];
    if (availableRoles.length && !availableRoles.includes(current.role)) current.role = maxRole;
    render(h(AgentSharing, {
      firewallPort:access().windows_firewall?.port,
      current:{scope, mode, address, notice, grants, listError, revoking, creating, issued:!!issued, name:current.name},
      endpoint, error, config, hint:grantHint(current), serviceName:issued?.serviceName,
      flashCommand:flashCommand(current), copyFlashCommand:() => { void copyFlashCommand(current); },
      prompt, hasTask:!!agentPrompt(current, ''), promptIncludesConfig:!!config && !current.promptOnly,
      promptCopied:!!prompt && current.copiedPrompt === prompt,
      publicOrigin:!!access().public_origin, fixedOrigin:!!(access().public_origin || access().dedicated_https),
      canCreate:scope === 'all' || !!deviceGrant(current.board),
      delegated:!!access().collaborator,
      role:current.role, availableRoles,
      caseMaintenance:availableRoles.length > 0 && current.role === 'maintainer' &&
        (scope === 'all' || deviceGrant(current.board)?.scope === 'device'),
      openCollaboration:access().collaboration_enabled ? () => { dismiss(); dialog.close(); openCollaboration(); } : undefined,
      close:() => { dismiss(); dialog.close(); },
      setScope:value => { current.scope = value; clearGrant(current); announce(current, ''); },
      setMode:value => chooseAddress(current, value),
      setAddress:value => { current.address = value; announce(current, ''); },
      setName:value => { current.name = value; clearGrant(current); announce(current, ''); },
      setRole:value => { current.role = value; clearGrant(current); announce(current, ''); },
      setEndpointField:node => { current.endpointField = node; },
      setConfigField:node => { current.configField = node; },
      setPromptField:node => { current.promptField = node; },
      copy:config => { void copyAgent(current, config); }, copyPrompt:onlyTask => { void copyInstructions(current, onlyTask); },
      issue:() => { void issue(current); },
      refresh:() => { void loadGrants(current); }, revoke:grant => { void revoke(current, grant); },
    }), dialog);
  }

  function clearGrant(current: View) {
    current.issued = null;
    current.promptOnly = false;
    current.copiedPrompt = '';
    current.promptCopyId++;
  }

  function announce(current: View, text: string) {
    if (!visible(current)) return;
    current.notice = text;
    paint(current);
  }

  function chooseAddress(current: View, mode: LocationMode) {
    current.mode = mode;
    current.address = mode === 'lan' ? shareOrigin(access()) : localOrigin(access());
    current.notice = current.address || access().share_local_only ? '' : access().dedicated_https ? '请先配置工位对外 HTTPS 地址'
      : '未发现局域网地址，请在下方填写上位机 IP。';
    paint(current);
  }

  async function loadGrants(current: View) {
    if (!visible(current)) return;
    const id = ++current.grantRequest;
    const active = () => visible(current) && id === current.grantRequest;
    try {
      const result = await reply<{grants: Grant[]}>(
        await window.fetch('/api/agent-grants', {cache:'no-store'}), '读取授权失败');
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
      const response = await window.fetch('/api/agent-revoke', {method:'POST',
        headers:{'Content-Type':'application/json'}, body:JSON.stringify({id:grant.id})});
      const result = await reply<{sessions_closed: boolean}>(response, '撤销失败');
      if (!visible(current)) return;
      if (current.issued?.id === grant.id) {
        clearGrant(current);
      }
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
    if (!visible(current) || !request || !connection(access(), current).endpoint || current.creating || current.issued) return;
    current.creating = true;
    announce(current, '正在生成授权…');
    try {
      const response = await window.fetch('/api/agent-share', {method:'POST',
        headers:{'Content-Type':'application/json'}, body:JSON.stringify({...request,
          ...(current.name.trim() ? {name:current.name.trim()} : {}),
          ...(access().collaboration_enabled || access().collaborator ? {role:current.role} : {}),
        })});
      const result = await reply<{token: string; grant: Grant}>(response, '授权失败');
      if (!visible(current)) return;
      if (!result.token || !result.grant?.id) throw new Error('授权失败');
      const {id, scope, role} = result.grant;
      const canFlash = (scope === 'all' || scope === 'device') && (!role || role === 'maintainer');
      current.issued = {token:result.token, id, serviceName:serviceName(current, id), canFlash};
      if (connection(access(), current).endpoint) await copyInstructions(current, false, true);
      else announce(current, '授权已生成；请修正连接地址后复制配置。');
      await loadGrants(current);
    } catch (error) {
      announce(current, '生成失败：' + errorText(error));
    } finally {
      current.creating = false;
      paint(current);
    }
  }

  function flashCommand(current: View) {
    const issued = current.issued;
    // The short display name can be passed through as user text by non-interactive clients.
    return issued?.canFlash ? '/mcp__' + issued.serviceName + '__decklab-flash' : '';
  }

  async function copyFlashCommand(current: View) {
    const value = flashCommand(current);
    if (!visible(current) || !value || !connection(access(), current).endpoint) return;
    const id = ++current.promptCopyId;
    const active = () => visible(current) && current.promptCopyId === id && flashCommand(current) === value
      && !!connection(access(), current).endpoint;
    try {
      await copyShareText(value, active);
      if (!active()) return;
      current.copiedPrompt = '';
      announce(current, '已复制刷机指引命令，不含令牌');
    } catch (_) {
      if (active()) announce(current, '请手动复制下方的刷机指引命令');
    }
  }

  async function copyAgent(current: View, config: boolean) {
    const endpoint = connection(access(), current).endpoint;
    const value = config ? configText(current, endpoint) : endpoint;
    if (!visible(current) || !value) return;
    const field = config ? current.configField : current.endpointField;
    const id = ++current.promptCopyId;
    const active = () => visible(current) && current.promptCopyId === id && (config ? current.configField : current.endpointField)?.value === value;
    try {
      await copyShareText(value, active, field);
      if (active()) announce(current, config ? '接入配置已复制' : 'MCP 地址已复制');
    } catch (_) {
      if (!active()) return;
      field?.focus();
      field?.select();
      announce(current, config ? '请手动复制选中的接入配置' : '请手动复制选中的 MCP 地址');
    }
  }

  async function copyInstructions(current: View, onlyPrompt: boolean, automatic = false) {
    if (!visible(current)) return;
    const config = onlyPrompt ? '' : configText(current, connection(access(), current).endpoint);
    if (!onlyPrompt && !config) return;
    const output = agentPrompt(current, config);
    if (!output) return;
    const id = ++current.promptCopyId;
    current.promptOnly = onlyPrompt;
    current.copiedPrompt = '';
    paint(current);
    const active = () => visible(current) && current.promptCopyId === id && current.promptField?.value === output;
    try {
      await copyShareText(output, active, current.promptField);
      if (!active()) return;
      current.copiedPrompt = output;
      announce(current, automatic ? '已自动复制给 AI 的内容' : '已复制给 AI 的内容');
    } catch (_) {
      if (!active()) return;
      announce(current, '剪贴板不可用，请手动复制下方内容');
      current.promptField?.focus();
      current.promptField?.select();
    }
  }

  function dismiss() {
    if (!view) return;
    clearGrant(view);
    if (view.configField) view.configField.value = '';
    if (view.promptField) view.promptField.value = '';
    view = null;
    render(null, dialog);
  }

  function openAgent(scope: Scope) {
    if (dialog.open || !access().agent_share_enabled) return;
    dismiss();
    const board = selected();
    const current: View = {board:board ? {...board} : null, scope:'all', mode:'local', address:'', notice:'',
      grants:null, listError:'', grantRequest:0, revoking:new Set(), creating:false, issued:null, name:'',
      role:access().collaborator?.role ?? 'operator', fromDevice:scope === 'device',
      promptOnly:false, promptCopyId:0, copiedPrompt:''};
    view = current;
    chooseAddress(current, access().dedicated_https || shareOrigin(access()) ? 'lan' : 'local');
    dialog.showModal();
    void loadGrants(current);
  }

  dialog.addEventListener('close', () => { if (!dialog.open) dismiss(); });
  return {open:openAgent, accessChanged() {
    if (!view) return;
    if (access().agent_share_enabled) paint(view);
    else {
      dismiss();
      if (dialog.open) dialog.close();
    }
  }};
}
