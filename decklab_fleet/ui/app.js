(() => {
  'use strict';
  const {h, render} = window.preact;
  const el = id => document.getElementById(id);
  const form = el('operation-form');
  const api = '/api/fleet';
  const states = {queued: '排队中', claiming: '等待工位确认', active: '已分配', releasing: '正在释放',
    released: '已释放', recovery: '待核实', ok: '已确认', sent: '等待回执', failed: '失败', busy: '占用中', unknown: '结果待核实'};
  let token = '', allocationId = '', commandId = '', pollId = 0, busy = false, generation = 0;
  let requestSnapshot = null, pendingCommand = null, latestReceipt = null;
  let view = null, allocation = null;
  const operationNames = {claim: '工位占用', renew: '续租', release: '释放', 'flash-selection': '刷机分区选择'};
  for (const option of form.elements.operation.options) operationNames[option.value] = option.text;

  function message(text, error = false) {
    el('status').textContent = text;
    el('status').classList.toggle('error', error);
  }
  async function request(path, body, signal) {
    const headers = {Authorization: 'Bearer ' + token};
    if (body) headers['Content-Type'] = 'application/json';
    const response = await fetch(api + path, {method: body ? 'POST' : 'GET', headers, signal,
      body: body ? JSON.stringify(body) : undefined, cache: 'no-store', credentials: 'omit',
      referrerPolicy: 'no-referrer', redirect: 'error'});
    const data = await response.json();
    if (!response.ok) throw new Error(data.error || data.code || String(response.status));
    return data;
  }
  function randomId() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');
  }
  function SelectableList({items, selected, title, choose}) {
    if (!items.length) return h('li', null, '暂无记录');
    return items.map(item => h('li', {key: item.id},
      h('button', {type: 'button', 'aria-current': item.id === selected ? 'true' : null,
        onClick: () => choose(item.id)}, title(item))));
  }
  function ResourceRows({resources}) {
    if (!resources.length) return h('tr', null, h('td', {colSpan: 4}, '当前项目没有已共享的资源。'));
    return resources.map(r => {
      const state = !r.online ? '节点离线' : r.conflict ? '身份冲突' : r.paused ? '暂停接单' : r.available ? '可申请' : '不可分配';
      return h('tr', {key: r.node_id + '/' + r.id},
        h('td', null, r.model || r.id, h('small', null, r.serial || r.id)),
        h('td', null, r.node_name), h('td', null, r.capabilities.join(' · ')), h('td', null, state));
    });
  }
  function NodeList({nodes}) {
    if (!nodes.length) return h('li', null, '尚无已注册的节点。');
    return nodes.map(n => {
      const state = n.revoked ? '已撤销' : !n.online ? '离线' : n.paused ? '暂停接单' : '在线';
      return h('li', {key: n.id}, [n.name, n.pool === 'rack' ? '机房' : '个人工位', state].join(' · '));
    });
  }
  function outputBytes(encoded) {
    return Uint8Array.from(atob(encoded), char => char.charCodeAt(0));
  }
  function allocationTitle(a) {
    return [states[a.state] || a.state, a.model || a.serial || '任意板型', a.id.slice(0, 8)].join(' · ');
  }
  function commandTitle(c) {
    return [operationNames[c.kind] || c.kind, states[c.status] || c.status, c.id.slice(0, 8)].join(' · ');
  }
  function showCommand(id) {
    if (commandId !== id) {
      stopWatching(true);
      latestReceipt = null;
      el('watch-terminal').hidden = el('follow').hidden = true;
    }
    commandId = id;
  }
  function selectCommand(id) {
    showCommand(id);
    refresh();
  }
  function updateFields() {
    const value = form.elements.operation.value;
    for (const label of form.querySelectorAll('label[data-for]')) {
      label.hidden = !label.dataset.for.split(' ').includes(value);
      for (const input of label.querySelectorAll('input, textarea, select')) input.disabled = label.hidden;
    }
  }
  function selectAllocation(id) {
    if (allocationId !== id) {
      generation++;
      stopWatching(true);
      allocation = null;
      allocationId = id;
      showCommand('');
      render(null, el('commands'));
      el('receipt').hidden = el('follow').hidden = true;
      latestReceipt = null;
      form.reset();
      updateFields();
    }
    refresh();
  }
  function renderAllocation(a) {
    allocation = a;
    if (!canWatch()) {
      stopWatching(true);
      el('watch-terminal').hidden = true;
    }
    const active = a && a.state === 'active';
    const recovery = a && a.state === 'recovery';
    const relinquishable = a && ['active', 'claiming', 'queued', 'recovery'].includes(a.state);
    el('allocation-actions').hidden = !relinquishable;
    el('lease-form').hidden = !active;
    el('release').textContent = a && a.state === 'queued' ? '取消申请' : '释放资源';
    el('release').disabled = busy;
    form.hidden = !(active || recovery);
    for (const opt of form.elements.operation.options) {
      opt.disabled = recovery && !(opt.value === 'task-get' || opt.value === 'terminal-close'
        || opt.value === 'terminal-read' && a.expires * 1000 > Date.now());
    }
    if (form.elements.operation.selectedOptions[0]?.disabled) {
      form.elements.operation.value = 'task-get';
      updateFields();
    }
    el('summary').textContent = a ? [states[a.state] || a.state, a.serial || a.model || '任意板型',
      a.capabilities.join(' · '), a.expires ? '到期 ' + new Date(a.expires * 1000).toLocaleTimeString() : '',
      'ID ' + a.id].filter(Boolean).join('　') : '请选择一条申请。';
    el('history').hidden = !a;
  }
  function selectionPath() { return '/allocations/' + encodeURIComponent(allocationId); }
  async function refresh() {
    clearTimeout(pollId);
    if (!token || el('dashboard').hidden) return;
    const revision = ++generation;
    try {
      const [resources, requests, nodes] = await Promise.all([request('/resources'), request('/allocations'), request('/nodes')]);
      if (revision !== generation) return;
      render(h(ResourceRows, {resources: resources.resources}), el('resources'));
      const models = new Set(resources.resources.map(item => item.model).filter(Boolean));
      render(Array.from(models, model => h('option', {key: model, value: model})), el('models'));
      render(h(NodeList, {nodes: nodes.nodes}), el('nodes'));
      if (!allocationId && requests.allocations.length) allocationId = requests.allocations[0].id;
      render(h(SelectableList, {items: requests.allocations, selected: allocationId,
        title: allocationTitle, choose: selectAllocation}), el('requests'));
      const a = requests.allocations.find(item => item.id === allocationId);
      renderAllocation(a);
      if (a) {
        const commands = await request(selectionPath() + '/commands');
        if (revision !== generation) return;
        render(h(SelectableList, {items: commands.commands, selected: commandId,
          title: commandTitle, choose: selectCommand}), el('commands'));
        if (commandId) {
          const result = await request(selectionPath() + '/commands/' + encodeURIComponent(commandId));
          if (revision !== generation) return;
          latestReceipt = result.command.result || {};
          const terminal = typeof latestReceipt.data_b64 === 'string';
          let receipt;
          if (terminal) {
            const bytes = outputBytes(latestReceipt.data_b64);
            receipt = (latestReceipt.gap ? '部分早期输出已归档。\n' : '') + new TextDecoder().decode(bytes);
            if (!receipt) receipt = '当前偏移暂无新输出。';
          } else {
            receipt = JSON.stringify(result.command, null, 2);
          }
          const canFollow = a.state === 'active' || a.state === 'recovery' && (!latestReceipt.session_id || a.expires * 1000 > Date.now());
          el('watch-terminal').hidden = !canWatch() || result.command.status !== 'ok'
            || !['terminal-open', 'terminal-read'].includes(result.command.kind) || !latestReceipt.session_id;
          el('follow').hidden = !(latestReceipt.session_id || latestReceipt.task_id) || !canFollow;
          el('follow').textContent = latestReceipt.session_id ? (terminal ? '读取下一段输出' : '读取会话输出') : '查询任务状态';
          if (el('receipt').textContent !== receipt) el('receipt').textContent = receipt;
          el('receipt').hidden = false;
        }
      }
    } catch (e) {
      if (revision === generation) message('读取项目状态失败 · ' + e.message, true);
    } finally {
      if (revision === generation && token && !document.hidden) pollId = setTimeout(refresh, 4000);
    }
  }
  function reset() {
    clearTimeout(pollId);
    generation++;
    stopWatching(true);
    allocation = null;
    el('watch-terminal').hidden = true;
    token = allocationId = commandId = '';
    requestSnapshot = pendingCommand = latestReceipt = null;
    el('dashboard').hidden = el('logout').hidden = true;
    el('login').hidden = false;
    for (const id of ['resources', 'models', 'requests', 'commands', 'nodes']) render(null, el(id));
    el('summary').textContent = el('receipt').textContent = '';
    el('receipt').hidden = el('follow').hidden = true;
    form.reset();
    el('request-form').reset();
    el('auth-form').reset();
    updateFields();
    message('');
  }
  async function mutate(button, callback) {
    if (busy) return;
    const owner = token;
    busy = button.disabled = true;
    try {
      await callback();
    } catch (e) {
      if (owner === token) message('操作未确认，请刷新并核对原申请或操作记录。' + e.message, true);
    } finally {
      busy = button.disabled = false;
      if (owner === token) refresh();
    }
  }
  async function command(kind, args) {
    const id = allocationId, owner = token;
    const signature = JSON.stringify([id, kind, args]);
    if (pendingCommand?.signature !== signature) pendingCommand = {signature, id: randomId()};
    const data = await request(selectionPath() + '/commands', {request_id: pendingCommand.id, kind, args});
    if (owner === token) pendingCommand = null;
    if (id !== allocationId || owner !== token) return;
    showCommand(data.command.id);
    message('已提交，可在操作记录查看回执。');
  }
  el('auth-form').addEventListener('submit', async event => {
    event.preventDefault();
    const revision = ++generation, input = event.currentTarget.elements.token;
    token = input.value.trim();
    try {
      await request('/resources');
      if (revision !== generation) return;
      input.value = '';
      el('login').hidden = true;
      el('dashboard').hidden = el('logout').hidden = false;
      message('');
      await refresh();
    } catch (e) {
      if (revision !== generation) return;
      token = '';
      message('无法连接项目 · ' + e.message, true);
    }
  });
  el('request-form').addEventListener('submit', event => {
    event.preventDefault();
    const fields = event.currentTarget.elements, owner = token;
    mutate(event.submitter, async () => {
      const spec = {capabilities: fields.caps.value.split(/[,，\s]+/).filter(Boolean), ttl: Number(fields.minutes.value) * 60};
      if (fields.model.value.trim()) spec.model = fields.model.value.trim();
      // On a lost response the same form submission must address the original request.
      const signature = JSON.stringify(spec);
      if (requestSnapshot?.signature !== signature) requestSnapshot = {signature, id: randomId()};
      const data = await request('/allocations', {...spec, request_id: requestSnapshot.id});
      if (owner !== token) return;
      requestSnapshot = null;
      selectAllocation(data.allocation.id);
      message('申请已提交。');
    });
  });
  el('lease-form').addEventListener('submit', event => {
    event.preventDefault();
    const ttl = Number(event.currentTarget.elements.minutes.value) * 60;
    mutate(event.submitter, () => command('renew', {ttl}));
  });
  el('release').addEventListener('click', event => mutate(event.currentTarget, () => command('release', {})));
  form.elements.operation.addEventListener('change', updateFields);
  form.addEventListener('submit', event => {
    event.preventDefault();
    mutate(event.submitter, async () => {
      const f = form.elements;
      let args, kind = f.operation.value;
      switch (kind) {
        case 'flash-capabilities': args = {}; break;
        case 'flash-preview-selection':
          kind = 'flash-selection';
          args = {task_id: f.taskId.value.trim(), layout_digest: f.layoutDigest.value.trim(), preview: true,
            selections: JSON.parse(f.selections.value || '[]')};
          break;
        case 'flash-confirm-selection':
          kind = 'flash-selection';
          args = {task_id: f.taskId.value.trim(), layout_digest: f.layoutDigest.value.trim(), preview: false, plan_id: f.planId.value.trim()};
          break;
        case 'task-start': args = {kind: f.taskKind.value.trim(), params: JSON.parse(f.params.value || '{}')}; break;
        case 'task-get': args = {task_id: f.taskId.value.trim()}; break;
        case 'terminal-open': args = {channel: f.channel.value}; break;
        case 'terminal-read': args = {session_id: f.sessionId.value.trim(), offset: Number(f.offset.value)}; break;
        case 'terminal-write': args = {session_id: f.sessionId.value.trim(), text: f.text.value}; break;
        case 'terminal-close': args = {session_id: f.sessionId.value.trim()}; break;
      }
      await command(kind, args);
    });
  });
  function canWatch() {
    return allocation?.id === allocationId && allocation.state === 'active' && allocation.expires * 1000 > Date.now();
  }
  function stopWatching(clear = false) {
    if (view) {
      clearTimeout(view.timer);
      view.controller?.abort();
      view.controller = null;
    }
    el('watch-terminal').textContent = '持续旁观';
    el('watch-terminal').setAttribute('aria-pressed', 'false');
    if (clear) {
      view = null;
      el('watch-output').textContent = '';
      el('watch-output').hidden = true;
    }
  }
  function nextRead(current, signal, delay = 0) {
    current.timer = setTimeout(async () => {
      if (signal.aborted || view !== current) return;
      if (document.hidden || !canWatch()) {
        stopWatching(!canWatch());
        return;
      }
      try {
        // A lost POST or pause retains its request key until this read is acknowledged.
        const path = '/allocations/' + current.allocationId + '/commands';
        const result = current.commandId
          ? await request(path + '/' + current.commandId, null, signal)
          : await request(path, {request_id: current.requestId, kind: 'terminal-read',
            args: {session_id: current.sid, offset: current.off}}, signal);
        if (signal.aborted || view !== current) return;
        if (!canWatch()) { stopWatching(true); return; }
        const command = result.command;
        if (command?.allocation_id !== current.allocationId || command.kind !== 'terminal-read'
            || !/^[0-9a-f]{32}$/.test(command.id)
            || (current.commandId && command.id !== current.commandId)) throw new Error('读取回执与当前请求不符');
        current.commandId = command.id;
        if (command.status === 'queued' || command.status === 'sent') {
          nextRead(current, signal, 900);
          return;
        }
        const reply = command.result;
        if (command.status !== 'ok' || reply?.session_id !== current.sid || typeof reply.data_b64 !== 'string') {
          throw new Error(reply?.error || '工位未确认此次读取');
        }
        const bytes = outputBytes(reply.data_b64);
        const start = reply.off - bytes.length;
        if (!Number.isSafeInteger(reply.off) || start < current.off || (start > current.off) !== reply.gap) {
          throw new Error('终端输出偏移与回执不符');
        }
        const pre = el('watch-output');
        const atEnd = pre.scrollHeight - pre.clientHeight - pre.scrollTop < 12;
        let text = reply.gap ? current.decoder.decode() + '\n[部分输出已超出会话缓冲区]\n' : '';
        const end = reply.alive === false && bytes.length < 16384;
        text += current.decoder.decode(bytes, {stream: !end});
        if (text) {
          pre.textContent = (pre.textContent + text).slice(-65536);
          if (atEnd) pre.scrollTop = pre.scrollHeight;
        }
        current.off = reply.off;
        current.commandId = '';
        current.requestId = randomId();
        if (end) {
          stopWatching();
          message('终端会话已结束。');
          return;
        }
        nextRead(current, signal, bytes.length ? 200 : 2000);
      } catch (error) {
        if (!signal.aborted && view === current) {
          stopWatching();
          message('持续旁观已暂停 · ' + error.message, true);
        }
      }
    }, delay);
  }
  el('watch-terminal').addEventListener('click', () => {
    if (view?.controller) { stopWatching(); return; }
    if (!latestReceipt?.session_id || !canWatch() || document.hidden) return;
    if (!view) {
      view = {allocationId, sid: latestReceipt.session_id, off: latestReceipt.off || 0,
        commandId: '', requestId: randomId(), decoder: new TextDecoder()};
      if (typeof latestReceipt.data_b64 === 'string') {
        const bytes = outputBytes(latestReceipt.data_b64);
        el('watch-output').textContent = view.decoder.decode(bytes, {stream: true});
      }
    }
    view.controller = new AbortController();
    el('watch-output').hidden = false;
    el('watch-terminal').textContent = '停止旁观';
    el('watch-terminal').setAttribute('aria-pressed', 'true');
    nextRead(view, view.controller.signal);
  });
  el('follow').addEventListener('click', event => {
    if (!latestReceipt) return;
    const r = latestReceipt, f = form.elements;
    if (r.session_id) {
      f.sessionId.value = r.session_id;
      f.offset.value = r.off || 0;
      f.operation.value = 'terminal-read';
    } else {
      f.taskId.value = r.task_id;
      f.operation.value = 'task-get';
    }
    updateFields();
    mutate(event.currentTarget, () => r.session_id
      ? command('terminal-read', {session_id: r.session_id, offset: r.off || 0})
      : command('task-get', {task_id: r.task_id}));
  });
  el('refresh').addEventListener('click', refresh);
  el('logout').addEventListener('click', reset);
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      clearTimeout(pollId);
      stopWatching();
    } else refresh();
  });
  el('mcp').textContent = location.origin + '/mcp';
  updateFields();
})();
