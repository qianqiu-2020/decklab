(function () {
  'use strict';
  var UI = window.DeckLabUI, $ = UI.byId, fmt = UI.formatBytes, ago = UI.age, copyText = UI.copyText;
  var fetch = UI.fetch;
  function ownsInput(owner) { return owner && owner.scope !== 'board' && owner.actor === 'web' && owner.client_id === UI.clientId; }
  var boardRecoveryAuthorized = false, desktopPreviewAuthorized = false;
  var updateCheckPending = false, updateInstallPending = false, localUpdateVersion = '', installingUpdateVersion = '';
  var linuxUpdate = false;
  function checkUpdate() {
    if (updateCheckPending || updateInstallPending || installingUpdateVersion) return;
    updateCheckPending = true;
    localUpdateVersion = '';
    var check = $('update-check'), status = $('update-status'), install = $('update-install');
    var notes = $('update-notes'), notesBody = $('update-notes-body');
    check.disabled = true;
    install.hidden = notes.hidden = true;
    $('update-install-status').hidden = true;
    notesBody.textContent = '';
    status.textContent = '正在检查更新…';
    fetch('/api/update-check', { cache: 'no-store' }).then(async function (response) {
      var update = await response.json();
      if (!response.ok) throw new Error(update.error || '检查更新失败');
      var translate = window.DeckLabI18n ? window.DeckLabI18n.translate : function (text) { return text; };
      var format = /^[0-9]{1,6}(?:\.[0-9]{1,6}){2}$/;
      if (!format.test(update.latest) || !format.test(update.current)) throw new Error('检查更新失败');
      var secureURL = /^https:\/\/[^\s]+$/;
      if (typeof update.notes === 'string' && update.notes.trim()) {
        var markdown = window.markdownit?.({html:false, linkify:false}).disable(['link', 'autolink', 'image']);
        if (markdown) notesBody.innerHTML = markdown.render(update.notes);
        else notesBody.textContent = update.notes;
        notes.hidden = false;
      }
      var release = update.channel === 'nexus' ? 'Nexus 内部版' : 'GitHub 正式版';
      status.textContent = translate('当前版本') + ' v' + update.current + ' · ' + translate(release) + ' v' + update.latest;
      if (!update.available) {
        status.textContent += ' · ' + translate('暂无更新');
        return;
      }
      var windows = update.platform === 'windows';
      if (!update.package || typeof update.package.url !== 'string' || !secureURL.test(update.package.url)
          || !['windows', 'linux'].includes(update.platform)) {
        status.textContent += ' · ' + translate('当前平台暂无可校验的安装包');
        return;
      }
      $('update-download').href = update.package.url;
      var oneClick = update.local_install === true;
      $('update-open-installer').hidden = !oneClick;
      $('update-command-row').hidden = $('update-copy').hidden = windows || oneClick;
      $('update-command').textContent = windows ? '' : 'sudo decklab-update ' + update.latest;
      if (oneClick) {
        localUpdateVersion = update.latest;
        $('update-instructions').textContent = '下载安装后，DeckLab 会自动重新启动。';
      } else if (windows) {
        $('update-instructions').textContent = '在运行 DeckLab 的 Windows 控制机下载，从浏览器的下载列表打开安装包。';
      } else {
        $('update-instructions').textContent = '在控制机终端运行下方命令，校验安装包后会升级现有 Debian 包。';
      }
      install.hidden = false;
    }).catch(function (error) { status.textContent = error.message; }).finally(function () {
      updateCheckPending = false;
      check.disabled = false;
    });
  }
  $('decklab-version').addEventListener('click', function () {
    $('update-dialog').showModal();
    checkUpdate();
  });
  $('update-check').addEventListener('click', checkUpdate);
  $('update-open-installer').addEventListener('click', async function () {
    if (!localUpdateVersion || updateCheckPending || updateInstallPending || installingUpdateVersion) return;
    updateInstallPending = true;
    var open = $('update-open-installer'), check = $('update-check'), status = $('update-install-status');
    open.disabled = check.disabled = true;
    status.hidden = false;
    status.textContent = '正在下载并校验安装包…';
    try {
      var response = await window.fetch('/api/update-install', {method:'POST', headers:{'Content-Type':'application/json'},
        body:JSON.stringify({version:localUpdateVersion})});
      var result = await response.json();
      if (!response.ok || !['installer-opened', 'install-started'].includes(result.state)) throw new Error(result.error || '启动更新失败');
      installingUpdateVersion = localUpdateVersion;
      linuxUpdate = result.state === 'install-started';
      if (!linuxUpdate) status.textContent = '正在安装更新，DeckLab 将自动重新启动。';
    } catch (error) {
      status.textContent = error.message;
    } finally {
      updateInstallPending = false;
      open.disabled = check.disabled = Boolean(installingUpdateVersion);
    }
  });
  $('update-close').addEventListener('click', function () { $('update-dialog').close(); });
  $('update-copy').addEventListener('click', function () { copyText($('update-command').textContent); });
  var pageVersion = '', accessLoaded = false, accessPending = false;
  var refreshNotice = $('web-refresh-notice'), refreshVersion = $('web-refresh-version');
  $('web-refresh-page').addEventListener('click', function () { window.location.reload(); });
  async function refreshAccess() {
    if (accessPending) return;
    accessPending = true;
    var controller = new AbortController();
    var timeout = setTimeout(function () { controller.abort(); }, 8000);
    try {
      var response = await fetch('/api/access', {cache: 'no-store', signal: controller.signal});
      if (!response.ok) return;
      var access = await response.json();
      var version = access.package_version || access.version;
      if (typeof version === 'string' && /^[0-9][A-Za-z0-9.+~_-]{0,79}$/.test(version)) {
        if (!pageVersion) {
          pageVersion = version;
          $('decklab-version').textContent = 'v' + pageVersion;
          $('decklab-version').dataset.i18nIgnore = '';
        }
        var changed = version !== pageVersion;
        if (changed && refreshVersion.textContent !== 'v' + version) refreshVersion.textContent = 'v' + version;
        refreshNotice.hidden = !changed;
      }
      if (installingUpdateVersion) {
        var receipt = access.update_install_status;
        var failed = access.update_install_failure?.version === installingUpdateVersion;
        var updated = linuxUpdate ?
          access.version === installingUpdateVersion && receipt?.version === installingUpdateVersion && receipt.state === 'installed' :
          version === installingUpdateVersion;
        if (updated || failed) {
          $('update-install-status').textContent = updated ? '更新已安装。' :
            (access.update_install_failure.error || '更新未完成，可以重试或下载安装包。');
          installingUpdateVersion = '';
          $('update-open-installer').disabled = $('update-check').disabled = false;
          $('update-open-installer').hidden = updated;
        } else if (linuxUpdate && receipt?.version === installingUpdateVersion && receipt.state === 'installing') {
          $('update-install-status').textContent = '正在安装更新，DeckLab 将自动重新启动。';
        }
      }
      if (accessLoaded) return;
      accessLoaded = true;
      boardRecoveryAuthorized = access.board_recovery_authorized === true;
      desktopPreviewAuthorized = access.desktop_preview_enabled === true;
      $('b-usb-topology').hidden = access.usb_topology_enabled !== true;
      if (boardControl) boardControl.refresh(terminalView.current);
      if (desktop) desktop.refresh(terminalView.current);
      if (isCurrent(terminalView.current)) setInputMode(terminalView.current);
    } catch (_) {
      // A temporary disconnect during an upgrade should leave the current view intact.
    } finally {
      clearTimeout(timeout);
      accessPending = false;
    }
  }
  var curSid = 'serial';              // serial、sshN 或本地只读 log:* 标签
  var sessions = [{ sid: 'serial', kind: 'serial' }];
  var sessionPage = 0, eventPage = 0;
  var recordsTab = 'logs';
  var historyTabs = ['logs', 'sessions', 'events'];
  var toolPanels = {inputs: '输入导航', commands: '常用命令', tasks: '后台任务', usage: '性能历史'};
  var panelTriggers = {history: 'b-records', inputs: 'b-command-nav', commands: 'b-commands', tasks: 'b-tasks', usage: 'b-usage'};
  var ACTIVITY_PAGE_SIZE = 10;
  var takenOver = {};
  var deviceDirectory = window.DeckLabDevices.create({
    byId: $, fetch: fetch, age: ago,
    getView: function () { return terminalView.current; },
    isCurrent: function (ctx) { return isCurrent(ctx); },
    open: select, renderInfo: function (info, board) { checkIdentityAssociation(); checkProbeSettings(); checkSshCredentials(); renderInfo(info, board); },
    loadSessions: loadSessions, loadActivity: loadActivity,
    updateInputOwner: updateInputOwner, showUsage: function (key) {
      select(key); recordsTab = 'usage'; setRecordsOpen(true);
    }, updateUsageHistory: updateUsageHistory
  });
  var pollDevices = deviceDirectory.poll, markSelected = deviceDirectory.markSelected, adoptKey = deviceDirectory.adopt;
  var terminalView = window.DeckLabTerminalView.create({
    byId: $, fetch: fetch, ownsInput: ownsInput, setInputMode: setInputMode,
    onControlChange: function () { renderTabs(); },
    board: function (key) { return deviceDirectory.items.find(function (board) { return board.key === key; }); },
    session: function (sid) { return sessions.find(function (session) { return session.sid === sid; }); },
    takenOver: function (sid) { return !!takenOver[sid]; },
    onSelect: function (key, sid) {
      if (diagnostics) diagnostics.selectionChanged();
      closeIdentityAssociation(); closeProbeSettings(); closeSshCredentials(); deviceDirectory.selectionChanged(key); curSid = sid;
      if (window.DeckLabDeviceAgent) window.DeckLabDeviceAgent.selectionChanged();
    },
    clearTerminalSearch: function (focus) { clearTerminalSearch(focus); },
    clearCommandDecorations: function (ctx) { clearCommandDecorations(ctx); },
    renderCommandNav: function (ctx) { renderCommandNav(ctx); },
    scheduleCommandNav: function (ctx) { scheduleCommandNav(ctx); },
    searchTerminal: searchTerminal, loadCommands: loadCommands,
    copyText: copyText, copySel: copySel,
    updateInputOwner: function (ctx, owner) {
      if (ctx.ownerPending) return;
      deviceDirectory.advanceOwnership();
      updateInputOwner(ctx, owner);
      var board = deviceDirectory.find(ctx.key);
      if (board) board.input_owner = owner;
    }
  });
  window.DeckLabDevices.bindUsbTopology($, fetch, select);
  var isCurrent = terminalView.isCurrent;
  function createView(key, sid) { archives.closePreview(); return terminalView.create(key, sid); }
  function disposeView() { archives.closePreview(); terminalView.dispose(); }
  var resizeTerm = terminalView.resize, redrawTerminal = terminalView.redraw;
  var writeTerminalPayload = terminalView.write, startStream = terminalView.start, send = terminalView.send;
  var terminalNavigation = window.DeckLabTerminalNavigation.create({
    byId: $, isCurrent: isCurrent,
    getView: function () { return terminalView.current; },
    navigationVisible: function () { return recordsTab === 'inputs' && !$('d-records').hidden; }
  });
  var clearTerminalSearch = terminalNavigation.clearSearch;
  var clearCommandDecorations = terminalNavigation.clearDecorations;
  var renderCommandNav = terminalNavigation.renderNavigation;
  var scheduleCommandNav = terminalNavigation.scheduleNavigation;
  var jumpToCommand = terminalNavigation.jump;
  var archives = window.DeckLabArchives.create({
    byId: $, formatBytes: fmt, fetch: fetch, isCurrent: isCurrent,
    getView: function () { return terminalView.current; },
    logsVisible: function () { return !$('d-records').hidden && recordsTab === 'logs'; },
    openLogs: function () { recordsTab = 'logs'; setRecordsOpen(true); },
    openArchive: openArchivedLog,
    canEdit: function () { return boardRecoveryAuthorized; }
  });
  var loadLogs = archives.load, searchBootLogs = archives.search, clearBootSearch = archives.clearSearch;
  var diagnostics = window.DeckLabDiagnostics.create({
    byId:$, fetch:fetch, getBoard:deviceDirectory.find, isCurrent:isCurrent, formatBytes:fmt, copyText:copyText,
    controllerName:terminalControllerName
  });
  $('b-system-diagnostics').addEventListener('click', diagnostics.system);
  window.DeckLabSettings?.setActivationDetails(diagnostics.activation);
  $('b-device-diagnostics').addEventListener('click', function () { diagnostics.device(terminalView.current); });
  var taskUI = window.DeckLabTasks.create({
    byId: $, fetch: fetch, age: ago,
    getView: function () { return terminalView.current; },
    visible: function () { return !$('d-records').hidden && recordsTab === 'tasks'; },
    openSession: function (task) {
      var result = task.result;
      if (!sessions.some(function (session) { return session.sid === result.sid; })) {
        sessions.push({ sid: result.sid, kind: task.kind === 'adb-connect' ? 'adb' : 'ssh', ip: result.ip, actor: task.actor });
      }
      switchSession(result.sid);
    },
    retryADB: function (task) { recoverAdb(terminalView.current, task); },
    retrySSH: function (task) {
      openSshCredentials(terminalView.current, task.result.ssh_user);
    },
    openBoardTest: function (task) { if (boardTests) boardTests.open(task); },
    openAdbReceipt: function (task) { if (adbUI) adbUI.open(task); },
    openDetails: function (ctx, id) { diagnostics.task(ctx, id); },
    openFlash: function (task) {
      var target = task.flash_targets && task.flash_targets[0];
      if (target && flashing) {
        flashing.open({ target_id: target.target_id, target_generation: target.generation || target.target_generation,
          label: '刷机任务 · ' + task.id }, task);
        return;
      }
      var selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected) flashing.open(selected, task);
    }
  });
  var adbUI = window.DeckLabTasks.createAdb({
    byId: $, fetch: fetch,
    getView: function () { return terminalView.current; },
    boardLabel: function (ctx) { return deviceDirectory.find(ctx.key)?.label || ctx.key; },
    notice: function (message) { $('d-status').textContent = message; },
    refresh: function () { taskUI.refresh(); },
    openLogs: function () { recordsTab = 'logs'; setRecordsOpen(true); },
    canRecover: function () { return boardRecoveryAuthorized; }
  });
  var boardTests = window.DeckLabBoardTests && window.DeckLabBoardTests.create({
    openAdbReceipt: function (task) { adbUI.open(task); },
    byId:$, fetch:fetch, copyText:copyText, getView:function () {
      var ctx = terminalView.current;
      return ctx && {key:ctx.key, serial:ctx.serial, connectionId:ctx.connectionId, label:deviceDirectory.find(ctx.key)?.label};
    }
  });
  var imageStore = window.DeckLabImageStore && window.DeckLabImageStore.create({byId:$,fetch:fetch,formatBytes:fmt,
    openTaskDetails: function (id) { diagnostics.task(null, id); }});
  $('b-image-store').addEventListener('click', function () { if (imageStore) imageStore.open(); });
  var imageWorkspaces = window.DeckLabImageWorkspaces && window.DeckLabImageWorkspaces.create({byId:$,fetch:fetch,copyText:copyText,formatBytes:fmt});
  var flashing = window.DeckLabFlashing && window.DeckLabFlashing.create({
    byId: $, fetch: fetch, formatBytes: fmt, copyText: copyText,
    canBind: function () { return boardRecoveryAuthorized && !!window.DeckLabControlSlots; },
    bindControl: function (context) {
      var ctx = terminalView.current;
      if (ctx && ctx.connectionId === context.connection_id) boardControl.bind(ctx);
    },
    openImageStore: function (choose, picker) { if (imageStore) imageStore.open(choose, picker); },
    openImageWorkspace: function (artifact, choose, settings) { if (imageWorkspaces) imageWorkspaces.open(artifact, choose, settings); }
  });
  window.addEventListener('decklab-wiring-saved', function () {
    if (boardControl) boardControl.invalidate();
    if (flashing) flashing.refreshWiring();
  });
  var boardControl = window.DeckLabBoardControl && window.DeckLabBoardControl.create({
    byId: $, fetch: fetch, getView: function () { return terminalView.current; },
    canBind: function () { return boardRecoveryAuthorized; },
    notice: function (message, ctx, taskId) { showTaskStatus(ctx, message, taskId); },
    openTaskDetails: function (ctx, id) { diagnostics.task(ctx, id); },
    onTask: function () { taskUI.refresh(); }
  });
  var desktop = window.DeckLabDesktop && window.DeckLabDesktop.create({byId:$,fetch:fetch,
    isOwner:function () { return boardRecoveryAuthorized; },
    canPreview:function () { return desktopPreviewAuthorized; },
    clientId:UI.clientId,copyText:copyText,stageSerialCommand:stageSerialCommand,
    prepareSetup:function () { closeSshCredentials(); selectSetupSerial(); },getView:function () { return terminalView.current; }});
  window.DeckLabShareSelection = function () {
    return deviceDirectory.items.filter(function (device) { return device.key === deviceDirectory.selected; })[0] || null;
  };

  function ownsTerminalControl(controller) {
    return controller?.actor === 'web' && controller.client_id === UI.clientId;
  }

  function terminalControllerName(controller) {
    var translate = window.DeckLabI18n?.translate || (text => text);
    if (!controller) return translate('空闲');
    var actor = controller.actor || '';
    if (actor === 'web') return translate(ownsTerminalControl(controller) ? '当前页面' : '网页客户端')
      + (controller.client_id ? ' · ' + controller.client_id.slice(-6) : '');
    if (actor.startsWith('device-agent/')) return translate('设备助手') + ' · ' + actor.slice(-6);
    return actor;
  }

  function sessionActionError(result) {
    var detail = result.error || '终端操作失败';
    if (result.terminal_state?.controller) {
      detail += ' · ' + terminalControllerName(result.terminal_state.controller);
    }
    return detail;
  }

  function setInputMode(ctx) {
    ['b-serial-size', 'd-in', 'd-kbd', 'd-slow-paste', 'b-send', 'b-cr', 'b-ctrlc', 'b-paste'].forEach(function (id) {
      $(id).disabled = ctx.readonly;
    });
    $('input-options-trigger').hidden = ctx.sid !== 'serial';
    $('slow-paste-option').hidden = ctx.sid !== 'serial';
    $('b-takeover').hidden = !ctx.canTakeover;
    $('b-takeover').disabled = !!ctx.controlPending;
    var sharedSession = ctx.kind === 'adb' || ctx.kind === 'ssh';
    var serialController = ctx.sid === 'serial' && ctx.inputOwner?.scope !== 'board' ? ctx.inputOwner : null;
    $('terminal-control-owner').hidden = !(sharedSession && ctx.sessionController !== undefined || serialController);
    if (!$('terminal-control-owner').hidden) {
      var title = serialController ? '串口控制者' : ctx.kind.toUpperCase() + ' 控制者';
      if ($('terminal-control-label').textContent !== title) $('terminal-control-label').textContent = title;
      var name = terminalControllerName(serialController || ctx.sessionController);
      if ($('terminal-controller').textContent !== name) $('terminal-controller').textContent = name;
    }
    var release = $('b-release-session');
    release.hidden = !sharedSession || !ctx.releaseSupported || !ownsTerminalControl(ctx.sessionController);
    release.disabled = !!ctx.controlPending;
    var origin = sessions.find(session => session.sid === ctx.sid)?.actor;
    var handBack = ctx.returnController || (ctx.returnController === undefined && origin && origin !== 'web' ? {actor:origin} : null);
    $('release-session-label').textContent = handBack ? (handBack.actor === 'web' ? '交还原操作者' : '交还 Agent') : '释放终端控制权';
    $('release-session-icon').setAttribute('href', '/static/icons.svg#i-' + (handBack ? 'switch' : 'lock-open'));
    release.title = handBack ? '将此会话的输入控制权交回原操作者' : '释放此会话的输入控制权，保留会话和输出';
    $('b-input-owner').hidden = ctx.sid !== 'serial';
    var owner = ctx.inputOwner;
    var boardOwner = owner && owner.scope === 'board';
    $('b-input-owner').disabled = !!ctx.ownerPending || !!boardOwner && !boardRecoveryAuthorized;
    $('input-owner-label').textContent = boardOwner ? '恢复执行占用' : !owner ? '占用输入'
      : !ownsInput(owner) ? '接管输入' : owner.return_controller ? '交还原操作者' : '释放输入';
    $('input-owner-icon').setAttribute('href', '/static/icons.svg#i-' + (boardOwner || ownsInput(owner) ? 'lock-open' : 'lock'));
    var ownerName = owner && terminalControllerName(owner);
    $('b-input-owner').title = boardOwner ? boardRecoveryAuthorized
      ? '板级执行占用；核实原操作已停止后才能人工恢复'
      : '需要主访问身份恢复执行占用；输出仍可查看'
      : owner ? '串口输入由 ' + ownerName + ' 占用；输出仍可共享查看' : '可选占用串口输入，其他人仍可查看输出';
  }

  function updateInputOwner(ctx, owner) {
    var previous = ctx.inputOwner;
    ctx.inputOwner = owner || null;
    if (ctx.sid !== 'serial') return;
    ctx.readonly = !!owner && !ownsInput(owner);
    if (ctx.readonly) {
      ctx.inputQueue = [];
      clearTimeout(ctx.inputTimer);
      ctx.inputTimer = 0;
    }
    if (ctx.term) ctx.term.options.cursorBlink = !ctx.readonly;
    setInputMode(ctx);
    if ((previous && previous.id || '') !== (owner && owner.id || '')
        || (previous && previous.generation) !== (owner && owner.generation)
        || (previous && previous.state) !== (owner && owner.state)) {
      $('d-status').textContent = !owner ? '已恢复共享串口输入'
        : owner.scope === 'board' ? '开发板执行输入已占用；核对原操作后再恢复，输出仍可查看'
        : ownsInput(owner) ? '当前页面已占用串口输入' : '另一客户端已占用串口输入；输出仍可查看';
    }
  }

  function searchTerminal(direction, includeArchiveOnMiss = false) {
    var query = $('terminal-search').value.trim();
    var found = archives.searchPreview(query, direction);
    if (found === null) found = terminalNavigation.search(direction);
    if (includeArchiveOnMiss && query && !found) {
      $('terminal-search-status').textContent = '当前未匹配，正在搜索全部启动日志…';
      archives.searchAll(query);
    }
  }

  /* ---------- 复制 / 粘贴 ----------
     注意:页面是 http://内网IP,不是安全上下文,所以 navigator.clipboard 用不了。
     复制走 execCommand('copy') + 临时 textarea(用户手势内有效);
     粘贴走原生 paste 事件(非安全上下文里也能拿到 clipboardData)。
     另外终端惯例:Ctrl+C 是发给板子的中断信号,复制用 Ctrl+Shift+C。 */
  function copySel(ctx) {
    if (!isCurrent(ctx)) return;
    var s = ctx.term.getSelection();
    if (!s) { $('d-status').textContent = ' 没有选中内容（鼠标拖选后重试）'; return; }
    copyText(s, false);
    ctx.term.clearSelection();
  }
  function pasteInto(text, ctx) {
    if (!isCurrent(ctx)) return;
    if (ctx.readonly) {
      clipboardNotice(ctx.kind === 'log' ? '当前是只读归档日志' : '当前会话只读');
      return;
    }
    if (!text) { clipboardNotice('剪贴板里没有文本'); return; }
    if (ctx.sid === 'serial' && $('d-slow-paste').checked) {
      var chars = Array.from(text);
      chars.forEach(function (char) { send(char, ctx, true, true); });
      clipboardNotice('正在逐字符粘贴 ' + chars.length + ' 字符');
    } else {
      ctx.paste(text);
      clipboardNotice('已粘贴 ' + text.length + ' 字符');
    }
  }
  var clipboardTimer, clipboardGeneration = 0, pasteField = null;
  function clipboardNotice(message) {
    clearTimeout(clipboardTimer);
    $('d-clipboard-status').textContent = message;
    if (message) clipboardTimer = setTimeout(function () { $('d-clipboard-status').textContent = ''; }, 2600);
  }
  // 原生粘贴(Ctrl+V / 中键)在终端里也要能送到板子 —— 不受"键盘直通"开关影响。
  // 挂在 document 上而不是 d-term 上：焦点不在终端里时(例如从别处复制完切回浏览器、
  // 没先点一下终端就按 Ctrl+V)，paste 事件的目标是 body，挂在 d-term 上的监听器
  // 根本收不到,表现就是"按了完全没反应"。但同时要给页面自己的输入框让路。
  document.addEventListener('paste', function (e) {
    if (!deviceDirectory.selected || $('detail').classList.contains('desktop-active')) return;
    var ae = document.activeElement;
    if (ae && ae.closest && ae.closest('#desktop-connection,#ssh-credentials-dialog')) return;
    if (ae && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA')
        && String(ae.className).indexOf('xterm-helper-textarea') < 0) return;   // 发送命令框等,照常粘贴
    var cb = e.clipboardData || window.clipboardData;
    var t = cb && cb.getData ? cb.getData('text') : '';
    e.preventDefault(); e.stopPropagation();
    pasteInto(t, terminalView.current);
  }, true);
  function pasteWithKeyboard(ctx) {
    var ta = document.createElement('textarea');
    pasteField = ta;
    ta.placeholder = '在这里按 Ctrl+V 或 ⌘V，将文本粘贴到终端';
    ta.setAttribute('aria-label', ta.placeholder);
    ta.className = 'terminal-paste-field';
    document.body.appendChild(ta);
    ta.focus();
    function dismiss() {
      ta.remove();
      if (pasteField === ta) pasteField = null;
    }
    ta.addEventListener('paste', function (ev) {
      var t = (ev.clipboardData || {}).getData ? ev.clipboardData.getData('text') : '';
      ev.preventDefault();
      if (pasteField !== ta) return;
      dismiss();
      pasteInto(t, ctx);
      if (isCurrent(ctx)) ctx.term.focus();
    });
    ta.addEventListener('keydown', function (ev) {
      if (ev.key !== 'Escape') return;
      ev.preventDefault(); ev.stopPropagation(); dismiss();
      if (isCurrent(ctx)) ctx.term.focus();
    });
    ta.addEventListener('blur', dismiss);
  }
  function requestPaste() {
    var ctx = terminalView.current;
    if (!isCurrent(ctx) || $('detail').classList.contains('desktop-active')) return;
    if (ctx.readonly) { pasteInto('', ctx); return; }
    if (pasteField) { pasteField.remove(); pasteField = null; }
    var request = ++clipboardGeneration;
    var clipboard = window.navigator && window.navigator.clipboard;
    if (!clipboard || typeof clipboard.readText !== 'function') { pasteWithKeyboard(ctx); return; }
    clipboard.readText().then(function (text) {
      if (isCurrent(ctx) && request === clipboardGeneration) pasteInto(text, ctx);
    }).catch(function () {
      if (isCurrent(ctx) && !ctx.readonly && request === clipboardGeneration) pasteWithKeyboard(ctx);
    });
  }
  $('b-paste').addEventListener('click', requestPaste);
  var rightPaste = $('d-right-paste'), fontSize = $('terminal-font-size');
  rightPaste.checked = true;
  try { rightPaste.checked = localStorage.getItem('decklab-terminal-right-paste') !== '0'; } catch (_) {}
  rightPaste.addEventListener('change', function () {
    try { localStorage.setItem('decklab-terminal-right-paste', rightPaste.checked ? '1' : '0'); } catch (_) {}
  });
  fontSize.value = String(terminalView.fontSize);
  fontSize.addEventListener('change', function () { terminalView.setFontSize(fontSize.value); });
  function capturesRightPaste(event) {
    var ctx = terminalView.current;
    return rightPaste.checked && isCurrent(ctx) && !ctx.readonly && event.button === 2 && !event.shiftKey
      && event.pointerType !== 'touch' && !event.sourceCapabilities?.firesTouchEvents;
  }
  $('d-term').addEventListener('mousedown', function (event) {
    if (capturesRightPaste(event)) {
      // Firefox handles the xterm context action on mousedown.
      event.preventDefault(); event.stopImmediatePropagation();
    }
  }, true);
  $('d-term').addEventListener('contextmenu', function (event) {
    if (!capturesRightPaste(event)) return;
    event.preventDefault(); event.stopImmediatePropagation();
    requestPaste();
  }, true);

  /* ---------- 设备列表 ---------- */
  function select(key, followLink = false) {
    // Slow paste is a workaround for one firmware input path, not a board-wide
    // default.  Keep it only while staying on the same selected board.
    if (key !== deviceDirectory.selected) { $('d-slow-paste').checked = false; clearBootSearch(); }
    clipboardNotice('');
    var ctx = createView(key, 'serial');
    // 切设备时立即清掉旧会话标签；迟到的列表/动作响应不能借用新 deviceDirectory.selected。
    sessions = [{ sid: 'serial', kind: 'serial' }];
    var d = (deviceDirectory.items || []).filter(function (x) { return x.key === key; })[0];
    $('detail').hidden = false;
    $('detail').classList.remove('info-open');
    $('b-info').setAttribute('aria-expanded', 'false');
    $('workspace').classList.toggle('selected', true);
    document.body.classList.toggle('detail-open', true);
    clearTerminalSearch(false);
    $('d-name').textContent = d ? d.label : key;
    $('d-dev').textContent = d ? d.dev : '';
    $('d-key').textContent = d && d.serial ? 'SN ' + d.serial : key;
    $('b-switch').hidden = !(d && d.serial && d.alive);
    $('d-status').textContent = '';
    $('d-hint').hidden = true;
    $('d-in').value = '';
    $('d-logs').textContent = '';
    sessionPage = 0; eventPage = 0;
    $('event-pager').hidden = $('activity-pager').hidden = true;
    $('d-activity').textContent = '';
    $('d-events').textContent = '';
    $('d-commands').textContent = '';
    loadActivity();
    taskUI.refresh();
    loadCommands();
    if (recordsTab === 'inputs' && !$('d-records').hidden) loadCommandHistory(0);
    deviceDirectory.rememberInfo(d);
    resizeTerm();
    loadLogs();
    renderInfo(d && d.info, d);
    markSelected();                    // 高亮立刻跟上,不等轮询
    renderTabs();
    loadSessions();
    // 关键:作废在途请求并立刻开新轮询。否则旧请求还挂在上一台设备上长轮询(最多 15s),
    // 切过去就得干等它返回 —— 这正是"切设备很慢"的原因。
    startStream(ctx);
    updateUsageHistory(d);
    if (followLink) archives.openLink(ctx);
  }

  function switchSession(sid) {
    if (!deviceDirectory.selected) return;
    if (sid === curSid) {
      if ($('d-term').scrollIntoView) $('d-term').scrollIntoView({ behavior: 'smooth', block: 'start' });
      return;
    }
    var ctx = createView(deviceDirectory.selected, sid);
    $('d-status').textContent = '';
    $('d-in').value = '';
    resizeTerm();
    renderTabs();
    loadSessions();
    loadLogs();
    loadCommands();
    if (!$('d-records').hidden && (recordsTab === 'sessions' || recordsTab === 'events')) loadActivity();
    var selected = sessions.filter(function (s) { return s.sid === sid; })[0];
    if (selected && selected.kind === 'log') loadArchivedLog(ctx, selected);
    else startStream(ctx);
    if ($('d-term').scrollIntoView) $('d-term').scrollIntoView({ behavior: 'smooth', block: 'start' });
  }
  var closingSessions = false;
  function canCloseSession(session) {
    if (session.kind === 'log') return true;
    if (!['ssh', 'adb'].includes(session.kind)) return false;
    var view = terminalView.current;
    var controller = view?.sid === session.sid && view.sessionController !== undefined
      ? view.sessionController : session.terminal_state?.controller;
    if (controller !== undefined) return ownsTerminalControl(controller);
    return !session.actor || session.actor === 'web' || takenOver[session.sid];
  }

  async function closeSessions(ctx, targets) {
    if (closingSessions || !isCurrent(ctx) || !targets.length) return;
    closingSessions = true;
    ctx.sessionsSeq++;
    renderTabs();
    var closed = new Set(), failures = [];
    try {
      // A delayed per-session response may arrive after changing tabs. Only
      // apply it to the board and attachment that issued the operation.
      await Promise.all(targets.map(async function (session) {
        if (session.kind === 'log') { closed.add(session.sid); return; }
        try {
          var reply = await fetch('/api/session-close', {method:'POST', headers:{'Content-Type':'application/json'},
            body:JSON.stringify({key:ctx.key, serial:ctx.serial, connection_id:ctx.connectionId, sid:session.sid})});
          var data = await reply.json();
          if (!data.ok && reply.status !== 404) throw new Error(sessionActionError(data));
          closed.add(session.sid);
        } catch (error) { failures.push(error.message); }
      }));
    } finally {
      closingSessions = false;
      var current = terminalView.current;
      if (!isCurrent(current)) return;
      if (ctx.key !== current.key || ctx.serial !== current.serial || ctx.connectionId !== current.connectionId) {
        renderTabs(); return;
      }
      current.sessionsSeq++;
      sessions = sessions.filter(function (session) { return !closed.has(session.sid); });
      if (closed.has(curSid)) switchSession('serial'); else renderTabs();
      if (failures.length) $('d-status').textContent = '未能关闭 ' + failures.length + ' 个会话 · ' + failures[0];
    }
  }

  function renderTabs() {
    var ctx = terminalView.current;
    if (!isCurrent(ctx)) return;
    var bar = $('d-tabs');
    bar.textContent = '';
    sessions.forEach(function (s) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = (s.sid === curSid ? 'on' : '');
      b.dataset.kind = s.kind;
      b.textContent = s.kind === 'adb' ? 'ADB · ' + (s.actor?.startsWith('device-agent/') ? '设备助手 · ' : '') + s.sid.slice(-6) : s.kind === 'serial' ? '串口'
        : (s.kind === 'log' ? s.label : ('SSH ' + (s.actor ? s.actor + ' · ' : '') + (s.ip || s.sid)));
      var readonly = s.kind === 'log' || (s.sid === ctx.sid && ctx.readonly)
        || (s.sid !== ctx.sid && s.actor && s.actor !== 'web' && !takenOver[s.sid]);
      if (readonly) b.textContent += ' · 只读';
      if (s.log_error) b.textContent += ' · 日志写入失败';
      b.title = s.kind === 'adb' ? 'USB ADB · ' + (s.ip || '') : s.kind === 'serial' ? '板子控制台（实时输出）'
        : (s.kind === 'log' ? '归档日志快照，只读显示在终端中'
          : (s.persistent ? 'agent 持久 SSH 会话；同一 agent 后续命令复用此标签，直到手动关闭'
                           : 'SSH 会话，独立记录到 ssh-*.log'));
      var controller = s.sid === ctx.sid && ctx.sessionController !== undefined
        ? ctx.sessionController : s.terminal_state?.controller;
      if (controller) b.title += ' · ' + terminalControllerName(controller);
      b.addEventListener('click', function () { if (isCurrent(ctx)) switchSession(s.sid); });
      bar.appendChild(b);
      if (canCloseSession(s) || ['ssh', 'adb'].includes(s.kind) && s.persistent) {
        var x = document.createElement('button');
        x.type = 'button'; x.className = 'x'; x.textContent = '×';
        x.title = s.kind === 'adb' ? '关闭 ADB 会话' : s.kind === 'log' ? '关闭这个归档标签'
          : (s.persistent ? '关闭这个 agent 持久 SSH 会话' : '关闭这条 SSH 会话');
        x.disabled = closingSessions;
        x.addEventListener('click', function (e) {
          e.stopPropagation();
          closeSessions(ctx, [s]);
        });
        bar.appendChild(x);
      }
    });
    var adb = document.createElement('button');
    adb.type = 'button';
    adb.textContent = sessions.some(function (s) { return s.kind === 'adb'; }) ? '+ ADB 会话' : 'ADB';
    adb.disabled = !!ctx.adbConnecting || !ctx.serial || !ctx.connectionId;
    adb.title = adb.disabled && !ctx.adbConnecting ? '请先连接并识别板卡' : '打开独立的 USB ADB 终端';
    adb.addEventListener('click', function () { connectAdb(ctx); });
    bar.appendChild(adb);
    var sp = document.createElement('span'); sp.className = 'sp';
    var closable = sessions.filter(canCloseSession);
    if (closable.length > 1) {
      var closeAll = document.createElement('button');
      closeAll.type = 'button'; closeAll.className = 'session-close-all';
      closeAll.textContent = '关闭全部会话';
      closeAll.title = '关闭当前板卡的可操作终端和归档标签，保留串口和日志';
      closeAll.disabled = closingSessions;
      closeAll.addEventListener('click', function () { closeSessions(ctx, closable); });
      sp.appendChild(closeAll);
    }
    var add = document.createElement('button');
    add.type = 'button'; add.textContent = '+ SSH 会话';
    add.disabled = !!ctx.connecting;
    add.title = '创建独立 SSH 会话；认证失败后可填写账号和密码';
    add.addEventListener('click', function () {
      connectSSH(ctx);
    });
    sp.appendChild(add);
    var settings = document.createElement('button');
    var remembered = sshSettings(ctx).saved;
    settings.type = 'button'; settings.textContent = remembered ? 'SSH 设置 · 已保存' : 'SSH 设置';
    settings.title = remembered ? '修改服务端已保存的 SSH 账号和密码' : '填写 SSH 用户和密码';
    settings.disabled = !!ctx.connecting;
    settings.addEventListener('click', function () { openSshCredentials(ctx); });
    sp.appendChild(settings);
    bar.appendChild(sp);
  }

  function showTaskStatus(ctx, message, taskId) {
    var status = $('d-status');
    status.textContent = message;
    if (!taskId) return;
    var details = document.createElement('button');
    details.type = 'button'; details.textContent = '任务详情';
    details.addEventListener('click', function () {
      if (isCurrent(ctx)) diagnostics.task(ctx, taskId);
    });
    status.appendChild(details);
  }

  function recoverAdb(ctx, task) {
    if (boardRecoveryAuthorized && window.DeckLabTasks.adbRecoverable(task, ctx)) connectAdb(ctx, task.id);
  }
  async function connectAdb(ctx, recoverFrom) {
    if (ctx.adbConnecting || !isCurrent(ctx)) return;
    ctx.adbConnecting = true;
    var connection = ctx.connectionId;
    renderTabs();
    $('d-status').textContent = recoverFrom ? '正在恢复 USB ADB…' : '正在连接 USB ADB…';
    try {
      var result = await taskUI.run('adb-connect', ctx, recoverFrom ? {recover_from: recoverFrom} : undefined);
      if (!sshConnectionCurrent(ctx, connection)) return;
      if (!result.ok || !result.sid) throw new Error(result.error || 'ADB 连接失败');
      if (!sessions.some(function (s) { return s.sid === result.sid; })) {
        sessions.push({sid: result.sid, kind: 'adb', actor: 'web', ip: result.ip});
      }
      switchSession(result.sid);
    } catch (error) {
      if (sshConnectionCurrent(ctx, connection)) {
        showTaskStatus(ctx, error.message, error.taskId);
        if (!recoverFrom && boardRecoveryAuthorized && window.DeckLabTasks.adbRecoverable(error.task, ctx)) {
          var recover = document.createElement('button'); recover.type = 'button';
          recover.textContent = '重启 ADB 服务并重连';
          recover.addEventListener('click', function () { recoverAdb(ctx, error.task); });
          $('d-status').appendChild(recover);
        }
      }
    } finally {
      ctx.adbConnecting = false;
      if (isCurrent(ctx)) renderTabs();
    }
  }

  var sshCredentials = null;
  function sshSettings(ctx) {
    var board = ctx && deviceDirectory.find(ctx.key);
    var settings = board && board.ssh_settings;
    var manual = !!(settings && settings.needs_credentials);
    return { saved: !!(board && board.serial && settings && settings.saved === true),
      manual: manual, family: settings && settings.os_family,
      user: manual ? '' : settings && typeof settings.user === 'string' && settings.user
        || ctx && ctx.sshUserHint || 'root' };
  }
  function sshConnectionCurrent(ctx, connectionId) {
    if (!isCurrent(ctx) || ctx.connectionId !== connectionId) return false;
    var board = deviceDirectory.find(ctx.key);
    return !!board && board.alive && board.connection_id === connectionId;
  }
  function closeSshCredentials() {
    sshCredentials = null;
    $('ssh-root-adb-preview').hidden = true;
    $('ssh-root-adb-script').textContent = '';
    $('ssh-credentials-password').value = '';
    $('ssh-credentials-user').value = '';
    $('ssh-credentials-saved-status').textContent = '';
    $('ssh-credentials-status').textContent = '';
    if ($('ssh-credentials-dialog').open) $('ssh-credentials-dialog').close();
  }
  function checkSshCredentials() {
    if (sshCredentials && !sshConnectionCurrent(sshCredentials.ctx, sshCredentials.connectionId)) closeSshCredentials();
  }
  function selectSetupSerial() {
    if (curSid !== 'serial') switchSession('serial');
  }
  function stageSerialCommand(command) {
    var ctx = terminalView.current, input = $('d-in');
    if (!ctx || ctx.sid !== 'serial') return '请连接当前设备的串口';
    if (!sshConnectionCurrent(ctx, ctx.connectionId)) return '设备连接已变化，请重新选择设备';
    if (ctx.readonly || input.disabled) return '当前串口为只读';
    if (input.value && input.value !== command) return '串口输入框已有内容，请先发送或清空';
    input.value = command;
    input.focus();
    return '已填入串口，按回车执行';
  }
  function openSshCredentials(ctx, user, message) {
    if (!ctx || ctx.connecting || !sshConnectionCurrent(ctx, ctx.connectionId)) return;
    if (desktop) desktop.showTerminal();
    selectSetupSerial(); ctx = terminalView.current;
    closeSshCredentials();
    sshCredentials = { ctx: ctx, connectionId: ctx.connectionId };
    var board = deviceDirectory.find(ctx.key);
    var settings = sshSettings(ctx);
    $('ssh-credentials-target').textContent = board.label || board.dev || ctx.key;
    $('ssh-credentials-user').value = user || settings.user;
    $('ssh-credentials-password').value = '';
    $('ssh-credentials-saved-status').textContent = !board.serial
      ? '设备尚未识别，SSH 凭据仅用于本次连接'
      : settings.saved ? '服务端已保存此设备的 SSH 账号；如需更改，请重新填写账号和密码。密码不会回传到页面。'
        : '此设备尚未保存 SSH 账号；首次连接成功后自动保存。';
    $('ssh-credentials-status').textContent = message || '';
    $('ssh-root-copy-status').textContent = '';
    $('ssh-root-guide').open = false;
    $('ssh-credentials-dialog').open = true;
    $('ssh-credentials-user').focus();
  }
  function connectSSH(ctx, credentials) {
    if (!ctx || ctx.connecting || !sshConnectionCurrent(ctx, ctx.connectionId)) return;
    var settings = sshSettings(ctx);
    if (!credentials && settings.manual) {
      openSshCredentials(ctx, '', settings.family === 'buildroot'
        ? '尚未确认这块 Buildroot 板已启动 SSH。可先识别设备，或填写已配置的 SSH 账号。'
        : '请填写已在 Debian 上创建并允许 SSH 登录的用户。');
      return;
    }
    var connectionId = ctx.connectionId;
    var submittedUser = credentials && credentials.ssh_user;
    ctx.connecting = true;
    renderTabs();
    $('d-status').textContent = ' 正在建立 SSH 会话…';
    taskUI.run('ssh-connect', ctx, credentials)
      .then(function (result) {
        ctx.connecting = false;
        if (!sshConnectionCurrent(ctx, connectionId)) return;
        if (!result.ok) {
          var failure = new Error(result.error || '建立 SSH 会话失败');
          failure.result = result; throw failure;
        }
        if (result.ssh_credentials_saved) {
          var board = deviceDirectory.find(ctx.key);
          var user = submittedUser || sshSettings(ctx).user;
          if (board && board.serial) board.ssh_settings = {saved: true, user: user};
          ctx.sshUserHint = user;
        }
        if (result.device_key) adoptKey(ctx, result.device_key, result.serial);
        if (!sessions.some(function (session) { return session.sid === result.sid; })) {
          sessions.push({ sid: result.sid, kind: 'ssh', ip: result.ip });
        }
        switchSession(result.sid);
        $('d-status').textContent = ' 已连接 ' + result.ip
          + (result.ssh_credentials_saved ? ' · SSH 账号已保存'
            : result.ssh_credentials_note ? ' · ' + result.ssh_credentials_note : '');
        pollDevices();
      })
      .catch(function (error) {
        ctx.connecting = false;
        if (!sshConnectionCurrent(ctx, connectionId)) return;
        renderTabs();
        showTaskStatus(ctx, error.submissionUnknown
          ? ' 连接可能仍在后台执行，请先查看任务记录' : ' 失败：' + error.message, error.taskId);
        if (!error.submissionUnknown && error.result && ['ssh-authentication-failed','ssh-credentials-required'].includes(error.result.code)) {
          ctx.sshUserHint = error.result.ssh_user || ctx.sshUserHint;
          openSshCredentials(ctx, error.result.code === 'ssh-credentials-required' ? '' : ctx.sshUserHint,
            error.result.code === 'ssh-credentials-required' ? '请填写该系统的 SSH 用户和密码' : 'SSH 认证失败，请填写账号和密码后重试');
        }
      });
  }
  $('ssh-credentials-close').addEventListener('click', closeSshCredentials);
  $('ssh-credentials-cancel').addEventListener('click', closeSshCredentials);
  $('ssh-credentials-dialog').addEventListener('cancel', closeSshCredentials);
  $('ssh-credentials-dialog').addEventListener('close', function () {
    // A queued close event may arrive after a new authentication failure reopened it.
    if (!$('ssh-credentials-dialog').open) closeSshCredentials();
  });
  $('ssh-credentials-form').addEventListener('submit', function (event) {
    event.preventDefault();
    var state = sshCredentials;
    if (!state || !sshConnectionCurrent(state.ctx, state.connectionId) || state.ctx.connecting) {
      closeSshCredentials(); return;
    }
    var user = $('ssh-credentials-user').value.trim();
    if (!user) { $('ssh-credentials-status').textContent = '请填写 SSH 用户名'; return; }
    var credentials = { ssh_user: user, ssh_password: $('ssh-credentials-password').value };
    closeSshCredentials();
    connectSSH(state.ctx, credentials);
  });
  $('ssh-root-adb').addEventListener('click', async function () {
    var state = sshCredentials;
    if (!state || !sshConnectionCurrent(state.ctx, state.connectionId)) return;
    try {
      var response = await fetch('/static/root-ssh-policy.sh', {cache:'no-store'});
      if (!response.ok) throw new Error();
      var command = await response.text();
      if (sshCredentials !== state || !sshConnectionCurrent(state.ctx, state.connectionId)) return;
      $('ssh-root-adb-script').textContent = command;
      $('ssh-root-adb-preview').hidden = false;
    } catch (_) {
      if (sshCredentials === state) $('ssh-root-copy-status').textContent = '无法读取配置命令，请重试。';
    }
  });
  $('ssh-root-adb-copy').addEventListener('click', function () {
    var state = sshCredentials;
    var script = $('ssh-root-adb-script').textContent;
    if (!script || !state || !sshConnectionCurrent(state.ctx, state.connectionId)) return;
    var bytes = new TextEncoder().encode(script);
    var command = "printf %s '" + btoa(String.fromCharCode(...bytes)) + "' | base64 -d | sh";
    $('ssh-root-copy-status').textContent = copyText(command, true)
      ? '已复制，请在本板 ADB 会话中核对后执行' : '复制失败，请手动选择命令';
  });
  ['passwd', 'edit', 'config', 'restart', 'check'].forEach(function (name) {
    if (name !== 'config') $('ssh-root-stage-' + name).addEventListener('click', function () {
      if (sshCredentials && sshConnectionCurrent(sshCredentials.ctx, sshCredentials.connectionId)) {
        $('ssh-root-copy-status').textContent = stageSerialCommand($('ssh-root-command-' + name).textContent);
      }
    });
    $('ssh-root-copy-' + name).addEventListener('click', function () {
      if (!sshCredentials || !sshConnectionCurrent(sshCredentials.ctx, sshCredentials.connectionId)) {
        closeSshCredentials(); return;
      }
      var copied = copyText($('ssh-root-command-' + name).textContent, true);
      $('ssh-root-copy-status').textContent = copied ? '已复制，请在串口中分步执行' : '复制失败，请手动选择命令';
    });
  });
  function loadSessions() {
    var ctx = terminalView.current;
    if (!isCurrent(ctx)) return;
    var seq = ++ctx.sessionsSeq;
    fetch('/api/sessions?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial || ''), { cache: 'no-store' })
      .then(function (r) { return r.json(); })
      .then(function (d) {
        if (!isCurrent(ctx) || seq !== ctx.sessionsSeq || !d.sessions
            || (d.key && d.key !== ctx.key)) return;
        var archived = sessions.filter(function (s) { return s.kind === 'log'; });
        sessions = d.sessions.concat(archived);
        // 当前会话若已不存在(比如被别的窗口关了),退回串口
        if (!sessions.some(function (s) { return s.sid === curSid; })) {
          switchSession('serial'); return;
        }
        renderTabs();
      })
      .catch(function () {});
  }

  function openArchivedLog(ctx, name, label, url, anchor, searchQuery = '') {
    if (!isCurrent(ctx)) return;
    var sid = 'log:' + name;
    var archived = sessions.filter(function (s) { return s.sid === sid; })[0];
    if (!archived) {
      archived = { sid: sid, kind: 'log', name: name, label: label || name, url: url || '',
                   loaded: false, payload: null };
      sessions.push(archived);
    }
    archived.anchor = anchor || null;
    archived.searchQuery = searchQuery;
    if (curSid === sid && (anchor || searchQuery)) loadArchivedLog(ctx, archived);
    else switchSession(sid);
  }

  function loadArchivedLog(ctx, archived) {
    if (!isCurrent(ctx) || !archived || archived.kind !== 'log') return;
    if (archived.loaded && archived.payload) {
      ctx.archiveSearchQuery = archived.searchQuery || '';
      writeTerminalPayload(ctx, archived.payload);
      $('d-status').textContent = archived.status;
      return;
    }
    var url = archived.url || ('/api/log?key=' + encodeURIComponent(ctx.key)
      + '&serial=' + encodeURIComponent(ctx.serial || '')
      + '&file=' + encodeURIComponent(archived.name));
    archives.openPreview(ctx, url, archived.anchor, function (d) {
        if (!isCurrent(ctx) || curSid !== archived.sid) return;
        if (d.error) throw new Error(d.error);
        archived.loaded = true;
        archived.payload = { data_b64: d.data_b64, data: d.data };
        archived.status = ' 只读归档 · 字节 ' + d.start_off + '–' + d.off + ' / ' + d.size
          + (d.more ? '（内容未读完）' : '（完整文件）');
        ctx.archiveSearchQuery = archived.searchQuery || '';
        writeTerminalPayload(ctx, archived.payload);
        $('d-status').textContent = archived.status;
      }, archived.searchQuery);
  }

  function commandArchiveConnection(ctx) {
    return !ctx.serial && ctx.archiveConnection ? '&archive_connection=' + encodeURIComponent(ctx.archiveConnection) : '';
  }
  function loadCommands(includeArchive = !$('d-records').hidden && recordsTab === 'commands') {
    var ctx = terminalView.current;
    if (!isCurrent(ctx)) return;
    var seq = ctx.commandsSeq = (ctx.commandsSeq || 0) + 1;
    fetch('/api/commands?key=' + encodeURIComponent(ctx.key)
      + '&serial=' + encodeURIComponent(ctx.serial || '')
      + (includeArchive ? '&view=frequent' + commandArchiveConnection(ctx) : ''), { cache: 'no-store' })
      .then(function (response) { return response.json(); })
      .then(function (data) {
        if (!isCurrent(ctx) || seq !== ctx.commandsSeq || (data.key && data.key !== ctx.key)) return;
        if (data.error) throw new Error(data.error);
        var box = $('d-commands'); box.textContent = '';
        var commands = data.commands || [];
        if (!commands.length) { box.textContent = '（还没有可复用的命令）'; return; }
        commands.forEach(function (entry) {
          var button = document.createElement('button'); button.type = 'button';
          button.className = 'command-chip';
          var command = document.createElement('code'); command.className = 'command-text';
          command.setAttribute('data-i18n-ignore', ''); command.textContent = entry.command;
          button.appendChild(command);
          if (entry.use_count > 1) {
            var count = document.createElement('span'); count.className = 'command-use-count';
            count.textContent = '×' + entry.use_count; button.appendChild(count);
          }
          button.title = '填入命令输入框';
          button.addEventListener('click', function () {
            // Commands belong to the board, not the terminalView.current that loaded them.
            // Switching serial/SSH tabs must not invalidate these buttons.
            if (!isCurrent(terminalView.current) || terminalView.current.key !== ctx.key
                || (terminalView.current.serial || '') !== (ctx.serial || '')) return;
            if (terminalView.current.readonly) {
              $('d-status').textContent = '当前会话只读；请切换可输入的终端会话，或先介入该会话';
              return;
            }
            $('d-in').value = entry.command; $('d-in').focus();
          });
          box.appendChild(button);
        });
      }).catch(function (error) {
        if (isCurrent(ctx) && seq === ctx.commandsSeq) $('d-commands').textContent = '读取命令历史失败：' + error.message;
      });
  }

  var commandHistorySeq = 0, commandHistoryOffset = 0, commandHistoryPageSize = 30;
  async function loadCommandHistory(offset) {
    var ctx = terminalView.current;
    if (!isCurrent(ctx)) return;
    var seq = ++commandHistorySeq, scope = commandArchiveConnection(ctx);
    var list = $('d-command-history'), status = $('command-history-status');
    function currentHistory() {
      var view = terminalView.current;
      return seq === commandHistorySeq && recordsTab === 'inputs' && !$('d-records').hidden
        && view?.key === ctx.key && view.serial === ctx.serial && commandArchiveConnection(view) === scope;
    }
    commandHistoryOffset = offset;
    list.textContent = '';
    status.textContent = '正在读取归档命令…';
    $('command-history-pager').hidden = true;
    try {
      var params = new URLSearchParams({key:ctx.key,serial:ctx.serial || '',view:'history',offset,limit:commandHistoryPageSize});
      var response = await fetch('/api/commands?' + params + scope, {cache:'no-store'});
      var data = await response.json();
      if (!currentHistory()) return;
      if (data.error) throw new Error(data.error);
      if (!data.commands.length && offset && data.total <= offset) {
        loadCommandHistory(Math.max(0, Math.ceil(data.total / commandHistoryPageSize) - 1) * commandHistoryPageSize);
        return;
      }
      status.textContent = data.commands.length ? '' : '归档中暂无可识别的命令';
      $('command-history-pager').hidden = data.total <= commandHistoryPageSize;
      $('command-history-position').textContent = (offset + 1) + '–' + (offset + data.commands.length) + ' / ' + data.total;
      $('command-history-prev').disabled = offset === 0;
      $('command-history-next').disabled = offset + data.commands.length >= data.total;
      data.commands.forEach(function (entry) {
        var button = document.createElement('button'); button.type = 'button';
        button.className = 'command-nav-item command-history-item';
        var command = document.createElement('code'); command.className = 'command-text';
        command.setAttribute('data-i18n-ignore', ''); command.textContent = entry.command;
        var meta = document.createElement('small'); meta.className = 'command-history-meta';
        var source = document.createElement('span'); source.className = 'command-history-source';
        source.textContent = {serial:'串口',ssh:'SSH',adb:'ADB'}[entry.kind] || '';
        if (entry.repeat_count > 1) {
          var repeats = document.createElement('span'); repeats.className = 'command-use-count';
          repeats.textContent = '×' + entry.repeat_count; meta.appendChild(repeats);
        }
        var time = document.createElement('time'); time.textContent = entry.at || '';
        meta.appendChild(source); meta.appendChild(time);
        button.appendChild(command); button.appendChild(meta);
        button.addEventListener('click', function () {
          if (currentHistory()) archives.openCommand(terminalView.current, entry);
        });
        list.appendChild(button);
      });
    } catch (error) {
      if (currentHistory()) status.textContent = '读取命令历史失败：' + error.message;
    }
  }
  $('command-history-prev').addEventListener('click', function () {
    loadCommandHistory(Math.max(0, commandHistoryOffset - commandHistoryPageSize));
  });
  $('command-history-next').addEventListener('click', function () {
    loadCommandHistory(commandHistoryOffset + commandHistoryPageSize);
  });

  function setPager(prefix, page, total, count) {
    var pages = Math.max(1, Math.ceil(total / ACTIVITY_PAGE_SIZE));
    $(prefix + '-pager').hidden = pages === 1 && page === 0;
    $(prefix + '-page').textContent = '第 ' + (page + 1) + ' / ' + pages + ' 页 · ' + total + ' 条';
    $(prefix + '-prev').disabled = page === 0;
    $(prefix + '-next').disabled = (page * ACTIVITY_PAGE_SIZE + count) >= total;
  }

  function activityMeta(timestamp, actor, result) {
    var line = document.createElement('div'); line.className = 'activity-meta';
    var who = document.createElement('span'); who.className = 'actor';
    who.textContent = actor?.startsWith('device-agent/') ? '设备助手' : actor || 'service';
    var when = document.createElement('span');
    when.textContent = ' · ' + new Date(timestamp * 1000).toLocaleString(document.documentElement.lang || undefined)
      + (result ? ' · ' + result : '');
    line.appendChild(who); line.appendChild(when);
    return line;
  }

  function loadActivity() {
    var ctx = terminalView.current;
    if (!isCurrent(ctx)) return;
    var seq = ++ctx.activitySeq;
    ['activity-prev', 'activity-next', 'event-prev', 'event-next'].forEach(function (id) {
      $(id).disabled = true;
    });
    var sessionOffset = sessionPage * ACTIVITY_PAGE_SIZE;
    var eventOffset = eventPage * ACTIVITY_PAGE_SIZE;
    fetch('/api/activity?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial || '')
      + ($('activity-kind').value ? '&session_kind=' + encodeURIComponent($('activity-kind').value) : '')
      + '&session_offset=' + sessionOffset + '&event_offset=' + eventOffset + '&limit=' + ACTIVITY_PAGE_SIZE)
      .then(function (r) { return r.json(); }).then(function (d) {
        if (!isCurrent(ctx) || seq !== ctx.activitySeq) return;
        if (!Array.isArray(d.sessions)) throw new Error(d.error || '返回数据不完整');
        var box = $('d-activity');
        box.textContent = '';
        d.sessions.forEach(function (entry) {
          var row = document.createElement('div'); row.className = 'activity-row';
          var main = document.createElement('div'); main.className = 'activity-main';
          var states = {active: '已连接', closed: '已关闭', completed: '已完成', interrupted: '已中断', unknown: '结果未知'};
          var result = (states[entry.status] || entry.status || '') + (Number.isInteger(entry.exit_code) ? ' · 退出码 ' + entry.exit_code : '');
          var kind = entry.sid.startsWith('adb') ? 'adb' : 'ssh';
          var title = document.createElement('code');
          title.textContent = kind.toUpperCase() + ' · ' + (entry.title === 'USB ADB' ? entry.ip || entry.sid : entry.title || entry.ip || entry.sid);
          main.appendChild(title); main.appendChild(activityMeta(entry.started, entry.actor, result)); row.appendChild(main);
          var button = document.createElement('button'); button.type = 'button';
          button.textContent = entry.status === 'active' ? '实时查看' : '查看记录';
          button.addEventListener('click', function () {
            if (!isCurrent(ctx)) return;
            if (entry.status === 'active') {
              if (!sessions.some(function (s) { return s.sid === entry.sid; })) sessions.push(Object.assign({ kind: kind }, entry));
              switchSession(entry.sid); return;
            }
            button.disabled = true;
            var feedback = document.createElement('div');
            feedback.className = 'activity-files'; feedback.setAttribute('role', 'status');
            main.appendChild(feedback);
            fetch('/api/logs?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial || ''))
              .then(function (r) { return r.json(); }).then(function (logs) {
                if (!isCurrent(ctx) || seq !== ctx.activitySeq) return;
                if (!Array.isArray(logs.files)) throw new Error(logs.error || '返回数据不完整');
                var prefix = kind + '-' + entry.sid + '-';
                var days = logs.files.map(function (file) { return file.name; }).filter(function (name) {
                  return name.startsWith(prefix) && /^\d{8}\.log$/.test(name.slice(prefix.length));
                }).sort().reverse();
                var label = (kind === 'adb' ? 'ADB 记录 · ' : 'SSH 记录 · ') + (entry.actor || entry.sid);
                if (days.length === 1) { openArchivedLog(ctx, days[0], label); return; }
                if (!days.length) { feedback.textContent = '该会话没有可用日志'; return; }
                days.forEach(function (file) {
                  var day = file.slice(prefix.length, -4).replace(/^(\d{4})(\d{2})(\d{2})$/, '$1-$2-$3');
                  var open = document.createElement('button'); open.type = 'button'; open.textContent = day;
                  open.addEventListener('click', function () { openArchivedLog(ctx, file, label + ' · ' + day); });
                  feedback.appendChild(open);
                });
                button.hidden = true; feedback.children[0].focus();
              }).catch(function (error) {
                if (!isCurrent(ctx) || seq !== ctx.activitySeq) return;
                feedback.remove(); button.disabled = false;
                $('d-status').textContent = '读取归档失败：' + error.message;
              });
          });
          row.appendChild(button); box.appendChild(row);
        });
        if (!box.children.length) box.textContent = '尚无终端会话记录';
        var sessionTotal = d.session_total === undefined ? d.sessions.length : d.session_total;
        setPager('activity', sessionPage, sessionTotal, d.sessions.length);

        var eventBox = $('d-events'); eventBox.textContent = '';
        var actionNames = { 'desktop-adb': '远程桌面 · ADB', 'desktop-connection': '远程桌面 · 连接决策', identified: '识别完成', identify: '识别请求',
          'identity-promoted': '身份升级', 'identity-corrected': '身份更正',
          'identity-confirmed': '身份确认', 'identity-conflict-resolved': '解除身份冲突',
          'boot-marker-initialized': '初始化 /boot 标记',
          rescue: '串口自愈', 'ssh-enable': '启用 SSH', 'session-takeover': '人工介入终端',
          'ssh-auto-config': '自动配置 SSH', 'switch-armed': '准备更换设备' };
        actionNames['session-release'] = '释放终端控制权';
        (d.events || []).forEach(function (entry) {
          var row = document.createElement('div'); row.className = 'activity-row';
          var main = document.createElement('div'); main.className = 'activity-main';
          var action = document.createElement('strong'); action.textContent = actionNames[entry.action] || entry.action;
          main.appendChild(action); main.appendChild(activityMeta(entry.ts, entry.actor));
          if (entry.detail) {
            var detail = document.createElement('code'); detail.textContent = entry.detail;
            main.appendChild(detail);
          }
          row.appendChild(main); eventBox.appendChild(row);
        });
        if (!eventBox.children.length) eventBox.textContent = '尚无关键操作记录';
        var eventTotal = d.event_total === undefined ? (d.events || []).length : d.event_total;
        setPager('event', eventPage, eventTotal, (d.events || []).length);
      }).catch(function (error) {
        if (!isCurrent(ctx) || seq !== ctx.activitySeq) return;
        $('d-activity').textContent = $('d-events').textContent = '读取记录失败：' + error.message;
        $('activity-pager').hidden = $('event-pager').hidden = true;
      });
  }
  $('activity-kind').addEventListener('change', function () { sessionPage = 0; loadActivity(); });
  $('activity-prev').addEventListener('click', function () { if (sessionPage) { sessionPage--; loadActivity(); } });
  $('activity-next').addEventListener('click', function () { sessionPage++; loadActivity(); });
  $('event-prev').addEventListener('click', function () { if (eventPage) { eventPage--; loadActivity(); } });
  $('event-next').addEventListener('click', function () { eventPage++; loadActivity(); });
  $('terminal-search-current').addEventListener('click', function () { searchTerminal(1, true); });
  $('terminal-search-boots').addEventListener('click', searchBootLogs);
  $('terminal-search-next').addEventListener('click', function () { searchTerminal(1); });
  $('terminal-search-prev').addEventListener('click', function () { searchTerminal(-1); });
  $('b-serial-size').addEventListener('click', terminalView.syncSerialSize);
  $('b-redraw').addEventListener('click', function () { if (!archives.refreshPreview()) redrawTerminal(); });
  function setDevicePaneCollapsed(collapsed) {
    $('workspace').classList.toggle('pane-collapsed', collapsed);
    var toggle = $('b-device-pane');
    toggle.setAttribute('aria-expanded', String(!collapsed));
    toggle.title = collapsed ? '展开设备列表' : '收起设备列表';
    toggle.setAttribute('aria-label', toggle.title);
    $('device-pane-icon').setAttribute('href', '/static/icons.svg#i-layout-sidebar-left-' + (collapsed ? 'expand' : 'collapse'));
  }
  try { setDevicePaneCollapsed(localStorage.getItem('decklab-pane-collapsed') === '1'); } catch (_) {}
  $('b-device-pane').addEventListener('click', function () {
    var collapsed = !$('workspace').classList.contains('pane-collapsed');
    setDevicePaneCollapsed(collapsed);
    try { localStorage.setItem('decklab-pane-collapsed', collapsed ? '1' : '0'); } catch (_) {}
    resizeTerm();
  });
  $('b-info').addEventListener('click', function () {
    var open = $('detail').classList.toggle('info-open');
    $('b-info').setAttribute('aria-expanded', open ? 'true' : 'false');
    setTimeout(resizeTerm, 0);
  });
  function setTerminalExpanded(expanded) {
    document.body.classList.toggle('terminal-max', expanded);
    $('b-expand-label').textContent = expanded ? '还原' : '放大';
    $('b-expand').title = expanded ? '还原工作台' : '放大终端';
    $('b-expand').setAttribute('aria-pressed', String(expanded));
    $('terminal-expand-icon').setAttribute('href', '/static/icons.svg#i-' + (expanded ? 'arrows-minimize' : 'expand'));
  }
  $('b-expand').addEventListener('click', function () {
    setTerminalExpanded(!document.body.classList.contains('terminal-max'));
    setTimeout(resizeTerm, 0);
  });
  $('terminal-search').addEventListener('input', function () {
    if (terminalView.current) { terminalView.current.searchQuery = ''; terminalView.current.searchMatch = -1; terminalView.current.term.clearSelection(); }
    $('terminal-search-status').textContent = '';
  });
  $('terminal-search').addEventListener('keydown', function (event) {
    if (event.key === 'Enter') {
      if (event.preventDefault) event.preventDefault();
      if (event.ctrlKey || event.metaKey) searchBootLogs();
      else searchTerminal(event.shiftKey ? -1 : 1, true);
    } else if (event.key === 'Escape') {
      if (event.preventDefault) event.preventDefault();
      clearTerminalSearch(true);
    }
  });
  document.addEventListener('keydown', function (event) {
    if (!deviceDirectory.selected || !(event.ctrlKey || event.metaKey) || String(event.key).toLowerCase() !== 'f') return;
    if (event.preventDefault) event.preventDefault();
    $('terminal-search').focus();
    if ($('terminal-search').select) $('terminal-search').select();
  });
  function recordsGroup() {
    return historyTabs.includes(recordsTab) ? 'history' : recordsTab;
  }
  function syncPanelTriggers() {
    Object.keys(panelTriggers).forEach(function (group) {
      var expanded = !$('d-records').hidden && recordsGroup() === group;
      var trigger = $(panelTriggers[group]);
      trigger.setAttribute('aria-expanded', String(expanded));
      trigger.setAttribute('aria-pressed', String(expanded));
    });
  }
  function setRecordsTab(name) {
    recordsTab = name;
    var history = recordsGroup() === 'history';
    $('history-tabs').hidden = !history;
    $('records-heading').hidden = history;
    $('records-heading').textContent = toolPanels[name] || '';
    $('task-refresh').hidden = name !== 'tasks';
    historyTabs.forEach(function (tab) {
      var selected = tab === name, button = $('record-tab-' + tab);
      button.classList.toggle('on', selected);
      button.setAttribute('aria-selected', String(selected));
      button.tabIndex = selected ? 0 : -1;
    });
    historyTabs.concat(Object.keys(toolPanels)).forEach(function (tab) {
      $('record-panel-' + tab).hidden = tab !== name;
    });
    $('d-records').scrollTop = 0;
    syncPanelTriggers();
    if (name === 'logs') loadLogs();
    if (name === 'sessions' || name === 'events') loadActivity();
    if (name === 'tasks') taskUI.refresh();
    if (name === 'usage') updateUsageHistory(deviceDirectory.find(deviceDirectory.selected));
    if (name === 'inputs' && terminalView.current) {
      renderCommandNav(terminalView.current);
      loadCommandHistory(0);
    }
    if (name === 'commands') loadCommands(true);
  }
  function setRecordsOpen(open) {
    if (open && $('d-records').hidden) document.dispatchEvent(new Event('decklab:before-sidebar-open'));
    $('d-records').hidden = !open;
    $('console-layout').classList.toggle('records-open', open);
    if (open) setRecordsTab(recordsTab);
    else syncPanelTriggers();
  }
  var recordsResize = $('records-resize'), recordsLayout = $('console-layout');
  var recordsWidthKey = 'decklab-records-width', recordsDrag = null;
  function recordsWidthLimit() {
    return Math.max(300, Math.floor(recordsLayout.clientWidth - 260));
  }
  function setRecordsWidth(width) {
    var limit = recordsWidthLimit();
    width = Math.round(Math.max(300, Math.min(limit, width)));
    recordsLayout.style.setProperty('--records-width', width + 'px');
    recordsResize.setAttribute('aria-valuemin', '300');
    recordsResize.setAttribute('aria-valuemax', String(limit));
    recordsResize.setAttribute('aria-valuenow', String(width));
    return width;
  }
  function saveRecordsWidth(width) {
    try { localStorage.setItem(recordsWidthKey, String(width)); } catch (_) {}
  }
  try {
    var savedRecordsWidth = Number(localStorage.getItem(recordsWidthKey));
    if (savedRecordsWidth >= 300 && Number.isFinite(savedRecordsWidth)) {
      recordsLayout.style.setProperty('--records-width', savedRecordsWidth + 'px');
    }
  } catch (_) {}
  recordsResize.addEventListener('focus', function () {
    recordsResize.setAttribute('aria-valuemin', '300');
    recordsResize.setAttribute('aria-valuemax', String(recordsWidthLimit()));
    recordsResize.setAttribute('aria-valuenow', String($('d-records').offsetWidth));
  });
  recordsResize.addEventListener('pointerdown', function (event) {
    if (event.button !== 0 || recordsDrag) return;
    recordsDrag = {id:event.pointerId, x:event.clientX, width:$('d-records').offsetWidth};
    recordsResize.setPointerCapture(event.pointerId);
    recordsResize.classList.toggle('dragging', true);
    event.preventDefault();
  });
  recordsResize.addEventListener('pointermove', function (event) {
    if (recordsDrag?.id !== event.pointerId) return;
    recordsDrag.lastWidth = setRecordsWidth(recordsDrag.width + recordsDrag.x - event.clientX);
  });
  function endRecordsResize(event) {
    if (recordsDrag?.id !== event.pointerId) return;
    if (event.type === 'pointerup' && recordsDrag.lastWidth) saveRecordsWidth(recordsDrag.lastWidth);
    recordsDrag = null;
    recordsResize.classList.toggle('dragging', false);
  }
  ['pointerup', 'pointercancel', 'lostpointercapture'].forEach(function (type) {
    recordsResize.addEventListener(type, endRecordsResize);
  });
  recordsResize.addEventListener('keydown', function (event) {
    var width = $('d-records').offsetWidth;
    if (event.key === 'ArrowLeft') width += 32;
    else if (event.key === 'ArrowRight') width -= 32;
    else if (event.key === 'Home') width = 300;
    else if (event.key === 'End') width = recordsWidthLimit();
    else return;
    event.preventDefault();
    saveRecordsWidth(setRecordsWidth(width));
  });
  function toggleRecordsTab(name) {
    if (!$('d-records').hidden && (recordsTab === name || (name === 'logs' && recordsGroup() === 'history'))) {
      setRecordsOpen(false);
    } else {
      recordsTab = name;
      setRecordsOpen(true);
    }
  }
  function updateUsageHistory(board) {
    if ($('d-records').hidden || recordsTab !== 'usage') return;
    deviceDirectory.renderUsageHistory(board);
  }
  historyTabs.forEach(function (tab, index) {
    var button = $('record-tab-' + tab);
    button.addEventListener('click', function () { setRecordsTab(tab); });
    button.addEventListener('keydown', function (event) {
      var next;
      if (event.key === 'Home') next = historyTabs[0];
      else if (event.key === 'End') next = historyTabs[historyTabs.length - 1];
      else if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
        var offset = event.key === 'ArrowRight' ? 1 : -1;
        next = historyTabs[(index + offset + historyTabs.length) % historyTabs.length];
      } else return;
      event.preventDefault();
      setRecordsTab(next);
      $('record-tab-' + next).focus();
    });
  });
  $('b-commands').addEventListener('click', function () { toggleRecordsTab('commands'); });
  $('b-command-nav').addEventListener('click', function () {
    toggleRecordsTab('inputs');
  });
  $('b-file-transfer').addEventListener('click', function () {
    if (!deviceDirectory.selected) return;
    var selected = deviceDirectory.items.filter(function (device) { return device.key === deviceDirectory.selected; })[0];
    if (selected) DeckLabFileTransfer.open(selected, deviceDirectory.items);
  });
  [
    ['b-flash', 'b-flash-discover', 'normal'],
    ['b-device-fast-flash', 'b-fast-flash', 'fast'],
    ['b-device-ram-boot', 'b-ram-boot', 'ram']
  ].forEach(function ([deviceButton, homeButton, operation]) {
    $(deviceButton).addEventListener('click', function () {
      var selected = deviceDirectory.find(deviceDirectory.selected);
      if (selected && flashing) flashing.open(selected, null, false, operation);
    });
    $(homeButton).addEventListener('click', function () {
      if (flashing) flashing.open(null, null, true, operation);
    });
  });
  $('b-boot-compare').addEventListener('click', function () {
    if (!deviceDirectory.selected) return;
    var selected = deviceDirectory.items.filter(function (device) { return device.key === deviceDirectory.selected; })[0];
    if (selected) DeckLabBootCompare.open(selected, deviceDirectory.items);
  });
  [-1, 1].forEach(function (step) {
    $('command-nav-' + (step < 0 ? 'prev' : 'next')).addEventListener('click', function () {
      var ctx = terminalView.current;
      if (!isCurrent(ctx)) return;
      renderCommandNav(ctx);
      if (!ctx.navEntries.length) return;
      var current = ctx.navSelected;
      if (current < 0) {
        var active = ctx.term.buffer.active;
        var visible = (active.viewportY || 0) + ctx.term.rows / 2;
        current = ctx.navEntries.findIndex(function (entry) { return entry.row >= visible; });
        if (current < 0) current = ctx.navEntries.length - 1;
        current -= step;
      }
      jumpToCommand(ctx, Math.max(0, Math.min(ctx.navEntries.length - 1, current + step)));
    });
  });
  $('b-tasks').addEventListener('click', function () { toggleRecordsTab('tasks'); });
  $('b-usage').addEventListener('click', function () { toggleRecordsTab('usage'); });
  $('b-records').addEventListener('click', function () { toggleRecordsTab('logs'); });
  $('b-records-close').addEventListener('click', function () {
    var group = recordsGroup();
    setRecordsOpen(false);
    $(['inputs', 'commands', 'usage'].includes(group) ? 'terminal-tools-trigger' : panelTriggers[group]).focus();
  });
  /* ---------- 动作 ---------- */
  $('b-send').addEventListener('click', function () {
    var v = $('d-in').value; if (!v || !deviceDirectory.selected) return;
    send(v + '\r'); $('d-in').value = '';
  });
  $('d-in').addEventListener('keydown', function (e) {
    if (e.key === 'Enter') { e.preventDefault(); $('b-send').click(); }
  });
  $('b-cr').addEventListener('click', function () { if (deviceDirectory.selected) send('\r'); });
  $('b-ctrlc').addEventListener('click', function () { if (deviceDirectory.selected) send('\x03'); });
  $('b-takeover').addEventListener('click', function () {
    var ctx = terminalView.current;
    if (!isCurrent(ctx) || !ctx.canTakeover || ctx.controlPending) return;
    fetch('/api/session-takeover', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: ctx.key, serial: ctx.serial, sid: ctx.sid, actor: 'web' }) })
      .then(function (response) { return response.json(); })
      .then(function (result) {
        if (!isCurrent(ctx)) return;
        if (!result.ok) throw new Error(sessionActionError(result));
        terminalView.updateState(ctx, result);
        if (typeof result.terminal_writable !== 'boolean') {
          ctx.readonly = false; ctx.canTakeover = false;
        }
        takenOver[ctx.sid] = !ctx.readonly;
        setInputMode(ctx);
        renderTabs();
        terminalView.resize();
        $('d-status').textContent = (ctx.kind === 'adb' ? '已接管 ADB 输入' : '已接管 SSH 输入') + '，输入和输出继续记录';
      }).catch(function (error) {
        if (isCurrent(ctx)) $('d-status').textContent = ' 介入失败：' + error.message;
      });
  });
  $('b-release-session').addEventListener('click', async function () {
    var ctx = terminalView.current;
    if (!isCurrent(ctx) || ctx.controlPending || !ctx.releaseSupported
        || !ownsTerminalControl(ctx.sessionController)) return;
    ctx.controlPending = true;
    ctx.inputQueue = [];
    setInputMode(ctx);
    try {
      var response = await fetch('/api/session-release', {method:'POST', headers:{'Content-Type':'application/json'},
        body:JSON.stringify({key:ctx.key, serial:ctx.serial, connection_id:ctx.connectionId, sid:ctx.sid,
          control_revision:ctx.controllerRevision})});
      var result = await response.json();
      if (!isCurrent(ctx)) return;
      if (!result.ok) {
        loadSessions();
        throw new Error(sessionActionError(result));
      }
      takenOver[ctx.sid] = false;
      terminalView.updateState(ctx, result);
      renderTabs();
      var controller = result.terminal_state?.controller;
      $('d-status').textContent = controller ? '已交还输入控制权 · ' + terminalControllerName(controller) : '已释放终端控制权';
    } catch (error) {
      if (isCurrent(ctx)) $('d-status').textContent = error.message;
    } finally {
      ctx.controlPending = false;
      if (isCurrent(ctx)) setInputMode(ctx);
    }
  });
  $('d-name').addEventListener('click', function () {
    var ctx = terminalView.current;
    if (!isCurrent(ctx)) return;
    var cur = $('d-name').textContent;
    var prompt = ctx.serial ? '修改设备标签（日志目录仍为设备序列号）'
      : '修改串口标签（1–64 位字母、数字、点、下划线或连字符，不改变设备身份）';
    var v = window.prompt(window.DeckLabI18n ? window.DeckLabI18n.translate(prompt) : prompt, cur);
    if (!v || !isCurrent(ctx)) return;
    fetch('/api/label', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: ctx.key, serial: ctx.serial, connection_id: ctx.connectionId, label: v }) })
      .then(function (r) { return r.json(); })
      .then(function (d) {
        if (!isCurrent(ctx)) return;
        if (d.ok) {
          if (!ctx.serial && !d.serial) {
            $('d-name').textContent = d.label;
            var pending = deviceDirectory.find(ctx.key);
            if (pending) { pending.label = d.label; pending.attachment_label = d.attachment_label || d.label; }
          } else adoptKey(ctx, d.device_key || d.label, d.serial);
          pollDevices();
        }
        else $('d-status').textContent = ' 改名失败：' + (d.error || '');
      }).catch(function (e) {
        if (isCurrent(ctx)) $('d-status').textContent = ' 改名失败：' + e.message;
      });
  });
  $('b-switch').addEventListener('click', function () {
    var ctx = terminalView.current;
    if (!isCurrent(ctx) || !ctx.serial) return;
    var question = '确认换板？当前板卡的串口和刷机关联将解除。';
    var board = $('d-name').textContent + ' · SN ' + ctx.serial;
    if (!window.confirm((window.DeckLabI18n ? window.DeckLabI18n.translate(question) : question) + '\n' + board)
        || !isCurrent(ctx)) return;
    $('d-status').textContent = ' 正在解除串口和刷机关联…';
    fetch('/api/switch-mode', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: ctx.key, serial: ctx.serial, connection_id: ctx.connectionId, actor: 'web' }) })
      .then(function (r) { return r.json(); })
      .then(function (d) {
        if (!isCurrent(ctx)) return;
        if (!d.ok) { $('d-status').textContent = ' 进入换板模式失败：' + (d.error || ''); return; }
        adoptKey(ctx, d.device_key, '', d.connection_id);
        if (terminalView.current) $('d-status').textContent = ' 串口和刷机关联已解除。接好新板后可绑定控制槽位，或启动到登录提示后自动识别';
        pollDevices();
      }).catch(function (e) {
        if (isCurrent(ctx)) $('d-status').textContent = ' 进入换板模式失败：' + e.message;
      });
  });
  $('b-rescue').addEventListener('click', function () { doRescue(); });

  function recoverBoardInput(ctx) {
    if (!boardRecoveryAuthorized || !ctx.serial || ctx.ownerPending) return;
    var serial = ctx.serial;
    var expectedOwner = ctx.inputOwner;
    function current() { return isCurrent(ctx) && ctx.sid === 'serial' && ctx.serial === serial; }
    function message(text) { return window.DeckLabI18n ? window.DeckLabI18n.translate(text) : text; }
    ctx.ownerPending = true;
    deviceDirectory.advanceOwnership();
    setInputMode(ctx);
    fetch('/api/input-owner?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(serial), {cache: 'no-store'})
      .then(function (response) { return response.json().then(function (result) {
        if (!response.ok || !Object.prototype.hasOwnProperty.call(result, 'input_owner')) {
          throw new Error(result.error || '无法核对当前执行占用；原占用仍保留');
        }
        return result;
      }); }).then(function (result) {
        if (!current()) return;
        var owner = result.input_owner;
        if (!owner || owner.scope !== 'board') {
          updateInputOwner(ctx, owner);
          var board = deviceDirectory.find(ctx.key);
          if (board) board.input_owner = owner;
          $('d-status').textContent = '执行占用已变化，请核对当前状态后再操作';
          return;
        }
        if (owner.serial !== serial || typeof owner.id !== 'string' || !owner.id
            || !Number.isSafeInteger(owner.generation) || owner.generation < 1
            || ['active', 'recovery'].indexOf(owner.state) < 0) {
          throw new Error('执行占用回执无效；原占用仍保留');
        }
        updateInputOwner(ctx, owner);
        var board = deviceDirectory.find(ctx.key);
        if (board) board.input_owner = owner;
        if (!expectedOwner || expectedOwner.id !== owner.id || expectedOwner.generation !== owner.generation) {
          $('d-status').textContent = '执行占用已变化，请核对当前状态后再操作';
          return;
        }
        var confirmation = message('仅在已独立确认原任务和外部执行进程停止后恢复。恢复不代表操作成功，也不会回滚板卡改动。是否确认已停止？')
          + '\n' + message('占用者：') + owner.actor + '\n' + message('状态：')
          + message(owner.state === 'recovery' ? '待恢复' : '活动占用') + '\n' + message('占用代次：') + owner.generation;
        if (!window.confirm(confirmation)) {
          $('d-status').textContent = '未确认原执行停止，执行占用仍保留';
          return;
        }
        var reason = window.prompt(message('填写已确认原执行停止的核查说明（必填）'), '');
        if (!current()) return;
        if (typeof reason !== 'string' || !reason.trim()) {
          $('d-status').textContent = '未填写停止核查说明，执行占用仍保留';
          return;
        }
        return fetch('/api/input-release', {method: 'POST', headers: {'Content-Type': 'application/json'},
          body: JSON.stringify({key: ctx.key, serial: serial, actor: 'web', scope: 'board',
            expected_generation: owner.generation, process_stopped_confirmed: true, reason: reason.trim()})})
          .then(function (response) { return response.json().then(function (released) {
            if (!current()) return;
            if (!response.ok || !released.ok || released.input_owner !== null) {
              if (response.status === 403) throw new Error('需要主访问身份恢复执行占用；当前占用仍保留');
              throw new Error((released.error || '恢复尚未确认') + '；执行占用仍保留');
            }
            deviceDirectory.advanceOwnership();
            updateInputOwner(ctx, null);
            var board = deviceDirectory.find(ctx.key);
            if (board) board.input_owner = null;
            $('d-status').textContent = '已人工恢复执行占用；原任务结果保持不变';
          }); });
      }).catch(function (error) {
        if (current()) $('d-status').textContent = error.message
          + (error.message.indexOf('占用仍保留') >= 0 ? '' : '；执行占用仍保留') + '；请先查询原操作，不重复恢复';
      }).finally(function () {
        ctx.ownerPending = false;
        if (current()) setInputMode(ctx);
      });
  }

  $('b-input-owner').addEventListener('click', function () {
    var ctx = terminalView.current;
    if (!isCurrent(ctx) || ctx.sid !== 'serial') return;
    var owner = ctx.inputOwner;
    if (owner && owner.scope === 'board') { recoverBoardInput(ctx); return; }
    var release = ownsInput(owner);
    var payload = { key: ctx.key, serial: ctx.serial, actor: 'web' };
    if (release) payload.id = owner.id;
    else payload.takeover = !!owner;
    ctx.ownerPending = true;
    deviceDirectory.advanceOwnership();
    $('b-input-owner').disabled = true;
    fetch('/api/' + (release ? 'input-release' : 'input-claim'), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    }).then(function (r) { return r.json(); }).then(function (result) {
      if (!isCurrent(ctx)) return;
      if (!result.ok) { $('d-status').textContent = result.error || '输入占用操作失败'; return; }
      deviceDirectory.advanceOwnership();
      updateInputOwner(ctx, result.input_owner);
      var board = deviceDirectory.items.find(function (entry) { return entry.key === ctx.key; });
      if (board) board.input_owner = result.input_owner;
      $('d-status').textContent = release ? (result.input_owner
        ? '已交还串口输入 · ' + terminalControllerName(result.input_owner) : '已恢复共享串口输入')
        : '已占用串口输入；其他人仍可查看输出';
    }).catch(function (error) {
      if (isCurrent(ctx)) $('d-status').textContent = error.message;
    }).finally(function () {
      ctx.ownerPending = false;
      if (isCurrent(ctx)) $('b-input-owner').disabled = false;
    });
  });

  /* ---------- 识别设备 / 一键开 SSH ---------- */
  var probeEditor = null;
  function closeProbeSettings() {
    probeEditor = null;
    if ($('probe-settings-dialog').open) $('probe-settings-dialog').close();
  }
  function probeSettingsCurrent(state) {
    if (!state || !isCurrent(state.ctx) || state.ctx.connectionId !== state.connectionId) return false;
    var board = deviceDirectory.find(state.ctx.key);
    return !!board && board.alive && board.connection_id === state.connectionId;
  }
  function checkProbeSettings() {
    if (probeEditor && !probeSettingsCurrent(probeEditor)) closeProbeSettings();
  }
  function updateProbeCommand() {
    if (!probeEditor) return;
    var mode = $('probe-settings-mode').value;
    var command = $('probe-settings-command');
    var builtin = mode === 'linux';
    $('probe-settings-login').hidden = mode === 'manual';
    $('probe-settings-default').hidden = !builtin;
    $('probe-settings-command-field').hidden = mode !== 'custom';
    $('probe-settings-custom-help').hidden = mode !== 'custom';
    var families = {debian:'Debian', bianbu:'Bianbu', buildroot:'Buildroot'};
    var family = families[probeEditor.loginFamily];
    var labels = {Debian:'自动登录按 Debian 的默认账号处理。', Bianbu:'自动登录按 Bianbu 的默认账号处理。',
                  Buildroot:'自动登录按 Buildroot 的默认账号处理。'};
    $('probe-settings-os').textContent = ({Debian:'当前识别为 Debian', Bianbu:'当前识别为 Bianbu',
      Buildroot:'当前识别为 Buildroot'})[family] || '当前系统类型待识别';
    $('probe-settings-login-policy').textContent = probeEditor.loginOverride
      ? '自动登录使用已配置的串口凭据。'
      : labels[family] || '自动登录会先根据启动输出判断系统。';
    $('probe-settings-default-command').textContent = probeEditor.defaultCommand;
    command.readOnly = mode !== 'custom';
    command.disabled = mode === 'manual';
    command.value = mode === 'linux' ? probeEditor.defaultCommand
      : mode === 'custom' ? probeEditor.customCommand : '';
    $('probe-settings-save').disabled = !probeSettingsCurrent(probeEditor) || probeEditor.saving
      || (mode === 'custom' && !command.value.trim());
  }
  $('b-probe-settings').addEventListener('click', function () {
    var ctx = terminalView.current, board = ctx && deviceDirectory.find(ctx.key);
    if (!isCurrent(ctx) || !board || !board.alive || !board.connection_id) {
      $('d-status').textContent = ' 当前连接不可用，请刷新设备列表后重试'; return;
    }
    var state = probeEditor = { ctx: ctx, connectionId: board.connection_id,
      defaultCommand: '', customCommand: '', saving: false };
    $('probe-settings-target').textContent = board.dev || board.by_path || board.key;
    $('probe-settings-mode').disabled = true;
    $('probe-settings-command').value = '';
    $('probe-settings-command').readOnly = true;
    $('probe-settings-login').hidden = true;
    $('probe-settings-default').hidden = true;
    $('probe-settings-command-field').hidden = true;
    $('probe-settings-custom-help').hidden = true;
    $('probe-settings-save').disabled = true;
    $('probe-settings-status').textContent = '正在读取探测设置…';
    $('probe-settings-dialog').showModal();
    fetch('/api/probe-settings?key=' + encodeURIComponent(ctx.key) + '&connection_id='
      + encodeURIComponent(state.connectionId), { cache: 'no-store' })
      .then(function (response) { return response.json().then(function (result) {
        if (!response.ok) throw new Error(result.error || '读取探测设置失败');
        return result;
      }); })
      .then(function (result) {
        if (probeEditor !== state || !probeSettingsCurrent(state)) return;
        state.defaultCommand = result.default_command || '';
        state.customCommand = result.command || '';
        state.loginFamily = result.login_os_family;
        state.loginOverride = result.console_login_override === true;
        $('probe-settings-mode').value = result.mode || 'linux';
        $('probe-settings-mode').disabled = false;
        $('probe-settings-status').textContent = '';
        updateProbeCommand();
      }).catch(function (error) {
        if (probeEditor === state && probeSettingsCurrent(state)) $('probe-settings-status').textContent = error.message;
      });
  });
  $('probe-settings-mode').addEventListener('change', updateProbeCommand);
  $('probe-settings-command').addEventListener('input', function () {
    if (!probeEditor || $('probe-settings-mode').value !== 'custom') return;
    probeEditor.customCommand = $('probe-settings-command').value;
    $('probe-settings-save').disabled = !probeSettingsCurrent(probeEditor) || probeEditor.saving
      || !probeEditor.customCommand.trim();
  });
  $('probe-settings-close').addEventListener('click', closeProbeSettings);
  $('probe-settings-dialog').addEventListener('close', function () { probeEditor = null; });
  $('probe-settings-save').addEventListener('click', function () {
    var state = probeEditor;
    if (!probeSettingsCurrent(state) || state.saving || $('probe-settings-save').disabled) return;
    var mode = $('probe-settings-mode').value;
    var command = mode === 'custom' ? $('probe-settings-command').value : '';
    state.saving = true;
    $('probe-settings-save').disabled = true;
    $('probe-settings-mode').disabled = true;
    $('probe-settings-command').disabled = true;
    $('probe-settings-status').textContent = '正在保存探测设置…';
    fetch('/api/probe-settings', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: state.ctx.key, connection_id: state.connectionId, mode: mode, command: command }) })
      .then(function (response) { return response.json().then(function (result) {
        if (!response.ok || result.ok === false) throw new Error(result.error || '保存探测设置失败');
        return result;
      }); })
      .then(function () {
        if (probeEditor !== state || !probeSettingsCurrent(state)) return;
        $('probe-settings-status').textContent = '已保存；识别设备时使用此设置';
        pollDevices();
      }).catch(function (error) {
        if (probeEditor === state && probeSettingsCurrent(state)) $('probe-settings-status').textContent = error.message;
      }).finally(function () {
        state.saving = false;
        if (probeEditor !== state || !probeSettingsCurrent(state)) return;
        $('probe-settings-mode').disabled = false;
        updateProbeCommand();
      });
  });
  function renderInfo(info, board) {
    if (boardControl) boardControl.refresh(terminalView.current);
    if (desktop) desktop.refresh(terminalView.current);
    var box = $('d-info');
    info = info || {};
    var selected = board || (terminalView.current && deviceDirectory.find(terminalView.current.key));
    var wiring = deviceDirectory.renderWiring(selected);
    var links = window.DeckLabBoardLinks.render(selected && selected.links);
    if (!links && !wiring && !info.serial && !info.hostname && !(info.ips || []).length && !info.raw) {
      box.hidden = true; $('b-info').disabled = true; return;
    }
    box.hidden = false; $('b-info').disabled = false;
    box.textContent = '';
    if (wiring) {
      var connections = document.createElement('div');
      connections.className = 'device-info-wiring';
      connections.appendChild(wiring);
      box.appendChild(connections);
    }
    if (links) box.appendChild(links);
    var sources = { 'eeprom-onie': '板载 EEPROM（ONIE TLV 0x23）',
      'uboot-injected': '板载 EEPROM（U-Boot 注入）',
      'usb-link': 'USB 刷机线配对（编号由 USB 读取）',
      'soc-sysfs': 'SoC / eFuse（内核只读接口）', 'device-tree': '开发板固件',
      'boot-marker': '/boot 软件标记（随系统文件保留）',
      'verified-correction': '管理员核实并更正', 'verified-manual': '管理员核实' };
    [[info.identity_status === 'confirmed' ? '板卡序列号' : '候选身份编号', info.serial, true],
     ['身份来源', sources[info.serial_source] || '', false],
     ['身份状态', !info.serial ? '' : info.identity_status === 'confirmed' ? '已确认'
       : '待确认（直接读取 EEPROM 或匹配厂商固件约定后自动确认）', false],
     ['固件原始编号', info.reported_serial && info.reported_serial !== info.serial ? info.reported_serial : '', false],
     ['主机名', info.hostname, false],
     ['IP', (info.ips || []).join('   '), false], ['sshd', info.sshd, false],
     ['识别时间', info.ts ? new Date(info.ts * 1000).toLocaleString('zh-CN') : '', false],
     ['最近探测输出', info.raw || '', false]
    ].forEach(function (r) {
      if (!r[1]) return;
      var d = document.createElement('div');
      var k = document.createElement('span'); k.className = 'k'; k.textContent = r[0];
      var v = document.createElement('span'); v.className = 'v' + (r[2] ? ' hi' : '');
      if (r[0] === '最近探测输出') v.style.whiteSpace = 'pre-wrap';
      if (['身份来源', '身份状态', '识别时间'].indexOf(r[0]) < 0) v.dataset.i18nIgnore = '';
      v.textContent = r[1];
      d.appendChild(k); d.appendChild(v);
      box.appendChild(d);
    });
  }
  var identityAssociation = null;
  function closeIdentityAssociation() {
    identityAssociation = null;
    var dialog = $('identity-association-dialog');
    if (dialog.open) dialog.close();
  }
  function associationIsCurrent(state) {
    if (!state || !isCurrent(state.ctx) || state.ctx.connectionId !== state.offer.connection_id) return false;
    var board = deviceDirectory.find(state.ctx.key);
    return !!board && board.connection_id === state.offer.connection_id && !board.serial;
  }
  function checkIdentityAssociation() {
    if (identityAssociation && !associationIsCurrent(identityAssociation)) closeIdentityAssociation();
  }
  function updateIdentityAssociation() {
    $('ia-confirm').disabled = !associationIsCurrent(identityAssociation)
      || !$('ia-verified').checked || !$('ia-reason').value.trim();
  }
  function cancelIdentityAssociation() {
    var state = identityAssociation;
    closeIdentityAssociation();
    if (associationIsCurrent(state)) $('d-status').textContent = ' 已取消关联，设备保持待识别';
  }
  function openIdentityAssociation(ctx, offer) {
    closeIdentityAssociation();
    var state = { ctx: ctx, offer: offer };
    if (!offer || !offer.nonce || !offer.serial || !offer.connection_id || !associationIsCurrent(state)) return false;
    identityAssociation = state;
    var board = deviceDirectory.find(ctx.key);
    $('ia-port').textContent = board.dev || board.by_path || ctx.key;
    $('ia-board').textContent = offer.label + (offer.hostname && offer.hostname !== offer.label ? ' · ' + offer.hostname : '');
    $('ia-serial').textContent = offer.serial;
    $('ia-last').textContent = (offer.last_seen ? new Date(offer.last_seen * 1000).toLocaleString() : '—')
      + ' · ' + (offer.last_dev || offer.last_path || '—');
    $('ia-verified').checked = false;
    $('ia-reason').value = '';
    $('ia-status').textContent = '';
    updateIdentityAssociation();
    $('identity-association-dialog').showModal();
    $('ia-cancel').focus();
    $('d-status').textContent = ' 请核实后确认关联已有档案';
    return true;
  }
  ['ia-close', 'ia-cancel'].forEach(function (id) {
    $(id).addEventListener('click', cancelIdentityAssociation);
  });
  $('identity-association-dialog').addEventListener('cancel', cancelIdentityAssociation);
  $('identity-association-dialog').addEventListener('close', function () {
    if (!$('identity-association-dialog').open) identityAssociation = null;
  });
  $('ia-verified').addEventListener('change', updateIdentityAssociation);
  $('ia-reason').addEventListener('input', updateIdentityAssociation);
  $('ia-confirm').addEventListener('click', function () {
    var state = identityAssociation;
    updateIdentityAssociation();
    if ($('ia-confirm').disabled) { checkIdentityAssociation(); return; }
    // Consume the dialog before submission. A lost response never repeats this action.
    var association = { nonce: state.offer.nonce, serial: state.offer.serial, reason: $('ia-reason').value.trim() };
    closeIdentityAssociation();
    postAction('/api/identify', '确认关联并重新识别', state.ctx, { association: association });
  });
  function postAction(path, label, ctx, extra) {
    ctx = ctx || terminalView.current;
    if (!isCurrent(ctx)) return;
    var connection = ctx.connectionId;
    function current() { return isCurrent(ctx) && ctx.connectionId === connection; }
    $('d-status').textContent = ' ' + label + '…（要往板子控制台打字，最多可能等一两分钟）';
    taskUI.run(path.replace('/api/', ''), ctx, extra)
      .then(function (d) {
        if (!current()) return;
        if (!d.ok) { $('d-status').textContent = ' 失败：' + (d.error || ''); return; }
        if (d.serial !== undefined || d.ips !== undefined) {
          if (d.ok && d.device_key) adoptKey(ctx, d.device_key, d.serial);
          renderInfo(d); $('d-status').textContent = d.identified === false
            ? ' 探测完成；尚未绑定设备身份，终端和 AI 共享可继续使用' : ' 识别完成';
        } else {
          $('d-status').textContent = ' 完成：ssh d=' + (d.sshd || '?');
        }
        pollDevices();
      })
      .catch(function (e) {
        if (!current()) return;
        if (!extra && path === '/api/identify' && e.result && e.result.code === 'identity-confirmation-required'
            && openIdentityAssociation(ctx, e.result.identity_confirmation)) return;
        $('d-status').textContent = ' 请求失败：' + e.message;
      });
  }
  $('b-identify').addEventListener('click', function () { postAction('/api/identify', '识别设备'); });
  function doRescue() {
    var ctx = terminalView.current;
    if (!isCurrent(ctx) || ctx.reconnecting) return;
    ctx.reconnecting = true;
    $('b-rescue').disabled = true;
    $('d-status').textContent = ' 正在重新连接串口（USB 软拔插）…';
    fetch('/api/rescue', { method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ key: ctx.key, serial: ctx.serial, mode: 'rebind' }) })
      .then(function (r) { return r.json(); })
      .then(function (d) {
        if (!isCurrent(ctx)) return;
        $('d-status').textContent = ' ' + (d.recovered ? '采集已恢复' :
          (d.ok ? '步骤完成，尚未确认采集恢复' : '自愈失败')) + (d.note ? '：' + d.note : '');
        if (d.hint) { $('d-hint').hidden = false; $('d-hint').textContent = d.hint; }
        else $('d-hint').hidden = true;
        pollDevices();
      })
      .catch(function (e) {
        if (isCurrent(ctx)) $('d-status').textContent = ' 自愈请求失败：' + e.message;
      }).finally(function () {
        ctx.reconnecting = false;
        if (isCurrent(ctx)) $('b-rescue').disabled = false;
      });
  }
  $('d-term').addEventListener('click', function () { if (terminalView.current) terminalView.current.term.focus(); });
  var statusFilters = document.querySelectorAll('.overview button[data-filter]');
  var deviceFilter = $('device-filter');
  var deviceSearch = $('device-search');
  function syncStatusFilters() {
    $('device-clear-filters').hidden = !deviceSearch.value && deviceFilter.value === 'all';
    statusFilters.forEach(function (button) {
      button.setAttribute('aria-pressed', String(deviceFilter.value === button.dataset.filter));
    });
  }
  statusFilters.forEach(function (button) {
    button.addEventListener('click', function () {
      deviceFilter.value = deviceFilter.value === button.dataset.filter ? 'all' : button.dataset.filter;
      deviceFilter.dispatchEvent(new Event('change'));
    });
  });
  $('device-clear-filters').addEventListener('click', function () {
    deviceSearch.value = '';
    deviceFilter.value = 'all';
    deviceFilter.dispatchEvent(new Event('change'));
    deviceSearch.focus();
  });
  deviceSearch.addEventListener('input', syncStatusFilters);
  deviceFilter.addEventListener('change', syncStatusFilters);
  syncStatusFilters();
  function showDirectory() {
    if ($('detail').hidden) { deviceSearch.focus(); return; }
    diagnostics.selectionChanged();
    if (boardControl) boardControl.close();
    if (desktop) desktop.close();
    closeIdentityAssociation(); closeSshCredentials();
    disposeView(); deviceDirectory.selectionChanged(null); $('detail').hidden = true;
    if (window.DeckLabDeviceAgent) window.DeckLabDeviceAgent.selectionChanged();
    $('workspace').classList.toggle('selected', false);
    document.body.classList.toggle('detail-open', false);
    setTerminalExpanded(false);
    markSelected(); pollDevices();
    $('device-search').focus();
  }
  $('b-close').addEventListener('click', showDirectory);
  $('b-home').addEventListener('click', showDirectory);

  window.DeckLabDevices.bindShortcuts($, function (direction, position) {
    if (deviceDirectory.jump(direction, position) && terminalView.current) terminalView.current.term.focus();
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
})();
