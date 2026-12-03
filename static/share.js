(function () {
  'use strict';
  var button = document.getElementById('b-share');
  var status = document.getElementById('share-status');
  var deviceShare = document.getElementById('b-device-share');
  var deviceShareStatus = document.getElementById('device-share-status');
  var shareButtons = [button, deviceShare];
  function shareStatus(text) {
    status.textContent = deviceShareStatus.textContent = text;
  }
  var dialog = document.getElementById('agent-share-dialog');
  var topAgent = document.getElementById('b-agent-share-all');
  var deviceAgent = document.getElementById('b-agent-share');
  var scope = document.getElementById('agent-share-scope');
  var mcpEndpointField = document.getElementById('agent-share-endpoint');
  var endpointCopy = document.getElementById('agent-share-copy-endpoint');
  var mcpStatus = document.getElementById('agent-share-mcp-status');
  var addressMode = document.getElementById('agent-share-address-mode');
  var address = document.getElementById('agent-share-url');
  var hint = document.getElementById('agent-share-hint');
  var output = document.getElementById('agent-share-text');
  var agentStatus = document.getElementById('agent-share-status');
  var create = document.getElementById('agent-share-create');
  var copyButton = document.getElementById('agent-share-copy');
  var grants = document.getElementById('agent-share-grants');
  var openAccess = false;
  var canPageShare = false;
  var selected = null;
  var lanHosts = [];
  var publicOrigin = '', localOrigin = '', shareHostAllowed = false, dedicatedHTTPS = false;
  var instructions = null;
  var mcpEnabled = false;
  var mcpPath = '';
  var mcpError = '正在检查服务端 MCP…';
  var dialogVersion = 0;
  var creating = false;
  var creatingScope = '';

  fetch('/api/access', { cache: 'no-store' }).then(function (response) { return response.json(); })
    .then(function (access) {
      if (window.DeckLabI18n) window.DeckLabI18n.setDefaultLocale(access.default_language);
      openAccess = !!access.open_access;
      mcpEnabled = access.mcp_enabled === true;
      mcpPath = access.mcp_url || '';
      mcpError = access.mcp_error || '服务端 MCP 尚未启用，请联系上位机管理员。';
      lanHosts = Array.isArray(access.lan_hosts) ? access.lan_hosts : [];
      publicOrigin = access.public_origin || '';
      dedicatedHTTPS = access.dedicated_https === true;
      localOrigin = access.local_origin || '';
      shareHostAllowed = access.share_host_allowed === true;
      if (publicOrigin && addressMode.options) addressMode.options[1].textContent = '工位对外地址';
      canPageShare = openAccess || !!access.share_enabled;
      button.hidden = !canPageShare;
      deviceShare.hidden = false;
      shareButtons.forEach(function (element) { element.disabled = !canPageShare; });
      deviceShare.title = canPageShare
        ? '链接默认打开此设备；网页授权仍可访问全部设备'
        : '当前凭证无权创建网页分享链接';
      // Selecting a board in this URL does not narrow the web credential.
      var shareText = Array.from(deviceShare.childNodes || []).find(function (node) { return node.nodeType === 3 && node.nodeValue.trim(); });
      if (shareText) shareText.nodeValue = '此设备链接（全站权限）';
      [topAgent, deviceAgent].forEach(function (element) {
        element.disabled = !access.agent_share_enabled;
        element.title = access.agent_share_enabled ? (element === topAgent
          ? '默认授权全部设备，可在授权范围中更改' : '默认仅授权此设备，可在授权范围中更改')
          : '当前访问凭证无权生成 Agent 授权';
      });
      if (dialog.open) { renderInstructions(); updateHint(); }
    }).catch(function () {
      shareButtons.forEach(function (element) { element.hidden = true; });
      topAgent.disabled = deviceAgent.disabled = true;
    });

  async function copy(text, isCurrent, sourceField) {
    if (isCurrent && !isCurrent()) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      try { await navigator.clipboard.writeText(text); return; }
      catch (_) { /* Non-secure HTTP or browser permissions may reject this API. */ }
    }
    // A rejected asynchronous Clipboard API request can outlive its dialog.
    // Do not start the synchronous fallback using credentials from an old view.
    if (isCurrent && !isCurrent()) return;
    var existingField = sourceField || (output.value === text ? output : null);
    var field = existingField || document.createElement('textarea');
    if (!existingField) {
      field.value = text;
      field.style.position = 'fixed';
      field.style.left = '0';
      field.style.top = '0';
      document.body.appendChild(field);
    }
    field.focus();
    field.select();
    var copied = document.execCommand('copy');
    if (!existingField) field.remove();
    if (!copied) throw new Error('clipboard unavailable');
  }

  function localUrl() {
    if (localOrigin) return localOrigin;
    var url = new URL(location.origin);
    url.hostname = '127.0.0.1';
    return url.origin;
  }
  function lanUrl() {
    if (publicOrigin) return publicOrigin;
    if (dedicatedHTTPS) return '';
    if (shareHostAllowed && !/^(localhost|127\.0\.0\.1|\[::1\])$/.test(location.hostname)) return location.origin;
    var host = lanHosts[0];
    if (!host) return '';
    var url = new URL(localUrl());
    url.hostname = host.includes(':') && !host.startsWith('[') ? '[' + host + ']' : host;
    return url.origin;
  }
  window.DeckLabPageShareOrigin = lanUrl;
  function selectAddress() {
    address.value = addressMode.value === 'lan' ? lanUrl() : localUrl();
    address.readOnly = !!publicOrigin || dedicatedHTTPS;
    agentStatus.textContent = address.value ? '' : (dedicatedHTTPS ? '请先配置工位对外 HTTPS 地址' : '未发现局域网地址，请在下方填写上位机 IP。');
    renderInstructions();
    updateHint();
  }

  function selectedDevice() {
    return typeof window.DeckLabShareSelection === 'function' ? window.DeckLabShareSelection() : null;
  }
  function updateHint() {
    var board = selected;
    if (scope.value === 'device') {
      hint.textContent = board && board.serial
        ? '仅允许访问 ' + board.label + '（SN ' + board.serial + '）；设备改标签后仍绑定此序列号。'
        : board && board.alive && board.connection_id
          ? '仅允许访问当前串口连接 ' + (board.label || board.dev || board.key)
            + '；无需识别设备。拔插、准备换板或采集器重启后须重新授权。'
          : '请选择一个已识别设备或在线串口连接。';
      create.disabled = !(board && (board.serial || (board.alive && board.key && board.connection_id)));
    } else {
      hint.textContent = '允许访问当前和今后接入的全部设备。';
      create.disabled = false;
    }
    if (openAccess) hint.textContent += ' 当前网页允许免登录访问，MCP 调用仍需令牌。';
    if (!mcpEnabled || !mcpEndpointField.value) create.disabled = true;
    create.hidden = !!instructions;
    copyButton.hidden = !instructions;
    output.hidden = !output.value;
    if (creating || instructions) create.disabled = true;
  }
  function baseUrl() {
    if (dedicatedHTTPS && addressMode.value !== 'local' && !publicOrigin)
      throw new Error('请先配置工位对外 HTTPS 地址');
    var url = new URL(address.value.trim());
    if (!/^https?:$/.test(url.protocol) || url.username || url.password || url.search || url.hash
        || (url.pathname !== '/' && url.pathname !== ''))
      throw new Error('服务地址应为 http(s)://上位机:端口');
    if (publicOrigin && url.origin !== (addressMode.value === 'local' ? localUrl() : publicOrigin))
      throw new Error('请使用管理员配置的工位地址');
    return url.origin;
  }
  function remoteEndpoint() {
    if (!mcpPath || mcpPath.charAt(0) !== '/' || mcpPath.slice(0, 2) === '//')
      throw new Error('服务端未提供 MCP 地址，请联系上位机管理员。');
    var origin = baseUrl();
    var endpoint = new URL(mcpPath, origin);
    if (endpoint.origin !== origin || endpoint.search || endpoint.hash)
      throw new Error('服务端 MCP 地址无效，请联系上位机管理员。');
    return endpoint.href;
  }
  function renderInstructions() {
    var endpoint = '';
    var error = mcpEnabled ? '' : mcpError;
    if (mcpEnabled) {
      try { endpoint = remoteEndpoint(); }
      catch (e) { error = e.message; }
    }
    mcpEndpointField.value = endpoint;
    endpointCopy.disabled = !endpoint;
    mcpStatus.textContent = error;
    mcpStatus.hidden = !error;
    output.value = instructions && endpoint ? JSON.stringify({ mcpServers: { decklab: {
      type: 'http', url: endpoint, headers: { Authorization: 'Bearer ' + instructions.token }
    } } }, null, 2) : '';
    copyButton.disabled = !output.value;
  }

  async function loadGrants() {
    try {
      var response = await fetch('/api/agent-grants', { cache: 'no-store' });
      var result = await response.json();
      if (!response.ok) throw new Error(result.error || '读取授权失败');
      grants.textContent = '';
      if (!result.grants.length) { grants.textContent = '尚无 Agent 授权'; return; }
      result.grants.forEach(function (grant) {
        var row = document.createElement('div');
        row.className = 'agent-grant' + (grant.revoked ? ' revoked' : '');
        var detail = document.createElement('span');
        detail.textContent = (grant.scope === 'all' ? '全部设备' : grant.scope === 'connection'
          ? '串口连接 ' + grant.key + ' · ' + grant.connection_id.slice(0, 12) : 'SN ' + grant.serial)
          + ' · ' + grant.actor + ' · ' + new Date(grant.created * 1000).toLocaleString('zh-CN')
          + (grant.revoked ? ' · 已撤销' : (grant.expires ? ' · 有效期至 ' + new Date(grant.expires * 1000).toLocaleString('zh-CN') : ' · 不限期'));
        row.appendChild(detail);
        if (!grant.revoked) {
          var revoke = document.createElement('button');
          revoke.type = 'button'; revoke.textContent = '撤销';
          revoke.addEventListener('click', async function () {
            revoke.disabled = true;
            try {
              var response = await fetch('/api/agent-revoke', { method: 'POST',
                headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id: grant.id }) });
              var result = await response.json();
              if (!response.ok) throw new Error(result.error || '撤销失败');
              if (instructions && instructions.grant.id === grant.id) {
                instructions = null;
                output.value = '';
                copyButton.disabled = true;
                updateHint();
              }
              agentStatus.textContent = result.sessions_closed
                ? '授权已撤销，相关终端会话已关闭'
                : '授权已撤销；若 collector 暂不可用，请稍后关闭遗留终端会话';
              await loadGrants();
            } catch (error) { agentStatus.textContent = error.message; revoke.disabled = false; }
          });
          row.appendChild(revoke);
        }
        grants.appendChild(row);
      });
    } catch (error) { grants.textContent = '读取授权失败：' + error.message; }
  }
  function openAgent(initialScope) {
    dialogVersion++;
    creating = false;
    scope.disabled = false;
    selected = selectedDevice();
    scope.value = initialScope;
    addressMode.value = (dedicatedHTTPS || lanUrl()) ? 'lan' : 'local';
    instructions = null;
    selectAddress();
    dialog.showModal();
    loadGrants();
  }
  topAgent.addEventListener('click', function () { openAgent('all'); });
  deviceAgent.addEventListener('click', function () { openAgent('device'); });
  scope.addEventListener('change', function () {
    if (creating) scope.value = creatingScope;
    else {
      agentStatus.textContent = '';
      instructions = null;
      output.value = '';
      copyButton.disabled = true;
    }
    updateHint();
  });
  address.addEventListener('input', function () { renderInstructions(); updateHint(); });
  addressMode.addEventListener('change', selectAddress);
  document.getElementById('agent-share-close').addEventListener('click', function () {
    invalidateAgent(); dialog.close();
  });
  function invalidateAgent() {
    dialogVersion++;
    creating = false;
    scope.disabled = false;
    output.value = ''; instructions = null; copyButton.disabled = true;
  }
  dialog.addEventListener('close', function () { if (!dialog.open) invalidateAgent(); });
  document.getElementById('agent-share-refresh').addEventListener('click', loadGrants);
  create.addEventListener('click', async function () {
    if (creating || create.disabled) return;
    var version = dialogVersion;
    creating = true;
    creatingScope = scope.value;
    scope.disabled = true;
    create.disabled = true;
    agentStatus.textContent = '正在生成授权…';
    try {
      if (!mcpEnabled) throw new Error(mcpError);
      remoteEndpoint();
      var board = selected;
      var request = { scope: scope.value, serial: '' };
      if (scope.value === 'device') {
        if (board && board.serial) request.serial = board.serial;
        else if (board && board.alive && board.key && board.connection_id) {
          request = { scope: 'connection', key: board.key, connection_id: board.connection_id };
        } else throw new Error('请选择一个已识别设备或在线串口连接。');
      }
      var response = await fetch('/api/agent-share', { method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(request) });
      var result = await response.json();
      if (version !== dialogVersion || !dialog.open) return;
      if (!response.ok || !result.token) throw new Error(result.error || '授权失败');
      instructions = { token: result.token, grant: result.grant };
      renderInstructions();
      updateHint();
      if (output.value) {
        try {
          await copy(output.value, function () { return version === dialogVersion && dialog.open; });
          if (version === dialogVersion && dialog.open) agentStatus.textContent = '已复制接入配置；令牌只显示这一次';
        } catch (_) {
          if (version === dialogVersion && dialog.open) agentStatus.textContent = '已生成；请点击“再次复制”或手动复制下方文本';
        }
      } else agentStatus.textContent = '授权已生成；请修正连接地址后复制配置。';
      if (version !== dialogVersion || !dialog.open) return;
      await loadGrants();
    } catch (error) {
      if (version === dialogVersion && dialog.open) agentStatus.textContent = '生成失败：' + error.message;
    } finally {
      if (version === dialogVersion) { creating = false; scope.disabled = false; updateHint(); }
    }
  });
  copyButton.addEventListener('click', async function () {
    if (copyButton.disabled || !output.value || !dialog.open) return;
    var version = dialogVersion;
    var config = output.value;
    function current() { return dialog.open && version === dialogVersion && config === output.value; }
    try {
      await copy(config, current, output);
      if (current()) agentStatus.textContent = '接入配置已复制';
    } catch (_) {
      if (current()) {
        output.focus(); output.select(); agentStatus.textContent = '请手动复制选中的接入配置';
      }
    }
  });

  endpointCopy.addEventListener('click', async function () {
    if (!mcpEndpointField.value || !dialog.open) return;
    var version = dialogVersion;
    var url = mcpEndpointField.value;
    function current() { return dialog.open && version === dialogVersion && url === mcpEndpointField.value; }
    try {
      await copy(url, current, mcpEndpointField);
      if (current()) agentStatus.textContent = 'MCP 地址已复制';
    } catch (_) {
      if (current()) {
        mcpEndpointField.focus(); mcpEndpointField.select(); agentStatus.textContent = '请手动复制选中的 MCP 地址';
      }
    }
  });

  async function sharePage(source) {
    var board = source === deviceShare ? selectedDevice() : null;
    shareButtons.forEach(function (element) { element.disabled = true; });
    shareStatus('正在创建分享链接…');
    try {
      var lan = lanUrl();
      if (!lan) throw new Error(dedicatedHTTPS ? '请先配置工位对外 HTTPS 地址' : '未发现局域网 IP，请先确认上位机已连接局域网');
      var url = new URL('/', lan);
      if (!openAccess) {
        var response = await fetch('/api/share-link', { method: 'POST' });
        var result = await response.json();
        if (!response.ok || typeof result.path !== 'string' || !/^\/share\/[A-Za-z0-9_.-]+$/.test(result.path))
          throw new Error(result.error || '创建失败');
        url = new URL(result.path, lan);
      }
      if (board) url.hash = 'device=' + encodeURIComponent(board.serial || board.key);
      var copied = openAccess ? '工位链接已复制' : '链接已复制，24 小时有效';
      try { await copy(url.href); shareStatus(copied); }
      catch (_) {
        window.prompt(openAccess ? '复制工位链接：' : '复制分享链接（24 小时有效）：', url.href);
        shareStatus(openAccess ? '工位链接已生成' : '链接已生成，24 小时有效');
      }
    } catch (error) { shareStatus('分享失败：' + error.message); }
    finally { shareButtons.forEach(function (element) { element.disabled = !canPageShare; }); }
  }
  shareButtons.forEach(function (element) {
    element.addEventListener('click', function () { return sharePage(element); });
  });
})();
