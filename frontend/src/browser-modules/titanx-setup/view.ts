import {validCom, value} from './form';
import type {Candidate, ComponentStatus, Connection, InitializeStatus, Lab, StationChange, StationStatus, Status} from './station';

export interface BoardScope {serial?: string; label?: string; key?: string}
export type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
export type ButtonClick = import('preact').TargetedMouseEvent<HTMLButtonElement>;
type InputEvent = import('preact').TargetedEvent<HTMLInputElement>;
type SelectEvent = import('preact').TargetedEvent<HTMLSelectElement>;
type InputProps = import('preact').JSX.IntrinsicElements['input'];

export interface View {
  board: BoardScope | null;
  status: Status | null;
  tab: 'boards' | 'connection';
  loadId: number;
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

export type Draft = Partial<Pick<View, 'picks' | 'pickedLab' | 'firstCom' | 'addSerial' | 'addCom' | 'tab'>>;

interface Actions {
  updateDraft(view: View, draft: Draft): void;
  listLabs(view: View, event: ButtonClick): void;
  resetLabs(view: View): void;
  initialize(view: View, status: InitializeStatus, event: FormSubmit): void;
  setParticipation(view: View, station: StationStatus, slot: string, serial: string, paused: boolean): void;
  openAddPanel(view: View, panel: HTMLDetailsElement): void;
  apply(view: View, station: StationStatus, change: StationChange, message: string): void;
  changeConnection(view: View, station: StationStatus, event: FormSubmit): void;
  refresh(view: View): void;
  install(view: View, component: ComponentStatus): void;
  close(view: View): void;
}

export function availableBoards(view: View, station: StationStatus) {
  return (station.available_boards || []).filter(candidate => !view.board || candidate.serial === view.board.serial);
}

export function componentInstalling(component: ComponentStatus) {
  return component.state === 'downloading' || component.state === 'installing';
}

export function createSetupView({h, Fragment}: typeof import('preact'), actions: Actions) {
  const workerStates: Record<string, string> = {active:'运行中', activating:'启动中', inactive:'未启动', failed:'启动失败'};
  const platformStates: Record<string, string> = {online:'在线', offline:'离线'};
  const boardStates: Record<string, string> = {idle:'空闲', offline:'离线', busy:'运行中', flashing:'刷机中', error:'错误'};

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
          const picks = new Set(view.picks);
          if (event.currentTarget.checked) picks.add(candidate.serial);
          else picks.delete(candidate.serial);
          actions.updateDraft(view, {picks});
        }}), ' ' + candidateLabel(candidate)),
        h('span', null, chosen ? validCom(firstCom, slot) ? '槽位 ' + slot + ' · COM ' + com : '请调整起始 COM' : ''),
        field('', {name:'project:' + candidate.serial, defaultValue:candidate.project || '', disabled:!chosen,
          placeholder:'沿用默认项目', maxLength:80, 'aria-label':candidate.serial + ' 的项目类型'}));
    });
    return h('form', {id:'titanx-form', inert:view.saving, onSubmit:(event: FormSubmit) => { actions.initialize(view, status, event); }},
      h('section', {className:'tx-section'}, h('h3', null, '目标实验室'),
        h('div', {className:'settings-grid'},
          field('TitanX 平台地址', {name:'api_url', type:'url', placeholder:'https://titanx.example.test',
            required:true, onInput:() => actions.resetLabs(view)}),
          field('平台访问令牌', {name:'api_token', type:'password', autoComplete:'new-password',
            required:true, onInput:() => actions.resetLabs(view)})),
        h('div', {className:'tx-labs'},
          h('label', {className:'ft-field'}, '实验室',
            h('select', {name:'lab_id', required:true, value:view.pickedLab, onChange:(event: SelectEvent) => {
              actions.updateDraft(view, {pickedLab:event.currentTarget.value});
            }}, h('option', {value:''}, view.labs ? '选择实验室' : '请先读取实验室'),
            view.labs?.map(lab => h('option', {key:lab.id, value:String(lab.id)}, lab.name)))),
          h('button', {type:'button', id:'titanx-labs', disabled:view.listingLabs, onClick:(event: ButtonClick) => {
            actions.listLabs(view, event);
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
            value:view.firstCom, onInput:(event: InputEvent) => { actions.updateDraft(view, {firstCom:event.currentTarget.value}); }})),
        h('label', {className:'tx-select-all'},
          h('input', {type:'checkbox', id:'titanx-all', checked:all, ref:(node: HTMLInputElement | null) => {
            if (node) node.indeterminate = count > 0 && !all;
          }, onChange:(event: InputEvent) => {
            actions.updateDraft(view, {picks:new Set(event.currentTarget.checked ? status.boards.map(item => item.serial) : [])});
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
        actions.setParticipation(view, station, slot, serial, paused);
      }}, paused ? '恢复接入' : '暂停接入'));
  }

  function AddBoard({view, station}: {view: View; station: StationStatus}) {
    const choices = availableBoards(view, station);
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
      actions.apply(view, station, {action:'add-board', node_id:station.node_id, lab_id:station.lab_id,
        serial:selected.serial, project, slot, com}, '板卡配置已保存。执行器重新连接后自动登记，离线板将在上线后登记。');
    }},
    h('div', {className:'settings-grid'},
      h('label', {className:'ft-field'}, '板卡',
        h('select', {id:'titanx-add-serial', required:true, value:view.addSerial, onChange:(event: SelectEvent) => {
          actions.updateDraft(view, {addSerial:event.currentTarget.value});
        }}, h('option', {value:''}, '选择要接入的板卡'), choices.map(item =>
          h('option', {key:item.serial, value:item.serial}, candidateLabel(item))))),
      h('label', {className:'ft-field'}, '项目类型',
        h('input', {key:view.addSerial, name:'project', id:'titanx-add-project', maxLength:80, required:true,
          defaultValue:selected ? selected.project || station.default_project || '' : ''}))),
    h('details', null, h('summary', null, '自定义 COM'),
      field('服务器 100 的 COM', {id:'titanx-add-com', type:'number', min:minimum, max:65535, required:true,
        value:view.addCom, onInput:(event: InputEvent) => { actions.updateDraft(view, {addCom:event.currentTarget.value}); }})),
    h('p', {id:'titanx-add-preview'}, valid ? '槽位 ' + slot + ' · COM ' + com + ' · 服务器 100' : ''),
    h('p', {className:'log-note'}, '添加时会重新连接工位执行器。请在工位空闲时操作。'),
    h('button', {className:'pri', type:'submit', id:'titanx-add-submit', disabled:!valid}, '接入当前实验室')));
  }

  function Maintenance({view, station}: {view:View; station:StationStatus}) {
    const connection = station.connection || {};
    return h('section', {className:'tx-section', id:'titanx-maintenance', hidden:view.tab !== 'connection'},
      h('h3', null, '连接设置'),
      h('form', {key:view.formId, id:'titanx-connection', onSubmit:(event: FormSubmit) => actions.changeConnection(view, station, event)},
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
            actions.apply(view, station, {action:'maintain', operation:'retry'}, '已请求重新连接并核对登记。');
          }}, '重新连接并核对登记'))));
  }

  function Readback({view, station}: {view: View; station: StationStatus}) {
    const slots = Object.entries(station.slots);
    const visible = view.board ? slots.filter(([, serial]) => serial === view.board?.serial) : slots;
    const scoped = view.board ? '当前板卡 · ' + (view.board.label || view.board.key || view.board.serial || '')
      + (visible.length ? '' : ' · 尚未分配 TitanX 槽位和 COM') : '本工位已配置板卡数 · ' + slots.length;
    const worker = station.worker_state || '', platform = (station.platform_state || '').toLowerCase();
    function showTab(tab: View['tab']) { actions.updateDraft(view, {tab}); }
    return h('section', {id:'titanx-readback', inert:view.saving},
      h('div', {className:'is-tabs tx-tabs', role:'group', 'aria-label':'TitanX 工位设置'},
        h('button', {type:'button', id:'titanx-boards-tab', 'aria-pressed':view.tab === 'boards',
          'aria-controls':'titanx-board-panel', onClick:() => showTab('boards')}, '板卡接入'),
        h('button', {type:'button', id:'titanx-connection-tab', 'aria-pressed':view.tab === 'connection',
          'aria-controls':'titanx-maintenance', onClick:() => showTab('connection')}, '连接设置')),
      h('div', {id:'titanx-board-panel', hidden:view.tab !== 'boards'},
        h('section', {className:'tx-section'},
          h('div', {className:'tx-heading'}, h('h3', null, '工位概况'),
            h('button', {id:'titanx-refresh', type:'button', onClick:() => { actions.refresh(view); }}, icon('refresh'), '刷新状态')),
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
          onClick:() => { actions.close(view); }}, icon('close'))),
      h('div', {className:'board-tests-body'},
        station?.configured === false ? h(InitializeForm, {view, status:station}) : h('form', {id:'titanx-form', hidden:true}),
        station?.configured ? h(Readback, {view, station}) : h('section', {id:'titanx-readback', hidden:true})),
      h('footer', {className:'tx-feedback'},
        h('p', {role:'status', id:'titanx-message', className:'settings-status', 'data-error':String(view.error)}, view.message),
        h('button', {type:'button', id:'titanx-component-install', className:'pri',
          hidden:!component?.local_install || componentInstalling(component) || view.loading, disabled:view.installing,
          onClick:() => { if (component) actions.install(view, component); }}, '安装 TitanX 组件'),
        h('button', {type:'button', id:'titanx-reload', hidden:!view.reload,
          onClick:() => { actions.refresh(view); }}, '重新读取工位')));
  }

  return SetupDialog;
}
