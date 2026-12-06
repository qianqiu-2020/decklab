namespace deckLabAgentModel {
  export type Action = 'config' | 'check' | 'runtime';

  interface Props {
    action: Action | null;
    configured: boolean;
    available: boolean;
    preparing: boolean;
    status: string;
    save(url: string, key: string): void;
    check(): void;
    retry(): void;
  }

  export function Settings({action, configured, available, preparing, status, save, check, retry}: Props) {
    const {h, Fragment} = window.preact;
    const busy = action !== null;
    function submit(event: import('preact').TargetedEvent<HTMLFormElement>) {
      event.preventDefault();
      if (busy) return;
      const url = event.currentTarget.elements.namedItem('url') as HTMLInputElement;
      const key = event.currentTarget.elements.namedItem('key') as HTMLInputElement;
      save(url.value.trim(), key.value.trim());
    }
    return h(Fragment, null,
      h('summary', null, '模型设置'),
      h('form', {id:'device-agent-config-form', onSubmit:submit},
        h('label', {htmlFor:'device-agent-url'}, 'DeepSeek API 地址'),
        h('input', {id:'device-agent-url', name:'url', type:'url', placeholder:'https://api.deepseek.com',
          autoComplete:'off', required:true, disabled:action === 'config'}),
        h('label', {htmlFor:'device-agent-key'}, 'API Key'),
        h('input', {id:'device-agent-key', name:'key', type:'password', autoComplete:'new-password',
          maxLength:4096, required:!configured, disabled:action === 'config', placeholder:configured ? '已保存，留空沿用' : ''}),
        h('p', {id:'device-agent-runtime', className:'log-note', role:'status'}, status),
        h('div', {className:'device-agent-controls'},
          h('button', {id:'device-agent-runtime-retry', type:'button', disabled:busy,
            hidden:!configured || available || preparing, onClick:retry}, '重新准备环境'),
          h('button', {id:'device-agent-check', type:'button', disabled:busy || !available, onClick:check}, '检查图形模型'),
          h('button', {id:'device-agent-save', type:'submit', className:'pri', disabled:busy}, '保存'))));
  }
}
