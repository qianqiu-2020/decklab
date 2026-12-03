/* Device directory cards. The directory controller owns row order and input gestures. */
(function (global: Window) {
  'use strict';

  interface Device {
    info?: {ips?: string[]; identity_status?: string};
    state?: string;
    alive?: boolean;
    management?: {reachable: boolean; power_state: string};
    dev?: string;
    last_dev?: string;
    identity_error?: string;
    needs_provisioning?: boolean;
    reported_serial?: string;
    hostname?: string;
    label?: string;
    serial?: string;
    by_path?: string;
    key: string;
    rescue_note?: string;
    log_error?: string;
    serial_health?: {reason?: string};
  }

  type ElementRef = import('preact').Ref<HTMLDivElement>;
  interface CardOptions {
    name: string;
    pending: boolean;
    healthFailed: boolean;
    flashOnly: boolean;
    flashAge: string;
    activity: ElementRef;
    usage: ElementRef;
    translate: (label: string) => string;
  }

  interface CardProps {
    name: string;
    pending: boolean;
    status: string;
    tone: 'dead' | 'flash' | 'live' | 'pending';
    connection: string;
    hostname?: string;
    serial: string;
    boardId?: string;
    flashAge: string;
    addresses: string;
    rescueNote?: string;
    logError?: string;
    healthError: string | null;
    identityWarning: string;
    activity: ElementRef;
    usage: ElementRef;
  }

  function render(host: HTMLElement, d: Device, props: CardOptions) {
    var h = global.preact.h, inf = d.info || {}, translate = props.translate;
    var status: string, tone: CardProps['tone'];
    if (props.healthFailed) { status = '探测异常'; tone = 'dead'; }
    else if (props.flashOnly) { status = 'USB 下载模式'; tone = 'flash'; }
    else if (d.management && !d.alive) {
      status = d.management.reachable ? 'BMC 在线' : 'BMC 离线';
      tone = d.management.reachable ? 'live' : 'dead';
    } else if (d.state === 'pending') { status = 'USB 临时身份'; tone = 'pending'; }
    else { status = d.alive ? '在线' : '历史设备'; tone = d.alive ? 'live' : 'dead'; }

    var connection = d.dev || ('上次连接 ' + (d.last_dev || '—'));
    if (props.flashOnly) connection = '串口离线，刷机 USB 已连接';
    else if (d.management && !d.dev) connection = 'Redfish · ' + translate('电源状态') + ' ' + d.management.power_state;
    var identityWarning = '';
    if (d.identity_error || (d.needs_provisioning && Object.keys(inf).length) || inf.identity_status === 'provisional') {
      identityWarning = (d.reported_serial ? 'SN ' + d.reported_serial + '：' : '') +
        (d.identity_error || (d.needs_provisioning
          ? 'EEPROM 尚未写入序列号；当前身份仅作过渡，请写入 ONIE TLV 0x23'
          : '该身份来源尚未正式确认；确认后迁入正式序列号档案'));
    }
    // Preact keeps its last props. Only the strings and refs used by the card
    // belong in that tree; a collector snapshot also owns the usage history.
    global.preact.render(h(DeviceCard, {
      name:props.name, pending:props.pending, status:translate(status), tone, connection,
      hostname:d.hostname !== d.label ? d.hostname : '',
      serial:d.serial ? 'SN ' + d.serial : d.by_path || '尚未绑定开发板序列号',
      boardId:d.serial && d.key !== d.label ? d.key : '', flashAge:props.flashAge,
      addresses:(inf.ips || []).map(function (x) { return x.split(' ')[1].split('/')[0]; }).join(' '),
      rescueNote:d.rescue_note, logError:d.log_error, healthError:props.healthFailed ? d.serial_health?.reason || '' : null,
      identityWarning, activity:props.activity, usage:props.usage,
    }), host);
  }

  function DeviceCard(props: CardProps) {
    var h = global.preact.h;
    // The log reconciler preserves selected text; usage owns its charts and focused history button.
    var activity = h('div', {className:'device-activity', ref:props.activity});
    var usage = h('div', {className:'device-usage', ref:props.usage});
    return h(global.preact.Fragment, null,
      h('div', {className:'r1'},
        props.pending ? h('span', {className:'nm pending-name'}, h('span', null, '待识别 · '),
          h('span', {'data-i18n-ignore':''}, props.name)) : h('span', {className:'nm', 'data-i18n-ignore':''}, props.name),
        h('span', {className:'pill ' + props.tone}, props.status),
        props.hostname ? h('span', {className:'pill sniff'}, props.hostname) : null),
      h('div', {className:'meta'},
        h('span', null, props.connection),
        h('span', null, props.serial),
        props.boardId ? h('span', null, 'ID ' + props.boardId) : null,
        props.flashAge ? h('span', null, '上次检测刷机 USB：' + props.flashAge) : null,
        props.addresses ? h('span', {className:'device-addresses'}, props.addresses) : null),
      activity, usage,
      props.rescueNote ? h('div', {className:'last', style:{color:'var(--dead)'}}, props.rescueNote) : null,
      props.logError ? h('div', {className:'identity-error'}, '串口日志写入失败：' + props.logError) : null,
      props.healthError != null ? h('div', {className:'identity-error'}, props.healthError) : null,
      props.identityWarning ? h('div', {className:'identity-error'}, props.identityWarning) : null);
  }

  Object.assign(global, {DeckLabDeviceCard: {render}});
})(window);
