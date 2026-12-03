(function (browser: Window) {
  'use strict';

  type Component = 'web' | 'package';
  interface WebCandidate {version: string; size: number; can_install: boolean}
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
    error?: string;
  }
  interface Receipt {version?: string; component?: string; state?: string; error?: string}
  interface Access {
    version?: string;
    package_version?: string;
    web_component_version?: string | null;
    update_install_status?: Receipt;
    update_install_failure?: Receipt;
  }
  interface Markdown {disable(plugins: string[]): Markdown; render(markdown: string): string}
  interface Install {version: string; component: Component; restart?: 'linux' | 'windows'}

  const global = browser as Window & {DeckLabWebUpdate: {create: typeof create};
    DeckLabUI: {copyText: (value: string) => boolean | Promise<boolean>};
    markdownit?: (options: {html: boolean; linkify: boolean}) => Markdown};
  const targetVersion = /^[0-9]{1,6}(?:\.[0-9]{1,6}){2}$/;
  const installedVersion = /^[0-9][A-Za-z0-9.+~_-]{0,79}$/;
  const secureUrl = /^https:\/\/[^\s]+$/;

  function message(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }
  function matches(receipt: Receipt | undefined, install: Install) {
    return receipt?.version === install.version && (receipt.component === 'web') === (install.component === 'web');
  }

  function create() {
    const {byId: $, fetch, formatBytes, copyText} = global.DeckLabUI;
    const {h, render} = global.preact;
    const translate = (value: string) => global.DeckLabI18n?.translate(value) || value;
    const dialog = $('update-dialog') as HTMLDialogElement;
    const checkButton = $('update-check') as HTMLButtonElement;
    const packageButton = $('update-open-installer') as HTMLButtonElement;
    const webButton = $('update-open-web') as HTMLButtonElement;
    const installStatus = $('update-install-status');
    const refreshNotice = $('web-refresh-notice');
    const refreshVersion = $('web-refresh-version');
    let packageOffer = '', webOffer = '';
    let checking = false, starting = false, installing: Install | null = null;
    let pagePackage: string | undefined, pageWeb: string | null | undefined;

    function toggleActions() {
      checkButton.disabled = packageButton.disabled = webButton.disabled = checking || starting || !!installing;
    }

    function WebSummary({version, size}: {version: string; size: number}) {
      return h('p', null, h('strong', null, '网页组件'), ' ',
        h('span', {'data-i18n-ignore':''}, 'v' + version + ' · ' + formatBytes(size)));
    }

    function showInstallStatus(status: string) {
      installStatus.textContent = status;
      installStatus.hidden = !status;
    }

    async function check() {
      if (checking || starting || installing) return;
      checking = true;
      packageOffer = webOffer = '';
      toggleActions();
      const status = $('update-status'), notes = $('update-notes'), notesBody = $('update-notes-body');
      const packageSection = $('update-install'), webSection = $('update-web');
      packageSection.hidden = webSection.hidden = notes.hidden = true;
      webButton.hidden = true;
      showInstallStatus('');
      notesBody.textContent = '';
      status.textContent = '正在检查更新…';
      try {
        const response = await fetch('/api/update-check', {cache:'no-store'});
        const update: CheckResponse = await response.json();
        if (!response.ok) throw new Error(update.error || '检查更新失败');
        if (!update.latest || !targetVersion.test(update.latest) || !update.current || !targetVersion.test(update.current)) {
          throw new Error('检查更新失败');
        }
        if (typeof update.notes === 'string' && update.notes.trim()) {
          const markdown = global.markdownit?.({html:false, linkify:false}).disable(['link', 'autolink', 'image']);
          if (markdown) notesBody.innerHTML = markdown.render(update.notes);
          else notesBody.textContent = update.notes;
          notes.hidden = false;
        }
        const release = update.channel === 'nexus' ? 'Nexus 内部版' : 'GitHub 正式版';
        status.textContent = translate('当前版本') + ' v' + update.current + ' · ' + translate(release) + ' v' + update.latest;
        const candidate = update.web_component;
        if ((update.platform === 'linux' || update.platform === 'windows')
            && candidate?.can_install === true && typeof candidate.version === 'string'
            && targetVersion.test(candidate.version) && Number.isSafeInteger(candidate.size) && candidate.size > 0) {
          webOffer = candidate.version;
          webButton.hidden = false;
          render(h(WebSummary, candidate), $('update-web-summary'));
          webSection.hidden = false;
        }
        if (!update.available) {
          if (!webOffer) status.textContent += ' · ' + translate('暂无更新');
          return;
        }
        const packageUrl = update.package?.url;
        if (typeof packageUrl !== 'string' || !secureUrl.test(packageUrl)
            || (update.platform !== 'linux' && update.platform !== 'windows')) {
          if (!webOffer) status.textContent += ' · ' + translate('当前平台暂无可校验的安装包');
          return;
        }
        const windows = update.platform === 'windows';
        ($('update-download') as HTMLAnchorElement).href = packageUrl;
        const oneClick = update.local_install === true;
        packageButton.hidden = !oneClick;
        $('update-command-row').hidden = $('update-copy').hidden = windows || oneClick;
        $('update-command').textContent = windows ? '' : 'sudo decklab-update ' + update.latest;
        if (oneClick) packageOffer = update.latest;
        $('update-instructions').textContent = oneClick ? '下载安装后，DeckLab 会自动重新启动。' : windows
          ? '在运行 DeckLab 的 Windows 控制机下载，从浏览器的下载列表打开安装包。'
          : '在控制机终端运行下方命令，校验安装包后会升级现有 Debian 包。';
        packageSection.hidden = false;
      } catch (error) {
        status.textContent = message(error);
      } finally {
        checking = false;
        toggleActions();
      }
    }

    async function start(component: Component) {
      const web = component === 'web', version = web ? webOffer : packageOffer;
      if (!version || checking || starting || installing) return;
      starting = true;
      toggleActions();
      showInstallStatus(web ? '正在下载并校验网页组件…' : '正在下载并校验安装包…');
      try {
        const response = await browser.fetch('/api/update-install', {method:'POST', headers:{'Content-Type':'application/json'},
          body:JSON.stringify(web ? {version, component:'web'} : {version})});
        const result: Receipt = await response.json();
        if (!response.ok || (web ? result.component !== 'web' || result.state !== 'install-started'
            : result.component === 'web' || (result.state !== 'installer-opened' && result.state !== 'install-started'))) {
          throw new Error(result.error || '启动更新失败');
        }
        installing = {version, component, restart:web ? undefined : result.state === 'installer-opened' ? 'windows' : 'linux'};
        if (installing.restart === 'windows') showInstallStatus('正在安装更新，DeckLab 将自动重新启动。');
      } catch (error) {
        showInstallStatus(message(error));
      } finally {
        starting = false;
        toggleActions();
      }
    }

    function observeAccess(access: Access) {
      const packageVersion = access.package_version || access.version;
      const webVersion = access.web_component_version ?? null;
      const validPackage = typeof packageVersion === 'string' && installedVersion.test(packageVersion);
      const validWeb = webVersion === null || (typeof webVersion === 'string' && installedVersion.test(webVersion));
      if (validPackage && pagePackage === undefined) {
        pagePackage = packageVersion;
        $('decklab-version').textContent = 'v' + packageVersion;
        $('decklab-version').dataset.i18nIgnore = '';
      }
      if (validWeb && pageWeb === undefined) pageWeb = webVersion;
      if (validPackage && validWeb) {
        const packageChanged = packageVersion !== pagePackage;
        const webChanged = webVersion !== pageWeb;
        refreshNotice.hidden = !packageChanged && !webChanged;
        if (!refreshNotice.hidden) {
          const label = $('web-refresh-label');
          const text = packageChanged ? 'DeckLab 服务端已更新' : 'DeckLab 网页已更新';
          const version = 'v' + (packageChanged ? packageVersion : webVersion || packageVersion);
          if (label.textContent !== translate(text)) label.textContent = translate(text);
          if (refreshVersion.textContent !== version) refreshVersion.textContent = version;
        }
      }
      if (!installing) return;
      const {version, component, restart} = installing;
      const receipt = access.update_install_status, failure = access.update_install_failure;
      const failed = matches(failure, installing);
      const installingReceipt = matches(receipt, installing);
      const installed = component === 'web' ? (webVersion === version && installingReceipt && receipt?.state === 'installed')
        : restart === 'linux' ? (access.version === version && installingReceipt && receipt?.state === 'installed')
        : packageVersion === version;
      if (installed || failed) {
        if (component === 'web') {
          showInstallStatus(installed ? '网页已更新，请刷新页面。' : failure?.error || '网页更新未完成，可以重试。');
          webButton.hidden = installed;
          if (installed) webOffer = '';
        } else {
          showInstallStatus(installed ? '更新已安装。' : failure?.error || '更新未完成，可以重试或下载安装包。');
          packageButton.hidden = installed;
          if (installed) packageOffer = '';
        }
        installing = null;
        toggleActions();
      } else if (installingReceipt && receipt?.state === 'installing') {
        showInstallStatus(component === 'web' ? '正在安装网页组件…' : '正在安装更新，DeckLab 将自动重新启动。');
      }
    }

    $('decklab-version').addEventListener('click', () => { dialog.showModal(); void check(); });
    checkButton.addEventListener('click', () => { void check(); });
    packageButton.addEventListener('click', () => { void start('package'); });
    webButton.addEventListener('click', () => { void start('web'); });
    $('update-close').addEventListener('click', () => { dialog.close(); });
    $('update-copy').addEventListener('click', () => { void copyText($('update-command').textContent || ''); });
    $('web-refresh-page').addEventListener('click', () => { browser.location.reload(); });
    return {observeAccess};
  }

  global.DeckLabWebUpdate = {create};
})(window);
