import {firewallNotice} from '../windows-firewall';
import {number, savedLocal, networkFallback, localSlotAvailable, canIdentifyLocal, canSaveLocal, wiringOptions, wiringLabel, fixedPort,
  controlSlot, replacementGroup,
  initialAllowAgent, confirmingHandoff, wiringMode, localSlotKey,
  type Slot, type Inventory, type WiringGuide, type WiringState, type WiringActions} from './model';
import {nextDiagram, SlotGuide, WiringDiagram} from './wiring-diagram';
import {layerNames} from './station-layout';
import {RackAssembly, StationPlanner} from './station-planner';
import {FirstBoard} from './first-board';
import {WiringDiagnosisPanel} from './diagnosis';
import {BatchPanel, type BatchController} from './batch';

const {h, Fragment} = window.preact;
type SelectChange = import('preact').TargetedEvent<HTMLSelectElement>;

function slotCaption(row: Slot, inventory: Inventory): string {
  if (row.suspended) return inventory.handoff?.key === row.key ? '此串口已换板，待确认' : '换板待确认';
  if (!row.present) return '仅有已存记录';
  const labels: Record<string, string> = {reset:'复位', 'enter-download':'下载模式', 'power-on':'上电', 'power-off':'断电'};
  const actions = Object.keys(row.entities).map(action => labels[action]).filter(Boolean);
  if (row.timed_power) actions.push('电源按键');
  return actions.join('、');
}

function SlotSource({state, actions}: {state: WiringState; actions: WiringActions}) {
  const origins = state.inventory?.connections || [];
  const controller = state.controllers.find(item => item.id === state.controller);
  return h('fieldset', {className:'wiring-source', disabled:!state.inventory},
    h('label', {className:'ft-field'}, 'Home Assistant 地址',
      h('input', {type:'url', placeholder:'https://ha.example.com', list:'wiring-origins', value:state.origin,
        onChange:event => actions.origin(event.currentTarget.value)})),
    h('datalist', {id:'wiring-origins'}, origins.map(value => h('option', {key:value, value}, value))),
    h('label', {className:'ft-field'}, '板卡控制器',
      h('select', {value:state.controller, disabled:!state.controllers.length,
        onChange:(event: SelectChange) => actions.controller(event.currentTarget.value)},
        h('option', {value:''}, state.controllers.length ? '请选择控制器' : '检测后选择控制器'),
        state.controllers.map(item => h('option', {key:item.id, value:item.id, 'data-i18n-ignore':''},
          [item.area, item.name || item.id].filter(Boolean).join(' · '))))),
    h('label', {className:'ft-field'}, controller ? '此控制器的访问令牌' : '用于检测的访问令牌',
      h('input', {type:'password', autocomplete:'new-password', value:state.token,
        placeholder:controller?.credential_saved ? '已保存，留空沿用' : '填写此控制器所属账号的令牌',
        onInput:event => actions.token(event.currentTarget.value)})),
    h('button', {type:'button', onClick:() => actions.scan('discover')}, controller ? '读取槽位' : '检测控制器'),
    h('button', {type:'button', disabled:!state.controller || !!state.token || !origins.includes(state.origin),
      onClick:() => actions.scan('saved')}, '查看已存接线'),
    !controller && state.controllers.length ? h('small', {className:'wiring-source-help'},
      '请选择要绑定的控制器。Home Assistant 单独校验每次控制操作的权限。') : null);
}

function SerialSource({state, actions, unrecognized}: {
  state: WiringState; actions: WiringActions; unrecognized: boolean;
}) {
  const inventory = state.inventory;
  const controllers = inventory?.serial_controllers;
  if (state.controlOnly && inventory && (inventory.serial_slot_control !== true || !controllers?.length)) {
    return h('p', {className:'log-note'}, '未检测到可按槽位操作的 USB 串口控制器。');
  }
  if (!inventory || !controllers) return null;
  if (state.guide && !controllers.length && !inventory.serial_bindings?.length) {
    return h('p', {className:'log-note'}, '未检测到可绑定的 USB 串口控制器。');
  }
  const draft = state.local;
  const binding = savedLocal(inventory, draft.serial);
  const controller = controllers.find(item => item.key === draft.controller);
  const fallback = networkFallback(inventory, draft);
  const fallbackController = fallback && inventory.controllers?.find(
    item => item.origin === fallback.origin && item.id === fallback.key.split('/')[0]);
  const recognizing = unrecognized && !state.serial;
  const target = controlSlot(inventory, draft);
  const blocked = state.degraded || state.busy || !!state.changes.size || !!state.resetReceipt?.unknown;
  const changed = binding?.controller_current === false && controller?.key === binding.controller_key;
  const group = changed && !state.controlOnly && !state.guide && !recognizing && !inventory.handoff
    && replacementGroup(inventory, draft);
  const validNumber = /^[1-9][0-9]{0,3}$/.test(draft.controllerNumber);
  const slotKey = localSlotKey(draft.controller, draft.slot);
  const diagnosis = slotKey ? state.diagnoses?.get(slotKey) : undefined;
  const pairing = slotKey ? state.pairings?.get(slotKey) : undefined;
  const localPairing = state.localPairing?.provider === 'esphome-board' && !!draft.controller
    && state.localPairing.controller === draft.controller && state.localPairing.slot === draft.slot
    ? state.localPairing : undefined;
  const paired = pairing || localPairing;
  return h('section', {className:'wiring-local', 'aria-labelledby':state.controlOnly ? 'wiring-title' : 'wiring-local-title'},
    !state.controlOnly && h('h3', {id:'wiring-local-title'}, 'USB 串口接线'),
    changed && !state.controlOnly && h('div', {className:'wiring-replacement'},
      h('strong', null, '原接线与当前控制器不匹配'),
      group ? h(Fragment, null,
        h('p', null, '请核对以下控制线是否按原顺序接到了新控制器。'),
        h('b', {'data-i18n-ignore':''}, group.controller.label, ' · ', group.controller.port),
        h('ul', {'data-i18n-ignore':''}, group.labels.map(label => h('li', {key:label}, label))),
        h('p', null, '沿用原槽位会保留各板的 AI 权限和网络备用接线。'),
        h('button', {id:'wiring-replace-controller', type:'button', className:'pri',
          disabled:blocked, onClick:actions.replaceController}, '在新控制器上沿用以上接线'))
      : h('p', null, '请核对新控制器和槽位，确认无误后保存本板接线。')),
    h(Fragment, null,
        h('fieldset', {className:'wiring-source'},
          h('label', {className:'ft-field'}, '串口控制器',
            h('select', {id:'wiring-local-controller', value:draft.controller,
              disabled:!controllers.length,
              onChange:(event: SelectChange) => actions.local({controller:event.currentTarget.value, slot:null,
                controllerNumber:controllers.find(item => item.key === event.currentTarget.value)?.number?.toString() || ''})},
            h('option', {value:''}, '请选择控制器'),
            draft.controller && !controller ? h('option', {value:draft.controller, disabled:true}, '已绑定的控制器未连接') : null,
            controllers.map(item => h('option', {key:item.key, value:item.key, 'data-i18n-ignore':''},
              [item.label || item.key, item.port].filter(Boolean).join(' · '))))),
          controller && !state.controlOnly ? h(Fragment, null,
            h('label', {className:'ft-field'}, '控制板本地编号',
              h('input', {id:'wiring-controller-number', type:'number', min:1, max:9999, step:1,
                value:draft.controllerNumber, onInput:event => actions.local({controllerNumber:event.currentTarget.value})})),
            h('button', {type:'button', disabled:state.degraded || !validNumber || Number(draft.controllerNumber) === controller.number
              || state.busy || !!state.changes.size, onClick:actions.saveNumber}, '保存编号'),
            h('span', {className:'log-note'}, '首次识别时自动编号，换 USB 口后沿用原编号。')) : null),
        h('fieldset', {className:'wiring-source'},
          !state.controlOnly && !state.serial && !recognizing ? h('label', {className:'ft-field'}, '开发板',
            h('select', {id:'wiring-local-board', value:draft.serial,
              onChange:(event: SelectChange) => actions.local({serial:event.currentTarget.value})},
            h('option', {value:''}, inventory.serial_slot_control === true ? '仅操作槽位，无需选择开发板' : '请选择开发板'),
            wiringOptions(inventory).filter(board => board.uart || board.flash_usb || savedLocal(inventory, board.serial))
              .map(board => h('option', {key:board.serial, value:board.serial, 'data-i18n-ignore':''},
                fixedPort(board.serial) ? wiringLabel(inventory, board.serial) : [board.label, board.serial, board.uart].filter(Boolean).join(' · '))))) : null,
          h('label', {className:'ft-field'}, '槽位',
            h('select', {id:'wiring-local-slot', value:draft.slot === null ? '' : String(draft.slot), disabled:!controller,
              'aria-describedby':state.guide ? 'wiring-slot-guide' : undefined,
              onChange:(event: SelectChange) => {
                const value = event.currentTarget.value;
                actions.local({slot:value === '' ? null : Number(value)});
              }},
            h('option', {value:''}, '请选择槽位'),
            !controller && draft.slot !== null ? h('option', {value:String(draft.slot)}, '槽位 ' + draft.slot) : null,
            (controller?.slots || []).map(slot => {
              const button = controlSlot(inventory, draft, slot);
              const owner = button?.serial && wiringLabel(inventory, button.serial);
              return h('option', {key:slot, value:String(slot), disabled:!button && (state.controlOnly || !localSlotAvailable(inventory, draft, slot))},
                '槽位 ' + slot, owner ? ' · ' + owner : button ? ' · ' + '未绑定' : '');
            })))),
        !controllers.length ? h('p', {className:'log-note'}, '未检测到可绑定的 USB 串口控制器。') : null,
        paired ? h('p', {className:'wiring-pairing'},
          '板号待定。USB 和串口已配对，串口登录识别后会补上板号。') : null,
        diagnosis ? h(WiringDiagnosisPanel, {record:diagnosis, details:actions.details}) : null,
        !state.controlOnly && controller?.power_slots.includes(0) && (draft.slot === null || draft.slot === 0) ? h('p', {className:'log-note'},
          '槽位 0 电源键按 1 秒唤醒、3 秒开机、8 秒关机。') : null,
        !recognizing ? (draft.serial || inventory.serial_slot_control !== true) && h('div', {className:'wiring-local-options'},
          h('label', null, h('input', {type:'checkbox', id:'wiring-local-allow-agent',
            checked:draft.allowAgent, disabled:!draft.serial || !controller,
            onChange:event => actions.local({allowAgent:event.currentTarget.checked})}), ' 允许 AI'),
          fallback && controller ? h('p', {id:'wiring-local-fallback', className:'log-note'},
            h('span', null, '串口不可用时，使用此板已保存的 Home Assistant 接线。'),
            h('small', {className:'log-note', 'data-i18n-ignore':''},
              [fallbackController?.area, fallbackController?.name || fallback.key, fallback.origin].filter(Boolean).join(' · '))) : null)
          : !target && h('p', {className:'log-note'}, inventory.serial_slot_control === true
              ? '请选择实际接线的槽位。已绑定的槽位也可以直接复位或进入下载模式。'
              : '选择接线槽位，DeckLab 会让板卡进入下载模式，核对刷机 USB 与原串口后读取板号。'),
        (target || state.controlOnly) && h('div', {className:'wiring-slot-control'},
          h('p', {className:'log-note'}, '按物理槽位操作，不改接线、不写盘。复位后可从串口查看启动情况。'),
          h('div', {className:'ft-actions'},
            h('button', {type:'button', id:'wiring-slot-reset', disabled:blocked || !target?.ready,
              onClick:() => actions.controlLocal('reset')}, '复位板子'),
            h('button', {type:'button', id:'wiring-slot-download', disabled:blocked || !target?.ready,
              onClick:() => actions.controlLocal('enter-download')}, '进入下载模式'))),
        target && recognizing && h('p', {className:'log-note'}, target.online
          ? '原板卡在线。若要重新识别，请先核对原板卡和串口。'
          : '需要识别板号时，直接选择「进入下载模式并识别」，无需先进入下载模式。'),
        !state.controlOnly && h('div', {className:'ft-actions'},
          state.changes.size ? h('small', {className:'log-note'}, '请先保存或撤销网络接线变更。') : null,
          binding ? h('button', {type:'button', disabled:blocked,
            onClick:actions.removeLocal}, '移除串口接线') : null,
          recognizing
            ? h('button', {type:'button', className:'pri', disabled:blocked || !canIdentifyLocal(inventory, draft),
                onClick:actions.identifyLocal}, paired ? '重新识别' : '进入下载模式并识别')
            : paired || !draft.serial && inventory.serial_slot_control === true ? null
            : h('button', {type:'button', className:group ? '' : 'pri', disabled:blocked || !canSaveLocal(inventory, draft),
                onClick:actions.saveLocal}, changed ? '仅保存本板接线' : '保存串口接线'))));
}

function SlotRow({row, inventory, state, actions, unrecognized}: {
  row: Slot; inventory: Inventory; state: WiringState; actions: WiringActions; unrecognized: boolean;
}) {
  const delta = state.changes.get(row.key);
  const selected = delta ? delta.serial : row.serial;
  const allowed = delta ? delta.allow_agent : row.allow_agent;
  const current = !!state.serial && selected === state.serial;
  const identifying = unrecognized && !state.serial;
  const diagnosis = state.diagnoses?.get(row.key);
  const pairing = state.pairings?.get(row.key);
  const title = '槽位 ' + number(row);
  let action = null;
  if (pairing) {
    // A pair-only record has no board serial, so this row offers no save;
    // serial login fills the board number later. A wrong pairing or a
    // re-enumerated target must stay repairable, so identification stays.
    action = identifying && !row.occupied_online && row.present && row.entities['enter-download']
      ? h('button', {type:'button', disabled:state.degraded || state.busy, onClick:() => actions.identify(row)}, '重新识别')
      : null;
  } else if (identifying && !row.occupied_online && row.present && row.entities['enter-download']) {
    action = h('button', {type:'button', disabled:state.degraded || state.busy, onClick:() => actions.identify(row)}, '进入下载模式并识别');
  } else if (!identifying && state.serial) {
    if (current && !delta && !row.suspended) {
      action = h('button', {type:'button', className:'wiring-remove', disabled:state.degraded, onClick:() => actions.pending(row, '', false)}, '移除接线');
    } else if (delta) {
      action = h('button', {type:'button', onClick:actions.undo}, '撤销变更');
    } else {
      action = h('button', {type:'button', disabled:state.degraded || !row.present || !!row.occupied_online, onClick:() => actions.bind(row)},
        row.suspended ? '选为换板接线' : row.serial ? '改绑到此槽' : '绑定到空槽');
    }
  } else if (!identifying && (row.suspended || row.legacy)) {
    action = h('button', {type:'button', disabled:state.degraded, onClick:() => actions.pending(row, selected, allowed)},
      row.suspended ? '确认当前板' : '接管旧接线');
  } else if (!unrecognized && !state.serial && !delta && row.serial && !fixedPort(row.serial) && row.present && row.entities['enter-download']) {
    // A saved slot of the station wiring: reset it and check its bound board.
    action = h('button', {type:'button', disabled:state.degraded || state.busy || state.changes.size > 0, onClick:() => actions.verify(row)},
      '复位核对');
  }

  const choices = wiringOptions(inventory).map(board => ({serial:board.serial,
    label:fixedPort(board.serial) ? wiringLabel(inventory, board.serial)
      : [board.label, board.serial, board.uart, board.flash_usb && 'USB ' + board.flash_usb].filter(Boolean).join(' · ')}))
    .filter(board => (!state.query || board.serial === selected || board.label.toLowerCase().includes(state.query))
      && (row.present || board.serial === row.serial));
  if (selected && !choices.some(board => board.serial === selected)) choices.push({serial:selected, label:wiringLabel(inventory, selected)});
  return h(Fragment, null,
    h('div', {className:'wiring-row', 'data-current':current ? '' : undefined},
    h('div', null,
      h('strong', null, title),
      h('small', null, slotCaption(row, inventory)),
      current && !delta && !row.suspended ? h('small', null, fixedPort(selected) ? '接口模式' : '当前板卡') : null,
      pairing ? h('small', {className:'wiring-pairing'}, '板号待定') : null,
      identifying && row.occupied_online ? h('small', null, '原板卡在线，换板请先在原设备页操作') : null),
    h('select', {'aria-label':title + ' 的板卡', value:selected, disabled:state.degraded || identifying || !!state.serial,
      onChange:(event: SelectChange) => {
        const serial = event.currentTarget.value;
        actions.pending(row, serial, initialAllowAgent(serial, row));
      }},
    h('option', {value:''}, '未绑定板卡'),
    choices.map(board => h('option', {key:board.serial, value:board.serial, 'data-i18n-ignore':''}, board.label))),
    h('label', null,
      h('input', {type:'checkbox', checked:allowed,
        disabled:state.degraded || identifying || !selected || (!!state.serial && !current) || (!row.present && !!row.suspended),
        onChange:event => actions.pending(row, selected, event.currentTarget.checked)}), ' 允许 AI'),
    action),
    diagnosis ? h(WiringDiagnosisPanel, {record:diagnosis, details:actions.details}) : null);
}

function SlotInventory({state, actions, unrecognized}: {
  state: WiringState; actions: WiringActions; unrecognized: boolean;
}) {
  const {groups, inventory, handoff} = state;
  if (!groups || !inventory) return null;
  if (!groups.length) return state.controller ? h('p', null, '未发现板控槽位') : null;
  const rows = groups.find(group => group.id === state.controller)?.rows || [];
  const showHandoff = handoff && confirmingHandoff(state) && rows.includes(handoff);
  return h(Fragment, null,
    state.serial || unrecognized ? null : h('label', {className:'ft-field'}, '查找板卡',
      h('input', {type:'search', placeholder:'标签、序列号、串口或刷机 USB',
        onInput:event => actions.filter(event.currentTarget.value)})),
    h('div', null,
      showHandoff ? h('p', {className:'wiring-handoff'}, '已选槽位 ' + number(handoff) + '。请核对新板接在同一控制槽位。',
        h('small', {'data-i18n-ignore':''}, handoff.serial + ' → ' + state.serial)) : null,
      rows.map(row => h(SlotRow, {key:row.key, row, inventory, state, actions, unrecognized}))));
}

function SavedWiring({state, actions}: {state: WiringState; actions: WiringActions}) {
  const inventory = state.inventory;
  if (!inventory) return null;
  const bySerial = new Map(wiringOptions(inventory).map(board => [board.serial, board]));
  const serials = new Set([...(inventory.serial_bindings || []).map(row => row.serial),
    ...inventory.bindings.map(row => row.serial)]);
  serials.delete('');
  return h('section', {className:'wiring-overview', 'aria-labelledby':'wiring-overview-title'},
    h('h3', {id:'wiring-overview-title'}, '已保存接线'),
    !serials.size ? h('p', null, '此工位还没有保存接线。') : h('ul', null, [...serials].map(serial => {
      const board = bySerial.get(serial);
      const local = savedLocal(inventory, serial);
      const controller = local && inventory.serial_controllers?.find(item => item.key === local.controller_key);
      const networks = inventory.bindings.filter(item => item.serial === serial);
      return h('li', {key:serial},
        h('div', {className:'wiring-overview-board', 'data-i18n-ignore':''},
          h('strong', null, board?.label || wiringLabel(inventory, serial)),
          h('small', null, [fixedPort(serial) ? (window.DeckLabI18n?.translate('接口模式') ?? '接口模式') : board?.label && board.label !== serial ? serial : '', board?.uart, board?.flash_usb].filter(Boolean).join(' · '))),
        h('div', {className:'wiring-overview-links'},
          local ? h('div', {className:'wiring-overview-link'},
            h('span', null, 'USB 串口', ' · ', controller && local.controller_current === false
              ? h('strong', null, '控制器不匹配，待重新绑定')
              : h('span', {'data-i18n-ignore':''}, controller?.label || local.controller_key),
              ' · ', '槽位 ' + local.slot, controller?.port && ' · ' + controller.port,
              !controller && ' · ' + '控制器未连接', local.allow_agent && ' · ' + '允许 AI'),
            h('button', {type:'button', disabled:state.busy || !!state.changes.size,
              onClick:() => actions.editSerial(serial)}, '编辑串口接线')) : null,
          networks.map(link => {
            const [id, slot] = link.key.split('/');
            const network = inventory.controllers.find(item => item.origin === link.origin && item.id === id);
            return h('div', {key:link.origin + '/' + link.key, className:'wiring-overview-link'},
              h('span', null, local && !link.suspended_on ? 'Home Assistant 兜底' : 'Home Assistant', ' · ',
                h('span', {'data-i18n-ignore':''}, network?.name || id), ' · ', '槽位 ' + slot,
                link.suspended_on && ' · ' + '换板待确认', link.allow_agent && ' · ' + '允许 AI'),
              h('button', {type:'button', disabled:state.busy || !!state.changes.size,
                onClick:() => actions.editNetwork(link)}, '编辑网络接线'));
          })));
    })));
}

function WorkstationAccess({guide, actions}: {guide: WiringGuide; actions: WiringActions}) {
  const heading = guide.first ? 'wiring-access-title' : 'wiring-guide-step-title';
  const canRegister = guide.selfEnrollment && !guide.enrolled;
  const standalone = guide.accessChecked && !guide.accessFailed && !guide.enrolled && !canRegister;
  if (standalone && !guide.httpsOrigin && !guide.httpsBindPending && guide.httpsUnavailable !== 'failed' && !guide.certificateAttention) {
    return h('section', {className:'wiring-guide first-local', 'aria-labelledby':heading},
      h('h2', {id:heading, tabIndex:-1}, '远程访问（可选）'),
      h('p', null, '本机可以直接使用。需要从其他电脑访问时，在系统配置中设置 HTTPS 或登记资源中心。'),
      firewallNotice(guide.firewallPort));
  }
  const registration = guide.enrolled ? '已登记' : guide.enrolling ? '登记中' : guide.accessChecked ? '未登记' : '待检查';
  const unreachable = !!guide.httpsOrigin && !!guide.secureTries && !guide.secure && !guide.leaving;
  const certificate = guide.httpsBindPending ? '等待监听'
    : guide.httpsUnavailable === 'failed' ? '启动失败' : guide.httpsUnavailable === 'disabled' ? '已关闭'
    : unreachable ? guide.httpsStandalone ? '待验证' : '已签发' : guide.httpsOrigin ? '可用' : !guide.enrolled ? '等待登记'
    : guide.httpsLocalOnly ? '仅限本机' : guide.certificateAttention ? '待处理' : '申请中';
  const attention = guide.httpsBindPending || guide.httpsUnavailable === 'failed' || unreachable || !guide.httpsOrigin && (guide.enrollmentError || guide.accessFailed || (guide.enrolled && guide.certificateAttention));
  return h('section', {className:'wiring-guide onboarding-access', 'aria-labelledby':heading},
    h('div', {className:'onboarding-access-main'},
      h('h2', {id:heading, tabIndex:-1}, '中心登记与 HTTPS'),
      canRegister && h('p', {className:'first-optional'}, '需要从其他电脑打开工位时再登记，也可以稍后从系统配置继续。'),
      canRegister ? h('form', {className:'onboarding-registration',
        onSubmit:(event: Event) => { event.preventDefault(); actions.guideEnroll(); }},
        h('label', {className:'ft-field'}, '工位名称',
          h('input', {value:guide.stationName ?? '', required:true, maxLength:63, disabled:guide.enrolling,
            'aria-describedby':'onboarding-name-help', autocapitalize:'none', spellcheck:false,
            pattern:'[A-Za-z0-9](?:[A-Za-z0-9\\-]{0,61}[A-Za-z0-9])?',
            placeholder:'例如 zhangsan',
            onInput:(event: import('preact').TargetedEvent<HTMLInputElement>) =>
              actions.guideStationName(event.currentTarget.value)})),
        h('p', {id:'onboarding-name-help'}, '建议使用姓名拼音。重名时可加工位编号。'),
        h('button', {type:'submit', className:'pri', disabled:guide.enrolling},
          guide.enrolling ? '正在登记工位…' : '登记并申请证书')) : null,
      guide.registeredName && guide.renameDraft === undefined ? h('p', {className:'onboarding-station-name'},
        h('span', {'data-i18n-ignore':''}, guide.registeredName),
        guide.selfEnrolled ? h('button', {type:'button', className:'onboarding-rename',
          onClick:() => actions.guideRenameDraft(guide.registeredName ?? '')}, '修改名称') : null) : null,
      guide.registeredName && guide.renameDraft !== undefined ? h('form', {className:'onboarding-registration',
        onSubmit:(event: Event) => { event.preventDefault(); actions.guideRename(); }},
        h('label', {className:'ft-field'}, '新的工位名称',
          h('input', {value:guide.renameDraft, required:true, maxLength:63, disabled:guide.renaming,
            autocapitalize:'none', spellcheck:false, pattern:'[A-Za-z0-9](?:[A-Za-z0-9\\-]{0,61}[A-Za-z0-9])?',
            onInput:(event: import('preact').TargetedEvent<HTMLInputElement>) =>
              actions.guideRenameDraft(event.currentTarget.value)})),
        h('p', null, '中心按新名称分配域名并换发证书。旧域名停止解析。'),
        guide.renameError ? h('p', {role:'alert'}, guide.renameError) : null,
        h('div', {className:'onboarding-rename-actions'},
          h('button', {type:'submit', className:'pri', disabled:guide.renaming}, guide.renaming ? '正在修改…' : '保存名称'),
          h('button', {type:'button', disabled:guide.renaming, onClick:() => actions.guideRenameDraft(null)}, '取消'))) : null,
      guide.httpsOrigin && !guide.secure && (guide.httpsHandoff || guide.firstSetup)
        ? h('button', {className:'onboarding-https-link', type:'button', disabled:guide.leaving || !guide.httpsReady && !unreachable, onClick:actions.guideRetryHTTPS},
          h('strong', null, guide.httpsReady ? '切换到工位 HTTPS' : unreachable ? '重新检查 HTTPS' : '工位 HTTPS'), h('span', {'data-i18n-ignore':''}, guide.httpsOrigin))
        : guide.httpsOrigin && !guide.secure ? h('a', {className:'onboarding-https-link', href:guide.httpsOrigin, target:'_blank', rel:'noopener noreferrer'},
        h('strong', null, '打开工位 HTTPS'), h('span', {'data-i18n-ignore':''}, guide.httpsOrigin)) : null),
    h('div', {className:'onboarding-access-state'},
      h('dl', null,
        !standalone && h('div', null, h('dt', null, '中心登记'), h('dd', {'data-ready':!!guide.enrolled}, registration)),
        h('div', null, h('dt', null, guide.httpsBindPending || guide.httpsLocalOnly && guide.enrolled ? 'HTTPS 访问' : 'HTTPS 证书'),
          h('dd', {'data-ready':!!guide.httpsOrigin && !unreachable}, certificate))),
      guide.httpsLocalOnly && guide.enrolled && !guide.httpsBindPending ? h('p', null, guide.httpsHandoff
        ? 'HTTPS 仅限本机访问。若需局域网访问，请在系统配置中检查监听地址。'
        : 'HTTPS 仅限本机访问。若刚设置管理员密码，请重启 DeckLab 后再打开工位域名。') : null,
      guide.accessStatus ? h('p', {role:'status', 'data-attention':!!attention}, guide.accessStatus) : null,
      firewallNotice(guide.firewallPort)));
}

const guideSteps = [
  ['access', '工位访问'], ['overview', '工位全景'], ['rack', '打印装架'], ['connect', '放板接线'], ['identify', '识别与绑定'],
] as const;

function IdentifyPorts({state, actions}: {state: WiringState; actions: WiringActions}) {
  if (!actions.guideIdentify) return null;
  return h('div', {className:'wiring-port-choice'},
    h('p', {className:'log-note'}, state.guide?.multiple
      ? '可一次勾选多个开发板串口。识别会尝试登录，不会复位。控制槽位仍需逐板核对。'
      : '选择当前板的串口。识别会尝试登录，不会复位。'),
    h('button', {type:'button', className:'pri', disabled:state.degraded || state.busy || !!state.guide?.verified || !!state.guide?.paired ||
      !!state.changes.size || state.local.slot !== null, onClick:actions.guideIdentify},
    state.guide?.multiple ? '批量选择串口' : '选择串口识别'));
}

function ConsoleDetection({state, actions}: {state: WiringState; actions: WiringActions}) {
  const {inventory} = state;
  const consoles = [...(inventory?.pending_uarts ?? []).map(item => ({key:item.key, name:'', port:item.port})),
    ...(inventory?.boards ?? []).flatMap(board => board.uart
      ? [{key:board.serial, name:board.label || board.serial, port:board.uart}] : [])];
  return h('div', {className:'onboarding-board-detection'},
    h(IdentifyPorts, {state, actions}),
    h('h3', null, '检查日志串口'),
    consoles.length ? h('ul', {className:'wiring-console-list'}, consoles.map(item => h('li', {key:item.key},
      h('strong', {'data-i18n-ignore':''}, item.port),
      item.name ? h('span', {'data-i18n-ignore':''}, item.name) : h('span', null, '新串口，等待识别')))) :
      h('p', {className:'log-note'}, '还没有检测到串口。接好转串口线后，点击重新检测连接。'),
    h('button', {type:'button', disabled:!!state.guide?.verified || !!state.changes.size,
      onClick:actions.guideRefresh}, '重新检测连接'));
}

const rackMessages = {
  new:'修改后自动保存到工位',
  saving:'正在保存工位布局…',
  saved:'布局已保存到工位',
  changed:'其他窗口已更新布局，请重新打开查看。',
  conflict:'其他窗口已更新布局，本次未保存。请重新打开后再修改。',
  unconfirmed:'无法确认工位布局是否已保存，请重新打开核对。',
  unavailable:'无法读取工位布局，本次修改不会保存。',
  local:'布局仅保存在当前浏览器',
  temporary:'浏览器无法保存布局，关闭后修改将丢失。',
};

export function WiringDialog({title, state, actions, unrecognized, targetPort, batch}: {
  title: string; state: WiringState; actions: WiringActions; unrecognized: boolean; targetPort?: string;
  batch: BatchController;
}) {
  const taskId = state.details, details = actions.details, verified = state.verifiedSlot;
  const reset = state.resetReceipt, resetId = reset?.taskId;
  const guide = state.guide;
  if (guide?.reopenStation) return h(Fragment, null,
    h('div', {className:'agent-share-head'},
      h('strong', {id:'wiring-title'}, guide.reopenStation === 'renamed' ? '工位名称已修改，原域名已停用。' : '更名结果未确认，请先核对原工位。'),
      h('button', {type:'button', onClick:actions.close}, '关闭')),
    h('div', {className:'wiring-body'},
      h('p', {role:'status'}, '请在工位本机重新打开，或在证书就绪后通过原 HTTPS IP 访问。'),
      guide.previousIP && h('a', {href:guide.previousIP, rel:'noopener noreferrer', 'data-i18n-ignore':''}, guide.previousIP)));
  const rack = guide?.rackStorage;
  const showWiring = !guide || guide.step === 'identify';
  const path = guide?.step === 'connect' || (guide?.step === 'identify' && guide.photo) ? nextDiagram(state) : undefined;
  const next = path?.photo, nextLayer = path?.layer;
  const readyToIdentify = !next && !(guide?.multiple && nextLayer);
  const advance = nextLayer && h('button', {type:'button', className:'pri', 'data-next-bay':nextLayer,
    disabled:state.busy || guide?.leaving, onClick:() => actions.guideBay(nextLayer, true)}, '继续接线', ' · ', layerNames[nextLayer]);
  const go = (step: WiringGuide['step'], label: string, primary = false) =>
    h('button', {type:'button', className:primary ? 'pri' : '', disabled:state.busy || guide?.leaving,
      onClick:() => actions.guideStep(step)}, label);
  const pendingSerials = state.inventory?.pending_uarts || [];
  const serialDiagram = !!guide && showWiring && wiringMode(state) === 'serial';
  const serialOnly = serialDiagram && !guide.verified && !guide.paired && !state.changes.size && state.local.slot === null;
  const saveNetwork = showWiring && (state.networkOpen || serialOnly) && (!guide || state.changes.size > 0);
  const canFinishAccessLater = guide && !guide.httpsOrigin && (guide.selfEnrollment || !guide.accessChecked && !guide.accessFailed);
  return h(Fragment, null,
    h('div', {className:'agent-share-head'},
      h('strong', {id:'wiring-title'}, title),
      h('button', {type:'button', onClick:actions.close}, '关闭')),
    guide ? h('nav', {className:'wiring-guide-nav', 'aria-label':'初始化步骤'},
      guideSteps.map(([step, label]) => h('button', {key:step, type:'button', 'data-guide-step':step,
        'aria-current':guide.step === step ? 'step' : undefined, disabled:state.busy || guide.leaving,
        onClick:() => actions.guideStep(step)}, label, step === 'rack' && h('small', null, '可选')))) : null,
    state.diagnosisUnavailable ? h('p', {role:'status'}, '无法读取最近的任务，已有接线诊断可能已过期。') : null,
    state.degraded ? h('p', {role:'status'}, '注册库响应慢，暂时无法写入，请等待恢复') : null,
    h('div', {className:'wiring-body', inert:state.busy},
      guide?.step === 'access' && guide.first && h(FirstBoard, {state, actions}),
      guide?.step === 'access' && h(WorkstationAccess, {guide, actions}),
      guide && !rack && ['overview','rack','connect'].includes(guide.step) && h('p', {role:'status'}, '正在读取工位布局…'),
      guide?.step === 'overview' && rack && h(StationPlanner, {guide, locate:({layer, kind}, peer) => {
        actions.guideBay(layer);
        actions.guidePhoto(kind === 'control' ? peer ? 'controller' : 'control' : kind === 'usb' ? 'usb' : 'uart');
        actions.guideStep('connect');
      }}),
      guide?.step === 'rack' && rack && h(RackAssembly, {guide}),
      guide?.step === 'connect' && rack && h(WiringDiagram, {state, actions}),
      showWiring ? h(Fragment, null,
      guide ? h('section', {className:'wiring-guide'},
        h('h2', {id:'wiring-guide-step-title', tabIndex:-1}, serialOnly ? '识别日志串口' : '识别与绑定板卡'),
        !serialOnly && h(SlotGuide, {advice:'沿控制线找实际插口。例如，插在左下的 Board3 就选槽位 3。'}),
        serialDiagram && !serialOnly && h('p', {className:'log-note'}, '已保留待核对的槽位。切换示意图不会清除接线选择。'),
        serialOnly ? h(ConsoleDetection, {state, actions}) : h('div', {className:'onboarding-board-detection'},
          guide.multiple && h(IdentifyPorts, {state, actions}),
          h('div', {className:'wiring-guide-picker'},
            h('label', {className:'ft-field'}, '待识别板卡的日志串口',
              h('select', {id:'wiring-guide-uart', value:guide.pendingKey,
                disabled:!!guide.verified || !!state.changes.size || !pendingSerials.length,
                onChange:(event: SelectChange) => actions.guideChoose(event.currentTarget.value)},
                h('option', {value:''}, pendingSerials.length ? '请选择串口' : '尚未检测到待识别串口'),
                pendingSerials.map(item => h('option', {key:item.key, value:item.key}, item.port)))),
            h('button', {type:'button', disabled:!!guide.verified || !!state.changes.size,
              onClick:actions.guideRefresh}, '重新检测连接')),
          guide.paired ? h('p', {className:'wiring-guide-verified wiring-pairing'}, '板号待定 · ',
            [guide.paired.by_path, guide.paired.usb_endpoint && 'USB ' + guide.paired.usb_endpoint].filter(Boolean).join(' · ')) :
          guide.verified ? h('p', {className:'wiring-guide-verified'}, '已核实 · ',
            [guide.verified.serial, guide.verified.uart, guide.verified.usb && 'USB ' + guide.verified.usb].filter(Boolean).join(' · ')) :
            h('p', {className:'log-note'}, state.inventory?.boards.length ? '已识别的板卡可在下方选择并编辑接线。'
              : '接好板卡日志串口后，点击重新检测连接。'))) : null,
      state.stationOverview && !guide ? h(SavedWiring, {state, actions}) : null,
      state.stationOverview && !guide ? h(BatchPanel, {wiring:state, actions, batch}) : null,
      unrecognized && !serialOnly ? h('p', null,
        targetPort ? h('strong', {'data-i18n-ignore':''}, targetPort + ' · ') : null,
        '请确认当前串口接的是目标板，并核对目标板的刷机 USB 与控制槽位。') : null,
      serialOnly ? null : h(SerialSource, {state, actions, unrecognized}),
      serialOnly || state.controlOnly ? null : state.inventory?.serial_controllers
        ? h('details', {className:'wiring-network', open:state.networkOpen,
            onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => actions.network(event.currentTarget.open)},
            h('summary', null, 'Home Assistant 网络接线'),
            h(SlotSource, {state, actions}), h(SlotInventory, {state, actions, unrecognized}))
        : h(Fragment, null, h(SlotSource, {state, actions}), h(SlotInventory, {state, actions, unrecognized})),
      state.stationOverview && guide ? h('details', {className:'wiring-saved'},
        h('summary', null, '已保存接线'), h(SavedWiring, {state, actions})) : null) : null),
    h('div', {className:'ft-actions wiring-footer'},
      rack && guide?.step === 'overview' && h('span', {role:'status', 'data-rack-save':rack.state},
        rackMessages[rack.state],
        rack.state === 'new' && guide.plan && h('button', {type:'button', disabled:state.degraded || state.busy,
          onClick:() => guide.plan && rack.save(guide.plan)}, '保存当前布局')),
      h('span', {role:'status'}, state.status,
        taskId && details ? h('button', {type:'button', onClick:() => details(taskId)}, '任务详情') : null),
      reset ? h('span', {role:'status', className:'wiring-reset-receipt'},
        h('strong', {'data-i18n-ignore':''}, reset.serial), ' · ', reset.status,
        reset.unknown ? h('code', null, reset.requestId) : null,
        resetId && details ? h('button', {type:'button', onClick:() => details(resetId)}, '任务详情') : null) : null,
      showWiring && verified ? h('button', {type:'button', className:'pri',
        disabled:state.busy || state.degraded || !!state.changes.size || batch.state.busy,
        onClick:() => actions.restoreOS(verified)}, '复位回系统') : null,
      guide?.httpsOrigin && !guide.secure && guide.step !== 'access'
        ? h('a', {href:guide.httpsOrigin, target:'_blank', rel:'noopener noreferrer'}, '打开工位 HTTPS') : null,
      guide?.step === 'access' && h('div', {className:'first-next'},
        guide.first && h('span', null, '多板工位或板控（可选）'),
        go('overview', canFinishAccessLater ? '先接线' : '开始接线', !guide.first && !canFinishAccessLater)),
      guide?.step === 'overview' && h('div', {className:'wiring-overview-next'}, go('rack', '打印与装配'), go('connect', '直接放板接线', true)),
      guide?.step === 'rack' && h(Fragment, null, go('overview', '返回工位全景'), go('connect', '去放板接线', true)),
      guide?.step === 'connect' && h(Fragment, null,
        readyToIdentify && go('overview', '查看整机'),
        go('identify', guide.multiple ? '已全部接好，去识别' : '已接好，去识别', readyToIdentify),
        !next && guide.multiple && advance,
        next && h('button', {type:'button', className:'pri', disabled:state.busy,
          onClick:() => actions.guidePhoto(next[0])}, next[2])),
      guide?.step === 'identify' && go('connect', '返回接线图'),
      guide?.step === 'identify' && !guide.multiple && !saveNetwork && !guide.verified && !guide.paired &&
        !guide.pendingKey && !state.local.serial && state.local.slot === null && advance,
      guide && showWiring && !saveNetwork && !guide.verified && !guide.paired &&
        h('button', {type:'button', disabled:state.busy, onClick:actions.close}, '完成接线'),
      saveNetwork ? h('button', {type:'button', className:'pri',
        disabled:state.degraded || state.busy || !state.scanId || (unrecognized && !state.serial),
        onClick:actions.save}, confirmingHandoff(state) ? '确认换板接线' : '保存接线') : null));
}
