import type {webUpdate as webUpdateModule} from '../web-update';
import type {Sharing} from '../sharing';
import type {desktop as desktopModule} from '../desktop';
import type {boardControl as boardControlModule} from '../board-control';
import type {boardActions as boardActionsModule, diagnostics as diagnosticsModule,
  identityAssociation as identityAssociationModule, probeSettings as probeSettingsModule} from '../diagnostics';
import type {imageStore as imageStoreModule} from '../image-store';
import type {fileTransfer as fileTransferModule} from '../file-transfer';
import type {imageWorkspaces as imageWorkspacesModule} from '../image-workspaces';
import type {navigation as terminalNavigationModule, records as terminalRecordsModule,
  workspace as terminalWorkspaceModule} from '../terminal-navigation';
import type {archives as archiveModule} from '../archives';
import type {taskModule} from '../tasks';
import type {boardTestsUI} from '../board-tests';
import type {deviceDirectory as deviceDirectoryModule} from '../device-directory';
import type {terminalSessions as sessionModules} from '../terminal-sessions';
import type {terminalViewModule} from '../terminal-view';
import type {stationSettings} from '../settings';
import {createWorkbenchFlashEntry} from './flashing';
import {mountWorkbenchToolbar} from './toolbar';

/* Compose the workbench controllers and connect their component events. */
(function (browser: Window) {
  'use strict';

  type Terminal = ReturnType<typeof terminalViewModule.create>;
  type View = NonNullable<Terminal['current']>;
  type Directory = ReturnType<typeof deviceDirectoryModule.create>;
  type Board = NonNullable<ReturnType<Directory['find']>>;
  type SessionList = ReturnType<typeof sessionModules.createSessionList>;
  type Sessions = ReturnType<typeof sessionModules.create>;
  type Archive = ReturnType<ReturnType<typeof sessionModules.createArchiveTabs>['make']>;
  type InputMode = ReturnType<typeof sessionModules.serialInput.createMode>;
  type TaskUI = ReturnType<typeof taskModule.create>;
  type Access = Parameters<ReturnType<typeof webUpdateModule.create>['observeAccess']>[0] & {
    board_recovery_authorized?: boolean;
    desktop_preview_enabled?: boolean;
    usb_topology_enabled?: boolean;
  };
  interface WorkbenchModules {
    DeckLabArchives: typeof archiveModule;
    DeckLabBoardActions: typeof boardActionsModule;
    DeckLabBoardControl?: typeof boardControlModule;
    DeckLabBoardLinks: typeof deckLabBoardLinks;
    DeckLabBoardTests?: typeof boardTestsUI;
    DeckLabDesktop?: typeof desktopModule;
    DeckLabDevices: typeof deviceDirectoryModule;
    DeckLabDiagnostics: typeof diagnosticsModule;
    DeckLabFileTransfer?: typeof fileTransferModule;
    DeckLabIdentityAssociation: typeof identityAssociationModule;
    DeckLabImageStore?: typeof imageStoreModule;
    DeckLabImageWorkspaces?: typeof imageWorkspacesModule;
    DeckLabProbeSettings: typeof probeSettingsModule;
    DeckLabSettings?: typeof stationSettings;
    DeckLabSharing?: Sharing;
    DeckLabTasks: typeof taskModule;
    DeckLabTerminalNavigation: typeof terminalNavigationModule;
    DeckLabTerminalRecords: typeof terminalRecordsModule;
    DeckLabTerminalSessions: typeof sessionModules;
    DeckLabTerminalView: typeof terminalViewModule;
    DeckLabTerminalWorkspace: typeof terminalWorkspaceModule;
    DeckLabWebUpdate: typeof webUpdateModule;
    DeckLabControlSlots?: object;
    DeckLabDeviceAgent?: {selectionChanged(): void};
    DeckLabShareSelection?: () => Board | null;
  }

  const window = browser as Window & WorkbenchModules;
  const UI = window.DeckLabUI;
  const {formatBytes:fmt, age:ago, copyText} = UI;
  type TextInput = 'archive-position-seek' | 'archive-copy-fallback' | 'archive-filter';
  function $(id: TextInput): HTMLInputElement;
  function $(id: 'archive-alias-dialog'): HTMLDialogElement;
  function $(id: string): HTMLElement;
  function $(id: string): HTMLElement { return UI.byId(id); }
  const fetch = UI.fetch;
  const deviceMenu = window.DeckLabBoardActions.mountMenu({
    current: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    toggleInfo: () => workspace.toggleInfo(),
    identify: () => identity.identifyCurrent(),
    probeSettings: () => { void probeSettings.open(); },
    diagnostics: function (ctx) { diagnostics.device(ctx); }
  });
  const renderTaskStatus = window.DeckLabTerminalSessions.mountTaskStatus($('d-status'));
  const ownsInput = window.DeckLabTerminalSessions.serialInput.owns;
  const inputMode: InputMode = window.DeckLabTerminalSessions.serialInput.createMode({
    isCurrent: function (ctx) { return isCurrent(ctx); },
    display: function (ctx) { workspace.setDisplayContext(ctx); },
    composer: function (ctx) { if (isCurrent(ctx)) terminalView.setComposerReadonly(ctx); },
    sessionControls: function (ctx) { if (isCurrent(ctx)) terminalSessions.renderControls(ctx); },
    inputControls: function (ctx) { serialInputOwner.refresh(ctx); },
    advance: function () { deviceDirectory.advanceOwnership(); },
    rememberOwner: function (ctx, owner) {
      const board = deviceDirectory.find(ctx.key);
      if (board) board.input_owner = owner;
    }
  });
  let boardRecoveryAuthorized = false, desktopPreviewAuthorized = false;
  const webUpdate = window.DeckLabWebUpdate.create(refreshAccess);
  let accessLoaded = false, accessPending = false;
  async function refreshAccess() {
    if (accessPending) return;
    accessPending = true;
    const controller = new AbortController();
    const timeout = setTimeout(function () { controller.abort(); }, 8000);
    try {
      const response = await fetch('/api/access', {cache: 'no-store', signal: controller.signal});
      if (!response.ok) return;
      const access: Access = await response.json();
      webUpdate.observeAccess(access);
      if (accessLoaded) return;
      accessLoaded = true;
      boardRecoveryAuthorized = access.board_recovery_authorized === true;
      desktopPreviewAuthorized = access.desktop_preview_enabled === true;
      $('b-usb-topology').hidden = access.usb_topology_enabled !== true;
      if (boardControl) boardControl.refresh(terminalView.current);
      if (desktop) desktop.refresh(terminalView.current);
      if (isCurrent(terminalView.current)) inputMode.render(terminalView.current);
    } catch (_) {
      // A temporary disconnect during an upgrade should leave the current view intact.
    } finally {
      clearTimeout(timeout);
      accessPending = false;
    }
  }
  const sessionList: SessionList = window.DeckLabTerminalSessions.createSessionList({
    current: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    selected: function () { return deviceDirectory.selected; },
    connection: function (key) { var board = deviceDirectory.find(key); return board?.alive ? board.connection_id : undefined; },
    createView: createView, renderTabs: function () { renderTabs(); }, resize: function () { resizeTerm(); },
    startArchive: function (ctx, archive) { archiveTabs.read(ctx, archive); },
    startLive: function (ctx) { if (isCurrent(ctx)) startStream(ctx); },
    refreshRecords: function () {
      loadLogs();
      commandLists.frequent();
      if (records.visible('sessions') || records.visible('events')) loadActivity();
    }
  });
  const switchSession = sessionList.open, loadSessions = sessionList.refresh;
  const archiveTabs = window.DeckLabTerminalSessions.createArchiveTabs({
    isCurrent: function (ctx) { return isCurrent(ctx); }, find: sessionList.find,
    sessions: sessionList.sessions, open: switchSession,
    preview: function (ctx, url, anchor, fallback, query) {
      if (isCurrent(ctx)) archives.openPreview(ctx, url, anchor, fallback, query);
    },
    write: function (ctx, payload) { if (isCurrent(ctx)) terminalView.write(ctx, payload); }
  });
  // The records controller paints synchronously before the workspace buttons exist.
  let updateWorkspaceTools: (() => void) | undefined;
  const records = window.DeckLabTerminalRecords.create({
    logs: function () { loadLogs(); },
    sessions: loadActivity, events: loadActivity,
    tasks: function () { taskUI.refresh(); },
    usage: function () { updateUsageHistory(deviceDirectory.find(deviceDirectory.selected)); },
    inputs: function () {
      if (!terminalView.current) return;
      renderCommandNav(terminalView.current);
      commandLists.history(0);
    },
    commands: function () { commandLists.frequent(true); }
  }, {
    compare: function () {
      const selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected) window.DeckLabBootCompare?.open(selected, deviceDirectory.items);
    },
    paintTools: function () { updateWorkspaceTools?.(); }
  });
  const adbConnection = window.DeckLabTerminalSessions.createAdbConnection({
    current: function () { return terminalView.current; }, currentConnection: connectionCurrent,
    canRecover: function () { return boardRecoveryAuthorized; }, recoverable: window.DeckLabTasks.adbRecoverable,
    run: function (ctx, recovery) { return taskUI.run('adb-connect', ctx, recovery); },
    sessions: sessionList.sessions, open: switchSession,
    refreshTabs: function () { renderTabs(); }, showStatus: showTaskStatus
  });
  const terminalSessions: Sessions = window.DeckLabTerminalSessions.create({
    current: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    sessions: sessionList.sessions, setSessions: sessionList.setSessions,
    open: switchSession, connectAdb: adbConnection.connect, canConnectAdb: adbConnection.canConnect,
    connectSsh: function (ctx) { ssh.connect(ctx); },
    sshSaved: function (ctx) { return ssh.settings(ctx).saved; },
    openSshSettings: function (ctx) { ssh.open(ctx); },
    setInputMode: function (ctx) { if (isCurrent(ctx)) inputMode.render(ctx); },
    updateState: function (ctx, receipt) { if (isCurrent(ctx)) terminalView.updateState(ctx, receipt); },
    loadSessions: loadSessions, resize: function () { terminalView.resize(); }
  });
  const renderTabs = terminalSessions.renderTabs, terminalControllerName = terminalSessions.controllerName;
  const activityHistory = window.DeckLabTerminalSessions.createActivity({
    current: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    connection: function (ctx) { var board = deviceDirectory.find(ctx.key); return board && board.connection_id; },
    openLive: function (entry, kind) {
      if (!sessionList.find(entry.sid)) sessionList.sessions().push(Object.assign({kind:kind}, entry));
      switchSession(entry.sid);
    },
    openArchive: function (ctx, file, label) { if (isCurrent(ctx)) archiveTabs.open(ctx, file, label); }
  });
  const deviceDirectory: Directory = window.DeckLabDevices.create({
    byId: $, fetch: fetch, age: ago,
    getView: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    open: select, followArchive: function (view, board) {
      const previous = isCurrent(view) ? view : null;
      identity.followArchive(view, board);
      ssh.followArchive(previous, board, terminalView.current);
    },
    renderInfo: function (info, board) { identity.check(); probeSettings.check(); ssh.check(); renderInfo(info, board); },
    loadSessions: loadSessions, loadActivity: loadActivity,
    updateInputOwner: function (view, owner) { if (isCurrent(view)) inputMode.fromInventory(view, owner); },
    updateBoardHeading: function (view, board) { boardActions.updateBoard(view, board); }, showUsage: function (key) {
      select(key); records.open('usage');
    }, updateUsageHistory: updateUsageHistory
  });
  const pollDevices = deviceDirectory.poll, adoptKey = deviceDirectory.adopt;
  const terminalView: Terminal = window.DeckLabTerminalView.create({
    byId: $, fetch: fetch, ownsInput: ownsInput, setInputMode: inputMode.render, displayControls: true,
    keyboardEnabled: function () { return serialInputOwner.keyboardEnabled(); },
    onControlChange: function () { renderTabs(); },
    board: function (key) { return deviceDirectory.items.find(function (board) { return board.key === key; }); },
    session: sessionList.find,
    takenOver: terminalSessions.takenOver,
    onSelect: function (key) { boardNavigation.viewSelected(key); },
    clearTerminalSearch: function (focus) { terminalSearch.clear(focus); },
    clearCommandDecorations: function (ctx) { clearCommandDecorations(ctx); },
    clearCommandNav: function () { terminalNavigation.clearNavigation(); },
    renderCommandNav: function (ctx) { renderCommandNav(ctx); },
    scheduleCommandNav: function (ctx) { scheduleCommandNav(ctx); },
    findArchiveMatch: function (query) {
      terminalSearch.setDraft(query);
      terminalSearch.search(1);
    },
    loadCommands: function () { commandLists.frequent(); },
    updatePortLabel: function (ctx, label) { boardActions.updatePort(ctx, label); },
    copyText: copyText, copySel: function (ctx) { terminalClipboard.copySelection(ctx); },
    updateInputOwner: inputMode.fromStream
  });
  window.DeckLabDevices.bindUsbTopology($, fetch, select);
  const isCurrent = terminalView.isCurrent;
  const serialInputOwner = window.DeckLabTerminalSessions.serialInput.create({
    current: function () { return terminalView.current; }, isCurrent: isCurrent,
    canRecover: function () { return boardRecoveryAuthorized; },
    controllerName: terminalControllerName, owns: ownsInput, advance: deviceDirectory.advanceOwnership,
    update: function (view, owner) { if (isCurrent(view)) inputMode.fromReceipt(view, owner); }
  });
  function createView(key: string, sid: string): View { return boardNavigation.createView(key, sid); }
  const resizeTerm = terminalView.resize;
  const startStream = terminalView.start, send = terminalView.send;
  const terminalNavigation = window.DeckLabTerminalNavigation.create({
    byId: $, isCurrent: isCurrent,
    getView: function () { return terminalView.current; },
    navigationVisible: function () { return records.visible('inputs'); },
    stageCommand: function (ctx, command) {
      return isCurrent(ctx) && terminalView.stageCommand(ctx, command, true) === 'staged';
    }
  });
  const clearCommandDecorations = terminalNavigation.clearDecorations;
  const renderCommandNav = terminalNavigation.renderNavigation;
  const scheduleCommandNav = terminalNavigation.scheduleNavigation;
  const commandLists = terminalNavigation.mountCommands({
    board:deviceDirectory.find, frequentVisible:function () { return records.visible('commands'); },
    openArchive:function (view, entry) {
      const {kind, file, off, at} = entry;
      if (isCurrent(view) && file && typeof off === 'number' && (kind === 'serial' || kind === 'ssh' || kind === 'adb')) {
        archives.openCommand(view, {kind, file, off, at});
      }
    }
  });
  const archives = window.DeckLabArchives.create({
    byId: $, formatBytes: fmt, fetch: fetch, isCurrent: isCurrent,
    getView: function () { return terminalView.current; },
    logsVisible: function () { return records.visible('logs'); },
    openLogs: function () { records.open('logs'); },
    setSearchDraft: function (query) { terminalSearch.setDraft(query); },
    openArchive: function (ctx, name, label, url, anchor, query) {
      if (isCurrent(ctx)) archiveTabs.open(ctx, name, label, url, anchor, query);
    },
    canEdit: function () { return boardRecoveryAuthorized; }
  });
  const loadLogs = archives.load;
  const terminalSearch = window.DeckLabTerminalWorkspace.mountSearch({
    selected: function () { return !!deviceDirectory.selected; },
    searchPreview: archives.searchPreview, searchTerminal: terminalNavigation.search,
    searchAll: archives.searchAll, searchBoots: archives.search,
    resetMatch: terminalNavigation.resetMatch,
    focusTerminal: function () { terminalView.current?.term.focus(); }
  });
  const workspace = window.DeckLabTerminalWorkspace.create({
    resize: resizeTerm, onInfoExpanded: deviceMenu.setInfoExpanded, syncSerialSize: terminalView.syncSerialSize,
    refreshPreview: archives.refreshPreview, redraw: terminalView.redraw,
    fontSize: function () { return terminalView.fontSize; }, fontSizes: terminalView.fontSizes,
    setFontSize: terminalView.setFontSize, recordVisible: records.visible, toggleRecord: records.toggle,
    openTransfer: function () {
      const selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected) window.DeckLabFileTransfer?.open(selected, deviceDirectory.items);
    },
    openFlash: function (flow, discover) {
      const selected = discover ? null : deviceDirectory.find(deviceDirectory.selected);
      if (discover || selected) flashing.open(selectedBoardStillCurrent(selected), selected, null, discover, flow);
    }
  });
  updateWorkspaceTools = workspace.updateTools;
  const diagnostics = window.DeckLabDiagnostics.create({
    byId:$, fetch:fetch, getBoard:deviceDirectory.find, isCurrent:isCurrent, formatBytes:fmt, copyText:copyText,
    controllerName:terminalControllerName, canRecover: function () { return boardRecoveryAuthorized; }
  });
  $('b-system-diagnostics').addEventListener('click', diagnostics.system);
  window.DeckLabSettings?.setActivationDetails(diagnostics.activation);
  const taskUI: TaskUI = window.DeckLabTasks.create({
    byId: $, fetch: fetch, age: ago,
    getView: function () { return terminalView.current; },
    visible: function () { return records.visible('tasks'); },
    openSession: function (task) {
      const result = task.result;
      if (!result?.sid) return;
      if (!sessionList.find(result.sid)) {
        sessionList.sessions().push({ sid: result.sid, kind: task.kind === 'adb-connect' ? 'adb' : 'ssh', ip: result.ip, actor: task.actor });
      }
      switchSession(result.sid);
    },
    retryADB: function (task) { adbConnection.recover(terminalView.current, task); },
    retrySSH: function (task) {
      ssh.open(terminalView.current, task.result?.ssh_user);
    },
    openBoardTest: function (task) { if (boardTests) boardTests.open(task); },
    openCommandReceipt: function (task) { if (commandReceipt) commandReceipt.open(task); },
    openTransfer: function (ctx, task) { window.DeckLabFileTransfer?.review(ctx, task); },
    openDetails: function (ctx, id) { diagnostics.task(ctx, id); },
    openFlash: function (task) {
      const target = task.flash_targets && task.flash_targets[0];
      if (target) {
        flashing.open(() => true, { target_id: target.target_id, target_generation: target.generation || target.target_generation,
          label: '刷机任务 · ' + task.id }, task);
        return;
      }
      const selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected) flashing.open(selectedBoardStillCurrent(selected), selected, task);
    }
  });
  const commandReceipt = window.DeckLabTasks.createCommandReceipt({
    byId: $, fetch: fetch,
    getView: function () { return terminalView.current; },
    boardLabel: function (ctx) { return deviceDirectory.find(ctx.key)?.label || ctx.key; },
    notice: UI.showTerminalStatus,
    refresh: function () { taskUI.refresh(); },
    openLogs: function () { records.open('logs'); },
    canRecover: function () { return boardRecoveryAuthorized; }
  });
  const boardTests = window.DeckLabBoardTests && window.DeckLabBoardTests.create({
    openCommandReceipt: function (task) { commandReceipt.open(task); },
    byId:$, fetch:fetch, copyText:copyText, getView:function () {
      const ctx = terminalView.current;
      return ctx?.serial ? {key:ctx.key, serial:ctx.serial, connectionId:ctx.connectionId,
        label:deviceDirectory.find(ctx.key)?.label} : null;
    }
  });
  const imageStore = window.DeckLabImageStore && window.DeckLabImageStore.create({byId:$,fetch:fetch,formatBytes:fmt,
    openTaskDetails: function (id) { diagnostics.task(null, id); }});
  const imageWorkspaces = window.DeckLabImageWorkspaces && window.DeckLabImageWorkspaces.create({byId:$,fetch:fetch,copyText:copyText,formatBytes:fmt});
  function selectedBoardStillCurrent(board: Board | null | undefined) {
    if (!board) return () => true;
    const {key, serial, connection_id} = board;
    return () => {
      const current = deviceDirectory.find(deviceDirectory.selected);
      return current?.key === key && current.serial === serial && current.connection_id === connection_id;
    };
  }
  const flashing = createWorkbenchFlashEntry(window, {
    byId: $, fetch: fetch, formatBytes: fmt, copyText: copyText,
    canBind: function () { return boardRecoveryAuthorized && !!window.DeckLabControlSlots; },
    bindControl: function (context) {
      const ctx = terminalView.current;
      if (ctx && ctx.connectionId === context.connection_id) boardControl?.bind(ctx);
    },
    openImageStore: function (choose, picker) { if (imageStore) imageStore.open(choose, picker); },
    openImageWorkspace: function (artifact, choose, settings) { if (imageWorkspaces) imageWorkspaces.open(artifact, choose, settings); }
  }, message => {
    const host = $(deviceDirectory.selected ? 'd-status' : 'share-status');
    const current = UI.showTerminalStatus(message, host);
    return () => { if (current()) UI.showTerminalStatus('', host); };
  });
  window.addEventListener('decklab-wiring-saved', function () {
    if (boardControl) boardControl.invalidate();
    flashing.refreshWiring();
  });
  const boardControl = window.DeckLabBoardControl && window.DeckLabBoardControl.create({
    byId: $, fetch: fetch, getView: function () { return terminalView.current; },
    portName: function (key) { return deviceDirectory.find(key)?.dev; },
    canBind: function () { return boardRecoveryAuthorized; },
    notice: function (message, ctx, taskId) { showTaskStatus(ctx, message, taskId); },
    openTaskDetails: function (ctx, id) { diagnostics.task(ctx, id); },
    onTask: function () { taskUI.refresh(); }
  });
  const desktop = window.DeckLabDesktop && window.DeckLabDesktop.create({byId:$,fetch:fetch,
    isOwner:function () { return boardRecoveryAuthorized; },
    canPreview:function () { return desktopPreviewAuthorized; },
    clientId:UI.clientId,copyText:copyText,stageSerialCommand:stageSerialCommand,
    prepareSetup:function () { ssh.close(); selectSetupSerial(); },getView:function () { return terminalView.current; }});
  window.DeckLabShareSelection = function () {
    return deviceDirectory.items.filter(function (device) { return device.key === deviceDirectory.selected; })[0] || null;
  };

  const terminalClipboard = window.DeckLabTerminalView.mountClipboard({
    byId:$, current:function () { return terminalView.current; },
    connection:function (key) { return deviceDirectory.find(key)?.connection_id; }, copyText:copyText,
    send:function (text, ctx, slow, paste) { if (isCurrent(ctx)) send(text, ctx, slow, paste); },
    slowPaste:serialInputOwner.slowPaste, rightPaste:serialInputOwner.rightPaste
  });
  serialInputOwner.bindPaste(terminalClipboard.requestPaste);

  function select(key: string, followLink = false) { boardNavigation.open(key, followLink); }

  function showTaskStatus(ctx: {key: string} | null, message: string, taskId?: string, retry?: () => void) {
    const details = taskId ? function () {
      if (isCurrent(ctx)) diagnostics.task(ctx, taskId);
    } : undefined;
    renderTaskStatus(message, details, retry);
  }

  function connectionCurrent(ctx: {key: string} | null, connectionId?: string) {
    if (!isCurrent(ctx) || ctx.connectionId !== connectionId) return false;
    const board = deviceDirectory.find(ctx.key);
    return board?.alive === true && board.connection_id === connectionId;
  }
  function selectSetupSerial() {
    if (terminalView.current?.sid !== 'serial') switchSession('serial');
  }
  function stageSerialCommand(command: string) {
    const ctx = terminalView.current;
    if (!ctx || ctx.sid !== 'serial') return '请连接当前设备的串口';
    if (!connectionCurrent(ctx, ctx.connectionId)) return '设备连接已变化，请重新选择设备';
    const result = terminalView.stageCommand(ctx, command);
    if (result === 'readonly') return '当前串口为只读';
    if (result === 'occupied') return '串口输入框已有内容，请先发送或清空';
    return '已填入串口，按回车执行';
  }
  const ssh = window.DeckLabTerminalSessions.ssh.create({
    board: deviceDirectory.find, currentConnection: connectionCurrent,
    currentView: function () { return terminalView.current; },
    selectTerminalSerial: function () {
      if (desktop) desktop.showTerminal();
      selectSetupSerial();
      return terminalView.current;
    },
    stageSerialCommand: stageSerialCommand, copyText: copyText,
    run: function (ctx, credentials) { return taskUI.run('ssh-connect', ctx, credentials); },
    refreshTabs: renderTabs, showFailure: showTaskStatus, adopt: adoptKey,
    sessions: sessionList.sessions, open: switchSession, poll: pollDevices
  });

  function loadActivity() { return activityHistory.load(); }
  function updateUsageHistory(board?: Board) {
    if (!records.visible('usage')) return;
    deviceDirectory.renderUsageHistory(board);
  }
  /* ---------- 动作 ---------- */
  const boardActions = window.DeckLabBoardActions.bind({
    current: function () { return terminalView.current; }, isCurrent: isCurrent,
    board: deviceDirectory.find, adopt: adoptKey, select: select, refreshDevices: pollDevices
  });

  /* ---------- 识别设备 / 一键开 SSH ---------- */
  const probeSettings = window.DeckLabProbeSettings.create({
    current: function () { return terminalView.current; },
    currentConnection: connectionCurrent,
    portLabel: function (key) {
      const board = deviceDirectory.find(key);
      return board?.dev || board?.by_path || key;
    },
    refreshDevices: pollDevices
  });
  function renderInfo(info: Board['info'] | undefined, board?: Board) {
    if (boardControl) boardControl.refresh(terminalView.current);
    if (desktop) desktop.refresh(terminalView.current);
    const box = $('d-info');
    const selected = board || (terminalView.current && deviceDirectory.find(terminalView.current.key));
    const visible = window.DeckLabBoardLinks.renderDeviceInfo(box, info || {}, selected?.links, deviceDirectory.describeWiring(selected));
    deviceMenu.setInfoAvailable(visible);
  }
  const identity = window.DeckLabIdentityAssociation.create({
    current: function () { return terminalView.current; },
    currentConnection: connectionCurrent, board: deviceDirectory.find,
    run: function (view, proof) { return taskUI.run('identify', view, proof ? {association: proof} : undefined); },
    adopt: adoptKey, showInfo: renderInfo, refreshDevices: pollDevices
  });
  const boardNavigation = window.DeckLabTerminalWorkspace.createLifecycle<Board, View, Archive>({
    directory: deviceDirectory, terminal: terminalView, workspace: workspace,
    sessions: sessionList, archives: archives, boardHeading: boardActions,
    closeDiagnostics: diagnostics.selectionChanged,
    closeBoardControls: function () { boardControl?.close(); desktop?.close(); },
    closeDialogs: function () { identity.close(); probeSettings.close(); ssh.close(); },
    clearTerminalSearch: terminalSearch.clear, resetSlowPaste: serialInputOwner.resetSlowPaste,
    resetInputTools: function () { serialInputOwner.closeOptions(); terminalClipboard.reset(); },
    makeArchive: archiveTabs.make, readArchive: archiveTabs.read,
    refreshRecords: function () {
      activityHistory.reset();
      terminalNavigation.renderFrequent('');
      loadActivity();
      taskUI.refresh();
      loadLogs();
      commandLists.frequent();
      if (records.visible('inputs')) commandLists.history(0);
    },
    renderInfo: function (board) { renderInfo(board?.info, board); },
    renderTabs: renderTabs, updateUsage: updateUsageHistory,
    notifyShare: function () { window.DeckLabSharing?.selectionChanged(); },
    notifyAgent: function () { window.DeckLabDeviceAgent?.selectionChanged(); }
  });

  const openShortcuts = window.DeckLabDevices.bindShortcuts($, function (direction, position) {
    if (deviceDirectory.jump(direction, position)) boardNavigation.focusTerminal();
  });
  mountWorkbenchToolbar({
    openImages: () => imageStore?.open(),
    openShortcuts,
    openSettings: () => window.DeckLabSettings?.open?.()
  });
  pollDevices();
  setInterval(function () {
    pollDevices();
    flashing.refreshUSB();
  }, 3000);
  refreshAccess();
  function checkVisibleVersion() {
    if (document.visibilityState === 'visible') refreshAccess();
  }
  setInterval(checkVisibleVersion, 20000);
  document.addEventListener('visibilitychange', checkVisibleVersion);
  archives.startRefresh();
})(window);
