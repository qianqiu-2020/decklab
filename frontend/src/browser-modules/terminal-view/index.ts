import {errorMessage} from '../tasks/client';
import {createSerialProgress} from '../terminal-text/serial-progress';
import {mountClipboard} from './clipboard';
import {mountComposer} from './composer';
import {createTerminalInput} from './input';
import {createTerminalLayout} from './layout';
import type {Fit, Geometry, Mode, Options, Payload, SizeRequest, TerminalOptions, View, Xterm} from './model';
import {startTerminalOutput} from './output-stream';
import {splitBoot} from './serial-boot';
import {grubHistory, hasGrubTitle, rememberGrubMenu, writeFirmware} from './serial-grub';
import {bindTerminalScrolling} from './scroll';
import {createSessionClient} from './session-client';
import {install as installTerminalPolicy} from './terminal-policy';
import {serialWiring} from './wiring';

const browser = window;
const global = browser as typeof browser & {
  Terminal: new(options: TerminalOptions) => Xterm;
  FitAddon: {FitAddon: new() => Fit};
  DeckLabUI: {clientId: string};
};
const {h, render: mount, Fragment} = global.preact;
const {showTerminalStatus} = global.DeckLabUI;

function TerminalSurface({attach}: {attach(host: HTMLDivElement | null): void}) {
  // Preact owns the session mount. xterm exclusively owns children attached through the ref.
  return h('div', {class:'terminal-session-surface', style:{width:'100%', height:'100%'}, ref:attach});
}

function create(options: Options) {
  var $ = options.byId, fetch = options.fetch;
  const host = $('d-term'), sizeNotice = $('d-size-status'), loadingNotice = $('d-loading-status');
  const wiring = serialWiring($('d-serial-wiring'), options.board);
  mount(h('button', {type:'button', class:'icon-button', 'aria-label':'关闭终端提示', title:'关闭终端提示',
    onClick:() => showTerminalStatus('')}, '×'), $('terminal-notice-close'));
  let view: View | null = null;
  let stopReading: (() => void) | undefined;
  const client = createSessionClient(fetch);
  const {send, flushInput} = createTerminalInput({
    current: () => view,
    isCurrent,
    client,
    loadCommands: options.loadCommands,
    showStatus: showTerminalStatus,
    showTaskStatus: options.showTaskStatus,
    prepare(ctx, text, paste) {
      if (!paste && ctx.screenManaged && ctx.sid === 'serial' && !ctx.serialConfigured
          && /[^\r\n]/.test(text) && idleSerialPrompt(ctx) && preferredGrid(ctx)) {
        ctx.serialStartupPending = true;
        requestSerialSize(ctx, false);
      }
    },
    controlChanged(ctx, receipt) {
      if (typeof receipt.terminal_state?.control_revision === 'number') {
        updateTerminalState(ctx, {...receipt, terminal_writable:false});
      } else {
        ctx.readonly = true; ctx.canTakeover = true; ctx.inputQueue = [];
        setInputMode(ctx);
      }
    },
  });

  const composer = mountComposer($('terminal-composer'), text => {
    if (view) send(text, view);
  });

  function setComposerReadonly(ctx: View) {
    if (isCurrent(ctx)) composer.setReadonly(ctx.readonly);
  }
  function stageCommand(ctx: View, command: string, replace = false) {
    if (!isCurrent(ctx) || ctx.readonly) return 'readonly';
    return composer.stage(command, replace);
  }
  function setInputMode(ctx: View) {
    setComposerReadonly(ctx);
    options.setInputMode(ctx);
  }

  let loopGen = 0;
  const layout = createTerminalLayout(host, $('d-archive'), terminalVisible);
  const {rememberLayout, preferredGrid, fitTerminal, syncTerminalLayers} = layout;
  function isCurrent(ctx?: unknown): ctx is View {
    return !!view && view === ctx && view.gen === loopGen;
  }
  function terminalVisible(ctx?: View | null): ctx is View {
    if (!isCurrent(ctx)) return false;
    // Desktop is another view of the same live session. Keep consuming its
    // stream, but never negotiate geometry from a display:none terminal.
    var detail = $('detail'), host = $('d-term');
    if (detail.classList && detail.classList.contains('desktop-active')) return false;
    return !host.getClientRects || host.getClientRects().length > 0;
  }

  function stopStream() {
    stopReading?.();
    stopReading = undefined;
    wiring.stop();
  }

  // The replacement has its own connection ID. Preserve this terminal's
  // scrollback even if the user tries to redraw while reading the banner.
  function retireSerial(ctx: View) {
    if (!isCurrent(ctx) || ctx.kind !== 'serial' || ctx.serialReplaced) return;
    ctx.serialReplaced = true;
    stopStream();
  }

  function disposeView() {
    var old = view;
    view = null; loopGen++;
    if (!old) return;
    composer.clear();
    old.removeScrolling?.();
    stopStream();
    clearTimeout(old.inputTimer);
    clearTimeout(old.sizeTimer);
    clearTimeout(old.serialSizeTimer);
    clearSerialSizeStatus(old);
    clearTimeout(old.selTimer);
    clearTimeout(old.navTimer);
    options.clearCommandDecorations(old);
    if (old.refreshFrame && window.cancelAnimationFrame) window.cancelAnimationFrame(old.refreshFrame);
    // reset() 不会清空 xterm 的异步解析队列；旧 CSI 6n 还可能触发 onData，
    // 把上一台的终端应答写到新设备。销毁实例，并让所有旧回调检查所属视图。
    $('d-term').classList.remove('terminal-fixed-zoom');
    old.term.dispose();
    mount(null, host);
  }

  /* ---------- 终端模拟器 ---------- */
  function createView(key: string, sid: string) {
    disposeView();
    options.onSelect(key, sid);
    var board = options.board(key) || {};
    var selectedSession = options.session(sid) || {};
    var control = selectedSession.terminal_state;
    var shared = selectedSession.kind === 'ssh' || selectedSession.kind === 'adb';
    var hasController = shared && !!control
      && Object.prototype.hasOwnProperty.call(control, 'controller');
    var isAgentSession = shared && !!selectedSession.actor
      && selectedSession.actor !== 'web' && !options.takenOver(sid);
    var sharedReadonly = hasController
      ? !options.ownsInput(control?.controller)
      : isAgentSession;
    const degraded = !!board.registry_degraded;
    const readonly = selectedSession.kind === 'log' || sharedReadonly || degraded
      || (sid === 'serial' && !!board.input_owner && !options.ownsInput(board.input_owner));
    const term = new global.Terminal({
      // Archives permit bare LF. Live UART and PTY keep the original CR/LF semantics.
      convertEol: selectedSession.kind === 'log',
      scrollback: 8000,
      cursorBlink: !readonly,
      allowProposedApi: true,
      windowOptions: {setWinSizeChars: sid === 'serial'},
      fontFamily: 'ui-monospace, "Cascadia Mono", Consolas, "Liberation Mono", Menlo, monospace',
      fontSize: layout.initialFontSize,
      theme: {background:'#0F151D', foreground:'#DCE5F0', cursor:'#82C5FF',
        selectionBackground:'#E6B45D', selectionForeground:'#0F151D'}
    });
    const fit = new global.FitAddon.FitAddon();
    const ctx: View = { term, fit, key: key, serial: board.serial, connectionId: board.connection_id,
                byPath: board.by_path || board.last_path,
                readonly, registryDegraded:!!board.registry_degraded,
                inputOwner: board.input_owner || null,
                channelOwners: board.channel_owners,
                canTakeover: sharedReadonly && !degraded, kind: selectedSession.kind || 'serial',
                sessionController: hasController ? control?.controller : undefined,
                returnController: hasController ? control?.return_controller : undefined,
                controllerRevision: control?.control_revision || 0,
                releaseSupported: !degraded && control?.release_supported === true,
                sid: sid, gen: loopGen, off: 0, sessionsSeq: 0, activitySeq: 0,
                logsSeq: 0,
                inputQueue: [], inputSending: false, inputTimer: 0,
                navEntries: [], navSelected: -1, navTimer: 0, navRendered: false,
                commandDecorations: [], commandColorSignature: '',
                lastSel: '', searchQuery: '', searchMatch: -1,
                renderQueue: [], renderBusy: false, renderEpoch: 0, geometryGen: 0, serialRows: 24, serialMode: 'text', bootScan: {prefix:''}, linuxConsole: false };
    view = ctx;
    resetProgress(ctx);
    setInputMode(ctx);
    if (!options.displayControls) $('b-serial-size').hidden = sid !== 'serial';
    ctx.term.loadAddon(ctx.fit);
    if (options.clearCommandNav) options.clearCommandNav();
    else {
      $('d-command-nav').textContent = '';
      $('command-nav-count').textContent = '0 条';
    }
    mount(h(TerminalSurface, {key:ctx.gen, attach(element: HTMLDivElement | null) {
      if (element && isCurrent(ctx)) ctx.term.open(element);
    }}), host);
    ctx.term.onScroll?.(function () { options.scheduleCommandNav(ctx); });
    ctx.term.onResize?.(function () { options.scheduleCommandNav(ctx); });
    ctx.removeScrolling = bindTerminalScrolling(host, ctx, isCurrent);
    if (sid === 'serial') {
      ctx.term.parser.registerCsiHandler({final: 'J'}, function (params) {
        if (params[0] === 2 && isCurrent(ctx) && !ctx.screenManaged && ctx.serialMode === 'firmware') {
          // GRUB can clear twice. Preserve the last menu across blank screens.
          rememberGrubMenu(ctx);
        }
        return false;
      });
      ctx.term.parser.registerCsiHandler({final: 't'}, function (params) {
        const [request, rows, cols] = params;
        if (!isCurrent(ctx) || request !== 8 || params.length !== 3 || typeof rows !== 'number' || typeof cols !== 'number') return false;
        if (ctx.screenManaged) { applyManagedGeometry(ctx, {rows, cols}); return true; }
        applySerialGeometry(ctx, {rows, cols});
        return true;
      });
      ctx.term.parser.registerCsiHandler({prefix: '>', final: 'z'}, function (params) {
        // Generated by the APT decoder, never written to the board or archives.
        // Apply the source geometry only when this point in the stream parses.
        const [rows] = params;
        if (!isCurrent(ctx) || typeof rows !== 'number') return true;
        if (ctx.screenManaged && ctx.screenGeometry) { applyManagedGeometry(ctx, {rows, cols: ctx.screenGeometry.cols}); return true; }
        applySerialGeometry(ctx, {rows, cols: ctx.serialCols || 80});
        return true;
      });
    }
    ctx.paste = installTerminalPolicy(ctx, {
      isCurrent: isCurrent,
      keyboardEnabled: options.keyboardEnabled,
      send: send,
      copyText: options.copyText,
      copySelection: options.copySel
    });
    return ctx;
  }

  function resetProgress(ctx: View) {
    if (ctx.sid !== 'serial') return;
    ctx.progress = createSerialProgress({
      canonical: true, rows: function () { return ctx.term.rows; },
      sourceRows: function () { return ctx.serialCols ? ctx.serialRows : 0; }
    });
  }

  function redrawTerminal() {
    var ctx = view;
    if (!isCurrent(ctx) || ctx.serialReplaced) return;
    stopStream();
    if (ctx.refreshFrame && window.cancelAnimationFrame) {
      window.cancelAnimationFrame(ctx.refreshFrame); ctx.refreshFrame = 0;
    }
    options.clearTerminalSearch(false);
    options.clearCommandDecorations(ctx);
    try { ctx.term.reset(); ctx.term.clear(); } catch (e) {}
    ctx.navRendered = false;
    options.renderCommandNav(ctx);
    ctx.off = 0; ctx.initialRendered = false; ctx.geometryGen++;
    ctx.serialViewport = undefined; ctx.serialViewportChanged = false;
    ctx.renderEpoch++; ctx.renderQueue = []; ctx.renderBusy = true; ctx.lastRenderedOff = null;
    var epoch = ctx.renderEpoch;
    // A reset must finish parsing after old queued writes before replay can
    // apply its initial geometry. Keep this barrier outside the UART bytes.
    ctx.term.write('\x1bc', function () {
      if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
      ctx.serialCols = null; ctx.serialRows = 24; ctx.serialMode = 'text'; ctx.linuxConsole = false;
      ctx.bootScan = {prefix:''};
      resetProgress(ctx);
      ctx.renderBusy = false; drainRenderQueue(ctx);
    });
    if (ctx.kind === 'log') {
      var archived = options.session(ctx.sid);
      if (archived && archived.payload) {
        writeTerminalPayload(ctx, archived.payload);
        showTerminalStatus(archived.status || ' 只读归档已重绘');
      }
      return;
    }
    startStream(ctx);
  }

  function idleSerialPrompt(ctx?: View | null) {
    if (!isCurrent(ctx) || ctx.sid !== 'serial' || ctx.readonly || ctx.inputSending
        || ctx.internalOutput || ctx.registryDegraded || ctx.channelOwners?.serial?.length
        || ctx.inputOwner && (ctx.inputOwner.scope === 'board' || !options.ownsInput(ctx.inputOwner))
        || ctx.screenManaged && (ctx.serialReady === false || ctx.screenPhase === 'application' || ctx.screenPhase === 'firmware')
        || !ctx.screenManaged && ctx.serialMode === 'firmware'
        || ctx.inputQueue.length && !ctx.serialStartupPending || (ctx.progress && ctx.progress.active())) return false;
    var b = ctx.term.buffer.active;
    if (b.type === 'alternate') return false;
    var line = b.getLine(b.baseY + b.cursorY);
    // BusyBox ash commonly shows only the working directory, e.g. "~ #".
    // Keep the path-shaped prefix instead of accepting every line ending #/$.
    return !!line && /^(?:[^\s@]+@[^\s]+[#$]|\[[^\]\r\n]*@[^\]\r\n]+\][#$]|(?:~(?:\/[^\s#$]+)?|\/[^\s#$]*)[ \t]+[#$])[ \t]*$/.test(line.translateToString(true));
  }
  function serialSizeStatus(ctx: View, text: string, initial = false) {
    if (!initial && (!ctx.serialSizeNotice || sizeNotice.firstChild !== ctx.serialSizeNotice)) return;
    mount(h(Fragment, null, text), sizeNotice);
    // Text-node identity survives translation. A later attachment owns its own notice.
    ctx.serialSizeNotice = sizeNotice.firstChild;
  }
  function clearSerialSizeStatus(ctx: View) {
    if (ctx.serialSizeNotice && sizeNotice.firstChild === ctx.serialSizeNotice) mount(null, sizeNotice);
    ctx.serialSizeNotice = null;
  }
  function completeSerialSize(ctx: View, geometry?: Geometry | null, offset?: number) {
    var request = ctx.serialSizeRequest;
    if (request && (!geometry || geometry.cols !== request.cols || geometry.rows !== request.rows
        || typeof offset !== 'number' || offset < request.off)) return;
    if (request) request.completed = true;
    clearSerialSizeStatus(ctx);
  }
  function requestSerialSize(ctx: View | null, automatic: boolean) {
    if (!terminalVisible(ctx) || ctx.serialSizePending) return;
    if (automatic && (document.visibilityState === 'hidden' && !ctx.serialStartupPending ||
        ctx.serialConfigured && !ctx.serialViewportChanged)) return;
    if (!idleSerialPrompt(ctx)) {
      if (!automatic) {
        ctx.serialSizeRequest = null;
        serialSizeStatus(ctx, ' 请在空闲 Linux shell 提示符处同步尺寸', true);
      }
      return;
    }
    // If the user switched browser tabs after typing the first command,
    // finish the second half of setup at the original size before releasing
    // the keys. A passive hidden tab must never initiate a resize.
    const completingStartup = automatic && ctx.serialStartupPending && ctx.serialSizeRequest;
    var dimensions = completingStartup || preferredGrid(ctx);
    if (!dimensions) return;
    var rows = dimensions.rows, cols = dimensions.cols;
    var signature = ctx.off + ':' + cols + ':' + rows;
    if (automatic && signature === ctx.autoSizeAttempt) return;
    if (!completingStartup) ctx.serialViewportChanged = false;
    if (automatic && ctx.serialConfigured && rows === ctx.screenGeometry?.rows && cols === ctx.screenGeometry.cols) return;
    ctx.autoSizeAttempt = signature; ctx.serialSizePending = true;
    var sizeGeometryGen = ctx.geometryGen;
    var request: SizeRequest = ctx.serialSizeRequest = {cols, rows, off:ctx.off};
    if (!automatic) serialSizeStatus(ctx, ' 正在同步串口终端尺寸…', true);
    client.resize(ctx, {cols, rows, observed_off: ctx.off, automatic}).then(function (d) {
      if (!isCurrent(ctx)) return;
      if (ctx.geometryGen !== sizeGeometryGen) return;
      if (request.completed) return; // A fresh stream state can arrive before this HTTP result.
      if (d.geometry && !ctx.screenManaged) applySerialGeometry(ctx, d.geometry);
      if (automatic && ctx.serialConfigured && !d.ok && d.code === 'not-idle') ctx.serialViewportChanged = true;
      if (ctx.serialStartupPending && (!d.ok || d.skipped)) {
        ctx.serialStartupPending = false; void flushInput(ctx);
      }
      if (d.ok && !d.pending) {
        request.completed = true;
        clearSerialSizeStatus(ctx);
      } else if (!d.ok && !automatic) {
        serialSizeStatus(ctx, d.code === 'not-idle' || d.code === 'busy'
          ? ' 等待空闲控制台同步尺寸' : ' 尺寸同步失败：' + (errorMessage(d.error) || ''));
      }
    }).catch(function (e: unknown) {
      if (!isCurrent(ctx) || ctx.geometryGen !== sizeGeometryGen || request.completed) return;
      if (ctx.serialStartupPending) { ctx.serialStartupPending = false; void flushInput(ctx); }
      if (!automatic) serialSizeStatus(ctx, ' 尺寸同步失败：' + (e instanceof Error ? e.message : String(e)));
    }).finally(function () {
      ctx.serialSizePending = false;
      if (!isCurrent(ctx)) return;
      void flushInput(ctx);
      // A prompt can arrive while we are still waiting for the HTTP reply.
      if (ctx.serialViewportChanged || (ctx.serialStartupPending && ctx.off > request.off)) scheduleSerialSize(ctx);
    });
  }
  function syncSerialSize() { requestSerialSize(view, false); }
  function scheduleSerialSize(ctx: View, layoutChange = false) {
    clearTimeout(ctx.serialSizeTimer);
    ctx.serialSizeTimer = undefined;
    if (!terminalVisible(ctx) || ctx.sid !== 'serial' || document.visibilityState === 'hidden' && !ctx.serialStartupPending) return;
    // Record the first visible grid without taking it over. Screen updates
    // from another viewer and redraws are not local resize events.
    if (ctx.initialRendered && (layoutChange || !ctx.serialViewport)) {
      const grid = preferredGrid(ctx);
      if (!grid) return;
      const next = grid.cols + ':' + grid.rows;
      if (ctx.serialViewport && ctx.serialViewport !== next) ctx.serialViewportChanged = true;
      ctx.serialViewport = next;
    }
    if (ctx.serialConfigured && !ctx.serialViewportChanged || !idleSerialPrompt(ctx)) return;
    ctx.serialSizeTimer = browser.setTimeout(function () {
      ctx.serialSizeTimer = undefined;
      requestSerialSize(ctx, true);
    }, 400);
  }
  function applySerialGeometry(ctx: View, geometry?: Geometry | null) {
    if (ctx.sid !== 'serial' || !geometry || geometry.rows < 2 || geometry.rows > 200
        || geometry.cols < 20 || geometry.cols > 500) return;
    if (!ctx.screenManaged) completeSerialSize(ctx, geometry, ctx.off);
    if (ctx.serialMode === 'shell' && ctx.serialRows === geometry.rows && ctx.serialCols === geometry.cols) return;
    ctx.serialRows = geometry.rows; ctx.serialCols = geometry.cols;
    ctx.serialMode = 'shell'; ctx.linuxConsole = true;
    fitTerminal(ctx); syncTerminalLayers(ctx);
  }

  function applyManagedGeometry(ctx: View, geometry?: Geometry | null) {
    if (!geometry) return;
    ctx.screenGeometry = geometry;
    fitTerminal(ctx); syncTerminalLayers(ctx);
  }
  function updateTerminalState(ctx: View, payload: Payload, metadataOnly = false) {
    if (!isCurrent(ctx) || !payload.terminal_state) return;
    var state = payload.terminal_state;
    ctx.internalOutput = !!state.managed && !!state.internal_output;
    if (state.managed) {
      ctx.terminalRevision = state.revision;
      if (!metadataOnly) {
        ctx.screenManaged = true; ctx.screenPhase = state.phase;
        ctx.needsBootViewport = state.needs_boot_viewport === true || (['text', 'shell'].includes(state.phase || '') && (state.geometry?.rows ?? Infinity) < 5);
        ctx.linuxConsole = state.phase !== 'firmware';
        applyManagedGeometry(ctx, state.geometry);
      }
    }
    ctx.serialConfigured = state.serial_configured && !(state.geometry && state.geometry.rows < 5);
    ctx.serialReady = state.serial_ready;
    if (ctx.sid === 'serial' && state.serial_ready && state.serial_configured
        && !state.internal_output && !state.error) {
      completeSerialSize(ctx, state.geometry, payload.off);
      if (metadataOnly && ctx.serialViewportChanged && !ctx.serialSizeTimer) scheduleSerialSize(ctx);
    }
    if (ctx.serialStartupPending && state.serial_configured && state.serial_ready) {
      ctx.serialStartupPending = false; flushInput(ctx);
    }
    if (typeof payload.terminal_writable === 'boolean' && ctx.sid !== 'serial') {
      if (state.control_revision !== undefined && state.control_revision < ctx.controllerRevision) return;
      ctx.controllerRevision = state.control_revision || 0;
      if (Object.prototype.hasOwnProperty.call(state, 'controller')) ctx.sessionController = state.controller;
      if (Object.prototype.hasOwnProperty.call(state, 'return_controller')) ctx.returnController = state.return_controller;
      const degraded = !!(ctx.registryDegraded || payload.registry_degraded);
      ctx.releaseSupported = !degraded && state.release_supported === true;
      const writable = payload.terminal_writable && !degraded;
      if (ctx.readonly && writable) ctx.lastSizeRequest = null;
      var controlChanged = ctx.readonly === writable;
      ctx.readonly = !writable; ctx.canTakeover = ctx.readonly && !degraded;
      if (ctx.readonly) {
        ctx.inputQueue = []; clearTimeout(ctx.inputTimer); ctx.inputTimer = 0;
        clearTimeout(ctx.sizeTimer); ctx.sizeTimer = 0;
      }
      ctx.term.options.cursorBlink = !ctx.readonly;
      setInputMode(ctx);
      if (controlChanged && options.onControlChange) options.onControlChange(ctx);
    }
    if (state.error) showTerminalStatus(' 终端状态不可用：' + errorMessage(state.error));
  }

  function resizeTerm() {
    var ctx = view;
    if (!terminalVisible(ctx)) return;
    rememberLayout();
    try { fitTerminal(ctx); syncTerminalLayers(ctx); } catch (e) {}
    if (window.requestAnimationFrame) window.requestAnimationFrame(function () {
      if (!terminalVisible(ctx)) return;
      try { fitTerminal(ctx); syncTerminalLayers(ctx); ctx.term.refresh(0, ctx.term.rows - 1); } catch (e) {}
      pushSize(ctx); syncSerialPresentation(ctx); scheduleSerialSize(ctx, true);
    });
    pushSize(ctx);
    scheduleSerialSize(ctx, true);
    options.scheduleCommandNav(ctx);
  }
  function setFontSize(value: string | number) {
    if (!layout.setFontSize(value)) return;
    resizeTerm();
    if (view) syncSerialPresentation(view);
  }
  // 把浏览器终端尺寸推给后端,后端 ioctl 到 pty —— 否则远端以为自己是 80x24,
  // 宽度用不满,vi/htop 也按错误列数画。串口那条没法协商(线路上没有 window-change)。
  function pushSize(ctx: View) {
    if (!terminalVisible(ctx) || ctx.sid === 'serial' || ctx.readonly) return;
    clearTimeout(ctx.sizeTimer);
    ctx.sizeTimer = browser.setTimeout(function () {
      if (!terminalVisible(ctx) || ctx.readonly) return;
      var dimensions = ctx.screenManaged ? preferredGrid(ctx) : {cols: ctx.term.cols, rows: ctx.term.rows};
      if (!dimensions) return;
      // SSH and ADB PTYs require at least five rows even in a short viewport.
      var rows = Math.max(5, dimensions.rows);
      var signature = dimensions.cols + ':' + rows;
      if (signature === ctx.lastSizeRequest) return;
      ctx.lastSizeRequest = signature;
      client.resize(ctx, {cols: dimensions.cols, rows}).then(response => {
        if (!response.ok) ctx.lastSizeRequest = null;
      }).catch(function () { ctx.lastSizeRequest = null; });
    }, 250);
  }
  window.addEventListener('resize', resizeTerm);
  // Device metadata and tab controls can change height without a window resize.
  // Refit after the terminal host itself changes so its last row stays visible.
  if (window.ResizeObserver) {
    new window.ResizeObserver(resizeTerm).observe($('d-term'));
  }
  // 后台标签页里 rAF 被暂停,xterm 渲染器停摆;切回来要重算尺寸 + 强制重绘,
  // 否则表现为"切走再切回来终端就不渲染了,得刷新"(踩过)
  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState === 'visible') {
      resizeTerm();
      const term = view?.term;
      if (term) { try { term.refresh(0, term.rows - 1); } catch (e) {} }
    }
  });

  function writeTerminalPayload(ctx: View, payload: Payload) {
    if (!isCurrent(ctx)) return;
    ctx.renderQueue.push(payload);
    drainRenderQueue(ctx);
  }
  function drainRenderQueue(ctx: View) {
    if (!isCurrent(ctx) || ctx.renderBusy || !ctx.renderQueue.length) return;
    var payload = ctx.renderQueue.shift(), epoch = ctx.renderEpoch;
    if (!payload) return;
    ctx.renderBusy = true;
    renderTerminalPayload(ctx, payload, function () {
      if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
      ctx.renderBusy = false; drainRenderQueue(ctx);
    });
  }
  function syncSerialPresentation(ctx: View) {
    if (!terminalVisible(ctx) || !ctx.screenManaged || !ctx.screenGeometry || ctx.sid !== 'serial'
        || (ctx.screenPhase !== 'text' && !(ctx.screenPhase === 'shell' && ctx.screenGeometry.rows < 5))
        || (ctx.readonly && !ctx.needsBootViewport) || ctx.internalOutput || ctx.inputQueue.length || ctx.inputSending) return;
    var grid = preferredGrid(ctx);
    // A firmware or boot reset can replace the shared grid in an unchanged viewport.
    if (!grid) return;
    const size = grid.cols + ':' + grid.rows + ':' + ctx.terminalRevision;
    if ((ctx.screenGeometry.cols !== grid.cols || ctx.screenGeometry.rows !== grid.rows)
        && ctx.presentationAttempt !== size) {
      ctx.presentationAttempt = size;
      client.resize(ctx, {...grid, observed_off: ctx.off, automatic: true, presentation: true})
        .catch(function () {});
    }
  }
  function renderTerminalPayload(ctx: View, payload: Payload, done: () => void) {
    var epoch = ctx.renderEpoch;
    if (!isCurrent(ctx)) return;
    if (ctx.sid === 'serial' && payload.terminal_gap) {
      ctx.lastCaptureGap = Object.assign({at:Date.now() / 1000}, payload.terminal_gap);
    }
    if (payload.terminal_state && payload.terminal_state.managed) {
      updateTerminalState(ctx, payload);
      var snapshot = payload.terminal_snapshot;
      var raw = snapshot ? '\x18\x1bc' + atob(snapshot.data || '') + atob(snapshot.pending || '') : atob(payload.data_b64 || '');
      if (snapshot) {
        options.clearCommandDecorations(ctx);
        // Reset inside the ordered write, not between asynchronous xterm
        // writes. CAN also cancels an unfinished OSC/DCS before replaying RIS.
        ctx.term.clearSelection();
        applyManagedGeometry(ctx, snapshot.geometry);
      }
      var managedWritten = function () {
        if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
        ctx.initialRendered = true;
        if (snapshot) scheduleFullRefresh(ctx);
        scheduleSerialSize(ctx); pushSize(ctx);
        syncSerialPresentation(ctx);
        options.scheduleCommandNav(ctx); done();
      };
      if (raw) ctx.term.write(Uint8Array.from(raw, function (c) { return c.charCodeAt(0); }), managedWritten);
      else managedWritten();
      return;
    }
    // The archive endpoint returns the complete file.  Expand xterm's buffer
    // to the payload's line count before writing so the UI does not silently
    // evict the beginning of a large daily log.
    if (ctx.kind === 'log' && typeof payload.data === 'string') {
      var lines = payload.data.split('\n').length + 10;
      if (lines > ctx.term.options.scrollback) ctx.term.options.scrollback = lines;
    }
    if (ctx.sid === 'serial' && payload.off !== undefined && ctx.lastRenderedOff != null
        && payload.off < ctx.lastRenderedOff) { done(); return; }
    if (ctx.sid === 'serial' && ctx.screenManaged && payload.terminal_state?.managed === false) {
      // Process this handover in render order. A failed parser can leave a
      // fixed shell grid behind even when the next packet is raw boot data.
      ctx.screenManaged = false;
      ctx.screenGeometry = ctx.terminalRevision = undefined;
      ctx.serialMode = ctx.screenPhase === 'firmware' ? 'firmware' : 'text';
      ctx.serialRows = ctx.serialMode === 'firmware' ? ctx.term.rows : 24;
      ctx.serialCols = null;
      ctx.bootScan = {prefix:''};
      resetProgress(ctx);
      fitTerminal(ctx);
      syncTerminalLayers(ctx);
    }
    if (payload.terminal_initial_geometry) applySerialGeometry(ctx, payload.terminal_initial_geometry);
    var redraw = false;
    // Scroll just the occupied rows into xterm's normal history. The
    // alternate screen has no scrollback, including while a menu is open.
    function scrollText(keepLine = false) {
      const buffer = ctx.term.buffer.active;
      let rows = keepLine ? buffer.cursorY : ctx.term.rows;
      if (!keepLine) while (rows && !buffer.getLine(buffer.baseY + rows - 1)?.translateToString(true)) rows--;
      const home = keepLine ? '\x1b[1;' + (buffer.cursorX + 1) + 'H' : '\x1b[H';
      return '\x1b[' + ctx.term.rows + ';1H' + '\n'.repeat(rows) + home;
    }
    const restore = '\x18\x1b[!p\x1b[0m\x1b[?25h\x1b[?7h\x1b[r';
    function startStage(reset: boolean, kernel: boolean, shown: string, cleared: boolean) {
      if (!kernel && !reset && ctx.serialMode === 'text') return '';
      options.clearCommandDecorations(ctx);
      ctx.term.clearSelection();
      ctx.serialRows = 24; ctx.serialCols = null; ctx.serialMode = 'text'; ctx.geometryGen++;
      ctx.linuxConsole = kernel;
      resetProgress(ctx);
      if (reset) {
        ctx.term.reset(); ctx.term.clear();
        ctx.initialRendered = false;
      }
      fitTerminal(ctx);
      syncTerminalLayers(ctx);
      // Only restore a split banner if its original screen has gone away.
      if (reset || cleared) return shown;
      return restore + scrollText(!!shown);
    }
    function writeStage(raw: string) {
      // The progress decoder joins split CSI sequences. Fit all absolute
      // firmware positions in this stage before xterm starts parsing it.
      if (ctx.linuxConsole || !raw) { write(raw, nextStage); return; }
      const pattern = /\x1b\[(?:([0-9]{0,3})(?:;[0-9]{0,3})?[Hf]|2J)/g;
      let rows = ctx.serialRows || 24, first = -1;
      for (const match of raw.matchAll(pattern)) {
        if (match[1] === undefined) {
          // Don't shrink a live GRUB grid before its erase handler can read
          // the bottom rows, or discard positions earlier in this packet.
          if (!ctx.serialCols && first < 0 && !hasGrubTitle(ctx.term)) rows = 24;
          ctx.term.clearSelection();
        } else {
          const row = Number(match[1] || 1);
          if (row < 1 || row > 200) continue;
          rows = Math.max(rows, row);
        }
        if (first < 0) first = match.index!;
      }
      // Some firmware resets the full scrolling region during a redraw.
      // Keep that redraw inside the menu, even for a split CSI sequence.
      function menuBytes(text: string) {
        return text.replace(/\x1b\[(?:[01]?;(\d*))?r/g, (seq, bottom) =>
          !Number(bottom) || Number(bottom) === ctx.term.rows ? '\x1b[2;' + ctx.term.rows + 'r' : seq);
      }
      function menu(text: string) {
        writeFirmware(ctx, text, write, () => isCurrent(ctx) && epoch === ctx.renderEpoch, nextStage);
      }
      if (first < 0) {
        if (ctx.serialMode === 'firmware') menu(menuBytes(raw));
        else write(raw, nextStage);
        return;
      }
      const entering = ctx.serialMode !== 'firmware';
      const resize = rows !== ctx.term.rows;
      const {cursorY, cursorX} = ctx.term.buffer.active;
      // Resizing with a bottom-row cursor can pull history into the menu
      // (grow) or push menu cells into history (shrink). Park it first.
      const park = !entering && resize && cursorY >= Math.min(rows, ctx.term.rows) - 1;
      write(park ? '\x1b[H' : '', () => {
        if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
        ctx.serialMode = 'firmware';
        ctx.serialRows = rows;
        fitTerminal(ctx);
        syncTerminalLayers(ctx);
        // Exclude row one from the scrolling region. Xterm then scrolls
        // inside the menu on a bottom-row LF without archiving menu rows.
        const region = '\x1b[2;' + ctx.term.rows + 'r';
        if (!entering) {
          const cursor = '\x1b[' + (cursorY + 1) + ';' + (cursorX + 1) + 'H';
          menu((resize ? region + cursor : '') + menuBytes(raw));
          return;
        }
        // Measure occupied rows after the text before the first CUP/ED.
        write(raw.slice(0, first), () => {
          if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
          menu('\x1b[r' + scrollText() + region + menuBytes(raw.slice(first)));
        });
      });
    }
    function written() {
      if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
      ctx.initialRendered = true;
      if (payload.terminal_geometry && ctx.serialMode !== 'firmware') applySerialGeometry(ctx, payload.terminal_geometry);
      scheduleSerialSize(ctx);
      if (ctx.archiveSearchQuery) {
        const query = ctx.archiveSearchQuery;
        ctx.archiveSearchQuery = '';
        options.findArchiveMatch(query);
      }
      if (redraw || ctx.sid === 'serial' && ctx.serialMode === 'text') scheduleFullRefresh(ctx);
      options.scheduleCommandNav(ctx);
      done();
    }
    if (typeof payload.data_b64 === 'string') {
      var raw = atob(payload.data_b64);
      if (ctx.sid === 'serial' && payload.off !== undefined && ctx.lastRenderedOff != null) {
        const start = payload.off - raw.length;
        if (start > ctx.lastRenderedOff) {
          ctx.lastCaptureGap = {from:ctx.lastRenderedOff, to:start, at:Date.now() / 1000};
          ctx.bootScan.prefix = '';
          ctx.bootScan.grubMenu = undefined;
          resetProgress(ctx);
        } else if (start < ctx.lastRenderedOff) {
          raw = raw.slice(ctx.lastRenderedOff - start);
        }
      }
      if (payload.off !== undefined) ctx.lastRenderedOff = payload.off;
    } else raw = payload.data || '';
    const binary = typeof payload.data_b64 === 'string';
    function write(raw: string, next: () => void) {
      if (!raw) { next(); return; }
      if (/\x1b(?:\[[0-9;?]*[ABCDEFGHJKSTfhl]|[78])/.test(raw)) redraw = true;
      ctx.term.write(binary ? Uint8Array.from(raw, c => c.charCodeAt(0)) : raw, next);
    }
    if (ctx.sid !== 'serial') { write(raw, written); return; }
    const lostShellSize = payload.terminal_initial_geometry && payload.terminal_geometry === null;
    const parts = splitBoot(ctx.bootScan, raw, ctx.linuxConsole && !lostShellSize);
    let index = 0;
    function nextStage() {
      if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
      const part = parts[index++];
      if (!part) { written(); return; }
      // Geometry and buffer changes must wait for the previous stage's last
      // byte, even when a single poll contains firmware and kernel together.
      const alternate = ctx.term.buffer.active.type === 'alternate';
      const clearMenu = part.start === 'advance' && (ctx.serialMode === 'firmware' || alternate);
      const history = clearMenu && part.kernel && ctx.serialMode === 'firmware' ? grubHistory(ctx, part.shown) : '';
      // Clear the current menu before shrinking the grid, or xterm can move
      // highlighted firmware cells into the loader's scrollback on resize.
      const clear = clearMenu ? (alternate ? '\x18\x1b[?1049l' : '') + restore + '\x1b[2J\x1b[H' : '';
      write(clear, () => {
        if (!isCurrent(ctx) || epoch !== ctx.renderEpoch) return;
        if (part.start) ctx.bootScan.grubMenu = undefined;
        const prefix = part.start ? startStage(part.start === 'reset', part.kernel, part.shown, clearMenu) : '';
        const bytes = ctx.progress ? ctx.progress.rewrite(part.raw) : part.raw;
        if (!history) { writeStage(prefix + bytes); return; }
        // The rendered cells are Unicode, even when the next UART chunk is
        // binary. Scroll them above the new grid before drawing the kernel.
        ctx.term.write(history + '\n'.repeat(ctx.term.rows - 1) + '\x1b[H', () => {
          if (isCurrent(ctx) && epoch === ctx.renderEpoch) writeStage(prefix + bytes);
        });
      });
    }
    nextStage();
  }

  function scheduleFullRefresh(ctx: View) {
    if (!isCurrent(ctx) || ctx.refreshFrame) return;
    var refresh = function () {
      ctx.refreshFrame = 0;
      if (!isCurrent(ctx)) return;
      try {
        if (ctx.sid === 'serial') { fitTerminal(ctx); syncTerminalLayers(ctx); }
        ctx.term.refresh(0, ctx.term.rows - 1);
      } catch (e) {}
    };
    if (window.requestAnimationFrame) ctx.refreshFrame = window.requestAnimationFrame(refresh);
    else refresh();
  }

  function showPort(ctx: View, packet: Payload) {
    const label = packet.dev || packet.ip || '';
    options.updatePortLabel(ctx, label);
  }

  function startStream(ctx: View) {
    if (!isCurrent(ctx) || ctx.serialReplaced) return;
    stopStream();
    stopReading = startTerminalOutput<Payload>(ctx, {
      browser: global, fetch, clientId: global.DeckLabUI.clientId,
      isCurrent: () => isCurrent(ctx),
      receiveMetadata(packet, acceptOwner) {
        if (acceptOwner && ctx.sid === 'serial' && Object.prototype.hasOwnProperty.call(packet, 'input_owner')) {
          options.updateInputOwner?.(ctx, packet.input_owner);
        }
        updateTerminalState(ctx, packet, true);
        wiring.packet(ctx, packet);
      },
      receiveOutput(packet) {
        showPort(ctx, packet);
        // The xterm instance keeps partial escape sequences and UTF-8 bytes across packets.
        writeTerminalPayload(ctx, packet);
      },
      showLoading(message) {
        if (loadingNotice && (message || loadingNotice.firstChild)) showTerminalStatus(message, loadingNotice);
      },
      showStatus(message) {
        if (message) wiring.stop();
        return showTerminalStatus(message);
      },
    });
  }

  return {
    get current() { return view; },
    wiringAvailable(available: boolean) { wiring.directory(view, available); },
    get fontSize() { return layout.fontSize; },
    fontSizes: layout.fontSizes,
    isCurrent: isCurrent, create: createView, dispose: disposeView,
    resize: resizeTerm, redraw: redrawTerminal, syncSerialSize: syncSerialSize, setFontSize: setFontSize,
    write: writeTerminalPayload, start: startStream, retireSerial, send: send, updateState: updateTerminalState,
    setComposerReadonly, stageCommand, draft:composer.draft, clearDraft:composer.clear
  };
}

export const terminalViewModule = {create, mountClipboard};
