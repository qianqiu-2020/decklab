import type {SerialWarning} from './model';

export function SerialWarningContent({rows}: {rows: SerialWarning[]}) {
  const {h, Fragment} = window.preact;
  const matched = rows.filter(row => row.brltty_rule);
  const ports = (items: SerialWarning[]) => items.map(row => row.chip + ' · USB ' + row.port).join(' / ');
  const summary = h('summary', null, h('strong', null, 'USB 串口未就绪'), ' ',
    h('span', {id:'serial-warning-ports', 'data-i18n-ignore':''}, ports(rows)));
  if (rows.some(row => row.platform === 'darwin')) {
    return h(Fragment, null, summary, h('p', null, '已发现串口转换器，macOS 尚未列出串口。请核对芯片型号和驱动。'));
  }
  return h(Fragment, null, summary,
    h('p', null, '控制机已识别转接器，但串口驱动未绑定。可在控制机查看内核日志：'),
    h('code', {'data-i18n-ignore':''}, "journalctl -k -b | grep -Ei 'ttyUSB|brltty|ch341|ftdi_sio' | tail -40"),
    h('div', {id:'serial-warning-brltty', hidden:!matched.length},
      h('p', null, h('span', null, '以下转接器匹配了盲文设备规则：'), ' ',
        h('span', {id:'serial-brltty-ports', 'data-i18n-ignore':''}, ports(matched))),
      h('p', null, '若日志显示 brltty 接管了接口，且控制机不使用 USB 盲文显示器，可临时停用该服务，然后重新插拔转接器。重启后恢复自动识别盲文设备。'),
      h('code', {'data-i18n-ignore':''}, 'sudo systemctl mask --runtime --now brltty-udev.service')));
}
