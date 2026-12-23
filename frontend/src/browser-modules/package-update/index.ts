import {checkedOffer, releaseNotes, matches, failedAttempt, preparedAttempt, installedVersion, targetVersion,
  type Access, type CheckResponse, type Install, type Offer, type Receipt} from './model';
import {UpdateDialog, RefreshNotice} from './view';

const {h, render} = window.preact;
const preparingStatus = '正在下载并校验安装包，准备完成后不会自动安装。';
const preparedStatus = '安装包已准备好。工位空闲后，点“立即更新”安装。';
const verifyingStatus = '正在核对发布渠道和已准备的安装包…';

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
  const refreshNotice = $('web-refresh-notice'), trigger = $('decklab-version');
  let offer: Offer = {status:''}, installStatus = '', hidePackage = false;
  let blockingTaskId: string | undefined;
  let checking: AbortController | undefined, starting = false, installing: Install | null = null;
  let pagePackage: string | undefined;
  let stationPackage: string | undefined;
  let backgroundCheck: AbortController | undefined, nextBackgroundCheck = 0;
  let installPoll: number | undefined;
  let lastFailure: Receipt | undefined, lastPrepared: Receipt | undefined;
  function showAvailability(checked?: Offer) {
    const candidate = checked?.pkg?.version !== stationPackage ? checked?.pkg?.version : undefined;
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
  }
  function close() { dialog.close(); discardCheck(); }
  dialog.addEventListener('close', () => { if (!dialog.open) discardCheck(); });
  async function formatPendingNotes(checked: Offer) {
    const notes = checked.notes;
    if (!notes || !('text' in notes) || !await window.DeckLabUI.loadMarkdown?.() || checked !== offer) return;
    checked.notes = releaseNotes(notes.text);
    if (dialog.open) draw();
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
    hidePackage = false;
    draw();
    try {
      const response = await fetch('/api/update-check', {cache:'no-store', signal:request.signal});
      const update: CheckResponse = await response.json();
      if (checking !== request || !dialog.open) return;
      if (!response.ok) throw new Error(update.error || '检查更新失败');
      offer = checkedOffer(update);
      if (offer.pkg?.local && offer.pkg.version === lastFailure?.version) {
        installStatus = lastFailure.error || '更新未完成，可以重试或下载安装包。';
        blockingTaskId = blocker(lastFailure);
      } else if (offer.pkg?.prepare && offer.pkg.version === lastPrepared?.version) {
        installStatus = preparedStatus;
      }
      showAvailability(offer);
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
    const attempt: Install = {version, prepare, restart:offer.pkg?.windows ? 'windows' : 'linux',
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
    if (validPackage && pagePackage === undefined) {
      pagePackage = packageVersion;
      render('v' + packageVersion, trigger);
      trigger.dataset.i18nIgnore = '';
    }
    if (validPackage) {
      if (stationPackage !== undefined && stationPackage !== packageVersion) {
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
    if (validPackage && access.admin_signed_in === true && access.package_version) void probeAvailability();
    if (!installing) return;
    const {restart, version} = installing;
    const matching = matches(receipt, installing) && preparing === !!installing.prepare;
    const failed = failedAttempt(failure, installing);
    const prepared = preparedAttempt(receipt, installing);
    const installed = !installing.prepare && (restart === 'windows' ? packageVersion === version
      : access.version === version && matching && receipt?.state === 'installed');
    if (installed || prepared || failed) {
      if (installed) lastPrepared = undefined;
      blockingTaskId = failed ? blocker(failure) : undefined;
      installStatus = installed ? '更新已安装。' : prepared ? preparedStatus : failure?.error || '更新未完成，可以重试或下载安装包。';
      hidePackage = installed;
      installing = null;
      window.clearTimeout(installPoll);
      installPoll = undefined;
      draw();
      if (prepared && dialog.open && !offer.pkg) void check();
    } else if (matching && pending) {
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
