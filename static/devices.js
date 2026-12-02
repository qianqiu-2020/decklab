// Device directory, filtering, polling and identity transitions.
(function (global) {
  'use strict';
  function addUsbRate(parent, translate, value, title, override) {
    var tier = value >= 1000 ? ['super', '超高速'] : value >= 480 ? ['high', '高速'] :
      value >= 12 ? ['full', '全速'] : value > 0 ? ['low', '低速'] : ['unknown', '速率未知'];
    var badge = document.createElement('small');
    badge.className = 'usb-topology-link-speed';
    badge.dataset.speedTier = tier[0];
    badge.dataset.i18nIgnore = '';
    var rate = override || (value >= 1000 ? value / 1000 + ' Gb/s' : value > 0 ? value + ' Mb/s' : '');
    badge.textContent = [translate(tier[1]), rate].filter(Boolean).join(' ');
    if (title) badge.title = translate(title);
    parent.appendChild(badge);
  }
  function describeUsbPath(translate, path, windows) {
    var parts = /^([1-9]\d*)-([1-9]\d*(?:\.[1-9]\d*)*)$/.exec(path || '');
    if (!parts) return '';
    var root = translate(windows ? 'USB 控制器' : 'USB 总线') + ' ' + parts[1];
    return [root].concat(parts[2].split('.').map(function (port, depth) {
      return translate(depth ? '集线器端口' : '主机端口') + ' ' + port;
    })).join(' › ');
  }

  function create(options) {
    var $ = options.byId, fetch = options.fetch, ago = options.age;
    var translate = global.DeckLabI18n ? global.DeckLabI18n.translate : function (value) { return value; };
    var selKey = null, lastDevices = [], lastInfoIdentity = '';
    var ownershipRevision = 0, pollSeq = 0, requestedDevice = '';
    var orderStorageKey = 'decklab.device-order.v1', deviceOrder = [], visibleOrder = [];
    var directoryOrder = [], manualOrder = false;
    var cardViews = new WeakMap(), emptyMessage = '';
    var attachmentIds = new WeakMap(), primaryCounts = new Map(), keyCounts = new Map();
    var orderCards = {}, draggedId = '', renderAfterDrag = false;
    var dragPreview = null, dragAnimations = [];
    var press = null, dragLabel = null, suppressClick = false;
    var wiringExpanded = new Set(), wiringChecks = new Map();
    var usageHistoryRequest = null;
    var sampleFormatters, trendColor;
    global.addEventListener('languagechange', function () { sampleFormatters = null; });
    var grid = $('grid'), edgeTimer = null, dragPoint = null;
    function stopEdgeScroll() {
      if (edgeTimer !== null) global.clearInterval(edgeTimer);
      edgeTimer = null; dragPoint = null;
    }
    function edgeStep(position, start, end) {
      var band = Math.min(48, (end - start) / 4);
      var depth = position < start + band ? position - start - band : Math.max(0, position - end + band);
      return band > 0 ? Math.round(24 * Math.max(-1, Math.min(1, depth / band))) : 0;
    }
    function scrollAtEdge() {
      if (!draggedId || !dragPoint) return stopEdgeScroll();
      var rect = grid.getBoundingClientRect(), left = grid.scrollLeft, top = grid.scrollTop;
      var dx = grid.scrollWidth > grid.clientWidth ? edgeStep(dragPoint.clientX, rect.left, rect.left + grid.clientWidth) : 0;
      var dy = grid.scrollHeight > grid.clientHeight ? edgeStep(dragPoint.clientY, rect.top, rect.top + grid.clientHeight) : 0;
      grid.scrollBy(dx, dy);
      if (dx || dy) previewGrid(dragPoint, false);
      if (grid.scrollLeft === left && grid.scrollTop === top) stopEdgeScroll();
    }
    function nearGridEdge(event) {
      var rect = grid.getBoundingClientRect(), x = event.clientX, y = event.clientY;
      var nearVerticalEdge = grid.scrollHeight > grid.clientHeight && x >= rect.left && x <= rect.right
        && y >= rect.top - 32 && y <= rect.bottom + 32;
      var nearHorizontalEdge = grid.scrollWidth > grid.clientWidth && y >= rect.top && y <= rect.bottom
        && x >= rect.left - 32 && x <= rect.right + 32;
      return nearVerticalEdge || nearHorizontalEdge;
    }
    try {
      var savedOrder = JSON.parse(global.localStorage && global.localStorage.getItem(orderStorageKey) || 'null');
      if (savedOrder && savedOrder.version === 1 && Array.isArray(savedOrder.ids)) {
        manualOrder = savedOrder.manual === true;
        deviceOrder = savedOrder.ids.filter(function (id, index, ids) {
          return typeof id === 'string' && id.length <= 2048 && /^(board|port|connection|key|attachment):/.test(id)
            && ids.indexOf(id) === index;
        }).slice(0, 4096);
      }
    } catch (_) { /* Private browsing and damaged preferences do not block devices. */ }
    function readDeviceLink() {
      try {
        var sharedMatch = /^#device=([^&]*)/.exec(global.location?.hash || '');
        requestedDevice = sharedMatch ? decodeURIComponent(sharedMatch[1]) : '';
      } catch (_) { requestedDevice = ''; }
    }
    function openLinkedDevice() {
      if (!requestedDevice) return;
      var matches = lastDevices.filter(function (item) { return item.serial === requestedDevice; });
      var board = matches.length === 1 ? matches[0]
        : lastDevices.find(function (item) { return item.key === requestedDevice; });
      if (board && keyCounts.get(board.key) === 1) options.open(board.key, true);
    }
    readDeviceLink();
    global.addEventListener?.('hashchange', function () {
      readDeviceLink();
      openLinkedDevice();
    });
    $('device-sort').value = manualOrder ? 'manual' : 'status';
    function primaryOrderId(device) {
      return device.serial ? 'board:' + device.serial : device.by_path ? 'port:' + device.by_path
        : device.connection_id ? 'connection:' + device.connection_id : 'key:' + device.key;
    }
    function orderId(device) { return attachmentIds.get(device) || primaryOrderId(device); }
    function indexAttachments(devices) {
      attachmentIds = new WeakMap();
      primaryCounts = new Map();
      keyCounts = new Map();
      devices.forEach(function (d) {
        var id = primaryOrderId(d);
        primaryCounts.set(id, (primaryCounts.get(id) || 0) + 1);
        keyCounts.set(d.key, (keyCounts.get(d.key) || 0) + 1);
      });
      var repeats = new Map();
      devices.forEach(function (d) {
        var id = primaryOrderId(d);
        if (primaryCounts.get(id) < 2) return;
        var attachment = JSON.stringify([id, d.key, d.connection_id, d.by_path, d.dev]);
        var ordinal = repeats.get(attachment) || 0;
        repeats.set(attachment, ordinal + 1);
        attachmentIds.set(d, 'attachment:' + attachment + ':' + ordinal);
      });
    }
    function saveOrder() {
      try {
        if (global.localStorage) global.localStorage.setItem(orderStorageKey,
          JSON.stringify({ version: 1, ids: deviceOrder, manual: manualOrder }));
      } catch (_) { /* The current page still keeps its layout when storage is unavailable. */ }
    }
    function reconcileOrder(devices) {
      var known = new Set(deviceOrder), changed = false;
      // Only a proven live board may adopt its pending attachment's position.
      // An offline archive's last_path is not evidence about the current board.
      devices.forEach(function (device) {
        if (!device.serial || !device.alive || !device.by_path) return;
        var pendingId = 'port:' + device.by_path;
        if (primaryCounts.has(pendingId) || !known.delete(pendingId)) return;
        var position = deviceOrder.indexOf(pendingId);
        var identifiedId = orderId(device);
        if (!known.has(identifiedId)) { deviceOrder[position] = identifiedId; known.add(identifiedId); }
        else deviceOrder.splice(position, 1);
        changed = true;
      });
      devices.forEach(function (device) {
        var id = orderId(device);
        if (known.has(id)) return;
        var base = primaryOrderId(device);
        if (id !== base && known.has(base)) deviceOrder.splice(deviceOrder.indexOf(base), 0, id);
        else {
          deviceOrder.push(id);
          if (id !== base) { deviceOrder.push(base); known.add(base); }
        }
        known.add(id); changed = true;
      });
      if (deviceOrder.length > 4096) {
        var currentIds = new Set(devices.map(orderId)), oldLength = deviceOrder.length;
        deviceOrder = deviceOrder.filter(function (id) { return currentIds.has(id); });
        changed = changed || deviceOrder.length !== oldLength;
      }
      if (changed) saveOrder();
    }
    function focusOrder(id, preventScroll) {
      orderCards[id]?.focus({preventScroll: Boolean(preventScroll)});
    }
    function applyVisibleOrder(next, id) {
      // Start a manual move from the order on screen, including filtered-out
      // rows. Keep saved slots for attachments absent from this poll.
      var visible = new Set(visibleOrder), present = new Set(directoryOrder), cursor = 0;
      var reordered = directoryOrder.map(function (item) { return visible.has(item) ? next[cursor++] : item; });
      cursor = 0;
      deviceOrder = deviceOrder.map(function (item) { return present.has(item) ? reordered[cursor++] : item; });
      manualOrder = true;
      $('device-sort').value = 'manual';
      saveOrder(); renderDevices(lastDevices); focusOrder(id);
    }
    function moveDevice(id, direction) {
      var index = visibleOrder.indexOf(id), target = index + direction;
      if (index < 0 || target < 0 || target >= visibleOrder.length) return;
      var next = visibleOrder.slice(), swapped = next[target];
      next[target] = id; next[index] = swapped;
      applyVisibleOrder(next, id);
    }
    function finishDrag() {
      var id = draggedId;
      stopEdgeScroll(); grid.classList.remove('reordering');
      draggedId = ''; dragPreview = null;
      dragAnimations.forEach(function (animation) { animation.cancel(); }); dragAnimations = [];
      if (renderAfterDrag || id) {
        renderAfterDrag = false; renderDevices(lastDevices); focusOrder(id);
      }
    }
    function previewDrag(card, event, animate) {
      if (!draggedId || card.dataset.orderId === draggedId) return;
      var moving = orderCards[draggedId];
      if (!moving) return;
      var next = (dragPreview || visibleOrder).filter(function (id) { return id !== draggedId; });
      var target = next.indexOf(card.dataset.orderId);
      if (target < 0) return;
      var rect = card.getBoundingClientRect();
      // The sidebar is vertical; overview grids and mobile strips can have
      // several cards on one row. Use the corresponding insertion midpoint.
      var horizontal = visibleOrder.some(function (id) {
        var other = orderCards[id].getBoundingClientRect();
        return id !== card.dataset.orderId && Math.abs(other.top - rect.top) < 2 && Math.abs(other.left - rect.left) > 2;
      });
      var after = horizontal && typeof event.clientX === 'number' && event.clientY >= rect.top && event.clientY <= rect.bottom
        ? event.clientX > rect.left + rect.width / 2 : event.clientY > rect.top + rect.height / 2;
      if (after) target++;
      next.splice(target, 0, draggedId);
      if (JSON.stringify(next) === JSON.stringify(dragPreview || visibleOrder)) return;
      var before = {};
      if (animate !== false) visibleOrder.forEach(function (id) { before[id] = orderCards[id].getBoundingClientRect(); });
      dragAnimations.forEach(function (animation) { animation.cancel(); }); dragAnimations = [];
      var following = next[next.indexOf(draggedId) + 1];
      grid.insertBefore(moving, following ? orderCards[following] : null);
      dragPreview = next;
      if (animate === false || global.matchMedia && global.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
      visibleOrder.forEach(function (id) {
        var node = orderCards[id], end = node.getBoundingClientRect(), start = before[id];
        if (id === draggedId || !node.animate || start.left === end.left && start.top === end.top) return;
        dragAnimations.push(node.animate([
          { transform: 'translate(' + (start.left - end.left) + 'px,' + (start.top - end.top) + 'px)' },
          { transform: 'translate(0,0)' }
        ], { duration: 140, easing: 'cubic-bezier(.2,.7,.2,1)' }));
      });
    }
    function commitDrag() {
      if (!draggedId) return;
      var moving = draggedId, next = (dragPreview || visibleOrder).slice();
      if (JSON.stringify(next) === JSON.stringify(visibleOrder)) { finishDrag(); return; }
      stopEdgeScroll(); grid.classList.remove('reordering');
      draggedId = ''; dragPreview = null; renderAfterDrag = false;
      dragAnimations.forEach(function (animation) { animation.cancel(); }); dragAnimations = [];
      applyVisibleOrder(next, moving);
    }
    function previewGrid(event, animate) {
      if (insideRect(event, orderCards[draggedId].getBoundingClientRect())) return;
      var closest = null, distance = Infinity;
      visibleOrder.forEach(function (id) {
        if (id === draggedId) return;
        var card = orderCards[id], r = card.getBoundingClientRect();
        var dx = Math.max(r.left - event.clientX, 0, event.clientX - r.right);
        var dy = Math.max(r.top - event.clientY, 0, event.clientY - r.bottom);
        if (dx * dx + dy * dy < distance) { closest = card; distance = dx * dx + dy * dy; }
      });
      if (closest) previewDrag(closest, event, animate);
    }
    function insideRect(point, rect) {
      return point.clientX >= rect.left && point.clientX <= rect.right &&
        point.clientY >= rect.top && point.clientY <= rect.bottom;
    }
    function placeDragLabel(point) {
      dragLabel.style.left = Math.max(4, Math.min(point.clientX + 12, global.innerWidth - dragLabel.offsetWidth - 4)) + 'px';
      dragLabel.style.top = Math.max(4, Math.min(point.clientY + 16, global.innerHeight - dragLabel.offsetHeight - 4)) + 'px';
    }
    function startPress(card, point, kind, pointerId) {
      suppressClick = false;
      if (press || visibleOrder.length < 2) return;
      var hold = {kind: kind, pointerId: pointerId, x: point.clientX, y: point.clientY};
      press = hold;
      hold.timer = global.setTimeout(function () {
        if (press !== hold) return;
        draggedId = card.dataset.orderId;
        suppressClick = true;
        grid.classList.toggle('reordering', true);
        card.classList.toggle('order-dragging', true);
        dragLabel = document.createElement('div');
        dragLabel.className = 'device-drag-preview';
        dragLabel.dataset.i18nIgnore = '';
        dragLabel.setAttribute('aria-hidden', 'true');
        dragLabel.textContent = card.dataset.dragLabel;
        document.body.appendChild(dragLabel);
        placeDragLabel({clientX: hold.x, clientY: hold.y});
      }, 350);
    }
    function endPress(point) {
      if (!press) return;
      global.clearTimeout(press.timer);
      press = null;
      if (draggedId) {
        dragLabel.remove(); dragLabel = null;
        if (point && (insideRect(point, grid.getBoundingClientRect()) || nearGridEdge(point))) commitDrag();
        else finishDrag();
      } else if (renderAfterDrag) {
        // Keep the original element until the browser dispatches a tap's click.
        global.setTimeout(function () {
          if (!press && renderAfterDrag) {
            renderAfterDrag = false;
            renderDevices(lastDevices);
          }
        }, 0);
      }
    }
    function movePress(point, event) {
      if (!draggedId) {
        if (Math.hypot(point.clientX - press.x, point.clientY - press.y) > 8) endPress();
        return;
      }
      event.preventDefault();
      placeDragLabel(point);
      if (!insideRect(point, grid.getBoundingClientRect()) && !nearGridEdge(point)) return stopEdgeScroll();
      previewGrid(point);
      dragPoint = {clientX: point.clientX, clientY: point.clientY};
      if (edgeTimer === null && nearGridEdge(point)) edgeTimer = global.setInterval(scrollAtEdge, 24);
    }
    document.addEventListener('pointermove', function (event) {
      if (press?.kind === 'pointer' && press.pointerId === event.pointerId) movePress(event, event);
    });
    document.addEventListener('pointerup', function (event) {
      if (press?.kind === 'pointer' && press.pointerId === event.pointerId) endPress(event);
    });
    document.addEventListener('pointercancel', function (event) {
      if (press?.kind === 'pointer' && press.pointerId === event.pointerId) endPress();
    });
    function continuedTouch(event) {
      return press?.kind === 'touch' && Array.from(event.changedTouches).find(function (touch) {
        return touch.identifier === press.pointerId;
      });
    }
    grid.addEventListener('touchmove', function (event) {
      if (press?.kind === 'touch' && event.touches.length !== 1) return endPress();
      var touch = continuedTouch(event);
      if (touch) movePress(touch, event);
    }, {passive: false});
    grid.addEventListener('touchend', function (event) {
      var touch = continuedTouch(event);
      if (!touch) return;
      if (draggedId) event.preventDefault();
      endPress(touch);
    }, {passive: false});
    grid.addEventListener('touchcancel', function (event) {
      if (continuedTouch(event)) endPress();
    });
    document.addEventListener('keydown', function (event) {
      if (press && event.key === 'Escape') { endPress(); event.preventDefault(); }
    });
    global.addEventListener('blur', function () { endPress(); });
    function orderKeys(event, id) {
      if (event.altKey && (event.key === 'ArrowUp' || event.key === 'ArrowDown')) {
        event.preventDefault(); event.stopPropagation();
        moveDevice(id, event.key === 'ArrowUp' ? -1 : 1);
        return true;
      }
      return false;
    }
    var wiringNames = { serial:'串口', adb:'ADB', flash:'刷机口' };
    var wiringStates = { identified:'串口已识别', unidentified:'串口待识别',
      verified:'已核实', registered:'仅登记', last_verified:'上次核实',
      unverified:'待核实', ambiguous:'检测到多个刷机口' };

    function knownWiringPath(row) {
      return row && row.path && ['identified', 'verified', 'last_verified'].indexOf(row.state) >= 0;
    }

    function renderWiring(device) {
      var wiring = device && device.usb_wiring || {};
      var useAdbDataPort = wiring.adb?.state === 'verified' && wiring.adb.path &&
        !['verified', 'ambiguous'].includes(wiring.flash?.state);
      var kinds = Object.keys(wiringNames).filter(function (kind) {
        return wiring[kind] && !(useAdbDataPort && kind === 'flash');
      });
      if (!kinds.length) return null;
      var id = orderId(device);
      var details = document.createElement('details'); details.className = 'dev-wiring';
      details.open = wiringExpanded.has(id);
      var summary = document.createElement('summary');
      summary.addEventListener('click', function () {
        if (details.open) wiringExpanded.delete(id);
        else wiringExpanded.add(id);
      });
      var title = document.createElement('span'); title.className = 'dev-wiring-title';
      title.textContent = 'USB 接线'; summary.appendChild(title);
      var rows = document.createElement('dl');
      var sharedDataPath = useAdbDataPort || (knownWiringPath(wiring.adb) && knownWiringPath(wiring.flash)
        && wiring.adb.path === wiring.flash.path);
      for (var kind of kinds) {
        var row = wiring[kind], name = wiringNames[kind], state = wiringStates[row.state] || wiringStates.unverified;
        var current = row.state === 'identified' || row.state === 'verified';
        if (!(sharedDataPath && kind === 'flash')) {
          var knownPath = knownWiringPath(row), location = row.path || row.device;
          var tag = document.createElement('span'); tag.className = 'dev-wiring-tag' + (knownPath ? ' verified' : '');
          var tagName = sharedDataPath && kind === 'adb' ? 'ADB / 刷机口' : name;
          var pathState = row.state === 'unverified' ? '未记录位置' : state;
          tag.textContent = [tagName, location, knownPath || current && location ? '' : pathState]
            .filter(Boolean).join(' · ');
          tag.title = tag.textContent;
          summary.appendChild(tag);
        }

        var term = document.createElement('dt');
        term.textContent = useAdbDataPort && kind === 'adb' ? 'ADB / 刷机口' : name;
        rows.appendChild(term);
        var description = document.createElement('dd'); rows.appendChild(description);
        var status = document.createElement('strong');
        if (row.state === 'last_verified') {
          state = kind === 'adb' ? '已记录位置 · 当前 ADB 未核实' : '已记录位置 · 当前下载模式未核实';
        }
        status.textContent = [state, row.device, current && row.mode && row.mode !== 'unknown' && row.mode]
          .filter(Boolean).join(' · ');
        description.appendChild(status);
        var pathText = describeUsbPath(translate, row.path, false);
        if (pathText) {
          var tree = document.createElement('span'); tree.className = 'dev-wiring-path';
          tree.textContent = pathText;
          description.appendChild(tree);
          if (row.speed_mbps > 0) addUsbRate(description, translate, row.speed_mbps, '当前协商速率');
        } else if (current) {
          var unavailable = document.createElement('span');
          unavailable.textContent = '上位机 USB 位置不可用'; description.appendChild(unavailable);
        }
        if (row.attachment) {
          var attachment = document.createElement('code');
          attachment.textContent = row.attachment; description.appendChild(attachment);
        }
      }
      details.appendChild(summary); details.appendChild(rows);
      if (!useAdbDataPort && wiring.flash && wiring.flash.state === 'unverified') {
        var hint = document.createElement('p');
        hint.textContent = '进入下载模式后，在刷机工作区检测并核实刷机口。';
        details.appendChild(hint);
      }
      if (wiring.adb && device.serial && device.connection_id) {
        var buttons = document.createElement('div'); buttons.className = 'dev-wiring-actions';
        var check = wiringChecks.get(device.connection_id);
        var verify = document.createElement('button'); verify.type = 'button';
        verify.disabled = !!(check && check.pending);
        verify.textContent = verify.disabled ? '正在核实 ADB…' : '核实 ADB';
        verify.addEventListener('click', function () { checkAdbWiring(device); });
        buttons.appendChild(verify); details.appendChild(buttons);
        if (check && check.error) {
          var error = document.createElement('p'); error.setAttribute('role', 'status');
          error.textContent = check.error; details.appendChild(error);
        }
      }
      return details;
    }

    function checkAdbWiring(device) {
      var connection = device.connection_id;
      if (wiringChecks.get(connection)?.pending) return;
      function redraw() {
        var selected = lastDevices.find(function (row) { return row.key === selKey && row.connection_id === connection; });
        if (selected) options.renderInfo(selected.info, selected);
      }
      wiringChecks.set(connection, {pending:true});
      redraw();
      fetch('/api/hardware?key=' + encodeURIComponent(device.key) + '&serial=' + encodeURIComponent(device.serial)
        + '&connection_id=' + encodeURIComponent(connection) + '&adb_binding=1', {cache:'no-store'})
        .then(async function (response) {
          var data = await response.json();
          if (!response.ok || data.adb_binding?.connection_id !== connection) {
            throw new Error(data.error || '未能核实 ADB');
          }
          wiringChecks.delete(connection);
          redraw();
          pollDevices();
        }).catch(function (error) {
          if (!lastDevices.some(function (row) { return row.connection_id === connection && row.serial === device.serial; })) return;
          wiringChecks.set(connection, {error: error.message});
          redraw();
        });
    }

    function appendSampleTime(parent, at, archived = false) {
      var date = new Date(at * 1000);
      var stamp = document.createElement('time');
      stamp.dateTime = date.toISOString();
      if (!sampleFormatters) {
        sampleFormatters = {
          clock:new Intl.DateTimeFormat(undefined, {hour:'numeric', minute:'numeric', second:'numeric', hour12:false}),
          day:new Intl.DateTimeFormat(undefined, {month:'2-digit', day:'2-digit'}),
          date:new Intl.DateTimeFormat(undefined, {year:'numeric', month:'2-digit', day:'2-digit'})
        };
      }
      var clock = sampleFormatters.clock.format(date);
      var today = new Date();
      var day = archived && date.toDateString() !== today.toDateString()
        ? (date.getFullYear() !== today.getFullYear() ? sampleFormatters.date : sampleFormatters.day).format(date) : '';
      stamp.textContent = day ? day + ' ' + clock : clock;
      stamp.title = date.toLocaleString();
      parent.appendChild(stamp);
    }
    function placeChildren(parent, nodes) {
      var keep = new Set(nodes);
      Array.from(parent.children).forEach(function (child) { if (!keep.has(child)) child.remove(); });
      nodes.forEach(function (node, index) {
        var before = parent.children[index];
        if (before === node) return;
        var moving = node.parentNode === parent, selection = moving && global.getSelection?.();
        // Chromium preserves focus in moveBefore(), but collapses a selection
        // anchored inside the moved subtree. Keep both ends and its direction.
        var ends = selection && !selection.isCollapsed &&
          (node.contains(selection.anchorNode) || node.contains(selection.focusNode)) &&
          [selection.anchorNode, selection.anchorOffset, selection.focusNode, selection.focusOffset];
        if (moving && parent.moveBefore && parent.isConnected) parent.moveBefore(node, before || null);
        else if (before) parent.insertBefore(node, before);
        else parent.appendChild(node);
        if (ends) selection.setBaseAndExtent(...ends);
      });
    }
    function updateRecentOutput(view, board, today) {
      var rows = (board.recent_output || [{text:board.last_line, at:board.last_rx}]).filter(function (row) {
        return row.text && !/^--- (以下为历史串口日志|历史结束)/.test(row.text);
      }).slice(-3);
      var keys = rows.map(function (row) {
        return JSON.stringify([row.text, row.at, row.archived ? today : '']);
      });
      if (view.lineKeys && keys.length === view.lineKeys.length &&
          keys.every(function (key, index) { return key === view.lineKeys[index]; })) return;
      var activity = view.activity;
      activity.classList.toggle('empty-output', !rows.length);
      if (!rows.length) activity.textContent = '—';
      else {
        if (!view.lineKeys?.length) activity.textContent = '';
        // The two surviving lines of a scrolling three-line preview keep their text nodes.
        var oldKeys = (view.lineKeys || []).slice(), oldLines = Array.from(activity.children);
        var lines = rows.map(function (row, index) {
          var old = oldKeys.indexOf(keys[index]);
          if (old >= 0) { oldKeys[old] = null; return oldLines[old]; }
          var line = document.createElement('div');
          line.className = 'device-output-line';
          if (row.at > 0) appendSampleTime(line, row.at, row.archived);
          var content = document.createElement('span');
          content.textContent = row.text;
          content.title = row.text;
          content.dataset.i18nIgnore = '';
          line.appendChild(content);
          return line;
        });
        placeChildren(activity, lines);
      }
      view.lineKeys = keys;
    }
    function capacity(metric) {
      if (!metric || !Number.isFinite(metric.total_kib) || metric.total_kib <= 0) return '—';
      var amount = metric.total_kib, scale = 1, units = ['KiB', 'MiB', 'GiB', 'TiB'];
      var index = 0;
      while (amount >= 1024 && index < units.length - 1) { amount /= 1024; scale *= 1024; index++; }
      return (metric.used_kib / scale).toFixed(1) + ' / ' + amount.toFixed(1) + ' ' + units[index];
    }
    function usageValue(point, key) {
      return typeof key === 'string' ? point[4]?.[key] : point[key];
    }
    function usageMetrics(usage) {
      function formatCores(used, total) {
        var current = Number.isFinite(used) ?
          used.toLocaleString(undefined, {minimumFractionDigits:1, maximumFractionDigits:2}) : '—';
        return current + ' / ' + total + ' ' + translate('核');
      }
      var cores = usage.cpu_cores;
      var groups = cores?.models || [];
      var metrics = groups.map(function (group) {
        var useAggregate = groups.length === 1 && !Number.isFinite(group.used);
        return [group.name, formatCores(useAggregate ? cores.used : group.used, group.count),
          useAggregate ? 1 : group.name, useAggregate ? usage.cpu : group.percent, !useAggregate];
      });
      if (!metrics.length) {
        var cpu = cores ? formatCores(cores.used, cores.total) : Number.isFinite(usage.cpu) ? usage.cpu + '%' : '—';
        metrics.push(['CPU', cpu, 1, usage.cpu]);
      }
      metrics.push(['内存', capacity(usage.memory), 2, usage.memory?.percent],
        ['磁盘 /', capacity(usage.disk), 3, usage.disk?.percent]);
      return metrics;
    }
    function appendUsageTrend(cell, series, index, metric) {
      function valueAt(point) {
        return usageValue(point, index);
      }
      var end = Date.now() / 1000, start = end - 3600;
      var points = series.filter(function (point) {
        return point[0] >= start && point[0] <= end + 5 && Number.isFinite(valueAt(point));
      });
      if (!points.length) return;
      var chart = document.createElement('canvas');
      chart.className = 'device-usage-trend';
      chart.width = 144;
      chart.height = 38;
      chart.setAttribute('role', 'img');
      chart.setAttribute('aria-label', translate(metric) + ' · ' + translate('近 1 小时'));
      cell.appendChild(chart);
      var context = chart.getContext && chart.getContext('2d');
      if (!context) return;
      if (trendColor === undefined) trendColor = global.getComputedStyle(document.documentElement).getPropertyValue('--accent').trim();
      var values = points.map(valueAt);
      var low = Math.max(0, Math.min.apply(null, values) - 2);
      var high = Math.min(100, Math.max.apply(null, values) + 2);
      chart.title = translate(metric) + ' · ' + translate('近 1 小时') + ' · ' +
        Math.min.apply(null, values) + '–' + Math.max.apply(null, values) + '%';
      context.lineWidth = 2.5;
      context.strokeStyle = context.fillStyle = trendColor;
      context.beginPath();
      var last = 0, x, y, starts = [];
      points.forEach(function (point) {
        x = 3 + (chart.width - 6) * Math.min(1, (point[0] - start) / 3600);
        y = 3 + (chart.height - 6) * (high - valueAt(point)) / (high - low);
        if (point[0] - last > 105) { context.moveTo(x, y); starts.push([x,y]); }
        else context.lineTo(x, y);
        last = point[0];
      });
      context.stroke();
      starts.concat([[x,y]]).forEach(function (position) {
        context.beginPath();
        context.arc(position[0], position[1], 3, 0, Math.PI * 2);
        context.fill();
      });
    }
    function updateBoardUsage(view, board, now, language, lightTheme) {
      var section = view.usage;
      var usage = board.system_usage || {};
      var hasSample = !!(board.alive && usage.sampled_at);
      var stale = hasSample && now / 1000 - usage.sampled_at > 130;
      // The chart is a one-hour window sampled once per minute. A missing new
      // sample must still age out, even while the source snapshot is unchanged.
      var signature = JSON.stringify([!!board.alive, !!board.serial, language, hasSample && usage, stale,
        hasSample && usage.trend?.length ? [Math.floor(now / 60000), lightTheme] : null]);
      if (view.usageSignature === signature) return;
      view.usageSignature = signature;
      Array.from(section.children).forEach(function (node) { if (node !== view.history) node.remove(); });
      // Keep the action attached across fresh samples, including while focused.
      function add(node) { section.insertBefore(node, view.history.parentNode === section ? view.history : null); }
      section.classList.toggle('empty-output', !hasSample);
      section.classList.toggle('device-usage-stale', stale);
      if (board.serial || hasSample) {
        if (view.history.parentNode !== section) section.appendChild(view.history);
      } else if (view.history.parentNode === section) view.history.remove();
      if (!hasSample) {
        var empty = document.createElement('span');
        empty.textContent = board.alive ? '暂无用量数据' : '—';
        add(empty);
        return;
      }
      var values = document.createElement('div');
      values.className = 'device-usage-values';
      var trend = usage.trend || [];
      var metrics = usageMetrics(usage);
      metrics.forEach(function (metric) {
        var cell = document.createElement('div');
        var label = document.createElement('span');
        label.textContent = metric[0];
        var value = document.createElement('strong');
        value.textContent = metric[1];
        if (metric[3] > 80) {
          cell.className = 'device-usage-high';
          value.title = translate('占用率高于 80%');
        }
        if (metric[4] && Number.isFinite(metric[3])) {
          var percent = document.createElement('span');
          percent.className = 'device-usage-percent';
          percent.textContent = ' · ' + metric[3].toLocaleString(undefined, {maximumFractionDigits: 2}) + '%';
          value.appendChild(percent);
        }
        value.dataset.i18nIgnore = '';
        cell.appendChild(label); cell.appendChild(value);
        if (trend.length) appendUsageTrend(cell, trend, metric[2], metric[0]);
        values.appendChild(cell);
      });
      add(values);
      var sample = document.createElement('div');
      sample.className = 'device-usage-sample';
      var caption = document.createElement('small');
      caption.textContent = '采样';
      sample.appendChild(caption);
      appendSampleTime(sample, usage.sampled_at);
      var sourceName = {adb: 'ADB', ssh: 'SSH', serial: '串口'}[usage.source];
      if (sourceName) {
        var source = document.createElement('small');
        source.textContent = sourceName;
        sample.appendChild(source);
      }
      add(sample);
      if (stale) {
        var stale = document.createElement('small');
        stale.textContent = '采样过期';
        sample.appendChild(stale);
      }
    }
    function usageHistoryButton(card) {
      var history = document.createElement('button');
      history.type = 'button'; history.className = 'device-usage-history-link';
      var svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      var use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
      svg.setAttribute('class', 'icon');
      svg.setAttribute('aria-hidden', 'true');
      use.setAttribute('href', '/static/icons.svg#i-cpu-2');
      svg.appendChild(use); history.appendChild(svg);
      var label = document.createElement('span'); label.textContent = '性能历史';
      history.appendChild(label);
      history.addEventListener('click', function (event) {
        event.stopPropagation();
        var board = currentCardBoard(card);
        if (board) options.showUsage?.(board.key);
      });
      return history;
    }
    function plotUsageSamples(samples, start, end, width) {
      var result = [], bucket = -1, first, low, high, last;
      function flush() {
        if (!first) return;
        var points = Array.from(new Set([first, low, high, last])).sort(function (a, b) { return a.time - b.time; });
        result.push.apply(result, points);
      }
      samples.forEach(function (sample) {
        var index = Math.floor(width * (sample.time - start) / (end - start));
        sample.gap = !last || sample.time - last.time > 105;
        if (index !== bucket || sample.gap) {
          flush();
          first = low = high = sample;
          bucket = index;
        }
        if (sample.value < low.value) low = sample;
        if (sample.value > high.value) high = sample;
        last = sample;
      });
      flush();
      return result;
    }
    function drawUsageHistory(chart, samples, start, end, selected) {
      var context = chart.getContext?.('2d');
      if (!context) return;
      var design = global.getComputedStyle(document.documentElement);
      var w = chart.width, h = chart.height, edge = 7;
      var xAt = function (time) { return edge + (w - edge * 2) * (time - start) / (end - start); };
      var yAt = function (percent) { return edge + (h - edge * 2) * (100 - percent) / 100; };
      context.clearRect(0, 0, w, h);
      context.strokeStyle = design.getPropertyValue('--line-strong').trim();
      context.lineWidth = 1;
      context.beginPath();
      [0, 50, 100].forEach(function (percent) {
        context.moveTo(edge, yAt(percent));
        context.lineTo(w - edge, yAt(percent));
      });
      context.stroke();
      context.strokeStyle = context.fillStyle = design.getPropertyValue('--accent').trim();
      context.lineWidth = 2;
      context.beginPath();
      samples.forEach(function (sample) {
        var x = xAt(sample.time), y = yAt(sample.value);
        if (sample.gap) context.moveTo(x, y);
        else context.lineTo(x, y);
      });
      context.stroke();
      samples.forEach(function (sample) {
        context.beginPath();
        context.arc(xAt(sample.time), yAt(sample.value), samples.length > 90 ? 1 : 2, 0, Math.PI * 2);
        context.fill();
      });
      if (!selected) return;
      var x = xAt(selected.time), y = yAt(selected.value);
      context.lineWidth = 1;
      context.beginPath();
      context.moveTo(x, edge);
      context.lineTo(x, h - edge);
      context.stroke();
      context.beginPath();
      context.arc(x, y, 5, 0, Math.PI * 2);
      context.fill();
    }

    function renderUsageHistory(board) {
      var host = $('d-usage-history'), usage = board?.system_usage;
      if (host.dataset.board !== board?.key || host.dataset.serial !== (board?.serial || '')) {
        delete host.dataset.metric;
        delete host.dataset.sampleTime;
        delete host.dataset.showRecords;
        delete host.dataset.recordsOffset;
        delete host.dataset.range;
        usageHistoryRequest = null;
      }
      host.dataset.board = board?.key || '';
      host.dataset.serial = board?.serial || '';
      var windows = {hour: '近 1 小时', day: '近 24 小时', week: '近 7 天'};
      var windowName = host.dataset.range || 'hour';
      var label = windows[windowName];
      var fingerprint = JSON.stringify([board?.key, board?.serial, windowName, usage?.sampled_at, usage?.trend?.[0]?.[0]]);
      if (host.dataset.fingerprint === fingerprint) return;
      host.dataset.fingerprint = fingerprint;
      host.textContent = '';
      function put(parent, tag, text, className) {
        var element = document.createElement(tag);
        if (text) element.textContent = text;
        if (className) element.className = className;
        parent.appendChild(element);
        return element;
      }
      var range = put(host, 'div', '', 'usage-history-range');
      var rangeSelect = put(range, 'select');
      rangeSelect.setAttribute('aria-label', translate('性能历史时间范围'));
      Object.entries(windows).forEach(function (item) {
        put(rangeSelect, 'option', item[1]).value = item[0];
      });
      rangeSelect.value = windowName;
      rangeSelect.disabled = !board?.serial;
      rangeSelect.addEventListener('change', function () {
        host.dataset.range = rangeSelect.value;
        delete host.dataset.sampleTime;
        delete host.dataset.recordsOffset;
        renderUsageHistory(board);
        host.querySelector?.('.usage-history-range select')?.focus();
      });
      put(range, 'small', '保留最近 7 天');
      var end = Math.max(Date.now() / 1000, usage?.sampled_at || 0);
      var start = end - 3600;
      if (board?.serial && (windowName !== 'hour' || !usage?.sampled_at)) {
        if (usageHistoryRequest?.fingerprint !== fingerprint) {
          var request = {fingerprint: fingerprint};
          usageHistoryRequest = request;
          fetch('/api/board-usage-history?key=' + encodeURIComponent(board.key) + '&serial=' +
            encodeURIComponent(board.serial) + '&range=' + windowName, {cache: 'no-store'})
            .then(function (response) {
              if (!response.ok) throw new Error('Performance history unavailable');
              return response.json();
            })
            .then(function (data) { request.data = data; }, function () { request.failed = true; })
            .then(function () {
              if (usageHistoryRequest !== request || host.dataset.fingerprint !== fingerprint) return;
              delete host.dataset.fingerprint;
              renderUsageHistory(board);
            });
        }
        if (usageHistoryRequest.failed) {
          put(host, 'p', '读取性能历史失败。', 'empty-output');
          var retry = put(host, 'button', '重试');
          retry.type = 'button';
          retry.addEventListener('click', function () {
            usageHistoryRequest = null;
            delete host.dataset.fingerprint;
            renderUsageHistory(board);
          });
          return;
        }
        var result = usageHistoryRequest.data;
        if (!result) {
          put(host, 'p', '正在读取性能历史…', 'empty-output').setAttribute('role', 'status');
          return;
        }
        start = result.start; end = result.end; usage = result.usage;
      }
      var trend = (usage?.trend || []).filter(function (point) { return point[0] >= start && point[0] <= end; });
      if (!trend.length) {
        put(host, 'p', '所选时段暂无采样。', 'empty-output');
        return;
      }
      put(host, 'div', trend.length + ' 个采样点', 'usage-sample-count');
      var metrics = usageMetrics(usage);
      if (trend.some(function (point) { return Number.isFinite(point[1]); }) &&
          !metrics.some(function (metric) { return metric[2] === 1; }) &&
          trend.some(function (point) { return Number.isFinite(point[1]) && !point[4]; })) {
        metrics.unshift(['CPU', '', 1]);
      }
      ['X100', 'A100', 'X60'].forEach(function (key) {
        if (!metrics.some(function (metric) { return metric[0] === key; }) &&
            trend.some(function (point) { return Number.isFinite(point[4]?.[key]); })) {
          metrics.unshift([key, '', key]);
        }
      });
      var tabs = put(host, 'div', '', 'usage-metrics');
      tabs.setAttribute('aria-label', '选择性能指标');
      var body = put(host, 'div', '', 'usage-inspector');
      function percent(value) {
        return Number.isFinite(value) ? value.toLocaleString(undefined, {maximumFractionDigits:2}) + '%' : '—';
      }
      function timeLabel(time) {
        var date = new Date(time * 1000);
        var clock = date.toLocaleTimeString(undefined, {hour12:false});
        return windowName === 'hour' ? clock :
          date.toLocaleDateString(undefined, {month:'numeric', day:'numeric'}) + ' ' + clock;
      }
      function selectMetric(key) {
        var metric = metrics.find(function (entry) { return String(entry[2]) === key; });
        host.dataset.metric = key;
        Array.from(tabs.children).forEach(function (button) {
          button.setAttribute('aria-pressed', String(button.dataset.metric === key));
        });
        body.textContent = '';
        var samples = trend.map(function (point) { return {time:point[0], value:usageValue(point, metric[2])}; })
          .filter(function (sample) { return Number.isFinite(sample.value); });
        if (!samples.length) { put(body, 'p', '该指标暂无采样。', 'empty-output'); return; }
        var summary = put(body, 'div', '', 'usage-summary');
        var currentValue = put(summary, 'div', '', 'usage-current');
        put(currentValue, 'span', '所选采样');
        var reading = put(currentValue, 'strong');
        var stamp = put(currentValue, 'time');
        var peak = put(summary, 'div', '', 'usage-peak');
        put(peak, 'span', '时段峰值');
        put(peak, 'strong', percent(Math.max(...samples.map(function (sample) { return sample.value; }))));
        var frame = put(body, 'div', '', 'usage-chart-frame');
        var yAxis = put(frame, 'div', '', 'usage-history-y');
        ['100%', '50%', '0%'].forEach(function (label) { put(yAxis, 'span', label); });
        var chart = put(frame, 'canvas', '', 'usage-history-chart');
        chart.width = 520; chart.height = 170;
        var plot = plotUsageSamples(samples, start, end, 160);
        chart.setAttribute('role', 'img');
        chart.setAttribute('aria-label', translate(metric[0]) + ' · ' + translate(label));
        var xAxis = put(frame, 'div', '', 'usage-history-x');
        [start, (start + end) / 2, end].forEach(function (time) {
          var date = new Date(time * 1000);
          var axisLabel = windowName === 'week' ? date.toLocaleDateString(undefined, {month:'numeric',day:'numeric'}) :
            date.toLocaleTimeString(undefined, {hour:'2-digit',minute:'2-digit',hour12:false});
          put(xAxis, 'time', axisLabel).dateTime = date.toISOString();
        });
        var slider = put(body, 'input', '', 'usage-history-slider');
        slider.type = 'range'; slider.min = '0'; slider.max = String(samples.length - 1); slider.step = '1';
        slider.disabled = samples.length < 2;
        slider.setAttribute('aria-label', '选择采样时间');
        function selectSample(index, remember) {
          var sample = samples[index];
          if (!sample) return;
          if (remember) host.dataset.sampleTime = String(sample.time);
          reading.textContent = percent(sample.value);
          reading.classList.toggle('usage-high', sample.value > 80);
          stamp.dateTime = new Date(sample.time * 1000).toISOString();
          stamp.textContent = timeLabel(sample.time);
          stamp.title = new Date(sample.time * 1000).toLocaleString();
          slider.value = String(index);
          slider.setAttribute('aria-valuetext', stamp.textContent + ' · ' + reading.textContent);
          drawUsageHistory(chart, plot, start, end, sample);
        }
        slider.addEventListener('input', function () { selectSample(Number(slider.value), true); });
        function selectWithPointer(event) {
          var box = chart.getBoundingClientRect();
          if (!box.width) return;
          var ratio = ((event.clientX - box.left) / box.width * chart.width - 7) / (chart.width - 14);
          var time = start + ratio * (end - start);
          var lower = 0, upper = samples.length - 1;
          while (lower < upper) {
            var middle = Math.floor((lower + upper) / 2);
            if (samples[middle].time < time) lower = middle + 1;
            else upper = middle;
          }
          var closest = lower && time - samples[lower - 1].time <= samples[lower].time - time ? lower - 1 : lower;
          if (slider.value !== String(closest)) selectSample(closest, true);
        }
        chart.addEventListener('pointermove', function (event) { if (event.pointerType !== 'touch') selectWithPointer(event); });
        chart.addEventListener('click', selectWithPointer);
        var previous = samples.findIndex(function (sample) { return String(sample.time) === host.dataset.sampleTime; });
        selectSample(previous >= 0 ? previous : samples.length - 1, false);
        var records = put(body, 'details', '', 'usage-records');
        put(records, 'summary', '采样记录');
        var table = put(records, 'table');
        var head = put(put(table, 'thead'), 'tr');
        put(head, 'th', '采样时间').scope = 'col';
        put(head, 'th', '占用率').scope = 'col';
        var list = put(table, 'tbody');
        var page = put(records, 'div', '', 'usage-records-page');
        var newer = put(page, 'button', '较新');
        var older = put(page, 'button', '较早');
        newer.type = older.type = 'button';
        page.hidden = samples.length <= 12;
        var offset = Math.min(Number(host.dataset.recordsOffset) || 0, Math.floor((samples.length - 1) / 12) * 12);
        function renderPage() {
          host.dataset.recordsOffset = String(offset);
          list.textContent = '';
          var endIndex = samples.length - offset;
          samples.slice(Math.max(0, endIndex - 12), endIndex).reverse().forEach(function (sample) {
            var row = put(list, 'tr');
            put(put(row, 'td'), 'time', timeLabel(sample.time)).dateTime = new Date(sample.time * 1000).toISOString();
            put(row, 'td', percent(sample.value));
          });
          newer.disabled = offset === 0;
          older.disabled = offset + 12 >= samples.length;
        }
        newer.addEventListener('click', function () { offset -= 12; renderPage(); });
        older.addEventListener('click', function () { offset += 12; renderPage(); });
        renderPage();
        records.open = host.dataset.showRecords === 'true';
        records.addEventListener('toggle', function () { host.dataset.showRecords = String(records.open); });
      }
      metrics.forEach(function (metric) {
        var button = put(tabs, 'button', metric[0]);
        button.type = 'button'; button.dataset.metric = String(metric[2]);
        button.addEventListener('click', function () {
          delete host.dataset.recordsOffset;
          selectMetric(button.dataset.metric);
        });
      });
      var key = host.dataset.metric;
      selectMetric(metrics.some(function (metric) { return String(metric[2]) === key; }) ? key : String(metrics[0][2]));
    }

    function reachable(d) { return d.alive || d.management?.reachable; }
    function currentCardBoard(card) {
      // A poll can rename or detach a board while a held pointer defers rendering.
      var id = card.dataset.orderId;
      if (orderCards[id] !== card) return;
      var current = lastDevices.find(function (board) { return orderId(board) === id; });
      if (!current || keyCounts.get(current.key) > 1) return;
      if (!current.serial && current.connection_id !== cardViews.get(card).connection) return;
      return current;
    }
    function createCard(id) {
      var card = document.createElement('div');
      card.dataset.orderId = id;
      card.tabIndex = 0;
      card.setAttribute('role', 'button');
      card.setAttribute('aria-keyshortcuts', 'Alt+ArrowUp Alt+ArrowDown');
      card.addEventListener('click', function (e) {
        if (suppressClick && e.detail !== 0) { suppressClick = false; e.preventDefault(); return; }
        var selection = global.getSelection?.();
        if (e.detail && e.target?.closest?.('.device-output-line') && selection && !selection.isCollapsed &&
            card.contains(selection.anchorNode)) return;
        var board = currentCardBoard(card);
        if (board) options.open(board.key);
      });
      card.addEventListener('keydown', function (e) {
        if (press || (e.target && e.target !== card)) return;
        if (orderKeys(e, id)) return;
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); card.click(); }
      });
      card.addEventListener('pointerdown', function (e) {
        if (e.target?.closest?.('button, .device-output-line span')) return;
        if (e.isPrimary && e.button === 0 && e.pointerType !== 'touch') startPress(card, e, 'pointer', e.pointerId);
      });
      card.addEventListener('touchstart', function (e) {
        if (e.target?.closest?.('button, .device-output-line span')) return;
        if (e.touches.length !== 1) return endPress();
        var touch = e.changedTouches[0];
        startPress(card, touch, 'touch', touch.identifier);
      }, {passive: true});
      card.addEventListener('contextmenu', function (e) {
        if (press?.kind === 'touch' || draggedId) e.preventDefault();
      });

      var activity = document.createElement('div'), usage = document.createElement('div');
      activity.className = 'device-activity';
      usage.className = 'device-usage';
      cardViews.set(card, {activity:activity, usage:usage, history:usageHistoryButton(card)});
      return card;
    }
    function updateCard(card, d, now, today, language, lightTheme) {
      var view = cardViews.get(card), health = d.serial_health || {}, inf = d.info || {};
      var healthFailed = d.alive && health.status === 'error';
      var flashWiring = d.usb_wiring?.flash;
      var flashOnly = !!(d.serial && d.flash_connected && !d.alive
        && (!flashWiring || flashWiring.state === 'verified'));
      view.connection = d.connection_id;
      // The Web API addresses a terminal by key. Ambiguous legacy rows remain
      // visible until the collector supplies an individually addressable key.
      var ambiguous = keyCounts.get(d.key) > 1;
      if (view.ambiguous !== ambiguous) {
        view.ambiguous = ambiguous;
        card.setAttribute('aria-disabled', String(ambiguous));
        view.history.disabled = ambiguous;
      }
      if (card.dataset.key !== d.key) card.dataset.key = d.key;
      var style = 'dev' + (!reachable(d) ? ' offline' : '') + (d.key === selKey ? ' sel' : '');
      if (card.className !== style) card.className = style;
      var title = (d.by_path || d.last_path || '') + (d.alive ? '\n采集检查：' + ago(d.last_health_check)
        + '\n串口收发验证：' + ago(health.last_success) + (health.reason ? '\n' + health.reason : '') : '');
      if (ambiguous) title += '\n' + translate('设备标识重复，请重新识别设备');
      if (view.title !== title) { view.title = title; card.title = title; }
      var identity = JSON.stringify([language, d.key, d.label, d.attachment_label, d.hostname, d.state, d.alive,
        d.serial, d.dev, d.last_dev, d.by_path, !!d.management, d.management?.reachable, d.management?.power_state, flashOnly,
        !!d.flash_last_seen, d.rescue_note, d.log_error, healthFailed && health.reason, healthFailed,
        d.identity_error, d.reported_serial, d.needs_provisioning && Object.keys(inf).length > 0,
        inf.identity_status, inf.ips]);
      if (view.identity !== identity) {
        view.identity = identity;
        view.flashSeen = null;
        updateCardIdentity(card, view, d, inf, healthFailed, flashOnly);
      }
      if (view.flashSeen) {
        var flashAge = ago(d.flash_last_seen);
        if (view.flashAge !== flashAge) {
          view.flashAge = flashAge;
          view.flashSeen.textContent = '上次检测刷机 USB：' + flashAge;
        }
      }
      updateRecentOutput(view, d, today);
      updateBoardUsage(view, d, now, language, lightTheme);
    }
    function updateCardIdentity(card, view, d, inf, healthFailed, flashOnly) {
      var r1 = document.createElement('div'); r1.className = 'r1';
      var nm = document.createElement('span'); nm.className = 'nm';
      if (d.state === 'pending' && !d.attachment_label) {
        nm.className += ' pending-name';
        var pendingLabel = document.createElement('span'); pendingLabel.textContent = '待识别 · ';
        var portLabel = document.createElement('span'); portLabel.dataset.i18nIgnore = '';
        portLabel.textContent = d.hostname || (d.dev || '').split('/').pop();
        nm.appendChild(pendingLabel); nm.appendChild(portLabel);
      } else { nm.textContent = d.attachment_label || d.label; nm.dataset.i18nIgnore = ''; }
      var st = document.createElement('span');
      st.className = 'pill ' + (healthFailed ? 'dead' : (flashOnly ? 'flash' : (d.state === 'pending' ? 'pending' : (d.alive ? 'live' : 'dead'))));
      st.textContent = healthFailed ? '探测异常' : (flashOnly ? 'USB 下载模式' : (d.state === 'pending' ? 'USB 临时身份' : (d.alive ? '在线' : '历史设备')));
      if (d.management && !d.alive && !flashOnly) {
        st.className = 'pill ' + (d.management.reachable ? 'live' : 'dead');
        st.textContent = translate(d.management.reachable ? 'BMC 在线' : 'BMC 离线');
      }
      r1.appendChild(nm); r1.appendChild(st);
      card.dataset.dragLabel = nm.textContent;
      if (d.hostname && d.hostname !== d.label) {
        var sn = document.createElement('span'); sn.className = 'pill sniff';
        sn.textContent = d.hostname; r1.appendChild(sn);
      }
      var meta = document.createElement('div'); meta.className = 'meta';
      var a = document.createElement('span');
      a.textContent = flashOnly ? '串口离线，刷机 USB 已连接' : d.dev || ('上次连接 ' + (d.last_dev || '—'));
      if (d.management && !d.dev && !flashOnly) {
        a.textContent = 'Redfish · ' + translate('电源状态') + ' ' + d.management.power_state;
      }
      var b = document.createElement('span'); b.textContent = d.serial ? 'SN ' + d.serial : (d.by_path || '尚未绑定开发板序列号');
      meta.appendChild(a); meta.appendChild(b);
      if (d.serial && d.key !== d.label) {
        var boardId = document.createElement('span');
        boardId.textContent = 'ID ' + d.key; meta.appendChild(boardId);
      }
      if (d.serial && !d.alive && !flashOnly && d.flash_last_seen) {
        var flashSeen = document.createElement('span');
        view.flashSeen = flashSeen; view.flashAge = null;
        meta.appendChild(flashSeen);
      }
      var sections = [r1, meta, view.activity, view.usage];
      if (d.rescue_note) {                       // 自愈结果挂到卡片上,别让人去翻日志
        var rn = document.createElement('div'); rn.className = 'last';
        rn.style.color = 'var(--dead)';
        rn.textContent = d.rescue_note;
        sections.push(rn);
      }
      if (d.log_error) {
        var logWarning = document.createElement('div'); logWarning.className = 'identity-error';
        logWarning.textContent = '串口日志写入失败：' + d.log_error;
        sections.push(logWarning);
      }
      if (healthFailed) {
        var healthWarning = document.createElement('div'); healthWarning.className = 'identity-error';
        healthWarning.textContent = d.serial_health.reason;
        sections.push(healthWarning);
      }

      if (d.identity_error || (d.needs_provisioning && Object.keys(inf).length)
          || inf.identity_status === 'provisional') {
        var warning = document.createElement('div'); warning.className = 'identity-error';
        warning.textContent = (d.reported_serial ? 'SN ' + d.reported_serial + '：' : '') +
          (d.identity_error || (d.needs_provisioning
            ? 'EEPROM 尚未写入序列号；当前身份仅作过渡，请写入 ONIE TLV 0x23'
            : '该身份来源尚未正式确认；确认后迁入正式序列号档案'));
        sections.push(warning);
      }
      // 板子序列号(device-tree)比 hostname 可靠:hostname 可能是出厂默认名、还会重复
      if (inf.ips && inf.ips.length) {
        var addresses = document.createElement('span'); addresses.className = 'device-addresses';
        addresses.textContent = inf.ips.map(function (x) { return x.split(' ')[1].split('/')[0]; }).join(' ');
        meta.appendChild(addresses);
      }

      placeChildren(card, sections);
    }
    function renderDevices(list) {
      function setCount(id, count) {
        var node = $(id);
        if (node.textContent !== String(count)) node.textContent = String(count);
      }
      setCount('count-online', list.filter(function (d) { return d.serial && reachable(d); }).length);
      setCount('count-history', list.filter(function (d) { return d.serial && !reachable(d); }).length);
      setCount('count-pending', list.filter(function (d) { return d.state === 'pending'; }).length);
      if (press) { renderAfterDrag = true; return; }
      renderAfterDrag = false;
      reconcileOrder(list);
      var query = $('device-search').value.trim().toLowerCase();
      var filter = $('device-filter').value || 'all';
      var position = new Map(deviceOrder.map(function (id, index) { return [id, index]; }));
      function directoryState(d) { return d.management?.reachable ? 'online' : d.state; }
      function priority(d) { return d.state === 'pending' ? 0 : directoryState(d) === 'online' ? 1 : 2; }
      list = list.slice().sort(function (a, b) {
        return (manualOrder ? 0 : priority(a) - priority(b)) || position.get(orderId(a)) - position.get(orderId(b));
      });
      directoryOrder = list.map(orderId);
      list = list.filter(function (d) {
        if (filter !== 'all' && directoryState(d) !== filter && !(filter === 'active' && priority(d) < 2)) return false;
        if (!query) return true;
        var usbPaths = Object.values(d.usb_wiring || {}).map(function (row) { return row.path; });
        return [d.attachment_label, d.label, d.key, d.serial, d.hostname, d.by_path, d.last_path, d.dev, d.last_dev]
          .concat(usbPaths).join(' ').toLowerCase().includes(query);
      });
      visibleOrder = list.map(orderId);
      if (!list.length) {
        var message = query || filter !== 'all' ? '没有符合当前搜索和筛选条件的设备。' : '等待连接开发板串口。';
        if (emptyMessage !== message) {
          emptyMessage = message;
          var empty = document.createElement('p');
          empty.className = 'empty'; empty.textContent = message;
          placeChildren(grid, [empty]);
        }
        orderCards = {};
        return;
      }
      emptyMessage = '';
      var now = Date.now(), today = new Date(now).toDateString();
      var language = global.DeckLabI18n?.locale, lightTheme = global.matchMedia?.('(prefers-color-scheme: light)').matches;
      trendColor = undefined;
      var focus = document.activeElement, nextCards = {};
      var cards = list.map(function (d, index) {
        var id = visibleOrder[index], card = orderCards[id] || createCard(id);
        updateCard(card, d, now, today, language, lightTheme);
        nextCards[id] = card;
        return card;
      });
      placeChildren(grid, cards);
      orderCards = nextCards;
      if (focus && focus !== document.activeElement && grid.contains(focus)) focus.focus({preventScroll:true});
    }

    function showSerialWarnings(rows) {
      var panel = $('serial-warning');
      if (!panel) return;
      var matched = rows.filter(function (row) { return row.brltty_rule; });
      function ports(items) { return items.map(function (row) { return row.chip + ' · USB ' + row.port; }).join(' / '); }
      panel.hidden = !rows.length;
      if (panel.hidden) panel.open = false;
      $('serial-warning-ports').textContent = ports(rows);
      $('serial-warning-brltty').hidden = !matched.length;
      $('serial-brltty-ports').textContent = ports(matched);
    }

    function pollDevices() {
      var seq = ++pollSeq;
      var ownerRevision = ownershipRevision;
      fetch('/api/devices', { cache: 'no-store' })
        .then(function (r) { return r.json(); })
        .then(function (d) {
          if (seq !== pollSeq) return;
          $('conn-dot').className = 'dot';
          $('conn-txt').textContent = '已连接 · ' + (d.devices || []).length + ' 台设备 · '
            + new Date().toLocaleTimeString('zh-CN');
          if (d.storage && d.storage.warning) {
            $('conn-txt').textContent += d.storage.available ? ' · 日志磁盘空间不足' : ' · 日志磁盘状态不可用';
            $('conn-dot').className = 'dot bad';
          }
          showSerialWarnings(d.usb_serial_warnings || []);
          lastDevices = d.devices || [];
          indexAttachments(lastDevices);
          var liveConnections = new Set(lastDevices.map(function (device) { return device.connection_id; }));
          for (var connection of wiringChecks.keys()) if (!liveConnections.has(connection)) wiringChecks.delete(connection);
          renderDevices(lastDevices);
          openLinkedDevice();
          // 轮询里同步选中设备的识别结果,但只在**结果真的变了**时重绘 ——
          // 否则每 3 秒重建一次 DOM 会打断用户选中文本
          if (selKey) {
            var ctx = options.getView();
            var cur = lastDevices.find(function (board) {
              return ctx && ctx.serial ? board.serial === ctx.serial &&
                (primaryCounts.get('board:' + ctx.serial) === 1 ||
                  (board.key === ctx.key && keyCounts.get(board.key) === 1 &&
                    (!ctx.connectionId || board.connection_id === ctx.connectionId)))
                : ctx && ctx.connectionId ? board.connection_id === ctx.connectionId : board.key === selKey;
            });
            // A collector restart changes connection_id.  If a pending connection was
            // promoted meanwhile, follow the same live physical attachment to its
            // canonical key instead of leaving an unusable stale detail panel open.
            if (!cur && ctx && !ctx.serial && ctx.byPath) {
              var samePath = lastDevices.filter(function (x) {
                return x.alive && x.by_path === ctx.byPath;
              });
              if (samePath.length === 1) cur = samePath[0];
            }
            if (cur && cur.key !== selKey) adoptKey(ctx, cur.key, cur.serial);
            ctx = options.getView(); // Identity adoption can replace the terminal.
            if (cur && options.isCurrent(ctx)) {
              if (cur.state === 'pending') $('d-name').textContent = cur.label || cur.key;
              if (ownerRevision === ownershipRevision && !ctx.ownerPending) options.updateInputOwner(ctx, cur.input_owner);
              else cur.input_owner = ctx.inputOwner;
            }
            var info = cur && cur.info;
            var infoIdentity = infoFingerprint(cur);
            if (infoIdentity !== lastInfoIdentity) {
              lastInfoIdentity = infoIdentity;
              options.renderInfo(info, cur);
            }
            options.updateUsageHistory?.(cur);
          }
          options.loadSessions();
          options.loadActivity();
        })
        .catch(function () {
          if (seq !== pollSeq) return;
          $('conn-dot').className = 'dot bad';
          showSerialWarnings([]);
          $('conn-txt').textContent = '服务不可达';
        });
    }

    /* ---------- 详情 / 串口实时 ---------- */
    // 选中高亮就地更新 —— 不能等下一次 pollDevices()(3 秒一轮),
    // 否则会出现"终端已经切过去了,卡片高亮还停在上一台"的迟滞感
    function markSelected() {
      var cards = $('grid').children;
      for (var i = 0; i < cards.length; i++) {
        var c = cards[i];
        if (c.dataset && c.dataset.key) {
          c.classList.toggle('sel', c.dataset.key === selKey);
        }
      }
    }

    function adoptKey(ctx, key, serial, connectionId) {
      if (!options.isCurrent(ctx) || !key || key === ctx.key) return;
      lastDevices.forEach(function (d) {
        if (d.key !== ctx.key) return;
        d.key = key; d.label = key; d.serial = serial;
        if (connectionId) d.connection_id = connectionId;
        if (!serial) {
          // /api/switch-mode detaches the old board immediately.  Clear the
          // optimistic local copy too; otherwise the old board's candidate
          // serial/hostname remains visible until the next device poll.
          d.info = {};
          d.hostname = '';
          d.reported_serial = '';
          d.identity_error = '';
          d.needs_provisioning = true;
          d.flash_connected = false;
          d.flash_mode = '';
          d.flash_last_seen = 0;
          d.usb_wiring = {};
          d.links = {};
          d.state = 'pending';
        }
      });
      options.open(key);
    }

    function infoFingerprint(board) {
      var info = board && board.info;
      return board ? [board.key, board.connection_id, info && info.ts || 0,
        info && info.serial_source || '', info && info.identity_status || '',
        JSON.stringify(board.usb_wiring), JSON.stringify(board.links)].join('|') : '';
    }
    $('device-search').addEventListener('input', function () { renderDevices(lastDevices); });
    global.addEventListener('decklab-language-change', function () {
      if (lastDevices.length) renderDevices(lastDevices);
    });
    $('device-sort').addEventListener('change', function () {
      manualOrder = $('device-sort').value === 'manual';
      saveOrder(); renderDevices(lastDevices);
    });
    $('device-filter').addEventListener('change', function () { renderDevices(lastDevices); });
    function jump(direction, position) {
      if (draggedId || !visibleOrder.length) return false;
      var current = visibleOrder.findIndex(function (id) { return orderCards[id].dataset.key === selKey; });
      var count = visibleOrder.length;
      var index = position != null ? position : current < 0 ? (direction > 0 ? 0 : count - 1) : (current + direction + count) % count;
      if (index >= count || index === current) return false;
      var card = orderCards[visibleOrder[index]];
      var board = currentCardBoard(card);
      if (!board) return false;
      options.open(board.key);
      if (card.scrollIntoView) card.scrollIntoView({block:'nearest', inline:'nearest'});
      return true;
    }
    var controller = {
      jump: jump, poll: pollDevices, markSelected: markSelected, adopt: adoptKey,
      selectionChanged: function (key) { selKey = key; requestedDevice = ''; },
      rememberInfo: function (board) { lastInfoIdentity = infoFingerprint(board); },
      renderUsageHistory: renderUsageHistory,
      renderWiring: renderWiring,
      advanceOwnership: function () { ownershipRevision++; },
      find: function (key) { return lastDevices.find(function (board) { return board.key === key; }); }
    };
    Object.defineProperty(controller, 'items', { get: function () { return lastDevices; } });
    Object.defineProperty(controller, 'selected', { get: function () { return selKey; } });
    return controller;
  }
  function bindUsbTopology($, fetch, openDevice) {
    var dialog = $('usb-topology-dialog'), refresh = $('usb-topology-refresh');
    var onlyManaged = $('usb-topology-managed'), status = $('usb-topology-status');
    var tree = $('usb-topology-tree');
    var physical = $('usb-topology-physical'), connections = $('usb-topology-connections');
    var other = $('usb-topology-other'), otherDevices = $('usb-topology-other-devices');
    var physicalView = $('usb-topology-physical-view'), linuxView = $('usb-topology-linux-view');
    var throughputToggle = $('usb-throughput-toggle'), throughputStatus = $('usb-throughput-status');
    var data = null, request = 0, showLinux = false;
    var measuring = false, measurement = 0, timer = null, rates = null, rateLabels = new Map();
    var boardTones = new Map(), groupTones = new Map(), boardButtons = new Map(), recordedByPath = new Map();
    var pairedPortRates = new Map(), activeHubCompanions = new Set();
    var hoveredBoard = '', focusedBoard = '';
    var translate = global.DeckLabI18n ? global.DeckLabI18n.translate : function (value) { return value; };
    function element(tag, parent, value, name) {
      var node = document.createElement(tag);
      if (name) node.className = name;
      if (value) node.textContent = value;
      parent.appendChild(node); return node;
    }
    function throughputStatusText(message) {
      throughputStatus.textContent = message;
      throughputStatus.hidden = !message;
    }
    function bytesPerSecond(value) {
      var units = ['B/s', 'KB/s', 'MB/s', 'GB/s'], index = 0;
      while (value >= 1000 && index < units.length - 1) { value /= 1000; index++; }
      return value.toLocaleString(undefined, {maximumFractionDigits: 1}) + ' ' + units[index];
    }
    function showRates() {
      rateLabels.forEach(function (view, path) {
        var rate = rates?.[path];
        view.label.hidden = !measuring;
        if (!measuring) return;
        if (!rates) {
          view.label.textContent = '采样中…';
        } else if (rate && rate.instance === view.instance) {
          view.label.textContent = rate.supported === false ? '实时速率不可用' :
            translate('发送') + ' ' + bytesPerSecond(rate.tx_bytes_per_second)
              + ' · ' + translate('接收') + ' ' + bytesPerSecond(rate.rx_bytes_per_second);
        } else {
          view.label.textContent = '连接已变化，请刷新拓扑';
        }
      });
    }
    function rateLabel(line, node) {
      if (!node.instance) return;
      var label = element('small', line, '', 'usb-topology-throughput');
      rateLabels.set(node.path, {label: label, instance: node.instance});
    }
    function stopThroughput() {
      measuring = false;
      measurement++;
      if (timer !== null) clearTimeout(timer);
      timer = null;
      rates = null;
      throughputToggle.setAttribute('aria-pressed', 'false');
      throughputStatusText('');
      showRates();
    }
    async function sampleThroughput(current) {
      try {
        var response = await fetch('/api/usb-throughput', {cache: 'no-store'});
        var result = await response.json();
        if (current !== measurement || !dialog.open) return;
        if (!response.ok || !result.available) throw new Error(result.reason || '当前控制机无法读取 USB 实时速率。');
        if (!result.pending) {
          rates = result.devices;
          throughputStatusText(result.dropped ? '本轮有采样丢失，显示的速率可能偏低。' : '');
          showRates();
        }
        timer = setTimeout(function () { sampleThroughput(current); }, 350);
      } catch (error) {
        if (current !== measurement || !dialog.open) return;
        stopThroughput();
        throughputStatusText(error.message || '当前控制机无法读取 USB 实时速率。');
      }
    }
    function highlightBoard() {
      var active = hoveredBoard || focusedBoard;
      boardButtons.forEach(function (buttons, serial) {
        buttons.forEach(function (button) { button.classList.toggle('same-board', serial === active); });
      });
    }
    function binding(parent, row, history = false) {
      var kind = row.state === 'unidentified' ? '串口待识别'
        : {serial:'串口', adb:history ? 'ADB' : 'ADB / 刷机口', flash:'刷机口'}[row.kind];
      var label = [row.label, translate(kind), row.device].filter(Boolean).join(' · ');
      var button = element('button', parent, label,
        history ? 'usb-topology-binding usb-topology-history' : 'usb-topology-binding');
      button.dataset.i18nIgnore = '';
      button.type = 'button';
      button.addEventListener('click', function () { dialog.close(); openDevice(row.key); });
      if (row.serial) {
        var buttons = boardButtons.get(row.serial);
        if (!buttons) boardButtons.set(row.serial, buttons = []);
        buttons.push(button);
        button.dataset.boardTone = boardTones.get(row.serial);
        button.addEventListener('mouseenter', function () { hoveredBoard = row.serial; highlightBoard(); });
        button.addEventListener('mouseleave', function () { hoveredBoard = ''; highlightBoard(); });
        button.addEventListener('focus', function () { focusedBoard = row.serial; highlightBoard(); });
        button.addEventListener('blur', function () { focusedBoard = ''; highlightBoard(); });
        var identity = [row.key !== row.label ? 'ID ' + row.key : '', 'SN ' + row.serial].filter(Boolean).join(' · ');
        element('small', parent, identity, 'usb-topology-board-id').dataset.i18nIgnore = '';
      }
    }
    function renderHistory(line, paths) {
      paths.forEach(function (path) {
        (recordedByPath.get(path) || []).forEach(function (row) { binding(line, row, true); });
      });
    }
    function hasRecordedPort(prefix, count) {
      for (var port = 1; port <= count; port++) {
        if (recordedByPath.has(prefix + port)) return true;
      }
      return false;
    }
    function managed(node) {
      return node.bindings.length || recordedByPath.has(node.path) ||
        hasRecordedPort(node.path + '.', node.hub_ports) || node.children.some(managed);
    }
    function adbStatus(line, node) {
      var states = {offline:'ADB 离线', unauthorized:'ADB 未授权', unavailable:'ADB 会话不可用'};
      var status = states[node.adb_state];
      if (!status && node.adb_state && !node.bindings.some(function (row) { return row.kind === 'adb'; })) {
        status = 'ADB 板号待核实';
      }
      if (status) element('small', line, status);
    }
    function portRate(paths) {
      return Math.max(...paths.map(function (path) {
        return pairedPortRates.get(path) || data.port_protocols?.[path] || 0;
      }));
    }
    function portProtocol(line, paths) {
      var rate = portRate(paths);
      var label = {12:'USB 1.1 · 12 Mb/s', 480:'USB 2.0 · 480 Mb/s', 5000:'USB 3.x · ≥5 Gb/s'}[rate];
      if (label) {
        var badge = element('small', line, translate('端口能力') + ' ' + label, 'usb-topology-port-protocol');
        badge.dataset.i18nIgnore = '';
        badge.title = translate('系统识别的端口协议能力');
      }
      return rate;
    }
    function speedHint(line, node, rate) {
      if (node.speed_mbps !== 480 || node.billboard ||
          (node.hub_ports && (node.path.includes('.') || activeHubCompanions.has(node.path)))) return;
      var hints = {
        480: ['端口识别为 USB 2.0', '这个口识别到的档位为 480 Mb/s。要使用 USB 3.x，先换一个支持 USB 3.x 的口。'],
        5000: ['USB 3.x 口当前走 USB 2.0', '若设备支持 USB 3.x，请在同一个口换一根已知支持 USB 3.x 的线复测，并检查转接头和接触。']
      };
      var hint = hints[rate];
      if (!hint) return;
      var details = element('details', line, '', 'usb-topology-speed-hint');
      element('summary', details, hint[0]);
      element('p', details, hint[1]);
    }
    function emptyPort(parent, port, path, recordedPaths = [path]) {
      var line = element('li', parent, '', 'usb-topology-node usb-topology-vacant');
      element('code', line, path || translate('端口 ') + port).dataset.i18nIgnore = '';
      element('small', line, '空闲');
      portProtocol(line, recordedPaths);
      renderHistory(line, recordedPaths);
    }
    function renderEmptyPorts(list, children, prefix, count) {
      var used = new Set(children.map(function (child) { return child.path; }));
      for (var port = 1; port <= count; port++) {
        var path = prefix + port;
        if (!used.has(path) && (!onlyManaged.checked || recordedByPath.has(path))) emptyPort(list, port, path);
      }
    }
    function cardHeading(card, location, title) {
      var heading = element('div', card, '', 'usb-topology-card-head');
      element('code', heading, location).dataset.i18nIgnore = '';
      if (title) element('strong', heading, title);
      return heading;
    }
    function renderNode(line, node, {detail = false, port, hidePath = false, recordedPaths = [node.path]} = {}) {
      if (port) element('code', line, translate('端口 ') + port).dataset.i18nIgnore = '';
      if (!hidePath) {
        var path = element('code', line, node.path);
        path.dataset.i18nIgnore = '';
        path.title = describeUsbPath(translate, node.path, data.platform === 'windows');
      }
      addUsbRate(line, translate, node.speed_mbps, '当前协商速率', node.speed_label);
      speedHint(line, node, portProtocol(line, recordedPaths));
      if (detail && node.connector) element('small', line, connectorName(node.connector)).dataset.i18nIgnore = '';
      if (detail || !node.bindings.length) {
        var product = element('strong', line, node.billboard ? 'USB-C 模式提示' : node.product || node.usb_id);
        if (node.billboard) product.title = translate('扩展坞报告的备用模式信息，例如 DisplayPort。');
        else product.dataset.i18nIgnore = '';
      }
      if (detail) {
        if (node.hub_ports) {
          element('small', line, translate('集线器') + ' · ' + node.hub_ports + ' ' + translate('个下游端口')).dataset.i18nIgnore = '';
        }
        if (Number.isInteger(node.device_number)) {
          var address = element('small', line, translate('设备地址') + ' ' + node.device_number);
          address.dataset.i18nIgnore = '';
          address.title = translate('由主机为本次连接分配，重新枚举时可能变化。');
        }
        var driverNames = {btusb: '蓝牙驱动', uas: 'USB 存储驱动'};
        node.drivers.forEach(function (driver) {
          var name = driverNames[driver];
          var item = element('small', line, name ? translate(name) + ' (' + driver + ')' : driver);
          item.dataset.i18nIgnore = '';
          if (driver === 'uas') item.title = 'USB Attached SCSI';
        });
      }
      (node.network || []).forEach(function (name) { element('code', line, name).dataset.i18nIgnore = ''; });
      node.bindings.forEach(function (row) { binding(line, row); });
      renderHistory(line, recordedPaths);
      adbStatus(line, node);
      rateLabel(line, node);
    }
    function renderBranch(parent, node, root = false) {
      var branch = element('li', parent, '', 'usb-topology-branch');
      if (root && groupTones.has(node.path)) branch.dataset.tone = groupTones.get(node.path);
      renderNode(element('div', branch, '', 'usb-topology-node'), node, {detail: true});
      var children = onlyManaged.checked ? node.children.filter(managed) : node.children;
      if (children.length || (!onlyManaged.checked && node.hub_ports) ||
          hasRecordedPort(node.path + '.', node.hub_ports)) {
        var list = element('ul', branch, '', 'usb-topology-children');
        children.forEach(function (child) { renderBranch(list, child); });
        renderEmptyPorts(list, node.children, node.path + '.', node.hub_ports);
      }
    }
    function connectorName(connector) {
      return data.platform === 'windows' ? translate('主机端口') + ' ' + connector : 'USB-C ' + connector;
    }
    function renderPhysicalPorts(list, branches, slots, nodes) {
      for (var port = 1; port <= branches[0].hub_ports; port++) {
        var paths = branches.map(function (branch) { return branch.path + '.' + port; });
        var slot = slots.get(paths[0]);
        if (slot) {
          var node = nodes.get(slot.device_path);
          var hasRecord = paths.some(function (path) { return recordedByPath.has(path); });
          if (node && (!onlyManaged.checked || hasRecord || managed(node))) {
            renderNode(element('li', list, '', 'usb-topology-node'), node, {port: port, recordedPaths: paths});
          } else if (!slot.device_path && (!onlyManaged.checked || hasRecord)) emptyPort(list, port, '', paths);
          continue;
        }
        // The collector only supplies merged slots for matching hub layouts.
        var hubs = paths.map(function (path) { return nodes.get(path); });
        if (onlyManaged.checked && !hubs.some(managed)) continue;
        var branch = element('li', list, '', 'usb-topology-branch');
        var line = element('div', branch, '', 'usb-topology-node');
        element('code', line, translate('端口 ') + port).dataset.i18nIgnore = '';
        element('strong', line, '内置集线器');
        element('small', line, hubs[0].hub_ports + ' ' + translate('个下游端口')).dataset.i18nIgnore = '';
        hubs.forEach(function (hub) {
          var path = element('code', line, hub.path);
          path.dataset.i18nIgnore = '';
          path.title = describeUsbPath(translate, hub.path, data.platform === 'windows');
          addUsbRate(line, translate, hub.speed_mbps, '当前协商速率', hub.speed_label);
          rateLabel(line, hub);
        });
        portProtocol(line, paths);
        renderHistory(line, paths);
        renderPhysicalPorts(element('ul', branch, '', 'usb-topology-children'), hubs, slots, nodes);
      }
    }
    function renderPhysical() {
      var roots = data.buses.flatMap(function (bus) { return bus.children; });
      var byPath = new Map();
      function indexNode(node) {
        byPath.set(node.path, node);
        node.children.forEach(indexNode);
      }
      roots.forEach(indexNode);
      var placed = new Set();
      var titles = {dock:'带网口的 USB 扩展坞', hub:'USB 集线器', direct_serial:'直连串口',
        typec: data.platform === 'windows' ? 'USB 设备' : 'USB-C 设备'};
      (data.physical || []).forEach(function (group) {
        var branches = group.paths.map(function (path) { return byPath.get(path); }).filter(Boolean);
        if (!branches.length) return;
        branches.forEach(function (node) { placed.add(node.path); });
        var visibleBranches = onlyManaged.checked ? branches.filter(managed) : branches;
        if (!visibleBranches.length) return;
        var card = element('li', connections, '', 'usb-topology-card');
        card.dataset.tone = groupTones.get(branches[0].path);
        var heading = cardHeading(card, group.connector ? connectorName(group.connector) : branches[0].path,
          titles[group.kind]);
        var meta = [];
        if (group.downstream_ports) meta.push(group.downstream_ports + ' ' + translate('个下游端口'));
        if (group.slots && !onlyManaged.checked) {
          meta.push(group.slots.filter(function (slot) { return !slot.device_path; }).length + ' ' + translate('个空闲端口'));
        }
        if (meta.length) element('small', heading, meta.join(' · ')).dataset.i18nIgnore = '';
        var uplinks = new Map();
        branches.forEach(function (node) {
          if (node.speed_mbps > 0) uplinks.set(node.speed_label || node.speed_mbps, node);
        });
        if (group.kind !== 'direct_serial' && uplinks.size) {
          element('small', heading, '上联速率');
          Array.from(uplinks.values()).sort(function (a, b) { return b.speed_mbps - a.speed_mbps; })
            .forEach(function (node) { addUsbRate(heading, translate, node.speed_mbps, '上联速率', node.speed_label); });
        }
        var list = element('ul', card, '', 'usb-topology-card-body');
        if (group.slots) {
          element('code', heading, branches.map(function (node) { return node.path; }).join(' / ')).dataset.i18nIgnore = '';
          var slots = new Map(group.slots.map(function (slot) { return [slot.paths[0], slot]; }));
          renderPhysicalPorts(list, branches, slots, byPath);
        } else if (group.kind === 'direct_serial') {
          renderNode(element('li', list, '', 'usb-topology-node'), branches[0], {hidePath: true});
        } else {
          visibleBranches.forEach(function (node) { renderBranch(list, node); });
        }
      });
      var unpaired = roots.filter(function (node) { return !placed.has(node.path) && (!onlyManaged.checked || managed(node)); });
      other.hidden = !unpaired.length;
      if (!connections.children.length) {
        if (unpaired.length) other.open = true;
        else element('li', connections, onlyManaged.checked ? '暂无已标记的 USB 分支。' : '暂无已连接的 USB 设备。');
      }
      unpaired.forEach(function (node) { renderBranch(otherDevices, node); });
    }
    function renderLinux() {
      var buses = onlyManaged.checked ? data.buses.filter(function (bus) {
        return bus.children.some(managed) || hasRecordedPort(bus.bus + '-', bus.hub_ports);
      }) : data.buses;
      if (!buses.length) {
        element('p', tree, onlyManaged.checked ? '暂无已标记的 USB 分支。' : '未发现 USB 总线。');
      } else {
        var topology = element('ul', tree, '', 'usb-topology-card-list');
        buses.forEach(function (bus) {
          var card = element('li', topology, '', 'usb-topology-card');
          var heading = cardHeading(card, translate(data.platform === 'windows' ? 'USB 控制器' : 'USB 总线') + ' ' + bus.bus);
          if (bus.driver) element('small', heading, bus.driver).dataset.i18nIgnore = '';
          if (bus.speed_mbps) addUsbRate(heading, translate, bus.speed_mbps);
          var children = onlyManaged.checked ? bus.children.filter(managed) : bus.children;
          if (children.length || (!onlyManaged.checked && bus.hub_ports) ||
              hasRecordedPort(bus.bus + '-', bus.hub_ports)) {
            var list = element('ul', card, '', 'usb-topology-card-body');
            children.forEach(function (node) { renderBranch(list, node, true); });
            renderEmptyPorts(list, bus.children, bus.bus + '-', bus.hub_ports);
          }
        });
      }
    }
    function render() {
      tree.textContent = '';
      connections.textContent = '';
      otherDevices.textContent = '';
      other.hidden = true;
      rateLabels.clear();
      boardButtons.clear();
      boardTones.clear();
      groupTones.clear();
      recordedByPath.clear();
      pairedPortRates.clear();
      activeHubCompanions.clear();
      hoveredBoard = focusedBoard = '';
      var ready = Boolean(data && data.available);
      throughputToggle.disabled = !ready;
      linuxView.textContent = data?.platform === 'windows' ? 'Windows USB 树' : 'Linux 总线（lsusb -t）';
      physical.hidden = !ready || showLinux;
      tree.hidden = !ready || !showLinux;
      physicalView.setAttribute('aria-pressed', String(!showLinux));
      linuxView.setAttribute('aria-pressed', String(showLinux));
      if (!ready) return;
      var roots = new Map(data.buses.flatMap(function (bus) {
        return bus.children.map(function (node) { return [node.path, node]; });
      }));
      (data.physical || []).forEach(function (group, index) {
        group.paths.forEach(function (path) { groupTones.set(path, index % 4); });
        if (group.paths.some(function (path) {
          var root = roots.get(path);
          return root?.hub_ports && root.speed_mbps >= 5000;
        })) group.paths.forEach(function (path) { activeHubCompanions.add(path); });
        (group.slots || []).forEach(function (slot) {
          var rate = portRate(slot.paths);
          slot.paths.forEach(function (path) { if (rate > 0) pairedPortRates.set(path, rate); });
        });
      });
      var serials = new Set(), liveAdb = new Set();
      function collectBindings(node) {
        node.bindings.forEach(function (row) {
          if (row.serial) serials.add(row.serial);
          if (row.kind === 'adb') liveAdb.add(row.serial || row.key);
        });
        node.children.forEach(collectBindings);
      }
      data.buses.forEach(function (bus) { bus.children.forEach(collectBindings); });
      data.recorded.forEach(function (row) {
        if (row.kind === 'flash' && liveAdb.has(row.serial || row.key)) return;
        if (row.serial) serials.add(row.serial);
        var bindings = recordedByPath.get(row.path);
        if (!bindings) recordedByPath.set(row.path, bindings = []);
        bindings.push(row);
      });
      Array.from(serials).sort().forEach(function (serial, index) { boardTones.set(serial, index % 6); });
      if (showLinux) renderLinux();
      else renderPhysical();
      showRates();
    }
    async function load() {
      var current = ++request;
      refresh.disabled = true;
      status.textContent = '正在读取控制机 USB 拓扑…';
      try {
        var response = await fetch('/api/usb-topology', {cache: 'no-store'});
        var result = await response.json();
        if (current !== request || !dialog.open) return;
        if (!response.ok) throw new Error(result.error || '读取 USB 拓扑失败。');
        data = result;
        status.textContent = result.available ? '' : result.reason;
        if (!result.available) stopThroughput();
        render();
      } catch (error) {
        if (current !== request || !dialog.open) return;
        status.textContent = error.message || '读取 USB 拓扑失败。';
        stopThroughput();
        data = null;
        render();
      } finally {
        if (current === request) refresh.disabled = false;
      }
    }
    $('b-usb-topology').addEventListener('click', function () {
      stopThroughput();
      data = null;
      showLinux = false;
      other.open = false;
      render();
      dialog.showModal();
      load();
    });
    refresh.addEventListener('click', load);
    throughputToggle.addEventListener('click', function () {
      if (measuring) { stopThroughput(); return; }
      if (!data?.available || !dialog.open) return;
      measuring = true;
      throughputToggle.setAttribute('aria-pressed', 'true');
      throughputStatusText('');
      showRates();
      sampleThroughput(++measurement);
    });
    physicalView.addEventListener('click', function () { showLinux = false; render(); });
    linuxView.addEventListener('click', function () { showLinux = true; render(); });
    onlyManaged.addEventListener('change', render);
    dialog.addEventListener('close', stopThroughput);
    $('usb-topology-close').addEventListener('click', function () { stopThroughput(); dialog.close(); });
  }

  function bindShortcuts($, jump) {
    var storageKey = 'decklab.device-shortcuts.v1';
    var defaults = {prev:'Alt+Shift+ArrowLeft', next:'Alt+Shift+ArrowRight', number:'Alt+Shift'};
    var dialog = $('device-shortcuts'), status = $('shortcuts-status'), recording = '';
    var bindings = Object.assign({}, defaults);
    var modifiers = ['Ctrl', 'Alt', 'Shift', 'Meta'];
    var keyPattern = /^(?:[A-Z0-9]|Arrow(?:Left|Right|Up|Down)|PageUp|PageDown|Home|End|F(?:[1-9]|1[0-2]))$/;
    function matchesNumber(combo, number) {
      return number && /^[1-9]$/.test(combo.slice(-1)) && combo.slice(0, -1) === number + '+';
    }
    function load() {
      var value;
      try { value = JSON.parse(global.localStorage.getItem(storageKey)); } catch (_) {}
      bindings = Object.assign({}, defaults);
      if (!value || typeof value !== 'object') return;
      if (!['prev','next'].every(function (name) {
        if (value[name] === '') return true;
        if (typeof value[name] !== 'string') return false;
        var parts = value[name].split('+'), key = parts.pop();
        return parts.length && parts.join('+') === modifiers.filter(function (m) { return parts.includes(m); }).join('+')
          && keyPattern.test(key);
      }) || !['', 'Alt', 'Alt+Shift', 'Ctrl+Alt', 'Ctrl+Shift'].includes(value.number)
        || value.prev && value.prev === value.next || matchesNumber(value.prev,value.number) || matchesNumber(value.next,value.number)) return;
      bindings = {prev:value.prev, next:value.next, number:value.number};
    }
    function render() {
      ['prev','next'].forEach(function (name) {
        var button = $('shortcut-' + name);
        button.textContent = recording === name ? '请按组合键' : (bindings[name] || '未设置').replace(/\+/g, ' + ')
          .replace('ArrowLeft','←').replace('ArrowRight','→').replace('ArrowUp','↑').replace('ArrowDown','↓');
        button.setAttribute('aria-pressed', String(recording === name));
      });
      $('shortcut-number').value = bindings.number;
    }
    function save(next) {
      if ((next.prev && next.prev === next.next) || matchesNumber(next.prev,next.number) || matchesNumber(next.next,next.number)) {
        status.textContent = '组合键已用于其他切换操作'; render(); return;
      }
      try { global.localStorage.setItem(storageKey, JSON.stringify(next)); }
      catch (_) { status.textContent = '浏览器未能保存快捷键'; render(); return; }
      bindings = next; recording = ''; status.textContent = '快捷键已保存'; render();
    }
    load();
    $('b-shortcuts').addEventListener('click', function () {
      load(); recording = ''; status.textContent = ''; render(); dialog.showModal();
    });
    $('shortcuts-close').addEventListener('click', function () { dialog.close(); });
    ['prev','next'].forEach(function (name) {
      var button = $('shortcut-' + name);
      button.addEventListener('click', function () { recording = name; status.textContent = ''; render(); });
      button.addEventListener('blur', function () { if (recording === name) { recording = ''; render(); } });
    });
    $('shortcut-number').addEventListener('change', function () { save(Object.assign({}, bindings, {number:this.value})); });
    $('shortcuts-reset').addEventListener('click', function () { save(Object.assign({}, defaults)); });
    if (global.addEventListener) global.addEventListener('storage', function (event) {
      if (event.key === storageKey || event.key === null) { load(); recording = ''; render(); }
    });
    document.addEventListener('keydown', function (event) {
      if (event.isComposing || event.keyCode === 229 || event.getModifierState && event.getModifierState('AltGraph')) return;
      var pressed = [event.ctrlKey, event.altKey, event.shiftKey, event.metaKey];
      var mods = modifiers.filter(function (_, index) { return pressed[index]; }).join('+');
      var physical = /^(?:Key([A-Z])|Digit([0-9]))$/.exec(event.code || '');
      var key = physical ? physical[1] || physical[2] : event.key || '';
      var combo = mods + '+' + key;
      function consume() { event.preventDefault(); event.stopImmediatePropagation(); }
      if (dialog.open && recording) {
        if (event.key === 'Tab') return;
        consume();
        if (event.repeat || ['Control','Alt','Shift','Meta'].includes(key)) return;
        if (key === 'Escape') { recording = ''; status.textContent = ''; render(); return; }
        if (key === 'Delete' && !mods) combo = '';
        else if (!mods || mods === 'Shift' || !keyPattern.test(key) || ['Ctrl+F','Meta+F','Alt+ArrowUp','Alt+ArrowDown'].includes(combo)) {
          status.textContent = '请换一个含 Ctrl、Alt 或 Meta 的组合键'; return;
        }
        var next = Object.assign({}, bindings); next[recording] = combo; save(next);
        return;
      }
      var direction = combo === bindings.next ? 1 : combo === bindings.prev ? -1 : 0;
      var position = matchesNumber(combo, bindings.number) ? Number(key) - 1 : null;
      if (!direction && position === null) return;
      var target = event.target;
      if (document.querySelector('dialog[open], :popover-open') || target && target.closest &&
          !target.closest('#d-term') && (target.isContentEditable || target.closest('input, textarea, select, #desktop-panel'))) return;
      consume();
      if (!event.repeat) jump(direction, position);
    }, true);
  }
  global.DeckLabDevices = { create: create, bindShortcuts: bindShortcuts, bindUsbTopology: bindUsbTopology };
})(window);
