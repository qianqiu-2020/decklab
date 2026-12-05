const deckLabWebUpdate = (function (browser: Window) {
  'use strict';

  type Component = 'web' | 'web-rollback' | 'package';
  type WebUpdateStatus = 'administrator-token' | 'single-process' | 'split-unavailable' | 'ready';
  interface WebCandidate {version: string; size: number; can_install: boolean}
  interface RollbackCandidate {version: string; token: string}
  interface CheckResponse {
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
  interface PackageOffer {version: string; url: string; windows: boolean; local: boolean}
  type Notes = {text: string} | {html: string};
  interface Offer {status: string; notes?: Notes; web?: WebCandidate; webStatus?: string; pkg?: PackageOffer}
  interface DialogProps {
    offer: Offer;
    rollback?: RollbackCandidate;
    rollbackBusy: boolean;
    busy: boolean;
    hidePackage: boolean;
    hideWeb: boolean;
    installStatus: string;
    following: boolean;
    close(): void;
    check(): void;
    start(component: Component): void;
    copy(command: string): void;
  }
  interface Receipt {version?: string; component?: string; state?: string; error?: string; exit_code?: number}
  interface Access {
    version?: string;
    package_version?: string;
    web_component_version?: string | null;
    update_install_status?: Receipt;
    update_install_failure?: Receipt;
  }
  interface Markdown {disable(plugins: string[]): Markdown; render(markdown: string): string}
  interface Install {
    version: string;
    component: Component;
    restart?: 'linux' | 'windows';
    unconfirmed?: boolean;
    earlierFailure?: Receipt;
  }

  const global = browser as Window & {DeckLabWebUpdate: {create: typeof create};
    DeckLabUI: {copyText: (value: string) => boolean | Promise<boolean>};
    markdownit?: (options: {html: boolean; linkify: boolean}) => Markdown};
  const targetVersion = /^[0-9]{1,6}(?:\.[0-9]{1,6}){2}$/;
  const installedVersion = /^[0-9][A-Za-z0-9.+~_-]{0,79}$/;
  const rollbackPath = '/api/update-web-rollback';
  const secureUrl = /^https:\/\/[^\s]+$/;
  const windowsWebUpdateMessages: Record<WebUpdateStatus, string> = {
    'administrator-token':'当前进程拥有管理员权限。请在工位空闲时改用 Windows 标准账户运行分离工位。',
    'single-process':'当前工位为单进程模式。请在工位空闲时关闭 DeckLab，再从安装目录运行 decklab.exe station。',
    'split-unavailable':'分离工位的网页更新功能尚未就绪。请确认网页和 Agent 进程都已启动，再检查更新。',
    ready:'工位支持独立网页更新，当前发布渠道暂无匹配组件。',
  };

  function message(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }
  function matches(receipt: Receipt | undefined, install: Install) {
    return receipt?.version === install.version && (receipt.component || 'package') === install.component;
  }

  const {h, Fragment, render} = global.preact;
  function UpdateDialog({offer, rollback, rollbackBusy, busy, hidePackage, hideWeb, installStatus, following, close, check, start, copy}: DialogProps) {
    const {notes, web, webStatus, pkg} = offer;
    const command = pkg && !pkg.windows ? 'sudo decklab-update ' + pkg.version : '';
    const manualCommand = !!command && !pkg?.local;
    const instructions = !pkg ? '' : pkg.local ? '下载安装后，DeckLab 会自动重新启动。' : pkg.windows
      ? '在运行 DeckLab 的 Windows 控制机下载，从浏览器的下载列表打开安装包。'
      : '在控制机终端运行下方命令，校验安装包后会升级现有 Debian 包。';
    const notesProps = {id:'update-notes-body', className:'device-agent-markdown', 'data-i18n-ignore':''};
    return h(Fragment, null,
      h('div', {className:'agent-share-head'},
        h('strong', {id:'update-title'}, 'DeckLab 更新'), h('button', {id:'update-close', type:'button', onClick:close}, '关闭')),
      h('p', {id:'update-status', role:'status'}, offer.status),
      h('section', {id:'update-notes', className:'update-notes', 'aria-labelledby':'update-notes-title', hidden:!notes},
        h('h3', {id:'update-notes-title'}, '发布说明'),
        notes && 'html' in notes ? h('div', {...notesProps, dangerouslySetInnerHTML:{__html:notes.html}})
          : h('div', notesProps, notes?.text)),
      h('section', {id:'update-web', className:'update-web', 'aria-label':'网页组件更新', hidden:!web && !webStatus},
        h('div', {id:'update-web-summary'}, web && h('p', null, h('strong', null, '网页组件'), ' ',
          h('span', {'data-i18n-ignore':''}, 'v' + web.version + ' · ' + global.DeckLabUI.formatBytes(web.size)))),
        webStatus && h('p', {id:'update-web-status'}, webStatus),
        h('p', {hidden:!web}, '网页更新期间，板卡任务继续运行。'),
        h('div', {className:'agent-share-actions', hidden:!web}, h('button', {id:'update-open-web', className:'pri', type:'button',
          disabled:busy, hidden:!web || hideWeb, onClick:() => start('web')}, '仅更新网页'))),
      h('section', {id:'update-rollback', className:'update-web', 'aria-label':'网页回滚', hidden:!rollback},
        h('p', {id:'update-rollback-target'}, '恢复到网页版本', ' ',
          h('strong', {'data-i18n-ignore':''}, rollback && 'v' + rollback.version)),
        h('p', {id:'update-rollback-continuity'}, '回滚网页期间，板卡任务继续运行。'),
        h('div', {className:'agent-share-actions'}, h('button', {id:'update-rollback-web', type:'button',
          disabled:rollbackBusy, 'aria-describedby':'update-rollback-target update-rollback-continuity',
          onClick:() => start('web-rollback')}, '回滚网页'))),
      h('section', {id:'update-install', hidden:!pkg},
        h('p', null, '请先结束正在运行的板卡任务，再在运行 DeckLab 的控制机上安装。'),
        h('p', {id:'update-instructions'}, instructions),
        h('p', {id:'update-command-row', hidden:!manualCommand}, h('code', {id:'update-command', 'data-i18n-ignore':''}, command)),
        h('div', {className:'agent-share-actions'},
          h('button', {id:'update-open-installer', className:'pri', type:'button', disabled:busy,
            hidden:!pkg?.local || hidePackage, onClick:() => start('package')}, '立即更新'),
          h('button', {id:'update-copy', type:'button', hidden:!manualCommand, onClick:() => copy(command)}, '复制安装命令'),
          h('a', {id:'update-download', href:pkg?.url, rel:'noopener noreferrer'}, '下载安装包'))),
      h('p', {id:'update-install-status', role:'status', hidden:!installStatus}, installStatus),
      h('div', {className:'agent-share-actions'}, h('button', {id:'update-check', type:'button', disabled:busy && !following, onClick:check},
        following ? '检查进度' : '检查更新')));
  }

  function RefreshNotice({label, version}: {label: string; version: string}) {
    return h(Fragment, null,
      h('span', {role:'status'}, h('span', {id:'web-refresh-label'}, label), ' ',
        h('span', {id:'web-refresh-version', 'data-i18n-ignore':''}, version)),
      h('button', {id:'web-refresh-page', type:'button', onClick:() => browser.location.reload()}, '刷新页面'));
  }

  function releaseNotes(text: string): Notes {
    const markdown = global.markdownit?.({html:false, linkify:false}).disable(['link', 'autolink', 'image']);
    return markdown ? {html:markdown.render(text)} : {text};
  }

  function checkedOffer(update: CheckResponse): Offer {
    if (!update.latest || !targetVersion.test(update.latest) || !update.current || !targetVersion.test(update.current)) {
      throw new Error('检查更新失败');
    }
    const translate = (value: string) => global.DeckLabI18n?.translate(value) || value;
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

  function create(refreshAccess: () => void, componentUpdates = false) {
    const {byId: $, fetch, copyText} = global.DeckLabUI;
    const dialog = $('update-dialog') as HTMLDialogElement;
    const refreshNotice = $('web-refresh-notice'), trigger = $('decklab-version');
    // Previously installed HTML can still contain the static dialog and notice.
    dialog.textContent = '';
    refreshNotice.textContent = '';
    let offer: Offer = {status:''}, installStatus = '', hidePackage = false, hideWeb = false;
    let rollback: RollbackCandidate | undefined, checkingRollback: AbortController | undefined;
    let checking: AbortController | undefined, starting = false, installing: Install | null = null;
    let pagePackage: string | undefined, pageWeb: string | null | undefined;
    let installPoll: number | undefined;
    let lastFailure: Receipt | undefined;
    function followInstallation(remaining = 120) {
      installPoll = undefined;
      if (!installing) return;
      if (remaining === 0) {
        installStatus = '更新仍未确认。可检查进度，DeckLab 将继续读取原回执。';
        draw();
        return;
      }
      installPoll = global.setTimeout(() => {
        refreshAccess();
        followInstallation(remaining - 1);
      }, 1000);
    }
    function draw() {
      render(h(UpdateDialog, {offer, busy:!!checking || starting || !!installing, hidePackage, hideWeb, installStatus,
        rollback, rollbackBusy:starting || !!installing,
        following:!!installing, close, check, start, copy:command => { if (command) void copyText(command); }}), dialog);
    }
    // A closed dialog can discard an offer lookup. An installation already
    // requested on this host continues to follow its original access receipt.
    function discardCheck() {
      checking?.abort();
      checkingRollback?.abort();
      checking = checkingRollback = undefined;
    }
    function close() { dialog.close(); discardCheck(); }
    dialog.addEventListener('close', () => { if (!dialog.open) discardCheck(); });
    async function formatPendingNotes(checked: Offer) {
      const notes = checked.notes;
      if (!notes || !('text' in notes) || !await global.DeckLabUI.loadMarkdown?.() || checked !== offer) return;
      checked.notes = releaseNotes(notes.text);
      if (dialog.open) draw();
    }
    async function checkRollback() {
      if (!componentUpdates) return;
      checkingRollback?.abort();
      rollback = undefined;
      if (!dialog.open) return;
      const request = checkingRollback = new AbortController();
      try {
        const response = await fetch(rollbackPath, {cache:'no-store', signal:request.signal});
        if (!response.ok) return;
        const result = await response.json() as Partial<RollbackCandidate> | null;
        if (checkingRollback === request && dialog.open && typeof result?.version === 'string'
            && targetVersion.test(result.version) && typeof result.token === 'string'
            && /^[0-9a-f]{64}$/.test(result.token)) {
          rollback = {version:result.version, token:result.token};
        }
      } catch {
        // Older stations may not expose a rollback offer. Release checks are independent.
      } finally {
        if (checkingRollback === request) {
          checkingRollback = undefined;
          draw();
        }
      }
    }
    async function check() {
      if (!dialog.open || checking || starting) return;
      if (installing) { refreshAccess(); return; }
      const request = checking = new AbortController();
      offer = {status:'正在检查更新…'};
      installStatus = '';
      hidePackage = hideWeb = false;
      void checkRollback();
      draw();
      try {
        const response = await fetch('/api/update-check', {cache:'no-store', signal:request.signal});
        const update: CheckResponse = await response.json();
        if (checking !== request || !dialog.open) return;
        if (!response.ok) throw new Error(update.error || '检查更新失败');
        offer = checkedOffer(componentUpdates ? update : {...update, web_component:null, web_update_status:undefined});
        void formatPendingNotes(offer);
      } catch (error) {
        if (checking === request && dialog.open) offer = {status:message(error)};
      } finally {
        if (checking === request) { checking = undefined; draw(); }
      }
    }

    async function start(component: Component) {
      if (!componentUpdates && component !== 'package') return;
      const restoring = component === 'web-rollback';
      const web = component !== 'package';
      const selectedRollback = restoring ? rollback : undefined;
      const version = restoring ? selectedRollback?.version : web ? !hideWeb && offer.web?.version
        : !hidePackage && offer.pkg?.local && offer.pkg.version;
      if (!dialog.open || !version || (!restoring && checking) || starting || installing) return;
      starting = true;
      installStatus = restoring ? '正在回滚网页…' : web ? '正在下载并校验网页组件…' : '正在下载并校验安装包…';
      draw();
      const attempt: Install = {version, component, restart:web ? undefined : offer.pkg?.windows ? 'windows' : 'linux',
        earlierFailure:lastFailure};
      const controller = web ? new AbortController() : undefined;
      const replyTimeout = controller && global.setTimeout(() => controller.abort(), 12000);
      try {
        // The local installer accepts an exact payload with no board client ID.
        const response = await browser.fetch(restoring ? rollbackPath : '/api/update-install', {
          method:'POST', headers:{'Content-Type':'application/json'},
          body:JSON.stringify(selectedRollback ? {token:selectedRollback.token} : web ? {version, component:'web'} : {version}),
          signal:controller?.signal});
        const result: Receipt = await response.json().catch(() => ({}));
        if (!response.ok && response.status < 500) {
          installStatus = result.error || (restoring ? '启动网页回滚失败' : '启动更新失败');
          if (restoring) void checkRollback();
          return;
        }
        if (!response.ok || (result.component || 'package') !== component
            || ((restoring || result.version) && result.version !== version)
            || (web ? result.state !== 'install-started' : result.state !== 'installer-opened' && result.state !== 'install-started')) {
          throw new Error(result.error || '启动更新失败');
        }
        installing = {...attempt, restart:web ? undefined : result.state === 'installer-opened' ? 'windows' : 'linux'};
        if (installing.restart === 'windows') installStatus = '正在安装更新，DeckLab 将自动重新启动。';
        followInstallation();
      } catch {
        // The installer can outlive this HTTP response, including a Web restart.
        // Reconcile the existing request over /api/access without issuing another POST.
        installing = {...attempt, unconfirmed:true};
        installStatus = restoring ? '回滚请求暂未确认，正在核对原回执…' : '更新请求暂未确认，正在核对原更新回执…';
        followInstallation();
      } finally {
        global.clearTimeout(replyTimeout);
        starting = false;
        draw();
      }
    }

    function observeAccess(access: Access) {
      const packageVersion = access.package_version || access.version;
      const webVersion = access.web_component_version ?? null;
      const receipt = access.update_install_status, failure = access.update_install_failure;
      const validPackage = typeof packageVersion === 'string' && installedVersion.test(packageVersion);
      const validWeb = webVersion === null || (typeof webVersion === 'string' && installedVersion.test(webVersion));
      if (validPackage && pagePackage === undefined) {
        pagePackage = packageVersion;
        render('v' + packageVersion, trigger);
        trigger.dataset.i18nIgnore = '';
      }
      if (validWeb && pageWeb === undefined) pageWeb = webVersion;
      if (validPackage && validWeb) {
        const packageChanged = packageVersion !== pagePackage, webChanged = webVersion !== pageWeb;
        refreshNotice.hidden = !packageChanged && !webChanged;
        if (!refreshNotice.hidden) {
          const restored = receipt?.component === 'web-rollback' && receipt.state === 'installed' && receipt.version === (webVersion || packageVersion);
          const label = packageChanged ? 'DeckLab 服务端已更新' : restored ? 'DeckLab 网页已回滚' : 'DeckLab 网页已更新';
          render(h(RefreshNotice, {label:global.DeckLabI18n?.translate(label) || label, version:'v' + (packageChanged ? packageVersion : webVersion || packageVersion)}), refreshNotice);
        }
      }
      lastFailure = failure;
      const pending = receipt?.state === 'downloading' || receipt?.state === 'installing';
      if (!installing && !starting && pending && receipt.version && targetVersion.test(receipt.version)
          && (!receipt.component || receipt.component === 'package' || receipt.component === 'web'
            || receipt.component === 'web-rollback')
          && (componentUpdates || !receipt.component || receipt.component === 'package')) {
        discardCheck();
        const component = receipt.component === 'web' || receipt.component === 'web-rollback' ? receipt.component : 'package';
        installing = {version:receipt.version, component, restart:component === 'package' ? 'linux' : undefined};
        const activity = component === 'web-rollback' ? '正在回滚网页' : '正在更新';
        const label = global.DeckLabI18n?.translate(activity) || activity;
        offer = {status:label + ' v' + receipt.version};
        rollback = undefined;
        followInstallation();
      }
      if (!installing) return;
      const {component, restart, version} = installing;
      const matching = matches(receipt, installing);
      const oldFailure = installing.earlierFailure;
      const failed = matches(failure, installing) && (!installing.unconfirmed || !matches(oldFailure, installing)
        || failure?.exit_code !== oldFailure?.exit_code || failure?.error !== oldFailure?.error);
      const active = component === 'web-rollback' ? webVersion || packageVersion : component === 'web' ? webVersion : access.version;
      const installed = component === 'package' && restart !== 'linux' ? packageVersion === version
        : active === version && matching && receipt?.state === 'installed';
      if (installed || failed) {
        if (component === 'web-rollback') {
          installStatus = installed ? '网页已回滚，请刷新页面。' : failure?.error || '网页回滚未完成，可以重试。';
          void checkRollback();
        } else if (component === 'web') {
          installStatus = installed ? '网页已更新，请刷新页面。' : failure?.error || '网页更新未完成，可以重试。';
          hideWeb = installed;
          if (installed) void checkRollback();
        } else {
          installStatus = installed ? '更新已安装。' : failure?.error || '更新未完成，可以重试或下载安装包。';
          hidePackage = installed;
        }
        installing = null;
        global.clearTimeout(installPoll);
        installPoll = undefined;
        draw();
      } else if (matching && pending) {
        installing.unconfirmed = false;
        const next = component === 'web-rollback' ? '正在回滚网页…' : receipt?.state === 'installing'
          ? component === 'web' ? '正在安装网页组件…' : '正在安装更新，DeckLab 将自动重新启动。'
          : component === 'web' ? '正在下载并校验网页组件…' : '正在下载并校验安装包…';
        if (installStatus !== next) { installStatus = next; draw(); }
      }
    }
    trigger.addEventListener('click', () => {
      if (!dialog.open) {
        discardCheck();
        draw();
        dialog.showModal();
      }
      void check();
    });
    return {observeAccess};
  }
  const registered = {create};
  Object.assign(global, {DeckLabWebUpdate:registered});
  return registered;
})(window);
