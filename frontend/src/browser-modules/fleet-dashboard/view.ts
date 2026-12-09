import type {RefObject} from 'preact';
import {allocationTitle, allows, assignedResource, commandTitle, leaseMaintenanceAvailable, leaseOpen, maintenanceAvailable,
  operationOptions, receiptFollow, states, type Allocation, type Command, type DraftField,
  type NodeSummary, type Operation, type OperationDraft, type Resource} from './model';
import type {TerminalObservation} from './terminal-watch';

type Submit = (event: SubmitEvent & {currentTarget: HTMLFormElement}) => void;
interface Actions {
  submitLogin: Submit; submitRequest: Submit; submitLease: Submit; submitOperation: Submit;
  logout(): void;
  refresh(): void;
  openMaintenance(resource: Resource, purpose: 'web' | 'mcp', allocationId: string): void;
  release(): void;
  selectAllocation(id: string): void;
  selectCommand(id: string): void;
  selectOperation(operation: Operation): void;
  editDraft(name: DraftField, value: string): void;
  followReceipt(): void;
  toggleWatching(): void;
}
interface OperationProps {
  allocation?: Allocation;
  busy: string | null;
  operation: Operation;
  draft: OperationDraft;
  actions: Actions;
}
interface DashboardProps extends OperationProps {
  authenticated: boolean;
  authenticating: boolean;
  dashboardKey: number;
  status: {text: string; error: boolean};
  resources: Resource[];
  nodes: NodeSummary[];
  allocations: Allocation[];
  commands: Command[];
  allocationId: string;
  commandId: string;
  currentCommand?: Command;
  receiptText: string;
  canWatch: boolean;
  watch: TerminalObservation | null;
  watchOutput: RefObject<HTMLPreElement>;
}

const {h, Fragment} = window.preact;

function SelectableList<Item extends {id: string}>({items, selected, title, choose}: {
  items: Item[]; selected: string; title: (item: Item) => string; choose: (id: string) => void;
}) {
  if (!items.length) return h('li', null, '暂无记录');
  return items.map(item => h('li', {key: item.id},
    h('button', {type: 'button', 'aria-current': item.id === selected ? 'true' : undefined,
      onClick: () => choose(item.id)}, title(item))));
}

function maintenanceReason(resource: Resource) {
  if (resource.identity_status === 'possibly-duplicate') return '多个工位重复上报同一板号，请核对实板序列号。';
  if (resource.identity_status === 'previous-station') return '板卡已由其他工位上报，请在资源列表查看最新工位。';
  if (!resource.online) return '工位离线，暂时无法直连。';
  if (resource.identity_status === 'not-connected') return '工位未检测到板卡在线。';
  if (resource.paused) return '工位已暂停资源共享。';
  if (resource.maintenance === 'address-unavailable') return '工位未登记可用的 HTTPS 地址，请核对工位地址和证书。';
  if (resource.conflict || resource.maintenance === 'binding-unavailable') return '板卡接线或身份有变，请在工位核对。';
  return '此板卡未开放直连维护，可继续由中心转发操作。';
}

function MaintenanceActions({resource, openMaintenance, allocationId}: {
  resource: Resource; openMaintenance: Actions['openMaintenance']; allocationId: string;
}) {
  return h('div', {className: 'maintenance-actions'},
    h('button', {type:'button', onClick:() => openMaintenance(resource, 'web', allocationId)}, '打开工位 DeckLab'),
    h('button', {type:'button', onClick:() => openMaintenance(resource, 'mcp', allocationId)}, '获取工位 MCP 权限'));
}

function ResourceRows({items}: {items: Resource[]}) {
  if (!items.length) return h('tr', null, h('td', {colSpan: 4}, '当前项目没有在线的共享资源。'));
  return items.map(resource => {
    const duplicate = resource.identity_status === 'possibly-duplicate';
    const state = duplicate ? '疑似板号重复' : resource.conflict ? '身份冲突' : resource.paused ? '暂停接单'
      : resource.available ? '可申请' : '不可分配';
    return h('tr', {key: resource.node_id + '/' + resource.id},
      h('td', null, resource.model || resource.id, h('small', null, resource.serial || resource.id)),
      h('td', null, resource.node_name), h('td', null, resource.capabilities.filter(name =>
        name !== 'board-maintainer' && name !== 'board-lease-maintainer').join(' · ')),
      h('td', null, state, duplicate && h('small', null, '请核对两边的实板序列号，确认重复后修改板号。')));
  });
}

function NodeList({items}: {items: NodeSummary[]}) {
  if (!items.length) return h('li', null, '尚无已注册的节点。');
  return items.map(node => {
    const state = node.revoked ? '已撤销' : !node.online ? '离线' : node.paused ? '暂停接单' : '在线';
    return h('li', {key: node.id},
      [node.name, node.pool === 'rack' ? '机房' : '个人工位', state, node.version ? 'v' + node.version : '版本未上报'].join(' · '));
  });
}

function OperationField({label, name, kinds, required = false, placeholder, type = 'text', operation, value, editDraft}: {
  operation: Operation; value: string; editDraft: Actions['editDraft'];
  label: string; name: DraftField; kinds: readonly Operation[]; required?: boolean; placeholder?: string;
  type?: 'text' | 'number' | 'textarea' | 'channel';
}) {
  const disabled = !kinds.includes(operation);
  const field = {name, value, disabled, required, placeholder,
    onInput: (event: Event) => {
      const control = event.currentTarget as HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;
      editDraft(name, control.value);
    }};
  return h('label', {'data-for': kinds.join(' '), hidden: disabled}, label,
    type === 'textarea' ? h('textarea', {...field, rows: 3})
      : type === 'channel' ? h('select', field, h('option', {value: 'serial'}, '串口'),
        h('option', {value: 'ssh'}, 'ssh'), h('option', {value: 'adb'}, 'adb'))
        : h('input', {...field, type, min: type === 'number' ? 0 : undefined, step: type === 'number' ? 1 : undefined}));
}

function OperationForm({allocation, busy, operation, draft, actions}: OperationProps) {
  const field = (props: Omit<Parameters<typeof OperationField>[0], 'operation' | 'value' | 'editDraft'>) =>
    h(OperationField, {...props, operation, value:draft[props.name], editDraft:actions.editDraft});
  return h('form', {id: 'operation-form', method: 'post', hidden: !allocation || !['active', 'recovery'].includes(allocation.state),
    onSubmit: actions.submitOperation},
  h('h3', null, '设备操作'),
  h('label', null, '操作', h('select', {name: 'operation', value: operation, onChange: (event: Event) => {
    const value = (event.currentTarget as HTMLSelectElement).value;
    const option = operationOptions.find(([kind]) => kind === value);
    if (option && allows(allocation, option[0])) {
      actions.selectOperation(option[0]);
    }
  }}, operationOptions.map(([kind, label]) => h('option', {key: kind, value: kind,
    disabled: Boolean(allocation && !allows(allocation, kind))}, label)))),
  field({label: '任务类型', name: 'taskKind', kinds: ['task-start'], required: true, placeholder: '例如 board-test'}),
  field({label: '任务参数（JSON）', name: 'params', kinds: ['task-start'], type: 'textarea'}),
  field({label: '任务 ID', name: 'taskId', kinds: ['task-get', 'task-serial-log', 'flash-preview-selection', 'flash-confirm-selection'], required: true}),
  field({label: '任务返回的布局摘要', name: 'layoutDigest', kinds: ['flash-preview-selection', 'flash-confirm-selection'], required: true}),
  field({label: '分区选择（JSON 数组）', name: 'selections', kinds: ['flash-preview-selection'], type: 'textarea'}),
  field({label: '已核对写入范围的计划 ID', name: 'planId', kinds: ['flash-confirm-selection'], required: true}),
  field({label: '终端通道', name: 'channel', kinds: ['terminal-open'], type: 'channel'}),
  field({label: '会话 ID', name: 'sessionId', kinds: ['terminal-read', 'terminal-write', 'terminal-close']}),
  field({label: '输出偏移', name: 'offset', kinds: ['terminal-read'], type: 'number'}),
  field({label: '输入内容（原样发送）', name: 'text', kinds: ['terminal-write'], type: 'textarea'}),
  h('button', {type: 'submit', disabled: busy === 'operation'}, '提交操作'));
}

function durationField() {
  return h('input', {name: 'minutes', type: 'number', defaultValue: '45', step: 1, min: 1, max: 60, required: true});
}

function AllocationDetail({allocation: a, allocationId, resources, nodes, busy, commands, commandId, currentCommand,
    receiptText, canWatch, watch, watchOutput, operation, draft, actions}: DashboardProps) {
  const receipt = currentCommand?.result;
  const next = receiptFollow(currentCommand);
  const assigned = assignedResource(resources, a);
  const station = nodes.find(node => node.id === a?.node_id);
  const stationName = assigned?.node_name ?? station?.name;
  const direct = leaseMaintenanceAvailable(assigned);
  const follow = Boolean(!direct && next && allows(a, next.kind));
  const watchable = Boolean(canWatch && currentCommand?.status === 'ok' && receipt?.session_id
    && ['terminal-open', 'terminal-read'].includes(currentCommand.kind));
  const expires = a?.expires ?? 0;
  const summary = a ? [states[a.state] || a.state, a.serial || a.model || '任意板型', a.capabilities.join(' · '),
    expires ? '到期 ' + new Date(expires * 1000).toLocaleTimeString() : '', 'ID ' + a.id].filter(Boolean).join('　') : '请选择一条申请。';
  const pressed = Boolean(watch?.running);
  return h('section', {className: 'panel', 'aria-labelledby': 'detail-title'},
    h('h2', {id: 'detail-title'}, '申请详情'),
    h('p', {id: 'summary'}, summary),
    h('div', {id: 'allocation-actions', hidden: !a || !['active', 'claiming', 'queued', 'recovery'].includes(a.state)},
      h('form', {method: 'post', id: 'lease-form', hidden: a?.state !== 'active', onSubmit: actions.submitLease},
        h('label', null, '续租时长（分钟）', durationField()),
        h('button', {type: 'submit', disabled: busy === 'lease'}, '续租')),
      h('button', {id: 'release', type: 'button', disabled: Boolean(busy), onClick: actions.release},
        a?.state === 'queued' ? '取消申请' : '释放资源')),
    stationName && h('section', {id: 'allocated-station', 'aria-labelledby': 'allocated-station-title'},
      h('h3', {id: 'allocated-station-title'}, '所属工位 · ' + stationName),
      assigned && direct
        ? h(MaintenanceActions, {resource: assigned, allocationId, openMaintenance: actions.openMaintenance})
        : assigned ? h('p', null, maintenanceAvailable(assigned)
          ? '此工位版本暂不支持使用中心租约直连，可继续由中心转发操作。' : maintenanceReason(assigned))
          : a?.state === 'active' && leaseOpen(a) &&
            h('p', null, station?.online ? '工位当前未上报这块板卡，租约仍有效。' : '工位离线，租约仍有效。')),
    !direct && h(OperationForm, {key: allocationId, allocation:a, busy, operation, draft, actions}),
    h('section', {id: 'history', hidden: !a}, h('h3', null, '操作记录'),
      h('ul', {id: 'commands'}, h(SelectableList<Command>, {items: commands, selected: commandId, title: commandTitle, choose: actions.selectCommand}))),
    h('pre', {id: 'receipt', hidden: !currentCommand, 'aria-label': '操作回执'}, receiptText),
    h('button', {id: 'follow', type: 'button', hidden: !follow, disabled: busy === 'follow', onClick: actions.followReceipt},
      next?.label),
    !direct && h('button', {id: 'watch-terminal', type: 'button', 'aria-pressed': pressed ? 'true' : 'false',
      'aria-controls': 'watch-output', hidden: !watchable, onClick: actions.toggleWatching}, pressed ? '停止旁观' : '持续旁观'),
    !direct && h('pre', {id: 'watch-output', 'aria-label': '持续旁观的终端输出', ref: watchOutput, hidden: !watch}, watch?.text ?? ''));
}

function Dashboard(props: DashboardProps) {
  const {authenticated, resources, nodes, allocations, allocationId, busy, actions} = props;
  const onlineResources = resources.filter(item =>
    item.online && item.identity_status !== 'previous-station' && item.identity_status !== 'not-connected');
  const models = new Set(onlineResources.map(item => item.model).filter(Boolean));
  return h('div', {id: 'dashboard', hidden: !authenticated},
    h('div', {className: 'section-title'}, h('h1', null, '共享资源'),
      h('button', {id: 'refresh', type: 'button', onClick: actions.refresh}, '刷新')),
    h('section', {className: 'panel table-wrap', 'aria-label': '共享资源'},
      h('table', null, h('thead', null, h('tr', null, ['设备', '所属节点', '能力', '状态'].map(label => h('th', {key: label}, label)))),
        h('tbody', {id: 'resources'}, h(ResourceRows, {items: onlineResources})))),
    h('details', {className: 'panel', id: 'node-panel'}, h('summary', null, '项目节点'),
      h('ul', {id: 'nodes'}, h(NodeList, {items: nodes}))),
    h('section', {className: 'panel', 'aria-labelledby': 'request-title'},
      h('h2', {id: 'request-title'}, '申请资源'),
      h('form', {method: 'post', id: 'request-form', onSubmit: actions.submitRequest},
        h('label', null, '板型', h('input', {name: 'model', list: 'models', placeholder: '不限'})),
        h('datalist', {id: 'models'}, Array.from(models, model => h('option', {key: model, value: model}))),
        h('label', null, '所需能力', h('input', {name: 'caps', placeholder: '例如 adb, serial'})),
        h('label', null, '使用时长（分钟）', durationField()),
        h('button', {type: 'submit', disabled: busy === 'request'}, '提交申请'))),
    h('div', {className: 'section-title'}, h('h2', null, '项目申请')),
    h('div', {className: 'split'},
      h('section', {className: 'panel', 'aria-label': '选择申请'},
        h('ul', {id: 'requests'}, h(SelectableList<Allocation>, {
          items: allocations, selected: allocationId, title: allocationTitle, choose: actions.selectAllocation,
        }))),
      h(AllocationDetail, props)),
    h('footer', null, 'MCP 接入地址 ', h('code', {id: 'mcp'}, location.origin + '/mcp')));
}

export function FleetDashboard(props: DashboardProps) {
  const {authenticated, authenticating, status, dashboardKey, actions} = props;
  return h(Fragment, null,
    h('header', {className: 'top'}, h('span', {className: 'wordmark'}, 'DeckLab'), h('span', null, '资源调度'),
      h('button', {id: 'logout', type: 'button', hidden: !authenticated, onClick: actions.logout}, '退出项目')),
    h('main', null,
      h('section', {id: 'login', 'aria-labelledby': 'login-title', hidden: authenticated},
        h('h1', {id: 'login-title'}, '连接项目'),
        h('form', {method: 'post', id: 'auth-form', onSubmit: actions.submitLogin},
          h('label', null, '项目令牌', h('input', {type: 'password', name: 'token', autocomplete: 'off', required: true})),
          h('button', {type: 'submit', disabled: authenticating}, '连接'))),
      h('p', {id: 'status', role: 'status', 'aria-live': 'polite', className: status.error ? 'error' : undefined}, status.text),
      h(Dashboard, {...props, key: dashboardKey})));
}
