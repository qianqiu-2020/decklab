import * as stationApi from './station';
import type {InitializeStatus, ComponentStatus, StationStatus, Status} from './station';
import {connectionChanges, initialConfiguration, validCom, value} from './form';
import {availableBoards, componentInstalling, createSetupView} from './view';
import type {BoardScope, ButtonClick, FormSubmit, View} from './view';

export function mountTitanXSetup(dialog: HTMLDialogElement, browser: Window) {
  const {fetch: clientFetch} = browser.DeckLabUI;
  const {h, render} = browser.preact;
  const translate = (value: string) => browser.DeckLabI18n?.translate(value) ?? value;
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

  function boardDefaults(view: View, station: StationStatus) {
    const choices = availableBoards(view, station);
    view.addSerial = view.board ? choices[0]?.serial || '' : '';
    view.addCom = station.next_slot ? String(station.first_com + station.next_slot - 1) : '';
  }

  // A worker may report its boards only on the next heartbeat. Recheck
  // the same saved profile without replacing an open form or repeating a write.
  function followRegistration(view: View, station: StationStatus, attempt: number) {
    const delay = [3000, 6000, 12000, 18000][attempt];
    if (!delay || !station.personal || station.platform_error || station.platform_state === 'paused'
      || (station.worker_state === 'failed' && station.platform_state) || view.tab !== 'boards') return;
    const missing = Object.entries(station.slots).some(([slot, serial]) => {
      if (station.paused_slots?.includes(slot) || station.reported_slots?.includes(slot)) return false;
      const local = station.local_board_states?.[serial];
      return local !== 'disconnected' && (local !== 'adb_unverified' || station.worker_state === 'activating');
    });
    if (!missing) return;
    const currentProfile = () => live(view) && view.status === station && view.tab === 'boards'
      && !view.saving && !view.loading;
    view.poll = browser.setTimeout(async () => {
      if (!currentProfile()) return;
      const request = statusRequest = new AbortController();
      const valid = () => statusRequest === request && !request.signal.aborted && currentProfile();
      try {
        const next = await stationApi.status(clientFetch, request.signal);
        if (!valid()) return;
        if (!('configured' in next) || !next.configured || !next.personal
          || next.node_id !== station.node_id || next.revision !== station.revision) {
          view.reload = true;
          show(view, '工位配置已变化，请刷新状态。', true);
          return;
        }
        // A refreshed inventory must never redirect an open confirmation
        // to a replacement board or silently change the proposed slot.
        const lost = view.addSerial && (station.next_slot !== next.next_slot
          || !availableBoards(view, next).some(board => board.serial === view.addSerial));
        if (!station.available_boards || lost) boardDefaults(view, next);
        if (lost) view.addSerial = '';
        view.status = next;
        const notice = next.platform_error || (lost ? '板卡或槽位已变化，请重新选择。' : '');
        show(view, notice, !!notice);
        followRegistration(view, next, attempt + 1);
      } catch (error) {
        if (valid()) show(view, errorText(error), true);
      } finally {
        if (statusRequest === request) statusRequest = undefined;
      }
    }, delay);
  }

  function display(view: View, status: Status) {
    view.status = status;
    view.personalAddress = undefined;
    view.personalBroker = undefined;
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
      view.personal = !!status.personal_supported;
      view.picks = new Set(status.boards.filter(item => !view.board || item.serial === view.board.serial)
        .map(item => item.serial));
      show(view, status.boards.length ? '' : '请先接入板卡并在 DeckLab 确认硬件身份。');
      return;
    }
    boardDefaults(view, status);
    const target = status.enrollment?.slot ? '槽位 ' + status.enrollment.slot : '工位';
    const messages: Record<string, string> = {
      'permission-denied':target + '登记被 TitanX 拒绝。更新有登记权限的平台凭证后，可在连接设置中重试。',
      'awaiting-readback':target + '有一笔登记待确认，执行器会继续回查原档案。',
      'different-target':'待确认的登记和当前工位配置不符，请核对原实验室、槽位和 COM。',
      'unreadable':'无法读取本机的待确认登记，请检查工位服务。',
    };
    const notice = status.platform_error || messages[status.enrollment?.state || ''] || '';
    show(view, notice, !!notice);
    followRegistration(view, status, 0);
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
      return false;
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
    if (!live(view) || view.status !== initial || view.saving || !view.picks.size || (!view.personal && (!lab
        || !validCom(firstCom, view.picks.size)))) return;
    const configuration = initialConfiguration(data, initial.boards, view.picks, firstCom, lab);
    if (initial.replace_revision && !browser.confirm(translate('切换后本机将停止实验室接单，保留原配置和历史。确认接入个人设备？'))) return;
    const generation = view.loadId;
    view.saving = true;
    show(view, '正在初始化工位…');
    try {
      const status = await stationApi.initialize(clientFetch, configuration, initial.replace_revision);
      if (live(view) && generation === view.loadId) {
        view.changed = true;
        view.tab = 'boards';
        display(view, status);
        show(view, status.personal ? '配置已保存，正在核对平台上的板卡。' : '已保存。执行器启动后会逐板登记，可刷新查看结果。');
      }
    } catch (error) {
      if (live(view) && generation === view.loadId) show(view, errorText(error), true);
    } finally {
      view.saving = false;
      paint(view);
    }
  }

  async function apply(view: View, station: StationStatus, change: stationApi.StationChange, success: string) {
    if (!live(view) || view.status !== station || view.saving || view.loading || view.reload) return;
    browser.clearTimeout(view.poll);
    statusRequest?.abort();
    const generation = view.loadId;
    view.saving = true;
    show(view, '正在核对工位并应用配置…');
    try {
      await stationApi.update(clientFetch, station.revision, change);
      view.changed = true;
      if (station.personal && change.action === 'maintain' && change.operation === 'connection') view.tab = 'boards';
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
      if (draft.tab === 'connection') {
        browser.clearTimeout(view.poll);
        if (!view.loading) statusRequest?.abort();
      }
      if (draft.personal !== undefined && draft.personal !== view.personal) {
        resetLabs(view);
        if (view.status && 'configured' in view.status && !view.status.configured) {
          view.personalAddress = undefined;
          view.personalBroker = undefined;
          view.picks = new Set(view.status.boards.filter(item => !view.board || item.serial === view.board.serial)
            .map(item => item.serial));
        }
      }
      const resumed = draft.tab === 'boards' && view.tab === 'connection';
      Object.assign(view, draft);
      if (resumed && view.status && 'configured' in view.status && view.status.configured && !view.loading) {
        followRegistration(view, view.status, 0);
      }
      paint(view);
    },
    listLabs, resetLabs, initialize, apply, changeConnection, install, refresh:load,
    switchProfile(view, station) {
      if (!live(view) || view.status !== station || view.saving) return;
      if (station.personal_setup) {
        display(view, station.personal_setup);
      } else if (station.personal && browser.confirm(translate('断开本机个人节点，清空本机的两个 TitanX 令牌和板卡分配，并撤销内部授权？'
          + (station.has_lab ? '原实验室配置将恢复。' : '')
          + 'TitanX 保留节点绑定、令牌和历史记录。再次接入时，节点 ID 一致请沿用原节点令牌，节点 ID 改变请生成新令牌。'))) {
        view.tab = 'boards';
        void apply(view, station, {action:'maintain', operation:'disconnect'}, '本机个人接入已清空，工位正在应用变更。');
      }
    },
    setParticipation(view, station, slot, serial, paused) {
      if (!live(view) || view.status !== station || view.saving) return;
      if (!paused && !browser.confirm(translate('暂停 ') + serial + translate(' 的 TitanX 接入？档案和测试历史将保留。'))) return;
      void apply(view, station, {action:'maintain', operation:paused ? 'resume' : 'pause', slot, serial},
        paused ? '已请求按原槽位恢复接入。' : '已保存暂停设置，档案和历史已保留。');
    },
    close(view) { if (!view.saving) dialog.close(); },
  });

  function paint(view: View) {
    if (current === view) render(h(SetupDialog, {view}), dialog);
  }

  function open(board: BoardScope | null = null, onChanged?: () => void) {
    if (dialog.open) return;
    if (current) browser.clearTimeout(current.poll);
    const view: View = {board, onChanged, personal:false, status:null, tab:'boards', loadId:0, formId:0, message:'',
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
    const closed = current;
    current = null;
    render(null, dialog);
    if (closed.changed) closed.onChanged?.();
  });
  return {open};
}
