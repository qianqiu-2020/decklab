// Native VNC/RDP sessions remain on the collector. Only display updates and input
// events cross this viewer; no target credentials or desktop protocol run here.
const deckLabDesktop = (function (browser: Window & typeof globalThis) {
  'use strict';

  interface View {
    key: string;
    serial?: string;
    connectionId?: string;
    term?: {focus?(): void};
  }
  type Target = DeckLabDesktopConnection.Target;
  type Surface = ReturnType<typeof deckLabDesktopSurface.createSurface>;
  type SurfaceOptions = Parameters<typeof deckLabDesktopSurface.createSurface>[0];
  type Libraries = Pick<SurfaceOptions, 'Display' | 'Keyboard'>;
  type Timer = ReturnType<typeof window.setTimeout>;
  interface Options {
    byId(id: string): HTMLElement;
    fetch: typeof fetch;
    isOwner(): boolean;
    canPreview(): boolean;
    getView(): View | null;
    clientId?: string;
    copyText?(text: string, silent: boolean, container?: HTMLElement): boolean;
    stageSerialCommand?(command: string): string;
    prepareSetup?(): void;
    libraryLoader?(): Promise<Libraries>;
    websocketFactory?(url: string, protocol: string): WebSocket;
    requestAnimationFrame?: typeof requestAnimationFrame;
    cancelAnimationFrame?: typeof cancelAnimationFrame;
    ackTimeout?: number;
    settingsTimeout?: number;
    stageCheckDelay?: number;
    seatRetryDelay?: number;
  }
  interface DesktopGlobals extends Window {
    DeckLabDesktopUI: typeof deckLabDesktopUI;
    DeckLabDesktopSurface: typeof deckLabDesktopSurface;
    DeckLabDesktopInput: typeof deckLabDesktopInput;
    DeckLabTasks: {createClient(requestFetch: typeof fetch): {
      request<T extends object>(url: string, payload?: object, options?: RequestInit): Promise<T>;
    }};
  }
  const global = browser as DesktopGlobals & typeof globalThis;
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
  interface DesktopError extends Error {
    status?: number;
    result?: {code?: string; login_stage?: string; details?: object};
  }
  interface ComponentStatus {
    needed?: boolean; package?: {url: string; name: string; sha256: string}; version?: string; local_install?: boolean;
  }
  interface ComponentView {version?: string; local?: boolean}

  function failure(error: unknown): DesktopError {
    return error instanceof Error ? error : new Error(String(error));
  }

  function identified(view: View | null): view is View & Target {
    return !!view?.serial;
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
  const {createSurface, integer} = global.DeckLabDesktopSurface;

  function create(options: Options) {
    const $ = options.byId, client = global.DeckLabTasks.createClient(options.fetch);
    let selected = '', version = 0, target: Target | null = null, sid = '', visible = false, previousSession: {id: string} | null = null;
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
    let stageTimer: Timer | undefined, handoverAttempts = 0, sessionConnection = '', sessionDimensions = '';
    let componentView: ComponentView | null = null, installingComponent = '', componentPoll: Timer | undefined, componentDeadline = 0;
    const componentClient = global.DeckLabTasks.createClient(function (url, init) { return global.fetch(url, init); });
    const ackTimeout = options.ackTimeout || 8000;
    const updateVisibility = global.DeckLabDesktopUI.mountPanel($('desktop-panel'));
    const chrome = global.DeckLabDesktopUI.mount($, {
      open: openFromEntry, observe: startPreview, settings: function () { configuration.openSettings(); },
      reconnect: reconnectFromToolbar, replace: replaceSession, disconnect: disconnect,
      fullscreen: toggleFullscreen, scale: function (value) { if (surface) surface.scale(value); },
      moveWizard: function () { toolbarIntent({codes: ['MetaLeft', 'ShiftLeft', 'ArrowRight']}); },
      install: installComponent, reconnectComponent: function () { open(true); },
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
    function translate(text: string) { return global.DeckLabI18n ? global.DeckLabI18n.translate(text) : text; }
    const inputs = global.DeckLabDesktopInput.mount($, {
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
    const presentation = global.DeckLabDesktopUI.mountPresentation($, {
      request:client.request, getView:options.getView, canPreview:options.canPreview, close:hidePanel,
      updateVisibility,
      inputStatus:inputs.status, onLayout:function (active, observing) { chrome.entry({active:active, observing:observing}); }
    });
    const connectionLabel = global.DeckLabDesktopUI.transportLabel;
    const desktopMeta = presentation.setMetadata, status = presentation.status, overlay = presentation.overlay;
    const configuration = global.DeckLabDesktopConnection.create({
      editor:chrome.connection, request:client.request,
      getView:() => {
        const view = options.getView();
        return identified(view) ? view : null;
      }, version:() => version,
      current:current, clientId:options.clientId, settingsTimeout:options.settingsTimeout, isOwner:options.isOwner,
      sessionId:function () { return sid; }, enterSettings:enterSettings, closePanel:closePanel,
      sessionClosed:function (closing) { if (sid === closing) { sid = ''; detach(); } },
      open:open, showScreen:function () { presentation.screen(true); }, status:status
    });
    function loginGuide(stage = '', canMove = true) {
      const guides: Record<string, string> = {'lxqt-initial':'Bianbu 首次设置。请在画面中选择语言并创建用户，进入桌面后可重新连接。',
        'lxqt-finishing':'Bianbu 用户已创建。请在向导中点击「重启系统」，重启后可再次打开桌面。',
        'lxqt-greeter':'Bianbu 登录界面。请使用板上的账号登录。',
        'lxqt-unavailable':'未找到可共享的 Bianbu Wayland 桌面。请核对板上的图形登录服务和 wayvnc。',
        initial:'首次设置：按画面提示创建普通用户，完成后用新账号登录 Debian。',
        finishing:'普通用户已创建。请完成向导最后一步，画面将自动切换到 Debian 登录界面。',
        'no-user':'板上尚无普通用户，未检测到活动的首次设置向导。请在板上显示器完成初始化，或检查 GDM 服务。',
        'usb-unavailable':'USB ADB 未就绪，无法判断板上是否处于首次设置。请检查 USB 数据线和板上的 adbd 服务，再重新连接。'};
      const text = guides[stage] || '';
      chrome.login(text, !viewOnly && canMove !== false && (stage === 'initial' || stage === 'finishing'));
      return text;
    }
    function connectionError(error: DesktopError) {
      const result = error.result || {};
      if (result.login_stage) loginGuide(result.login_stage, false);
      const saved = configuration.setup()?.connection;
      chrome.error({
        details: result.details ? JSON.stringify(result.details, null, 2) : error.message,
        canReconnectWithoutPin: !!(result.code === 'desktop-certificate-rejected'
          && saved && saved.provider === 'rdp' && saved.host && saved.password_saved && saved.certificate_policy !== 'accept')
      });
      const summaries: Record<string, string> = {'desktop-certificate-rejected':'远程桌面证书与连接设置不符。请核对板卡，或在连接设置中更新指纹。',
        'desktop-authentication-failed':'远程桌面拒绝了入口凭据，请在连接设置中更新账号和密码。'};
      overlay(summaries[result.code || ''] || error.message); status('');
    }
    function clearComponent() {
      componentView = null;
      clearTimeout(componentPoll);
      chrome.clearComponent();
    }
    function componentMessage(text: string) { chrome.component({message:text}); }
    function componentReady() {
      installingComponent = '';
      chrome.component({install:false, reconnect:true, download:undefined, command:undefined});
      componentMessage('桌面组件已就绪，可以重新连接。');
      overlay('');
    }
    async function observeComponent(view: ComponentView) {
      if (componentView !== view || !installingComponent) return;
      try {
        const state = await componentClient.request<ComponentStatus>('/api/components/desktop?status=1');
        if (componentView !== view || !installingComponent) return;
        if (state.needed === false) { componentReady(); return; }
        const access = await componentClient.request<{update_install_failure?: {version: string; error?: string}}>('/api/access');
        if (componentView !== view || !installingComponent) return;
        if (access.update_install_failure?.version === installingComponent) {
          installingComponent = '';
          chrome.component({install:view.local});
          componentMessage(access.update_install_failure.error || '桌面组件安装失败，可重试或在工位手动安装。');
          return;
        }
      } catch (_) { /* The workstation can briefly go offline while the installer runs. */ }
      if (componentView !== view) return;
      if (Date.now() >= componentDeadline) {
        installingComponent = '';
        componentMessage('安装结果尚未确认，请在工位核对后重新连接。');
        chrome.component({reconnect:true});
      } else componentPoll = setTimeout(function () { observeComponent(view); }, 3000);
    }
    async function showComponent() {
      clearComponent();
      const view: ComponentView = componentView = {};
      chrome.component({visible:true});
      if (!options.isOwner()) { componentMessage('请联系工位管理员安装桌面组件。'); return; }
      componentMessage('正在查找同版本桌面组件…');
      try {
        const state = await componentClient.request<ComponentStatus>('/api/components/desktop');
        if (componentView !== view) return;
        if (state.needed === false) { componentReady(); return; }
        const pkg = state.package;
        if (!pkg || !/^https:\/\//i.test(pkg.url) || !/^[a-z0-9_.+-]+$/i.test(pkg.name) ||
            !/^[a-f0-9]{64}$/i.test(pkg.sha256) || !state.version) {
          componentMessage('请在运行采集器的工位，使用同渠道、同版本的离线安装包补装桌面组件。'); return;
        }
        view.version = state.version;
        view.local = state.local_install === true;
        chrome.component({download:pkg});
        if (installingComponent) { componentMessage('正在检查桌面组件安装结果…'); observeComponent(view); return; }
        chrome.component({install:view.local});
        if (view.local) {
          componentMessage(/\.exe$/i.test(pkg.name) ? '完整安装器将补装桌面组件并重启 DeckLab。' :
            '可下载并安装与工位版本匹配的桌面组件。');
        } else if (/\.deb$/i.test(pkg.name) || /\.zip$/i.test(pkg.name)) {
          const windows = /\.zip$/i.test(pkg.name);
          componentMessage(windows ? '在工位把 ZIP 下载到 DeckLab 安装目录，在该目录执行。' :
            '在工位下载组件，核对 SHA-256 后，在下载目录执行。');
          chrome.component({command:windows ? '.\\decklab.exe update --desktop-archive ".\\' + pkg.name + '" --sha256 ' + pkg.sha256 :
            'sudo apt install ./' + pkg.name});
        } else componentMessage('在运行采集器的工位下载此文件，核对 SHA-256 后运行安装器。');
      } catch (error) {
        const problem = failure(error);
        if (componentView === view) componentMessage(problem.status === 409 || problem.status === 403 ?
          problem.message : '请在运行采集器的工位，使用同渠道、同版本的离线安装包补装桌面组件。');
      }
    }
    async function installComponent() {
      const view = componentView;
      if (!view?.local || !view.version || installingComponent) return;
      installingComponent = view.version;
      componentDeadline = Date.now() + 15 * 60 * 1000;
      chrome.component({install:false});
      componentMessage('正在下载并校验安装包…');
      try {
        await componentClient.request('/api/components/desktop/install', {version:view.version});
      } catch (error) {
        const problem = failure(error);
        if (problem.result) {
          installingComponent = '';
          if (componentView?.local && componentView.version === view.version) {
            chrome.component({install:true});
            componentMessage(problem.message);
          }
          return;
        }
        // A service restart can drop the receipt after the installer was launched.
      }
      if (componentView !== view) return;
      componentMessage('正在检查桌面组件安装结果…');
      observeComponent(view);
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
      clearTimeout(stageTimer); stageTimer = undefined;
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
      clearComponent();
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
      chrome.entry({available:!!ctx, identified:!!scope(ctx), previewAllowed:canPreview});
      if (presentation.observing() && (!presentation.matches(ctx) || !canPreview)) hidePanel();
      if (attachment(ctx) === selected) return;
      chrome.error(null);
      selected = attachment(ctx); sessionStage = ''; seatRetried = false; reconnecting = false; loginGuide(''); closePanel(); target = null; sid = ''; previousSession = null;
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
        if (!viewOnly && target && wizardStage()) watchWizard(target, version, socket);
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
        if (viewOnly) loginGuide(sessionStage, false);
        sessionConnection = connectionLabel(message.session);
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
    function open(force?: boolean, manual?: boolean) {
      const ctx = options.getView(); if (!identified(ctx)) return;
      if (attachment(ctx) !== selected) refresh(ctx);
      const route = configuration.openRoute(manual === true);
      if (route === 'read') {
        showPanel(); overlay('正在读取桌面连接设置…');
        configuration.read(ctx, function () { open(force, manual); }, function (message) {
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
      clearComponent();
      const openingTarget = {key:ctx.key, serial:ctx.serial, connectionId:ctx.connectionId};
      target = openingTarget;
      previousSession = null;
      chrome.controls({replace:false});
      if (sid && force !== true) { connect(target, generation); return; }
      overlay('正在连接远程桌面…'); status('正在连接…');
      chrome.error(null);
      loginGuide('');
      configuration.openSession(ctx, generation, route, {
        manual:function (stage) {
          if (presentation.observing()) return;
          if (handoverAttempts && scheduleHandover()) return;
          handoverAttempts = 0; configuration.show(true);
          chrome.connection.message(loginGuide(stage, false) || '暂未能自动取得桌面入口，请选择服务并填写入口凭据。');
        },
        connected:function (session) {
          sessionStage = session.login_stage || ''; loginGuide(sessionStage);
          sid = session.id;
          if (chrome.connection.isOpen()) { chrome.connection.setSession(true); return; }
          return connect(openingTarget, generation);
        },
        failed:function (error) {
          const transient = ['desktop-connection-failed', 'desktop-connection-timeout', 'desktop-connection-refused',
            'desktop-network-failed', 'desktop-tls-failed'];
          if (handoverAttempts && transient.includes(error.result?.code || '') && scheduleHandover()) return true;
          handoverAttempts = 0; connectionError(error);
          if ((error.result || {}).code === 'desktop-component-missing') showComponent();
          return false;
        },
        previous:function (session) { previousSession = session ?? null; chrome.controls({replace:!!session}); }
      });
    }
    function openFromEntry() {
      if (presentation.observing()) hidePanel();
      if (chrome.connection.isOpen()) { chrome.connection.focus(); return; }
      if (!visible && !sid) configuration.invalidate();
      open();
    }
    $('d-tabs').addEventListener('click', function (event) {
      if (presentation.windowOpen() && !presentation.isFloating()) hidePanel();
      const kind = (event.target as HTMLElement | null)?.dataset?.kind;
      if (kind && kind !== 'serial') configuration.dismiss();
    }, true);
    function reconnect() {
      clearTimeout(seatRetry); seatRetry = undefined;
      if (reconnecting || configuration.isOpening()) return;
      if (!sid || !target) { open(true); return; }
      const ctx = target, generation = version, closing = sid;
      reconnecting = true;
      detach();
      client.request('/api/desktop/close', {key:ctx.key, serial:ctx.serial, sid:closing, client_id:options.clientId || ''})
        .catch(function (error) { if (failure(error).status !== 404) throw error; })
        .then(function () {
          if (!current(ctx, generation) || sid !== closing) return;
          sid = ''; if (panelVisible()) open(true);
        }).catch(function (error) { if (current(ctx, generation)) stop(failure(error).message); })
        .finally(function () { if (selected === attachment(ctx)) reconnecting = false; });
    }
    function wizardStage() { return sessionStage === 'initial' || sessionStage === 'finishing'; }
    function watchWizard(ctx: Target, generation: number, connection: WebSocket) {
      if (!current(ctx, generation) || socket !== connection || !wizardStage()) return;
      stageTimer = setTimeout(async function () {
        if (!current(ctx, generation) || socket !== connection) return;
        if (panelVisible()) {
          try {
            const data = await client.request<{login_stage?: string}>('/api/desktop/login-stage',
              {key:ctx.key, serial:ctx.serial, sid:sid, client_id:options.clientId || ''});
            if (!current(ctx, generation) || socket !== connection) return;
            if (data.login_stage === 'login' && panelVisible()) {
              streamEnded('正在从登录界面切换到桌面…'); return;
            }
            if (data.login_stage === 'finishing') { sessionStage = 'finishing'; loginGuide(sessionStage); }
          } catch (_) { /* The display can keep working while USB is unavailable. */ }
        }
        watchWizard(ctx, generation, connection);
      }, options.stageCheckDelay || 5000);
    }
    function scheduleHandover() {
      if (!panelVisible() || handoverAttempts >= 5) return false;
      const ctx = target, generation = version;
      clearTimeout(seatRetry);
      seatRetry = setTimeout(function () {
        if (current(ctx, generation) && panelVisible() && !socket) reconnect();
      }, (options.seatRetryDelay || 1800) * ++handoverAttempts);
      overlay('正在从登录界面切换到桌面…'); status('');
      return true;
    }
    function streamEnded(message?: string) {
      const wizard = wizardStage() && (hasObserved || handoverAttempts > 0) && panelVisible();
      const handover = sessionStage === 'lxqt-greeter' && hasObserved && panelVisible() && !inflight && !seatRetried;
      const ctx = target, generation = version;
      stop(handover ? '正在从登录界面切换到桌面…' : message);
      if (wizard && scheduleHandover()) return;
      if (handover) {
        seatRetried = true;
        seatRetry = setTimeout(function () {
          if (current(ctx, generation) && panelVisible() && !socket) reconnect();
        }, options.seatRetryDelay || 1800);
      }
    }
    function reconnectFromToolbar() {
      seatRetried = false; handoverAttempts = 0; reconnect();
    }
    function disconnect() {
      clearTimeout(seatRetry); seatRetry = undefined; handoverAttempts = 0;
      if (!target || !sid) return;
      const ctx = target, generation = version, closing = sid;
      detach();
      function closed() {
        if (!current(ctx, generation)) return;
        sid = ''; overlay('桌面连接已断开'); status('点击“重新连接画面”可重新连接');
      }
      client.request('/api/desktop/close', {key: ctx.key, serial: ctx.serial, sid: closing, client_id: options.clientId || ''}).then(closed, function (error) {
        // The server already dropped a session whose remote desktop ended; keeping its id would block reconnects and settings.
        if (failure(error).status === 404) { closed(); return; }
        if (current(ctx, generation)) stop(failure(error).message);
      });
    }
    function replaceSession() {
      if (!target || !previousSession) return;
      const ctx = target, previous = previousSession, generation = version;
      if (!global.confirm(translate('断开此设备的原桌面连接并重新连接？') + '\n' + ctx.serial)) return;
      client.request('/api/desktop/close', {key: ctx.key, serial: ctx.serial, sid: previous.id,
        takeover: true, client_id: options.clientId || ''}).then(function () {
          if (!current(ctx, generation)) return;
          sid = ''; hidePanel(); open();
        }).catch(function (error) { if (current(ctx, generation)) status(failure(error).message); });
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
  const registered = {create, createSurface};
  Object.assign(global, {DeckLabDesktop:registered});
  return registered;
})(window);
