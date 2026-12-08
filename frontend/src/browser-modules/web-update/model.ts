export type Component = 'web' | 'web-rollback' | 'package';
export interface WebCandidate {version: string; size: number; can_install: boolean}
interface PackageOffer {version: string; url: string; windows: boolean; local: boolean}
export type Notes = {text: string} | {html: string};
export interface Offer {status: string; notes?: Notes; web?: WebCandidate; webStatus?: string; pkg?: PackageOffer}
export interface RollbackCandidate {version: string; token: string}
type WebUpdateStatus = 'administrator-token' | 'single-process' | 'split-unavailable' | 'ready';
export interface CheckResponse {
  current?: string;
  latest?: string;
  available?: boolean;
  platform?: 'linux' | 'windows';
  channel?: string;
  notes?: string;
  package?: {url?: string};
  local_install?: boolean;
  web_component?: WebCandidate | null;
  web_update_status?: WebUpdateStatus;
  error?: string;
}
export interface Receipt {
  version?: string; component?: string; state?: string; error?: string; exit_code?: number; updated?: number;
  blocking_task_id?: string;
}
export interface Access {
  version?: string;
  package_version?: string;
  admin_signed_in?: boolean;
  web_component_version?: string | null;
  update_install_status?: Receipt;
  update_install_failure?: Receipt;
}
interface Markdown {disable(plugins: string[]): Markdown; render(markdown: string): string}
export interface Install {
  version: string;
  component: Component;
  restart?: 'linux' | 'windows';
  unconfirmed?: boolean;
  earlierFailure?: Receipt;
}
type MarkdownLoader = (options: {html: boolean; linkify: boolean}) => Markdown;

export const targetVersion = /^[0-9]{1,6}(?:\.[0-9]{1,6}){2}$/;
export const installedVersion = /^[0-9][A-Za-z0-9.+~_-]{0,79}$/;
const secureUrl = /^https:\/\/[^\s]+$/;
const windowsWebUpdateMessages: Record<WebUpdateStatus, string> = {
  'administrator-token':'当前进程拥有管理员权限。请在工位空闲时改用 Windows 标准账户运行分离工位。',
  'single-process':'当前工位为单进程模式。请在工位空闲时关闭 DeckLab，再从安装目录运行 decklab.exe station。',
  'split-unavailable':'分离工位的网页更新功能尚未就绪。请确认网页和 Agent 进程都已启动，再检查更新。',
  ready:'工位支持独立网页更新，当前发布渠道暂无匹配组件。',
};

export function matches(receipt: Receipt | undefined, install: Install) {
  return receipt?.version === install.version && (receipt.component || 'package') === install.component;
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

export function releaseNotes(text: string): Notes {
  const markdown = (window as Window & {markdownit?: MarkdownLoader}).markdownit?.({html:false, linkify:false}).disable(['link', 'autolink', 'image']);
  return markdown ? {html:markdown.render(text)} : {text};
}

export function checkedOffer(update: CheckResponse): Offer {
  if (!update.latest || !targetVersion.test(update.latest) || !update.current || !targetVersion.test(update.current)) {
    throw new Error('检查更新失败');
  }
  const translate = (value: string) => window.DeckLabI18n?.translate(value) || value;
  const release = update.channel === 'nexus' ? 'Nexus 内部版' : 'GitHub 正式版';
  const offer: Offer = {status:translate('当前版本') + ' v' + update.current + ' · ' + translate(release) + ' v' + update.latest};
  if (typeof update.notes === 'string' && update.notes.trim()) {
    offer.notes = releaseNotes(update.notes);
  }
  const platform = update.platform === 'windows' || update.platform === 'linux';
  const candidate = update.web_component;
  if (platform && candidate?.can_install === true && typeof candidate.version === 'string'
      && targetVersion.test(candidate.version) && Number.isSafeInteger(candidate.size) && candidate.size > 0) {
    offer.web = candidate;
  }
  if (update.platform === 'windows' && !offer.web && update.web_update_status) {
    const detail = windowsWebUpdateMessages[update.web_update_status];
    if (typeof detail === 'string') offer.webStatus = detail;
  }
  const url = update.package?.url;
  if (!update.available) {
    if (!offer.web) offer.status += ' · ' + translate('暂无更新');
  } else if (!platform || typeof url !== 'string' || !secureUrl.test(url)) {
    if (!offer.web) offer.status += ' · ' + translate('当前平台暂无可校验的安装包');
  } else {
    offer.pkg = {version:update.latest, url, windows:update.platform === 'windows', local:update.local_install === true};
  }
  return offer;
}
