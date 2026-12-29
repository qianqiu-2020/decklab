import {firewallNotice} from '../windows-firewall';
import {caseGrantNotice, roles, stationGrantNotice} from './collaboration';
import type {Grant, LocationMode, Role, Scope} from './model';

interface DialogProps {
  firewallPort?: number;
  current: {
    scope: Scope;
    mode: LocationMode;
    address: string;
    notice: string;
    grants: Grant[] | null;
    listError: string;
    revoking: ReadonlySet<string>;
    creating: boolean;
    issued: boolean;
    name: string;
  };
  endpoint: string;
  error: string;
  config: string;
  serviceName?: string;
  flashCommand: string;
  copyFlashCommand(): void;
  prompt: string;
  hasTask: boolean;
  promptIncludesConfig: boolean;
  promptCopied: boolean;
  hint: string;
  publicOrigin: boolean;
  fixedOrigin: boolean;
  canCreate: boolean;
  delegated: boolean;
  role: Role;
  availableRoles: Role[];
  caseMaintenance: boolean;
  openCollaboration?: () => void;
  close(): void;
  setScope(scope: Scope): void;
  setMode(mode: LocationMode): void;
  setAddress(address: string): void;
  setName(name: string): void;
  setRole(role: Role): void;
  setEndpointField(node: HTMLInputElement | null): void;
  setConfigField(node: HTMLTextAreaElement | null): void;
  setPromptField(node: HTMLTextAreaElement | null): void;
  copy(config: boolean): void;
  copyPrompt(onlyTask: boolean): void;
  issue(): void;
  refresh(): void;
  revoke(grant: Grant): void;
}

type SelectChange = import('preact').TargetedEvent<HTMLSelectElement>;
type AddressChange = import('preact').TargetedEvent<HTMLInputElement>;

const {h, Fragment} = window.preact;

function grantLabel(grant: Grant) {
  const cases = grant.role === 'debugger'
    ? ['单板调试', 'SN ' + grant.serial, grant.case_code, grant.pc_script_sha256 && '上位机 SHA-256 ' + grant.pc_script_sha256.slice(0,12)]
      .filter(Boolean).join(' · ')
    : '仅编写团队用例';
  const identify = grant.scope === 'team-cases' ? cases : grant.scope === 'all' ? '全部设备' : grant.scope === 'connection'
    ? '串口连接 ' + (grant.key || '') + ' · ' + (grant.connection_id || '').slice(0, 12) : 'SN ' + (grant.serial || '');
  const lifetime = grant.revoked ? ' · 已撤销' : grant.expires
    ? ' · 有效期至 ' + new Date(grant.expires * 1000).toLocaleString('zh-CN') : ' · 不限期';
  return [grant.name, identify, grant.role && grant.role !== 'author' && grant.role !== 'debugger' && roles[grant.role], grant.issuer_name, grant.actor, new Date(grant.created * 1000).toLocaleString('zh-CN')]
    .filter(Boolean).join(' · ') + lifetime;
}

function GrantRows({current, revoke}: Pick<DialogProps, 'current' | 'revoke'>) {
  return h('div', {id:'agent-share-grants', className:'agent-share-grants'},
    current.listError || (current.grants?.length === 0 ? '尚无 Agent 授权' : current.grants?.map(grant =>
      h('div', {key:grant.id, className:'agent-grant' + (grant.revoked ? ' revoked' : '')},
        h('span', null, grantLabel(grant)),
        !grant.revoked && h('button', {type:'button', disabled:current.revoking.has(grant.id),
          onClick:() => revoke(grant)}, '撤销')))));
}

export function AgentSharing({firewallPort, current, endpoint, error, config, serviceName, flashCommand, copyFlashCommand, prompt, hasTask, promptIncludesConfig, promptCopied, hint, publicOrigin, fixedOrigin, canCreate,
    delegated, role, availableRoles, caseMaintenance, openCollaboration, close, setScope, setMode, setAddress, setName, setRole,
    setEndpointField, setConfigField, setPromptField, copy, copyPrompt, issue, refresh, revoke}: DialogProps) {
  const createDisabled = !endpoint || current.creating || current.issued || !canCreate;
  const rawConfig = h('textarea', {id:'agent-share-text', hidden:!config, readOnly:true, spellcheck:false,
    'aria-label':'Agent 接入配置', 'data-i18n-ignore':'', value:config, ref:setConfigField});
  return h(Fragment, null,
    h('div', {className:'agent-share-head'},
      h('div', null, h('strong', {id:'agent-share-title'}, openCollaboration ? '协作与授权' : 'AI 授权')),
      h('button', {type:'button', id:'agent-share-close', onClick:close}, '关闭')),
    openCollaboration && h('div', {className:'agent-share-actions'},
      h('button', {type:'button', onClick:openCollaboration}, '网页协作者'),
      h('button', {type:'button', className:'pri', 'aria-current':'page'}, 'Agent 授权')),
    h('p', {id:'agent-share-hint'}, hint),
    h('div', {className:'agent-share-fields'},
      h('label', null, 'Agent 备注名', h('input', {id:'agent-share-name', value:current.name, maxLength:64, disabled:current.creating,
        onInput:(event: AddressChange) => setName(event.currentTarget.value)})),
      availableRoles.length > 0 && h('label', null, '设备操作权限', h('select', {id:'agent-share-role', value:role, disabled:current.creating,
        onChange:(event: SelectChange) => {
          const value = event.currentTarget.value as Role;
          if (availableRoles.includes(value)) setRole(value);
        }}, availableRoles.map(value => h('option', {key:value, value}, roles[value])))),
      h('label', null, '授权范围',
        h('select', {id:'agent-share-scope', value:current.scope, disabled:current.creating,
          onChange:(event: SelectChange) => {
            if (current.creating) { event.currentTarget.value = current.scope; return; }
            setScope(event.currentTarget.value === 'device' ? 'device' : 'all');
          }}, h('option', {value:'device'}, '当前设备'), h('option', {value:'all'}, '全部设备'))),
      h('label', null, '连接位置',
        h('select', {id:'agent-share-address-mode', value:current.mode, onChange:(event: SelectChange) => {
          setMode(event.currentTarget.value === 'local' ? 'local' : 'lan');
        }}, h('option', {value:'local'}, '本机'), h('option', {value:'lan'}, publicOrigin ? '工位对外地址' : '局域网'))),
      h('label', null, 'Agent 可访问的服务地址', h('input', {id:'agent-share-url', type:'url', spellcheck:false,
        placeholder:'http://上位机IP:8898', value:current.address, readOnly:fixedOrigin,
        onInput:(event: AddressChange) => setAddress(event.currentTarget.value)}))),
    current.mode === 'lan' && firewallNotice(firewallPort),
    caseMaintenance && h('p', null, caseGrantNotice),
    current.scope === 'all' && role === 'maintainer' && h('p', null, stationGrantNotice),
    !prompt && h('p', null, '生成后可直接粘贴给 AI。内容包含工位接入说明和令牌，请只发给可信的客户端。'),
    h('div', {className:'agent-share-endpoint'},
      h('label', {className:'agent-share-launcher'}, 'MCP 服务地址',
        h('input', {id:'agent-share-endpoint', type:'url', readOnly:true, spellcheck:false, 'data-i18n-ignore':'',
          value:endpoint, ref:setEndpointField})),
      h('button', {type:'button', id:'agent-share-copy-endpoint', disabled:!endpoint,
        onClick:() => copy(false)}, '复制地址')),
    h('p', {id:'agent-share-mcp-status', role:'status', hidden:!error}, error),
    h('div', {className:'agent-share-actions'},
      h('button', {className:'pri', type:'button', id:'agent-share-create', hidden:current.issued, disabled:createDisabled,
        onClick:issue}, '生成并复制给 AI'),
      h('button', {className:'pri', type:'button', id:'agent-share-copy', hidden:!current.issued, disabled:!config,
        onClick:() => copyPrompt(false)}, '再次复制给 AI'),
      hasTask && h('button', {type:'button', id:'agent-share-copy-prompt', onClick:() => copyPrompt(true)}, '复制设备任务提示'),
      h('span', {id:'agent-share-status', role:'status'}, current.notice)),
    prompt && h(Fragment, null,
      h('label', {htmlFor:'agent-share-prompt'}, '给 AI 的内容'),
      h('p', {id:'agent-share-prompt-help'}, promptCopied ? '可直接粘贴到 AI 对话。'
        : promptIncludesConfig ? '复制后可粘贴到 AI 对话。'
          : config ? '这里只显示设备任务提示。「再次复制给 AI」会附上 MCP 配置。'
            : '已有 MCP 连接时可直接复制设备任务提示。生成授权后会附上 MCP 配置。'),
      h('textarea', {id:'agent-share-prompt', readOnly:true, rows:4, spellcheck:false, 'aria-describedby':'agent-share-prompt-help',
        'data-includes-config':String(promptIncludesConfig), 'data-i18n-ignore':'', value:prompt, ref:setPromptField})),
    config && h('p', null, 'MCP 配置名称', ' ', h('code', {id:'agent-share-service-name'}, serviceName)),
    config && flashCommand && h('div', {id:'agent-share-flash-guide'},
      h('p', {className:'agent-share-actions'},
        h('button', {type:'button', id:'agent-share-copy-flash', onClick:copyFlashCommand}, '复制刷机指引命令'),
        '在 Claude Code 输入 / 搜索 decklab-flash，或粘贴以下命令。',
        h('code', {'data-i18n-ignore':''}, flashCommand)),
      h('p', null, '在 Codex 等支持 MCP 资源的客户端中，可以请 AI 从此连接读取刷机指引',
        ' ', h('code', {'data-i18n-ignore':''}, 'decklab://guides/flash'))),
    config && h('p', null, '如需隔离会话，请在客户端为每个会话或项目只启用对应的授权配置。'),
    h('details', {hidden:!config}, h('summary', null, '原始 MCP 配置'),
      h('button', {type:'button', id:'agent-share-copy-json', disabled:!config, onClick:() => copy(true)}, '只复制 JSON'),
      rawConfig),
    h('div', {className:'agent-share-head agent-share-list-head'},
      h('strong', null, delegated ? '我发放的授权' : '全站已有授权'),
      h('button', {id:'agent-share-refresh', type:'button', onClick:refresh}, '刷新')),
    h(GrantRows, {current, revoke}));
}
