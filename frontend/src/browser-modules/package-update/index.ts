import {checkedOffer, installedOffer, translate, releaseNotes, releaseVersion, newer, matches, failedAttempt, preparedAttempt, installedVersion, targetVersion,
  type Access, type CheckResponse, type Install, type Offer, type Receipt} from './model';
import {UpdateDialog, RefreshNotice} from './view';

const {h, render} = window.preact;
const preparingStatus = '正在下载并校验安装包，准备完成后不会自动安装。';
const preparedStatus = '安装包已准备好。工位空闲后，点“立即更新”安装。';
const verifyingStatus = '正在核对发布渠道和已准备的安装包…';
const lastVersionKey = 'decklab.last-package';

function blocker(receipt?: Receipt) {
  const id = receipt?.blocking_task_id;
  return typeof id === 'string' && /^[0-9a-f]{24}$/.test(id) ? id : undefined;
}

function message(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}
function create(refreshAccess: () => void, openTaskDetails?: (id: string) => void) {
  const {byId: $, fetch, copyText} = window.DeckLabUI;
  const dialog = $('update-dialog') as HTMLDialogElement;
  const refreshNotice = $('web-refresh-notice'), trigger = $('decklab-version') as HTMLButtonElement;
  let offer: Offer = {status:''}, installStatus = '', hidePackage = false;
  let blockingTaskId: string | undefined;
  let checking: AbortController | undefined, starting = false, installing: Install | null = null;
  let pagePackage: string | undefined;
  let stationPackage: string | undefined;
  let backgroundCheck: AbortController | undefined, nextBackgroundCheck = 0;
  let historyRequest: AbortController | undefined;
  let installPoll: number | undefined;
  let lastFailure: Receipt | undefined, lastPrepared: Receipt | undefined;
  let lastVisitChecked = false;
  function showAvailability(checked?: Offer) {
    const current = releaseVersion(stationPackage);
    const candidate = checked?.availableVersion && (!current || newer(checked.availableVersion, current))
      ? checked.availableVersion : undefined;
    const label = candidate ? '有新版本' : '检查 DeckLab 更新';
    const text = (window.DeckLabI18n?.translate(label) || label) + (candidate ? ' v' + candidate : '');
    trigger.classList.toggle('has-update', !!candidate);
    trigger.setAttribute('aria-label', text);
    trigger.dataset.updateLabel = candidate ? text : '';
    trigger.title = stationPackage?.includes('+local.g') ? 'v' + stationPackage + ' · ' + text : text;
  }
  async function probeAvailability() {
    if (backgroundCheck || checking || starting || installing || Date.now() < nextBackgroundCheck) return;
    nextBackgroundCheck = Date.now() + 15 * 60 * 1000;
    const request = backgroundCheck = new AbortController();
    try {
      const response = await fetch('/api/update-check', {cache:'no-store', signal:request.signal});
      if (!response.ok || request.signal.aborted) return;
      const result: CheckResponse = await response.json();
      if (!request.signal.aborted) showAvailability(checkedOffer(result, stationPackage));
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
    render(h(UpdateDialog, {offer, busy:!!checking || starting || !!installing, hidePackage, installStatus,
      prepared:!!lastPrepared && offer.pkg?.version === lastPrepared.version,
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
    checking = undefined;
    historyRequest?.abort();
    historyRequest = undefined;
  }
  function close() { dialog.close(); discardCheck(); }
  dialog.addEventListener('close', () => { if (!dialog.open) discardCheck(); });
  // Record a baseline only on a page served by that version. The old page
  // can see the new service before the user chooses to reload it.
  async function showInstalledChanges(current: string, receipt?: Receipt) {
    if (lastVisitChecked || checking || starting || installing || dialog.open ||
        document.visibilityState !== 'visible' || document.querySelectorAll('dialog[open]').length) return;
    lastVisitChecked = true;
    try {
      const saved = window.localStorage.getItem(lastVersionKey);
      const from = saved || (receipt?.state === 'installed' && receipt.version === current &&
        !receipt.component ? receipt.previous_version : undefined);
      if (!from || !newer(current, from)) {
        if (saved !== current) window.localStorage.setItem(lastVersionKey, current);
        return;
      }
      const request = checking = new AbortController();
      try {
        const response = await fetch('/api/update-check?installed_since=' + from, {cache:'no-store', signal:request.signal});
        if (!response.ok) return;
        const result: CheckResponse = await response.json();
        if (checking !== request || stationPackage !== pagePackage || dialog.open ||
            document.visibilityState !== 'visible' || document.querySelectorAll('dialog[open]').length ||
            window.localStorage.getItem(lastVersionKey) !== saved) return;
        offer = installedOffer(result, from, current);
        window.localStorage.setItem(lastVersionKey, current);
        installStatus = '';
        blockingTaskId = undefined;
        checking = undefined;
        draw();
        dialog.showModal();
      } finally {
        if (checking === request) checking = undefined;
      }
    } catch {
      // A blocked browser store or an older server must not break manual checks.
    }
  }
  async function formatPendingNotes(checked: Offer) {
    const notes = checked.notes;
    if (!notes || !('text' in notes) || !await window.DeckLabUI.loadMarkdown?.() || checked !== offer) return;
    checked.notes = releaseNotes(notes.text);
    if (dialog.open) draw();
  }
  async function loadHistory(checked: Offer, summary: CheckResponse) {
    const request = historyRequest = new AbortController();
    checked.loadingHistory = true;
    try {
      const response = await fetch('/api/update-check?history=1', {cache:'no-store', signal:request.signal});
      if (!response.ok) throw new Error('检查更新失败');
      const result: CheckResponse = await response.json();
      if (request.signal.aborted || offer !== checked) return;
      // A refresh can change the channel, version or permission. This reply
      // supplies text only. Never replace the selected installer or its URL.
      if (result.current !== summary.current || result.latest !== summary.latest ||
          result.channel !== summary.channel || result.package_version !== summary.package_version ||
          result.platform !== summary.platform || result.available !== true || !Array.isArray(result.history)) {
        checked.partial = true;
        return;
      }
      const detail = checkedOffer(result, stationPackage);
      checked.history = detail.history || checked.history;
      checked.partial = detail.partial;
    } catch {
      checked.partial = true;
    } finally {
      checked.loadingHistory = false;
      if (historyRequest === request) {
        historyRequest = undefined;
        if (offer === checked && dialog.open) draw();
      }
    }
  }
  async function check() {
    if (!dialog.open || checking || starting) return;
    if (installing) { refreshAccess(); return; }
    discardCheck();
    backgroundCheck?.abort();
    nextBackgroundCheck = Date.now() + 15 * 60 * 1000;
    const request = checking = new AbortController();
    offer = {status:'正在检查更新…'};
    installStatus = '';
    blockingTaskId = undefined;
    hidePackage = false;
    draw();
    try {
      const response = await fetch('/api/update-check?history=summary', {cache:'no-store', signal:request.signal});
      const update: CheckResponse = await response.json();
      if (checking !== request || !dialog.open) return;
      if (!response.ok) throw new Error(update.error || '检查更新失败');
      offer = checkedOffer(update, stationPackage);
      if (offer.pkg?.local && offer.pkg.version === lastFailure?.version) {
        installStatus = lastFailure.error || '更新未完成，可以重试或下载安装包。';
        blockingTaskId = blocker(lastFailure);
      } else if (offer.pkg?.prepare && offer.pkg.version === lastPrepared?.version) {
        installStatus = preparedStatus;
      }
      showAvailability(offer);
      if (update.history_pending === true && offer.availableVersion) void loadHistory(offer, update);
      void formatPendingNotes(offer);
    } catch (error) {
      if (checking === request && dialog.open) offer = {status:message(error)};
    } finally {
      if (checking === request) { checking = undefined; draw(); }
    }
  }

  async function start(prepare: boolean) {
    const version = !hidePackage && offer.pkg?.local && offer.pkg.version;
    if (!dialog.open || !version || checking || starting || installing) return;
    if (prepare && (!offer.pkg?.prepare || lastPrepared?.version === version)) return;
    starting = true;
    blockingTaskId = undefined;
    installStatus = prepare ? preparingStatus : lastPrepared?.version === version ? verifyingStatus : '正在下载并校验安装包…';
    draw();
    const attempt: Install = {version, prepare, restart:offer.pkg?.platform || 'linux',
      earlierFailure:lastFailure, earlierPrepared:lastPrepared};
    try {
      // The local installer accepts an exact payload with no board client ID.
      const response = await window.fetch('/api/update-install', {
        method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(prepare ? {prepare_version:version} : {version})});
      const result: Receipt = await response.json().catch(() => ({}));
      if (!response.ok && response.status < 500) {
        installStatus = result.error || '启动更新失败';
        if (response.status === 423) blockingTaskId = blocker(result);
        return;
      }
      if (!response.ok || (result.component || 'package') !== 'package'
          || (result.version && result.version !== version)
          || (prepare ? result.state !== 'prepare-started'
            : result.state !== 'installer-opened' && result.state !== 'install-started')) {
        throw new Error(result.error || '启动更新失败');
      }
      installing = attempt;
      if (result.state === 'installer-opened') installStatus = '正在安装更新，DeckLab 将自动重新启动。';
      followInstallation();
    } catch {
      // The installer can outlive this HTTP response, including a Web restart.
      // Reconcile the existing request over /api/access without issuing another POST.
      installing = {...attempt, unconfirmed:true};
      installStatus = '更新请求暂未确认，正在核对原更新回执…';
      followInstallation();
    } finally {
      starting = false;
      draw();
    }
  }

  function observeAccess(access: Access) {
    const packageVersion = access.package_version || access.version;
    const receipt = access.update_install_status, failure = access.update_install_failure;
    const validPackage = typeof packageVersion === 'string' && installedVersion.test(packageVersion);
    if (packageVersion === 'demo') {
      backgroundCheck?.abort();
      pagePackage = stationPackage = undefined;
      delete trigger.dataset.i18nIgnore;
      trigger.disabled = true;
      trigger.removeAttribute('aria-haspopup');
      trigger.classList.remove('has-update');
      trigger.title = '演示工位仅使用模拟设备';
      trigger.setAttribute('aria-label', trigger.title);
      render('演示工位', trigger);
      return;
    }
    if (validPackage && pagePackage === undefined) {
      trigger.disabled = false;
      trigger.setAttribute('aria-haspopup', 'dialog');
      trigger.setAttribute('aria-label', window.DeckLabI18n?.translate('检查 DeckLab 更新') || '检查 DeckLab 更新');
      pagePackage = packageVersion;
      render('v' + (releaseVersion(packageVersion) || packageVersion), trigger);
      trigger.dataset.i18nIgnore = '';
      trigger.title = 'v' + packageVersion;
    }
    if (validPackage) {
      if (stationPackage !== undefined && stationPackage !== packageVersion) {
        backgroundCheck?.abort();
        discardCheck();
        if (!installing && !starting) {
          offer = {status:'DeckLab 服务端已更新'};
          hidePackage = true;
          installStatus = '';
          blockingTaskId = undefined;
          if (dialog.open) draw();
        }
        showAvailability();
        nextBackgroundCheck = 0;
      }
      stationPackage = packageVersion;
      refreshNotice.hidden = packageVersion === pagePackage;
      if (!refreshNotice.hidden) {
        const label = 'DeckLab 服务端已更新';
        render(h(RefreshNotice, {label:window.DeckLabI18n?.translate(label) || label, version:'v' + packageVersion,
          reload:() => window.location.reload()}), refreshNotice);
      }
    }
    if (failure && (!failure.component || failure.component === 'package')) lastFailure = failure;
    if (receipt && (!receipt.component || receipt.component === 'package')) {
      if (receipt.state === 'prepared') lastPrepared = receipt;
      if (receipt.state === 'prepared' || receipt.state === 'installed') lastFailure = undefined;
    }
    const preparing = receipt?.state === 'preparing';
    const pending = preparing || receipt?.state === 'downloading' || receipt?.state === 'installing';
    if (!installing && !starting && pending && receipt.version && targetVersion.test(receipt.version)
        && (!receipt.component || receipt.component === 'package')) {
      discardCheck();
      installing = {version:receipt.version, restart:'linux', prepare:preparing, earlierPrepared:lastPrepared};
      const label = window.DeckLabI18n?.translate('正在更新') || '正在更新';
      offer = {status:label + ' v' + receipt.version};
      followInstallation();
    }
    if (validPackage && access.admin_signed_in === true && access.package_version) {
      const current = releaseVersion(packageVersion);
      if (current && packageVersion === pagePackage) void showInstalledChanges(current, receipt);
      void probeAvailability();
    } else if (access.admin_signed_in === false) {
      backgroundCheck?.abort();
      nextBackgroundCheck = 0;
      showAvailability();
      if (!installing && !starting) {
        discardCheck();
        offer = {status:'请先登录工位管理账号'};
        installStatus = '';
        blockingTaskId = undefined;
        if (dialog.open) draw();
      }
    }
    if (!installing) return;
    const {restart, version} = installing;
    const matching = matches(receipt, installing);
    const failed = failedAttempt(failure, installing);
    const prepared = preparedAttempt(receipt, installing);
    // Another tab or the CLI can install while this page misses "prepared".
    // Only accept that transition with the package receipt and both live versions.
    const confirmed = matching && receipt?.state === 'installed' && access.version === version;
    const installed = installing.prepare ? confirmed && access.package_version === version
      : restart === 'windows' ? packageVersion === version : confirmed;
    if (installed || prepared || failed) {
      if (installed) {
        lastPrepared = undefined;
        offer.status = translate('当前版本') + ' v' + version;
      }
      blockingTaskId = failed ? blocker(failure) : undefined;
      installStatus = installed ? '更新已安装。' : prepared ? preparedStatus : failure?.error || '更新未完成，可以重试或下载安装包。';
      hidePackage = installed;
      installing = null;
      window.clearTimeout(installPoll);
      installPoll = undefined;
      draw();
      if (prepared && dialog.open && !offer.pkg) void check();
    } else if (matching && pending && preparing === !!installing.prepare) {
      installing.unconfirmed = false;
      const next = preparing ? preparingStatus : receipt?.state === 'installing'
        ? '正在安装更新，DeckLab 将自动重新启动。' : lastPrepared?.version === version ? verifyingStatus : '正在下载并校验安装包…';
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

export const packageUpdate = {create};
