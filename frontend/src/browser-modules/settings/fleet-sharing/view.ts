import type {BoardChoices, Station} from './client';

const {h, Fragment} = window.preact;

export function Registration({station}: {station: Station}) {
  return h(Fragment, null,
    h('p', null, '注册后选择允许团队使用的设备。'),
    h('div', {class: 'settings-grid'},
      h('label', null, '中心地址', h('input', {name: 'center_url', type: 'url', required: true,
        defaultValue: station.center_url, placeholder: 'https://fleet.example.test'})),
      h('label', null, '工位名称', h('input', {name: 'station_name', type: 'text', required: true,
        defaultValue: station.name, maxLength: 80})),
      h('label', null, '一次性注册码', h('input', {name: 'registration_code', type: 'password',
        required: true, autoComplete: 'off'}))));
}

type ChangeChoice = (event: import('preact').TargetedEvent<HTMLInputElement>) => void;
function Choice({label, checked, onChange, serial}: {
  label: string; checked: boolean; onChange: ChangeChoice; serial?: string;
}) {
  return h('label', {class: 'fleet-resource-option'},
    h('input', {type: 'checkbox', checked, onChange, value: serial}),
    h('span', serial ? {'data-i18n-ignore': ''} : null, label));
}

export interface Policy extends BoardChoices {
  paused: boolean;
  shareAll: boolean;
  selected: Set<string>;
  maintenance: Set<string>;
}

interface PolicyProps extends Policy {
  station: Station;
  onPause: ChangeChoice;
  onAll: ChangeChoice;
  onBoard: (serial: string, checked: boolean) => void;
  onMaintenance: (serial: string, checked: boolean) => void;
}

export function awaitingSync(station: Station) {
  return station.enrolled && station.synced_revision !== undefined && station.synced_revision !== station.revision;
}

export function SharingPolicy({station, devices, inventoryError, paused, shareAll, selected, maintenance, onPause, onAll, onBoard, onMaintenance}: PolicyProps) {
  const synced = station.last_sync ? new Date(station.last_sync * 1000) : null;
  const pending = awaitingSync(station);
  return h(Fragment, null,
    h('div', {class: 'fleet-station'},
      h('strong', {'data-i18n-ignore': ''}, station.name), h('span', {'data-i18n-ignore': ''}, station.center_url),
      h('p', null, h('span', null, pending ? '等待中心确认共享设置' : synced ? '最近同步' : '等待首次同步'),
        !pending && synced && h('time', {dateTime: synced.toISOString()}, synced.toLocaleString(document.documentElement.lang)))),
    h(Choice, {label: '暂停接收新申请', checked: paused, onChange: onPause}),
    h(Choice, {label: '共享全部设备（包含以后新增的设备）', checked: shareAll, onChange: onAll}),
    h('fieldset', {disabled: shareAll}, h('legend', null, '选择共享设备'),
      inventoryError && h('p', null, '暂时无法读取设备清单，已共享的设备仍保留。'),
      Array.from(devices, ([serial, label]) => h(Choice, {key: serial, serial, label,
        checked: shareAll || selected.has(serial), onChange: event => onBoard(serial, event.currentTarget.checked)})),
      !devices.size && h('p', null, '暂无可选择的设备')),
    station.center_url.startsWith('https://') && h('fieldset', null,
      h('legend', null, '通过中心开放维护'),
      h('p', null, '所选板卡可从中心获取临时网页和 MCP 维护权限。'),
      Array.from(devices, ([serial, label]) => shareAll || selected.has(serial) ? h(Choice, {
        key:serial, serial, label, checked: maintenance.has(serial),
        onChange:event => onMaintenance(serial, event.currentTarget.checked)}) : null)),
    station.error && h('p', {role: 'alert'}, station.error));
}
