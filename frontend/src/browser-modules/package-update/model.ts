type Platform = 'linux' | 'windows' | 'darwin';
interface PackageOffer {version: string; url: string; platform: Platform; local: boolean; prepare: boolean}
export type Notes = {text: string} | {html: string};
interface ReleaseNote {version: string; date?: string; notes: string}
export interface Offer {
  status: string;
  availableVersion?: string;
  installed?: string;
  notes?: Notes;
  history?: ReleaseNote[];
  partial?: boolean;
  loadingHistory?: boolean;
  pkg?: PackageOffer;
  blocker?: string;
  macForeground?: boolean;
}
export interface CheckResponse {
  current?: string;
  package_version?: string;
  history_pending?: boolean;
  history?: ReleaseNote[];
  history_complete?: boolean;
  installed_since?: string;
  install_blocker?: string;
  latest?: string;
  available?: boolean;
  platform?: Platform;
  channel?: string;
  notes?: string;
  package?: {url?: string};
  local_install?: boolean;
  local_prepare?: boolean;
  error?: string;
}
export interface Receipt {
  previous_version?: string;
  version?: string; component?: string; state?: string; error?: string; exit_code?: number; updated?: number;
  blocking_task_id?: string;
}
export interface Access {
  version?: string;
  package_version?: string;
  admin_signed_in?: boolean;
  update_install_status?: Receipt;
  update_install_failure?: Receipt;
}
interface Markdown {disable(plugins: string[]): Markdown; render(markdown: string): string}
export interface Install {
  version: string;
  restart: Platform;
  unconfirmed?: boolean;
  earlierFailure?: Receipt;
  prepare?: boolean;
  earlierPrepared?: Receipt;
}
type MarkdownLoader = (options: {html: boolean; linkify: boolean}) => Markdown;

export const targetVersion = /^[0-9]{1,6}(?:\.[0-9]{1,6}){2}$/;
export const installedVersion = /^[0-9][A-Za-z0-9.+~_-]{0,79}$/;
export const manualMacInstall = '在运行 DeckLab 的 Mac 上打开同渠道的新版 DMG，然后双击「安装 DeckLab」。';
const secureUrl = /^https:\/\/[^\s]+$/;

export function matches(receipt: Receipt | undefined, install: Install) {
  return receipt?.version === install.version && (receipt.component || 'package') === 'package';
}

export function failedAttempt(failure: Receipt | undefined, install: Install) {
  if (!failure || !matches(failure, install)) return false;
  const earlier = install.earlierFailure;
  if (!earlier || !matches(earlier, install)) return true;
  if (typeof failure.updated === 'number' && typeof earlier.updated === 'number') {
    return failure.updated > earlier.updated;
  }
  return !install.unconfirmed || failure.exit_code !== earlier.exit_code || failure.error !== earlier.error;
}

export function preparedAttempt(receipt: Receipt | undefined, install: Install) {
  if (!install.prepare || receipt?.state !== 'prepared' || !matches(receipt, install)) return false;
  const earlier = install.earlierPrepared;
  return !earlier || !matches(earlier, install) ||
    (typeof receipt.updated === 'number' && typeof earlier.updated === 'number' && receipt.updated > earlier.updated);
}

export function releaseNotes(text: string): Notes {
  const markdown = (window as Window & {markdownit?: MarkdownLoader}).markdownit?.({html:false, linkify:false}).disable(['link', 'autolink', 'image']);
  return markdown ? {html:markdown.render(text)} : {text};
}

export function releaseVersion(installed?: string) {
  const version = installed?.replace(/\+local\.g[0-9a-f]{8,40}$/, '');
  return version && targetVersion.test(version) ? version : undefined;
}

// The server uses three numeric fields, not lexical order (e.g. 1.9 < 1.10).
function compare(left: string, right: string) {
  const a = left.split('.').map(Number), b = right.split('.').map(Number);
  return a[0] - b[0] || a[1] - b[1] || a[2] - b[2];
}
export function newer(left: string, right: string) {
  return targetVersion.test(left) && targetVersion.test(right) && compare(left, right) > 0;
}

function addHistory(offer: Offer, update: CheckResponse, from: string, to: string) {
  if (!Array.isArray(update.history)) {
    offer.partial = update.history_complete === false;
    return;
  }
  const rows: ReleaseNote[] = [];
  const seen = new Set<string>();
  for (const item of update.history) {
    if (typeof item?.version !== 'string' || !newer(item.version, from) || newer(item.version, to)
        || seen.has(item.version) || typeof item.notes !== 'string' || !item.notes.trim()) continue;
    seen.add(item.version);
    rows.push({version:item.version, notes:item.notes,
      date:typeof item.date === 'string' && /^\d{4}-\d\d-\d\d$/.test(item.date) ? item.date : undefined});
  }
  offer.partial = update.history_complete !== true || rows.length !== update.history.length || !seen.has(to);
  if (!seen.has(to) && typeof update.notes === 'string' && update.notes.trim()) rows.push({version:to, notes:update.notes});
  if (rows.length) offer.history = rows.sort((a, b) => compare(b.version, a.version));
}

export const translate = (value: string) => window.DeckLabI18n?.translate(value) || value;

export function installedOffer(update: CheckResponse, from: string, to: string): Offer {
  if (update.current !== to || update.installed_since !== from || !newer(to, from)) throw new Error('检查更新失败');
  const offer: Offer = {installed:to, status:translate('自 {version} 以来的更新').replace('{version}', 'v' + from)};
  addHistory(offer, update, from, to);
  return offer;
}

export function checkedOffer(update: CheckResponse, installed?: string): Offer {
  if (!update.latest || !targetVersion.test(update.latest) || !update.current || !targetVersion.test(update.current)) {
    throw new Error('检查更新失败');
  }
  const current = releaseVersion(installed);
  if (current && (current !== update.current || update.package_version && update.package_version !== installed)) {
    throw new Error('工位版本已变化，请刷新页面后重新检查更新。');
  }
  const macForeground = update.platform === 'darwin' && update.local_install === false && update.install_blocker === 'mac-foreground';
  if (update.platform === 'darwin' && update.channel === 'offline') {
    return {macForeground, status:translate(macForeground ? '此版本只支持离线更新。请获取同渠道的 Apple 芯片版 DMG。'
      : '此版本只支持离线更新。请获取同渠道的 Apple 芯片版 DMG，打开磁盘映像并双击「安装 DeckLab」。')};
  }
  const release = update.channel === 'nexus' ? 'Nexus 内部版' : 'GitHub 正式版';
  const offer: Offer = {status:translate('当前版本') + ' v' + update.current + ' · ' + translate(release) + ' v' + update.latest};
  const platform = update.platform;
  const url = update.package?.url;
  if (platform === 'darwin' && newer(update.latest, update.current) && !update.package) {
    offer.status += ' · ' + translate('当前平台暂无可校验的安装包');
  } else if (update.available !== true || !newer(update.latest, update.current)) {
    offer.status += ' · ' + translate('暂无更新');
  } else {
    offer.availableVersion = update.latest;
    addHistory(offer, update, update.current, update.latest);
    if ((platform !== 'windows' && platform !== 'linux' && platform !== 'darwin') || typeof url !== 'string' ||
        !secureUrl.test(url) ||
        (platform === 'darwin' && !url.split(/[?#]/, 1)[0].endsWith('/decklab-' + update.latest + '-macos-arm64.dmg'))) {
      offer.status += ' · ' + translate(!update.package && !update.package_version && installed?.includes('+local.g')
        ? '此本地构建仅支持检查更新，请在控制机上手动安装正式版。' : '当前平台暂无可校验的安装包');
      if (platform === 'darwin') offer.status += ' ' + translate(manualMacInstall);
    } else {
      const local = update.local_install === true;
      offer.pkg = {version:update.latest, url, platform, local,
        prepare:local && update.local_prepare === true};
      if (macForeground) {
        offer.macForeground = true;
      } else if (!local && update.install_blocker === 'local-browser-required') {
        offer.blocker = '要一键更新，请在运行 DeckLab 的控制机上直接打开工位网页并登录管理账号。';
      } else if (!local && update.install_blocker === 'installer-unavailable') {
        offer.blocker = '控制机的更新服务不可用，请手动安装。';
      }
    }
  }
  if (!offer.history && typeof update.notes === 'string' && update.notes.trim()) {
    // Older servers return a single body, sometimes with an installer preamble.
    if (/^### (Added|Changed|Fixed|Removed|Security|Deprecated)\s*$/m.test(update.notes)) {
      offer.history = [{version:update.latest, notes:update.notes}];
    } else {
      offer.notes = releaseNotes(update.notes);
    }
  }
  return offer;
}
