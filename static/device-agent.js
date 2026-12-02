(function (global) {
  'use strict';
  const {byId: $, fetch} = global.DeckLabUI;
  const pane = $('device-agent'), toggle = $('b-device-agent'), form = $('device-agent-form');
  const restricted = $('device-agent-restricted'), newChat = $('device-agent-new');
  const heading = $('device-agent-title'), targetLabel = $('device-agent-target'), close = $('device-agent-close');
  const message = $('device-agent-message'), serial = $('device-agent-serial'), desktop = $('device-agent-desktop');
  const commands = $('device-agent-commands'), visualCases = $('device-agent-cases');
  const log = $('device-agent-log'), status = $('device-agent-status'), send = $('device-agent-send');
  const history = $('device-agent-history'), historyToggle = $('device-agent-history-toggle');
  const search = $('device-agent-search'), list = $('device-agent-chat-list'), more = $('device-agent-more-chats');
  const sourceFilter = $('device-agent-source');
  const settings = $('device-agent-config'), url = $('device-agent-url'), key = $('device-agent-key');
  const runtime = $('device-agent-runtime'), save = $('device-agent-save'), check = $('device-agent-check');
  const replay = $('device-agent-replay'), replayCanvas = $('device-agent-replay-image');
  const replayPlaceholder = $('device-agent-replay-placeholder'), seek = $('device-agent-replay-seek');
  const replayPrevious = $('device-agent-replay-previous'), replayNext = $('device-agent-replay-next');
  const replayPlay = $('device-agent-replay-play');
  const replayEvents = $('device-agent-replay-events'), replayEventList = $('device-agent-replay-event-list');
  const selected = () => global.DeckLabShareSelection ? global.DeckLabShareSelection() : null;
  const labels = {call_model: '请求模型', list_devices: '读取设备列表', get_device_status: '读取设备状态',
    read_serial: '读取串口片段', capture_desktop: '桌面截图', click_desktop: '桌面点击',
    gnome_login: '本地登录检查', login_secret: '输入专用账号口令',
    press_desktop_key: '桌面按键', drag_desktop: '桌面拖动', scroll_desktop: '桌面滚动',
    type_desktop_text: '桌面文字输入', list_visual_cases: '读取图形用例目录',
    start_visual_case_run: '提交图形用例', get_visual_case_run: '查询图形运行',
    run_board_command: '执行板端命令', read_shared_terminal: '旁观共享终端', manage_terminal_input: '交接终端输入权'};
  const states = {running: '运行中', failed: '失败', interrupted: '结果待核对'};
  const sources = {web: '设备助手对话', diagnostics: '外部诊断', visual: '图形用例执行'};
  const executors = {web: '设备助手', diagnostics: '外部诊断', visual: '图形用例执行器'};
  const storageKey = 'decklab-device-agent-chat';
  const markdown = global.markdownit?.({html:false, linkify:false, breaks:true});
  if (markdown) {
    markdown.validateLink = value => /^https?:\/\//i.test(value);
    // A reply can show an image description, but cannot silently fetch a URL.
    markdown.renderer.rules.image = (tokens, index) => markdown.utils.escapeHtml(tokens[index].content);
    markdown.renderer.rules.link_open = (tokens, index, options, env, renderer) => {
      tokens[index].attrSet('target', '_blank');
      tokens[index].attrSet('rel', 'noopener noreferrer');
      return renderer.renderToken(tokens, index, options);
    };
  }
  const pending = new Map(), expanded = new Map();
  let available = false, configured = false, settingsRead = null, preparing = null;
  let boardCommandSupport = false;
  let terminalObserveSupport = false;
  let active = '', conversation = null, olderTurns = [], previous = '', lastDisplay = '';
  let permissionTarget = null;
  let pollTimer = null, listRequest = 0, next = '', searchTimer = null;
  let playback = null;
  let chatReadSeq = 0;

  function node(tag, text, className) {
    const element = document.createElement(tag);
    if (text !== undefined) element.textContent = text;
    if (className) element.className = className;
    return element;
  }

  function userText(tag, text, className) {
    const element = node(tag, text, className);
    element.setAttribute('data-i18n-ignore', '');
    return element;
  }

  function identity() {
    return Array.from(global.crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('');
  }

  function remembered() {
    try { return global.localStorage.getItem(storageKey) || ''; } catch (_) { return ''; }
  }

  function remember(chat) {
    try {
      if (chat) global.localStorage.setItem(storageKey, chat);
      else global.localStorage.removeItem(storageKey);
    } catch (_) { /* The current view still works without browser storage. */ }
  }

  async function api(path, data) {
    const options = data === undefined ? {} : {
      method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(data)
    };
    const response = await fetch(path, options);
    const body = await response.json();
    if (!response.ok) {
      const error = new Error(body.error || '设备助手暂不可用');
      error.status = response.status;
      throw error;
    }
    return body;
  }

  function timestamp(value) {
    return value ? new Date(value).toLocaleString(document.documentElement.lang || undefined,
      {month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit'}) : '';
  }

  function binding(board) {
    return board ? (board.serial || board.key + '@' + (board.connection_id || '')) : '';
  }

  function approval(board) {
    return board && board.connection_id ? JSON.stringify([board.key, board.connection_id, board.serial || '']) : null;
  }

  function matchesBoard() {
    return !conversation || conversation.chat.board === binding(selected());
  }

  function running() {
    return pending.has(active) || conversation?.visual_run_state === 'running' ||
      Boolean(conversation && conversation.turns.some(turn => turn.state === 'running'));
  }

  function refreshComposer() {
    const board = selected(), chat = conversation && conversation.chat;
    const readonly = Boolean(chat && chat.source !== 'web');
    const wrongBoard = !readonly && !matchesBoard();
    const loading = Boolean(active && !conversation && !pending.has(active));
    form.hidden = !restricted.hidden || !history.hidden || readonly;
    send.disabled = loading || running() || !available || readonly || wrongBoard || !message.value.trim();
    message.disabled = readonly || wrongBoard;
    const note = wrongBoard ? '切到原设备继续，或新建会话' :
      running() ? '设备助手正在处理' : '';
    if (status.textContent !== note) status.textContent = note;
    heading.textContent = history.hidden ? executors[chat?.source] || executors.web : '会话';
    const target = chat ? chat.target : board && (board.label || board.hostname || board.key);
    const name = target || '设备概览';
    targetLabel.textContent = readonly ? name + ' · 只读' : name;
  }

  function resetPermissions() {
    const board = selected();
    permissionTarget = available ? approval(board) : null;
    serial.disabled = !permissionTarget;
    desktop.disabled = visualCases.disabled = serial.disabled || !board?.serial;
    commands.disabled = desktop.disabled || !boardCommandSupport;
    serial.checked = !serial.disabled;
    commands.checked = !commands.disabled;
    visualCases.checked = !visualCases.disabled && boardCommandSupport;
    desktop.value = desktop.disabled ? 'none' : 'interact';
    $('device-agent-command-upgrade').hidden = !permissionTarget || desktop.disabled || boardCommandSupport;
  }

  function updateTarget() {
    resetPermissions();
    refreshComposer();
  }

  function stepOutcome(event, turn) {
    if (event.phase === 'tool-start') return turn.state === 'running' ? '正在执行' : '结果待核对';
    if (event.ok) return '完成';
    if (event.outcome === 'not-issued') return '未执行';
    return event.outcome === 'unknown' ? '回执待核对' : '未完成';
  }

  function stepFacts(event) {
    const facts = [], input = event.input;
    if (event.duration_ms !== undefined) facts.push(event.duration_ms < 1000 ?
      event.duration_ms + ' ms' : (event.duration_ms / 1000).toFixed(1) + ' 秒');
    if (event.frame) facts.push(event.frame.width + ' × ' + event.frame.height);
    if (input && Number.isInteger(input.x)) {
      let coordinates = '(' + input.x + ', ' + input.y + ')';
      if (Number.isInteger(input.end_x)) coordinates += ' → (' + input.end_x + ', ' + input.end_y + ')';
      facts.push(coordinates);
      if (input.steps) facts.push((input.steps > 0 ? '向下滚动' : '向上滚动') + ' ' + Math.abs(input.steps));
    }
    if (event.shortcut?.length) facts.push(event.shortcut.join(' + '));
    if (event.run_id) facts.push('图形运行 ' + event.run_id);
    const channel = name => ({ssh: 'SSH', adb: 'ADB', serial: '串口'})[name];
    if (event.attempts?.length > 1) facts.push(event.attempts.map(attempt => channel(attempt.channel)).join(' → '));
    else if (event.channel) facts.push(channel(event.channel));
    if (Number.isInteger(event.exit_code)) facts.push('退出码 ' + event.exit_code);
    if (event.sid) facts.push('终端会话 ' + event.sid);
    if (event.terminal_access === 'observe') facts.push('旁观终端');
    if (event.terminal_access === 'write') facts.push('可在原会话输入');
    if (event.controller?.actor) {
      const owner = event.controller.actor;
      facts.push(owner === 'web' ? '网页客户端' + (event.controller.client ? ' · ' + event.controller.client : '')
        : owner.startsWith('device-agent/') ? '设备助手 · ' + owner.slice(-6) : owner);
    }
    if (event.id || event.request_id) facts.push('回执 ' + (event.id || event.request_id));
    if (event.error) facts.push(event.error);
    return facts.join(' · ');
  }

  function replayButton(label, makeActive) {
    const button = node('button', label, 'device-agent-replay-link');
    button.type = 'button';
    button.onclick = makeActive;
    return button;
  }

  function stepFrame(event) { return event.replay_frame || event.frame?.id || event.frame_id; }

  function traceRow(event, turn) {
    const row = node('li'), facts = stepFacts(event);
    row.append(node('strong', labels[event.tool] || event.tool), node('span', stepOutcome(event, turn), 'log-note'));
    if (event.decision) row.append(userText('p', event.decision));
    if (facts) row.append(userText('small', facts, event.error ? 'device-agent-warning' : ''));
    return row;
  }

  function renderTools(turn) {
    const steps = new Map();
    for (const event of turn.events || []) steps.set(event.step, event);
    if (!steps.size) return null;
    const frames = new Map(Object.entries(turn.recorded_frames || {}));
    for (const event of steps.values()) if (event.replay_frame && event.frame) frames.set(event.replay_frame, event.frame);
    const label = steps.size + ' 个执行步骤';
    const details = node('details', undefined, 'device-agent-trace');
    details.open = expanded.has(turn.id) ? expanded.get(turn.id) : turn.state === 'running';
    details.ontoggle = () => { expanded.set(turn.id, details.open); };
    details.append(node('summary', label));
    const block = node('div', undefined, 'device-agent-trace-block');
    if ([...steps.values()].some(event => frames.has(stepFrame(event))))
      block.append(replayButton('查看回放', () => openReplay(turn, steps, frames)));
    const rows = node('ol');
    for (const event of steps.values()) {
      const row = traceRow(event, turn);
      if (frames.has(stepFrame(event))) {
        const button = replayButton('看此步画面', () => openReplay(turn, steps, frames, event));
        button.setAttribute('aria-label', '看此步画面 · ' + (labels[event.tool] || event.tool));
        row.append(button);
      }
      rows.append(row);
    }
    block.append(rows);
    details.append(block);
    return details;
  }

  function openReplay(turn, steps, frames, selectedEvent = null, caseRun = null) {
    releaseReplay();
    const timeline = [...steps.values()];
    const firstCapture = timeline.find(event => frames.has(stepFrame(event)));
    if (!firstCapture) return false;
    const firstFrame = stepFrame(firstCapture);
    const frameKey = id => frames.get(id)?.image_digest || id;
    const groups = [{id: firstFrame, at: firstCapture.at, events: []}];
    for (const event of timeline) {
      const id = stepFrame(event);
      if (frames.has(id) && frameKey(id) !== frameKey(groups.at(-1).id)) {
        groups.push({id, at: event.at, events: []});
      }
      groups.at(-1).events.push(event);
    }
    const index = selectedEvent ? groups.findIndex(group => group.events.includes(selectedEvent)) : 0;
    playback = {chat: active, turn, groups, frames, index, selectedEvent, caseRun, timer: null, playing: false,
      images: new Map(), revision: 0, renderedGroup: null};
    replayCanvas.hidden = true;
    seek.max = groups.length - 1;
    seek.disabled = replayPlay.disabled = groups.length < 2;
    replay.showModal();
    showReplayStep();
    return true;
  }

  function drawReplay(image, input, outcome) {
    if (replayCanvas.width !== image.naturalWidth) replayCanvas.width = image.naturalWidth;
    if (replayCanvas.height !== image.naturalHeight) replayCanvas.height = image.naturalHeight;
    const ctx = replayCanvas.getContext('2d');
    ctx.clearRect(0, 0, image.naturalWidth, image.naturalHeight);
    ctx.drawImage(image, 0, 0);
    ctx.setLineDash([]);
    if (!input || !Number.isInteger(input.x) || !Number.isInteger(input.y)) return;
    const radius = Math.max(5, Math.round(Math.min(image.naturalWidth, image.naturalHeight) * .019));
    const {x, y, end_x, end_y} = input;
    if (x < 0 || y < 0 || x >= image.naturalWidth || y >= image.naturalHeight) return;
    ctx.beginPath();
    ctx.arc(x, y, radius, 0, 2 * Math.PI);
    if (Number.isInteger(end_x) && Number.isInteger(end_y)) {
      ctx.moveTo(x, y); ctx.lineTo(end_x, end_y);
      ctx.moveTo(end_x + radius, end_y); ctx.arc(end_x, end_y, radius, 0, 2 * Math.PI);
    }
    ctx.strokeStyle = '#17212b'; ctx.lineWidth = radius * .43; ctx.stroke();
    ctx.strokeStyle = outcome === 'acknowledged' ? '#ffb000' : '#fff';
    if (outcome !== 'acknowledged') ctx.setLineDash([radius * .45, radius * .3]);
    ctx.lineWidth = radius * .23; ctx.stroke();
    ctx.fillStyle = ctx.strokeStyle;
    ctx.fillRect(x - 1, y - 1, 3, 3);
  }

  function loadReplayImage(state, frameId) {
    const cached = state.images.get(frameId);
    if (cached) return cached.ready;
    const controller = new AbortController();
    const ready = (async () => {
      let url;
      try {
        const query = new URLSearchParams(state.caseRun
          ? {...state.caseRun, frame_id: frameId, format: 'png'}
          : {chat_id: state.chat, turn_id: state.turn.id, frame_id: frameId});
        const route = state.caseRun ? '/api/visual-case-replay?' : '/api/device-agent/frame?';
        const response = await fetch(route + query, {signal: controller.signal});
        if (!response.ok) return null;
        url = URL.createObjectURL(await response.blob());
        const image = new Image();
        image.src = url;
        await image.decode();
        const frame = state.frames.get(frameId);
        return image.naturalWidth === frame.width && image.naturalHeight === frame.height ? image : null;
      } catch (_) {
        return null;
      } finally {
        if (url) URL.revokeObjectURL(url);
      }
    })();
    state.images.set(frameId, {controller, ready});
    return ready;
  }

  async function showReplayStep() {
    const state = playback, {groups, index, turn} = state, group = groups[index];
    const event = state.selectedEvent || group.events.find(framesAvailableForMarker) || group.events.find(step => step.input) ||
      group.events.find(step => step.replay_frame || step.frame) || group.events[0];
    clearTimeout(state.timer);
    const revision = ++state.revision;
    const current = () => replay.open && playback === state && state.revision === revision;
    const title = labels[event.tool] || event.tool;
    const outcome = stepOutcome(event, turn);
    seek.value = index;
    seek.setAttribute('aria-valuetext', (index + 1) + ' / ' + groups.length + ' · ' + title);
    replayPlay.textContent = state.playing ? '暂停' : '播放';
    replayPrevious.disabled = index === 0;
    replayNext.disabled = index === groups.length - 1;
    const frameId = group.id;
    const wanted = new Set(groups.slice(index, index + 4).map(({id}) => id));
    for (const [id, entry] of state.images) {
      if (wanted.has(id)) continue;
      entry.controller.abort();
      state.images.delete(id);
    }
    const pendingImage = loadReplayImage(state, frameId);
    for (const id of wanted) loadReplayImage(state, id);
    if (state.renderedGroup !== group) {
      replayPlaceholder.hidden = false;
      replayPlaceholder.textContent = replayCanvas.hidden ? '正在读取截图…' : '正在读取下一帧…';
    }
    const image = await pendingImage;
    if (!current()) return;
    $('device-agent-replay-step').textContent = title + ' · ' + outcome;
    $('device-agent-replay-decision').textContent = event.decision || '';
    $('device-agent-replay-facts').textContent = stepFacts(event);
    $('device-agent-replay-position').textContent = (index + 1) + ' / ' + groups.length;
    if (state.renderedGroup !== group) {
      replayEvents.open = false;
      $('device-agent-replay-event-count').textContent = '此帧 ' + group.events.length + ' 个步骤';
      replayEventList.replaceChildren(...group.events.map(step => {
        const row = traceRow(step, turn);
        if (framesAvailableForMarker(step)) {
          row.append(replayButton('标记位置', () => {
            if (playback !== state || state.groups[state.index] !== group) return;
            state.playing = false;
            state.selectedEvent = step;
            showReplayStep();
          }));
        }
        return row;
      }));
    }
    if (image) {
      drawReplay(image, framesAvailableForMarker(event) ? event.input : null, event.outcome);
      replayCanvas.setAttribute('aria-label', title + ' · 原始截图 · ' + stepFacts(event));
      replayCanvas.hidden = false;
      replayPlaceholder.hidden = true;
    } else {
      state.images.delete(frameId);
      replayPlaceholder.hidden = false;
      replayPlaceholder.textContent = replayCanvas.hidden ? '无法读取此帧截图' : '无法读取此帧截图 · 显示上一帧';
    }
    state.renderedGroup = group;
    if (state.playing) {
      if (index < groups.length - 1) {
        const elapsed = (groups[index + 1].at || 0) - (group.at || 0);
        state.timer = setTimeout(() => {
          if (current()) { state.index++; state.selectedEvent = null; showReplayStep(); }
        },
          Math.max(800, Math.min(elapsed, 2400)));
      } else {
        state.playing = false;
        replayPlay.textContent = '播放';
      }
    }
  }

  function framesAvailableForMarker(event) {
    return Number.isInteger(event.input?.x) && Number.isInteger(event.input?.y) && playback.frames.has(stepFrame(event));
  }

  function scrubReplay(index) {
    playback.playing = false;
    playback.index = index;
    playback.selectedEvent = null;
    showReplayStep();
  }

  seek.oninput = () => scrubReplay(Number(seek.value));
  replayPrevious.onclick = () => scrubReplay(playback.index - 1);
  replayNext.onclick = () => scrubReplay(playback.index + 1);
  replayPlay.onclick = () => {
    playback.playing = !playback.playing;
    if (playback.playing && playback.index === playback.groups.length - 1) {
      playback.index = 0;
      playback.selectedEvent = null;
    }
    showReplayStep();
  };
  function releaseReplay() {
    clearTimeout(playback?.timer);
    for (const entry of playback?.images.values() || []) entry.controller.abort();
    replayCanvas.width = 0;
    playback = null;
  }
  replay.onclose = () => {
    if (!replay.open) releaseReplay();
  };

  function renderTurn(turn) {
    const group = node('div', undefined, 'device-agent-turn');
    const prompt = node('article', undefined, 'device-agent-user');
    prompt.append(userText('p', turn.message));
    group.append(prompt);
    const reply = node('article', undefined, 'device-agent-answer');
    const label = node('header');
    const executor = turn.events?.some(event => event.tool === 'gnome_login') ? 'DeckLab 登录检查' :
      executors[conversation?.chat.source] || executors.web;
    label.append(node('strong', executor), node('time', timestamp(turn.completed || turn.started)));
    reply.append(label);
    const trace = renderTools(turn);
    if (trace) reply.append(trace);
    if (turn.answer) {
      const answer = userText('div', turn.answer, 'device-agent-markdown');
      if (markdown) answer.innerHTML = markdown.render(turn.answer);
      reply.append(answer);
    }
    if (turn.state === 'running') reply.append(node('p', turn.answer ? '正在生成…' : '正在处理…', 'log-note'));
    else if (states[turn.state] && !turn.answer) reply.append(node('p', states[turn.state], 'device-agent-warning'));
    if (turn.verdict) reply.append(node('p', ({PASS: '用例通过', FAIL: '用例失败', INCONCLUSIVE: '结果未确认'})[turn.verdict]));
    if (turn.desktop_cleanup_confirmed === false)
      reply.append(node('p', '请在设备页核对桌面会话是否已关闭。', 'device-agent-warning'));
    group.append(reply);
    return group;
  }

  function renderChat(force = false) {
    refreshComposer();
    const outgoing = pending.get(active);
    const turns = [...new Map([...olderTurns, ...(conversation ? conversation.turns : [])]
      .map(turn => [turn.id, turn])).values()];
    if (outgoing && !turns.some(turn => turn.id === outgoing.id)) turns.push(outgoing);
    const signature = JSON.stringify([active, previous, turns]);
    if (!force && signature === lastDisplay) return;
    lastDisplay = signature;
    const stick = force || log.scrollHeight - log.scrollTop - log.clientHeight < 64;
    const content = [];
    if (previous) {
      const earlier = node('button', '更早的消息', 'device-agent-earlier');
      earlier.type = 'button'; earlier.onclick = () => loadEarlier(earlier);
      content.push(earlier);
    }
    if (!turns.length) content.push(node('p', '开始一段新会话，或从「会话」继续。', 'device-agent-empty'));
    for (const turn of turns) content.push(renderTurn(turn));
    log.replaceChildren(...content);
    if (stick) log.scrollTop = log.scrollHeight;
  }

  function refreshLater() {
    clearTimeout(pollTimer);
    if (pane.hidden) return;
    if (history.hidden && active && running()) pollTimer = setTimeout(() => loadChat(active), pending.has(active) ? 450 : 850);
  }

  async function loadChat(id, force) {
    if (!id || pane.hidden) return;
    const seq = ++chatReadSeq;
    try {
      const data = await api('/api/device-agent/chats?chat_id=' + encodeURIComponent(id));
      if (active !== id || seq !== chatReadSeq) return;
      if (!conversation && data.chat.source !== 'web') settings.open = false;
      conversation = data;
      if (!olderTurns.length) previous = data.previous;
      renderChat(force);
    } catch (error) {
      if (active !== id || seq !== chatReadSeq || pending.has(id)) return;
      log.replaceChildren(node('p', error.message, 'device-agent-warning'));
      if (error.status === 404) remember('');
    } finally {
      if (active === id && seq === chatReadSeq) refreshLater();
    }
  }

  async function loadEarlier(button) {
    const id = active, cursor = previous;
    if (!cursor) return;
    button.disabled = true;
    try {
      const data = await api('/api/device-agent/chats?' + new URLSearchParams({chat_id: id, before: cursor}));
      if (active !== id || previous !== cursor) return;
      const scroll = log.scrollHeight;
      olderTurns = [...data.turns, ...olderTurns];
      previous = data.previous;
      renderChat();
      log.scrollTop += log.scrollHeight - scroll;
    } catch (error) {
      button.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  }

  async function loadList(cursor = '') {
    const generation = ++listRequest;
    const state = $('device-agent-list-status');
    const query = {before: cursor, q: search.value.trim(), source: sourceFilter.value};
    if (!cursor) { next = ''; list.replaceChildren(); }
    more.hidden = !next; more.disabled = true;
    state.textContent = '正在读取会话…';
    try {
      const result = await api('/api/device-agent/chats?' + new URLSearchParams(query));
      if (generation !== listRequest) return;
      next = result.next;
      for (const chat of result.chats) {
        const button = node('button', undefined, 'device-agent-chat');
        button.type = 'button';
        button.setAttribute('aria-current', String(chat.id === active));
        button.append(userText('strong', chat.title), node('time', timestamp(chat.updated)));
        const line = [sources[chat.source], chat.target || '设备概览', states[chat.state]].filter(Boolean).join(' · ');
        button.append(userText('small', line));
        button.onclick = () => selectChat(chat.id);
        list.append(button);
      }
      state.textContent = list.childElementCount ? '' : query.q || query.source ? '没有匹配的会话' : '还没有会话';
    } catch (error) {
      if (generation === listRequest) state.textContent = error.message;
    } finally {
      if (generation === listRequest) { more.hidden = !next; more.disabled = false; }
    }
  }

  function showHistory(show) {
    history.hidden = !show;
    log.hidden = show;
    historyToggle.setAttribute('aria-expanded', String(show));
    refreshComposer();
    if (show) { loadList(); search.focus(); }
    else if (!message.disabled) message.focus();
    refreshLater();
  }

  function selectChat(id) {
    active = id; conversation = null; olderTurns = []; previous = ''; message.value = '';
    lastDisplay = ''; remember(id); resetPermissions(); showHistory(false);
    renderChat(true);
    if (id) {
      log.replaceChildren(node('p', '正在读取聊天记录…', 'device-agent-empty'));
      loadChat(id, true);
    }
  }

  function open(show) {
    if (show && pane.hidden) document.dispatchEvent(new Event('decklab:before-sidebar-open'));
    pane.hidden = !show;
    $('workspace').classList.toggle('agent-open', show);
    toggle.setAttribute('aria-expanded', String(show));
    if (show && restricted.hidden) {
      settings.open = !available && (!conversation || conversation.chat.source === 'web');
      if (!active && remembered()) selectChat(remembered());
      else if (!active || !history.hidden) showHistory(true);
      else { updateTarget(); loadChat(active); }
      if (!available && !configured) url.focus();
      if (available && !boardCommandSupport) loadSettings(false);
    } else if (show) {
      close.focus();
    } else {
      clearTimeout(pollTimer);
      toggle.focus();
    }
  }

  toggle.onclick = () => open(pane.hidden);
  close.onclick = () => open(false);
  newChat.onclick = () => selectChat('');
  historyToggle.onclick = () => showHistory(history.hidden);
  more.onclick = () => loadList(next);
  search.oninput = () => {
    clearTimeout(searchTimer); ++listRequest;
    searchTimer = setTimeout(() => loadList(), 180);
  };
  sourceFilter.onchange = () => { clearTimeout(searchTimer); loadList(); };
  global.DeckLabDeviceAgent = {
    selectionChanged: updateTarget,
    openArchive(id) { open(true); if (restricted.hidden) selectChat(id); },
    async openCaseReplay(run_id, case_id, current) {
      const query = {run_id, case_id};
      const data = await api('/api/visual-case-replay?' + new URLSearchParams(query));
      if (!current()) return;
      const steps = new Map(data.steps.map((event, index) => [index, event]));
      const frames = new Map(Object.entries(data.frames));
      const used = new Set(data.steps.map(stepFrame));
      for (const [id, frame] of frames) {
        if (!used.has(id)) steps.set(steps.size, {tool:'capture_desktop', phase:'tool-end', ok:true, frame});
      }
      if (!openReplay({state: data.run_state}, steps, frames, null, query)) throw new Error('这项用例尚无可回放画面');
    }
  };
  pane.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !event.defaultPrevented) {
      if (!history.hidden) showHistory(false);
      else open(false);
    }
  });
  message.oninput = refreshComposer;
  message.onkeydown = event => {
    if (event.key === 'Enter' && !event.shiftKey && !event.isComposing && !send.disabled) {
      event.preventDefault(); form.requestSubmit();
    }
  };
  form.onsubmit = async event => {
    event.preventDefault();
    const text = message.value.trim();
    if (send.disabled || !text) return;
    const board = selected(), current = approval(board);
    const permissionsCurrent = Boolean(permissionTarget) && permissionTarget === current;
    const share = permissionsCurrent && serial.checked;
    const allowCommands = permissionsCurrent && commands.checked;
    const mode = permissionsCurrent ? desktop.value : 'none';
    const allowCases = permissionsCurrent && visualCases.checked;
    const id = active || identity(), request = identity();
    active = id; remember(id); message.value = ''; resetPermissions();
    $('device-agent-permissions').open = false;
    pending.set(id, {id: request, message: text, state: 'running', started: Date.now(), events: []});
    renderChat(true); refreshLater();
    try {
      const data = await api('/api/device-agent', {chat_id: id, request_id: request, message: text,
        key: board ? board.key : '', connection_id: board ? board.connection_id || '' : '',
        share_serial: share, desktop: allowCases && !boardCommandSupport ? 'none' : mode, allow_visual_cases: allowCases,
        allow_board_commands: allowCommands, share_terminal: terminalObserveSupport && permissionsCurrent && !!board.serial,
        stream_answer:true});
      pending.delete(id);
      if (active === id) {
        await loadChat(id);
        if (data.history_error) log.append(node('p', data.history_error, 'device-agent-warning'));
      }
    } catch (error) {
      pending.delete(id);
      if (active === id) {
        await loadChat(id);
        log.append(node('p', error.message, 'device-agent-warning'));
        if (!conversation) { active = ''; remember(''); }
      }
    } finally {
      refreshComposer(); refreshLater();
    }
  };

  function showRuntime(data, fill) {
    const wasRestricted = !restricted.hidden;
    restricted.hidden = true;
    settings.hidden = historyToggle.hidden = newChat.hidden = targetLabel.hidden = false;
    clearTimeout(preparing);
    available = data.available === true; configured = data.configured === true;
    boardCommandSupport = data.board_commands === true;
    terminalObserveSupport = data.terminal_observe === true;
    if (fill) url.value = data.url || '';
    key.required = !configured;
    key.placeholder = configured ? '已保存，留空沿用' : '';
    check.disabled = !available;
    runtime.textContent = ({ready: 'Hermes 容器已就绪', unconfigured: '填写模型地址和 API Key 后即可启用',
      'docker-missing': '请在控制机安装 Docker', 'docker-unavailable': '请启动 Docker 并使用 Linux 容器模式，然后再次保存',
      'image-unavailable': 'Hermes 镜像准备失败，检查 Docker 后再次保存',
      preparing: '正在准备 Hermes 容器，首次启用需要下载镜像…'})[data.runtime] || '';
    if (data.runtime === 'preparing') preparing = setTimeout(() => loadSettings(false), 1500);
    toggle.hidden = false;
    updateTarget();
    if (wasRestricted && !pane.hidden) open(true);
  }

  function showRestricted(reason) {
    clearTimeout(preparing);
    clearTimeout(pollTimer);
    clearTimeout(searchTimer);
    ++listRequest;
    available = configured = boardCommandSupport = terminalObserveSupport = false;
    active = ''; conversation = null; olderTurns = []; previous = ''; lastDisplay = '';
    url.value = key.value = message.value = sourceFilter.value = '';
    heading.textContent = executors.web;
    list.replaceChildren(); log.replaceChildren();
    historyToggle.setAttribute('aria-expanded', 'false');
    settings.hidden = historyToggle.hidden = newChat.hidden = targetLabel.hidden = true;
    history.hidden = log.hidden = form.hidden = true;
    restricted.hidden = toggle.hidden = false;
    $('device-agent-access-message').textContent = reason ||
      '设备助手需要主访问权限。请在控制机使用本机地址访问，或为远程访问配置主访问凭证。';
    if (!pane.hidden) close.focus();
  }

  async function loadSettings(fill) {
    const request = {};
    settingsRead = request;
    try {
      const data = await api('/api/device-agent');
      if (settingsRead === request) showRuntime(data, fill);
    } catch (error) {
      if (settingsRead !== request) return;
      if (error.status === 401 || error.status === 403) showRestricted();
      else showRestricted(error.status === 503 ? error.message : '暂时无法读取设备助手状态，请重新检查。');
    }
  }

  $('device-agent-retry').onclick = () => loadSettings(true);

  $('device-agent-config-form').onsubmit = async event => {
    event.preventDefault();
    settingsRead = null; clearTimeout(preparing); save.disabled = check.disabled = true;
    try {
      const data = await api('/api/device-agent/config', {url: url.value.trim(), key: key.value.trim()});
      showRuntime(data, true);
      if (data.available) settings.open = false;
    } catch (error) {
      if (error.status === 403) showRestricted();
      else runtime.textContent = error.message;
    } finally {
      key.value = ''; save.disabled = false; check.disabled = !available;
    }
  };

  check.onclick = async () => {
    check.disabled = save.disabled = true;
    runtime.textContent = '正在用样图检查已保存的模型…';
    try {
      const data = await api('/api/device-agent/check', {});
      runtime.textContent = data.answer;
    } catch (error) {
      if (error.status === 403) showRestricted();
      else runtime.textContent = error.message;
    } finally {
      check.disabled = !available;
      save.disabled = false;
    }
  };

  loadSettings(true);
})(window);
