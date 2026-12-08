import {checkedOffer, releaseNotes, matches, failedAttempt, installedVersion, targetVersion,
  type Access, type CheckResponse, type Component, type Install, type Offer, type Receipt, type RollbackCandidate} from './model';
import {UpdateDialog, RefreshNotice} from './view';

const {h, render} = window.preact;
const rollbackPath = '/api/update-web-rollback';

function message(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}
function create(refreshAccess: () => void, openTaskDetails?: (id: string) => void) {
  const {byId: $, fetch, copyText} = window.DeckLabUI;
  const dialog = $('update-dialog') as HTMLDialogElement;
  const refreshNotice = $('web-refresh-notice'), trigger = $('decklab-version');
  let offer: Offer = {status:''}, installStatus = '', hidePackage = false, hideWeb = false;
  let blockingTaskId: string | undefined;
  let rollback: RollbackCandidate | undefined, checkingRollback: AbortController | undefined;
  let checking: AbortController | undefined, starting = false, installing: Install | null = null;
  let pagePackage: string | undefined, pageWeb: string | null | undefined;
  let stationPackage: string | undefined, stationWeb: string | null | undefined;
  let backgroundCheck: AbortController | undefined, nextBackgroundCheck = 0;
  let installPoll: number | undefined;
  let lastFailure: Receipt | undefined;
  function showAvailability(checked?: Offer) {
    const available = checked?.pkg?.version !== stationPackage ? checked?.pkg?.version : undefined;
    const candidate = available || (checked?.web?.version !== stationWeb ? checked?.web?.version : undefined);
    const label = candidate ? '有新版本' : '检查 DeckLab 更新';
    const text = (window.DeckLabI18n?.translate(label) || label) + (candidate ? ' v' + candidate : '');
    trigger.classList.toggle('has-update', !!candidate);
    trigger.setAttribute('aria-label', text);
    trigger.title = text;
  }
  async function probeAvailability() {
    if (backgroundCheck || checking || starting || installing || Date.now() < nextBackgroundCheck) return;
    nextBackgroundCheck = Date.now() + 15 * 60 * 1000;
    const request = backgroundCheck = new AbortController();
    try {
      const response = await fetch('/api/update-check', {cache:'no-store', signal:request.signal});
      if (!response.ok || request.signal.aborted) return;
      const result: CheckResponse = await response.json();
      if (!request.signal.aborted) showAvailability(checkedOffer(result));
    } catch {
      // Keep the last successful availability check while the channel is unreachable.
    } finally {
      if (backgroundCheck === request) backgroundCheck = undefined;
    }
  }
  function followInstallation(remaining = 120) {
    installPoll = undefined;
    if (!installing) return;
    if (remaining === 0) {
      installStatus = '更新仍未确认。可检查进度，DeckLab 将继续读取原回执。';
      draw();
      return;
    }
    installPoll = window.setTimeout(() => {
      refreshAccess();
      followInstallation(remaining - 1);
    }, 1000);
  }
  function draw() {
    render(h(UpdateDialog, {offer, busy:!!checking || starting || !!installing, hidePackage, hideWeb, installStatus,
      rollbackVersion:rollback?.version, rollbackBusy:starting || !!installing,
      reviewBlockingTask:blockingTaskId && openTaskDetails ? reviewBlockingTask : undefined,
      following:!!installing, close, check, start, copy:command => { if (command) void copyText(command); }}), dialog);
  }
  function reviewBlockingTask() {
    if (!blockingTaskId || !openTaskDetails) return;
    close();
    openTaskDetails(blockingTaskId);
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
    if (!notes || !('text' in notes) || !await window.DeckLabUI.loadMarkdown?.() || checked !== offer) return;
    checked.notes = releaseNotes(notes.text);
    if (dialog.open) draw();
  }
  async function checkRollback() {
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
    backgroundCheck?.abort();
    nextBackgroundCheck = Date.now() + 15 * 60 * 1000;
    const request = checking = new AbortController();
    offer = {status:'正在检查更新…'};
    installStatus = '';
    blockingTaskId = undefined;
    hidePackage = hideWeb = false;
    void checkRollback();
    draw();
    try {
      const response = await fetch('/api/update-check', {cache:'no-store', signal:request.signal});
      const update: CheckResponse = await response.json();
      if (checking !== request || !dialog.open) return;
      if (!response.ok) throw new Error(update.error || '检查更新失败');
      offer = checkedOffer(update);
      showAvailability(offer);
      void formatPendingNotes(offer);
    } catch (error) {
      if (checking === request && dialog.open) offer = {status:message(error)};
    } finally {
      if (checking === request) { checking = undefined; draw(); }
    }
  }

  async function start(component: Component) {
    const restoring = component === 'web-rollback';
    const web = component !== 'package';
    const selectedRollback = restoring ? rollback : undefined;
    const version = restoring ? selectedRollback?.version : web ? !hideWeb && offer.web?.version
      : !hidePackage && offer.pkg?.local && offer.pkg.version;
    if (!dialog.open || !version || (!restoring && checking) || starting || installing) return;
    starting = true;
    blockingTaskId = undefined;
    installStatus = restoring ? '正在回滚网页…' : web ? '正在下载并校验网页组件…' : '正在下载并校验安装包…';
    draw();
    const attempt: Install = {version, component, restart:web ? undefined : offer.pkg?.windows ? 'windows' : 'linux',
      earlierFailure:lastFailure};
    const controller = web ? new AbortController() : undefined;
    const replyTimeout = controller && window.setTimeout(() => controller.abort(), 12000);
    try {
      // The local installer accepts an exact payload with no board client ID.
      const response = await window.fetch(restoring ? rollbackPath : '/api/update-install', {
        method:'POST', headers:{'Content-Type':'application/json'},
        body:JSON.stringify(selectedRollback ? {token:selectedRollback.token} : web ? {version, component:'web'} : {version}),
        signal:controller?.signal});
      const result: Receipt = await response.json().catch(() => ({}));
      if (!response.ok && response.status < 500) {
        installStatus = result.error || (restoring ? '启动网页回滚失败' : '启动更新失败');
        if (response.status === 423 && typeof result.blocking_task_id === 'string'
            && /^[0-9a-f]{24}$/.test(result.blocking_task_id)) blockingTaskId = result.blocking_task_id;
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
      window.clearTimeout(replyTimeout);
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
      if ((stationPackage !== undefined && stationPackage !== packageVersion)
          || (stationWeb !== undefined && stationWeb !== webVersion)) {
        showAvailability();
        nextBackgroundCheck = 0;
      }
      stationPackage = packageVersion;
      stationWeb = webVersion;
      const packageChanged = packageVersion !== pagePackage, webChanged = webVersion !== pageWeb;
      refreshNotice.hidden = !packageChanged && !webChanged;
      if (!refreshNotice.hidden) {
        const restored = receipt?.component === 'web-rollback' && receipt.state === 'installed' && receipt.version === (webVersion || packageVersion);
        const label = packageChanged ? 'DeckLab 服务端已更新' : restored ? 'DeckLab 网页已回滚' : 'DeckLab 网页已更新';
        render(h(RefreshNotice, {
          label:window.DeckLabI18n?.translate(label) || label,
          version:'v' + (packageChanged ? packageVersion : webVersion || packageVersion),
          reload:() => window.location.reload(),
        }), refreshNotice);
      }
    }
    lastFailure = failure;
    const pending = receipt?.state === 'downloading' || receipt?.state === 'installing';
    if (!installing && !starting && pending && receipt.version && targetVersion.test(receipt.version)
        && (!receipt.component || receipt.component === 'package' || receipt.component === 'web'
          || receipt.component === 'web-rollback')) {
      discardCheck();
      const component = receipt.component === 'web' || receipt.component === 'web-rollback' ? receipt.component : 'package';
      installing = {version:receipt.version, component, restart:component === 'package' ? 'linux' : undefined};
      const activity = component === 'web-rollback' ? '正在回滚网页' : '正在更新';
      const label = window.DeckLabI18n?.translate(activity) || activity;
      offer = {status:label + ' v' + receipt.version};
      rollback = undefined;
      followInstallation();
    }
    if (validPackage && access.admin_signed_in === true && access.package_version) void probeAvailability();
    if (!installing) return;
    const {component, restart, version} = installing;
    const matching = matches(receipt, installing);
    const failed = failedAttempt(failure, installing);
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
      window.clearTimeout(installPoll);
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

export const webUpdate = {create};
