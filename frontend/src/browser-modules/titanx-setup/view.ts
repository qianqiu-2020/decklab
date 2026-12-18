import {validCom, value} from './form';
import type {Candidate, ComponentStatus, Connection, DesktopAccess, InitializeStatus, Lab, StationChange, StationStatus, Status} from './station';

export interface BoardScope {serial?: string; label?: string; key?: string}
export type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
export type ButtonClick = import('preact').TargetedMouseEvent<HTMLButtonElement>;
type InputEvent = import('preact').TargetedEvent<HTMLInputElement>;
type SelectEvent = import('preact').TargetedEvent<HTMLSelectElement>;
type InputProps = import('preact').JSX.IntrinsicElements['input'];

export interface View {
  board: BoardScope | null;
  changed?: boolean;
  onChanged?: () => void;
  personal: boolean;
  personalAddress?: string;
  personalBroker?: string;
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
}

export type Draft = Partial<Pick<View, 'personal' | 'personalAddress' | 'personalBroker' | 'picks' | 'pickedLab' | 'firstCom' | 'addSerial' | 'addCom' | 'tab'>>;

interface Actions {
  updateDraft(view: View, draft: Draft): void;
  listLabs(view: View, event: ButtonClick): void;
  resetLabs(view: View): void;
  initialize(view: View, status: InitializeStatus, event: FormSubmit): void;
  switchProfile(view: View, station: StationStatus): void;
  setParticipation(view: View, station: StationStatus, slot: string, serial: string, paused: boolean): void;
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
  const platformStates: Record<string, string> = {online:'在线', offline:'离线', unconfirmed:'平台未匹配', paused:'已暂停'};
  const boardStates: Record<string, string> = {idle:'空闲', offline:'离线', busy:'运行中', flashing:'刷机中', error:'错误'};
  const localStates = {adb_verified:'本机 ADB 已确认', adb_unverified:'待确认串口或 ADB', disconnected:'本机未连接',
    serial_connected:'本机串口已连接', serial_adb:'本机串口和 ADB 已连接'};
  const channelNames = {uart:'串口', adb:'ADB', ssh:'SSH'};
  const desktopLabels = {allowed:'桌面已授权', disabled:'桌面未授权', unconfigured:'桌面未配置'};

  function DesktopPolicy({access}: {access?: DesktopAccess}) {
    return h('span', {className:'tx-desktop-policy', 'data-access':access},
      access && desktopLabels[access] || '桌面授权待确认');
  }

  function DesktopHelp() {
    return h('details', {className:'tx-desktop-help'},
      h('summary', null, '如何更改桌面授权？'),
      h('p', {className:'log-note'}, '有该板操作权限的 AI 默认可以使用桌面。未保存连接时，工位会在打开桌面时通过 USB ADB 核对板卡。'),
      h('p', {className:'log-note'}, '要关闭访问，在该板的「桌面 → 连接设置」取消勾选「允许持有该设备授权的 AI 使用桌面」并保存。此设置同时影响 TitanX 和其他持有该板授权的 Agent。连接还需板卡在线、桌面服务可用且空闲。'));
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

  function siteOrigin(address?: string | null) {
    try {
      const url = new URL(address || '');
      if (url.protocol === 'https:' && !url.username && !url.password) return url.origin;
    } catch { /* The user may still be entering a site URL. */ }
    return '';
  }

  function SiteLink({address, path, label}: {address?: string | null; path: string; label: string}) {
    const origin = siteOrigin(address);
    return origin ? h('a', {href:origin + path, target:'_blank', rel:'noopener noreferrer'}, label) : label;
  }

  function PersonalConnection({view, connection, defaults, node}: {
    view: View; connection?: Connection; defaults?: InitializeStatus; node?: string | null;
  }) {
    const address = connection?.api_url || defaults?.api_url || '';
    const broker = connection?.broker || defaults?.broker || '';
    const plain = /^tcp:\/\//i.test((view.personalBroker ?? broker).trim());
    const currentAddress = view.personalAddress ?? address;
    const link = (path: string, label: string) => h(SiteLink, {address:currentAddress, path, label});
    const preview = node || (siteOrigin(address) && siteOrigin(address) === siteOrigin(currentAddress) && defaults?.personal_node_id);
    const secret = {type:'password', autoComplete:'new-password', required:!connection,
      placeholder:connection ? '留空保留现有值' : '粘贴完整令牌'};
    return h('section', {className:'tx-section', key:'personal'},
      h('h3', null, '个人设备空间'),
      h('p', {className:'log-note'}, '在同一账号的 ', link('/mcp', 'MCP 服务'), ' 获取个人密钥，在 ',
        link('/personal', '个人设备空间'), ' 查找本机。节点 ID 一致时沿用原节点令牌，新节点需要新令牌。'),
      h(HostPlanNotice, null),
      preview && h('p', {className:'log-note', id:'titanx-node-preview'}, '本机节点 ID ',
        h('span', {className:'mono', 'data-i18n-ignore':''}, preview)),
      h('div', {className:'settings-grid'},
        field('TitanX 平台或 MCP 地址', {name:'api_url', type:'url', required:true, readOnly:!!connection,
          placeholder:'https://titanx.example.test', defaultValue:address,
          onInput:(event: InputEvent) => actions.updateDraft(view, {personalAddress:event.currentTarget.value})}),
        field('MQTT 地址', {name:'broker', required:true, placeholder:'ssl://mqtt.example.test:8883',
          defaultValue:broker, onInput:(event: InputEvent) => actions.updateDraft(view, {personalBroker:event.currentTarget.value})}),
        field('MCP 个人密钥', {name:'mcp_token', ...secret}),
        field('本机节点令牌', {name:'agent_key', ...secret})),
      plain && h('label', null, h('input', {type:'checkbox', name:'allow_plain_mqtt', required:true,
        defaultChecked:!!connection?.allow_plain_mqtt && (view.personalBroker ?? broker) === broker}),
        ' 仅限可信隔离网络，允许 tcp:// 明文传输节点令牌、终端输入、串口日志和用例输出。用例下发还可能包含脚本和板卡登录信息。'),
      h(MqttCredentials, {connection}));
  }

  function HostPlanNotice() {
    return h('p', {className:'log-note'}, '从当前账号的 TitanX 计划下发已评审、已发布的上位机脚本时，脚本会直接在这台电脑上运行，可访问执行器账号的文件。');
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
        h('span', null, chosen ? view.personal ? '槽位 ' + slot : validCom(firstCom, slot) ? '槽位 ' + slot + ' · COM ' + com : '请调整起始 COM' : ''),
        view.personal && h(DesktopPolicy, {access:candidate.desktop_access}),
        !view.personal && field('', {name:'project:' + candidate.serial, defaultValue:candidate.project || '', disabled:!chosen,
          placeholder:'沿用默认项目', maxLength:80, 'aria-label':candidate.serial + ' 的项目类型'}));
    });
    return h('form', {id:'titanx-form', inert:view.saving, onSubmit:(event: FormSubmit) => { actions.initialize(view, status, event); }},
      status.personal_supported === false && h('p', {className:'log-note'}, '当前 TitanX 组件只支持实验室。接入个人设备前请先更新组件。'),
      status.replace_revision && h('div', {className:'tx-heading'}, '原实验室配置将保留',
        h('button', {type:'button', onClick:() => actions.refresh(view)}, '返回实验室工位')),
      status.personal_supported && !status.replace_revision && h('div', {className:'is-tabs tx-tabs', role:'group', 'aria-label':'接入方式'},
        h('button', {type:'button', 'aria-pressed':view.personal, onClick:() => actions.updateDraft(view, {personal:true})}, '个人设备'),
        h('button', {type:'button', 'aria-pressed':!view.personal, onClick:() => actions.updateDraft(view, {personal:false})}, '实验室工位')),
      view.personal ? h(PersonalConnection, {view, defaults:status}) : h(Fragment, null,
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
        h(MqttCredentials, {connection:undefined}))),
      h('section', {className:'tx-section'}, h('h3', null, view.personal ? '允许远程操作的板卡' : '登记板卡'),
        !view.personal && h('div', {className:'settings-grid'},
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
        view.personal && h(DesktopHelp, null),
        h('p', {className:'log-note'}, view.personal ? 'DeckLab 为本机组件签发一份全部设备的维护者授权。仅勾选的板卡接收 TitanX 用例和远程操作。关闭网页后仍会持续上报新增串口输出，暂停接入后停止上报。' : '所有勾选的板卡登记到同一实验室。离线板保留槽位，待上线并核对身份后建档。'),
        !view.personal && h('label', null, h('input', {name:'accept_dispatch', type:'checkbox'}), ' 允许 TitanX 自动调度新登记的板卡')),
      h('div', {className:'tx-submit'}, h('button', {type:'submit', className:'pri', id:'titanx-submit',
        disabled:!count || (!view.personal && (!view.pickedLab || !validCom(firstCom, count)))}, view.personal ? '接入个人设备' : '初始化并登记')));
  }

  function BoardIdentity({serial, board, label, unknown}: {
    serial: string; board?: Candidate; label?: string; unknown?: boolean;
  }) {
    const name = board?.label || label || serial;
    return h('div', {className:'tx-identity', id:'tx-board-' + serial}, h('strong', {'data-i18n-ignore':''}, name),
      name !== serial && h('small', {className:'mono', 'data-i18n-ignore':''}, serial),
      unknown ? h('small', {className:'tx-channel-warning'}, '本机未确认板号') : board &&
        h('small', {className:'tx-local', 'data-state':!board.online ? 'offline' : board.busy ? 'busy' : 'online'},
          !board.online ? '本机离线' : board.busy ? '本机占用中' : '本机在线'));
  }

  function Registration({view, station, slot, serial}: {view: View; station: StationStatus; slot: string; serial: string}) {
    const board = station.boards?.find(item => item.serial === serial);
    const unknown = !!station.boards && !board;
    const registered = station.registered?.includes(serial);
    const pending = station.enrollment?.slot === slot ? station.enrollment.state : null;
    const local = station.local_board_states?.[serial];
    const paused = (station.paused_slots || []).includes(slot), applied = station.applied_slots?.[slot] === serial;
    const pauseState = applied ? '正在暂停' : '已暂停';
    const text = station.personal ? paused ? pauseState
      : registered ? '平台已匹配' : !station.registered || station.platform_error ? '待回查' : '平台未匹配'
      : registered ? '已登记' : pending === 'permission-denied' ? '登记权限不足'
      : pending === 'awaiting-readback' ? '登记结果待确认' : !station.registered || station.platform_error ? '待回查'
      : station.reported_slots?.includes(slot) ? '已上报，待建档' : station.reported_slots ? '等待 TitanX 上报' : '待登记';
    const remote = station.board_states?.[serial] || '';
    const channels = station.personal && !paused && applied ? station.reported_channels?.[serial] : undefined;
    const missingSerial = channels && !channels.includes('uart') && (local === 'serial_connected' || local === 'serial_adb');
    const activity = paused ? station.personal ? '' : pauseState
      : !applied ? '等待执行器应用' : boardStates[remote] || remote || (local ? localStates[local] : '');
    const tone = paused ? 'paused' : remote === 'offline' || remote === 'error' ? 'offline'
      : registered && applied ? 'active' : 'pending';
    return h('li', null,
      h(BoardIdentity, {board, serial, unknown, label:view.board?.label || view.board?.key}),
      h('div', {className:'tx-mapping'}, '槽位 ' + slot + (station.personal ? '' : ' · COM ' + (station.first_com + Number(slot) - 1)),
        channels && h('div', {className:'tx-channels'}, channels.map(item => channelNames[item]).join(' · ') || '暂无通道'),
        station.personal && h(DesktopPolicy, {access:station.desktop_access?.[serial]}),
        missingSerial && h('div', {className:'tx-channel-warning'}, '平台未收到串口地址')),
      h('div', {className:'tx-states'}, h('span', {'data-state':tone}, text),
        station.revision && activity && h('small', null, activity)),
      station.revision && h('button', {type:'button', disabled:paused && unknown, 'aria-describedby':'tx-board-' + serial, onClick:() => {
        actions.setParticipation(view, station, slot, serial, paused);
      }}, paused ? '恢复接入' : '暂停接入'));
  }

  function AddBoard({view, station, board}: {view: View; station: StationStatus; board: Candidate}) {
    const next = station.next_slot || 0, minimum = station.first_com + next - 1;
    const com = Number(view.addCom), slot = com - station.first_com + 1;
    const canAdd = !!station.revision && !!next && !view.loading && !!station.available_boards;
    const expanded = canAdd && view.addSerial === board.serial;
    const valid = expanded && slot >= next && validCom(com, 1);
    return h('li', {className:'tx-candidate'},
      h(BoardIdentity, {board, serial:board.serial}),
      h('div', {className:'tx-mapping'}, station.personal ? h(DesktopPolicy, {access:board.desktop_access}) : '—'),
      h('div', {className:'tx-states'}, h('span', {'data-state':'available'}, '未接入')),
      h('button', {type:'button', disabled:!canAdd, 'aria-expanded':expanded, 'aria-describedby':'tx-board-' + board.serial,
        'aria-controls':expanded ? 'titanx-add-panel' : undefined,
        onClick:(event: ButtonClick) => {
          actions.updateDraft(view, {addSerial:expanded ? '' : board.serial, addCom:String(minimum)});
          if (!expanded) event.currentTarget.closest('li')?.scrollIntoView({block:'nearest'});
        }},
        expanded ? '取消添加' : '添加板卡'),
      expanded && h('div', {id:'titanx-add-panel'},
        h('form', {key:view.formId, id:'titanx-add-form', onSubmit:(event: FormSubmit) => {
          event.preventDefault();
          if (!valid || view.addSerial !== board.serial) return;
          const project = value(new FormData(event.currentTarget), 'project').trim();
          actions.apply(view, station, {action:'add-board', node_id:station.node_id, lab_id:station.lab_id,
            serial:board.serial, project, slot, com}, station.personal ? '配置已保存，正在核对平台上的板卡。'
            : '板卡配置已保存。执行器重新连接后自动登记，离线板将在上线后登记。');
        }},
        !station.personal && h('div', {className:'settings-grid'},
          field('项目类型', {name:'project', id:'titanx-add-project', maxLength:80, required:true,
            defaultValue:board.project || station.default_project || ''}),
          field('服务器 100 的 COM', {id:'titanx-add-com', type:'number', min:minimum, max:65535, required:true,
            value:view.addCom, onInput:(event: InputEvent) => actions.updateDraft(view, {addCom:event.currentTarget.value})})),
        h('div', {className:'tx-heading'},
          h('strong', {id:'titanx-add-preview'}, valid ? '槽位 ' + slot + (station.personal ? '' : ' · COM ' + com + ' · 服务器 100') : '请调整起始 COM'),
          h('button', {className:'pri', type:'submit', id:'titanx-add-submit', disabled:!valid,
            'aria-describedby':'tx-board-' + board.serial + ' titanx-add-preview'}, station.personal ? '接入个人设备' : '接入当前实验室')),
        h('p', {className:'log-note'}, station.personal && '接入后可远程操作这块板，关闭网页后仍会持续上报新增串口输出。',
          '添加时会重新连接工位执行器。请在工位空闲时操作。'))));
  }

  function Maintenance({view, station}: {view:View; station:StationStatus}) {
    const connection = station.connection || {};
    return h('section', {className:'tx-section', id:'titanx-maintenance', hidden:view.tab !== 'connection'},
      h('div', {className:'tx-heading'}, h('h3', null, '连接设置'),
        (station.personal || station.personal_setup) && h('button', {type:'button', id:'titanx-switch-profile',
          disabled:view.loading || view.saving, onClick:() => actions.switchProfile(view, station)},
          station.personal ? '断开并清空个人接入' : '切换到个人设备')),
      station.personal_supported === false && h('p', {className:'log-note'}, '接入个人设备前请先更新 TitanX 组件。'),
      h('form', {key:view.formId, id:'titanx-connection', onSubmit:(event: FormSubmit) => actions.changeConnection(view, station, event)},
        station.personal ? h(PersonalConnection, {view, connection, node:station.node_id}) : h(Fragment, null,
        h('div', {className:'settings-grid'},
          field('平台 HTTPS 地址', {name:'api_url', type:'url', required:true, readOnly:!!connection.api_url, defaultValue:connection.api_url || ''}),
          field('实验室编号', {name:'lab_id', type:'number', min:1, required:true, readOnly:!!connection.lab_id,
            defaultValue:connection.lab_id || ''}),
          field('平台访问令牌', {name:'api_token', type:'password', autoComplete:'new-password', placeholder:'留空保留现有值'}),
          field('MQTT 地址', {name:'broker', required:true, defaultValue:connection.broker || ''}),
          field('默认项目类型', {name:'project', maxLength:80, required:true, defaultValue:connection.project || ''})),
        h(MqttCredentials, {connection}),
        h('label', null, h('input', {name:'accept_dispatch', type:'checkbox', defaultChecked:!!connection.accept_dispatch}),
          ' 允许 TitanX 自动调度新登记的板卡')),
        h('div', {className:'board-tests-actions'},
          h('button', {type:'submit', className:'pri'}, '保存连接配置'),
          !station.personal && h('button', {type:'button', id:'titanx-retry', onClick:() => {
            actions.apply(view, station, {action:'maintain', operation:'retry'}, '已请求重新连接并核对登记。');
          }}, '重新连接并核对登记'))));
  }

  function Readback({view, station}: {view: View; station: StationStatus}) {
    const slots = Object.entries(station.slots);
    const visible = view.board ? slots.filter(([, serial]) => serial === view.board?.serial) : slots;
    // A lab without platform readback may still have a confirmed local
    // inventory. Display it without granting the ability to assign a slot.
    const choices = station.available_boards ? availableBoards(view, station)
      : (station.boards || []).filter(board => (!view.board || board.serial === view.board.serial)
        && !slots.some(([, serial]) => serial === board.serial));
    const unconfirmed = station.boards && visible.some(([, serial]) => !station.boards?.some(board => board.serial === serial));
    const enabled = slots.filter(([slot]) => !station.paused_slots?.includes(slot));
    const online = enabled.filter(([slot]) => station.reported_slots?.includes(slot));
    const scoped = view.board ? '当前板卡 · ' + (view.board.label || view.board.key || view.board.serial || '')
      + (visible.length ? '' : station.personal ? ' · 尚未接入' : ' · 尚未分配 TitanX 槽位和 COM')
      : h(Fragment, null, h('span', null, '已启用', ' ', enabled.length),
        enabled.length !== slots.length && h('span', null, '已暂停', ' ', slots.length - enabled.length),
        (station.available_boards || station.boards) && h('span', null, '未接入', ' ', choices.length));
    const worker = station.worker_state || '', platform = (station.platform_state || '').toLowerCase();
    const platformLabel = station.personal && platform === 'online' && enabled.length > 1
      ? online.length + '/' + enabled.length + ' 在线'
      : platformStates[platform] || station.platform_state || '待回查';
    const local = visible.filter(([slot, serial]) => !station.paused_slots?.includes(slot) && !station.registered?.includes(serial))
      .map(([, serial]) => station.local_board_states?.[serial]);
    const checkCables = local.length > 0 && local.every(state => state === 'adb_unverified' || state === 'disconnected');
    const waiting = station.personal && !station.platform_error && worker === 'active'
      && local.length > 0 && (platform === 'unconfirmed' || (platform === 'online' && checkCables));
    function showTab(tab: View['tab']) { actions.updateDraft(view, {tab}); }
    return h('section', {id:'titanx-readback', inert:view.saving || view.loading || view.reload},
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
            h('div', null, h('dt', null, station.personal ? '接入方式' : '实验室'), h('dd', {id:'titanx-lab-name', 'data-i18n-ignore':station.personal ? undefined : ''},
              station.personal ? '个人设备' : station.lab_name || (station.lab_id ? '实验室 ' + station.lab_id : '—'))),
            h('div', null, h('dt', null, '节点 ID'), h('dd', {id:'titanx-node-name', className:'mono', 'data-i18n-ignore':''}, station.node_id)),
            h('div', null, h('dt', null, '本机执行器'), h('dd', {id:'titanx-worker-state', 'data-state':worker},
              workerStates[worker] || '状态未知')),
            h('div', null, h('dt', null, station.personal ? 'TitanX 板卡' : 'TitanX 节点'), h('dd', {id:'titanx-platform-state', 'data-state':platform},
              platformLabel))),
          waiting && h('p', {className:'log-note', id:'titanx-match-help'},
            checkCables
              ? '请检查串口接线或 USB 数据线，在 DeckLab 确认板卡身份后刷新。'
              : ['平台暂未返回匹配的板卡。请到 ', h(SiteLink, {address:station.connection?.api_url, path:'/personal', label:'个人设备空间'}),
                ' 核对上方节点 ID。若已绑定，请在「连接设置」填写原记录的节点令牌，并确认两种令牌属于同一账号。'])),
        h('section', {className:'tx-section tx-inventory'},
          h('div', {className:'tx-heading'}, h('h3', null, '板卡管理'), h('span', {id:'titanx-scope'}, scoped)),
          (visible.length > 0 || choices.length > 0) && h('div', {className:'tx-columns', 'aria-hidden':'true'},
            h('span', null, '板卡与本机连接'), h('span', null, station.personal ? '槽位与远程访问' : '槽位与 COM'),
            h('span', null, 'TitanX 状态'), h('span', null, '操作')),
          h('ul', {id:'titanx-registered', className:'tx-board-list'},
            visible.map(([slot, serial]) => h(Registration, {key:slot, view, station, slot, serial}))),
          choices.length > 0 && h('ul', {id:'titanx-available', className:'tx-board-list'},
            choices.map(board => h(AddBoard, {key:board.serial, view, station, board}))),
          (!visible.length && !choices.length || unconfirmed) && h('p', {id:'titanx-identity-help', className:'log-note'},
            '请在 DeckLab 确认硬件板号后刷新。仅凭串口名称无法接入或恢复板卡。'),
          choices.length > 0 && !station.next_slot && h('p', {className:'log-note'}, '暂无可用槽位，请刷新工位状态。'),
          station.personal && h('p', {className:'log-note'}, '接入中的板卡会持续上报新增串口输出。要停止上报，请暂停接入。'),
          station.personal && h(HostPlanNotice, null),
          station.personal && h(DesktopHelp, null))),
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
