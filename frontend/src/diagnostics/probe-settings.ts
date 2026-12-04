/* Per-port probe preferences share the existing diagnostics Web asset. */
const deckLabProbeSettings = (function (browser: Window) {
  'use strict';

  type Mode = 'linux' | 'custom' | 'manual';
  interface DeviceView {key: string; connectionId?: string}
  interface Options {
    current(): DeviceView | null;
    currentConnection(view: DeviceView, connectionId: string): boolean;
    portLabel(key: string): string;
    refreshDevices(): void;
  }
  interface Settings {
    mode?: Mode;
    command?: string;
    default_command?: string;
    login_os_family?: string;
    console_login_override?: boolean;
  }
  interface Editor {
    view: DeviceView; connectionId: string; target: string;
    settings?: Settings; mode: Mode; custom: string; saving: boolean; status: string;
  }
  interface Actions {
    close(state: Editor): void;
    save(state: Editor): void;
    mode(state: Editor, value: string): void;
    command(state: Editor, value: string): void;
  }

  const {h, Fragment, render} = browser.preact;
  const ui = browser.DeckLabUI;
  const literal = {'data-i18n-ignore':''};
  const families = new Map([
    ['debian', ['当前识别为 Debian', '自动登录按 Debian 的默认账号处理。']],
    ['bianbu', ['当前识别为 Bianbu', '自动登录按 Bianbu 的默认账号处理。']],
    ['buildroot', ['当前识别为 Buildroot', '自动登录按 Buildroot 的默认账号处理。']],
  ]);

  function canSave(state: Editor) {
    return !!state.settings && !state.saving && (state.mode !== 'custom' || !!state.custom.trim());
  }

  function ProbeForm({state, actions}: {state: Editor; actions: Actions}) {
    const settings = state.settings;
    const builtin = state.mode === 'linux', custom = state.mode === 'custom';
    const locked = !settings || state.saving;
    const [os, login] = families.get(settings?.login_os_family || '') || [];
    return h(Fragment, null,
      h('div', {class:'agent-share-head'}, h('strong', {id:'probe-settings-title'}, '探测设置'),
        h('button', {id:'probe-settings-close', type:'button', onClick:() => actions.close(state)}, '关闭')),
      h('p', {id:'probe-settings-target', ...literal}, state.target),
      h('p', null, '设置保存在当前串口位置，换板后仍沿用。识别不是终端访问或分享给 AI 的前提。'),
      h('label', {class:'probe-settings-field'}, '探测方式', h('select', {id:'probe-settings-mode',
        value:state.mode, disabled:locked, onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => actions.mode(state, event.currentTarget.value)},
        h('option', {value:'linux'}, '内置 Linux 探测'), h('option', {value:'custom'}, '自定义 shell 命令'),
        h('option', {value:'manual'}, '仅使用终端，不自动探测'))),
      h('section', {id:'probe-settings-login', hidden:!settings || state.mode === 'manual'},
        h('p', {id:'probe-settings-os'}, os || '当前系统类型待识别'),
        h('p', {id:'probe-settings-login-policy'}, settings?.console_login_override
          ? '自动登录使用已配置的串口凭据。' : login || '自动登录会先根据启动输出判断系统。')),
      h('div', {id:'probe-settings-default', hidden:!settings || !builtin},
        h('p', null, '内置探测在登录后读取设备身份和系统信息。'),
        h('details', null, h('summary', null, '查看内置探测命令'),
          h('pre', {id:'probe-settings-default-command', ...literal}, settings?.default_command || ''))),
      h('label', {id:'probe-settings-command-field', class:'probe-settings-field', hidden:!settings || !custom},
        '探测命令', h('textarea', {id:'probe-settings-command', ...literal, spellcheck:false, maxLength:16384,
          readOnly:!custom, disabled:locked || state.mode === 'manual',
          value:custom ? state.custom : builtin ? settings?.default_command || '' : '',
          onInput:(event: import('preact').TargetedEvent<HTMLTextAreaElement>) => actions.command(state, event.currentTarget.value)})),
      h('p', {id:'probe-settings-custom-help', hidden:!settings || !custom},
        '自定义命令在板端 POSIX shell 中执行，可输出 HOST=、SERIAL=、MODEL=、SSHD= 和 IP= 字段。不输出序列号也能保留探测结果；不会据此合并设备档案。'),
      h('div', {class:'agent-share-actions'}, h('button', {class:'pri', id:'probe-settings-save', type:'button',
        disabled:!canSave(state), onClick:() => actions.save(state)}, '保存设置'),
        h('span', {id:'probe-settings-status', role:'status'}, state.status)),
      h('p', null, '保存不会发送命令；点击“识别设备”时执行。其他控制台可选择仅使用终端。'));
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
        ui.byId('d-status').textContent = ' 当前连接不可用，请刷新设备列表后重试';
        return;
      }
      const state: Editor = {view, connectionId, target:options.portLabel(view.key),
        mode:'linux', custom:'', saving:false, status:'正在读取探测设置…'};
      active = state;
      draw(state);
      if (!dialog.open) dialog.showModal();
      try {
        const query = new URLSearchParams({key:view.key, connection_id:connectionId});
        const response = await ui.fetch('/api/probe-settings?' + query, {cache:'no-store'});
        const data: Settings & {error?: string} = await response.json();
        if (!response.ok) throw new Error(data.error || '读取探测设置失败');
        if (!current(state)) return;
        state.settings = data;
        state.mode = data.mode || 'linux';
        state.custom = typeof data.command === 'string' ? data.command : '';
        state.status = '';
      } catch (error) {
        if (!current(state)) return;
        state.status = error instanceof Error ? error.message : String(error);
      }
      draw(state);
    }
    async function save(state: Editor) {
      if (!current(state) || !canSave(state)) return;
      state.saving = true;
      state.status = '正在保存探测设置…';
      draw(state);
      try {
        const response = await ui.fetch('/api/probe-settings', {method:'POST', headers:{'Content-Type':'application/json'},
          body:JSON.stringify({key:state.view.key, connection_id:state.connectionId, mode:state.mode,
            command:state.mode === 'custom' ? state.custom : ''})});
        const receipt: {ok?: boolean; error?: string} = await response.json();
        if (!response.ok || receipt.ok === false) throw new Error(receipt.error || '保存探测设置失败');
        if (!current(state)) return;
        state.status = '已保存；识别设备时使用此设置';
        options.refreshDevices();
      } catch (error) {
        if (!current(state)) return;
        state.status = error instanceof Error ? error.message : String(error);
      }
      state.saving = false;
      draw(state);
    }
    const actions: Actions = {
      close(state) { if (active === state) close(); },
      save,
      mode(state, value) {
        if (!current(state) || !state.settings || state.saving) return;
        if (value !== 'linux' && value !== 'custom' && value !== 'manual') return;
        state.mode = value;
        draw(state);
      },
      command(state, value) {
        if (!current(state) || !state.settings || state.mode !== 'custom' || state.saving) return;
        state.custom = value;
        draw(state);
      },
    };
    dialog.addEventListener('cancel', event => { event.preventDefault(); close(); });
    dialog.addEventListener('close', () => { if (!dialog.open) clear(); });
    ui.byId('b-probe-settings').addEventListener('click', open);
    return {close, check() { if (active && !current(active)) close(); }};
  }

  const registered = {create};
  Object.assign(browser, {DeckLabProbeSettings:registered});
  return registered;
})(window);
