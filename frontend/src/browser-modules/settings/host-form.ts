import type {ComponentChildren, TargetedEvent} from 'preact';
import {docs, fieldHelp, headers, imageImportMode, labelsByChoice, logins, placeholders, settingLabel,
  type SettingGroup, type SettingPart} from './catalog';
import type {Field} from './client';
import {documentText, groupParts, loginRow, settingChoice, sizeFields, type DraftState, type LoginRow} from './draft';
import {DocumentEditor} from './document-editor';

const {h, Fragment} = window.preact;

type Input<T extends HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement> = TargetedEvent<T>;
interface DraftProps {
  view: DraftState;
  onChange: () => void;
}

function FieldControl({view, field, onChange}: DraftProps & {field: Field}) {
  const name = field.name, draft = view.draft.fields.get(name)!;
  const importMode = name === 'IMAGE_RAPIDGZIP' ? imageImportMode(view.snapshot) : null;
  if (importMode === 'standard') {
    return h('p', {className:'settings-wide', 'data-field':name},
      '此工位暂不支持 rapidgzip。本地 .tar.gz 镜像仍可正常导入，使用 pgzip 解压。');
  }
  const deviceProbe = view.draft.fields.get('PROBE');
  const forceUSB = view.snapshot.k3_usb_speed_supported === true;
  const clearPorts = name === 'FLASH_USB2_PORTS' && !forceUSB;
  const id = 'setting-' + name.toLowerCase().replace(/_/g, '-');
  const label = settingLabel(name, view.snapshot) || name;
  const placeholder = draft.masked ? '已设置 · 留空保留' : placeholders[name];
  const edit = (event: Input<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>) => {
    draft.value = event.currentTarget.value;
    delete draft.clear;
    onChange();
  };
  const common = {id, value:draft.value, placeholder, spellcheck:false, autocomplete:field.secret ? 'new-password' : 'off',
    onInput:edit};
  let control;
  if (field.choices) {
    const choiceLabels = importMode === 'pipeline' ? {'0':'关闭（默认）', '1':'开启加速'}
      : name === 'FLASH_K3_USB_SPEED' ? {auto:'USB 3.0 优先（默认）', usb2:'仅 USB 2.0'} : labelsByChoice;
    const toggle = ['IMAGE_RAPIDGZIP', 'MCP_ENABLED', 'TRUST_LOOPBACK', 'AUTO_CONFIGURE_SSH', 'LOG_RETENTION_KEEP_MARKED'].includes(name);
    const choices = [...new Set(field.choices.map(value => settingChoice(name, value)))];
    control = h('select', {...common, onChange:edit, disabled:name === 'AUTO_CONFIGURE_SSH' && !!deviceProbe && deviceProbe.value !== 'linux'},
      choices.map(value => h('option', {key:value, value, disabled:name === 'FLASH_K3_USB_SPEED' && value === 'usb2' && !forceUSB},
        /^\d+$/.test(value) && !toggle ? value : (choiceLabels as Record<string, string>)[value] || value)));
  } else if (name === 'PROBE_COMMAND') {
    control = h('textarea', {...common, rows:4});
  } else {
    control = h('input', {...common, type:field.secret ? 'password' : 'text', readOnly:clearPorts || field.read_only,
      inputMode:['PORT', 'BAUD', 'LOG_RETENTION_DAYS'].includes(name) ? 'numeric' : undefined});
  }
  const help = name === 'BASE' && field.read_only ? 'macOS 后台工位使用固定目录，更新和回退时会用到。'
    : importMode === 'pipeline' ? '首次导入本地 .tar.gz 镜像时，解压和校验同时进行。内存不足时自动使用普通模式。'
    : name === 'SOCKET' && field.max_bytes === 103 ? 'macOS 的完整路径最多 103 字节。中文字符通常占 3 字节。'
    : name === 'FLASH_K3_USB_SPEED'
    ? (forceUSB ? '下次从 BootROM 加载临时刷机环境时生效。连接不稳定时可选仅 USB 2.0。'
      : '当前刷机工具不支持强制 USB 2.0。请选择自动并保存。')
    : clearPorts ? '当前刷机工具不支持强制 USB 2.0。可清除已保存的端口。' : fieldHelp[name];
  function clear() {
    draft.value = '';
    if (field.secret) { draft.clear = true; draft.masked = false; }
    onChange();
    if (field.secret) document.getElementById(id)?.focus();
  }
  return h('div', {className:'settings-field' + (name === 'PROBE_COMMAND' || name === 'SERIAL_EXCLUDE_PORTS' ? ' settings-wide' : ''),
    'data-field':name, hidden:name === 'PROBE_COMMAND' && !!deviceProbe && deviceProbe.value !== 'custom'},
  h('label', null, label, control),
  help ? h('small', null, help) : null,
  clearPorts || field.secret ? h('button', {type:'button', hidden:!draft.value && !draft.masked,
    'aria-label':field.secret ? '清空' + label : undefined, onClick:clear}, '清空') : null);
}

const loginDefaultsTable = [
  ['Debian', ['root', '使用 DeckLab 的 Debian 串口默认密码。'],
    ['在设备页填写', '使用镜像实际开通的 SSH 账号。']],
  ['Bianbu', ['root', '使用 DeckLab 的 Bianbu 默认密码。'],
    ['root', '使用 DeckLab 的 Bianbu 默认密码。']],
  ['Buildroot', ['工位通用账号', '使用下方的串口账号和密码。'],
    ['取决于镜像', '确认 SSH 服务运行后才尝试默认账号。']],
  ['系统未识别', ['工位通用账号', '使用下方的串口账号和密码。'],
    ['工位通用账号', '优先尝试下方的 SSH 账号和密码。']],
] as const;

function LoginEntry({view, row, onChange}: DraftProps & {row: LoginRow}) {
  return h('div', {className:'settings-os-login'},
    h('div', {className:'settings-os-login-title'},
      h('label', null, '系统 ID', h('input', {id:'settings-login-os-' + row.id, 'data-login':'os', list:'settings-login-os-ids',
        value:row.os, readOnly:row.fixed, onInput:event => { row.os = event.currentTarget.value; onChange(); }})),
      h('button', {type:'button', onClick:() => {
        view.draft.login = (view.draft.login || []).filter(item => item !== row); onChange();
      }}, '移除此系统配置')),
    h('div', {className:'settings-grid'}, logins.map(([user, password, userLabel, passLabel]) =>
      h(Fragment, {key:user},
        h('label', null, userLabel, h('input', {'data-login':user, autocomplete:'off', value:row.values[user],
          onInput:event => { row.values[user] = event.currentTarget.value; onChange(); }})),
        h('div', null,
          h('label', null, passLabel, h('input', {'data-login':password, type:'password', autocomplete:'new-password',
            value:row.values[password], placeholder:row.masked[password] ? '已设置 · 留空保留' : '',
            onInput:event => { row.values[password] = event.currentTarget.value; onChange(); }})),
          h('button', {type:'button', hidden:!row.values[password] && !row.masked[password], onClick:() => {
            row.values[password] = ''; delete row.masked[password]; onChange();
          }}, '清空'))))));
}

function LoginDefaults({view, controls, onChange}: DraftProps & {controls: ComponentChildren}) {
  const entries = view.draft.login;
  return h(Fragment, null,
    h('p', null, '可分别为 Bianbu、Debian 等系统设置串口和 SSH 账号。单板或接口的专用账号优先。'),
    h('details', null, h('summary', null, '查看内置登录规则'),
      h('table', {className:'settings-login-defaults'},
        h('thead', null, h('tr', null, ['板端系统','串口登录','SSH 登录'].map(label => h('th', {key:label, scope:'col'}, label)))),
        h('tbody', null, loginDefaultsTable.map(([title, serial, ssh]) => h('tr', {key:title},
          h('th', {scope:'row'}, title), h('td', null, h('strong', null, serial[0]), h('small', null, serial[1])),
          h('td', null, h('strong', null, ssh[0]), h('small', null, ssh[1]))))))),
    entries ? h(Fragment, null,
      h('div', {className:'settings-os-login-heading settings-os-login-title'},
        h('h4', null, '按系统配置账号'),
        h('button', {type:'button', onClick:() => {
          const row = loginRow(++view.nextLoginId, '', {});
          entries.push(row); onChange();
          document.getElementById('settings-login-os-' + row.id)?.focus();
        }}, '添加系统登录配置')),
      h('p', null, '选择或填写 /etc/os-release 中的 ID。账号留空时沿用该通道的默认规则。'),
      h('datalist', {id:'settings-login-os-ids'}, ['debian','bianbu','buildroot','ubuntu'].map(value => h('option', {key:value, value}))),
      h('div', null, entries.map(row => h(LoginEntry, {key:row.id, view, row, onChange})))) : null,
    h('details', {className:'settings-login-overrides'}, h('summary', null, '工位通用账号'),
      h('p', null, '仅当系统未识别，或该系统没有配置和内置串口账号时，才使用这里的串口账号。'),
      controls));
}

function GroupPart({view, part, onChange, onCopyPassword}: DraftProps & {
  part: SettingPart;
  onCopyPassword?: () => void;
}) {
  const [title, names, collapsed, docsToShow] = part;
  const fields = names.flatMap(name => {
    const field = view.fields.get(name);
    return field ? [field] : [];
  });
  const documents = docsToShow || [];
  const controls = h('div', {className:'settings-grid'}, fields.map(field => h(FieldControl, {key:field.name, view, field, onChange})));
  return h(collapsed ? 'details' : 'section', {className:'settings-group'},
    h(collapsed ? 'summary' : 'h4', null, title),
    fields.some(field => sizeFields.has(field.name)) ? h('p', null, '容量可直接填写为 512 MiB 或 1.5 GiB。') : null,
    title === '组织镜像' ? h('p', null, '浏览地址用于列出镜像，下载地址用于获取文件。两个地址都使用 HTTPS，并以 / 结尾。') : null,
    title === '登录默认值' ? h(LoginDefaults, {view, controls, onChange}) : controls,
    fields.some(field => field.name === 'AUTH_TOKEN') && onCopyPassword ?
      h('button', {type:'button', onClick:onCopyPassword}, '复制当前访问密码') : null,
    documents.length ? h(Fragment, null,
      h('p', null, '这里保存的配置优先于配置文件。'),
      documents.map(name => h(DocumentEditor, {key:name, name, title:docs[name], source:view.draft.documents[name],
        onChange:value => { view.draft.documents[name] = documentText(value); onChange(); }}))) : null);
}

export function HostPage({view, group, onChange, onOpenTitanX, onOpenWiring, onOpenWiringGuide, onCopyPassword}: DraftProps & {
  group: SettingGroup;
  onOpenTitanX?: () => void;
  onOpenWiring: () => void;
  onOpenWiringGuide?: () => void;
  onCopyPassword?: () => void;
}) {
  const [id, title] = group;
  return h(Fragment, null,
    h('h3', null, title), h('p', null, headers[id]),
    id === 'flash' ? h('div', {className:'settings-callout'},
      h('div', null, h('strong', null, '工位接线'), h('small', null, '将控制器槽位绑定到开发板，用于复位和进入下载模式。')),
      h('button', {type:'button', onClick:onOpenWiring}, '管理接线'),
      onOpenWiringGuide ? h('button', {type:'button', onClick:onOpenWiringGuide}, '初始化向导') : null) : null,
    id === 'access' && onOpenTitanX && h('section', {className:'settings-group'},
      h('h4', null, 'TitanX 团队用例'),
      h('button', {type:'button', onClick:onOpenTitanX}, 'TitanX 工位接入')),
    groupParts(group, view.fields).map(part => h(GroupPart, {
      key:part[0], view, part, onChange, onCopyPassword})));
}
