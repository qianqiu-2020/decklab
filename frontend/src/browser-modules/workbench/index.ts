import {renderResources} from './resources';
import {mountExtensionChannels} from '../extension-channels';
import {packageUpdate as packageUpdateModule} from '../package-update';
import {mountSharing} from '../sharing';
import {mountDeviceAgent} from '../device-agent';
import {desktop as desktopModule} from '../desktop';
import {boardControl as boardControlModule} from '../board-control';
import {createControlSlots} from '../control-slots';
import {mountWiringEntry} from '../control-slots/entry';
import {boardActions, diagnostics as diagnosticsModule, identityAssociation, probeSettings as deviceProbeSettings} from '../diagnostics';
import {imageStore as imageStoreModule} from '../image-store';
import {createFileTransfer} from '../file-transfer';
import {imageWorkspaces as imageWorkspacesModule} from '../image-workspaces';
import {createArchives} from '../archives';
import {createBootComparison} from '../boot-compare/controller';
import {navigation, records as terminalRecords, workspace as terminalWorkspace} from '../terminal-navigation';
import {adbRecoverable} from '../tasks/recovery';
import {deviceDirectory as deviceDirectoryModule} from '../device-directory';
import {mountSerialIdentify} from '../device-directory/serial-identify';
import {mountBatchInput} from '../terminal-view/batch-input';
import {renderDeviceInfo} from '../board-links/device-info';
import {bindUsbTopology} from '../board-links/usb-topology';
import {terminalSessions as sessionModules} from '../terminal-sessions';
import {terminalViewModule} from '../terminal-view';
import {openWorkbenchSettings, updateSettingsFirewallPort} from '../settings';
import {mountTitanXSetup} from '../titanx-setup/controller';
import {createUseCaseLibraryEntry} from './board-tests';
import {createWorkbenchFlashEntry} from './flashing';
import {stationAccess} from './station-access';
import {stationIdentity} from './station-identity';
import {mountWorkbenchTasks} from './task-navigation';
import {mountWorkbenchToolbar} from './toolbar';
import {desktopOpen} from '../../../../native/mcp-gateway/internal/desktopentry/open.js';


/* Compose the workbench controllers and connect their component events. */
function startWorkbench(browser: Window) {
  'use strict';

  type Terminal = ReturnType<typeof terminalViewModule.create>;
  type View = NonNullable<Terminal['current']>;
  type Directory = ReturnType<typeof deviceDirectoryModule.create>;
  type Board = NonNullable<ReturnType<Directory['find']>>;
  type SessionList = ReturnType<typeof sessionModules.createSessionList>;
  type Sessions = ReturnType<typeof sessionModules.create>;
  type Archive = ReturnType<ReturnType<typeof sessionModules.createArchiveTabs>['make']>;
  type InputMode = ReturnType<typeof sessionModules.serialInput.createMode>;
  type TaskUI = ReturnType<typeof mountWorkbenchTasks>;
  const window = browser;
  const UI = window.DeckLabUI;
  const {formatBytes:fmt, age:ago, copyText} = UI;
  type TextInput = 'archive-position-seek' | 'archive-copy-fallback' | 'archive-filter';
  function $(id: TextInput): HTMLInputElement;
  function $(id: 'archive-alias-dialog'): HTMLDialogElement;
  function $(id: string): HTMLElement;
  function $(id: string): HTMLElement { return UI.byId(id); }
  const fetch = UI.fetch;
  const deviceMenu = boardActions.mountMenu({
    current: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    toggleInfo: () => workspace.toggleInfo(),
    identify: () => identity.identifyCurrent(),
    probeSettings: () => { void probeSettings.open(); },
    diagnostics: function (ctx) { diagnostics.device(ctx); }
  });
  const renderTaskStatus = sessionModules.mountTaskStatus($('d-status'));
  let maintenanceActor = '', fleetAllocation = '';
  function ownsInput(owner: {scope?: string; actor?: string; client_id?: string; state?: string} | null | undefined) {
    // A command lease cannot authorize raw keystrokes, even in the same page.
    if (!owner || owner.scope === 'channel') return false;
    if (owner.scope === 'board') {
      return Boolean(fleetAllocation && owner.state === 'active' && owner.actor?.startsWith('fleet/')
        && owner.actor.endsWith('/' + fleetAllocation));
    }
    return maintenanceActor ? owner.actor === maintenanceActor && !owner.client_id
      : owner.actor === 'web' && owner.client_id === browser.DeckLabUI.clientId;
  }
  const inputMode: InputMode = sessionModules.serialInput.createMode({
    isCurrent: function (ctx) { return isCurrent(ctx); }, owns: ownsInput,
    display: function (ctx) { workspace.setDisplayContext(ctx); },
    composer: function (ctx) { if (isCurrent(ctx)) terminalView.setComposerReadonly(ctx); },
    sessionControls: function (ctx) { if (isCurrent(ctx)) terminalSessions.renderControls(ctx); },
    inputControls: function (ctx) { serialInputOwner.refresh(ctx); },
    advance: function () { deviceDirectory.advanceOwnership(); },
    rememberOwner: function (ctx, owner) {
      const board = deviceDirectory.find(ctx.key);
      if (board) {
        board.input_owner = owner;
        if (!owner?.scope) board.serial_input_owner = owner;
        showResources(board);
      }
    }
  });
  let boardRecoveryAuthorized = false, desktopPreviewAuthorized = false, desktopQuickConnect = false;
  let storageAuthorized = false;
  let desktopStreamHostAllowed: boolean | undefined;
  let stationCases = false, caseManager = false, caseOwner = false;
  let fastbootSequenceAuthorized = false, adbSupported = false;
  let flashLaunchers: boolean | null = false;
  // Board maintainers recover holds on their boards; owner-only controls keep boardRecoveryAuthorized.
  let maintainerRecoveryAuthorized = false;
  const canRecoverHolds = () => boardRecoveryAuthorized || maintainerRecoveryAuthorized;
  const wiringEntry = mountWiringEntry(window, $('wiring-entry'),
    inspect => { void openWiringGuide(inspect ? 'status' : 'wiring'); }, () => { void openWiringGuide('access'); });
  let setupOpened = false, localWorkbench = false;
  const updateStation = stationIdentity(window, $('station-https-notice'));
  const extensionChannels = mountExtensionChannels(window, () => { void deviceDirectory.poll(); });
  const access = stationAccess(fetch, result => {
    void updateStation(result);
    extensionChannels.access(result.extension_channels_authorized === true);
    diagnostics.updateSupport(result.support);
    localWorkbench = (result.admin_browser_session === true || result.open_access === true) &&
      !result.maintenance_browser_session && !result.grant_actor && !result.collaborator && !result.fleet_allocation_id;
    const firewallPort = result.windows_firewall?.port;
    updateSettingsFirewallPort(firewallPort);
    sharing.updateAccess(result);
    archives.setLogShareRole(result.collaboration_enabled ? result.log_share_role : undefined, firewallPort);
    packageUpdate.observeAccess(result);
    if (typeof result.internal_image_catalog === 'boolean') {
      imageStore.setOrganizationAvailable(result.internal_image_catalog, result.prefer_internal_images === true);
    }
    const recovery = result.board_recovery_authorized === true;
    const owner = (result.case_library_owner ?? recovery) && !result.maintenance_browser_session && !result.grant_actor;
    const manager = result.case_library_admin ?? owner;
    const station = manager && !result.maintenance_browser_session && !result.grant_actor;
    if (stationCases !== station || caseManager !== manager || caseOwner !== owner ||
        maintenanceActor !== (result.maintenance_browser_session ? result.grant_actor || '' : '')) {
      if (caseManager || stationCases) boardTests.revokeStation();
      stationCases = station;
      caseManager = manager;
      caseOwner = owner;
      refreshToolbar();
    }
    maintainerRecoveryAuthorized = result.maintainer_recovery_authorized === true;
    // Only a successful access response may imply support on an older station.
    const supported = result.collector_capabilities_pending ? null :
      result.flashing_enabled === undefined || result.flashing_enabled === true;
    flashing.setEnabled(supported === true);
    // A collaborator can read existing tasks without permission to probe USB.
    const role = result.collaborator?.role;
    const canFlash = role === 'observer' || role === 'operator' ? false : supported;
    if (flashLaunchers !== canFlash) {
      flashLaunchers = canFlash;
      workspace.setFlashing(canFlash);
      deviceDirectory.setFlashing(canFlash === true);
      usbTopology.setFlashing(canFlash === true);
    }
    // A legacy station omits this flag. Wait for its first successful response.
    const canUseAdb = result.adb_enabled ?? true;
    if (adbSupported !== canUseAdb) {
      adbSupported = canUseAdb;
      renderTabs();
    }
    const canViewTopology = result.usb_topology_enabled === true;
    $('b-usb-topology').hidden = !canViewTopology;
    wiringEntry.authorize(recovery, canFlash, canViewTopology);
    serialIdentify.authorize(recovery);
    batchInput.authorize(recovery || result.collaborator?.role === 'operator' || result.collaborator?.role === 'maintainer');
    const preview = result.desktop_preview_enabled === true;
    fastbootSequenceAuthorized = recovery || result.collaborator?.role === 'maintainer';
    desktopStreamHostAllowed = result.share_host_allowed;
    desktopQuickConnect = result.desktop_quick_connect_enabled ?? recovery;
    const actor = result.maintenance_browser_session ? result.grant_actor || '' : '';
    const allocation = result.maintenance_browser_session ? result.fleet_allocation_id || '' : '';
    if (actor !== maintenanceActor || allocation !== fleetAllocation) {
      maintenanceActor = actor;
      fleetAllocation = allocation;
      const view = terminalView.current;
      if (isCurrent(view)) {
        if (view.sid === 'serial') inputMode.fromInventory(view, view.inputOwner);
        else terminalSessions.renderControls(view);
      }
    }
    const storage = result.image_storage_authorized === true && !result.maintenance_browser_session && !result.grant_actor;
    if (storage !== storageAuthorized) {
      storageAuthorized = storage;
      imageStore.refreshAccess();
    }
    if (recovery !== boardRecoveryAuthorized || preview !== desktopPreviewAuthorized) {
      boardRecoveryAuthorized = recovery;
      boardHeading.refreshAccess();
      desktopPreviewAuthorized = preview;
      boardControl.refresh(terminalView.current);
      desktop.refresh(terminalView.current);
      if (isCurrent(terminalView.current)) inputMode.render(terminalView.current);
    }
    const setup = recovery ? new URLSearchParams(window.location.search).get('setup') : '';
    if (!setupOpened && (setup === 'workstation' || setup === 'wiring')) {
      setupOpened = true;
      // Keep the local setup entry refreshable until the user closes it or
      // starts wiring. A bare HTTP home page may redirect before the probe.
      if (setup === 'wiring') {
        const entryURL = new URL(window.location.href);
        entryURL.searchParams.delete('setup');
        window.history.replaceState(window.history.state, '', entryURL);
      }
      // First run checks HTTPS, then waits for the user to switch.
      void openWiringGuide('access', setup === 'workstation');
    }
  });
  const packageUpdate = packageUpdateModule.create(access.refresh, id => diagnostics.task(null, id));
  const sessionList: SessionList = sessionModules.createSessionList({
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
  const archiveTabs = sessionModules.createArchiveTabs({
    isCurrent: function (ctx) { return isCurrent(ctx); }, find: sessionList.find,
    sessions: sessionList.sessions, open: switchSession,
    preview: function (ctx, url, anchor, fallback, query) {
      if (isCurrent(ctx)) archives.openPreview(ctx, url, anchor, fallback, query);
    },
    write: function (ctx, payload) { if (isCurrent(ctx)) terminalView.write(ctx, payload); }
  });
  // The records controller paints synchronously before the workspace buttons exist.
  let updateWorkspaceTools: (() => void) | undefined;
  const bootComparison = createBootComparison($('boot-compare-dialog') as HTMLDialogElement, window.preact, fetch);
  const records = terminalRecords.create({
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
      if (selected) bootComparison.open(selected, deviceDirectory.items);
    },
    paintTools: function () { updateWorkspaceTools?.(); }
  });
  const adbConnection = sessionModules.createAdbConnection({
    supported: () => adbSupported,
    current: function () { return terminalView.current; }, currentConnection: connectionCurrent,
    canRecover: function () { return boardRecoveryAuthorized; }, recoverable: adbRecoverable,
    run: function (ctx, recovery) { return taskUI.run('adb-connect', ctx, recovery); },
    sessions: sessionList.sessions, open: switchSession,
    refreshTabs: function () { renderTabs(); }, showStatus: showTaskStatus
  });
  function managedPort(key: string, connectionId?: string) {
    const d = deviceDirectory.find(key);
    return d?.management_mode === 'port' && d.connection_id === connectionId;
  }
  const terminalSessions: Sessions = sessionModules.create({
    current: function () { return terminalView.current; },
    managedPort,
    isCurrent: function (ctx) { return isCurrent(ctx); },
    sessions: sessionList.sessions, setSessions: sessionList.setSessions,
    owns: ownsInput,
    supportsAdb: () => adbSupported,
    open: switchSession, connectAdb: adbConnection.connect, canConnectAdb: adbConnection.canConnect,
    connectSsh: function (ctx) { ssh.connect(ctx); },
    sshSettings: function (ctx) { return ssh.settings(ctx); },
    openSshSettings: function (ctx) { ssh.open(ctx); },
    setInputMode: function (ctx) { if (isCurrent(ctx)) inputMode.render(ctx); },
    updateState: function (ctx, receipt) { if (isCurrent(ctx)) terminalView.updateState(ctx, receipt); },
    loadSessions: loadSessions, resize: function () { terminalView.resize(); }
  });
  const renderTabs = terminalSessions.renderTabs, terminalControllerName = terminalSessions.controllerName;
  const activityHistory = sessionModules.createActivity({
    current: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    connection: function (ctx) { var board = deviceDirectory.find(ctx.key); return board && board.connection_id; },
    openLive: function (entry, kind) {
      if (!sessionList.find(entry.sid)) sessionList.sessions().push(Object.assign({kind:kind}, entry));
      switchSession(entry.sid);
    },
    openArchive: function (ctx, file, label) { if (isCurrent(ctx)) archiveTabs.open(ctx, file, label); }
  });
  const deviceDirectory: Directory = deviceDirectoryModule.create({
    byId: $, fetch: fetch, age: ago, devicesChanged(boards, serverTime, warnings, channelsEnabled) {
      extensionChannels.devices(boards, channelsEnabled);
      if (deviceDirectory.degraded()) flashing.invalidateUSB();
      else access.devicesReady();
      controlSlots.setDegraded(deviceDirectory.degraded());
      wiringEntry.devices(boards, deviceDirectory.degraded(), serverTime, warnings);
      terminalView.wiringAvailable(!deviceDirectory.degraded());
      serialIdentify.refresh();
      batchInput.refresh();
      ssh.check();
    },
    devicesUnavailable() {
      extensionChannels.devices([]);
      showResources(null);
      wiringEntry.unavailable();
      terminalView.wiringAvailable(false);
    },
    getView: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    open: select, followArchive: function (view, board) {
      const previous = isCurrent(view) ? view : null;
      identity.followArchive(view, board);
      ssh.followArchive(previous, board, terminalView.current);
    },
    renderInfo: function (info, board) { identity.check(); probeSettings.check(); renderInfo(info, board); },
    loadSessions: loadSessions, loadActivity: loadActivity,
    updateInputOwner(view, owner, transition) {
      if (!isCurrent(view)) return;
      if (transition && view.kind !== 'log') {
        if (view.sid === 'serial') view.inputOwnerRevision = (view.inputOwnerRevision ?? 0) + 1;
        terminalClipboard.reset();
        if (!view.registryDegraded) terminalView.start(view);
      }
      inputMode.fromInventory(view, owner);
    },
    updateBoardHeading(view, board) {
      const degraded = deviceDirectory.degraded();
      showResources(board);
      const replacement = boardHeading.updateBoard(view, board, degraded);
      if (!degraded && replacement?.restored && isCurrent(view)) terminalView.retireSerial(view);
    },
    showUsage: function (key) {
      select(key); records.open('usage');
    }, updateUsageHistory: updateUsageHistory
  });
  const pollDevices = deviceDirectory.poll, adoptKey = deviceDirectory.adopt;
  const terminalView: Terminal = terminalViewModule.create({
    byId: $, fetch: fetch, ownsInput: ownsInput, setInputMode: inputMode.render, displayControls: true,
    keyboardEnabled: function () { return serialInputOwner.keyboardEnabled(); },
    onControlChange: function () { renderTabs(); },
    board: key => deviceDirectory.find(key) ?? {registry_degraded:true},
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
    showTaskStatus,
    updatePortLabel: function (ctx, label) { boardHeading.updatePort(ctx, label); },
    copyText: copyText, copySel: function (ctx) { terminalClipboard.copySelection(ctx); },
    updateInputOwner: inputMode.fromStream
  });
  const usbTopology = bindUsbTopology($, fetch, select);
  const isCurrent = terminalView.isCurrent;
  const serialInputOwner = sessionModules.serialInput.create({
    current: function () { return terminalView.current; }, isCurrent: isCurrent,
    canRecover: canRecoverHolds,
    controllerName: terminalControllerName, owns: ownsInput, advance: deviceDirectory.advanceOwnership,
    update: function (view, owner) { if (isCurrent(view)) inputMode.fromReceipt(view, owner); }
  });
  function createView(key: string, sid: string): View { return boardNavigation.createView(key, sid); }
  const resizeTerm = terminalView.resize;
  const startStream = terminalView.start, send = terminalView.send;
  const terminalNavigation = navigation.create({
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
  const selectedBoard = () => deviceDirectory.find(deviceDirectory.selected) || null;
  const sharing = mountSharing($('agent-share-dialog') as HTMLDialogElement, selectedBoard);
  async function observeSession(sid: string, connectionId: string) {
    if (await sessionList.openObserved(sid, connectionId)) desktop.showTerminal();
    else if (terminalView.current?.connectionId === connectionId) showTaskStatus(terminalView.current, '原终端当前不可用。');
  }
  const deviceAgent = browser.document.getElementById('device-agent')
    ? mountDeviceAgent(browser, selectedBoard, observeSession) : undefined;
  const archives = createArchives({
    byId: $, formatBytes: fmt, fetch: fetch, isCurrent: isCurrent,
    shareOrigin: sharing.origin,
    getView: function () { return terminalView.current; },
    logsVisible: function () { return records.visible('logs'); },
    openLogs: function () { records.open('logs'); },
    setSearchDraft: function (query) { terminalSearch.setDraft(query); },
    openArchive: function (ctx, name, label, url, anchor, query) {
      if (isCurrent(ctx)) archiveTabs.open(ctx, name, label, url, anchor, query);
    },
    canEdit: function () { return boardRecoveryAuthorized || !!maintenanceActor; }
  });
  const loadLogs = archives.load;
  const terminalSearch = terminalWorkspace.mountSearch({
    selected: function () { return !!deviceDirectory.selected; },
    searchPreview: archives.searchPreview, searchTerminal: terminalNavigation.search,
    searchAll: archives.searchAll, searchBoots: archives.search,
    resetMatch: terminalNavigation.resetMatch,
    focusTerminal: function () { terminalView.current?.term.focus(); }
  });
  const fileTransfer = createFileTransfer(window, {fetch, formatBytes:fmt,
    dialog:$('file-transfer-dialog') as HTMLDialogElement, reviewDialog:$('ft-review-dialog') as HTMLDialogElement});
  const workspace = terminalWorkspace.create({
    resize: resizeTerm, onInfoExpanded: deviceMenu.setInfoExpanded, syncSerialSize: terminalView.syncSerialSize,
    refreshPreview: archives.refreshPreview, redraw: terminalView.redraw,
    fontSize: function () { return terminalView.fontSize; }, fontSizes: terminalView.fontSizes,
    setFontSize: terminalView.setFontSize, recordVisible: records.visible, toggleRecord: records.toggle,
    openTransfer: function () {
      const selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected) fileTransfer.open(selected, deviceDirectory.items);
    },
    openFlash: function (flow, discover) {
      if (!flashLaunchers) return;
      const selected = discover ? null : deviceDirectory.find(deviceDirectory.selected);
      if (discover || selected) flashing.open(selectedBoardStillCurrent(selected), selected, null, discover, flow);
    }
  });
  updateWorkspaceTools = workspace.updateTools;
  const diagnostics = diagnosticsModule.create({
    byId:$, fetch:fetch, getBoard:deviceDirectory.find, isCurrent:isCurrent, formatBytes:fmt, copyText:copyText,
    controllerName:terminalControllerName,
    canRecover: kind => kind === 'image-prepare' ? boardRecoveryAuthorized : canRecoverHolds(),
    imageRecovered: () => imageStore.refreshLibrary()
  });
  $('b-system-diagnostics').addEventListener('click', diagnostics.system);
  const taskUI: TaskUI = mountWorkbenchTasks({
    byId:$, fetch, age:ago, current:() => terminalView.current,
    managedPort,
    visible:() => records.visible('tasks'), notice:UI.showTerminalStatus,
    boardLabel:ctx => deviceDirectory.find(ctx.key)?.label || ctx.key,
    selectedFlashBoard:() => {
      const board = selectedBoard();
      return board ? {board, current:selectedBoardStillCurrent(board)} : null;
    },
    openFlash:(...args) => flashing.open(...args), observeSession,
    retryADB:task => adbConnection.recover(terminalView.current, task),
    retrySSH:user => { void ssh.open(terminalView.current, user); },
    openBoardTest:task => { void boardTests.open(task); }, openTransfer:fileTransfer.review,
    openDetails:(ctx, id) => diagnostics.task(ctx, id), openLogs:() => { records.open('logs'); },
    canRecover:canRecoverHolds,
  });
  const serialIdentify = mountSerialIdentify({
    button:$('b-serial-identify'), dialog:$('serial-identify-dialog') as HTMLDialogElement,
    directory:deviceDirectory, fetch, details:id => diagnostics.task(null, id),
    finished:() => { taskUI.refresh(); void pollDevices(); },
  });
  const batchInput = mountBatchInput({
    directory:deviceDirectory, fetch, ownsInput, terminal:terminalView,
    dialog:$('batch-input-dialog') as HTMLDialogElement, directoryButton:$('b-batch-input'), terminalButton:$('b-terminal-batch'),
  });
  const titanxDialog = browser.document.getElementById('titanx-setup') as HTMLDialogElement | null;
  const titanx = titanxDialog ? mountTitanXSetup(titanxDialog, browser) : undefined;
  const boardTests = createUseCaseLibraryEntry({
    scopedMaintenance: () => !!maintenanceActor,
    canManageCases: () => caseManager,
    canConfigureStation: () => caseOwner,
    getBoards: () => stationCases ? deviceDirectory.degraded() ? [] : deviceDirectory.items : undefined,
    openTitanX: titanx?.open,
    openImageStore: (choose, picker) => imageStore.open(choose, picker),
    replayAgent: deviceAgent,
    openCommandReceipt: taskUI.openCommandReceipt,
    openFlashReceipt: taskUI.openFlash,
    byId:$, fetch:fetch, copyText:copyText, getView:function () {
      const ctx = terminalView.current;
      if (!ctx?.serial || !ctx.connectionId) return null;
      const board = deviceDirectory.find(ctx.key);
      if (!board || board.serial !== ctx.serial || board.connection_id !== ctx.connectionId ||
          'management_mode' in board && board.management_mode === 'port') return null;
      return {key:ctx.key, serial:ctx.serial, connectionId:ctx.connectionId, label:board.label};
    }
  }, message => {
    const current = UI.showTerminalStatus(message);
    return () => { if (current()) UI.showTerminalStatus(''); };
  });
  const imageStore = imageStoreModule.create({byId:$,fetch:fetch,formatBytes:fmt,
    canManageStorage:() => storageAuthorized,
    openTaskDetails: function (id) { diagnostics.task(null, id); }});
  const imageWorkspaces = imageWorkspacesModule.create({byId:$,fetch:fetch,copyText:copyText,formatBytes:fmt,
    canBrowseHost: () => !maintenanceActor,
    uploadFromBrowser:() => {
      if (($('flash-dialog') as HTMLDialogElement).open) $('fl-local').click();
    }});
  function selectedBoardStillCurrent(board: Board | null | undefined) {
    if (!board) return () => true;
    const {key, serial, connection_id} = board;
    return () => {
      const current = deviceDirectory.find(deviceDirectory.selected);
      return current?.key === key && current.serial === serial && current.connection_id === connection_id;
    };
  }
  const flashing = createWorkbenchFlashEntry({
    degraded:deviceDirectory.degraded,
    openPendingPorts(hint) {
      boardNavigation.showDirectory();
      deviceDirectory.showPending();
      UI.showTerminalStatus(hint, $('share-status'));
    },
    openWiring(binding) { void controlSlots.open(binding, null, id => diagnostics.task(null, id)); },
    byId: $, fetch: fetch, formatBytes: fmt, copyText: copyText,
    isOwner: function () { return boardRecoveryAuthorized; },
    canRecoverHolds: canRecoverHolds,
    maintenanceActor: () => maintenanceActor,
    canManageFastbootSequences: () => fastbootSequenceAuthorized,
    bindControl: function (context) {
      const ctx = terminalView.current;
      if (ctx && ctx.connectionId === context.connection_id) boardControl.bind(ctx);
    },
    openImageStore: imageStore.open,
    storage:() => storageAuthorized ? imageStore.openStorage : undefined,
    openImageWorkspace: imageWorkspaces.open
  }, message => {
    const host = $(deviceDirectory.selected ? 'd-status' : 'share-status');
    const current = UI.showTerminalStatus(message, host);
    return () => { if (current()) UI.showTerminalStatus('', host); };
  });
  const controlSlots = createControlSlots(window, () => {
    boardControl.invalidate();
    if (!deviceDirectory.degraded()) flashing.refreshWiring();
    wiringEntry.reload();
  }, serialIdentify, wiringEntry.watch, {
    watch:wiringEntry.watchFirst, current:wiringEntry.current, open:key => select(key), retry:() => void pollDevices(),
    openUSB:view => {
      if (view === 'topology') usbTopology.open();
      else if (view === 'flashing') flashing.open(selectedBoardStillCurrent(null), null, null, 'usb', 'normal');
    }
  });
  const boardControl = boardControlModule.create({
    byId: $, fetch: fetch, getView: function () { return terminalView.current; },
    portName: function (key) { return deviceDirectory.find(key)?.dev; },
    managedPort,
    canBind: function () { return boardRecoveryAuthorized; },
    openSlots: controlSlots.open,
    notice: function (message, ctx, taskId) { showTaskStatus(ctx, message, taskId); },
    openTaskDetails: function (ctx, id) { diagnostics.task(ctx, id); },
    onTask: function () { taskUI.refresh(); }
  });
  const desktop = desktopModule.create({byId:$,fetch:fetch,
    isOwner:function () { return boardRecoveryAuthorized; },
    canQuickConnect:function () { return desktopQuickConnect; },
    streamHostAllowed:() => desktopStreamHostAllowed,
    maintenanceActor:function () { return maintenanceActor; },
    canPreview:function () { return desktopPreviewAuthorized; },
    clientId:UI.clientId,copyText:copyText,stageSerialCommand:stageSerialCommand,
    showSerial:selectSetupSerial,
    showSSH:function () { selectSetupSerial(); void ssh.open(terminalView.current); },
    prepareSetup:function () { ssh.close(); selectSetupSerial(); },
    getView:function () { return terminalView.current; }});
  const terminalClipboard = terminalViewModule.mountClipboard({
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
    return board?.alive === true && !board.registry_degraded && board.connection_id === connectionId;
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
  const ssh = sessionModules.ssh.create({
    board: deviceDirectory.find, currentConnection: connectionCurrent,
    currentView: function () { return terminalView.current; },
    selectTerminalSerial: function () {
      desktop.showTerminal();
      selectSetupSerial();
      return terminalView.current;
    },
    stageSerialCommand: stageSerialCommand, copyText: copyText,
    run: function (ctx, credentials) { return taskUI.run('ssh-connect', ctx, credentials); },
    manageKey: (ctx, request) => taskUI.run('ssh-enable', ctx, request),
    showTasks: (ctx, id) => { if (id) diagnostics.task(ctx, id); else records.open('tasks'); },
    refreshTabs: renderTabs, showFailure: showTaskStatus, adopt: adoptKey,
    sessions: sessionList.sessions, open: switchSession, poll: pollDevices
  });

  function loadActivity() { return activityHistory.load(); }
  function updateUsageHistory(board?: Board) {
    if (!records.visible('usage')) return;
    deviceDirectory.renderUsageHistory(board);
  }
  /* ---------- 动作 ---------- */
  const boardHeading = boardActions.bind({
    openBlockingTask: id => diagnostics.task(null, id),
    current: function () { return terminalView.current; }, isCurrent: isCurrent,
    managePorts: () => boardRecoveryAuthorized, renamePort: deviceDirectory.renamePort,
    identify: () => identity.identifyCurrent(), replacement:deviceDirectory.replacement,
    setPortMode:deviceMenu.setPortMode,
    board: deviceDirectory.find, adopt: adoptKey, select: select, refreshDevices: pollDevices
  });

  /* ---------- 识别设备 / 一键开 SSH ---------- */
  const probeSettings = deviceProbeSettings.create({
    current: function () { return terminalView.current; },
    currentConnection: connectionCurrent,
    identify: loginOS => identity.identifyCurrent(loginOS),
    portLabel: function (key) {
      const board = deviceDirectory.find(key);
      return board?.dev || board?.by_path || key;
    },
    refreshDevices: pollDevices
  });
  function showResources(board?: Board | null) {
    renderResources($('transport-status'), board, terminalView.current, terminalControllerName, () => records.open('tasks'),
      extensionChannels.visible() ? extensionChannels.openBoard : undefined);
  }
  function renderInfo(info: Board['info'] | undefined, board?: Board) {
    boardControl.refresh(terminalView.current);
    desktop.refresh(terminalView.current);
    const box = $('d-info');
    const selected = board || (terminalView.current && deviceDirectory.find(terminalView.current.key));
    showResources(selected);
    const visible = renderDeviceInfo(box, info, selected?.links, deviceDirectory.describeWiring(selected));
    deviceMenu.setDegraded(!selected || deviceDirectory.degraded());
    deviceMenu.setInfoAvailable(visible);
  }
  const identity = identityAssociation.create({
    current: function () { return terminalView.current; },
    currentConnection: connectionCurrent, board: deviceDirectory.find,
    run: (view, proof, loginOS, progress) => taskUI.run('identify', view, proof ? {association:proof} : {login_os:loginOS}, progress),
    adopt: adoptKey, showInfo: renderInfo, refreshDevices: pollDevices,
    openBlockingTask: id => diagnostics.task(null, id)
  });
  const boardNavigation = terminalWorkspace.createLifecycle<Board, View, Archive>({
    directory: deviceDirectory, terminal: terminalView, workspace: workspace,
    sessions: sessionList, archives: archives, boardHeading,
    closeDiagnostics: diagnostics.selectionChanged,
    closeBoardControls: function () { boardControl.close(); desktop.close(); },
    closeDialogs: function () { identity.close(); probeSettings.close(); ssh.close(); extensionChannels.leaveBoard(); },
    clearTerminalSearch: terminalSearch.clear, resetSlowPaste: serialInputOwner.resetSlowPaste,
    resetInputTools: function () { serialInputOwner.closeOptions(); terminalClipboard.reset(); },
    makeArchive: archiveTabs.make, readArchive: archiveTabs.read,
    refreshRecords: function () {
      activityHistory.reset();
      terminalNavigation.renderFrequent('');
      taskUI.refresh();
      const view = terminalView.current;
      const loadHistory = () => {
        if (!isCurrent(view)) return;
        loadActivity();
        loadLogs();
        commandLists.frequent();
        if (records.visible('inputs')) commandLists.history(0);
      };
      // EventSource connects asynchronously. Yield on board selection so
      // history requests don't take every HTTP/1 connection ahead of it.
      if (view?.kind !== 'log' && typeof EventSource === 'function') window.setTimeout(loadHistory, 0);
      else loadHistory();
    },
    renderInfo: function (board) { renderInfo(board?.info, board); },
    renderTabs: renderTabs, updateUsage: updateUsageHistory,
    notifyShare: sharing.selectionChanged,
    notifyAgent: function () { deviceAgent?.selectionChanged(); }
  });

  // Older browser clients can still invoke the replay API directly.
  Object.assign(browser, {DeckLabDeviceAgent: deviceAgent});

  const openShortcuts = deviceDirectoryModule.bindShortcuts($, function (direction, position) {
    if (deviceDirectory.jump(direction, position)) boardNavigation.focusTerminal();
  });
  const openWiringGuide = (step?: 'access' | 'wiring' | 'status', firstSetup = false) =>
    controlSlots.openGuide(id => diagnostics.task(null, id), step, firstSetup);
  const openWiring = () => controlSlots.open(null, null, id => diagnostics.task(null, id));
  const openSettings = () => openWorkbenchSettings({refreshAccess:access.refresh, openWiring, openWiringGuide: () => openWiringGuide(),
    openTitanX: caseOwner ? titanx?.open : undefined,
    openChannels: extensionChannels.visible() ? extensionChannels.openStation : undefined,
    showActivation: diagnostics.activation});
  const refreshToolbar = mountWorkbenchToolbar({
    openImages: () => imageStore.open(),
    stationCases: () => stationCases,
    openCases: () => { void boardTests.openStation(); },
    openShortcuts,
    openSettings
  });
  if (window.location.search && new URLSearchParams(window.location.search).get('manage') === '1') {
    const entryURL = new URL(window.location.href);
    entryURL.searchParams.delete('manage');
    window.history.replaceState(window.history.state, '', entryURL);
    void openSettings();
  }
  pollDevices();
  setInterval(function () {
    pollDevices(true);
    if (!deviceDirectory.degraded()) flashing.refreshUSB();
  }, 3000);
  access.start();
  archives.startRefresh();
  return () => localWorkbench;
}

desktopOpen('workbench', () => startWorkbench(window));
