(function () {
  'use strict';

  interface BoardLink {
    state: string;
    label?: string;
    capabilities?: string[];
    location?: string;
  }

  const legacyLabels: Record<string, string> = {serial: '串口', adb: 'ADB', fastboot: 'Fastboot', ssh: 'SSH', control: '板卡控制'};
  const states: Record<string, string> = {connected: '已连接', observed: '已探测', configured: '已配置',
    last_seen: '曾检测到', offline: '离线', ambiguous: '绑定冲突', unknown: '待检测'};
  const actions: Record<string, string> = {'hardware-reset': '复位', 'hardware-power-on': '上电', 'hardware-power-off': '断电',
    'hardware-enter-download': '进入下载模式', flash: '刷写', adb: '终端', serial: '终端', ssh: '终端'};

  function lookup(table: Record<string, string>, key: string) {
    return Object.prototype.hasOwnProperty.call(table, key) ? table[key] : undefined;
  }

  function render(links: Record<string, BoardLink> | undefined) {
    if (!links) return null;
    const list = document.createElement('dl');
    list.className = 'board-link-list';
    for (const [kind, link] of Object.entries(links)) {
      if (!link || typeof link.state !== 'string' || link.state === 'unknown') continue;
      const name = document.createElement('dt');
      const label = typeof link.label === 'string' ? link.label.trim() : '';
      const legacyLabel = lookup(legacyLabels, kind);
      name.textContent = label || legacyLabel || kind;
      if (name.textContent !== legacyLabel) name.setAttribute('data-i18n-ignore', '');
      const info = document.createElement('dd');
      const details = Array.isArray(link.capabilities)
        ? link.capabilities.filter(value => typeof value === 'string').map(value => lookup(actions, value) || value)
        : [];
      info.textContent = [lookup(states, link.state) || states.unknown, ...details].join(' · ');
      if (link.location) info.title = link.location;
      list.appendChild(name);
      list.appendChild(info);
    }
    if (!list.children.length) return null;
    const cell = document.createElement('div');
    const heading = document.createElement('span');
    heading.className = 'k';
    heading.textContent = '设备链路';
    cell.appendChild(heading);
    cell.appendChild(list);
    return cell;
  }
  Object.assign(window, {DeckLabBoardLinks: {render}});
}());
