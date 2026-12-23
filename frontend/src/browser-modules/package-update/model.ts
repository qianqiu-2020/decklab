interface PackageOffer {version: string; url: string; windows: boolean; local: boolean; prepare: boolean}
export type Notes = {text: string} | {html: string};
export interface Offer {status: string; notes?: Notes; pkg?: PackageOffer}
export interface CheckResponse {
  current?: string;
  latest?: string;
  available?: boolean;
  platform?: 'linux' | 'windows';
  channel?: string;
  notes?: string;
  package?: {url?: string};
  local_install?: boolean;
  local_prepare?: boolean;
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
  update_install_status?: Receipt;
  update_install_failure?: Receipt;
}
interface Markdown {disable(plugins: string[]): Markdown; render(markdown: string): string}
export interface Install {
  version: string;
  restart: 'linux' | 'windows';
  unconfirmed?: boolean;
  earlierFailure?: Receipt;
  prepare?: boolean;
  earlierPrepared?: Receipt;
}
type MarkdownLoader = (options: {html: boolean; linkify: boolean}) => Markdown;

export const targetVersion = /^[0-9]{1,6}(?:\.[0-9]{1,6}){2}$/;
export const installedVersion = /^[0-9][A-Za-z0-9.+~_-]{0,79}$/;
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
  const url = update.package?.url;
  if (update.available !== true) {
    offer.status += ' · ' + translate('暂无更新');
  } else if (!platform || typeof url !== 'string' || !secureUrl.test(url)) {
    offer.status += ' · ' + translate('当前平台暂无可校验的安装包');
  } else {
    const local = update.local_install === true;
    offer.pkg = {version:update.latest, url, windows:update.platform === 'windows', local,
      prepare:local && update.local_prepare === true};
  }
  return offer;
}
