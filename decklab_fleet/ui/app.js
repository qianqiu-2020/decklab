(() => {
  'use strict';
  const el = id => document.getElementById(id);
  const form = el('operation-form');
  const api = '/api/fleet';
  const states = {queued: '排队中', claiming: '等待工位确认', active: '已分配', releasing: '正在释放',
    released: '已释放', recovery: '待核实', ok: '已确认', sent: '等待回执', failed: '失败', busy: '占用中', unknown: '结果待核实'};
  let token = '', allocationId = '', commandId = '', pollId = 0, busy = false, generation = 0;
  let requestSnapshot = null, pendingCommand = null, latestReceipt = null;
  const operationNames = {claim: '工位占用', renew: '续租', release: '释放', 'flash-selection': '刷机分区选择'};
  for (const option of form.elements.operation.options) operationNames[option.value] = option.text;

  function message(text, error = false) {
    el('status').textContent = text;
    el('status').classList.toggle('error', error);
  }
  async function request(path, body) {
    const headers = {Authorization: 'Bearer ' + token};
    if (body) headers['Content-Type'] = 'application/json';
    const response = await fetch(api + path, {method: body ? 'POST' : 'GET', headers,
      body: body ? JSON.stringify(body) : undefined, cache: 'no-store', credentials: 'omit',
      referrerPolicy: 'no-referrer', redirect: 'error'});
    const data = await response.json();
    if (!response.ok) throw new Error(data.error || data.code || String(response.status));
    return data;
  }
  function randomId() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');
  }
  function element(name, text) {
    const node = document.createElement(name);
    if (text != null) node.textContent = text;
    return node;
  }
  function stableRender(node, data, render) {
    const key = JSON.stringify(data);
    if (node.dataset.rows === key) return;
    node.dataset.rows = key;
    node.replaceChildren(...render());
  }
  function listItems(node, items, selected, title, choose) {
    stableRender(node, [items, selected], () => items.length ? items.map(item => {
      const li = element('li'), button = element('button', title(item));
      button.type = 'button';
      if (item.id === selected) button.setAttribute('aria-current', 'true');
      button.addEventListener('click', () => choose(item.id));
      li.append(button);
      return li;
    }) : [element('li', '暂无记录')]);
  }
  function renderResources(resources) {
    stableRender(el('resources'), resources, () => {
      if (!resources.length) {
        const row = element('tr'), cell = element('td', '当前项目没有已共享的资源。');
        cell.colSpan = 4;
        row.append(cell);
        return [row];
      }
      return resources.map(r => {
        const row = element('tr'), identity = element('td', r.model || r.id);
        identity.append(element('small', r.serial || r.id));
        const state = !r.online ? '节点离线' : r.conflict ? '身份冲突' : r.paused ? '暂停接单' : r.available ? '可申请' : '不可分配';
        row.append(identity, element('td', r.node_name), element('td', r.capabilities.join(' · ')), element('td', state));
        return row;
      });
    });
    const models = Array.from(new Set(resources.map(r => r.model).filter(Boolean)));
    stableRender(el('models'), models, () => models.map(m => {
      const option = element('option');
      option.value = m;
      return option;
    }));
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
      allocationId = id;
      commandId = '';
      el('receipt').hidden = el('follow').hidden = true;
      latestReceipt = null;
      form.reset();
      updateFields();
    }
    refresh();
  }
  function renderAllocation(a) {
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
      renderResources(resources.resources);
      stableRender(el('nodes'), nodes.nodes, () => nodes.nodes.length ? nodes.nodes.map(n =>
        element('li', [n.name, n.pool === 'rack' ? '机房' : '个人工位', n.revoked ? '已撤销' : !n.online ? '离线'
          : n.paused ? '暂停接单' : '在线'].join(' · '))) : [element('li', '尚无已注册的节点。')]);
      if (!allocationId && requests.allocations.length) allocationId = requests.allocations[0].id;
      listItems(el('requests'), requests.allocations, allocationId, a =>
        [states[a.state] || a.state, a.model || a.serial || '任意板型', a.id.slice(0, 8)].join(' · '), selectAllocation);
      const a = requests.allocations.find(item => item.id === allocationId);
      renderAllocation(a);
      if (a) {
        const commands = await request(selectionPath() + '/commands');
        if (revision !== generation) return;
        listItems(el('commands'), commands.commands, commandId,
          c => (operationNames[c.kind] || c.kind) + ' · ' + (states[c.status] || c.status) + ' · ' + c.id.slice(0, 8),
          id => { commandId = id; refresh(); });
        if (commandId) {
          const result = await request(selectionPath() + '/commands/' + encodeURIComponent(commandId));
          if (revision !== generation) return;
          latestReceipt = result.command.result || {};
          const terminal = typeof latestReceipt.data_b64 === 'string';
          let receipt;
          if (terminal) {
            const bytes = Uint8Array.from(atob(latestReceipt.data_b64), c => c.charCodeAt(0));
            receipt = (latestReceipt.gap ? '部分早期输出已归档。\n' : '') + new TextDecoder().decode(bytes);
            if (!receipt) receipt = '当前偏移暂无新输出。';
          } else {
            receipt = JSON.stringify(result.command, null, 2);
          }
          const canFollow = a.state === 'active' || a.state === 'recovery' && (!latestReceipt.session_id || a.expires * 1000 > Date.now());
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
    token = allocationId = commandId = '';
    requestSnapshot = pendingCommand = latestReceipt = null;
    el('dashboard').hidden = el('logout').hidden = true;
    el('login').hidden = false;
    for (const id of ['resources', 'models', 'requests', 'commands', 'summary', 'receipt', 'nodes']) {
      el(id).replaceChildren();
      delete el(id).dataset.rows;
    }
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
    commandId = data.command.id;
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
  document.addEventListener('visibilitychange', () => document.hidden ? clearTimeout(pollId) : refresh());
  el('mcp').textContent = location.origin + '/mcp';
  updateFields();
})();
