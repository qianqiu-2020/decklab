/* Wire the workbench controllers after their original browser scripts have loaded. */
(function (browser: Window) {
  'use strict';

  type Terminal = ReturnType<typeof deckLabTerminalView.create>;
  type View = NonNullable<Terminal['current']>;
  type Directory = ReturnType<typeof deckLabDevices.create>;
  type Board = NonNullable<ReturnType<Directory['find']>>;
  type SessionList = ReturnType<typeof deckLabTerminalSessions.createSessionList>;
  type Sessions = ReturnType<typeof deckLabTerminalSessions.create>;
  type Archive = ReturnType<ReturnType<typeof deckLabTerminalSessions.createArchiveTabs>['make']>;
  type InputMode = ReturnType<typeof deckLabTerminalInputOwner.createMode>;
  type TaskUI = ReturnType<typeof deckLabTasks.create>;
  type ImageStore = ReturnType<typeof deckLabImageStore.create>;
  type ImageWorkspaces = ReturnType<typeof deckLabImageWorkspaces.create>;
  type FlashFlow = 'normal' | 'fast' | 'ram';
  type FlashTarget = {target_id: string; target_generation?: string; label: string};
  interface Flashing {
    open(target: Board | FlashTarget | null, task?: FlashWorkspaceTask | null, detect?: boolean, flow?: FlashFlow): void;
    refreshUSB(): void;
    refreshWiring(): void;
  }
  interface FlashingOptions {
    byId(id: string): HTMLElement;
    fetch: typeof browser.fetch;
    formatBytes(bytes: number): string;
    copyText(text: string): boolean;
    canBind(): boolean;
    bindControl(target: {connection_id: string}): void;
    openImageStore(...args: Parameters<ImageStore['open']>): void;
    openImageWorkspace(...args: Parameters<ImageWorkspaces['open']>): void;
  }
  type Access = Parameters<ReturnType<typeof deckLabWebUpdate.create>['observeAccess']>[0] & {
    board_recovery_authorized?: boolean;
    desktop_preview_enabled?: boolean;
    usb_topology_enabled?: boolean;
  };
  interface WorkbenchModules {
    DeckLabArchives: typeof deckLabArchives;
    DeckLabBoardActions: typeof deckLabBoardActions;
    DeckLabBoardControl?: typeof deckLabBoardControl;
    DeckLabBoardLinks: typeof deckLabBoardLinks;
    DeckLabBoardTests?: typeof deckLabBoardTests;
    DeckLabBootCompare?: typeof deckLabBootCompare;
    DeckLabDesktop?: typeof deckLabDesktop;
    DeckLabDevices: typeof deckLabDevices;
    DeckLabDiagnostics: typeof deckLabDiagnostics;
    DeckLabFileTransfer?: typeof deckLabFileTransfer;
    DeckLabIdentityAssociation: typeof deckLabIdentityAssociation;
    DeckLabImageStore?: typeof deckLabImageStore;
    DeckLabImageWorkspaces?: typeof deckLabImageWorkspaces;
    DeckLabProbeSettings: typeof deckLabProbeSettings;
    DeckLabSettings?: typeof deckLabSettings;
    DeckLabSharing?: typeof deckLabSharing;
    DeckLabTasks: typeof deckLabTasks;
    DeckLabTerminalInputOwner: typeof deckLabTerminalInputOwner;
    DeckLabTerminalNavigation: typeof deckLabTerminalNavigation;
    DeckLabTerminalRecords: typeof deckLabTerminalRecords;
    DeckLabTerminalSessions: typeof deckLabTerminalSessions & typeof deckLabTerminalActivity;
    DeckLabTerminalTaskStatus: typeof deckLabTerminalTaskStatus;
    DeckLabTerminalView: typeof deckLabTerminalView & typeof deckLabTerminalClipboard;
    DeckLabTerminalWorkspace: typeof deckLabTerminalWorkspace;
    DeckLabWebUpdate: typeof deckLabWebUpdate;
    DeckLabFlashing?: {create(options: FlashingOptions): Flashing};
    DeckLabControlSlots?: object;
    DeckLabDeviceAgent?: {selectionChanged(): void};
    DeckLabShareSelection?: () => Board | null;
  }

  const window = browser as Window & WorkbenchModules;
  const UI = window.DeckLabUI;
  const {formatBytes:fmt, age:ago, copyText} = UI;
  type TextInput = 'd-in' | 'terminal-search' | 'archive-position-seek' | 'archive-copy-fallback' | 'archive-filter'
    | 'boot-search-since' | 'boot-search-until' | 'boot-search-page';
  function $(id: TextInput): HTMLInputElement;
  function $(id: 'archive-alias-dialog'): HTMLDialogElement;
  function $(id: string): HTMLElement;
  function $(id: string): HTMLElement { return UI.byId(id); }
  const fetch = UI.fetch;
  const deviceMenu = window.DeckLabBoardActions.mountMenu({
    current: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    diagnostics: function (ctx) { diagnostics.device(ctx); }
  });
  const renderTaskStatus = window.DeckLabTerminalTaskStatus.mount($('d-status'));
  const ownsInput = window.DeckLabTerminalInputOwner.owns;
  const inputMode: InputMode = window.DeckLabTerminalInputOwner.createMode({
    isCurrent: function (ctx) { return isCurrent(ctx); },
    display: function (ctx) { workspace.setDisplayContext(ctx); },
    composer: function (ctx) { if (isCurrent(ctx)) terminalView.setComposerReadonly(ctx); },
    sessionControls: function (ctx) { if (isCurrent(ctx)) terminalSessions.renderControls(ctx); },
    serialControls: function (ctx) { serialInputOwner.refresh(ctx); },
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
  }, function () { updateWorkspaceTools?.(); });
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
    onControlChange: function () { renderTabs(); },
    board: function (key) { return deviceDirectory.items.find(function (board) { return board.key === key; }); },
    session: sessionList.find,
    takenOver: terminalSessions.takenOver,
    onSelect: function (key) { boardNavigation.viewSelected(key); },
    clearTerminalSearch: function (focus) { clearTerminalSearch(focus); },
    clearCommandDecorations: function (ctx) { clearCommandDecorations(ctx); },
    clearCommandNav: function () { terminalNavigation.clearNavigation(); },
    renderCommandNav: function (ctx) { renderCommandNav(ctx); },
    scheduleCommandNav: function (ctx) { scheduleCommandNav(ctx); },
    searchTerminal: function (direction) { workspace.search(direction); }, loadCommands: function () { commandLists.frequent(); },
    updatePortLabel: function (ctx, label) { boardActions.updatePort(ctx, label); },
    copyText: copyText, copySel: function (ctx) { terminalClipboard.copySelection(ctx); },
    updateInputOwner: inputMode.fromStream
  });
  window.DeckLabDevices.bindUsbTopology($, fetch, select);
  const isCurrent = terminalView.isCurrent;
  const serialInputOwner = window.DeckLabTerminalInputOwner.create({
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
    navigationVisible: function () { return records.visible('inputs'); }
  });
  const clearTerminalSearch = terminalNavigation.clearSearch;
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
    openArchive: function (ctx, name, label, url, anchor, query) {
      if (isCurrent(ctx)) archiveTabs.open(ctx, name, label, url, anchor, query);
    },
    canEdit: function () { return boardRecoveryAuthorized; }
  });
  const loadLogs = archives.load;
  const workspace = window.DeckLabTerminalWorkspace.create({
    selected: function () { return !!deviceDirectory.selected; },
    searchPreview: archives.searchPreview, searchTerminal: terminalNavigation.search,
    searchAll: archives.searchAll, searchBoots: archives.search,
    resetMatch: terminalNavigation.resetMatch, clearSearch: clearTerminalSearch,
    resize: resizeTerm, syncSerialSize: terminalView.syncSerialSize,
    refreshPreview: archives.refreshPreview, redraw: terminalView.redraw,
    fontSize: function () { return terminalView.fontSize; }, fontSizes: terminalView.fontSizes,
    setFontSize: terminalView.setFontSize, recordVisible: records.visible, toggleRecord: records.toggle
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
    openAdbReceipt: function (task) { if (adbUI) adbUI.open(task); },
    openTransfer: function (ctx, task) { window.DeckLabFileTransfer?.review(ctx, task); },
    openDetails: function (ctx, id) { diagnostics.task(ctx, id); },
    openFlash: function (task) {
      const target = task.flash_targets && task.flash_targets[0];
      if (target && flashing) {
        flashing.open({ target_id: target.target_id, target_generation: target.generation || target.target_generation,
          label: '刷机任务 · ' + task.id }, task);
        return;
      }
      const selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected) flashing?.open(selected, task);
    }
  });
  const adbUI = window.DeckLabTasks.createAdb({
    byId: $, fetch: fetch,
    getView: function () { return terminalView.current; },
    boardLabel: function (ctx) { return deviceDirectory.find(ctx.key)?.label || ctx.key; },
    notice: function (message) { $('d-status').textContent = message; },
    refresh: function () { taskUI.refresh(); },
    openLogs: function () { records.open('logs'); },
    canRecover: function () { return boardRecoveryAuthorized; }
  });
  const boardTests = window.DeckLabBoardTests && window.DeckLabBoardTests.create({
    openAdbReceipt: function (task) { adbUI.open(task); },
    byId:$, fetch:fetch, copyText:copyText, getView:function () {
      const ctx = terminalView.current;
      return ctx?.serial ? {key:ctx.key, serial:ctx.serial, connectionId:ctx.connectionId,
        label:deviceDirectory.find(ctx.key)?.label} : null;
    }
  });
  const imageStore = window.DeckLabImageStore && window.DeckLabImageStore.create({byId:$,fetch:fetch,formatBytes:fmt,
    openTaskDetails: function (id) { diagnostics.task(null, id); }});
  $('b-image-store').addEventListener('click', function () { if (imageStore) imageStore.open(); });
  const imageWorkspaces = window.DeckLabImageWorkspaces && window.DeckLabImageWorkspaces.create({byId:$,fetch:fetch,copyText:copyText,formatBytes:fmt});
  const flashing = window.DeckLabFlashing && window.DeckLabFlashing.create({
    byId: $, fetch: fetch, formatBytes: fmt, copyText: copyText,
    canBind: function () { return boardRecoveryAuthorized && !!window.DeckLabControlSlots; },
    bindControl: function (context) {
      const ctx = terminalView.current;
      if (ctx && ctx.connectionId === context.connection_id) boardControl?.bind(ctx);
    },
    openImageStore: function (choose, picker) { if (imageStore) imageStore.open(choose, picker); },
    openImageWorkspace: function (artifact, choose, settings) { if (imageWorkspaces) imageWorkspaces.open(artifact, choose, settings); }
  });
  window.addEventListener('decklab-wiring-saved', function () {
    if (boardControl) boardControl.invalidate();
    if (flashing) flashing.refreshWiring();
  });
  const boardControl = window.DeckLabBoardControl && window.DeckLabBoardControl.create({
    byId: $, fetch: fetch, getView: function () { return terminalView.current; },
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
    send:function (text, ctx, slow, paste) { if (isCurrent(ctx)) send(text, ctx, slow, paste); }
  });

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
    const ctx = terminalView.current, input = $('d-in');
    if (!ctx || ctx.sid !== 'serial') return '请连接当前设备的串口';
    if (!connectionCurrent(ctx, ctx.connectionId)) return '设备连接已变化，请重新选择设备';
    if (ctx.readonly || input.disabled) return '当前串口为只读';
    if (input.value && input.value !== command) return '串口输入框已有内容，请先发送或清空';
    input.value = command;
    input.focus();
    return '已填入串口，按回车执行';
  }
  const ssh = window.DeckLabTerminalSessions.createSsh({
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
  $('b-file-transfer').addEventListener('click', function () {
    if (!deviceDirectory.selected) return;
    const selected = deviceDirectory.items.filter(function (device) { return device.key === deviceDirectory.selected; })[0];
    if (selected) window.DeckLabFileTransfer?.open(selected, deviceDirectory.items);
  });
  ([
    ['b-flash', 'b-flash-discover', 'normal'],
    ['b-device-fast-flash', 'b-fast-flash', 'fast'],
    ['b-device-ram-boot', 'b-ram-boot', 'ram']
  ] as const).forEach(function ([deviceButton, homeButton, operation]) {
    $(deviceButton).addEventListener('click', function () {
      const selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected && flashing) flashing.open(selected, null, false, operation);
    });
    $(homeButton).addEventListener('click', function () {
      if (flashing) flashing.open(null, null, true, operation);
    });
  });
  $('b-boot-compare').addEventListener('click', function () {
    if (!deviceDirectory.selected) return;
    const selected = deviceDirectory.items.filter(function (device) { return device.key === deviceDirectory.selected; })[0];
    if (selected) window.DeckLabBootCompare?.open(selected, deviceDirectory.items);
  });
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
    clearTerminalSearch: clearTerminalSearch, resetClipboard: terminalClipboard.reset,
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

  window.DeckLabDevices.bindShortcuts($, function (direction, position) {
    if (deviceDirectory.jump(direction, position)) boardNavigation.focusTerminal();
  });
  pollDevices();
  setInterval(function () {
    pollDevices();
    if (flashing) flashing.refreshUSB();
  }, 3000);
  refreshAccess();
  function checkVisibleVersion() {
    if (document.visibilityState === 'visible') refreshAccess();
  }
  setInterval(checkVisibleVersion, 20000);
  document.addEventListener('visibilitychange', checkVisibleVersion);
  archives.startRefresh();
})(window);
