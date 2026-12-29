import type {Candidate, ComponentStatus, Connection, DesktopAccess, InitializeStatus, StationChange, StationStatus, Status} from './station';
import {assignments, ordered, selectBoards, validSlot, type SlotOrder} from './slots';
import {bayPorts, layerNames} from '../control-slots/station-layout';

export interface BoardScope {serial?: string; label?: string; key?: string}
export type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
type ButtonClick = import('preact').TargetedMouseEvent<HTMLButtonElement>;
type InputEvent = import('preact').TargetedEvent<HTMLInputElement>;
type InputProps = import('preact').JSX.IntrinsicElements['input'];

export interface View {
  board: BoardScope | null;
  changed?: boolean;
  onChanged?: () => void;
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
  picks: Map<string, string>;
  slotOrder: SlotOrder;
  addSerial: string;
  addSlot?: string;
}

export type Draft = Partial<Pick<View, 'personalAddress' | 'personalBroker' | 'picks' | 'slotOrder' | 'addSerial' | 'addSlot' | 'tab'>>;

interface Actions {
  updateDraft(view: View, draft: Draft): void;
  initialize(view: View, status: InitializeStatus, event: FormSubmit): void;
  disconnect(view: View, station: StationStatus): void;
  setParticipation(view: View, station: StationStatus, slot: string, serial: string, paused: boolean): void;
  apply(view: View, station: StationStatus, change: StationChange, message: string): void;
  changeConnection(view: View, station: StationStatus, event: FormSubmit): void;
  refresh(view: View): void;
  install(view: View, component: ComponentStatus): void;
  close(view: View): void;
  copyNode(view: View, node: string): void;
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
        : '允许匿名连接时留空。需要登录时，请填写消息服务器的用户名和密码。'),
      h('div', {className:'settings-grid'},
        field('MQTT 用户名', {name:'username', autoComplete:'off', defaultValue:connection?.username || ''}),
        field('MQTT 密码', {name:'password', type:'password', autoComplete:'new-password',
          placeholder:maintenance ? '留空保留现有值' : undefined})),
      maintenance && h('label', null, h('input', {name:'clear_mqtt', type:'checkbox'}), ' 清除已保存的 MQTT 用户名和密码'));
  }

  function siteOrigin(address?: string | null) {
    try {
      const url = new URL(address || '');
      if (url.protocol === 'https:' && !url.username && !url.password && !url.search && !url.hash &&
          ['/', '/open/mcp', '/open/mcp/'].includes(url.pathname)) return url.origin;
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
      h('div', {className:'tx-heading'}, h('h3', null, '个人设备空间'),
        defaults && address && broker && currentAddress === address && (view.personalBroker ?? broker) === broker &&
          h('small', {id:'titanx-prefilled'}, '已预填平台和 MQTT 地址')),
      h('div', {className:'settings-grid'},
        field('TitanX 平台或 MCP 地址', {name:'api_url', type:'url', required:true, readOnly:!!connection,
          placeholder:'https://titanx.example.test', defaultValue:address,
          onInput:(event: InputEvent) => actions.updateDraft(view, {personalAddress:event.currentTarget.value})}),
        field('MQTT 地址', {name:'broker', required:true, placeholder:'ssl://mqtt.example.test:8883',
          defaultValue:broker, onInput:(event: InputEvent) => actions.updateDraft(view, {personalBroker:event.currentTarget.value})}),
        h('div', {className:'tx-key-step'},
          field('MCP 个人密钥', {name:'mcp_token', ...secret, 'aria-describedby':'titanx-mcp-help'}),
          h('p', {id:'titanx-mcp-help'}, '1. ', link('/mcp', 'MCP 服务'), ' → 生成密钥 → 复制密钥。已有密钥请填原件，前缀无效。')),
        h('div', {className:'tx-key-step'},
          field('本机节点令牌', {name:'agent_key', ...secret, 'aria-describedby':'titanx-node-help'}),
          h('p', {id:'titanx-node-help'}, '2. ', '在同一账号的 ', link('/personal', '个人设备空间'),
            ' 按节点 ID 查找本机。已绑定就用原令牌。首次接入点「生成令牌」→「生成」→「复制」。'))),
      h('p', {className:'log-note', id:'titanx-key-visibility'}, '密钥和令牌只在生成时完整显示一次，请及时保存。'),
      !siteOrigin(currentAddress) && h('p', {className:'log-note'}, '填写 TitanX 的 HTTPS 站点地址后即可打开两个密钥页面。'),
      preview && h('p', {className:'log-note', id:'titanx-node-preview'}, '本机节点 ID ',
        h('span', {className:'mono', 'data-i18n-ignore':''}, preview),
        h('button', {type:'button', onClick:() => actions.copyNode(view, preview)}, '复制节点 ID')),
      plain && h('label', null, h('input', {key:view.personalBroker ?? broker, type:'checkbox', name:'allow_plain_mqtt', required:true,
        defaultChecked:!!connection?.allow_plain_mqtt && (view.personalBroker ?? broker) === broker}),
        ' 仅限可信隔离网络，允许 tcp:// 明文传输节点令牌、终端输入、串口日志和用例输出。用例下发还可能包含脚本和板卡登录信息。'),
      h(MqttCredentials, {connection}),
      h(HostPlanNotice, null));
  }

  function HostPlanNotice() {
    return h('p', {className:'log-note'}, '当前账号的 TitanX 计划可下发已生效用例的上位机脚本。已发布的脚本会直接在这台电脑上运行，可访问执行器账号的文件。');
  }

  function Location({board}: {board: Candidate}) {
    const {position, usb_path, usb_kind} = board;
    if (!position && !usb_path) return null;
    return h('small', {className:'tx-location'},
      position && h('span', null, position.number ? ['控制器 ', position.number, ' · '] : null,
        'Board' + position.slot, position.layer && [' · ', '机架方案 ', layerNames[position.layer], ' · ', bayPorts(position.layer)]),
      usb_path && h('span', null, usb_kind === 'adb' ? 'ADB USB ' : 'UART USB ', usb_path));
  }

  function SlotInput({serial, value, change}: {serial: string; value: string; change: (next: string) => void}) {
    return h('label', {className:'tx-slot-input'}, '槽位',
      h('input', {type:'number', value, step:1, min:1, max:65535, required:true, inputMode:'numeric',
        'aria-label':'TitanX 槽位 · ' + serial, 'data-serial':serial, autoComplete:'off',
        onInput:(event: InputEvent) => change(event.currentTarget.value)}));
  }

  function InitializeForm({view, status}: {view: View; status: InitializeStatus}) {
    const count = view.picks.size, all = count > 0 && count === status.boards.length;
    const boards = ordered(status.boards, view.slotOrder);
    function sortButton(order: SlotOrder, label: string, enabled: boolean) {
      return h('button', {type:'button', 'data-order':order, disabled:!count || !enabled,
        'aria-pressed':view.slotOrder === order, onClick:() => {
          const sorted = ordered(status.boards, order).filter(board => view.picks.has(board.serial));
          actions.updateDraft(view, {slotOrder:order, picks:selectBoards(sorted)});
        }}, label);
    }
    const rows = boards.map(candidate => {
      const chosen = view.picks.has(candidate.serial);
      return h('div', {key:candidate.serial, className:'tx-pick-board'},
        h('label', null, h('input', {type:'checkbox', checked:chosen, onChange:(event: InputEvent) => {
          const picks = event.currentTarget.checked ? selectBoards([candidate], view.picks) : new Map(view.picks);
          if (!event.currentTarget.checked) picks.delete(candidate.serial);
          actions.updateDraft(view, {picks});
        }}), ' ', h('span', {'data-i18n-ignore':''},
          candidate.label && candidate.label !== candidate.serial ? candidate.label + ' · ' : '', candidate.serial),
        ' · ', candidate.online ? '本机在线' : '本机离线', h(Location, {board:candidate})),
        chosen ? h(SlotInput, {serial:candidate.serial, value:view.picks.get(candidate.serial) || '', change:value => {
          actions.updateDraft(view, {picks:new Map(view.picks).set(candidate.serial, value)});
        }}) : h('span', null),
        h(DesktopPolicy, {access:candidate.desktop_access}));
    });
    return h('form', {key:view.formId, id:'titanx-form', inert:view.saving || view.loading || view.reload,
      onSubmit:(event: FormSubmit) => actions.initialize(view, status, event)},
      h(PersonalConnection, {view, defaults:status}),
      h('section', {className:'tx-section'}, h('h3', null, '允许远程操作的板卡'),
        boards.length > 1 && h('div', {id:'titanx-slot-order', role:'group', 'aria-label':'槽位顺序'},
          h('span', null, '重新编号'),
          sortButton('controller', '控制器 / Board', boards.some(board => !!board.position)),
          sortButton('layer', '机架层位', boards.some(board => !!board.position?.layer)),
          sortButton('usb', 'USB 路径', boards.some(board => !!board.usb_path)),
          sortButton('board', '板号', true)),
        boards.length > 1 && h('p', {className:'log-note'},
          '点选顺序会从 1 重新编号，位置未知的板排在最后。也可直接填写槽位。',
          boards.some(board => board.position?.layer) && '层位和接口取自机架方案，请核对实物。'),
        h('label', {className:'tx-select-all'},
          h('input', {type:'checkbox', id:'titanx-all', checked:all, ref:(node: HTMLInputElement | null) => {
            if (node) node.indeterminate = count > 0 && !all;
          }, onChange:(event: InputEvent) => {
            actions.updateDraft(view, {picks:event.currentTarget.checked ? selectBoards(boards, view.picks) : new Map()});
          }}), ' 全选已确认板卡'),
        h('div', {id:'titanx-boards'}, rows),
        h(DesktopHelp, null),
        h('p', {className:'log-note'}, 'DeckLab 为本机组件签发一份全部设备的维护者授权。仅勾选的板卡接收 TitanX 用例和远程操作。关闭网页后仍会持续上报新增串口输出，暂停接入后停止上报。')));
  }

  function BoardIdentity({serial, board, label, unknown}: {
    serial: string; board?: Candidate; label?: string; unknown?: boolean;
  }) {
    const name = board?.label || label || serial;
    return h('div', {className:'tx-identity', id:'tx-board-' + serial}, h('strong', {'data-i18n-ignore':''}, name),
      name !== serial && h('small', {className:'mono', 'data-i18n-ignore':''}, serial),
      board && h(Location, {board}),
      unknown ? h('small', {className:'tx-channel-warning'}, '本机未确认板号') : board &&
        h('small', {className:'tx-local', 'data-state':!board.online ? 'offline' : board.busy ? 'busy' : 'online'},
          !board.online ? '本机离线' : board.busy ? '本机占用中' : '本机在线'));
  }

  function Registration({view, station, slot, serial}: {view: View; station: StationStatus; slot: string; serial: string}) {
    const unsupported = station.personal_supported === false;
    const board = station.boards?.find(item => item.serial === serial);
    const unknown = !!station.boards && !board;
    const registered = station.registered?.includes(serial);
    const local = station.local_board_states?.[serial];
    const paused = (station.paused_slots || []).includes(slot), applied = station.applied_slots?.[slot] === serial;
    const pauseState = applied ? '正在暂停' : '已暂停';
    const text = paused ? pauseState : unsupported ? '待回查'
      : registered ? '平台已匹配' : !station.registered || station.platform_error ? '待回查' : '平台未匹配';
    const remote = station.board_states?.[serial] || '';
    const channels = !unsupported && !paused && applied ? station.reported_channels?.[serial] : undefined;
    const missingSerial = channels && !channels.includes('uart') && (local === 'serial_connected' || local === 'serial_adb');
    const activity = paused || unsupported ? ''
      : !applied ? '等待执行器应用' : boardStates[remote] || remote || (local ? localStates[local] : '');
    const tone = paused ? 'paused' : unsupported ? 'pending' : remote === 'offline' || remote === 'error' ? 'offline'
      : registered && applied ? 'active' : 'pending';
    return h('li', null,
      h(BoardIdentity, {board, serial, unknown, label:view.board?.label || view.board?.key}),
      h('div', {className:'tx-mapping'}, '槽位 ' + slot,
        channels && h('div', {className:'tx-channels'}, channels.map(item => channelNames[item]).join(' · ') || '暂无通道'),
        h(DesktopPolicy, {access:station.desktop_access?.[serial]}),
        missingSerial && h('div', {className:'tx-channel-warning'}, '平台未收到串口地址')),
      h('div', {className:'tx-states'}, h('span', {'data-state':tone}, text),
        station.revision && activity && h('small', null, activity)),
      station.revision && h('button', {type:'button', disabled:paused && (unknown || unsupported), 'aria-describedby':'tx-board-' + serial, onClick:() => {
        actions.setParticipation(view, station, slot, serial, paused);
      }}, paused ? '恢复接入' : '暂停接入'));
  }

  function AddBoard({view, station, board}: {view: View; station: StationStatus; board: Candidate}) {
    const suggested = station.next_slot || 0;
    const canAdd = station.personal_supported !== false && !!station.revision && Number.isInteger(suggested) && suggested > 0
      && !view.loading && !!station.available_boards;
    const expanded = canAdd && view.addSerial === board.serial;
    const value = station.custom_slot_supported ? view.addSlot ?? String(suggested) : String(suggested);
    const slot = Number(value);
    const valid = validSlot(value) && !station.slots[value] && !station.applied_slots?.[value];
    return h('li', {className:'tx-candidate'},
      h(BoardIdentity, {board, serial:board.serial}),
      h('div', {className:'tx-mapping'}, h(DesktopPolicy, {access:board.desktop_access})),
      h('div', {className:'tx-states'}, h('span', {'data-state':'available'}, '未接入')),
      h('button', {type:'button', disabled:!canAdd, 'aria-expanded':expanded, 'aria-describedby':'tx-board-' + board.serial,
        'aria-controls':expanded ? 'titanx-add-panel' : undefined,
        onClick:(event: ButtonClick) => {
          actions.updateDraft(view, {addSerial:expanded ? '' : board.serial, addSlot:undefined});
          if (!expanded) event.currentTarget.closest('li')?.scrollIntoView({block:'nearest'});
        }},
        expanded ? '取消添加' : '添加板卡'),
      expanded && h('div', {id:'titanx-add-panel'},
        h('form', {key:view.formId, id:'titanx-add-form', onSubmit:(event: FormSubmit) => {
          event.preventDefault();
          if (view.addSerial !== board.serial || !valid) return;
          actions.apply(view, station, {action:'add-board', node_id:station.node_id, serial:board.serial, slot,
            ...(station.custom_slot_supported && {custom_slot:true as const})},
            '配置已保存，正在核对平台上的板卡。');
        }},
        h('div', {className:'tx-heading'},
          h('div', {id:'titanx-add-preview'}, station.custom_slot_supported
            ? h(SlotInput, {serial:board.serial, value, change:addSlot => actions.updateDraft(view, {addSlot})})
            : '槽位 ' + slot),
          h('button', {className:'pri', type:'submit', id:'titanx-add-submit', disabled:!valid,
            'aria-describedby':'tx-board-' + board.serial + ' titanx-add-preview'}, '接入个人设备')),
        !valid && h('p', {role:'alert', className:'tx-channel-warning'}, '请选择 1–65535 中尚未分配的槽位。已暂停的板卡保留原槽位。'),
        h('p', {className:'log-note'}, '接入后可远程操作这块板，关闭网页后仍会持续上报新增串口输出。',
          '添加时会重新连接工位执行器。请在工位空闲时操作。'))));
  }

  function Maintenance({view, station}: {view:View; station:StationStatus}) {
    const connection = station.connection || {};
    return h('section', {className:'tx-section', id:'titanx-maintenance', hidden:view.tab !== 'connection'},
      h('div', {className:'tx-heading'}, h('h3', null, '连接设置'),
        station.has_lab
          ? h('small', {className:'tx-channel-warning'}, '旧版工位断开后会恢复其他接入配置。请先升级工位服务。')
          : h('button', {type:'button', id:'titanx-disconnect', disabled:view.loading || view.saving,
            onClick:() => actions.disconnect(view, station)}, '断开并清空个人接入')),
      station.personal_supported !== false && h('form', {key:view.formId, id:'titanx-connection', onSubmit:(event: FormSubmit) => actions.changeConnection(view, station, event)},
        h(PersonalConnection, {view, connection, node:station.node_id}),
        h('div', {className:'board-tests-actions'},
          h('button', {type:'submit', className:'pri'}, '保存连接配置'))));
  }

  function Readback({view, station}: {view: View; station: StationStatus}) {
    const slots = Object.entries(station.slots);
    const visible = view.board ? slots.filter(([, serial]) => serial === view.board?.serial) : slots;
    const choices = availableBoards(view, station);
    const unconfirmed = station.boards && visible.some(([, serial]) => !station.boards?.some(board => board.serial === serial));
    const enabled = slots.filter(([slot]) => !station.paused_slots?.includes(slot));
    const online = enabled.filter(([slot]) => station.reported_slots?.includes(slot));
    const scoped = view.board ? '当前板卡 · ' + (view.board.label || view.board.key || view.board.serial || '')
      + (visible.length ? '' : ' · 尚未接入')
      : h(Fragment, null, h('span', null, '已启用', ' ', enabled.length),
        enabled.length !== slots.length && h('span', null, '已暂停', ' ', slots.length - enabled.length),
        station.available_boards && h('span', null, '未接入', ' ', choices.length));
    const unsupported = station.personal_supported === false;
    const worker = station.worker_loopback_required ? 'inactive' : unsupported ? 'failed' : station.worker_state || '';
    const platform = unsupported ? '' : (station.platform_state || '').toLowerCase();
    const platformLabel = unsupported ? '待回查' : platform === 'online' && enabled.length > 1
      ? online.length + '/' + enabled.length + ' 在线'
      : platformStates[platform] || station.platform_state || '待回查';
    const local = visible.filter(([slot, serial]) => !station.paused_slots?.includes(slot) && !station.registered?.includes(serial))
      .map(([, serial]) => station.local_board_states?.[serial]);
    const checkCables = local.length > 0 && local.every(state => state === 'adb_unverified' || state === 'disconnected');
    const waiting = !station.platform_error && worker === 'active'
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
            h('div', null, h('dt', null, '接入方式'), h('dd', {id:'titanx-profile'}, '个人设备')),
            h('div', null, h('dt', null, '节点 ID'), h('dd', {id:'titanx-node-name', className:'mono', 'data-i18n-ignore':''}, station.node_id)),
            h('div', null, h('dt', null, '本机执行器'), h('dd', {id:'titanx-worker-state', 'data-state':worker},
              unsupported && !station.worker_loopback_required ? '需更新组件' : workerStates[worker] || '状态未知')),
            h('div', null, h('dt', null, 'TitanX 板卡'), h('dd', {id:'titanx-platform-state', 'data-state':platform},
              platformLabel))),
          waiting && h('p', {className:'log-note', id:'titanx-match-help'},
            checkCables
              ? '请检查串口接线或 USB 数据线，在 DeckLab 确认板卡身份后刷新。'
              : ['平台暂未返回匹配的板卡。请到 ', h(SiteLink, {address:station.connection?.api_url, path:'/personal', label:'个人设备空间'}),
                ' 核对上方节点 ID。若已绑定，请在「连接设置」填写原记录的节点令牌，并确认两种令牌属于同一账号。'])),
        h('section', {className:'tx-section tx-inventory'},
          h('div', {className:'tx-heading'}, h('h3', null, '板卡管理'), h('span', {id:'titanx-scope'}, scoped)),
          (visible.length > 0 || choices.length > 0) && h('div', {className:'tx-columns', 'aria-hidden':'true'},
            h('span', null, '板卡与本机连接'), h('span', null, '槽位与远程访问'),
            h('span', null, 'TitanX 状态'), h('span', null, '操作')),
          h('ul', {id:'titanx-registered', className:'tx-board-list'},
            visible.map(([slot, serial]) => h(Registration, {key:slot, view, station, slot, serial}))),
          choices.length > 0 && h('ul', {id:'titanx-available', className:'tx-board-list'},
            choices.map(board => h(AddBoard, {key:board.serial, view, station, board}))),
          (!visible.length && !choices.length || unconfirmed) && h('p', {id:'titanx-identity-help', className:'log-note'},
            '请在 DeckLab 确认硬件板号后刷新。仅凭串口名称无法接入或恢复板卡。'),
          choices.length > 0 && !station.next_slot && h('p', {className:'log-note'}, '暂无可用槽位，请刷新工位状态。'),
          h('p', {className:'log-note'}, '接入中的板卡会持续上报新增串口输出。要停止上报，请暂停接入。'),
          h(HostPlanNotice, null),
          h(DesktopHelp, null))),
      h(Maintenance, {view, station}));
  }

  function SetupDialog({view}: {view: View}) {
    const status = view.status;
    const component = status && 'component' in status ? status.component : null;
    const station = status && 'configured' in status ? status : null;
    const initial = station?.configured === false && station.personal_supported ? station : null;
    const valid = initial && assignments(initial.boards, view.picks);
    const invalidSlot = initial && view.picks.size > 0 && !valid;
    const unsupported = station && (station.configured ? station.personal_supported === false : !station.personal_supported);
    const unavailable = !unsupported ? '' : station.worker_loopback_required
      ? 'TitanX 需要本机回环连接。请在系统配置中检查网页登录的监听地址。'
      : station.configured ? '请先更新 TitanX 组件。当前只能暂停接入或断开个人节点。'
      : '接入个人设备前请先更新 TitanX 组件。';
    const warning = station?.worker_warning;
    return h(Fragment, null,
      h('header', {className:'board-tests-head'},
        h('h2', {id:'titanx-title'}, icon('plug-connected'), 'TitanX 工位接入'),
        h('button', {type:'button', id:'titanx-close', className:'icon-button', 'aria-label':'关闭', title:'关闭',
          onClick:() => { actions.close(view); }}, icon('close'))),
      h('div', {className:'board-tests-body'},
        initial ? h(InitializeForm, {view, status:initial}) : h('form', {id:'titanx-form', hidden:true}),
        station?.configured ? h(Readback, {view, station}) : h('section', {id:'titanx-readback', hidden:true})),
      h('footer', {className:'tx-feedback'},
        h('p', {role:'status', id:'titanx-message', className:'settings-status', 'data-error':String(!!(view.error || unsupported || warning || invalidSlot))},
          unsupported && h('span', null, unavailable),
          unsupported && warning && ' ', warning && h('span', null, warning),
          (unsupported || warning) && view.message && ' ', view.message,
          invalidSlot && '请为每块已选板卡填写不重复的槽位号，范围为 1–65535。',
          initial && !invalidSlot && !view.message && !warning &&
            h('span', null, '允许远程操作的板卡', ' ', view.picks.size, ' / ', initial.boards.length)),
        initial && !view.reload && h('button', {type:'submit', form:'titanx-form', className:'pri', id:'titanx-submit',
          disabled:!valid || view.loading || view.saving}, '接入个人设备'),
        h('button', {type:'button', id:'titanx-component-install', className:'pri',
          hidden:!component?.local_install || componentInstalling(component) || view.loading, disabled:view.installing,
          onClick:() => { if (component) actions.install(view, component); }}, '安装 TitanX 组件'),
        h('button', {type:'button', id:'titanx-reload', hidden:!view.reload,
          onClick:() => { actions.refresh(view); }}, '重新读取工位')));
  }

  return SetupDialog;
}
