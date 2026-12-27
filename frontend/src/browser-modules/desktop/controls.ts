/* Desktop controls and credentials. The desktop transport owns sessions and frames. */
import type {Editor, Scope, Service, Setup} from './connection';
import * as settings from './settings-model';
import type {Draft} from './settings-model';

const {h, render, Fragment} = window.preact;
const credentialsCommand = 'sudo grdctl --system status --show-credentials';
const networkProtocols = [['rdp', 'RDP（网络）'], ['vnc', 'VNC（网络）']] as const;
const protocols = [['usb', '自动识别（USB）'], ...networkProtocols] as const;
const automaticProtocols = [['auto', '自动识别（ADB + 串口）'], ['usb', '仅 USB（ADB）'], ...networkProtocols] as const;
const policies = [['accept', '不校验（默认）'], ['system', '校验系统信任链'], ['pin', '固定证书指纹']] as const;
const scales = [['fit', '适应窗口'], ['0.5', '50%'], ['0.75', '75%'], ['1', '100%'],
  ['1.5', '150%'], ['2', '200%']] as const;
type Scale = typeof scales[number][0];
type SelectChange = import('preact').TargetedEvent<HTMLSelectElement>;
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
interface Entry {available: boolean; identified: boolean; previewAllowed: boolean; active: boolean; observing: boolean; resumeAuto?: boolean}
interface SessionControls {settings: boolean; actions: boolean | 'refresh'; replace: boolean; fullscreen: boolean; scale: Scale}
interface ComponentState {
  visible: boolean;
  message: string;
  install: boolean;
  reconnect: boolean;
  download?: {url: string; name: string; sha256: string};
  command?: string;
}
export interface Recovery {
  title: string; message: string; usb?: boolean; retrySaved?: boolean;
  automatic?: boolean; ssh?: boolean; networkHost?: string;
}
interface ErrorDetails {details: string; canReconnectWithoutPin: boolean; recovery?: Recovery}
interface Actions {
  open: () => void;
  observe: () => void;
  settings: () => void;
  reconnect: () => void;
  connectUSB: () => void;
  connectAuto: () => void;
  openSSH: () => void;
  configureHost: (host: string) => void;
  retrySaved: () => void;
  openSerial: () => void;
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

function translate(text: string): string { return window.DeckLabI18n?.translate(text) ?? text; }
function option<T extends string>([value, label]: readonly [T, string]) {
  return h('option', {key:value, value}, label);
}
function DesktopEntry({state, actions}: {state: Entry; actions: Actions}) {
  return h(Fragment, null,
    h('button', {id:'b-desktop-observe', type:'button', 'aria-controls':'desktop-panel',
      'aria-pressed':state.observing, hidden:!state.previewAllowed, onClick:actions.observe}, '旁观桌面'),
    h('button', {id:'b-desktop', type:'button', 'aria-controls':'desktop-panel', 'aria-pressed':state.active,
      title:state.identified ? '' : translate('请先识别设备，再连接远程桌面'),
      disabled:!state.identified, onClick:actions.open},
      h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-device-desktop'})),
      state.resumeAuto ? translate('继续自动识别桌面') : '桌面'));
}

function DesktopControls({state, actions, onScale}: {state: SessionControls; actions: Actions; onScale(value: Scale): void}) {
  return h(Fragment, null,
    h('button', {id:'desktop-settings', type:'button', hidden:!state.settings, onClick:actions.settings}, '连接设置'),
    h('span', {id:'desktop-session-actions', className:'desktop-actions', hidden:!state.actions},
      h('label', {className:'desktop-scale-label', hidden:state.actions === 'refresh'}, '缩放 ',
        h('select', {id:'desktop-scale', 'aria-label':'桌面缩放', value:state.scale, onChange:(event: SelectChange) => {
          const entry = scales.find(([value]) => value === event.currentTarget.value);
          if (entry) onScale(entry[0]);
        }}, scales.map(option))),
      h('button', {id:'desktop-fullscreen', type:'button', hidden:state.actions === 'refresh', onClick:actions.fullscreen}, state.fullscreen ? '退出全屏' : '全屏'),
      h('button', {id:'desktop-refresh', type:'button', onClick:actions.reconnect},
        state.actions === 'refresh' ? translate('安装后重连') : '重新连接画面'),
      h('button', {id:'desktop-replace', type:'button', hidden:!state.replace, onClick:actions.replace}, '断开原连接并连接'),
      h('button', {id:'desktop-disconnect', type:'button', hidden:state.actions === 'refresh', onClick:actions.disconnect}, '断开连接')));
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

function DesktopRecovery({state, actions}: {state: Recovery; actions: Actions}) {
  return h('div', null,
    h('strong', {id:'desktop-recovery-title'}, translate(state.title)),
    h('p', {role:'status'}, translate(state.message)),
    h('div', {className:'desktop-actions'},
      state.automatic && h('button', {id:'desktop-auto-detect', type:'button', className:'pri', onClick:actions.connectAuto},
        '自动识别并连接'),
      state.ssh && h('button', {id:'desktop-open-ssh', type:'button', className:'pri', onClick:actions.openSSH},
        '打开 SSH 设置'),
      state.networkHost && h('button', {id:'desktop-open-network', type:'button',
        onClick:() => actions.configureHost(state.networkHost!)}, h('span', null, '手动连接'), ' ', state.networkHost),
      state.usb && h('button', {id:'desktop-auto-usb', type:'button', className:'pri', onClick:actions.connectUSB},
        '通过 USB 自动连接'),
      state.retrySaved && h('button', {id:'desktop-retry-saved', type:'button', onClick:actions.retrySaved},
        '重试已保存的连接'),
      h('button', {id:'desktop-open-serial', type:'button', className:state.usb || state.automatic || state.ssh ? '' : 'pri', onClick:actions.openSerial},
        '打开串口终端')));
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
  if (method === 'auto')
    return '优先使用 USB ADB。未接调试线时，保持串口已登录且空闲，板卡联网并配好 SSH 即可。DeckLab 会核对板号，自动连接 Debian GNOME 或 Bianbu LXQt。';
  if (method === 'usb')
    return '每次连接都会识别当前桌面。Bianbu LXQt 使用 WayVNC，Debian GNOME 使用 RDP。更换系统后无需重选协议。';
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
  const choices: ReadonlyArray<readonly [Draft['protocol'], string]> = state.setup?.auto_detect ? automaticProtocols : protocols;
  const rdp = draft.protocol === 'rdp', automatic = settings.isAutomatic(draft.protocol), pinned = rdp && draft.policy === 'pin';
  const help = stockHelp(state);
  return h(Fragment, null,
    h('div', {className:'desktop-detection'}, h('strong', null, '远程桌面设置'),
      h('button', {id:'desktop-setup-close', type:'button', onClick:actions.closeSetup}, '关闭'),
      h('button', {id:'desktop-detect', type:'button', hidden:automatic, disabled:state.detecting || state.saving,
        onClick:actions.detect}, '重新检测'),
      h('span', {id:'desktop-detect-status', role:'status'}, translate(state.discovery))),
    h('label', {id:'desktop-services-field', hidden:automatic || !state.candidates.length}, '发现的服务',
      h('select', {id:'desktop-services', value:draft.candidate,
        onChange:(event: SelectChange) => choose(event.currentTarget.value)},
        h('option', {value:''}, '手工填写'),
        state.candidates.map(service => h('option', {key:service.id, value:service.id, disabled:!!service.error},
          service.provider.toUpperCase() + ' · ' + service.host + ':' + service.port + (service.error ? ' · ' + service.error : ''))))),
    h('div', {className:'desktop-connection-fields'},
      h('label', null, '连接方式',
        h('select', {id:'desktop-protocol', value:draft.protocol, onChange:(event: SelectChange) => {
          const entry = choices.find(([value]) => value === event.currentTarget.value);
          if (entry) change('protocol', entry[0]);
        }}, choices.map(option))),
      h('label', {id:'desktop-host-field', hidden:automatic}, '主机或 IP',
        h('input', {id:'desktop-host', autocomplete:'off', spellcheck:false, required:!automatic,
          value:draft.host, onInput:event => change('host', event.currentTarget.value)})),
      h('label', {id:'desktop-port-field', hidden:automatic}, '端口',
        h('input', {id:'desktop-port', type:'number', min:1, max:65535, required:!automatic,
          value:draft.port, onInput:event => change('port', event.currentTarget.value)})),
      h('label', {id:'desktop-user-field', hidden:!rdp}, '用户名',
        h('input', {id:'desktop-user', autocomplete:'off', spellcheck:false, required:rdp,
          value:draft.username, onInput:event => change('username', event.currentTarget.value)})),
      h('label', {id:'desktop-password-field', hidden:automatic}, '密码',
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

function editor(byId: (id: string) => HTMLElement, actions: Actions): Editor {
  const root = byId('desktop-connection') as HTMLFormElement;
  const state: EditorState = {draft:settings.emptyDraft(), setup:null, visible:false, session:false, opening:false,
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
    const previous = settings.credentialTarget(draft);
    draft[field] = value;
    edits++;
    if (field === 'protocol' || field === 'host' || field === 'port') {
      draft.candidate = ''; draft.certificate = ''; draft.trust = false;
      if (field === 'protocol') draft.port = draft.protocol === 'rdp' ? '3389' : '5900';
    }
    if (field === 'username') suggested = false;
    if (field === 'certificate') { draft.candidate = ''; draft.trust = true; }
    if (field === 'protocol' || field === 'host' || field === 'port') updateSuggestion();
    if (settings.credentialTarget(draft) !== previous) draft.password = '';
    draw();
  }

  function choose(id: string) {
    const draft = state.draft;
    const service = state.candidates.find(item => item.id === id && !item.error);
    edits++;
    draft.candidate = service?.id || '';
    if (service) {
      const previous = settings.credentialTarget(draft);
      draft.protocol = service.provider;
      draft.host = service.host;
      draft.port = String(service.port);
      draft.certificate = service.certificate_sha256 || '';
      draft.trust = true;
      state.message = '';
      updateSuggestion();
      if (settings.credentialTarget(draft) !== previous) draft.password = '';
    }
    draw();
  }

  function fill(setup: Setup, networkHost?: string) {
    // A live address is only a suggestion. Start a new draft without
    // inheriting a previous image's password, pin or certificate exception.
    state.setup = networkHost ? {...setup, connection:{allow_agent:setup.connection?.allow_agent}} : setup;
    state.draft = settings.fromSetup(setup);
    if (networkHost) {
      state.draft = {...settings.emptyDraft(), host:networkHost, policy:'system', allowAgent:state.draft.allowAgent};
      state.candidates = [];
      state.discovery = '';
    }
    suggested = false;
    updateSuggestion();
    draw();
  }

  function makeRequest(scope: Scope) {
    if (!state.setup) return undefined;
    const result = settings.configure(state.setup, state.draft, scope);
    if ('error' in result) { message(result.error); return undefined; }
    return result.payload;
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
      state.setup = null; state.draft = settings.emptyDraft(); state.candidates = []; state.discovery = '';
      state.visible = false; state.opening = false; state.detecting = false; state.saving = false;
      state.session = false; state.credentialsMessage = ''; state.message = ''; suggested = false;
      edits++; draw();
    },
    isOpen: () => state.visible,
    focus: () => byId(settings.isAutomatic(state.draft.protocol) ? 'desktop-protocol' : 'desktop-host').focus(),
    setSession(available: boolean) { state.session = available; draw(); },
    busy(opening: boolean, detecting: boolean, saving: boolean) {
      state.opening = opening; state.detecting = detecting; state.saving = saving; draw();
    },
    unpin() { change('policy', 'accept'); },
    discover(manual: boolean) {
      const draft = state.draft;
      if (settings.isAutomatic(draft.protocol)) return null;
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

export function mountControls(byId: (id: string) => HTMLElement, actions: Actions) {
  const entry = byId('desktop-entry'), guide = byId('desktop-login-guide');
  const controls = byId('desktop-controls');
  const componentRoot = byId('desktop-component'), errorRoot = byId('desktop-error') as HTMLDetailsElement;
  const recoveryRoot = byId('desktop-recovery');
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
    recoveryRoot.hidden = !error?.recovery;
    render(error?.recovery ? h(DesktopRecovery, {state:error.recovery, actions}) : null, recoveryRoot);
    errorRoot.hidden = !error?.details;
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
    canReconnectComponent: () => component.visible && component.reconnect,
    recovery: () => error?.recovery,
    canReconnectWithoutPin: () => !!error?.canReconnectWithoutPin,
    error(value: ErrorDetails | null) { error = value; errorRoot.open = false; drawError(); },
  };
}
