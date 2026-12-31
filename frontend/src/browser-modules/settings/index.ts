import {firewallNotice} from '../windows-firewall';
import {docs, groups, imageImportMode, servicePaths, settingLabel, type SettingGroup} from './catalog';
import {configuration, documentChanges, documentText, fieldChanges, fill, groupParts, loginChanged,
  maskedValue, relation, type DraftState} from './draft';
import {FleetSharing} from './fleet-sharing';
import {HostPage} from './host-form';
import {SerialDrivers} from './serial-drivers';
import {DriverPlugins} from './driver-plugins';
import {DevicePreferencesEditor} from './device-preferences';
import {createSettingsClient, SettingsRequestError, type PreferencesSnapshot, type SettingsSnapshot} from './client';
import * as packFiles from './transfer';
import type {BrowserPreferences, JSONObject, SettingsPack} from './transfer';

interface View extends DraftState {
  actions: SettingsActions;
  api: ReturnType<typeof createSettingsClient>;
  dialog: HTMLDialogElement;
  page: string;
  titles: [id:string, label:string][];
  fleet: import('preact').RefObject<FleetSharing>;
  fleetVisited: boolean;
  devicePreferences: PreferencesSnapshot | null;
  preferenceDraft: string;
  preferencePreview: string;
  preferenceStatus: string;
  pendingBrowser: BrowserPreferences | null;
  includeBrowser: boolean;
  includePreferences: boolean;
  status: string;
  error: boolean;
  busy: boolean;
  editingDriver?: boolean;
  savedPendingRead?: boolean;
}
type UIAction = () => void | Promise<void>;
export interface SettingsActions {
  refreshAccess?: () => void;
  openWiring: UIAction;
  openWiringGuide?: UIAction;
  openTitanX?: UIAction;
  openChannels?: UIAction;
  showActivation?: () => void;
}
const global = window;
const UI = global.DeckLabUI, document = global.document;
const {h, render, Fragment, createRef} = global.preact;
let session: View | null = null;
let firewallPort: number | undefined;
let generation = 0;
let opening = false;

// Registration can bring up a new HTTPS listener while this dialog is open.
export function updateSettingsFirewallPort(port?: number) {
  if (firewallPort === port) return;
  firewallPort = port;
  if (session?.dialog.open && (session.page === 'access' || session.page === 'fleet')) draw(session);
}

function hostDraft(view: View) {
  return fieldChanges(view).length || documentChanges(view).length || loginChanged(view)
    || (!!view.pendingBrowser && view.includeBrowser);
}

function hasDraft(view: View) {
  return view.editingDriver || hostDraft(view) || (view.devicePreferences &&
    view.preferenceDraft.trim() !== documentText(view.devicePreferences.configuration)) || view.fleet.current?.hasDraft();
}

function browserPreferences(): BrowserPreferences {
  return {language:global.localStorage.getItem('decklab-language'),
    deviceOrder:JSON.parse(global.localStorage.getItem('decklab.device-order.v1') || 'null')};
}

function errorText(error: unknown): string { return error instanceof Error ? error.message : String(error); }

function descriptions(changes: string[], snapshot: SettingsSnapshot) {
  return changes.map(name => settingLabel(name, snapshot) || docs[name.replace(/^document:/, '')] || name);
}

function message(view: View, text: string, error = false) {
  if (view !== session) return;
  view.status = text; view.error = error; draw(view);
}

function changed(view: View) {
  relation(view);
  message(view, '');
}

function run(view: View, action: UIAction) {
  if (view !== session) return;
  void Promise.resolve().then(() => {
    if (view === session) return action();
  }).catch(error => {
    const invalidImport = error instanceof SettingsRequestError && imageImportMode(view.snapshot) === 'pipeline'
      && /^(配置值|选项)无效：IMAGE_RAPIDGZIP$/.test(error.message);
    message(view, invalidImport ? '“加速本地镜像导入”选项无效，请选择关闭或开启。' : errorText(error), true);
  });
}

function whileReady(view: View, action: UIAction) {
  run(view, async () => {
    if (view.busy) return;
    view.busy = true;
    draw(view);
    try { await action(); }
    finally {
      if (view === session) { view.busy = false; draw(view); }
    }
  });
}

async function previewSettings(view: View) {
  const config = configuration(view);
  message(view, '正在校验配置…');
  const result = await view.api.preview(view.snapshot.revision, config);
  const changes = descriptions(result.changes, view.snapshot);
  if (view.pendingBrowser && view.includeBrowser) changes.push('本浏览器的语言与排序');
  message(view, '将保存：' + (changes.join('、') || '没有变化') + '。');
}

async function saveSettings(view: View) {
  const pending = view.pendingBrowser, include = view.includeBrowser;
  const config = configuration(view);
  let warning = '';
  const changedHost = Object.keys(config.environment).length || Object.keys(config.documents).length;
  if (changedHost) {
    const result = await view.api.save(view.snapshot.revision, config);
    if (view !== session) return;
    view.snapshot.revision = result.revision;
    // Preserve the successful revision if fetching the updated snapshot fails.
    // Typed secrets must be discarded on a successful save even without a reread.
    const env = view.snapshot.configuration.environment;
    for (const [name, value] of Object.entries(config.environment)) {
      env[name] = view.fields.get(name)?.secret && value ? maskedValue : value;
    }
  }
  if (pending && include) {
    try {
      if (pending.language != null) global.localStorage.setItem('decklab-language', pending.language);
      if (pending.deviceOrder != null) global.localStorage.setItem('decklab.device-order.v1', JSON.stringify(pending.deviceOrder));
    } catch (_) { warning = ' 当前浏览器拒绝保存偏好，请检查隐私设置。'; }
  }
  if (view !== session) return;
  view.pendingBrowser = null;
  if (changedHost) {
    try {
      const fresh = await view.api.read();
      if (view !== session) return;
      view.snapshot = fresh;
    } catch (_) {
      // The new revision belongs to the saved document, not to the previous
      // snapshot. Do not let another edit overwrite a successful save.
      view.savedPendingRead = true;
    }
  }
  if (view !== session) return;
  fill(view, view.snapshot.configuration);
  message(view, (changedHost ? '配置已保存。' : '') + (pending && include ? '刷新页面后使用导入的浏览器偏好。' : '')
    + warning, !!warning);
}

async function activateSettings(view: View) {
  await view.api.activate(view.snapshot.revision);
  if (view !== session) return;
  view.snapshot.activation = {state:'applying'};
  message(view, '已请求重启。请稍后刷新，端口或密码修改后需使用新地址与凭证。');
}

async function previewPreferences(view: View) {
  if (!view.devicePreferences) return;
  const config: JSONObject = JSON.parse(view.preferenceDraft);
  const result = await view.api.previewDevicePreferences(view.devicePreferences.revision, config);
  if (view !== session) return;
  view.preferencePreview = JSON.stringify(config);
  view.preferenceStatus = '设备偏好校验通过：' + (result.changes.join('、') || '无变化') + '；保存后即时生效，不执行探测或硬件命令。';
}

async function savePreferences(view: View) {
  if (!view.devicePreferences) return;
  const config: JSONObject = JSON.parse(view.preferenceDraft);
  if (JSON.stringify(config) !== view.preferencePreview) throw new Error('设备偏好已变化，请重新预览');
  view.preferencePreview = '';
  const {api} = view;
  await api.saveDevicePreferences(view.devicePreferences.revision, config);
  const fresh = await api.devicePreferences();
  if (view !== session) return;
  view.devicePreferences = fresh;
  view.preferenceDraft = documentText(fresh.configuration);
  view.preferenceStatus = '设备偏好已保存并生效。';
}

async function download(view: View, includeSecrets: boolean) {
  const includeBrowser = view.includeBrowser, includePreferences = view.includePreferences;
  const {api} = view;
  const result = await api.exportConfiguration(includeSecrets);
  if (view !== session) return;
  const pack: SettingsPack = {format:'decklab-settings', version:1, configuration:result.configuration};
  if (includeBrowser) pack.browser = browserPreferences();
  if (includePreferences) pack.preferences = (await api.devicePreferences()).configuration;
  if (view !== session) return;
  packFiles.download(pack, includeSecrets ? 'decklab-private-backup.json' : 'decklab-settings.json');
  message(view, includeSecrets ? '完整备份含密码和令牌，请私密保存。'
    : '已导出分享配置；密码字段与令牌已隐藏，自定义命令请自行检查。导入时隐藏字段保留目标服务现有值。');
}

async function importFile(view: View, file: File) {
  const pack = await packFiles.read(file);
  if (view !== session) return;
  const config = pack.configuration;
  const snapshot = view.snapshot;
  if (config?.environment) {
    for (const field of snapshot.fields) {
      if (field.hidden) delete config.environment[field.name];
    }
  }
  let keptPaths = false;
  if (view.fields.get('BASE')?.read_only && config?.environment) {
    // The managed Mac can otherwise load the preview's pages or another host's serial directory.
    for (const name of servicePaths) {
      const path = config.environment[name];
      if (path !== undefined && path !== snapshot.configuration.environment[name]) keptPaths = true;
      delete config.environment[name];
    }
  }
  if (imageImportMode(snapshot) === 'standard' && config?.environment) {
    // Importing another station's settings must not overwrite a hidden preference.
    delete config.environment.IMAGE_RAPIDGZIP;
  }
  if (snapshot.k3_usb_speed_supported !== true) {
    const env = config?.environment || {}, saved = snapshot.configuration.environment;
    if ((env.FLASH_K3_USB_SPEED === 'usb2' && saved.FLASH_K3_USB_SPEED !== 'usb2')
        || (env.FLASH_USB2_PORTS && env.FLASH_USB2_PORTS !== saved.FLASH_USB2_PORTS)) {
      throw new Error('当前刷机工具不支持导入强制 USB 2.0 设置。');
    }
  }
  const proposed = pack.browser == null ? null : packFiles.validateBrowser(pack.browser);
  const {api} = view;
  const reviewed = await api.preview(snapshot.revision, config);
  if (view !== session) return;
  let preferenceError = '';
  if (pack.preferences != null) {
    view.preferenceDraft = documentText(pack.preferences); view.preferencePreview = '';
    try {
      if (!view.devicePreferences) throw new Error('采集器尚未就绪，请稍后重新打开配置');
      await api.previewDevicePreferences(view.devicePreferences.revision, pack.preferences);
    } catch (error) { preferenceError = errorText(error); }
    if (view !== session) return;
    view.preferenceStatus = preferenceError ? preferenceError + '；设备偏好尚未保存，请编辑后重新预览。'
      : '已导入设备偏好，尚未保存。请单独预览并保存设备偏好。';
  }
  view.pendingBrowser = proposed;
  if (proposed) view.includeBrowser = true;
  // Patch imports preserve omitted fields and documents, matching the server.
  fill(view, {version:1, environment:{...snapshot.configuration.environment, ...config.environment},
    documents:{...snapshot.configuration.documents, ...config.documents}});
  const names = descriptions(reviewed.changes, snapshot);
  message(view, '已载入配置，尚未保存。' + (keptPaths ? ' 已保留本机服务路径，可在「高级」中查看。' : '')
    + (names.length ? ' 服务端改动：' + names.join('、') + '。' : '')
    + (preferenceError ? ' 请检查「设备偏好」中的错误。' : pack.preferences != null ? ' 设备偏好需单独保存。' : ''));
}

function mayLeave(view: View) {
  return !view.busy && (!hasDraft(view)
    || global.confirm(global.DeckLabI18n.translate('有未保存的修改，确定放弃吗？')));
}

function setPage(view: View, id: string) {
  if (view.editingDriver && id !== view.page) {
    if (!global.confirm(global.DeckLabI18n.translate('放弃尚未加入草稿的驱动修改？'))) return;
    view.editingDriver = false;
  }
  view.page = id;
  if (id === 'fleet') view.fleetVisited = true;
  draw(view);
  // Clicking a button need not move focus. Arrow keys start at the focused tab.
  document.getElementById('settings-tab-' + id)?.focus();
  const body = view.dialog.querySelector('.settings-body');
  if (body) body.scrollTop = 0;
}

function navKey(view: View, event: KeyboardEvent) {
  const index = view.titles.findIndex(([id]) => document.activeElement?.id === 'settings-tab-' + id);
  const directions: Record<string, number> = {ArrowLeft:-1, ArrowUp:-1, ArrowRight:1, ArrowDown:1};
  const step = directions[event.key], count = view.titles.length;
  if (index < 0 || (!step && event.key !== 'Home' && event.key !== 'End')) return;
  event.preventDefault();
  const next = event.key === 'Home' ? 0 : event.key === 'End' ? count - 1 : (index + step + count) % count;
  const id = view.titles[next][0];
  setPage(view, id);
}

function PreferencesPage({view}: {view: View}) {
  const available = !!view.devicePreferences;
  return h(Fragment, null,
    h('h3', null, '设备偏好'),
    h('p', null, '这里的板卡名称与设备页标题共用同一条记录，保存后立即生效。'),
    h('section', {className:'settings-group'},
      view.devicePreferences ? h(DevicePreferencesEditor, {snapshot:view.devicePreferences,
        configuration:JSON.parse(view.preferenceDraft) as JSONObject, onChange:value => {
          view.preferenceDraft = documentText(value); view.preferencePreview = ''; view.preferenceStatus = ''; draw(view);
        }}) : h('p', null, '此工位无法编辑设备偏好。'),
      h('div', {className:'settings-actions'},
        h('button', {type:'button', disabled:!available, onClick:() => whileReady(view, () => previewPreferences(view))}, '预览设备偏好'),
        h('button', {type:'button', disabled:!available || !view.preferencePreview,
          onClick:() => whileReady(view, () => savePreferences(view))}, '保存设备偏好')),
      h('p', {role:'status'}, view.preferenceStatus)),
    h('section', {className:'settings-group'},
      h('h4', null, '本浏览器'), h('p', null, '设备排序与快捷键只影响当前浏览器。'),
      h('button', {type:'button', onClick:() => UI.byId('b-shortcuts').click()}, '设备快捷键')));
}

function SettingsHeader({view}: {view: View}) {
  return h('header', {className:'settings-header'},
    h('div', null, h('h2', {id:'settings-title'}, '系统配置'), h('small', null, '当前控制机 · 对所有使用者生效')),
    h('div', {className:'settings-actions'},
      h('button', {type:'button', onClick:() => { if (mayLeave(view)) view.dialog.close(); }}, '关闭')));
}

function SettingsLayout({view}: {view: View}) {
  return h('div', {className:'settings-layout', inert:!!view.savedPendingRead},
    h('div', {className:'settings-nav', role:'tablist', 'aria-label':'配置分类', onKeyDown:(event: KeyboardEvent) => navKey(view, event)},
      view.titles.map(([id, title]) => h('button', {key:id, type:'button', role:'tab',
        id:'settings-tab-' + id, 'aria-controls':'settings-panel-' + id,
        'aria-selected':view.page === id, tabIndex:view.page === id ? 0 : -1, onClick:() => setPage(view, id)}, title))),
    h('div', {className:'settings-body', inert:view.busy}, view.titles.map(([id]) => {
      const group = view.groups.find(([name]) => name === id);
      const openTitanX = view.actions.openTitanX;
      const openWiringGuide = view.actions.openWiringGuide;
      const content = group ? h(HostPage, {view, group, onChange:() => changed(view),
            onOpenWiring:() => run(view, view.actions.openWiring),
            onOpenWiringGuide:openWiringGuide ? () => run(view, openWiringGuide) : undefined,
            onCopyPassword:view.snapshot.local_password_copy_available ? () => whileReady(view, async () => {
              const {password} = await view.api.accessPassword();
              if (view !== session) return;
              const copied = UI.copyText(password, true, view.dialog);
              message(view, copied ? '已复制访问密码，登录用户名为 decklab。' : '复制失败，可以设置新的主访问密码。', !copied);
            }) : undefined,
            onOpenTitanX:openTitanX ? () => run(view, openTitanX) : undefined}) : id === 'devices' ? h(PreferencesPage, {view})
        : id === 'transfer' ? h(packFiles.TransferPage, {
          includeBrowser:view.includeBrowser, includePreferences:view.includePreferences,
          preferencesAvailable:!!view.devicePreferences,
          setIncludeBrowser:value => { view.includeBrowser = value; changed(view); },
          setIncludePreferences:value => { view.includePreferences = value; draw(view); },
          importPack:file => whileReady(view, () => importFile(view, file)),
          exportPack:includeSecrets => whileReady(view, () => download(view, includeSecrets)),
        }) : id === 'plugins' ? view.page === id && h(Fragment, null,
          view.actions.openChannels && h('div', {className:'settings-group board-plugin-heading'},
            h('h3', null, '扩展通路'), h('button', {type:'button', id:'settings-channels', 'aria-haspopup':'dialog',
              onClick:view.actions.openChannels}, '检测与绑定')),
          h(SerialDrivers, {api:view.api, hardware:view.draft.documents.hardware || '',
            externalConfig:!!view.snapshot.hardware_external,
            edit:active => { view.editingDriver = active; message(view, ''); },
            stage:hardware => {
              view.editingDriver = false;
              view.draft.documents.hardware = hardware;
              message(view, '草稿已更新，请查看改动并保存配置。');
            }}),
          !view.editingDriver && h(DriverPlugins, {api:view.api, onSetPassword:() => {
            setPage(view, 'access');
            document.getElementById('setting-auth-token')?.focus();
          }})) :
          view.fleetVisited && h(FleetSharing, {ref:view.fleet, active:view.page === 'fleet', refreshAccess:view.actions.refreshAccess});
      return h('section', {key:id, className:'settings-pane', id:'settings-panel-' + id, role:'tabpanel',
        'aria-labelledby':'settings-tab-' + id, hidden:view.page !== id},
        view.page === id && (id === 'access' || id === 'fleet') && firewallNotice(firewallPort), content);
    })));
}

function SettingsFooter({view}: {view: View}) {
  const {snapshot, busy} = view;
  if (view.savedPendingRead) {
    return h('footer', {className:'settings-footer'},
      h('strong', {role:'alert'}, '配置已保存，页面内容已过期。请重新读取后继续。'),
      view.error && h('p', {className:'settings-status', role:'status', 'data-error':'true'}, view.status),
      h('button', {type:'button', className:'pri', id:'settings-reload', disabled:busy,
        onClick:() => whileReady(view, async () => {
          const fresh = await view.api.read();
          if (view !== session) return;
          view.snapshot = fresh;
          fill(view, fresh.configuration);
          view.savedPendingRead = false;
          message(view, '');
        })}, '重新读取配置'));
  }
  const dirty = !!hostDraft(view), pending = snapshot.active_revision !== snapshot.revision;
  const saved = dirty ? '有未保存的配置' : pending
    ? snapshot.restart_available ? '已保存，待重启' : '已保存，请手动重启服务' : '配置已生效';
  return h('footer', {className:'settings-footer', hidden:view.page === 'fleet' || !!view.editingDriver},
    h('strong', {className:'settings-save-state', role:'status'}, saved),
    h('p', {className:'settings-status', role:'status', 'data-error':String(view.error)}, view.status),
    h('div', {className:'settings-actions'},
      view.actions.showActivation ? h('button', {id:'settings-activation-details', type:'button',
        onClick:() => view.actions.showActivation?.()}, '应用详情') : null,
      h('button', {type:'button', disabled:busy || !dirty,
        onClick:() => whileReady(view, () => previewSettings(view))}, '查看改动'),
      h('button', {type:'button', className:'pri', disabled:busy || !dirty,
        onClick:() => whileReady(view, () => saveSettings(view))}, '保存配置'),
      h('button', {type:'button', hidden:!pending || !snapshot.restart_available,
        disabled:busy || dirty || snapshot.activation?.state === 'applying',
        onClick:() => whileReady(view, () => activateSettings(view))}, '重启并应用')));
}

function draw(view: View) {
  render(h(Fragment, null,
    h(SettingsHeader, {view}), h(SettingsLayout, {view}), h(SettingsFooter, {view})), view.dialog);
}

function dispose(view: View) {
  render(null, view.dialog);
  view.dialog.remove();
}

function createView(api: View['api'], snapshot: SettingsSnapshot,
  devicePreferences: PreferencesSnapshot | null, actions: SettingsActions): View {
  const dialog = document.createElement('dialog');
  dialog.className = 'settings-dialog';
  dialog.setAttribute('aria-labelledby', 'settings-title');
  // Ignore fields absent from this form so a hidden legacy option cannot
  // become a pending change when the user edits an unrelated setting.
  const editable = new Set(groups.flatMap(([, , sections]) => sections.flatMap(([, names]) => names)));
  const available = new Map(snapshot.fields.filter(field => {
    if (field.hidden || !editable.has(field.name)) return false;
    if (snapshot.k3_usb_speed_supported === true) return true;
    if (field.name === 'FLASH_K3_USB_SPEED') return snapshot.configuration.environment.FLASH_K3_USB_SPEED === 'usb2';
    if (field.name === 'FLASH_USB2_PORTS') return !!snapshot.configuration.environment.FLASH_USB2_PORTS;
    return true;
  }).map(field => [field.name, field]));
  const titles: View['titles'] = [], visibleGroups: SettingGroup[] = [];
  for (const group of groups) {
    const [id, title] = group;
    if (id === 'advanced') titles.push(['devices', '设备偏好']);
    if (groupParts(group, available).length || (id === 'access' && actions.openTitanX)) {
      visibleGroups.push(group);
      titles.push([id, title]);
    }
  }
  titles.push(['fleet','资源共享'], ['plugins','插件']);
  titles.push(['transfer','导入与导出']);
  const error = ['failed', 'unknown', 'interrupted'].includes(snapshot.activation?.state || '');
  const view: View = {dialog, actions, api, snapshot, fields:available, nextLoginId:0, titles,
    groups:visibleGroups, page:titles[0][0], draft:{fields:new Map(), documents:{}, login:null},
    fleet:createRef<FleetSharing>(), fleetVisited:false,
    devicePreferences, preferenceDraft:documentText(devicePreferences?.configuration), preferencePreview:'',
    preferenceStatus:devicePreferences ? '' : '采集器未就绪，设备偏好暂不可用。',
    pendingBrowser:null, includeBrowser:false, includePreferences:false, busy:false, error,
    status:error ? snapshot.activation?.error || '上次应用还需核对。请打开应用详情。' : ''};
  fill(view, snapshot.configuration);
  dialog.addEventListener('cancel', event => { if (!mayLeave(view)) event.preventDefault(); });
  dialog.addEventListener('close', () => {
    if (session === view) {
      session = null;
      generation++;
    }
    dispose(view);
  });
  return view;
}

async function openSettings(actions: SettingsActions) {
  if (opening || session?.busy) return;
  // A dialog's close event is queued. It must not cancel a subsequent
  // open when the user goes back to settings immediately after closing.
  if (session && !session.dialog.open) session = null;
  const previous = session;
  const epoch = ++generation;
  opening = true;
  if (previous) { previous.busy = true; message(previous, '正在读取配置…'); }
  try {
    const api = createSettingsClient(UI.fetch.bind(UI), window.fetch.bind(window));
    const [snapshot, devicePreferences] = await Promise.all([api.read(), api.devicePreferences().catch(() => null)]);
    if (epoch !== generation) return;
    const view = createView(api, snapshot, devicePreferences, actions);
    session = view;
    if (previous) dispose(previous);
    document.body.appendChild(view.dialog);
    draw(view);
    view.dialog.showModal();
    document.getElementById('settings-tab-' + view.page)?.focus();
  } catch (error) {
    if (epoch !== generation) return;
    if (previous && previous === session) {
      previous.busy = false;
      message(previous, errorText(error), true);
    } else if (error instanceof SettingsRequestError && error.code === 'owner-sign-in-required') {
      global.location.assign('/manage');
    } else global.alert(errorText(error));
  } finally {
    opening = false;
  }
}

export const openWorkbenchSettings = (actions: SettingsActions) => openSettings(actions);
