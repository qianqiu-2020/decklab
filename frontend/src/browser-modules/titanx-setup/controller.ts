import * as stationApi from './station';
import type {InitializeStatus, ComponentStatus, StationStatus, Status} from './station';
import {connectionChanges, initialConfiguration, validCom, value} from './form';
import {availableBoards, componentInstalling, createSetupView} from './view';
import type {BoardScope, ButtonClick, FormSubmit, View} from './view';

export function mountTitanXSetup(dialog: HTMLDialogElement, browser: Window) {
  const {fetch: clientFetch} = browser.DeckLabUI;
  const {h, render} = browser.preact;
  // Station-only Web updates can still use the previous dialog markup.
  if (dialog.firstChild) dialog.textContent = '';
  let current: View | null = null;
  let statusRequest: AbortController | undefined;
  let labRequest: AbortController | undefined;

  function live(view: View) { return current === view && dialog.open; }

  function show(view: View, text: string, error = false) {
    view.message = text;
    view.error = error;
    paint(view);
  }

  function errorText(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }

  function display(view: View, status: Status) {
    view.status = status;
    view.formId++;
    if ('component' in status) {
      const component = status.component;
      if (componentInstalling(component)) {
        view.poll = browser.setTimeout(() => { if (live(view)) void load(view); }, 3000);
        show(view, '正在下载安装 TitanX 组件…');
      } else if (component.state === 'failed') {
        show(view, component.error || 'TitanX 组件安装失败，请重试。', true);
      } else {
        show(view, component.local_install ? '安装同版本的 TitanX 组件后即可接入。'
          : '请在控制机本机打开 DeckLab 安装 TitanX 组件。');
      }
      return;
    }
    if (!status.configured) {
      view.picks = new Set(status.boards.filter(item => !view.board || item.serial === view.board.serial)
        .map(item => item.serial));
      show(view, status.boards.length ? '' : '请先接入板卡并在 DeckLab 确认硬件身份。');
      return;
    }
    const choices = availableBoards(view, status);
    view.addSerial = view.board || choices.length === 1 ? choices[0]?.serial || '' : '';
    view.addCom = status.next_slot ? String(status.first_com + status.next_slot - 1) : '';
    const target = status.enrollment?.slot ? '槽位 ' + status.enrollment.slot : '工位';
    const messages: Record<string, string> = {
      'permission-denied':target + '登记被 TitanX 拒绝。更新有登记权限的平台凭证后，可在连接设置中重试。',
      'awaiting-readback':target + '有一笔登记待确认，执行器会继续回查原档案。',
      'different-target':'待确认的登记和当前工位配置不符，请核对原实验室、槽位和 COM。',
      'unreadable':'无法读取本机的待确认登记，请检查工位服务。',
    };
    const notice = status.platform_error || messages[status.enrollment?.state || ''] || '';
    show(view, notice, !!notice);
  }

  async function load(view: View) {
    browser.clearTimeout(view.poll);
    statusRequest?.abort();
    labRequest?.abort();
    view.listingLabs = false;
    const request = statusRequest = new AbortController();
    const id = ++view.loadId;
    view.loading = true;
    view.reload = false;
    show(view, '正在读取工位…');
    try {
      const status = await stationApi.status(clientFetch, request.signal);
      if (!live(view) || id !== view.loadId) return false;
      view.loading = false;
      display(view, status);
    } catch (error) {
      if (!live(view) || id !== view.loadId) return false;
      view.loading = false;
      view.reload = true;
      show(view, errorText(error), true);
    } finally {
      if (statusRequest === request) statusRequest = undefined;
    }
    return true;
  }

  async function install(view: View, component: ComponentStatus) {
    if (!live(view) || !component.local_install || componentInstalling(component) || view.loading || view.installing) return;
    const id = view.loadId;
    view.installing = true;
    paint(view);
    try {
      // The local installer requires an exact version payload and checks Origin itself.
      await stationApi.install(browser.fetch.bind(browser), component.version);
      if (live(view) && id === view.loadId) await load(view);
    } catch (error) {
      if (live(view) && id === view.loadId) show(view, errorText(error), true);
    } finally {
      view.installing = false;
      paint(view);
    }
  }

  function resetLabs(view: View) {
    labRequest?.abort();
    labRequest = undefined;
    view.listingLabs = false;
    view.labs = null;
    view.pickedLab = '';
    paint(view);
  }

  async function listLabs(view: View, event: ButtonClick) {
    const form = event.currentTarget.form;
    if (!form || !live(view) || view.listingLabs) return;
    const data = new FormData(form);
    const request = labRequest = new AbortController(), generation = view.loadId;
    const valid = () => live(view) && generation === view.loadId && labRequest === request && !request.signal.aborted;
    view.listingLabs = true;
    show(view, '正在读取实验室…');
    try {
      const {labs} = await stationApi.labs(clientFetch, value(data, 'api_url').trim(), value(data, 'api_token'), request.signal);
      if (!valid()) return;
      view.labs = labs;
      view.pickedLab = labs.length === 1 ? String(labs[0].id) : '';
      show(view, labs.length ? '' : '该账号没有可访问的实验室。');
    } catch (error) {
      if (valid()) show(view, errorText(error), true);
    } finally {
      if (valid()) { view.listingLabs = false; paint(view); }
      if (labRequest === request) labRequest = undefined;
    }
  }

  async function initialize(view: View, initial: InitializeStatus, event: FormSubmit) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const firstCom = Number(value(data, 'first_com')), lab = Number(value(data, 'lab_id'));
    if (!live(view) || view.status !== initial || view.saving || !view.picks.size || !lab
        || !validCom(firstCom, view.picks.size)) return;
    const configuration = initialConfiguration(data, initial.boards, view.picks, firstCom, lab);
    const generation = view.loadId;
    view.saving = true;
    show(view, '正在初始化工位…');
    try {
      const status = await stationApi.initialize(clientFetch, configuration);
      if (live(view) && generation === view.loadId) {
        display(view, status);
        show(view, '已保存。执行器启动后会逐板登记，可刷新查看结果。');
      }
    } catch (error) {
      if (live(view) && generation === view.loadId) show(view, errorText(error), true);
    } finally {
      view.saving = false;
      paint(view);
    }
  }

  async function apply(view: View, station: StationStatus, change: stationApi.StationChange, success: string) {
    if (!live(view) || view.status !== station || view.saving) return;
    const generation = view.loadId;
    view.saving = true;
    show(view, '正在核对工位并应用配置…');
    try {
      await stationApi.update(clientFetch, station.revision, change);
      if (live(view) && generation === view.loadId && await load(view) && live(view)) {
        show(view, [success, view.message].filter(Boolean).join(' '), view.error);
      }
    } catch (error) {
      if (live(view) && generation === view.loadId) show(view, errorText(error), true);
    } finally {
      view.saving = false;
      paint(view);
    }
  }

  function changeConnection(view: View, station: StationStatus, event: FormSubmit) {
    event.preventDefault();
    const changes = connectionChanges(new FormData(event.currentTarget), station.connection || {});
    if (!Object.keys(changes).length) { show(view, '连接配置没有改动。'); return; }
    void apply(view, station, {action:'maintain', operation:'connection', connection:changes}, '连接配置已保存。');
  }

  const SetupDialog = createSetupView(browser.preact, {
    updateDraft(view, draft) {
      if (!live(view) || view.saving) return;
      Object.assign(view, draft);
      paint(view);
    },
    listLabs, resetLabs, initialize, apply, changeConnection, install, refresh:load,
    openAddPanel(view, panel) {
      if (view.board && view.openedAddFor !== view.formId) {
        view.openedAddFor = view.formId;
        panel.open = true;
      }
    },
    setParticipation(view, station, slot, serial, paused) {
      if (!live(view) || view.status !== station || view.saving) return;
      if (!paused && !browser.confirm('暂停 ' + serial + ' 的 TitanX 接入？档案和测试历史将保留。')) return;
      void apply(view, station, {action:'maintain', operation:paused ? 'resume' : 'pause', slot, serial},
        paused ? '已请求按原槽位和 COM 恢复接入。' : '已保存暂停设置，档案和历史已保留。');
    },
    close(view) { if (!view.saving) dialog.close(); },
  });

  function paint(view: View) {
    if (current === view) render(h(SetupDialog, {view}), dialog);
  }

  function open(board: BoardScope | null = null) {
    if (dialog.open) return;
    if (current) browser.clearTimeout(current.poll);
    const view: View = {board, status:null, tab:'boards', loadId:0, formId:0, message:'',
      error:false, loading:false, reload:false, saving:false, installing:false, listingLabs:false,
      labs:null, pickedLab:'', firstCom:'1', picks:new Set(), addSerial:'', addCom:''};
    current = view;
    paint(view);
    dialog.showModal();
    void load(view);
  }

  dialog.addEventListener('cancel', event => { if (current?.saving) event.preventDefault(); });
  dialog.addEventListener('close', () => {
    if (dialog.open || !current) return;
    browser.clearTimeout(current.poll);
    statusRequest?.abort();
    labRequest?.abort();
    current = null;
    render(null, dialog);
  });
  Object.assign(browser, {DeckLabTitanX:{open:() => open(), openBoard:open}});
}
