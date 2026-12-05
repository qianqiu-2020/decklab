/* Desktop controls and credentials. The desktop transport owns sessions and frames. */
const deckLabDesktopUI = (function (global: Window & typeof globalThis) {
  'use strict';

  const {h, render, Fragment} = global.preact;
  const credentialsCommand = 'sudo grdctl --system status --show-credentials';
  const protocols = [['rdp', 'RDP（网络）'], ['rdp-usb', 'RDP（USB）'],
    ['vnc', 'VNC（网络）'], ['wayvnc-usb', 'WayVNC（USB）']] as const;
  const policies = [['accept', '不校验（默认）'], ['system', '校验系统信任链'], ['pin', '固定证书指纹']] as const;
  const scales = [['fit', '适应窗口'], ['0.5', '50%'], ['0.75', '75%'], ['1', '100%'],
    ['1.5', '150%'], ['2', '200%']] as const;
  type Protocol = typeof protocols[number][0];
  type Policy = typeof policies[number][0];
  type Scale = typeof scales[number][0];
  type Provider = 'rdp' | 'vnc';
  type SelectChange = import('preact').TargetedEvent<HTMLSelectElement>;
  type Setup = DeckLabDesktopConnection.Setup;
  type Service = DeckLabDesktopConnection.Service;
  interface Draft {
    protocol: Protocol;
    host: string;
    port: string;
    username: string;
    password: string;
    policy: Policy;
    certificate: string;
    trust: boolean;
    allowAgent: boolean;
    candidate: string;
  }
  interface EditorState {
    draft: Draft;
    setup: Setup | null;
    visible: boolean;
    session: boolean;
    opening: boolean;
    detecting: boolean;
    saving: boolean;
    candidates: Service[];
    message: string;
    discovery: string;
    credentialsMessage: string;
  }
  type Scope = DeckLabDesktopConnection.Scope;
  type Configure = Scope & {revision: string; provider: Provider; allow_agent: boolean;
    transport?: 'usb'; host?: string; port?: number; username?: string; password?: string; reuse_password?: boolean;
    certificate_policy?: Policy | ''; certificate_sha256?: string; trust_certificate?: boolean; candidate_id?: string};
  interface Entry {available: boolean; identified: boolean; previewAllowed: boolean; active: boolean; observing: boolean}
  interface SessionControls {settings: boolean; actions: boolean; replace: boolean; fullscreen: boolean; scale: Scale}
  interface ComponentState {
    visible: boolean;
    message: string;
    install: boolean;
    reconnect: boolean;
    download?: {url: string; name: string; sha256: string};
    command?: string;
  }
  interface ErrorDetails {details: string; canReconnectWithoutPin: boolean}
  interface Actions {
    open: () => void;
    observe: () => void;
    settings: () => void;
    reconnect: () => void;
    replace: () => void;
    disconnect: () => void;
    fullscreen: () => void;
    scale: (value: Scale) => void;
    moveWizard: () => void;
    install: () => void;
    reconnectComponent: () => void;
    copyError: (text: string) => void;
    reconnectWithoutPin: () => void;
    closeSetup: () => void;
    detect: () => void;
    save: () => void;
    stageCommand: (command: string) => string;
    copyCommand: (command: string) => boolean;
  }

  function translate(text: string): string { return global.DeckLabI18n?.translate(text) ?? text; }
  function option<T extends string>([value, label]: readonly [T, string]) {
    return h('option', {key:value, value}, label);
  }
  function isUsb(method: Protocol): boolean { return method === 'rdp-usb' || method === 'wayvnc-usb'; }
  function emptyDraft(): Draft {
    return {protocol:'rdp', host:'', port:'3389', username:'', password:'', policy:'accept',
      certificate:'', trust:true, allowAgent:false, candidate:''};
  }
  function credentialTarget(draft: Draft): string {
    return JSON.stringify([draft.protocol, draft.host.trim(), Number(draft.port),
      draft.protocol === 'rdp' ? draft.username : '']);
  }

  function DesktopEntry({state, actions}: {state: Entry; actions: Actions}) {
    return h(Fragment, null,
      h('button', {id:'b-desktop-observe', type:'button', 'aria-controls':'desktop-panel',
        'aria-pressed':state.observing, hidden:!state.previewAllowed, onClick:actions.observe}, '旁观桌面'),
      h('button', {id:'b-desktop', type:'button', 'aria-controls':'desktop-panel', 'aria-pressed':state.active,
        title:state.identified ? '' : translate('请先识别设备，再连接远程桌面'),
        disabled:!state.identified, onClick:actions.open},
        h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-device-desktop'})), '桌面'));
  }

  function DesktopControls({state, actions, onScale}: {state: SessionControls; actions: Actions; onScale(value: Scale): void}) {
    return h(Fragment, null,
      h('button', {id:'desktop-settings', type:'button', hidden:!state.settings, onClick:actions.settings}, '连接设置'),
      h('span', {id:'desktop-session-actions', className:'desktop-actions', hidden:!state.actions},
        h('label', {className:'desktop-scale-label'}, '缩放 ',
          h('select', {id:'desktop-scale', 'aria-label':'桌面缩放', value:state.scale, onChange:(event: SelectChange) => {
            const entry = scales.find(([value]) => value === event.currentTarget.value);
            if (entry) onScale(entry[0]);
          }}, scales.map(option))),
        h('button', {id:'desktop-fullscreen', type:'button', onClick:actions.fullscreen}, state.fullscreen ? '退出全屏' : '全屏'),
        h('button', {id:'desktop-refresh', type:'button', onClick:actions.reconnect}, '重新连接画面'),
        h('button', {id:'desktop-replace', type:'button', hidden:!state.replace, onClick:actions.replace}, '断开原连接并连接'),
        h('button', {id:'desktop-disconnect', type:'button', onClick:actions.disconnect}, '断开连接')));
  }

  function LoginGuide({text, allowMove, onMove}: {text: string; allowMove: boolean; onMove: () => void}) {
    return h(Fragment, null,
      h('span', {id:'desktop-login-stage', role:'status'}, translate(text)),
      h('button', {id:'desktop-move-wizard', type:'button', hidden:!allowMove, onClick:onMove}, '只看到壁纸？将向导移到远程屏'));
  }

  function DesktopComponent({state, actions}: {state: ComponentState; actions: Actions}) {
    const download = state.download;
    return h(Fragment, null,
      h('p', {id:'desktop-component-status', role:'status'}, translate(state.message)),
      h('div', {className:'desktop-actions'},
        h('button', {id:'desktop-component-install', className:'pri', type:'button',
          hidden:!state.install, onClick:actions.install}, '在此工位安装'),
        h('a', {id:'desktop-component-download', target:'_blank', rel:'noopener noreferrer',
          href:download?.url || '', hidden:!download, 'data-i18n-ignore':''}, download?.name || ''),
        h('button', {id:'desktop-component-reconnect', type:'button',
          hidden:!state.reconnect, onClick:actions.reconnectComponent}, '重新连接桌面')),
      h('code', {id:'desktop-component-digest', hidden:!download}, download ? 'SHA-256 ' + download.sha256 : ''),
      h('code', {id:'desktop-component-command', hidden:!state.command}, state.command || ''));
  }

  function DesktopError({error, actions}: {error: ErrorDetails | null; actions: Actions}) {
    return h(Fragment, null,
      h('summary', null, '连接错误详情'),
      h('pre', {id:'desktop-error-details', 'data-i18n-ignore':''}, error?.details || ''),
      h('button', {id:'desktop-error-copy', type:'button', onClick:() => actions.copyError(error?.details || '')}, '复制错误详情'),
      h('button', {id:'desktop-connect-without-pin', type:'button', hidden:!error?.canReconnectWithoutPin,
        onClick:actions.reconnectWithoutPin}, '关闭证书校验并重连'));
  }

  function credentialHelp(state: EditorState, actions: Actions, command: (reported: string) => void) {
    const family = state.setup?.os_family;
    return h('div', {id:'desktop-rdp-help', className:'desktop-connection-help',
      hidden:state.draft.protocol !== 'rdp' || (!!family && family !== 'debian')},
    h('p', null, h('strong', null, 'Debian GNOME 远程登录'),
      h('span', null, '（GDM，通常 3389）：入口用户默认为 rdp；连接后再用 Linux 用户登录。')),
    h('p', null, h('span', null, '在开发板串口查看入口账号和密码：'),
      h('code', {id:'desktop-credentials-command', 'data-i18n-ignore':''}, credentialsCommand),
      h('button', {id:'desktop-credentials-stage', type:'button',
        onClick:() => command(actions.stageCommand(credentialsCommand))}, '填入串口'), ' ',
      h('button', {id:'desktop-credentials-copy', type:'button',
        onClick:() => command(actions.copyCommand(credentialsCommand) ? '已复制' : '复制失败，请手动选择命令')}, '复制命令')),
    h('span', {id:'desktop-command-status', role:'status'}, translate(state.credentialsMessage)),
    h('p', null, h('strong', null, '当前用户桌面共享'),
      h('span', null, '：使用“设置 → 系统 → 远程桌面 → 桌面共享”中显示的独立账号和密码；3389 被占用时通常使用 3390，端口以设置页为准。')));
  }

  function stockHelp(state: EditorState) {
    const family = state.setup?.os_family;
    const method = state.draft.protocol;
    if (method === 'rdp-usb')
      return '通过 USB 连接 Debian GNOME 的远程登录或首次设置。DeckLab 自动读取入口，登录系统时仍需输入 Linux 账号。';
    if (method === 'wayvnc-usb') return '连接时通过 USB 确认板上有可用的 Bianbu LXQt 桌面，无需开放 VNC 端口。';
    if (state.setup?.connection?.provider) return '';
    if (family === 'buildroot') return 'Buildroot 默认不提供远程桌面；自行启用后可手动连接。';
    if (family === 'bianbu') return '已连接 USB 调试线的 Bianbu LXQt 可直接打开桌面。手动使用网络连接时，请先在板上启用 VNC 或 RDP。';
    return '';
  }

  interface EditorBindings {
    state: EditorState;
    actions: Actions;
    change: <K extends keyof Draft>(field: K, value: Draft[K]) => void;
    choose: (id: string) => void;
    command: (reported: string) => void;
  }

  function ConnectionEditor({state, actions, change, choose, command}: EditorBindings) {
    const draft = state.draft;
    const rdp = draft.protocol === 'rdp', usb = isUsb(draft.protocol), pinned = rdp && draft.policy === 'pin';
    const help = stockHelp(state);
    return h(Fragment, null,
      h('div', {className:'desktop-detection'}, h('strong', null, '远程桌面设置'),
        h('button', {id:'desktop-setup-close', type:'button', onClick:actions.closeSetup}, '关闭'),
        h('button', {id:'desktop-detect', type:'button', hidden:usb, disabled:state.detecting || state.saving,
          onClick:actions.detect}, '重新检测'),
        h('span', {id:'desktop-detect-status', role:'status'}, translate(state.discovery))),
      h('label', {id:'desktop-services-field', hidden:usb || !state.candidates.length}, '发现的服务',
        h('select', {id:'desktop-services', value:draft.candidate,
          onChange:(event: SelectChange) => choose(event.currentTarget.value)},
          h('option', {value:''}, '手工填写'),
          state.candidates.map(service => h('option', {key:service.id, value:service.id, disabled:!!service.error},
            service.provider.toUpperCase() + ' · ' + service.host + ':' + service.port + (service.error ? ' · ' + service.error : ''))))),
      h('div', {className:'desktop-connection-fields'},
        h('label', null, '连接方式',
          h('select', {id:'desktop-protocol', value:draft.protocol, onChange:(event: SelectChange) => {
            const entry = protocols.find(([value]) => value === event.currentTarget.value);
            if (entry) change('protocol', entry[0]);
          }}, protocols.map(option))),
        h('label', {id:'desktop-host-field', hidden:usb}, '主机或 IP',
          h('input', {id:'desktop-host', autocomplete:'off', spellcheck:false, required:!usb,
            value:draft.host, onInput:event => change('host', event.currentTarget.value)})),
        h('label', {id:'desktop-port-field', hidden:usb}, '端口',
          h('input', {id:'desktop-port', type:'number', min:1, max:65535, required:!usb,
            value:draft.port, onInput:event => change('port', event.currentTarget.value)})),
        h('label', {id:'desktop-user-field', hidden:!rdp}, '用户名',
          h('input', {id:'desktop-user', autocomplete:'off', spellcheck:false, required:rdp,
            value:draft.username, onInput:event => change('username', event.currentTarget.value)})),
        h('label', {id:'desktop-password-field', hidden:usb}, '密码',
          h('input', {id:'desktop-password', type:'password', autocomplete:'new-password',
            placeholder:state.setup?.connection?.password_saved ? translate('已保存，留空保留') : '',
            value:draft.password, onInput:event => change('password', event.currentTarget.value)}))),
      h('details', {id:'desktop-certificate-field', hidden:!rdp}, h('summary', null, '证书校验'),
        h('label', null, '证书策略',
          h('select', {id:'desktop-certificate-policy', value:draft.policy, onChange:(event: SelectChange) => {
            const entry = policies.find(([value]) => value === event.currentTarget.value);
            if (entry) change('policy', entry[0]);
          }}, policies.map(option))),
        h('label', {id:'desktop-pin-field', hidden:!pinned}, '服务器证书 SHA256',
          h('input', {id:'desktop-certificate', autocomplete:'off', spellcheck:false,
            value:draft.certificate, onInput:event => change('certificate', event.currentTarget.value)})),
        h('label', {id:'desktop-trust-field', className:'desktop-check', hidden:!pinned || !draft.certificate.trim(),
          title:'保存并连接后固定当前指纹；后续证书不匹配时拒绝连接'},
          h('input', {id:'desktop-trust', type:'checkbox', checked:draft.trust,
            onChange:event => change('trust', event.currentTarget.checked)}), '信任并固定此证书指纹')),
      h('p', {id:'desktop-stock-help', className:'log-note', hidden:!help}, translate(help)),
      credentialHelp(state, actions, command),
      h('label', {className:'desktop-check'},
        h('input', {id:'desktop-agent', type:'checkbox', checked:draft.allowAgent,
          onChange:event => change('allowAgent', event.currentTarget.checked)}), '允许持有该设备授权的 AI 使用桌面'),
      h('div', {className:'desktop-connection-footer'},
        h('button', {id:'desktop-save-connect', className:'pri', type:'submit',
          disabled:state.opening || state.detecting || state.saving}, state.session ? '保存并重新连接' : '保存并连接'),
        h('span', {id:'desktop-connection-status', role:'status'}, translate(state.message))));
  }

  function editor(byId: (id: string) => HTMLElement, actions: Actions): DeckLabDesktopConnection.Editor {
    const root = byId('desktop-connection') as HTMLFormElement;
    const state: EditorState = {draft:emptyDraft(), setup:null, visible:false, session:false, opening:false,
      detecting:false, saving:false, candidates:[], message:'', discovery:'', credentialsMessage:''};
    let edits = 0, suggested = false;

    function draw() {
      root.hidden = !state.visible;
      render(h(ConnectionEditor, {state, actions, change, choose,
        command: reported => { state.credentialsMessage = reported; draw(); }}), root);
    }

    function updateSuggestion() {
      const draft = state.draft;
      if (state.setup?.os_family !== 'debian' || state.setup.connection?.provider || (draft.username && !suggested)) return;
      suggested = draft.protocol === 'rdp' && Number(draft.port) === 3389;
      draft.username = suggested ? 'rdp' : '';
    }

    function change<K extends keyof Draft>(field: K, value: Draft[K]) {
      const draft = state.draft;
      const previous = credentialTarget(draft);
      draft[field] = value;
      edits++;
      if (field === 'protocol' || field === 'host' || field === 'port') {
        draft.candidate = ''; draft.certificate = ''; draft.trust = false;
        if (field === 'protocol') draft.port = draft.protocol === 'rdp' ? '3389' : '5900';
      }
      if (field === 'username') suggested = false;
      if (field === 'certificate') { draft.candidate = ''; draft.trust = true; }
      if (field === 'protocol' || field === 'host' || field === 'port') updateSuggestion();
      if (credentialTarget(draft) !== previous) draft.password = '';
      draw();
    }

    function choose(id: string) {
      const draft = state.draft;
      const service = state.candidates.find(item => item.id === id && !item.error);
      edits++;
      draft.candidate = service?.id || '';
      if (service) {
        const previous = credentialTarget(draft);
        draft.protocol = service.provider;
        draft.host = service.host;
        draft.port = String(service.port);
        draft.certificate = service.certificate_sha256 || '';
        draft.trust = true;
        state.message = '';
        updateSuggestion();
        if (credentialTarget(draft) !== previous) draft.password = '';
      }
      draw();
    }

    function fill(setup: Setup) {
      const saved = setup.connection || {};
      const protocol = saved.transport === 'usb' ? (saved.provider === 'rdp' ? 'rdp-usb' : 'wayvnc-usb')
        : saved.provider || (setup.os_family === 'bianbu' ? 'wayvnc-usb' : 'rdp');
      state.setup = setup;
      state.draft = {protocol, host:saved.host || setup.hosts?.[0] || '', port:String(saved.port || 3389),
        username:saved.username || setup.suggested_user || '', password:'',
        policy:saved.certificate_policy || (saved.certificate_sha256 ? 'pin' : 'accept'),
        certificate:saved.certificate_sha256 || '', trust:true, allowAgent:!!saved.allow_agent, candidate:''};
      suggested = false;
      updateSuggestion();
      draw();
    }

    function makeRequest(scope: Scope): Configure | undefined {
      const setup = state.setup;
      if (!setup) return undefined;
      const saved = setup.connection || {};
      const draft = state.draft;
      const base = {...scope, revision:setup.revision, allow_agent:draft.allowAgent};
      if (isUsb(draft.protocol))
        return {...base, provider:draft.protocol === 'rdp-usb' ? 'rdp' : 'vnc', transport:'usb'};

      const provider = draft.protocol === 'rdp' ? 'rdp' : 'vnc';
      const host = draft.host.trim(), port = Number(draft.port), username = provider === 'rdp' ? draft.username : '';
      const policy = provider === 'rdp' ? draft.policy : '';
      const certificate = policy === 'pin' ? draft.certificate.trim() : '';
      const trust = policy === 'pin' && draft.trust;
      if (policy === 'pin' && !/^[0-9a-f]{64}$/i.test(certificate)) {
        message('RDP 证书指纹必须是完整的 SHA256');
        return undefined;
      }
      const sameHost = saved.provider === provider && saved.host === host && saved.port === port;
      if (certificate && !trust && (!sameHost || (saved.certificate_sha256 || '').toLowerCase() !== certificate.toLowerCase())) {
        message('请核对并确认首次观察到的 RDP 证书指纹');
        return undefined;
      }
      const request: Configure = {...base, provider, host, port, username,
        certificate_policy:policy, certificate_sha256:certificate, trust_certificate:trust};
      if (draft.password) request.password = draft.password;
      else if (sameHost && saved.username === username && saved.password_saved) request.reuse_password = true;
      if (draft.candidate) request.candidate_id = draft.candidate;
      return request;
    }

    function message(text: string) { state.message = text; draw(); }
    root.addEventListener('submit', event => { event.preventDefault(); actions.save(); });
    draw();
    return {
      draw, fill, makeRequest, message,
      show(session: boolean) { state.visible = true; state.session = session; message(''); },
      hide() {
        if (!state.visible) return;
        state.visible = false; state.draft.password = ''; state.credentialsMessage = ''; draw();
      },
      reset() {
        state.setup = null; state.draft = emptyDraft(); state.candidates = []; state.discovery = '';
        state.visible = false; state.opening = false; state.detecting = false; state.saving = false;
        state.session = false; state.credentialsMessage = ''; state.message = ''; suggested = false;
        edits++; draw();
      },
      isOpen: () => state.visible,
      focus: () => byId(isUsb(state.draft.protocol) ? 'desktop-protocol' : 'desktop-host').focus(),
      setSession(available: boolean) { state.session = available; draw(); },
      busy(opening: boolean, detecting: boolean, saving: boolean) {
        state.opening = opening; state.detecting = detecting; state.saving = saving; draw();
      },
      unpin() { change('policy', 'accept'); },
      discover(manual: boolean) {
        const draft = state.draft;
        if (isUsb(draft.protocol)) return null;
        const host = draft.host.trim(), generation = edits;
        const endpoint = manual && host ? {host, port:Number(draft.port), provider:draft.protocol} : {};
        return {endpoint, edited:() => edits !== generation};
      },
      discoveryMessage(text: string) { state.discovery = text; draw(); },
      offered(services: Service[], reason: string, autoChoose: boolean) {
        state.candidates = services; state.draft.candidate = ''; state.discovery = reason || '已发现可用服务';
        const available = services.filter(service => !service.error);
        if (autoChoose && available.length === 1) choose(available[0].id);
        else draw();
      },
    };
  }

  interface PanelVisibility {
    observing: boolean;
    screen: boolean;
    input: boolean;
  }

  function DesktopPanelLayout({observing, screen, input}: PanelVisibility) {
    // Each anchor's children are rendered by the component that owns its state.
    return h(Fragment, null,
      h('div', {className:'desktop-toolbar'},
        h('div', {id:'desktop-drag-handle', className:'desktop-heading'}),
        h('div', {id:'desktop-window-actions', className:'desktop-actions'})),
      h('div', {id:'desktop-control-bar', className:'desktop-control-bar', hidden:observing},
        h('div', {id:'desktop-controls', className:'desktop-actions'})),
      h('div', {id:'desktop-login-guide', className:'log-note', hidden:true}),
      h('section', {id:'desktop-component', className:'desktop-component', 'aria-label':'桌面组件', hidden:true}),
      h('details', {id:'desktop-error', className:'desktop-error', hidden:true}),
      h('div', {id:'desktop-screen', className:'desktop-screen', hidden:observing || !screen}),
      h('div', {id:'desktop-preview', className:'desktop-preview', hidden:!observing}),
      h('div', {id:'desktop-input-tools', className:'desktop-input-tools', hidden:observing || !input}),
      h('div', {id:'desktop-clipboard', className:'desktop-clipboard', hidden:true}));
  }

  function mountPanel(panel: HTMLElement) {
    let previous: PanelVisibility | undefined;
    function update(state: PanelVisibility) {
      if (previous?.observing === state.observing && previous.screen === state.screen && previous.input === state.input) return;
      render(h(DesktopPanelLayout, state), panel);
      previous = state;
    }
    update({observing:false, screen:true, input:true});
    return update;
  }

  function mount(byId: (id: string) => HTMLElement, actions: Actions) {
    const entry = byId('desktop-entry'), guide = byId('desktop-login-guide');
    const controls = byId('desktop-controls');
    const componentRoot = byId('desktop-component'), errorRoot = byId('desktop-error') as HTMLDetailsElement;
    const connection = editor(byId, actions);
    const entryState: Entry = {available:false, identified:false, previewAllowed:false, active:false, observing:false};
    const controlState: SessionControls = {settings:false, actions:true, replace:false, fullscreen:false, scale:'fit'};
    let error: ErrorDetails | null = null;
    let guideText = '', allowMove = false;
    const emptyComponent = {visible:false, message:'', install:false, reconnect:false};
    let component: ComponentState = {...emptyComponent};

    function drawEntry() {
      entry.hidden = !entryState.available;
      render(h(DesktopEntry, {state:entryState, actions}), entry);
    }
    function drawControls() { render(h(DesktopControls, {state:controlState, actions, onScale:setScale}), controls); }
    function setScale(value: Scale) {
      controlState.scale = value;
      drawControls();
      actions.scale(value);
    }
    function drawGuide() {
      guide.hidden = !guideText;
      render(h(LoginGuide, {text:guideText, allowMove, onMove:actions.moveWizard}), guide);
    }
    function drawComponent() {
      componentRoot.hidden = !component.visible;
      render(h(DesktopComponent, {state:component, actions}), componentRoot);
    }
    function drawError() {
      errorRoot.hidden = !error;
      render(h(DesktopError, {error, actions}), errorRoot);
    }
    function draw() {
      drawEntry(); drawControls(); drawGuide(); drawComponent(); drawError(); connection.draw();
    }
    draw();
    return {
      connection, draw,
      entry(patch: Partial<Entry>) { Object.assign(entryState, patch); drawEntry(); },
      controls(patch: Partial<SessionControls>) { Object.assign(controlState, patch); drawControls(); },
      scale: () => controlState.scale,
      login(text: string, canMove: boolean) { guideText = text; allowMove = canMove; drawGuide(); },
      hideLogin() { guideText = ''; drawGuide(); },
      clearComponent() { component = {...emptyComponent}; drawComponent(); },
      component(patch: Partial<ComponentState>) { Object.assign(component, patch); drawComponent(); },
      canReconnectWithoutPin: () => !!error?.canReconnectWithoutPin,
      error(value: ErrorDetails | null) { error = value; errorRoot.open = false; drawError(); },
    };
  }

  interface ObservationTarget {key: string; serial?: string; connectionId?: string}
  interface ObservationScope {key: string; serial: string; connection_id: string}
  interface DesktopTransport {provider?: string; transport?: string}
  interface PreviewReply extends DesktopTransport {state?: string; png_base64?: string}
  interface Observation {target: ObservationScope; controller: AbortController; timer?: number}
  interface PresentationOptions {
    request<T extends object>(url: string, payload?: object, init?: RequestInit): Promise<T>;
    getView(): ObservationTarget | null;
    canPreview(): boolean;
    close(): void;
    onLayout(active: boolean, observing: boolean): void;
    updateVisibility(state: PanelVisibility): void;
    inputStatus(text: string): void;
  }
  interface ScreenState {
    src?: string;
    note: string;
    raw?: boolean;
  }
  interface Position {x: number; y: number}
  interface Drag {id: number; start: Position; panel: Position}

  function transportLabel(session?: DesktopTransport) {
    if (session?.transport !== 'usb' && session?.transport !== 'network') return '';
    if (session.provider === 'vnc') return session.transport === 'usb' ? 'WayVNC（USB）' : 'VNC（网络）';
    if (session.provider === 'rdp') return session.transport === 'usb' ? 'RDP（USB）' : 'RDP（网络）';
    return '';
  }
  const waitingForDesktop = '等待此设备的桌面会话…';
  function DesktopPreview({state}: {state: ScreenState}) {
    return h(Fragment, null,
      h('img', {key:state.src ? 'frame' : 'empty', id:'desktop-preview-image',
        alt:translate('正在旁观的远程桌面画面'), ...(state.src ? {src:state.src} : {hidden:true})}),
      h('span', {id:'desktop-preview-status', role:'status', ...(state.raw ? {'data-i18n-ignore':''} : {})},
        state.raw ? state.note : translate(state.note)));
  }
  function DesktopHeading({observing, metadata}: {observing: boolean; metadata: string[]}) {
    return h(Fragment, null,
      h('strong', {id:'desktop-title'}, translate(observing ? '旁观桌面' : '远程桌面')),
      h('span', {id:'desktop-meta', 'data-i18n-ignore':''},
        [metadata[0], metadata[1] && translate(metadata[1]), metadata[2]].filter(Boolean).join(' · ')));
  }
  function DesktopWindowActions({floating, toggle, close}: {floating: boolean; toggle(): void; close(): void}) {
    return h(Fragment, null,
      h('button', {id:'desktop-float', type:'button', 'aria-pressed':String(floating), onClick:toggle},
        translate(floating ? '展开桌面' : '悬浮')),
      h('button', {id:'desktop-close', type:'button', onClick:close}, translate('收起桌面')));
  }

  function DesktopScreen({generation, overlay, readOnly, bindCanvas}: {
    generation: number; overlay: string; readOnly: boolean; bindCanvas(canvas: HTMLCanvasElement | null): void;
  }) {
    return h(Fragment, null,
      h('canvas', {key:generation, id:'desktop-image', width:640, height:480, tabIndex:0,
        role:'application', 'aria-label':translate(readOnly ? '只读远程桌面' : '远程桌面，点击画面后使用鼠标和键盘'),
        ref:bindCanvas}),
      h('div', {id:'desktop-overlay', className:'desktop-overlay', hidden:!overlay}, translate(overlay)));
  }

  function mountPresentation(byId: (id: string) => HTMLElement, options: PresentationOptions) {
    const panel = byId('desktop-panel'), detail = byId('detail'), handle = byId('desktop-drag-handle');
    const windowActions = byId('desktop-window-actions'), preview = byId('desktop-preview'), screen = byId('desktop-screen');
    let live = false, floating = false, liveScreen = true, inputTools = true;
    let observer: Observation | null = null, position: Position | null = null, drag: Drag | null = null;
    let metadata: string[] = [], status = '点击画面后控制桌面', overlay = '连接后显示远程桌面';
    let previewState: ScreenState = {note:waitingForDesktop};
    let canvas: HTMLCanvasElement | null = null, canvasGeneration = 0;
    let readOnly = false;
    const bindCanvas = (next: HTMLCanvasElement | null) => { canvas = next; };

    function setMetadata(serial: string, label = '', dimensions = '') {
      metadata = [serial, label, dimensions];
      drawHeading();
    }
    function drawHeading() {
      render(h(DesktopHeading, {observing:!!observer, metadata}), handle);
    }
    function drawPreview() {
      render(h(DesktopPreview, {state:previewState}), preview);
    }
    function drawScreen() {
      render(h(DesktopScreen, {generation:canvasGeneration, overlay, readOnly, bindCanvas}), screen);
    }
    function renewCanvas() {
      // Decode callbacks from an old stream can paint only its detached canvas.
      canvasGeneration++;
      readOnly = false;
      drawScreen();
      if (!canvas) throw new Error(translate('无法打开远程桌面画面'));
      return canvas;
    }
    function place() {
      if (!position || !floating || panel.hidden || panel.matches(':fullscreen')) return;
      const bounds = detail.getBoundingClientRect(), box = panel.getBoundingClientRect();
      const {borderLeftWidth, borderRightWidth, borderTopWidth, borderBottomWidth} = global.getComputedStyle(detail);
      // Grid tracks can have fractional dimensions. Integer DOM metrics can
      // place the viewer just outside its track, on top of the Agent sidebar.
      const width = bounds.width - parseFloat(borderLeftWidth) - parseFloat(borderRightWidth);
      const height = bounds.height - parseFloat(borderTopWidth) - parseFloat(borderBottomWidth);
      const x = Math.max(0, Math.min(position.x, width - box.width));
      const y = Math.max(0, Math.min(position.y, height - box.height));
      panel.style.setProperty('--desktop-left', x + 'px');
      panel.style.setProperty('--desktop-top', y + 'px');
      panel.classList.add('desktop-positioned');
    }
    function toggle() {
      floating = !floating;
      layout();
    }
    function updateVisibility() {
      options.updateVisibility({observing:!!observer, screen:liveScreen, input:inputTools});
    }
    function layout() {
      const show = live || !!observer;
      panel.hidden = !show;
      detail.classList.toggle('desktop-active', show && !floating);
      detail.classList.toggle('desktop-floating', show && floating);
      updateVisibility();
      render(h(DesktopWindowActions, {floating, toggle, close:options.close}), windowActions);
      options.onLayout(live, !!observer);
      place();
    }
    function redraw() {
      drawHeading();
      drawPreview();
      options.inputStatus(status);
      drawScreen();
      layout();
    }
    function sameTarget(target: ObservationTarget | null, active: Observation) {
      return target?.serial === active.target.serial && target.connectionId === active.target.connection_id;
    }
    function stopObservation() {
      const previous = observer;
      if (!previous) return false;
      observer = null;
      previous.controller.abort();
      global.clearTimeout(previous.timer);
      previewState = {note:waitingForDesktop};
      liveScreen = inputTools = true;
      updateVisibility();
      drawPreview();
      drawHeading();
      return true;
    }
    async function poll(active: Observation) {
      if (observer !== active) return;
      if (!sameTarget(options.getView(), active) || !options.canPreview()) {
        options.close();
        return;
      }
      const started = global.performance.now();
      const stillCurrent = () => observer === active && sameTarget(options.getView(), active) && options.canPreview();
      try {
        if (global.document.hidden) return;
        const reply = await options.request<PreviewReply>('/api/desktop/preview?' + new URLSearchParams({...active.target}),
          undefined, {signal:active.controller.signal});
        if (!stillCurrent()) return;
        if (reply.png_base64) {
          const src = 'data:image/png;base64,' + reply.png_base64;
          if (src !== previewState.src) {
            // A detached element decodes first so a temporary new frame does not blank the displayed one.
            const incoming = new global.Image();
            incoming.src = src;
            await incoming.decode();
            if (!stillCurrent()) return;
          }
          previewState = {src, note:'旁观中 · 鼠标和键盘留在本机'};
          setMetadata(active.target.serial, transportLabel(reply));
        } else if (reply.state === 'busy') {
          previewState = {src:previewState.src, note:previewState.src ? '正在获取下一帧 · 显示上一帧' : '正在获取桌面首帧…'};
        } else {
          previewState = {src:previewState.src, note:previewState.src ? '等待桌面会话恢复 · 显示上一帧' : waitingForDesktop};
        }
        drawPreview();
      } catch (error) {
        if (!stillCurrent()) return;
        const status = error instanceof Error && 'status' in error ? Number(error.status) : 0;
        previewState = {src:[401,403,404,409].includes(status) ? undefined : previewState.src,
          note:error instanceof Error ? error.message : String(error), raw:true};
        drawPreview();
      } finally {
        if (observer === active) active.timer = global.setTimeout(() => poll(active),
          Math.max(0, 1000 - (global.performance.now() - started)));
      }
    }
    function observe(target: ObservationTarget) {
      if (!target.serial || !target.connectionId || !options.canPreview() || observer) return;
      const active: Observation = {target:{key:target.key, serial:target.serial, connection_id:target.connectionId},
        controller:new AbortController()};
      observer = active;
      floating = true;
      previewState = {note:waitingForDesktop};
      setMetadata(target.serial);
      drawPreview();
      layout();
      byId('desktop-close').focus();
      poll(active);
    }

    // Keep the drag target across toolbar updates, including while it holds the pointer.
    handle.addEventListener('pointerdown', event => {
      if (!floating || event.button !== 0 || drag || panel.matches(':fullscreen')) return;
      const bounds = detail.getBoundingClientRect(), box = panel.getBoundingClientRect();
      drag = {id:event.pointerId, start:{x:event.clientX, y:event.clientY},
        panel:{x:box.left - bounds.left - detail.clientLeft, y:box.top - bounds.top - detail.clientTop}};
      handle.setPointerCapture(event.pointerId);
      panel.classList.add('desktop-dragging');
      event.preventDefault();
    });
    handle.addEventListener('pointermove', event => {
      if (drag?.id !== event.pointerId) return;
      position = {x:drag.panel.x + event.clientX - drag.start.x, y:drag.panel.y + event.clientY - drag.start.y};
      place();
    });
    handle.addEventListener('lostpointercapture', () => {
      drag = null;
      panel.classList.remove('desktop-dragging');
    });
    if (global.ResizeObserver) new global.ResizeObserver(place).observe(detail);
    panel.addEventListener('fullscreenchange', place);

    redraw();
    return {
      setMetadata, redraw, observe, stopObservation, renewCanvas,
      status(text: string) { status = text; options.inputStatus(status); },
      overlay(text: string) { overlay = text || ''; drawScreen(); },
      setReadOnly(value: boolean) { readOnly = value; drawScreen(); },
      live(active: boolean) { live = active; layout(); },
      windowOpen() { return live || !!observer; },
      isFloating() { return floating; },
      observing() { return !!observer; },
      matches(target: ObservationTarget | null) { return observer ? sameTarget(target, observer) : false; },
      screen(show: boolean) { liveScreen = show; updateVisibility(); },
      inputTools(show: boolean) { inputTools = show; updateVisibility(); },
    };
  }

  const desktopUI = {mountPanel, mount, mountPresentation, transportLabel};
  Object.assign(global, {DeckLabDesktopUI:desktopUI});
  return desktopUI;
})(window);
