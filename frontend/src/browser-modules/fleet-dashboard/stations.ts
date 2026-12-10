import {errorText, ProjectCredentialError, request, type ProjectCredential} from './client';

interface Station {
  name: string; online: boolean; last_seen: number;
  domains: {name: string; answered: boolean}[]; addresses: string[]; certificate_expires: number;
}
interface Directory {zone: string; stations: Station[]}

// The port a station serves HTTPS on unless its administrator moves it.
const stationPort = 8443;
const refreshInterval = 30000;

function span(seconds: number) {
  if (seconds < 3600) return Math.max(1, Math.floor(seconds / 60)) + ' 分钟';
  if (seconds < 86400) return Math.floor(seconds / 3600) + ' 小时';
  return Math.floor(seconds / 86400) + ' 天';
}

function clock(seconds: number) {
  return new Date(seconds * 1000).toLocaleString('zh-CN', {hour12: false});
}

function certificate(station: Station, now: number) {
  const expires = station.certificate_expires;
  if (!expires) return {text: '待签发', title: '工位还没有取得这个域名的证书', valid: false};
  if (expires <= now) return {text: '已过期', title: '到期时间 ' + clock(expires), valid: false};
  return {text: '剩 ' + span(expires - now), title: '有效至 ' + clock(expires), valid: true};
}

/* A connected station renews its own certificate, so a missing one needs a person. */
function needsAttention(station: Station, now: number) {
  return station.online && (!station.addresses.length || !certificate(station, now).valid);
}

export function mountStations(root: HTMLElement) {
  const {h, Fragment, render} = window.preact;
  let directory: Directory | null = null, failure = '', locked = false, query = '';
  let checkedAt = 0, timer = 0, loading = false;
  // A project login on /resources leaves a browser session; reuse its reference.
  let credential: ProjectCredential | null = null;

  async function read() {
    if (credential) {
      try {
        return await request<Directory>(credential, '/stations');
      } catch (error) {
        if (!(error instanceof ProjectCredentialError)) throw error;
        credential = null;
      }
    }
    try {
      return await request<Directory>(null, '/stations');
    } catch (error) {
      if (!(error instanceof ProjectCredentialError) || location.protocol !== 'https:') throw error;
      const session = await request<{session: string}>(null, '/browser-session');
      credential = {session: session.session};
      return request<Directory>(credential, '/stations');
    }
  }

  async function refresh() {
    if (loading) return;
    loading = true;
    window.clearTimeout(timer);
    paint();
    try {
      directory = await read();
      checkedAt = Date.now() / 1000;
      failure = '';
      locked = false;
    } catch (error) {
      locked = error instanceof ProjectCredentialError;
      if (locked) directory = null;
      failure = locked ? '' : errorText(error);
    } finally {
      loading = false;
      paint();
      if (!document.hidden && !locked) timer = window.setTimeout(() => { void refresh(); }, refreshInterval);
    }
  }

  function Domain({name, answered}: {name: string; answered: boolean}) {
    const zone = directory?.zone ?? '';
    const label = zone && name.endsWith('.' + zone) ? name.slice(0, -zone.length - 1) : name;
    return h(Fragment, null,
      h('a', {className: 'domain', href: `https://${name}:${stationPort}/`}, label,
        label !== name ? h('span', null, '.' + zone) : null),
      answered ? null : h('small', null, '由组织 DNS 解析'));
  }

  function Row({station, now}: {station: Station; now: number}) {
    const cert = certificate(station, now);
    return h('tr', null,
      h('td', null, station.name),
      h('td', {className: 'domains'}, station.domains.length
        ? station.domains.map(record => h(Domain, {key: record.name, ...record})) : h('small', null, '未分配域名')),
      h('td', null, station.addresses.length
        ? station.addresses.map(address => h('span', {key: address, className: 'address'}, address))
        : h('small', null, station.domains.length ? '暂不解析' : '—')),
      h('td', {className: 'certificate', title: cert.title,
        'data-attention': needsAttention(station, now) && !cert.valid ? '' : undefined}, cert.text),
      h('td', {className: 'state', 'data-online': station.online ? '' : undefined},
        station.online ? '在线' : station.last_seen ? `离线 ${span(now - station.last_seen)}` : '从未连接'));
  }

  function List({stations, now}: {stations: Station[]; now: number}) {
    const words = query.trim().toLowerCase();
    const shown = stations.filter(station => !words || [station.name, ...station.addresses,
      ...station.domains.map(record => record.name)].join(' ').toLowerCase().includes(words))
      .sort((a, b) => Number(needsAttention(b, now)) - Number(needsAttention(a, now)) || a.name.localeCompare(b.name));
    return h(Fragment, null,
      h('input', {className: 'station-search', type: 'search', 'aria-label': '查找工位', placeholder: '查找工位、域名或 IP', value: query,
        onInput: (event: Event) => { query = (event.currentTarget as HTMLInputElement).value; paint(); }}),
      shown.length ? h('div', {className: 'panel table-wrap'}, h('table', {className: 'stations'},
        h('thead', null, h('tr', null, ['工位', '域名', '指向 IP', '证书', '状态'].map(label => h('th', {key: label, scope: 'col'}, label)))),
        h('tbody', null, shown.map(station => h(Row, {key: station.name + station.domains[0]?.name, station, now})))))
        : h('div', {className: 'panel notice'}, h('p', null, '没有符合的工位。')));
  }

  function summary(current: Directory, now: number) {
    const {stations, zone} = current;
    const attention = stations.filter(station => needsAttention(station, now)).length;
    return [`${stations.length} 台工位已登记，${stations.filter(station => station.online).length} 台在线。`,
      attention ? `${attention} 台在线工位的域名或证书还不能用。` : '',
      zone ? `域名由中心在 ${zone} 下应答。` : '这个中心没有启用工位域名。'].join('');
  }

  function Page() {
    const now = Date.now() / 1000;
    return h(Fragment, null,
      h('div', {className: 'page-title'},
        h('div', null, h('h1', null, '工位'),
          directory?.stations.length ? h('p', null, summary(directory, now)) : null),
        locked ? null : h('div', {className: 'freshness'},
          checkedAt ? h('span', null, '更新于 ' + new Date(checkedAt * 1000).toLocaleTimeString('zh-CN', {hour12: false})) : null,
          h('button', {type: 'button', disabled: loading, onClick: () => { void refresh(); }}, '刷新'))),
      failure ? h('p', {className: 'error', role: 'alert'}, '无法读取工位 · ' + failure) : null,
      locked ? h('div', {className: 'panel notice'}, h('p', null, '连接项目后，可以查看工位的域名、IP 和证书。'),
        h('a', {className: 'button primary', href: '/resources'}, '连接项目'))
        : !directory ? failure ? null : h('div', {className: 'panel notice'}, h('p', null, '正在读取工位…'))
          : directory.stations.length ? h(List, {stations: directory.stations, now})
            : h('div', {className: 'panel notice'}, h('p', null, '还没有工位登记。'),
              h('a', {className: 'button primary', href: '/connect'}, '登记新工位')));
  }

  function paint() { render(h(Page, null), root); }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) window.clearTimeout(timer);
    else void refresh();
  });
  void refresh();
}
