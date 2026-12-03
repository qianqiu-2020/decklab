// TitanX station enrollment and optional component installation.
(function (global: Window) {
  'use strict';

  interface BoardScope {serial?: string; label?: string; key?: string}
  interface Candidate {serial: string; label: string; online: boolean; project?: string}
  interface Lab {id: number; name: string}
  interface InitializeStatus {configured: false; node_id: string; boards: Candidate[]}
  interface ComponentStatus {state?: string; version: string; local_install: boolean; error?: string}
  interface Connection {
    broker?: string | null; api_url?: string | null; lab_id?: number | null;
    username?: string | null; project?: string | null; accept_dispatch?: boolean | null;
  }
  interface StationStatus {
    configured: true;
    node_id?: string | null;
    lab_id?: number | null;
    lab_name?: string;
    revision?: string;
    worker_state?: string;
    platform_state?: string | null;
    platform_error?: string;
    first_com: number;
    slots: Record<string, string>;
    registered?: string[];
    reported_slots?: string[];
    paused_slots?: string[];
    applied_slots?: Record<string, string>;
    board_states?: Record<string, string | null>;
    enrollment?: {state: string; slot?: string} | null;
    connection?: Connection;
    available_boards?: Candidate[];
    default_project?: string;
    next_slot?: number | null;
  }
  type Status = InitializeStatus | StationStatus | {component: ComponentStatus};
  type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
  type InputEvent = import('preact').TargetedEvent<HTMLInputElement>;
  type SelectEvent = import('preact').TargetedEvent<HTMLSelectElement>;
  type ButtonClick = import('preact').TargetedMouseEvent<HTMLButtonElement>;
  type InputProps = import('preact').JSX.IntrinsicElements['input'];

  interface View {
    board: BoardScope | null;
    status: Status | null;
    tab: 'boards' | 'connection';
    loadId: number;
    labId: number;
    formId: number;
    poll?: number;
    message: string;
    error: boolean;
    loading: boolean;
    reload: boolean;
    saving: boolean;
    installing: boolean;
    listingLabs: boolean;
    labs: Lab[] | null;
    pickedLab: string;
    firstCom: string;
    picks: Set<string>;
    addSerial: string;
    addCom: string;
    openedAddFor?: number;
  }

  const {fetch: clientFetch} = global.DeckLabUI;
  const {h, render, Fragment} = global.preact;
  const host = document.getElementById('titanx-setup') as HTMLDialogElement | null;
  if (!host) return;
  const dialog = host;
  // Station-only Web updates can still use the previous dialog markup.
  if (dialog.firstChild) dialog.textContent = '';
  let current: View | null = null;
  const workerStates: Record<string, string> = {active:'运行中', activating:'启动中', inactive:'未启动', failed:'启动失败'};
  const platformStates: Record<string, string> = {online:'在线', offline:'离线'};
  const boardStates: Record<string, string> = {idle:'空闲', offline:'离线', busy:'运行中', flashing:'刷机中', error:'错误'};

  function live(view: View) { return current === view && dialog.open; }

  function show(view: View, text: string, error = false) {
    view.message = text;
    view.error = error;
    paint(view);
  }

  function errorText(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }

  async function post<T>(fetcher: typeof fetch, path: string, values: object) {
    const response = await fetcher(path, {method:'POST', headers:{'Content-Type':'application/json'},
      body:JSON.stringify(values)});
    const data = await response.json() as T & {error?: string};
    if (!response.ok || data.error) throw new Error(data.error || '工位请求失败');
    return data;
  }

  function request<T>(action: 'status' | 'labs' | 'initialize' | 'add-board' | 'maintain', values: object = {}) {
    return post<T>(clientFetch, '/api/settings', {...values, action:'titanx-' + action});
  }

  function prospects(view: View, station: StationStatus) {
    return (station.available_boards || []).filter(candidate => !view.board || candidate.serial === view.board.serial);
  }

  function display(view: View, status: Status) {
    view.status = status;
    view.formId++;
    if ('component' in status) {
      const component = status.component;
      if (installing(component)) {
        view.poll = global.setTimeout(() => { if (live(view)) void load(view); }, 3000);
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
    const choices = prospects(view, status);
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
    global.clearTimeout(view.poll);
    const id = ++view.loadId;
    view.loading = true;
    view.reload = false;
    show(view, '正在读取工位…');
    try {
      const status = await request<Status>('status');
      if (!live(view) || id !== view.loadId) return false;
      view.loading = false;
      display(view, status);
    } catch (error) {
      if (!live(view) || id !== view.loadId) return false;
      view.loading = false;
      view.reload = true;
      show(view, errorText(error), true);
    }
    return true;
  }

  function installing(component: ComponentStatus) {
    return component.state === 'downloading' || component.state === 'installing';
  }

  async function install(view: View, component: ComponentStatus) {
    if (!live(view) || !component.local_install || installing(component) || view.loading || view.installing) return;
    const id = view.loadId;
    view.installing = true;
    paint(view);
    try {
      // The local installer requires an exact version payload and checks Origin itself.
      await post(global.fetch.bind(global), '/api/components/titanx/install', {version:component.version});
      if (live(view) && id === view.loadId) await load(view);
    } catch (error) {
      if (live(view) && id === view.loadId) show(view, errorText(error), true);
    } finally {
      view.installing = false;
      paint(view);
    }
  }

  function value(values: FormData, name: string): string {
    const selected = values.get(name);
    return typeof selected === 'string' ? selected : '';
  }

  function resetLabs(view: View) {
    ++view.labId;
    view.listingLabs = false;
    view.labs = null;
    view.pickedLab = '';
    paint(view);
  }

  async function listLabs(view: View, event: ButtonClick) {
    const form = event.currentTarget.form;
    if (!form || !live(view) || view.listingLabs) return;
    const data = new FormData(form);
    const id = ++view.labId, generation = view.loadId;
    const valid = () => live(view) && generation === view.loadId && id === view.labId;
    view.listingLabs = true;
    show(view, '正在读取实验室…');
    try {
      const {labs} = await request<{labs: Lab[]}>('labs', {
        api_url:value(data, 'api_url').trim(), api_token:value(data, 'api_token'),
      });
      if (!valid()) return;
      view.labs = labs;
      view.pickedLab = labs.length === 1 ? String(labs[0].id) : '';
      show(view, labs.length ? '' : '该账号没有可访问的实验室。');
    } catch (error) {
      if (valid()) show(view, errorText(error), true);
    } finally {
      if (valid()) { view.listingLabs = false; paint(view); }
    }
  }

  function validCom(first: number, count: number) {
    return Number.isInteger(first) && first >= 1 && first + count - 1 <= 65535;
  }

  async function initialize(view: View, initial: InitializeStatus, event: FormSubmit) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const firstCom = Number(value(data, 'first_com')), lab = Number(value(data, 'lab_id'));
    if (!live(view) || view.status !== initial || view.saving || !view.picks.size || !lab
        || !validCom(firstCom, view.picks.size)) return;
    const slots: Record<number, string> = {}, projects: Record<number, string> = {};
    initial.boards.filter(item => view.picks.has(item.serial)).forEach((item, index) => {
      slots[index + 1] = item.serial;
      const project = value(data, 'project:' + item.serial).trim();
      if (project) projects[index + 1] = project;
    });
    const configuration: Record<string, unknown> = {
      slots, projects, first_com:firstCom, lab_id:lab, accept_dispatch:data.has('accept_dispatch'),
    };
    for (const name of ['api_url','api_token','node_id','broker','username','password','project']) {
      const raw = value(data, name);
      const setting = name === 'api_token' || name === 'password' ? raw : raw.trim();
      if (setting) configuration[name] = setting;
    }
    const generation = view.loadId;
    view.saving = true;
    show(view, '正在初始化工位…');
    try {
      const status = await request<StationStatus>('initialize', {configuration});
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

  async function apply(view: View, station: StationStatus, action: 'maintain' | 'add-board', values: object, success: string) {
    if (!live(view) || view.status !== station || view.saving) return;
    const generation = view.loadId;
    view.saving = true;
    show(view, '正在核对工位并应用配置…');
    try {
      await request<StationStatus>(action, {...values, revision:station.revision});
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
    const connection = station.connection || {}, values = new FormData(event.currentTarget);
    const changes: Record<string, string | number | boolean> = {};
    for (const name of ['broker','api_url','lab_id','username','project','accept_dispatch'] as const) {
      const setting = name === 'accept_dispatch' ? values.has(name) : name === 'lab_id'
        ? Number(value(values, name)) : value(values, name).trim();
      if (setting !== (connection[name] ?? (name === 'accept_dispatch' ? false : ''))) changes[name] = setting;
    }
    for (const name of ['password','api_token']) {
      const secret = value(values, name);
      if (secret) changes[name] = secret;
    }
    if (values.has('clear_mqtt')) { changes.username = ''; changes.password = ''; }
    if (!Object.keys(changes).length) { show(view, '连接配置没有改动。'); return; }
    void apply(view, station, 'maintain', {operation:'connection', connection:changes}, '连接配置已保存。');
  }

  function icon(name: string) {
    return h('svg', {className:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name}));
  }

  function field(label: string, props: InputProps) {
    return h('label', {className:'ft-field'}, label, h('input', props));
  }

  function MqttCredentials({connection}: {connection?: Connection}) {
    const maintenance = !!connection;
    return h('details', {id:maintenance ? 'titanx-maintain-mqtt-auth' : 'titanx-mqtt-auth'},
      h('summary', null, 'MQTT 认证（仅在消息服务器要求登录时填写）'),
      h('p', {className:'log-note'}, maintenance
        ? '沿用当前连接时无需填写。更换需要登录的消息服务器时，请填写新服务器的工位凭据。'
        : '允许匿名连接时留空。需要登录时，请向实验室管理员索取该工位的 MQTT 用户名和密码。'),
      h('div', {className:'settings-grid'},
        field('MQTT 用户名', {name:'username', autoComplete:'off', defaultValue:connection?.username || ''}),
        field('MQTT 密码', {name:'password', type:'password', autoComplete:'new-password',
          placeholder:maintenance ? '留空保留现有值' : undefined})),
      maintenance && h('label', null, h('input', {name:'clear_mqtt', type:'checkbox'}), ' 清除已保存的 MQTT 用户名和密码'));
  }

  function candidateLabel(candidate: Candidate) {
    return candidate.label + (candidate.label === candidate.serial ? '' : ' · ' + candidate.serial)
      + (candidate.online ? '（在线）' : '（离线）');
  }

  function InitializeForm({view, status}: {view: View; status: InitializeStatus}) {
    const count = view.picks.size, all = count > 0 && count === status.boards.length;
    const firstCom = Number(view.firstCom);
    let line = 0;
    const rows = status.boards.map(candidate => {
      const chosen = view.picks.has(candidate.serial);
      const slot = chosen ? ++line : 0;
      const com = firstCom + slot - 1;
      return h('div', {key:candidate.serial, className:'tx-pick-board'},
        h('label', null, h('input', {type:'checkbox', checked:chosen, onChange:(event: InputEvent) => {
          if (event.currentTarget.checked) view.picks.add(candidate.serial);
          else view.picks.delete(candidate.serial);
          paint(view);
        }}), ' ' + candidateLabel(candidate)),
        h('span', null, chosen ? validCom(firstCom, slot) ? '槽位 ' + slot + ' · COM ' + com : '请调整起始 COM' : ''),
        field('', {name:'project:' + candidate.serial, defaultValue:candidate.project || '', disabled:!chosen,
          placeholder:'沿用默认项目', maxLength:80, 'aria-label':candidate.serial + ' 的项目类型'}));
    });
    return h('form', {id:'titanx-form', inert:view.saving, onSubmit:(event: FormSubmit) => { void initialize(view, status, event); }},
      h('section', {className:'tx-section'}, h('h3', null, '目标实验室'),
        h('div', {className:'settings-grid'},
          field('TitanX 平台地址', {name:'api_url', type:'url', placeholder:'https://titanx.example.test',
            required:true, onInput:() => resetLabs(view)}),
          field('平台访问令牌', {name:'api_token', type:'password', autoComplete:'new-password',
            required:true, onInput:() => resetLabs(view)})),
        h('div', {className:'tx-labs'},
          h('label', {className:'ft-field'}, '实验室',
            h('select', {name:'lab_id', required:true, value:view.pickedLab, onChange:(event: SelectEvent) => {
              view.pickedLab = event.currentTarget.value; paint(view);
            }}, h('option', {value:''}, view.labs ? '选择实验室' : '请先读取实验室'),
            view.labs?.map(lab => h('option', {key:lab.id, value:String(lab.id)}, lab.name)))),
          h('button', {type:'button', id:'titanx-labs', disabled:view.listingLabs, onClick:(event: ButtonClick) => {
            void listLabs(view, event);
          }}, '读取实验室'))),
      h('section', {className:'tx-section'}, h('h3', null, '工位连接'),
        h('div', {className:'settings-grid'},
          field('TitanX 节点 ID（可沿用已有节点）', {name:'node_id', maxLength:80, required:true, defaultValue:status.node_id}),
          field('MQTT 地址', {name:'broker', placeholder:'ssl://mqtt.example.test:8883', required:true})),
        h(MqttCredentials, {connection:undefined})),
      h('section', {className:'tx-section'}, h('h3', null, '登记板卡'),
        h('div', {className:'settings-grid'},
          field('默认项目类型', {name:'project', placeholder:'如 K1', maxLength:80, required:true}),
          field('起始 COM（服务器 100）', {name:'first_com', type:'number', min:1, max:65535, required:true,
            value:view.firstCom, onInput:(event: InputEvent) => { view.firstCom = event.currentTarget.value; paint(view); }})),
        h('label', {className:'tx-select-all'},
          h('input', {type:'checkbox', id:'titanx-all', checked:all, ref:(node: HTMLInputElement | null) => {
            if (node) node.indeterminate = count > 0 && !all;
          }, onChange:(event: InputEvent) => {
            view.picks = new Set(event.currentTarget.checked ? status.boards.map(item => item.serial) : []);
            paint(view);
          }}), ' 全选已确认板卡'),
        h('div', {id:'titanx-boards'}, rows),
        h('p', {className:'log-note'}, '所有勾选的板卡登记到同一实验室。离线板保留槽位，待上线并核对身份后建档。'),
        h('label', null, h('input', {name:'accept_dispatch', type:'checkbox'}), ' 允许 TitanX 自动调度新登记的板卡')),
      h('div', {className:'tx-submit'}, h('button', {type:'submit', className:'pri', id:'titanx-submit',
        disabled:!count || !view.pickedLab || !validCom(firstCom, count)}, '初始化并登记')));
  }

  function Registration({view, station, slot, serial}: {view: View; station: StationStatus; slot: string; serial: string}) {
    const label = view.board?.label || view.board?.key || serial;
    const registered = station.registered?.includes(serial);
    const pending = station.enrollment?.slot === slot ? station.enrollment.state : null;
    const text = registered ? '已登记' : pending === 'permission-denied' ? '登记权限不足'
      : pending === 'awaiting-readback' ? '登记结果待确认' : !station.registered || station.platform_error ? '待回查'
      : station.reported_slots?.includes(slot) ? '已上报，待建档' : station.reported_slots ? '等待 TitanX 上报' : '待登记';
    const paused = (station.paused_slots || []).includes(slot), applied = station.applied_slots?.[slot] === serial;
    const remote = station.board_states?.[serial] || '';
    const activity = paused ? applied ? '正在暂停' : '已暂停'
      : applied ? boardStates[remote] || remote : '等待执行器应用';
    return h('li', null,
      h('div', {className:'tx-identity'}, h('strong', {'data-i18n-ignore':''}, label),
        label !== serial && h('small', {'data-i18n-ignore':''}, serial)),
      h('span', {className:'tx-mapping'}, '槽位 ' + slot + ' · COM ' + (station.first_com + Number(slot) - 1)),
      h('div', {className:'tx-states'}, h('span', {'data-state':registered ? 'active' : 'pending'}, text),
        station.revision && activity && h('small', null, activity)),
      station.revision && h('button', {type:'button', onClick:() => {
        if (!live(view) || view.status !== station || view.saving) return;
        if (!paused && !global.confirm('暂停 ' + serial + ' 的 TitanX 接入？档案和测试历史将保留。')) return;
        void apply(view, station, 'maintain', {operation:paused ? 'resume' : 'pause', slot, serial},
          paused ? '已请求按原槽位和 COM 恢复接入。' : '已保存暂停设置，档案和历史已保留。');
      }}, paused ? '恢复接入' : '暂停接入'));
  }

  function AddBoard({view, station}: {view: View; station: StationStatus}) {
    const choices = prospects(view, station);
    const next = station.next_slot || 0, minimum = station.first_com + next - 1;
    const selected = choices.find(item => item.serial === view.addSerial);
    const com = Number(view.addCom), slot = com - station.first_com + 1;
    const valid = !!selected && !!next && slot >= next && validCom(com, 1);
    const hidden = view.loading || !choices.length || !next;
    return h('details', {id:'titanx-add-panel', className:'tx-section', hidden,
      ref:(node: HTMLDetailsElement | null) => {
        if (node && view.board && !hidden && view.openedAddFor !== view.formId) {
          view.openedAddFor = view.formId;
          node.open = true;
        }
      }}, h('summary', null, '添加板卡'),
    h('form', {key:view.formId, id:'titanx-add-form', hidden, onSubmit:(event: FormSubmit) => {
      event.preventDefault();
      if (!valid || hidden) return;
      const project = value(new FormData(event.currentTarget), 'project').trim();
      void apply(view, station, 'add-board', {node_id:station.node_id, lab_id:station.lab_id,
        serial:selected.serial, project, slot, com}, '板卡配置已保存。执行器重新连接后自动登记，离线板将在上线后登记。');
    }},
    h('div', {className:'settings-grid'},
      h('label', {className:'ft-field'}, '板卡',
        h('select', {id:'titanx-add-serial', required:true, value:view.addSerial, onChange:(event: SelectEvent) => {
          view.addSerial = event.currentTarget.value;
          paint(view);
        }}, h('option', {value:''}, '选择要接入的板卡'), choices.map(item =>
          h('option', {key:item.serial, value:item.serial}, candidateLabel(item))))),
      h('label', {className:'ft-field'}, '项目类型',
        h('input', {key:view.addSerial, name:'project', id:'titanx-add-project', maxLength:80, required:true,
          defaultValue:selected ? selected.project || station.default_project || '' : ''}))),
    h('details', null, h('summary', null, '自定义 COM'),
      field('服务器 100 的 COM', {id:'titanx-add-com', type:'number', min:minimum, max:65535, required:true,
        value:view.addCom, onInput:(event: InputEvent) => { view.addCom = event.currentTarget.value; paint(view); }})),
    h('p', {id:'titanx-add-preview'}, valid ? '槽位 ' + slot + ' · COM ' + com + ' · 服务器 100' : ''),
    h('p', {className:'log-note'}, '添加时会重新连接工位执行器。请在工位空闲时操作。'),
    h('button', {className:'pri', type:'submit', id:'titanx-add-submit', disabled:!valid}, '接入当前实验室')));
  }

  function Maintenance({view, station}: {view:View; station:StationStatus}) {
    const connection = station.connection || {};
    return h('section', {className:'tx-section', id:'titanx-maintenance', hidden:view.tab !== 'connection'},
      h('h3', null, '连接设置'),
      h('form', {key:view.formId, id:'titanx-connection', onSubmit:(event: FormSubmit) => changeConnection(view, station, event)},
        h('div', {className:'settings-grid'},
          field('平台 HTTPS 地址', {name:'api_url', type:'url', required:true, readOnly:!!connection.api_url, defaultValue:connection.api_url || ''}),
          field('实验室编号', {name:'lab_id', type:'number', min:1, required:true, readOnly:!!connection.lab_id,
            defaultValue:connection.lab_id || ''}),
          field('平台访问令牌', {name:'api_token', type:'password', autoComplete:'new-password', placeholder:'留空保留现有值'}),
          field('MQTT 地址', {name:'broker', required:true, defaultValue:connection.broker || ''}),
          field('默认项目类型', {name:'project', maxLength:80, required:true, defaultValue:connection.project || ''})),
        h(MqttCredentials, {connection}),
        h('label', null, h('input', {name:'accept_dispatch', type:'checkbox', defaultChecked:!!connection.accept_dispatch}),
          ' 允许 TitanX 自动调度新登记的板卡'),
        h('div', {className:'board-tests-actions'},
          h('button', {type:'submit', className:'pri'}, '保存连接配置'),
          h('button', {type:'button', id:'titanx-retry', onClick:() => {
            void apply(view, station, 'maintain', {operation:'retry'}, '已请求重新连接并核对登记。');
          }}, '重新连接并核对登记'))));
  }

  function Readback({view, station}: {view: View; station: StationStatus}) {
    const slots = Object.entries(station.slots);
    const visible = view.board ? slots.filter(([, serial]) => serial === view.board?.serial) : slots;
    const scoped = view.board ? '当前板卡 · ' + (view.board.label || view.board.key || view.board.serial || '')
      + (visible.length ? '' : ' · 尚未分配 TitanX 槽位和 COM') : '本工位已配置板卡数 · ' + slots.length;
    const worker = station.worker_state || '', platform = (station.platform_state || '').toLowerCase();
    function showTab(tab: View['tab']) { view.tab = tab; paint(view); }
    return h('section', {id:'titanx-readback', inert:view.saving},
      h('div', {className:'is-tabs tx-tabs', role:'group', 'aria-label':'TitanX 工位设置'},
        h('button', {type:'button', id:'titanx-boards-tab', 'aria-pressed':view.tab === 'boards',
          'aria-controls':'titanx-board-panel', onClick:() => showTab('boards')}, '板卡接入'),
        h('button', {type:'button', id:'titanx-connection-tab', 'aria-pressed':view.tab === 'connection',
          'aria-controls':'titanx-maintenance', onClick:() => showTab('connection')}, '连接设置')),
      h('div', {id:'titanx-board-panel', hidden:view.tab !== 'boards'},
        h('section', {className:'tx-section'},
          h('div', {className:'tx-heading'}, h('h3', null, '工位概况'),
            h('button', {id:'titanx-refresh', type:'button', onClick:() => { void load(view); }}, icon('refresh'), '刷新状态')),
          h('dl', {id:'titanx-summary', className:'tx-facts'},
            h('div', null, h('dt', null, '实验室'), h('dd', {id:'titanx-lab-name', 'data-i18n-ignore':''},
              station.lab_name || (station.lab_id ? '实验室 ' + station.lab_id : '—'))),
            h('div', null, h('dt', null, '节点 ID'), h('dd', {id:'titanx-node-name', className:'mono', 'data-i18n-ignore':''}, station.node_id)),
            h('div', null, h('dt', null, '本机执行器'), h('dd', {id:'titanx-worker-state', 'data-state':worker},
              workerStates[worker] || '状态未知')),
            h('div', null, h('dt', null, 'TitanX 节点'), h('dd', {id:'titanx-platform-state', 'data-state':platform},
              platformStates[platform] || station.platform_state || '待回查')))),
        h('section', {className:'tx-section'},
          h('div', {className:'tx-heading'}, h('h3', null, '已配置板卡'), h('span', {id:'titanx-scope'}, scoped)),
          h('ul', {id:'titanx-registered', className:'tx-board-list'},
            visible.map(([slot, serial]) => h(Registration, {key:slot, view, station, slot, serial})))),
        h(AddBoard, {view, station})),
      h(Maintenance, {view, station}));
  }

  function SetupDialog({view}: {view: View}) {
    const status = view.status;
    const component = status && 'component' in status ? status.component : null;
    const station = status && 'configured' in status ? status : null;
    return h(Fragment, null,
      h('header', {className:'board-tests-head'},
        h('h2', {id:'titanx-title'}, icon('plug-connected'), 'TitanX 工位接入'),
        h('button', {type:'button', id:'titanx-close', className:'icon-button', 'aria-label':'关闭', title:'关闭',
          onClick:() => { if (!view.saving) dialog.close(); }}, icon('close'))),
      h('div', {className:'board-tests-body'},
        station?.configured === false ? h(InitializeForm, {view, status:station}) : h('form', {id:'titanx-form', hidden:true}),
        station?.configured ? h(Readback, {view, station}) : h('section', {id:'titanx-readback', hidden:true})),
      h('footer', {className:'tx-feedback'},
        h('p', {role:'status', id:'titanx-message', className:'settings-status', 'data-error':String(view.error)}, view.message),
        h('button', {type:'button', id:'titanx-component-install', className:'pri',
          hidden:!component?.local_install || installing(component) || view.loading, disabled:view.installing,
          onClick:() => { if (component) void install(view, component); }}, '安装 TitanX 组件'),
        h('button', {type:'button', id:'titanx-reload', hidden:!view.reload,
          onClick:() => { void load(view); }}, '重新读取工位')));
  }

  function paint(view: View) {
    if (current === view) render(h(SetupDialog, {view}), dialog);
  }

  function open(board: BoardScope | null = null) {
    if (dialog.open) return;
    if (current) global.clearTimeout(current.poll);
    const view: View = {board, status:null, tab:'boards', loadId:0, labId:0, formId:0, message:'',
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
    global.clearTimeout(current.poll);
    current = null;
    render(null, dialog);
  });
  Object.assign(global, {DeckLabTitanX:{open:() => open(), openBoard:open}});
})(window);
