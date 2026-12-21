/* Per-port probe preferences share the existing diagnostics Web asset. */
import {loginSelector} from './serial-login';

type Mode = 'linux' | 'custom' | 'manual';
interface DeviceView {key: string; connectionId?: string}
interface Options {
  current(): DeviceView | null;
  currentConnection(view: DeviceView, connectionId: string): boolean;
  portLabel(key: string): string;
  refreshDevices(): void;
  identify(loginOS?: string): void;
}
interface Settings {
  mode: Mode;
  connection_id?: string;
  command?: string;
  default_command?: string;
  login_os_family?: string;
  console_login_override?: boolean;
  console_login_source?: string;
}
interface Editor {
  view: DeviceView; connectionId: string; target: string;
  settings?: Settings; mode: Mode | ''; custom: string;
  loginOS?: string;
  retry?: boolean; reader?: AbortController; saving: boolean; status: string;
}
interface Actions {
  close(state: Editor): void;
  save(state: Editor): void;
  reload(): void;
  mode(state: Editor, value: string): void;
  command(state: Editor, value: string): void;
  identify(state: Editor): void;
  login(state: Editor, value: string): void;
}

const {h, Fragment, render} = window.preact;
const ui = window.DeckLabUI;
const literal = {'data-i18n-ignore':''};
const families = new Map([
  ['debian', ['当前识别为 Debian', '自动登录使用 Debian 内置串口账号。']],
  ['bianbu', ['当前识别为 Bianbu', '自动登录使用 Bianbu 内置串口账号。']],
  ['buildroot', ['当前识别为 Buildroot']],
  ['ubuntu', ['当前识别为 Ubuntu']],
]);
const loginSources = new Map([
  ['board', '自动登录使用这块板的专用串口账号。'],
  ['port', '自动登录使用这个接口的专用串口账号。'],
  ['os', '自动登录使用工位为该系统配置的串口账号。'],
  ['station', '自动登录使用工位通用串口账号。'],
]);

const modes = {linux:'内置 Linux 探测', custom:'自定义 shell 命令', manual:'仅使用终端，禁用设备识别'};

function canSave(state: Editor) {
  return !!state.settings && !state.retry && !state.saving && (state.mode !== 'custom' || !!state.custom.trim());
}

function ProbeForm({state, actions}: {state: Editor; actions: Actions}) {
  const settings = state.settings;
  const builtin = state.mode === 'linux', custom = state.mode === 'custom';
  const locked = !settings || state.retry || state.saving;
  const family = settings?.login_os_family || '';
  const [os, login] = families.get(family) || [];
  const source = settings?.console_login_source || '';
  const policy = loginSources.get(source) ||
    (settings?.console_login_override ? '自动登录使用已配置的串口凭据。' : login);
  return h(Fragment, null,
    h('div', {class:'agent-share-head'}, h('strong', {id:'probe-settings-title'}, '探测设置'),
      h('button', {id:'probe-settings-close', type:'button', onClick:() => actions.close(state)}, '关闭')),
    h('div', {class:'probe-port'}, h('strong', {id:'probe-settings-target', ...literal}, state.target),
      h('span', null, '设置跟随串口位置，换板后仍生效。')),
    settings && !state.retry && h('div', {class:'probe-current'}, h('span', null, '当前生效'),
      h('strong', {id:'probe-settings-current'}, modes[settings.mode]),
      (settings.mode !== state.mode || (custom && settings.command !== state.custom)) && h('span', {class:'probe-draft'}, '修改尚未保存')),
    h('label', {class:'probe-settings-field', hidden:!settings}, '探测方式', h('select', {id:'probe-settings-mode',
      value:state.mode, disabled:locked, onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => actions.mode(state, event.currentTarget.value)},
      !settings && h('option', {value:''}, '尚未读取'),
      ...Object.entries(modes).map(([value, label]) => h('option', {value}, label)))),
    settings && h('p', {class:'probe-effect'}, state.mode === 'manual'
      ? '手动点击「识别设备」也不会执行。仍可使用串口终端或分享给 AI。'
      : builtin ? '点击「识别设备」后，工位通过串口登录，读取设备身份和系统信息。'
        : '点击「识别设备」后，工位通过串口登录，在板上执行下方命令。'),
    h('section', {id:'probe-settings-login', hidden:!settings || state.mode === 'manual'},
      h('strong', null, '串口登录'),
      h('p', {id:'probe-settings-os'}, os || (family ? h('span', literal, family) : '当前系统类型待识别')),
      h('p', {id:'probe-settings-login-policy'}, policy || '自动登录会先根据启动输出判断系统。'),
      h('p', null, source === 'board' || source === 'port'
        ? '专用账号优先于系统默认值。请在「系统配置 → 高级 → 板卡配置与图形接入」核对。'
        : '可在「系统配置 → 串口与登录 → 登录默认值」为不同系统设置账号。'),
      builtin && settings?.mode === 'linux' && !locked && source !== 'board' && source !== 'port' &&
        h(Fragment, null,
          h('div', {class:'probe-login-once'},
            h('label', {for:'probe-settings-login-os'}, '本次登录系统'),
            loginSelector('本次登录系统', state.loginOS || '', value => actions.login(state, value), 'probe-settings-login-os'),
            h('button', {type:'button', id:'probe-settings-identify-once', onClick:() => actions.identify(state)}, '立即识别')),
          h('p', null, '错过开机信息时，可选择已知系统再点「立即识别」。只用于本次串口登录，保存设置不会记住该选择。'))),
    h('div', {id:'probe-settings-default', hidden:!settings || !builtin},
      h('details', null, h('summary', null, '查看内置探测命令'),
        h('pre', {id:'probe-settings-default-command', ...literal}, settings?.default_command || ''))),
    h('label', {id:'probe-settings-command-field', class:'probe-settings-field', hidden:!settings || !custom},
      '探测命令', h('textarea', {id:'probe-settings-command', ...literal, spellcheck:false, maxLength:16384,
        readOnly:!custom, disabled:locked || state.mode === 'manual',
        value:custom ? state.custom : builtin ? settings?.default_command || '' : '',
        onInput:(event: import('preact').TargetedEvent<HTMLTextAreaElement>) => actions.command(state, event.currentTarget.value)})),
    h('p', {id:'probe-settings-custom-help', hidden:!settings || !custom},
      '自定义命令在板端 POSIX shell 中执行，可输出 HOST=、SERIAL=、MODEL=、SSHD= 和 IP= 字段。不输出序列号也能保留探测结果；不会据此合并设备档案。'),
    h('div', {class:'agent-share-actions probe-actions'},
      h('button', {class:'pri', id:'probe-settings-save', type:'button', hidden:!settings || !!state.retry,
        disabled:!canSave(state), onClick:() => actions.save(state)}, '保存设置'),
      state.retry && h('button', {id:'probe-settings-reload', type:'button', onClick:actions.reload}, '重新读取设置'),
      h('span', {id:'probe-settings-status', role:'status'}, state.status),
      !state.status && settings && h('span', null, '保存只更新设置，不向串口发送命令。')));
}

function create(options: Options) {
  const dialog = ui.byId('probe-settings-dialog') as HTMLDialogElement;
  let active: Editor | null = null;
  // The packaged 1.19.117 dialog already contains static fields.
  dialog.textContent = '';

  function current(state: Editor | null): state is Editor {
    return !!state && active === state && options.currentConnection(state.view, state.connectionId);
  }
  function draw(state: Editor) {
    render(h(ProbeForm, {state, actions}), dialog);
  }
  function clear() {
    active?.reader?.abort();
    active = null;
    render(null, dialog);
  }
  function close() {
    if (!active && !dialog.open) return;
    clear();
    if (dialog.open) dialog.close();
  }
  async function open() {
    const view = options.current();
    const connectionId = view?.connectionId;
    if (!view || !connectionId || !options.currentConnection(view, connectionId)) {
      ui.showTerminalStatus(' 当前连接不可用，请刷新设备列表后重试');
      return;
    }
    const state: Editor = {view, connectionId, target:options.portLabel(view.key),
      mode:'', custom:'', saving:false, status:'正在读取探测设置…'};
    active?.reader?.abort();
    const reader = state.reader = new AbortController();
    const timeout = setTimeout(() => reader.abort(), 5000);
    active = state;
    draw(state);
    if (!dialog.open) dialog.showModal();
    try {
      const query = new URLSearchParams({key:view.key, connection_id:connectionId});
      const response = await ui.fetch('/api/probe-settings?' + query, {cache:'no-store', signal:reader.signal});
      const data: Settings & {error?: string} = await response.json();
      if (!response.ok) throw new Error(data.error || '读取探测设置失败');
      if (!current(state)) return;
      if (reader.signal.aborted || !Object.prototype.hasOwnProperty.call(modes, data.mode) ||
          (data.connection_id && data.connection_id !== connectionId)) throw new Error('读取探测设置失败');
      state.settings = data;
      state.mode = data.mode;
      state.custom = typeof data.command === 'string' ? data.command : '';
      state.status = '';
    } catch (error) {
      if (!current(state)) return;
      state.retry = true;
      state.status = reader.signal.aborted ? '读取超时，尚未获取当前设置。' : error instanceof Error ? error.message : String(error);
    } finally {
      clearTimeout(timeout);
      state.reader = undefined;
    }
    draw(state);
  }
  async function save(state: Editor) {
    if (!current(state) || !canSave(state)) return;
    state.saving = true;
    state.status = '正在保存探测设置…';
    draw(state);
    const writer = new AbortController();
    const timeout = setTimeout(() => writer.abort(), 10000);
    let rejected = false;
    let detail = '';
    try {
      const response = await ui.fetch('/api/probe-settings', {method:'POST', signal:writer.signal, headers:{'Content-Type':'application/json'},
        body:JSON.stringify({key:state.view.key, connection_id:state.connectionId, mode:state.mode,
          command:state.mode === 'custom' ? state.custom : ''})});
      const receipt: Partial<Settings> & {ok?: boolean; error?: string} = await response.json();
      if (!current(state)) return;
      if (!response.ok || receipt.ok === false) {
        rejected = response.status < 500;
        detail = receipt.error || '保存探测设置失败';
        throw new Error(detail);
      }
      if (writer.signal.aborted || !state.mode || (receipt.connection_id && receipt.connection_id !== state.connectionId) ||
          (receipt.mode ? receipt.mode !== state.mode : receipt.ok !== true) ||
          (state.mode === 'custom' && receipt.command !== undefined && receipt.command !== state.custom)) {
        throw new Error('保存探测设置失败');
      }
      state.settings = {...state.settings, ...receipt, mode:state.mode, command:state.mode === 'custom' ? state.custom : ''};
      state.status = '设置已保存，未发送串口命令。';
    } catch {
      if (!current(state)) return;
      state.retry = !rejected;
      state.status = rejected ? detail : '保存结果未确认，请重新读取设置后核对。';
      if (!rejected && detail) state.status += ' ' + detail;
    } finally {
      clearTimeout(timeout);
    }
    state.saving = false;
    draw(state);
    if (!state.retry && !rejected) options.refreshDevices();
  }
  const actions: Actions = {
    close(state) { if (active === state) close(); },
    save, reload:open,
    login(state, value) {
      if (!current(state)) return;
      state.loginOS = value;
      draw(state);
    },
    identify(state) {
      if (!current(state) || !canSave(state) || state.mode !== 'linux' || state.settings?.mode !== 'linux') return;
      close();
      options.identify(state.loginOS || undefined);
    },
    mode(state, value) {
      if (!current(state) || !state.settings || state.saving || state.retry) return;
      if (value !== 'linux' && value !== 'custom' && value !== 'manual') return;
      state.status = '';
      state.loginOS = undefined;
      state.mode = value;
      draw(state);
    },
    command(state, value) {
      if (!current(state) || !state.settings || state.mode !== 'custom' || state.saving || state.retry) return;
      state.status = '';
      state.custom = value;
      draw(state);
    },
  };
  dialog.addEventListener('cancel', event => { event.preventDefault(); close(); });
  dialog.addEventListener('close', () => { if (!dialog.open) clear(); });
  return {open, close, check() { if (active && !current(active)) close(); }};
}

export const probeSettings = {create};
