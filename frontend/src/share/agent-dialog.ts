namespace deckLabShareDialog {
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

  interface DialogProps {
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
    };
    endpoint: string;
    error: string;
    config: string;
    hint: string;
    publicOrigin: boolean;
    fixedOrigin: boolean;
    canCreate: boolean;
    close(): void;
    setScope(scope: Scope): void;
    setMode(mode: LocationMode): void;
    setAddress(address: string): void;
    setEndpointField(node: HTMLInputElement | null): void;
    setConfigField(node: HTMLTextAreaElement | null): void;
    copy(config: boolean): void;
    issue(): void;
    refresh(): void;
    revoke(grant: Grant): void;
  }

  type SelectChange = import('preact').TargetedEvent<HTMLSelectElement>;
  type AddressChange = import('preact').TargetedEvent<HTMLInputElement>;

  const {h, Fragment} = window.preact;

  function grantLabel(grant: Grant) {
    const identify = grant.scope === 'all' ? '全部设备' : grant.scope === 'connection'
      ? '串口连接 ' + (grant.key || '') + ' · ' + (grant.connection_id || '').slice(0, 12) : 'SN ' + (grant.serial || '');
    const lifetime = grant.revoked ? ' · 已撤销' : grant.expires
      ? ' · 有效期至 ' + new Date(grant.expires * 1000).toLocaleString('zh-CN') : ' · 不限期';
    return identify + ' · ' + grant.actor + ' · ' + new Date(grant.created * 1000).toLocaleString('zh-CN') + lifetime;
  }

  function GrantRows({current, revoke}: Pick<DialogProps, 'current' | 'revoke'>) {
    return h('div', {id:'agent-share-grants', className:'agent-share-grants'},
      current.listError || (current.grants?.length === 0 ? '尚无 Agent 授权' : current.grants?.map(grant =>
        h('div', {key:grant.id, className:'agent-grant' + (grant.revoked ? ' revoked' : '')},
          h('span', null, grantLabel(grant)),
          !grant.revoked && h('button', {type:'button', disabled:current.revoking.has(grant.id),
            onClick:() => revoke(grant)}, '撤销')))));
  }

  export function AgentSharing({current, endpoint, error, config, hint, publicOrigin, fixedOrigin, canCreate,
      close, setScope, setMode, setAddress, setEndpointField, setConfigField, copy, issue, refresh, revoke}: DialogProps) {
    const createDisabled = !endpoint || current.creating || current.issued || !canCreate;
    return h(Fragment, null,
      h('div', {className:'agent-share-head'},
        h('div', null, h('strong', {id:'agent-share-title'}, 'AI 授权'), h('small', null, '生成独立令牌；默认不限期，可随时撤销')),
        h('button', {type:'button', id:'agent-share-close', onClick:close}, '关闭')),
      h('p', {id:'agent-share-hint'}, hint),
      h('div', {className:'agent-share-fields'},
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
      h('p', null, '在客户端选择 Streamable HTTP，填入下方地址。生成授权后，将配置中的 Bearer 令牌保存到客户端凭据设置。'),
      h('div', {className:'agent-share-endpoint'},
        h('label', {className:'agent-share-launcher'}, 'MCP 服务地址',
          h('input', {id:'agent-share-endpoint', type:'url', readOnly:true, spellcheck:false, 'data-i18n-ignore':'',
            value:endpoint, ref:setEndpointField})),
        h('button', {type:'button', id:'agent-share-copy-endpoint', disabled:!endpoint,
          onClick:() => copy(false)}, '复制地址')),
      h('p', {id:'agent-share-mcp-status', role:'status', hidden:!error}, error),
      h('div', {className:'agent-share-actions'},
        h('button', {className:'pri', type:'button', id:'agent-share-create', hidden:current.issued, disabled:createDisabled,
          onClick:issue}, '生成并复制'),
        h('button', {className:'pri', type:'button', id:'agent-share-copy', hidden:!current.issued, disabled:!config,
          onClick:() => copy(true)}, '再次复制'),
        h('span', {id:'agent-share-status', role:'status'}, current.notice)),
      h('textarea', {id:'agent-share-text', hidden:!config, readOnly:true, spellcheck:false,
        'aria-label':'Agent 接入配置', 'data-i18n-ignore':'', value:config,
        ref:setConfigField}),
      h('div', {className:'agent-share-head agent-share-list-head'},
        h('strong', null, '全站已有授权'),
        h('button', {id:'agent-share-refresh', type:'button', onClick:refresh}, '刷新')),
      h(GrantRows, {current, revoke}));
  }
}
