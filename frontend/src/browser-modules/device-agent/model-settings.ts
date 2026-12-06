export type Action = 'config' | 'check' | 'runtime';

export interface Runtime {
  available?: boolean;
  configured?: boolean;
  board_commands?: boolean;
  terminal_observe?: boolean;
  url?: string;
  runtime?: string;
  model_url_guard?: boolean;
  config_revision?: string;
}

export interface Options {
  host(): HTMLDetailsElement;
  api<T>(path: string, body?: object): Promise<T>;
  isAllowed(): boolean;
  onRuntime(): void;
  onRestricted(reason?: string): void;
  statusOf(error: unknown): number | undefined;
  requestId(): string;
}

interface Props {
  action: Action | null;
  configured: boolean;
  available: boolean;
  preparing: boolean;
  status: string;
  url: string;
  editUrl(url: string): void;
  save(url: string, key: string): void;
  check(): void;
  retry(): void;
}

export function Settings({action, configured, available, preparing, status, url, editUrl, save, check, retry}: Props) {
  const {h, Fragment} = window.preact;
  const busy = action !== null;
  function submit(event: import('preact').TargetedEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    const url = event.currentTarget.elements.namedItem('url') as HTMLInputElement;
    const key = event.currentTarget.elements.namedItem('key') as HTMLInputElement;
    const secret = key.value.trim();
    key.value = '';
    save(url.value.trim(), secret);
  }
  return h(Fragment, null,
    h('summary', null, '模型设置'),
    h('form', {id:'device-agent-config-form', onSubmit:submit},
      h('label', {htmlFor:'device-agent-url'}, '模型 API 地址'),
      h('input', {id:'device-agent-url', name:'url', type:'url', placeholder:'https://api.deepseek.com', value:url,
        onInput:(event: import('preact').TargetedEvent<HTMLInputElement>) => editUrl(event.currentTarget.value),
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

export function createDeviceAgentModelSettings(options: Options) {
  const {h, render} = window.preact;
  const route = '/api/device-agent';
  const runtimeLabels: Record<string, string> = {
    ready:'Hermes 容器已就绪', unconfigured:'填写模型地址和 API Key 后即可启用',
    'docker-missing':'请在控制机安装 Docker，再重新准备环境。',
    'docker-unavailable':'无法连接控制机的 Docker 引擎，启动后重新准备环境。',
    'docker-permission-denied':'设备助手没有访问 Docker 引擎的权限，请联系控制机管理员。',
    'docker-linux-required':'请将 Docker 切换到 Linux 容器模式，再重新准备环境。',
    'image-unavailable':'Hermes 镜像准备失败。请核对镜像来源，或导入同版离线镜像后重新准备环境。',
    preparing:'正在准备 Hermes 容器，首次启用需要下载镜像…',
  };
  let runtime: Runtime = {}, draft = '', status = '';
  let action: Action | null = null, generation = 0, preparing: number | undefined;
  const message = (error: unknown) => error instanceof Error ? error.message : String(error);

  function paint() {
    render(h(Settings, {action, available:runtime.available === true,
      configured:runtime.configured === true, preparing:runtime.runtime === 'preparing', status, url:draft,
      editUrl:url => { draft = url; }, save, check:() => update('check'), retry:() => update('runtime')}), options.host());
  }

  function show(data: Runtime, fill: boolean, notice?: string) {
    runtime = data;
    clearTimeout(preparing);
    if (fill) draft = data.url || '';
    status = notice || runtimeLabels[data.runtime || ''] || '';
    paint();
    options.onRuntime();
    if (runtime.runtime === 'preparing') preparing = window.setTimeout(() => load(false), 1500);
  }

  function clear() {
    clearTimeout(preparing);
    ++generation;
    action = null;
    runtime = {};
    draft = status = '';
    render(null, options.host());
  }

  function denied(error: unknown) {
    const code = options.statusOf(error);
    if (code !== 401 && code !== 403) return false;
    options.onRestricted();
    return true;
  }

  async function load(fill: boolean) {
    if (action) return;
    const request = ++generation;
    try {
      const data = await options.api<Runtime>(route);
      if (request === generation) show(data, fill);
    } catch (error) {
      if (request !== generation || denied(error)) return;
      options.onRestricted(options.statusOf(error) === 503 ? message(error) : '暂时无法读取设备助手状态，请重新检查。');
    }
  }

  function save(url: string, key: string) {
    draft = url;
    const expected = runtime.model_url_guard && runtime.url ? {expected_url:runtime.url} : {};
    const requestId = runtime.config_revision ? options.requestId() : undefined;
    const revision = requestId ? {expected_revision:runtime.config_revision, request_id:requestId} : {};
    return update('config', {url, key, ...expected, ...revision}, requestId);
  }

  function saved(data: Runtime) {
    show(data, true);
    if (data.available) options.host().open = false;
  }

  async function update(next: Action, payload: object = {}, requestId?: string) {
    if (action || !options.isAllowed() || next === 'check' && !runtime.available ||
        next === 'runtime' && (!runtime.configured || runtime.available || runtime.runtime === 'preparing')) return;
    action = next;
    const request = ++generation;
    clearTimeout(preparing);
    if (next === 'check') status = '正在用样图检查已保存的模型…';
    paint();
    try {
      if (next === 'check') {
        const result = await options.api<{answer: string}>(route + '/check', payload);
        if (request === generation) status = result.answer;
      } else {
        const data = await options.api<Runtime>(route + '/' + next, payload);
        if (request !== generation) return;
        if (next === 'config') saved(data);
        else show(data, false);
      }
    } catch (error) {
      if (request !== generation || denied(error)) return;
      const code = options.statusOf(error);
      const uncertain = requestId && (code === undefined || code === 408 || code >= 500);
      status = uncertain ? '模型配置保存结果待核对，请重新读取当前设置。' : message(error);
      if (next === 'config' && (code === 409 || uncertain)) {
        try {
          const observed = await options.api<Runtime>(route);
          if (request === generation) {
            if (uncertain && observed.config_revision === requestId) saved(observed);
            else {
              const notice = window.DeckLabI18n?.translate(status) ?? status;
              show(observed, false, [notice, observed.url].filter(Boolean).join(' · '));
            }
          }
        } catch (readError) {
          if (request === generation) denied(readError);
        }
      }
    } finally {
      if (request === generation) {
        action = null;
        paint();
      }
    }
  }

  return {get runtime() { return runtime; }, load, clear};
}
