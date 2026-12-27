// Native VNC/RDP sessions remain on the collector. Only display updates and input
// events cross this viewer; no target credentials or desktop protocol run here.
import {createRequest} from '../tasks/client';
import {createComponent} from './component';
import {createConnection, type Detection, type OpenError, type Target} from './connection';
import {mountControls, type Recovery} from './controls';
import {mountPanel, mountPresentation, transportLabel} from './presentation';
import {mountInputTools} from './input-tools';
import {createSetupProgress, isInitialSetup} from './setup-progress';
import {createSurface, integer} from './surface';


interface View {
  key: string;
  serial?: string;
  connectionId?: string;
  term?: {focus?(): void};
}
type SessionReference = {id: string};
type Surface = ReturnType<typeof createSurface>;
type SurfaceOptions = Parameters<typeof createSurface>[0];
type Libraries = Pick<SurfaceOptions, 'Display' | 'Keyboard'>;
type Timer = ReturnType<typeof window.setTimeout>;
interface Options {
  byId(id: string): HTMLElement;
  fetch: typeof fetch;
  isOwner(): boolean;
  canQuickConnect?(): boolean;
  streamHostAllowed?(): boolean | undefined;
  maintenanceActor?(): string;
  canPreview(): boolean;
  getView(): View | null;
  clientId?: string;
  copyText?(text: string, silent: boolean, container?: HTMLElement): boolean;
  stageSerialCommand?(command: string): string;
  prepareSetup?(): void;
  showSerial?(): void;
  showSSH?(): void;
  libraryLoader?(): Promise<Libraries>;
  websocketFactory?(url: string, protocol: string): WebSocket;
  requestAnimationFrame?: typeof requestAnimationFrame;
  cancelAnimationFrame?: typeof cancelAnimationFrame;
  ackTimeout?: number;
  settingsTimeout?: number;
  stageCheckDelay?: number;
  seatRetryDelay?: number;
}
const global = window as Window & typeof globalThis;
interface Capabilities {text?: boolean; clipboard?: {read?: boolean; write?: boolean; encoding?: string}}
type Input = Parameters<SurfaceOptions['send']>[0] |
  {type: 'text' | 'clipboard'; text: string} | {type: 'clipboard-read'};
type ClipboardRead = Extract<Input, {type: 'clipboard-read'}>;
type WireInput = Exclude<Input, {type: 'release'}>;
type QueueEntry = {release: true} | {event: WireInput; frame_id: string; motion: boolean;
  copyLocal: boolean; copyReady?: boolean; clipboardGeneration?: number};
type InFlight = {seq: number; release: true} | {seq: number; event: WireInput; copyLocal: boolean;
  clipboardGeneration?: number};
type Intent = {paste: string} | {codes: string[]} | {event: ClipboardRead; clipboardGeneration: number};
interface FrameMessage {
  type: 'frame'; frame_id: string; sequence: number; generation: number; reset?: boolean;
  x: number; y: number; width: number; height: number; rect_width: number; rect_height: number;
  mime: string; png_base64: string;
}
type Message = FrameMessage | {type: 'ready'; session: {id: string; serial: string; provider?: string;
  transport?: string}; view_only?: boolean; capabilities?: Capabilities}
  | {type: 'observed' | 'heartbeat' | 'bound'; ok: boolean} | {type: 'reset'}
  | {type: 'ack'; seq: number; ok: boolean} | {type: 'clipboard'; text?: string; available?: boolean}
  | {type: 'error'; code?: string; error?: string};
type Outgoing = {type: 'heartbeat'} | {type: 'observed'; frame_id: string; sequence: number} |
  {type: 'release_all'; seq: number} | {type: 'input'; seq: number; frame_id: string; event: WireInput};
function failure(error: unknown): OpenError {
  return error instanceof Error ? error : new Error(String(error));
}

function identified(view: View | null): view is View & Target {
  return !!view?.serial;
}

const noUserGuide = '板上尚无普通用户，未检测到活动的首次设置向导。请在板上显示器完成初始化，或检查 GDM 服务。';

function desktopRecovery(code: string, stage: string, usb: boolean, savedRDP: boolean,
  automatic: boolean, detected: boolean, message: string, hosts?: string[]): Recovery | undefined {
  if (stage === 'no-user' && detected) return {title:'暂时无法自动连接桌面', message:noUserGuide};
  if (stage === 'lxqt-not-installed') {
    return {title:'当前系统未检测到图形桌面', usb:false,
      message:'板上没有可用的图形登录服务或桌面会话。Bianbu Minimal 默认不带桌面，可通过串口终端继续操作。'};
  }
  if (automatic && code === 'desktop-usb-unavailable') {
    return {title:'USB ADB 未能确认桌面入口', automatic,
      message:'自动识别会先检查 USB ADB。未连接或权限不足时，会通过空闲串口核对板卡，再用 SSH 获取桌面入口。原设置会保留。'};
  }
  if (stage === 'lxqt-unavailable') {
    return {title:'Bianbu 桌面尚未就绪', usb:false,
      message:'请在串口终端检查图形登录服务、Wayland 会话和 WayVNC，待桌面就绪后重新连接。'};
  }
  if (detected && code === 'desktop-authentication-failed') {
    return {title:'自动识别的桌面入口未通过验证',
      message:'请检查板上的远程桌面服务，或在连接设置中手动填写入口账号和密码。'};
  }
  if (detected && ['desktop-serial-not-ready', 'desktop-serial-unconfirmed', 'desktop-identity-changed',
    'desktop-network-required', 'desktop-ssh-required', 'desktop-ssh-unavailable', 'desktop-auto-unavailable'].includes(code)) {
    const ssh = code === 'desktop-ssh-required' || code === 'desktop-ssh-unavailable';
    const networkHost = Array.isArray(hosts) && typeof hosts[0] === 'string' ? hosts[0] : undefined;
    return {title:ssh ? '已识别板卡，请检查 SSH 连接' : '暂时无法自动连接桌面', message, ssh, networkHost,
      automatic:code !== 'desktop-identity-changed' && code !== 'desktop-serial-unconfirmed' && !ssh};
  }
  const title = code === 'desktop-connection-timeout' ? '远程桌面连接超时' : '无法连接已保存的桌面';
  if (automatic) {
    if (savedRDP && code === 'desktop-authentication-failed') {
      return {title:'已保存的 RDP 入口凭据未通过验证', automatic, retrySaved:true,
        message:'可用 USB ADB 或串口识别当前系统，本次连接会保留原设置。要在每次连接时识别，请在连接设置中保存「自动识别（ADB + 串口）」。'};
    }
    if (['desktop-network-failed', 'desktop-connection-failed',
      'desktop-connection-refused', 'desktop-connection-timeout'].includes(code)) {
      return {title, automatic,
        message:'可改用自动识别。未接 USB ADB 时，将通过空闲的串口核对板卡，再用 SSH 获取桌面入口。原设置会保留。'};
    }
  }
  if (!usb) return;
  if (savedRDP && code === 'desktop-authentication-failed') {
    return {title:'已保存的 RDP 入口凭据未通过验证', usb, retrySaved:true,
      message:'Debian 先验证远程桌面入口，看到登录画面后再输入 Linux 账号。可通过 USB 识别当前入口，保留原设置。长期使用请在「连接设置」中保存「自动识别（USB）」。'};
  }
  if (['desktop-network-failed', 'desktop-connection-failed', 'desktop-connection-refused',
      'desktop-connection-timeout'].includes(code) && stage !== 'usb-unavailable') {
    return {title, usb,
      message:'可通过 USB 重新识别当前系统的桌面并连接。本次连接不会修改已保存的设置。'};
  }
}

let libraryPromise: Promise<Libraries> | null = null;
function libraries(options: Options): Promise<Libraries> {
  if (options.libraryLoader) return options.libraryLoader();
  const displayModule: string = '/vendor/novnc/core/display.js';
  const keyboardModule: string = '/vendor/novnc/core/input/keyboard.js';
  if (!libraryPromise) libraryPromise = Promise.all([
    import(displayModule), import(keyboardModule)
  ]).then(function (modules) { return {Display: modules[0].default, Keyboard: modules[1].default}; })
    .catch(function (error) { libraryPromise = null; throw error; });
  return libraryPromise;
}

function create(options: Options) {
  const $ = options.byId, request = createRequest(options.fetch);
  let selected = '', version = 0, target: Target | null = null, sid = '', visible = false;
  let previousSession: SessionReference | null = null, replacing: SessionReference | null = null;
  let socket: WebSocket | null = null, surface: Surface | null = null, ready = false, viewOnly = false, inputAllowed = false;
  let frame: {id: string; sequence: number} | null = null;
  let queue: QueueEntry[] = [], inflight: InFlight | null = null, sequence = 0;
  let ackTimer: Timer | undefined, heartbeat: Timer | undefined;
  let renderPromise = Promise.resolve(), renderPending = 0, lastSequence = 0, mode = '', renderEpoch = 0;
  let clipboardTimer: Timer | undefined;
  let capabilities: Capabilities = {}, needFullFrame = true, hasObserved = false;
  let releaseBarrier: '' | 'queued' | 'sent' | 'awaiting-frame' = '';
  let pendingIntent: {version: number; socket: WebSocket; intent: Intent} | null = null;
  let sessionStage = '', seatRetry: Timer | undefined, seatRetried = false, reconnecting = false;
  let sessionMethod: Detection | undefined;
  let resumeAuto: {attachment: string; revision: string} | undefined;
  let serialDesktop = false, sessionTransport = '';
  let handoverAttempts = 0, sessionConnection = '', sessionDimensions = '';
  const ackTimeout = options.ackTimeout || 8000;
  const updateVisibility = mountPanel($('desktop-panel'));
  const chrome = mountControls($, {
    open: openFromEntry, observe: startPreview, settings: function () { configuration.openSettings(); },
    reconnect: reconnectFromToolbar, replace: replaceSession, disconnect: disconnect,
    connectUSB: function () {
      if (!recovery()?.usb || !configuration.setup()?.usb_recovery) return;
      open(true, false, 'usb');
    },
    connectAuto: function () {
      if (recovery()?.automatic && configuration.setup()?.auto_detect === true) open(true, false, 'auto');
    },
    openSSH: function () {
      const setup = configuration.setup();
      if (!recovery()?.ssh || !setup?.auto_detect || !setup.revision || !options.showSSH) return;
      closePanel();
      resumeAuto = {attachment:selected, revision:setup.revision};
      chrome.entry({resumeAuto:true});
      options.showSSH();
    },
    configureHost: function (host) {
      if (recovery()?.networkHost === host && configuration.setup()?.auto_detect) configuration.openSettings(host);
    },
    retrySaved: function () {
      if (recovery()?.retrySaved && configuration.setup()?.connection?.provider === 'rdp') open(true, true);
    },
    openSerial: function () {
      if (!recovery()) return;
      closePanel();
      options.showSerial?.();
    },
    fullscreen: toggleFullscreen, scale: function (value) { if (surface) surface.scale(value); },
    moveWizard: function () { toolbarIntent({codes: ['MetaLeft', 'ShiftLeft', 'ArrowRight']}); },
    install: function () { void desktopComponent.install(); },
    reconnectComponent: function () {
      if (target && current(target, version) && panelVisible() && !sid && !configuration.isOpening() &&
          chrome.canReconnectComponent()) open(true, false, sessionMethod);
    },
    copyError: function (text) { if (options.copyText && options.copyText(text, true)) status('错误详情已复制'); },
    reconnectWithoutPin: function () { if (chrome.canReconnectWithoutPin()) configuration.reconnectWithoutPin(); },
    closeSetup: function () { configuration.dismiss(true); },
    detect: function () { configuration.discover(); }, save: function () { configuration.save(); },
    stageCommand: function (command) { return options.stageSerialCommand ? options.stageSerialCommand(command) : ''; },
    copyCommand: function (command) { return !!options.copyText && options.copyText(command, true); }
  });
  function scope(ctx: View | null) { return ctx && ctx.serial || ''; }
  function attachment(ctx: View | null) { return ctx && ctx.serial ? JSON.stringify([ctx.key, ctx.serial, ctx.connectionId || '']) : ''; }
  function current(ctx: View | null, generation: number) { return version === generation && selected === attachment(ctx) && selected === attachment(options.getView()); }
  function panelVisible() { return visible && !(global.document && global.document.hidden); }
  function recovery() {
    if (target && current(target, version) && panelVisible() && !sid && !configuration.isOpening()) return chrome.recovery();
  }
  const setupProgress = createSetupProgress({
    request, visible:panelVisible, interval:options.stageCheckDelay || 5000,
    onFinishing() { sessionStage = 'finishing'; loginGuide(sessionStage); },
    onReady() { streamEnded('正在从登录界面切换到桌面…'); },
  });
  function translate(text: string) { return global.DeckLabI18n ? global.DeckLabI18n.translate(text) : text; }
  const inputs = mountInputTools($, {
    guard: function () {
      const ctx = target, generation = version, connection = socket;
      return ctx && connection && function () {
        return current(ctx, generation) && socket === connection && ready && !viewOnly && panelVisible();
      };
    },
    combination: function (codes) { toolbarIntent({codes:codes}); },
    release: function () { if (surface) surface.release('manual'); },
    readRemote: function (generation) { toolbarIntent({event:{type:'clipboard-read'}, clipboardGeneration:generation}); },
    paste: function (text) { toolbarIntent({paste:text}); },
    focus: function () { if (surface) surface.focus(); },
    resize: function () { if (surface) surface.resize(); },
    copyText: function (text) { return !!options.copyText && options.copyText(text, true, $('desktop-panel')); }
  });
  const presentation = mountPresentation($, {
    request, getView:options.getView, canPreview:options.canPreview, close:hidePanel,
    updateVisibility,
    inputStatus:inputs.status, onLayout:function (active, observing) { chrome.entry({active:active, observing:observing}); }
  });
  const connectionLabel = transportLabel;
  const desktopMeta = presentation.setMetadata, status = presentation.status, overlay = presentation.overlay;
  const componentRequest = createRequest((url, init) => global.fetch(url, init));
  const desktopComponent = createComponent({
    request: componentRequest, isOwner: options.isOwner,
    component: chrome.component, clearComponent: chrome.clearComponent,
    ready: () => overlay(''),
  });
  const configuration = createConnection({
    editor:chrome.connection, request,
    getView:() => {
      const view = options.getView();
      return identified(view) ? view : null;
    }, version:() => version,
    current:current, clientId:options.clientId, maintenanceActor:options.maintenanceActor, settingsTimeout:options.settingsTimeout,
    canQuickConnect:options.canQuickConnect ?? options.isOwner,
    sessionId:function () { return sid; }, enterSettings:enterSettings, closePanel:closePanel,
    componentMissing:function (view) {
      target = {key:view.key, serial:view.serial, connectionId:view.connectionId};
      sessionMethod = undefined; previousSession = null;
      showPanel(); chrome.error(null); loginGuide('');
      chrome.controls({actions:'refresh', settings:false, replace:false});
      presentation.screen(false); presentation.inputTools(false);
      overlay(''); status('');
      void desktopComponent.show();
    },
    sessionClosed:function (closing) { if (sid === closing) { sid = ''; detach(); } },
    open:open, showScreen:function () { presentation.screen(true); }, status:status
  });
  function canHandOverUSB() {
    const setup = configuration.setup();
    if (serialDesktop || sessionTransport && sessionTransport !== 'usb' || viewOnly || !setup) return false;
    // An ordinary quick-open may fall back to stored network credentials.
    // Timers must not reauthenticate or switch away from a manual endpoint.
    if (!sessionMethod && setup.connection?.provider && setup.connection.transport !== 'usb')
      return sessionTransport === 'usb' && !!target?.connectionId && setup.usb_recovery === true;
    if (target?.connectionId && setup.usb_recovery === true) return true;
    // Older collectors used quick-open alone for their USB handover.
    return !sessionMethod && setup.auto_detect === undefined && setup.quick_connect === true;
  }
  function loginGuide(stage = '', canMove = true) {
    const guides: Record<string, string> = {'lxqt-initial':'Bianbu 首次设置。请在画面中选择语言并创建用户，进入桌面后可重新连接。',
      'lxqt-finishing':'Bianbu 用户已创建。请在向导中点击「重启系统」，重启后可再次打开桌面。',
      'lxqt-greeter':'Bianbu 登录界面。请使用板上的账号登录。',
      'lxqt-unavailable':'未找到可共享的 Bianbu Wayland 桌面。请核对板上的图形登录服务和 wayvnc。',
      initial:'首次设置：按画面提示创建普通用户，完成后用新账号登录 Debian。',
      finishing:!canHandOverUSB() ? '普通用户已创建。请完成向导最后一步，画面关闭后点击「重新连接画面」进入 Debian 登录界面。' :
        '普通用户已创建。请完成向导最后一步，画面将自动切换到 Debian 登录界面。',
      'no-user':noUserGuide,
      'usb-unavailable':'USB ADB 未就绪。请查看设备的 ADB 状态和操作记录，再重新连接桌面。'};
    const text = guides[stage] || '';
    chrome.login(text, !viewOnly && canMove !== false && (stage === 'initial' || stage === 'finishing'));
    return text;
  }
  // Only remember a confirmed rejection of the saved endpoint. Neither a
  // stale hint nor a failed connection may initiate a different login.
  function rejectedEntry(ctx: Target) {
    const setup = configuration.setup();
    if (!ctx.connectionId || !setup?.revision || (!setup.usb_recovery && !setup.auto_detect) ||
        setup.connection?.provider !== 'rdp' || setup.connection.transport === 'usb' || setup.connection.transport === 'auto') return;
    const key = 'decklab.desktop.rejected.' + attachment(ctx);
    return {
      matches() {
        try { return global.sessionStorage.getItem(key) === setup.revision; } catch { return false; }
      },
      mark(rejected: boolean) {
        try {
          if (rejected) global.sessionStorage.setItem(key, setup.revision);
          else if (this.matches()) global.sessionStorage.removeItem(key);
        } catch { /* Tab storage may be disabled. Keep the recovery controls available. */ }
      }
    };
  }
  function connectionError(error: Pick<OpenError, 'result' | 'message'>, method?: Detection, savedRDP = false) {
    const result = error.result || {};
    const saved = configuration.setup()?.connection;
    const offerAuto = !method || method === 'usb' && result.code === 'desktop-usb-unavailable';
    const recovery = desktopRecovery(result.code || '', result.login_stage || '',
      !!(target?.connectionId && configuration.setup()?.usb_recovery && !method && saved?.transport !== 'usb'), savedRDP,
      !!(target?.connectionId && configuration.setup()?.auto_detect && offerAuto), method === 'auto', error.message, result.serial_hosts);
    if (recovery) {
      presentation.screen(false); presentation.inputTools(false);
      chrome.controls({actions:false});
    } else if (result.login_stage === 'usb-unavailable' || result.login_stage === 'no-user') {
      loginGuide(result.login_stage, false);
    }
    chrome.error({
      recovery,
      details: result.details ? JSON.stringify(result.details, null, 2) : error.message,
      canReconnectWithoutPin: !!(!method && result.code === 'desktop-certificate-rejected'
        && saved && saved.provider === 'rdp' && saved.host && saved.password_saved && saved.certificate_policy !== 'accept')
    });
    const summaries: Record<string, string> = {'desktop-certificate-rejected':'远程桌面证书与连接设置不符。请核对板卡，或在连接设置中更新指纹。',
      'desktop-connection-timeout':'远程桌面连接超时。请确认板上的桌面服务已就绪，再点击「重新连接画面」。',
      'desktop-authentication-failed':'远程桌面拒绝了入口凭据，请在连接设置中更新账号和密码。'};
    overlay(summaries[result.code || ''] || error.message); status('');
    return !!recovery;
  }
  function fullscreenLabel() {
    chrome.controls({fullscreen:!!(global.document && global.document.fullscreenElement === $('desktop-panel'))});
  }
  function query(ctx: Target, route: string) {
    return '/api/desktop/' + route + '?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial)
      + '&sid=' + encodeURIComponent(sid) + '&client_id=' + encodeURIComponent(options.clientId || '');
  }
  function send(message: Outgoing) {
    if (!socket || socket.readyState !== 1) return false;
    try { socket.send(JSON.stringify(message)); return true; } catch (_) { return false; }
  }
  function clearTimers() {
    setupProgress.stop();
    if (ackTimer) clearTimeout(ackTimer); ackTimer = undefined;
    if (heartbeat) clearInterval(heartbeat); heartbeat = undefined;
    if (clipboardTimer) clearTimeout(clipboardTimer); clipboardTimer = undefined;
  }
  function resetObservation(reason?: string) {
    renderEpoch++; frame = null; inputAllowed = false; queue = []; needFullFrame = true;
    if (surface) surface.setWritable(false, true);
    overlay(reason || '显示模式已变化，正在重新观察…');
  }
  function detach() {
    sessionConnection = '';
    sessionDimensions = '';
    if (!presentation.observing()) desktopMeta(scope(options.getView()));
    if (surface) { surface.dispose(); surface = null; }
    const old = socket; socket = null; ready = false; viewOnly = false; inputAllowed = false; frame = null;
    clearTimers(); queue = []; inflight = null;
    releaseBarrier = ''; pendingIntent = null;
    inputs.close(true);
    if (old && old.readyState < 2) old.close(1000, 'viewer-detached');
  }
  function stop(message?: string) {
    detach(); overlay(message || '画面连接已断开');
    status(message || '连接已断开，点击“重新连接画面”后重新观察。');
  }
  function pump() {
    if (inflight || !ready || !socket || socket.readyState !== 1 || !queue.length) return;
    const head = queue[0];
    if ('event' in head && head.copyLocal && !head.copyReady) {
      if (!clipboardTimer) {
        const reading = head;
        // Give the remote application a turn to publish the new selection.
        clipboardTimer = setTimeout(function () { clipboardTimer = undefined; reading.copyReady = true; pump(); }, 150);
      }
      return;
    }
    queue.shift();
    const seq = ++sequence;
    let message: Outgoing;
    if ('release' in head) {
      message = {type:'release_all', seq};
      inflight = {seq, release:true};
      releaseBarrier = 'sent';
    } else {
      message = {type:'input', seq, frame_id:head.frame_id, event:head.event};
      inflight = {seq, event:head.event, copyLocal:head.copyLocal, clipboardGeneration:head.clipboardGeneration};
    }
    if (!send(message)) { stop('输入连接已断开，请重新观察后操作，不要重复输入。'); return; }
    ackTimer = setTimeout(function () {
      stop('输入结果未确认，连接已停止。请重新连接画面核对，不要重复输入。');
    }, ackTimeout);
  }
  function enqueue(event: Input, motion = false, copyLocal = false, clipboardGeneration?: number) {
    if (!ready || viewOnly) return false;
    if (event.type === 'release') {
      // Drop unsent input on focus loss. Release the server-held state after
      // the one in-flight operation; a closed socket also releases server-side.
      pendingIntent = null;
      if (releaseBarrier) return true;
      resetObservation('正在等待桌面画面…'); releaseBarrier = 'queued';
      if (ready && socket && socket.readyState === 1) { queue.push({release: true}); pump(); }
      return true;
    }
    if (!panelVisible() || !ready || !inputAllowed || !frame || !socket || socket.readyState !== 1) return false;
    if (event.type === 'clipboard-read') status('正在读取远端剪贴板…');
    else if (event.type === 'clipboard' || event.type === 'text') status('正在操作…');
    else if (event.type === 'wheel' || event.type === 'key' && event.down ||
        event.type === 'pointer' && event.buttons && !motion) status('已连接 · 点击画面后控制桌面');
    const next = {event: event, frame_id: frame.id, motion: motion, copyLocal:copyLocal, clipboardGeneration:clipboardGeneration};
    const tail = queue[queue.length - 1];
    if (motion && event.type === 'pointer' && tail && 'event' in tail && tail.motion
        && tail.event.type === 'pointer' && tail.event.buttons === event.buttons && tail.frame_id === next.frame_id) queue[queue.length - 1] = next;
    else {
      if (queue.length >= 64) { stop('输入队列已满，连接已停止。请重新观察，不要重放输入。'); return false; }
      queue.push(next);
    }
    pump(); return true;
  }
  function dispatchIntent(intent: Intent) {
    if ('paste' in intent) pasteFromBrowser(intent.paste, ['ControlLeft','KeyV']);
    else if ('codes' in intent) { if (surface) surface.combination(intent.codes); }
    else enqueue(intent.event, false, false, intent.clipboardGeneration);
  }
  function pasteFromBrowser(text: string, codes: string[]) {
    if (!text) return;
    const clipboard = capabilities.clipboard || {};
    let length = 0, count = 0;
    for (const character of text) {
      const point = character.codePointAt(0) ?? 0;
      if (point === 0 || point >= 0xd800 && point <= 0xdfff) {
        status('剪贴板文本包含无效字符，请重新复制'); return;
      }
      length += point <= 0x7f ? 1 : point <= 0x7ff ? 2 : point <= 0xffff ? 3 : 4;
      if (length > 32768) { status('剪贴板文本超过 32 KiB，请缩短后再发送'); return; }
      count++;
    }
    if (!clipboard.write || /^latin[-_]?1$/i.test(clipboard.encoding || '') && /[^\u0000-\u00ff]/.test(text)) {
      if (capabilities.text && count <= 1024) enqueue({type:'text', text:text});
      else status('此桌面无法粘贴该文本');
      return;
    }
    if (enqueue({type:'clipboard', text:text}) && surface) surface.combination(codes, true);
  }
  function toolbarIntent(intent: Intent) {
    if (!target || !current(target, version) || !panelVisible() || !ready || viewOnly || !socket || socket.readyState !== 1) return;
    if (inputAllowed && frame && !releaseBarrier) { dispatchIntent(intent); return; }
    // Only a new, explicit toolbar action may wait for observation. Physical
    // key/pointer events and previously issued input are never retained here.
    if (!pendingIntent) pendingIntent = {version: version, socket: socket, intent: intent};
    status('正在等待桌面画面…');
  }
  function showPanel() {
    if (ready) desktopMeta(scope(options.getView()), sessionConnection, sessionDimensions);
    visible = true;
    presentation.live(true);
  }
  function startPreview() {
    const ctx = options.getView();
    if (!identified(ctx) || !ctx.connectionId || !options.canPreview()) return;
    if (presentation.observing()) { hidePanel(); return; }
    configuration.dismiss(); hidePanel();
    chrome.error(null); chrome.hideLogin();
    presentation.observe(ctx);
  }
  function hidePanel() {
    desktopComponent.clear();
    clearTimeout(seatRetry); seatRetry = undefined; handoverAttempts = 0;
    configuration.cancelRead();
    const wasVisible = visible;
    if (presentation.stopObservation()) loginGuide('');
    visible = false; pendingIntent = null;
    if (clipboardTimer) clearTimeout(clipboardTimer); clipboardTimer = undefined;
    inputs.close();
    if (wasVisible && surface) surface.release('view-hidden');
    inputAllowed = false;
    presentation.live(false);
    if (global.document && global.document.fullscreenElement === $('desktop-panel') && global.document.exitFullscreen) {
      Promise.resolve(global.document.exitFullscreen()).catch(function () {});
    }
    options.getView()?.term?.focus?.();
    if (global.dispatchEvent && global.Event) global.dispatchEvent(new global.Event('resize'));
  }
  function closePanel() {
    configuration.hideForm(); hidePanel(); version++; configuration.closeOperations(); detach();
  }
  function refresh(ctx: View | null) {
    const canPreview = !!(identified(ctx) && ctx.connectionId && options.canPreview());
    if (resumeAuto && resumeAuto.attachment !== attachment(ctx)) resumeAuto = undefined;
    chrome.entry({available:!!ctx, identified:!!scope(ctx), previewAllowed:canPreview, resumeAuto:!!resumeAuto});
    if (presentation.observing() && (!presentation.matches(ctx) || !canPreview)) hidePanel();
    if (attachment(ctx) === selected) return;
    chrome.error(null);
    selected = attachment(ctx); sessionStage = ''; sessionMethod = undefined; serialDesktop = false; seatRetried = false; reconnecting = false; loginGuide(''); closePanel(); target = null; sid = ''; previousSession = null;
    chrome.controls({settings:false, replace:false});
    configuration.reset();
  }
  function bytes(encoded: unknown) {
    if (typeof encoded !== 'string' || encoded.length > 32 * 1024 * 1024) throw new Error('桌面画面数据过大或无效');
    const decoded = global.atob(encoded), result = new Uint8Array(decoded.length);
    for (let i = 0; i < decoded.length; i++) result[i] = decoded.charCodeAt(i);
    return result;
  }
  function observeFrame() {
    if (!panelVisible() || !surface || !frame || releaseBarrier || needFullFrame || !socket || socket.readyState !== 1) return;
    if (!send({type: 'observed', frame_id: frame.id, sequence: frame.sequence})) throw new Error('画面观察确认未送达');
    inputAllowed = !viewOnly; surface.setWritable(inputAllowed); overlay('');
    if (!hasObserved) {
      hasObserved = true; handoverAttempts = 0;
      status(viewOnly ? '已连接 · 只读' : '已连接 · 点击画面后控制桌面');
      // A background timer must never reauthenticate with saved SSH credentials.
      if (canHandOverUSB() && target && wizardStage()) {
        const ctx = target, generation = version, connection = socket;
        setupProgress.watch({key:ctx.key, serial:ctx.serial, connection_id:ctx.connectionId, sid,
          client_id:options.clientId || ''}, () => current(ctx, generation) && socket === connection);
      }
    }
    const pending = pendingIntent; pendingIntent = null;
    if (pending && pending.version === version && pending.socket === socket) dispatchIntent(pending.intent);
  }
  function resumePanel(ctx: Target, generation: number, connection: WebSocket) {
    if (surface) surface.resize();
    return renderPromise.then(function () {
      if (!visible || !current(ctx, generation) || socket !== connection || !surface) return false;
      return surface.flush();
    }).then(function (painted) {
      if (painted && visible && current(ctx, generation) && socket === connection) observeFrame();
    }).catch(function (error) { if (current(ctx, generation) && socket === connection) stop(failure(error).message); });
  }
  function receiveFrame(message: FrameMessage, ctx: Target, generation: number, connection: WebSocket) {
    if (!ready || !integer(message.sequence, 1, Number.MAX_SAFE_INTEGER) ||
        typeof message.frame_id !== 'string' || !message.frame_id || message.frame_id.length > 200) {
      throw new Error('桌面画面缺少有效的观察标记');
    }
    // Frames already in transit before release confirmation belong to the
    // old observation. The server sends its resync frame after release ack.
    if (releaseBarrier === 'queued' || releaseBarrier === 'sent') return;
    const nextMode = JSON.stringify([message.generation, message.width, message.height]);
    const changed = !!message.reset || !!mode && nextMode !== mode;
    if ((needFullFrame || changed) && (!message.reset || message.x !== 0 || message.y !== 0 ||
        message.rect_width !== message.width || message.rect_height !== message.height)) {
      throw new Error('桌面画面需要完整更新，请重新连接');
    }
    if (message.sequence <= lastSequence && !changed) return;
    if (lastSequence && message.sequence !== lastSequence + 1 && !changed) throw new Error('桌面画面更新不连续，请重新连接');
    if (changed) {
      if (mode) resetObservation(); else renderEpoch++;
    }
    const paintingEpoch = renderEpoch;
    needFullFrame = false;
    mode = nextMode; lastSequence = message.sequence;
    if (++renderPending > 16) throw new Error('画面渲染来不及处理，已停止连接，请重新观察');
    const data = bytes(message.png_base64);
    const rectangle = {x: message.x, y: message.y, width: message.rect_width, height: message.rect_height,
      frame_width: message.width, frame_height: message.height, mime: message.mime};
    renderPromise = renderPromise.then(function () {
      if (!current(ctx, generation) || socket !== connection || !surface || paintingEpoch !== renderEpoch) return false;
      return surface.draw(rectangle, data);
    }).then(function (painted) {
      // The previous canvas may finish decoding after a manual reconnect.
      // Its completion must not decrement this connection's queue budget.
      if (!current(ctx, generation) || socket !== connection) return;
      renderPending--;
      if (!painted || paintingEpoch !== renderEpoch) return;
      frame = {id: message.frame_id, sequence: message.sequence};
      sessionDimensions = message.width + ' × ' + message.height;
      desktopMeta(ctx.serial, sessionConnection, sessionDimensions);
      releaseBarrier = '';
      observeFrame();
    }).catch(function (error) { if (current(ctx, generation) && socket === connection) stop(failure(error).message); });
  }
  function receive(message: Message, ctx: Target, generation: number, connection: WebSocket) {
    if (!current(ctx, generation) || socket !== connection) return;
    if (message.type === 'ready') {
      if (!message.session || message.session.id !== sid || message.session.serial !== ctx.serial) throw new Error('桌面会话身份不一致');
      if (ready && viewOnly !== (message.view_only === true)) {
        viewOnly = true; // Never release or dispatch queued input on a changed policy.
        throw new Error('桌面权限已变化，请重新连接');
      }
      viewOnly = message.view_only === true;
      presentation.setReadOnly(viewOnly);
      if (message.session.transport) sessionTransport = message.session.transport;
      if (viewOnly || message.session.transport) loginGuide(sessionStage, !viewOnly);
      sessionConnection = serialDesktop && message.session.transport === 'network' ?
        (message.session.provider === 'vnc' ? translate('WayVNC（串口识别，SSH 传输）') : translate('RDP（串口识别，网络传输）')) :
        connectionLabel(message.session);
      desktopMeta(ctx.serial, sessionConnection);
      capabilities = message.capabilities || {}; inputs.capabilities(capabilities, viewOnly);
      ready = true; status('正在等待桌面画面…');
    } else if (message.type === 'frame') receiveFrame(message, ctx, generation, connection);
    else if (message.type === 'observed' || message.type === 'heartbeat' || message.type === 'bound') {
      if (message.ok !== true) throw new Error('桌面连接状态未确认，请重新观察');
    } else if (message.type === 'reset') {
      pendingIntent = null;
      resetObservation('桌面状态已变化，正在等待完整画面重新观察…');
    } else if (message.type === 'ack') {
      if (!inflight || message.seq !== inflight.seq || message.ok !== true) throw new Error('桌面输入回执不一致');
      if (ackTimer) clearTimeout(ackTimer); ackTimer = undefined;
      const acknowledged = inflight; inflight = null;
      if ('release' in acknowledged) releaseBarrier = 'awaiting-frame';
      if ('event' in acknowledged && acknowledged.event.type === 'clipboard') status('文本已发送到远端剪贴板');
      if ('event' in acknowledged && acknowledged.event.type === 'text') status('文本已发送到当前应用');
      pump();
    } else if (message.type === 'clipboard') {
      if (!panelVisible() || !inflight || !('event' in inflight) || inflight.event.type !== 'clipboard-read') return;
      if (message.available !== false && typeof message.text !== 'string') throw new Error('远端剪贴板响应无效');
      const text = message.available === false ? '' : message.text ?? '';
      if (inputs.remote(text, !!inflight.copyLocal, inflight.clipboardGeneration)) {
        if (message.available === false) status('暂无可读的远端文本剪贴板');
        else if (!inflight.copyLocal || !text) status('已读取远端剪贴板');
      }
    } else if (message.type === 'error') {
      if (message.code === 'desktop-stream-stopped') streamEnded(message.error);
      else stop(message.error || '桌面操作结果未确认，请重新连接后观察。');
    }
    else throw new Error('桌面连接返回了未知消息');
  }
  function connect(ctx: Target, generation: number) {
    detach(); sequence = 0; lastSequence = 0; mode = ''; renderEpoch = 0; renderPending = 0; renderPromise = Promise.resolve();
    needFullFrame = true; capabilities = {}; hasObserved = false;
    overlay('正在连接桌面画面…'); status('正在连接…');
    return libraries(options).then(function (lib) {
      if (!current(ctx, generation)) return;
      const canvas = presentation.renewCanvas();
      surface = createSurface({canvas: canvas, viewport: $('desktop-screen'), Display: lib.Display, Keyboard: lib.Keyboard,
        onKeyLockUnavailable: function (value) {
          const insecure = global.isSecureContext === false;
          inputs.hint(value || insecure && global.document.fullscreenElement === $('desktop-panel'), insecure);
        },
        useF8:inputs.useF8, copyDragEnabled:inputs.canCopyDrag,
        paste:pasteFromBrowser, copy:function () {
          if ((capabilities.clipboard || {}).read) enqueue({type:'clipboard-read'}, false, true);
        },
        send: enqueue, requestAnimationFrame: options.requestAnimationFrame, cancelAnimationFrame: options.cancelAnimationFrame});
      surface.scale(chrome.scale());
      const url = new global.URL(query(ctx, 'stream'), global.location.href);
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
      url.username = ''; url.password = '';
      const connection = options.websocketFactory ? options.websocketFactory(url.toString(), 'decklab-desktop-v1') :
        new global.WebSocket(url.toString(), 'decklab-desktop-v1');
      socket = connection;
      connection.onopen = function () {
        if (!current(ctx, generation) || socket !== connection) { connection.close(); return; }
        heartbeat = setInterval(function () {
          if (!send({type: 'heartbeat'})) { stop('桌面连接已断开'); return; }
          // Renew only the frame that completed Display.flush(). A quiet
          // desktop needs no screenshot request to keep observation current.
          if (visible && frame && !(global.document && global.document.hidden)) {
            if (!send({type: 'observed', frame_id: frame.id, sequence: frame.sequence})) stop('画面观察确认未送达');
          }
        }, 5000);
      };
      connection.onmessage = function (event) {
        try {
          if (typeof event.data !== 'string') throw new Error('桌面连接返回了无效消息');
          const data: unknown = JSON.parse(event.data);
          if (!data || typeof data !== 'object') throw new Error('桌面连接返回了无效消息');
          receive(data as Message, ctx, generation, connection);
        } catch (error) { if (current(ctx, generation) && socket === connection) stop(failure(error).message); }
      };
      connection.onerror = function () { if (current(ctx, generation) && socket === connection) streamEnded('远程桌面已建立，但网页未连上画面通道。请点击「重新连接画面」重试。'); };
      connection.onclose = function () { if (current(ctx, generation) && socket === connection) streamEnded('桌面连接已断开，请手动重新连接画面。'); };
    }).catch(function (error) { if (current(ctx, generation)) stop('桌面连接失败：' + failure(error).message); });
  }
  function enterSettings() {
    hidePanel();
    if (options.prepareSetup) options.prepareSetup();
    presentation.screen(false); presentation.inputTools(false);
    $('desktop-panel').scrollTop = 0; desktopMeta(scope(options.getView()));
    chrome.controls({actions:false, settings:true});
  }
  function settingsChanged(error?: OpenError) {
    clearTimeout(seatRetry); seatRetry = undefined; handoverAttempts = 0;
    sessionMethod = undefined; previousSession = null;
    chrome.error(error ? {details:error.message,canReconnectWithoutPin:false} : null); loginGuide('');
    chrome.controls({actions:true, settings:!!configuration.setup(), replace:false});
    presentation.screen(true); presentation.inputTools(false);
    overlay('请核对当前桌面设置，再点击「重新连接画面」。'); status('');
  }
  function open(force?: boolean, manual?: boolean, requested?: Detection, background = false) {
    const ctx = options.getView(); if (!identified(ctx)) return;
    if (attachment(ctx) !== selected) refresh(ctx);
    if (replacing && replacing === previousSession) return;
    const setup = configuration.setup();
    const automatic = setup?.auto_detect === true && setup.revision && ctx.connectionId &&
      (!setup.connection?.provider || setup.connection.transport === 'auto');
    const selectedMethod = requested ?? (automatic ? 'auto' : undefined);
    // A timer may finish a USB handover, never start a new UART exchange.
    // Keep the operator's choice for the next explicit reconnect.
    if (background && !canHandOverUSB()) return;
    const method = background && setup?.usb_recovery && ctx.connectionId ? 'usb' : selectedMethod;
    if (method && (!ctx.connectionId || !(method === 'auto' ? setup?.auto_detect === true && setup.revision : setup?.usb_recovery))) return;
    const route = method ? 'quick-open' : configuration.openRoute(manual === true);
    if (route === 'read') {
      desktopComponent.clear();
      showPanel(); presentation.screen(true); overlay('正在读取桌面连接设置…');
      configuration.read(ctx, function () { open(force, manual, requested, background); }, function (message) {
        overlay(message); status(message);
      });
      return;
    }
    if (route === 'setup') { configuration.show(true); return; }
    configuration.hideForm(); presentation.screen(true); presentation.inputTools(true);
    chrome.controls({actions:true, settings:!!configuration.setup()});
    if (configuration.isOpening()) return;
    if (force !== true && visible && ready && surface && target && attachment(target) === selected) { surface.focus(); return; }
    if (force !== true && target && attachment(target) === selected && socket && socket.readyState < 2) {
      showPanel(); resumePanel(target, version, socket); return;
    }
    showPanel();
    const generation = ++version;
    desktopComponent.clear();
    const openingTarget = {key:ctx.key, serial:ctx.serial, connectionId:ctx.connectionId};
    target = openingTarget;
    previousSession = null;
    chrome.controls({replace:false});
    if (sid && force !== true) { connect(target, generation); return; }
    sessionMethod = selectedMethod ?? method; serialDesktop = false; sessionTransport = '';
    overlay(method === 'auto' ? '正在识别桌面，优先使用 USB ADB，未连接时检查串口…' :
      method === 'usb' ? '正在通过 USB 识别并连接桌面…' : '正在连接远程桌面…'); status('正在连接…');
    chrome.error(null);
    loginGuide('');
    // The page can load on a forwarded port that the stream host check rejects.
    // Missing capability data (including older stations) must not block a connection.
    if (!sid && options.streamHostAllowed?.() === false) {
      presentation.inputTools(false);
      overlay('当前网址无法传输桌面画面。请用工位公布的 HTTPS 地址打开。使用 SSH 时，本地转发端口要与工位端口相同。');
      status('');
      return;
    }
    // A quick-open may use the saved network entry when USB is absent.
    // Do not infer the credential source from the login stage.
    const entry = !method ? rejectedEntry(openingTarget) : undefined;
    if (!manual && entry?.matches()) {
      connectionError({message:'', result:{code:'desktop-authentication-failed'}}, undefined, true);
      return;
    }
    configuration.openSession(ctx, generation, route, {
      settingsChanged,
      manual:function (stage) {
        if (presentation.observing()) return;
        if (handoverAttempts && stage !== 'usb-unavailable' && scheduleHandover()) return;
        handoverAttempts = 0; configuration.show(true);
        chrome.connection.message(loginGuide(stage, false) || '暂未能自动取得桌面入口，请选择服务并填写入口凭据。');
      },
      connected:function (session) {
        if (route === 'open' && !session.auto_usb && !session.auto_detect) entry?.mark(false);
        sessionMethod = selectedMethod ?? (session.auto_usb ? 'usb' : undefined);
        serialDesktop = session.auto_detect === true && session.identified_via === 'serial-ssh';
        sessionTransport = session.transport || '';
        sessionStage = session.login_stage || ''; loginGuide(sessionStage);
        sid = session.id;
        if (chrome.connection.isOpen()) { chrome.connection.setSession(true); return; }
        return connect(openingTarget, generation);
      },
      failed:function (error, noSession) {
        const transient = ['desktop-connection-failed', 'desktop-connection-timeout', 'desktop-connection-refused',
          'desktop-network-failed', 'desktop-tls-failed'];
        if (handoverAttempts && noSession && error.status === 502 && error.result?.login_stage !== 'usb-unavailable' &&
            transient.includes(error.result?.code || '') && scheduleHandover()) return true;
        handoverAttempts = 0;
        // Replacement and component-reconnect buttons may repeat only the
        // method actually attempted, even if this was a USB-only handover.
        sessionMethod = method;
        const result = error.result;
        const savedFailure = !!entry && result?.code === 'desktop-authentication-failed' &&
          (result.saved_entry === true || (result.saved_entry === undefined && route === 'open' && !result.login_stage));
        if (savedFailure) entry.mark(true);
        if (connectionError(error, method, savedFailure)) return true;
        if ((error.result || {}).code === 'desktop-component-missing') void desktopComponent.show();
        return false;
      },
      previous:function (session) { previousSession = session ?? null; chrome.controls({replace:!!session}); }
    }, method);
  }
  function openFromEntry() {
    if (presentation.observing()) hidePanel();
    if (chrome.connection.isOpen()) { chrome.connection.focus(); return; }
    const resume = resumeAuto;
    if (resume) {
      const ctx = options.getView();
      if (!identified(ctx) || resume.attachment !== attachment(ctx) || !current(ctx, version) || sid) return;
      // Returning from SSH is a fresh user action. Do not save a temporary
      // choice, or silently retry the previously rejected network/USB entry.
      configuration.invalidate();
      desktopComponent.clear();
      showPanel(); chrome.error(null); chrome.controls({actions:false, settings:false});
      presentation.screen(true); overlay('正在读取桌面连接设置…');
      configuration.read(ctx, function () {
        if (resume !== resumeAuto || !panelVisible()) return;
        resumeAuto = undefined; chrome.entry({resumeAuto:false});
        const setup = configuration.setup();
        if (!setup?.auto_detect || setup.revision !== resume.revision) { settingsChanged(); return; }
        open(true, false, 'auto');
      }, function (message) {
        chrome.controls({actions:true, replace:false});
        overlay(message); status(message);
      });
      return;
    }
    if (!visible && !sid) configuration.invalidate();
    open();
  }
  $('d-tabs').addEventListener('click', function (event) {
    if (presentation.windowOpen() && !presentation.isFloating()) hidePanel();
    const kind = (event.target as HTMLElement | null)?.dataset?.kind;
    if (kind && kind !== 'serial') configuration.dismiss();
  }, true);
  function reconnect(background = false) {
    clearTimeout(seatRetry); seatRetry = undefined;
    if (reconnecting || configuration.isOpening()) return;
    const method = sessionMethod;
    if (background && !canHandOverUSB()) {
      overlay('画面已关闭，请点击「重新连接画面」核对当前桌面。');
      return;
    }
    if (!sid || !target) { open(true, false, method, background); return; }
    const ctx = target, generation = version, closing = sid;
    reconnecting = true;
    detach();
    configuration.closeSession(ctx, closing)
      .then(function () {
        if (!current(ctx, generation) || sid !== closing) return;
        sid = ''; if (panelVisible()) open(true, false, method, background);
      }).catch(function (error) { if (current(ctx, generation)) stop(failure(error).message); })
      .finally(function () { if (selected === attachment(ctx)) reconnecting = false; });
  }
  function wizardStage() { return isInitialSetup(sessionStage); }
  function scheduleHandover() {
    if (!canHandOverUSB() || !panelVisible() || handoverAttempts >= 5) return false;
    const ctx = target, generation = version;
    clearTimeout(seatRetry);
    seatRetry = setTimeout(function () {
      if (current(ctx, generation) && panelVisible() && !socket) reconnect(true);
    }, (options.seatRetryDelay || 1800) * ++handoverAttempts);
    overlay('正在从登录界面切换到桌面…'); status('');
    return true;
  }
  function streamEnded(message?: string) {
    const wizard = wizardStage() && (hasObserved || handoverAttempts > 0) && panelVisible();
    const handover = sessionStage === 'lxqt-greeter' && hasObserved && panelVisible() && !inflight && !seatRetried;
    const manual = !canHandOverUSB();
    const ctx = target, generation = version;
    stop(handover ? '正在从登录界面切换到桌面…' : message);
    if (manual && (wizard || handover || sessionStage === 'lxqt-initial' || sessionStage === 'lxqt-finishing')) {
      overlay('画面已关闭，请点击「重新连接画面」核对当前桌面。');
      status('');
      return;
    }
    if (wizard && scheduleHandover()) return;
    if (handover) {
      seatRetried = true;
      seatRetry = setTimeout(function () {
        if (current(ctx, generation) && panelVisible() && !socket) reconnect(true);
      }, options.seatRetryDelay || 1800);
    }
  }
  function reconnectFromToolbar() {
    if (resumeAuto) { openFromEntry(); return; }
    seatRetried = false; handoverAttempts = 0; reconnect();
  }
  function disconnect() {
    clearTimeout(seatRetry); seatRetry = undefined; handoverAttempts = 0;
    if (!target || !sid) return;
    const ctx = target, generation = version, closing = sid;
    detach();
    function closed() {
      if (!current(ctx, generation)) return;
      sid = ''; sessionMethod = undefined; serialDesktop = false; overlay('桌面连接已断开'); status('点击“重新连接画面”可重新连接');
    }
    configuration.closeSession(ctx, closing).then(closed, function (error) {
      if (current(ctx, generation)) stop(failure(error).message);
    });
  }
  function replaceSession() {
    if (!target || !current(target, version) || !panelVisible() || !previousSession || replacing === previousSession) return;
    const ctx = target, previous = previousSession, generation = version, method = sessionMethod;
    if (!global.confirm(translate('断开此设备的原桌面连接并重新连接？') + '\n' + ctx.serial)) return;
    replacing = previous;
    configuration.closeSession(ctx, previous.id, 'previous').then(function () {
        if (!current(ctx, generation) || previousSession !== previous || !panelVisible()) return;
        previousSession = null;
        sid = ''; hidePanel(); open(true, false, method);
    }).catch(function (error) { if (current(ctx, generation)) status(failure(error).message); })
      .finally(function () { if (replacing === previous) replacing = null; });
  }
  function toggleFullscreen() {
    const panel = $('desktop-panel'), document = global.document;
    if (!panel.requestFullscreen || !document) { status('当前浏览器不支持全屏'); return; }
    const change = document.fullscreenElement === panel ? document.exitFullscreen() : panel.requestFullscreen();
    Promise.resolve(change).then(function () { if (surface && document.fullscreenElement === panel) { surface.focus(); surface.systemKeys(); } }).catch(function () { status('浏览器未允许全屏，可继续在当前页面操作。'); });
  }
  if (global.document) {
    global.document.addEventListener('fullscreenchange', function () {
      fullscreenLabel();
      if (surface) { surface.resize(); surface.systemKeys(); }
    });
    global.document.addEventListener('visibilitychange', function () {
      if (global.document.hidden && surface) surface.release('page-hidden');
      else if (visible && target && socket) resumePanel(target, version, socket);
    });
  }
  if (global.addEventListener) {
    global.addEventListener('blur', function () { if (surface) surface.release('window-blur'); });
    global.addEventListener('decklab-language-change', function () { chrome.draw(); inputs.draw(); fullscreenLabel(); presentation.redraw(); });
  }
  return {refresh: refresh, close: closePanel, showTerminal: function () {
    configuration.dismiss(); if (presentation.windowOpen() && !presentation.isFloating()) hidePanel();
  }};
}

export const desktop = {create, createSurface};
