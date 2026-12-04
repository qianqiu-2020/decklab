/* Workstation settings, with separate drafts for a service node and device preferences. */
const deckLabSettings = (function (browser: Window) {
  'use strict';

  type NodeTarget = 'web' | 'backend';
  type Redacted = {$redacted: true};
  type SettingValue = string | Redacted;
  type JSONValue = string | number | boolean | null | JSONValue[] | JSONObject;
  interface JSONObject { [name: string]: JSONValue }
  interface ProfileDefaults { [os: string]: Partial<Record<LoginField, SettingValue>> }
  type LoginField = 'console_user' | 'console_password' | 'ssh_user' | 'ssh_password';
  interface Configuration {
    version: 1;
    environment: Record<string, SettingValue>;
    documents: Record<string, JSONObject>;
  }
  interface Field {name: string; secret?: boolean; choices?: string[]}
  interface SettingsSnapshot {
    configuration: Configuration;
    fields: Field[];
    revision: string;
    active_revision: string;
    activation?: {state?: string; error?: string};
    restart_available?: boolean;
    document_names?: string[];
    remote_backend?: boolean;
    k3_usb_speed_supported?: boolean;
  }
  interface PreferencesSnapshot {revision: string; configuration: JSONObject}
  interface BrowserPreferences {
    language?: string | null;
    deviceOrder?: {version: 1; ids: string[]} | null;
  }
  interface SettingsPack {
    format: 'decklab-settings';
    version: 1;
    configuration: Configuration;
    browser?: BrowserPreferences | null;
    preferences?: JSONObject;
  }
  type SettingPart = readonly [name: string, fields: readonly string[], collapsed?: boolean, documents?: readonly string[]];
  type SettingGroup = readonly [id: string, title: string, sections: readonly SettingPart[]];
  interface DraftField {
    value: string;
    masked: boolean;
    clear?: boolean;
    originalBytes?: string;
    formattedBytes?: string;
  }
  interface LoginRow {
    id: number;
    os: string;
    fixed: boolean;
    values: Record<LoginField, string>;
    masked: Partial<Record<LoginField, boolean>>;
  }
  interface Draft {
    fields: Map<string, DraftField>;
    documents: Record<string, string>;
    login: LoginRow[] | null;
    sshWhenProbeEnabled?: string;
  }
  interface FleetPage {open(): void; hasDraft(): boolean; dispose(): void}
  interface View {
    target: NodeTarget;
    dialog: HTMLDialogElement;
    snapshot: SettingsSnapshot;
    fields: Map<string, Field>;
    draft: Draft;
    nextLoginId: number;
    page: string;
    titles: [id:string, label:string][];
    groups: SettingGroup[];
    fleet?: FleetPage;
    fleetTarget?: HTMLElement;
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
  }
  type Input<T extends HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement> = import('preact').TargetedEvent<T>;
  type UIAction = () => void | Promise<void>;
  const global = browser as Window & {
    DeckLabFleetSharing: {create(element: HTMLElement): FleetPage};
    DeckLabControlSlots: {open(): Promise<void>};
    DeckLabTitanX?: {open(): Promise<void>};
    DeckLabSettings: {validateBrowser: typeof validateBrowser; setActivationDetails(open: (target: NodeTarget) => void): void};
  };
  const UI = global.DeckLabUI, document = global.document;
  const {h, render, Fragment} = global.preact;
  const groups: SettingGroup[] = [
    ['access', '访问与共享', [
      ['网页登录', ['PORT', 'BIND', 'PUBLIC_ORIGIN', 'AUTH_TOKEN', 'UI_LANGUAGE', 'SHARE_SECONDS']],
      ['团队用例（TitanX）', ['TEAM_CATALOGUE_URL', 'TEAM_CATALOGUE_TOKEN']],
      ['AI 接入（MCP）', ['MCP_ENABLED']],
      ['高级访问设置', ['HTTPS_PORT', 'TRUST_LOOPBACK', 'MCP_PYTHON', 'MCP_ALLOWED_HOSTS', 'AGENT_TOKENS_FILE'], true, ['agent_tokens']]
    ]],
    ['serial', '串口与登录', [
      ['串口连接', ['BAUD', 'DATA_BITS', 'PARITY', 'STOP_BITS', 'FLOW_CONTROL', 'NEWLINE']],
      ['设备识别', ['PROBE', 'AUTO_CONFIGURE_SSH', 'PROBE_COMMAND']],
      ['登录默认值', ['SSH_USER', 'SSH_PASSWORD', 'CONSOLE_USER', 'CONSOLE_PASSWORD'], true]
    ]],
    ['flash', '刷机与接线', [
      ['组织镜像', ['IMAGE_INTERNAL_BROWSE', 'IMAGE_INTERNAL_DOWNLOAD']],
      ['下载模式 USB', ['FLASH_K3_USB_SPEED']],
      ['高级刷机设置', ['HARDWARE', 'FLASH', 'FLASH_EXECUTOR', 'FLASH_LOADERS', 'FLASH_USB2_PORTS', 'RESCUE_BIN'], true, ['hardware', 'flash']]
    ]],
    ['storage', '日志与文件', [
      ['日志保留', ['LOG_RETENTION_DAYS', 'LOG_RETENTION_KEEP_MARKED', 'DISK_MIN_FREE_MB', 'DISK_MIN_FREE_PERCENT']],
      ['传输与会话限额', ['TRANSFER_MAX_FILES', 'TRANSFER_MAX_FILE_BYTES', 'TRANSFER_MAX_TOTAL_BYTES', 'TRANSFER_MIN_FREE_BYTES', 'TRANSFER_IDLE_SECONDS', 'TRANSFER_RETENTION_SECONDS', 'SCROLLBACK', 'SSH_LIMIT', 'SSH_IDLE'], true]
    ]],
    ['advanced', '高级', [
      ['节点间连接', ['BACKEND_URL', 'BACKEND_TOKEN', 'BACKEND_CA', 'BACKEND_BIND', 'BACKEND_PORT', 'BACKEND_CERT', 'BACKEND_KEY'], true],
      ['服务路径', ['BASE', 'STATIC', 'SOCKET', 'HANDOFF', 'BY_PATH'], true],
      ['板卡配置与图形接入', ['PROFILES', 'DESKTOP'], true, ['profiles', 'desktop']]
    ]]
  ];
  const labels: Record<string, string> = {
    PUBLIC_ORIGIN: '工位对外地址',
    IMAGE_INTERNAL_BROWSE: '组织 Nexus 地址', IMAGE_INTERNAL_DOWNLOAD: '自定义下载地址（可选）',
    TEAM_CATALOGUE_URL: '平台 HTTPS 地址', TEAM_CATALOGUE_TOKEN: '平台访问令牌',
    DESKTOP: '图形接入配置文件',
    BACKEND_URL: '后端 HTTPS 地址', BACKEND_TOKEN: '节点间访问密钥', BACKEND_CA: '后端 CA 证书文件',
    BACKEND_BIND: '后端监听地址', BACKEND_PORT: '后端监听端口', BACKEND_CERT: '后端 TLS 证书文件', BACKEND_KEY: '后端 TLS 私钥文件',
    FLASH_K3_USB_SPEED: 'K3 下载模式 USB 速度',
    FLASH_USB2_PORTS: 'K3 使用 USB 2.0 的刷机端口（填写 USB 路径，多个用逗号分隔）',
    FLASH_LOADERS: '预备刷机环境清单',
    UI_LANGUAGE: '默认界面语言', SCROLLBACK: '实时输出缓存', SSH_LIMIT: '每设备终端会话上限', SSH_IDLE: '终端会话空闲超时（秒）', SHARE_SECONDS: '网页分享有效期（秒）',
    PORT: '监听端口', HTTPS_PORT: '内置 HTTPS 端口', BIND: '监听地址', AUTH_TOKEN: '主访问密码', TRUST_LOOPBACK: '信任本机访问（Windows）',
    MCP_ENABLED: '启用服务端 MCP', MCP_PYTHON: 'MCP Python（留空使用内置运行时）', MCP_ALLOWED_HOSTS: 'MCP 代理域名（逗号分隔）',
    BAUD: '波特率', DATA_BITS: '数据位', PARITY: '校验位', STOP_BITS: '停止位', FLOW_CONTROL: '流控', NEWLINE: '换行方式',
    PROBE: '默认探测模式', PROBE_COMMAND: '自定义探测命令', AUTO_CONFIGURE_SSH: '允许从串口设置 root SSH',
    SSH_USER: 'SSH 用户', SSH_PASSWORD: 'SSH 密码', CONSOLE_USER: '串口用户', CONSOLE_PASSWORD: '串口密码',
    LOG_RETENTION_DAYS: '日志保留天数（0 为不清理）', DISK_MIN_FREE_MB: '磁盘最低剩余 MB', DISK_MIN_FREE_PERCENT: '磁盘最低剩余百分比',
    LOG_RETENTION_KEEP_MARKED: '跳过已标记日志',
    TRANSFER_MAX_FILES: '缓存文件数上限', TRANSFER_MAX_FILE_BYTES: '单文件上限', TRANSFER_MAX_TOTAL_BYTES: '文件缓存总额度',
    TRANSFER_MIN_FREE_BYTES: '暂存保留空闲', TRANSFER_IDLE_SECONDS: '未完成上传超时（秒）', TRANSFER_RETENTION_SECONDS: '暂存保留时间（秒）',
    BASE: '运行数据目录', STATIC: '页面资源目录', SOCKET: '采集器通信路径（Linux）', HANDOFF: '重启接续文件',
    BY_PATH: '串口发现目录（Linux）', RESCUE_BIN: 'USB 恢复工具', AGENT_TOKENS_FILE: 'Agent 令牌文件',
    PROFILES: '板卡配置文件', HARDWARE: '硬件动作文件', FLASH: '刷机配置文件', FLASH_EXECUTOR: '自动刷机执行器'
  };
  const sizeFields = new Set(['SCROLLBACK', 'TRANSFER_MAX_FILE_BYTES', 'TRANSFER_MAX_TOTAL_BYTES', 'TRANSFER_MIN_FREE_BYTES']);
  const sizeUnits: Record<string, bigint> = {B: 1n, KiB: 1024n, MiB: 1024n ** 2n, GiB: 1024n ** 3n, TiB: 1024n ** 4n,
    KB: 1000n, MB: 1000n ** 2n, GB: 1000n ** 3n, TB: 1000n ** 4n};
  function displaySize(raw: string) {
    if (!/^\d+$/.test(raw)) return raw;
    const bytes = BigInt(raw);
    for (const unit of ['TiB', 'TB', 'GiB', 'GB', 'MiB', 'MB', 'KiB', 'KB']) {
      const factor = sizeUnits[unit];
      if (bytes < factor || bytes * 100n % factor !== 0n) continue;
      const fraction = String(bytes % factor * 100n / factor).padStart(2, '0').replace(/0+$/, '');
      return String(bytes / factor) + (fraction ? '.' + fraction : '') + ' ' + unit;
    }
    return String(bytes) + ' B';
  }
  function parseSize(text: string) {
    const match = /^(\d+)(?:\.(\d+))?\s*([a-z]+)?$/i.exec(text.trim());
    if (!match || text.length > 100) return null;
    const suffix = (match[3] || 'B').toLowerCase();
    const unit = Object.keys(sizeUnits).find(function (name) { return name.toLowerCase() === suffix; });
    if (!unit) return null;
    const fraction = match[2] || '', scale = 10n ** BigInt(fraction.length);
    const scaled = BigInt(match[1] + fraction) * sizeUnits[unit];
    return scaled % scale === 0n ? String(scaled / scale) : null;
  }
  const docs: Record<string, string> = {profiles: '板卡配置与分配', hardware: '硬件动作', flash: '刷机绑定', desktop: '图形接入', agent_tokens: '固定 Agent 令牌'};
  const labelsByChoice: Record<string, string> = {
    '0': '关闭', '1': '开启', 'true': '开启', 'false': '关闭', auto: '自动',
    linux: '内置 Linux 探测', manual: '仅终端', custom: '自定义命令',
    none: '无', rtscts: '硬件（RTS/CTS）', xonxoff: '软件（XON/XOFF）',
    N: '无校验', E: '偶校验', O: '奇校验', en: 'English', 'zh-CN': '简体中文'
  };
  const headers: Record<string, string> = {access: '控制其他人如何访问这台 DeckLab，以及网页分享链接的有效期。',
    serial: '作为新接入串口的默认值。单块板的识别和 SSH 请在设备页设置。',
    flash: '配置镜像来源和开发板的复位、下载模式接线。',
    storage: '管理串口日志保留时间，以及镜像、传输文件和任务附件共用的控制机缓存额度。',
    advanced: '多机部署、服务路径及批量配置。修改数据目录不会迁移已有数据。'};

  const logins = [
    ['console_user', 'console_password', '串口用户', '串口密码'],
    ['ssh_user', 'ssh_password', 'SSH 用户', 'SSH 密码'],
  ] as const;
  const placeholders: Record<string, string> = {
    IMAGE_INTERNAL_BROWSE:'https://repo.example.test/',
    IMAGE_INTERNAL_DOWNLOAD:'https://repo.example.test/repository/image/',
  };
  const fieldHelp: Record<string, string> = {
    IMAGE_INTERNAL_BROWSE:'填写 Nexus 根地址即可使用 image 仓库。组织镜像支持自签证书。',
    IMAGE_INTERNAL_DOWNLOAD:'仅自定义浏览目录时填写。',
    BIND:'127.0.0.1 仅本机访问，0.0.0.0 监听所有网卡。',
    HTTPS_PORT:'使用外部 HTTPS 代理时填 0。',
    PUBLIC_ORIGIN:'填入同事能访问的 HTTPS 地址，供设备、日志和 MCP 分享使用。留空使用局域网地址。',
    LOG_RETENTION_KEEP_MARKED:'保护设置了别名的日志文件及启动记录。跨天启动记录会保留涉及的所有日志文件。',
    AUTH_TOKEN:'清空后，能访问此地址的人可以直接打开 DeckLab。',
    AUTO_CONFIGURE_SSH:'仅在内置 Linux 探测模式下可用。手动触发后会设置板端 root 密码和 SSH 服务策略。',
  };
  const maskedValue: Redacted = {$redacted:true};
  let session: View | null = null;
  let generation = 0;
  let opening = false;
  let remoteBackend = false;
  let activationDetails: ((target: NodeTarget) => void) | undefined;

  function redacted(value: SettingValue | undefined): value is Redacted {
    return !!value && typeof value === 'object' && value.$redacted === true;
  }

  function settingChoice(name: string, value: string) {
    if (name === 'AUTO_CONFIGURE_SSH') return value === 'true' ? '1' : value === 'false' ? '0' : value;
    return value;
  }

  function fieldValue(field: Field, input: DraftField, saved?: SettingValue): SettingValue | null | undefined {
    if (sizeFields.has(field.name)) {
      return input.value === input.formattedBytes ? input.originalBytes : parseSize(input.value);
    }
    return field.secret && !input.value && !input.clear && (input.masked || redacted(saved)) ? maskedValue : input.value;
  }

  function documentText(value: JSONObject | undefined) { return value ? JSON.stringify(value, null, 2) : ''; }

  function loginDefaults(documents: Configuration['documents']): ProfileDefaults {
    return (documents.profiles?.login_defaults || {}) as ProfileDefaults;
  }

  function loginRow(id: number, os: string, entry: ProfileDefaults[string]): LoginRow {
    const values: LoginRow['values'] = {console_user:'', console_password:'', ssh_user:'', ssh_password:''};
    const masked: LoginRow['masked'] = {};
    for (const key of Object.keys(values) as LoginField[]) {
      const value = entry[key];
      if (redacted(value)) masked[key] = true;
      else values[key] = value || '';
    }
    return {id, os, values, masked, fixed:!!os};
  }

  function loginValues(rows: LoginRow[]): [string, ProfileDefaults[string]][] {
    return rows.map(row => {
      const entry: ProfileDefaults[string] = {};
      for (const [username, password] of logins) {
        const user = row.values[username].trim(), secret = row.values[password];
        if (user || secret) {
          entry[username] = user;
          entry[password] = secret || (row.masked[password] ? maskedValue : '');
        }
      }
      return [row.os.trim(), entry];
    });
  }

  function equalLoginDefaults(left?: ProfileDefaults, right?: ProfileDefaults) {
    function ordered(defaults: ProfileDefaults) {
      return Object.keys(defaults).sort().map(os => [os,
        Object.entries(defaults[os]).sort(([a], [b]) => a.localeCompare(b))]);
    }
    return JSON.stringify(ordered(left || {})) === JSON.stringify(ordered(right || {}));
  }

  function loginChanged(view: View) {
    if (!view.draft.login) return false;
    const saved = Object.entries(loginDefaults(view.snapshot.configuration.documents));
    const proposed = loginValues(view.draft.login);
    return proposed.length !== saved.length || proposed.some(([os, entry], index) => os !== saved[index][0]
      || !equalLoginDefaults({[os]:entry}, {[os]:saved[index][1]}));
  }

  function fieldChanges(view: View) {
    const saved = view.snapshot.configuration.environment;
    return [...view.fields].filter(([name, field]) => {
      const original = saved[name];
      return JSON.stringify(fieldValue(field, view.draft.fields.get(name)!, original))
        !== JSON.stringify(typeof original === 'string' ? settingChoice(name, original) : original);
    });
  }

  function documentChanges(view: View) {
    return Object.keys(view.draft.documents).filter(key =>
      view.draft.documents[key].trim() !== documentText(view.snapshot.configuration.documents[key]));
  }

  function hostDraft(view: View) {
    return fieldChanges(view).length || documentChanges(view).length || loginChanged(view)
      || (!!view.pendingBrowser && view.includeBrowser);
  }

  function hasDraft(view: View) {
    return hostDraft(view) || (view.devicePreferences &&
      view.preferenceDraft.trim() !== documentText(view.devicePreferences.configuration)) || view.fleet?.hasDraft();
  }

  function relation(view: View) {
    const draft = view.draft;
    const mode = draft.fields.get('PROBE'), ssh = draft.fields.get('AUTO_CONFIGURE_SSH');
    if (!mode || !ssh) return;
    if (mode.value !== 'linux') {
      if (draft.sshWhenProbeEnabled === undefined) draft.sshWhenProbeEnabled = ssh.value;
      ssh.value = '0';
    } else if (draft.sshWhenProbeEnabled !== undefined) {
      ssh.value = draft.sshWhenProbeEnabled;
      delete draft.sshWhenProbeEnabled;
    }
  }

  function documentAvailable(snapshot: SettingsSnapshot, name: string) {
    return !snapshot.document_names || snapshot.document_names.includes(name);
  }

  function groupParts(group: SettingGroup, fields: Map<string, Field>, snapshot: SettingsSnapshot) {
    return group[2].filter(([, names, , documents]) => names.some(name => fields.has(name))
      || documents?.some(name => documentAvailable(snapshot, name)));
  }

  function fill(view: View, config: Configuration) {
    const fields = new Map<string, DraftField>();
    for (const [name] of view.fields) {
      const value = config.environment[name];
      const originalBytes = sizeFields.has(name) && typeof value === 'string' ? value : undefined;
      const formattedBytes = originalBytes === undefined ? undefined : displaySize(originalBytes);
      fields.set(name, {value:formattedBytes ?? (typeof value === 'string' ? settingChoice(name, value) : ''),
        masked:redacted(value), originalBytes, formattedBytes});
    }
    const documents: Draft['documents'] = {};
    for (const group of view.groups) {
      for (const [, , , names] of groupParts(group, view.fields, view.snapshot)) {
        for (const name of names || []) {
          if (documentAvailable(view.snapshot, name)) documents[name] = documentText(config.documents[name]);
        }
      }
    }
    const login = view.groups.some(group => groupParts(group, view.fields, view.snapshot)
      .some(([name]) => name === '登录默认值')) && documentAvailable(view.snapshot, 'profiles')
      ? Object.entries(loginDefaults(config.documents)).map(([os, entry]) => loginRow(++view.nextLoginId, os, entry)) : null;
    view.draft = {fields, documents, login};
    relation(view);
  }

  function configuration(view: View): Configuration {
    const saved = view.snapshot.configuration;
    const result: Configuration = {version:1, environment:{}, documents:{}};
    for (const [name, field] of fieldChanges(view)) {
      const value = fieldValue(field, view.draft.fields.get(name)!, saved.environment[name]);
      if (value === null)
        throw new Error(labels[name] + ' · 请输入可换算为整数字节的容量，例如 1.5 GiB。');
      if (value !== undefined) result.environment[name] = value;
    }
    for (const key of documentChanges(view)) {
      const value = view.draft.documents[key];
      try { result.documents[key] = value.trim() ? JSON.parse(value) : {}; }
      catch (_) { throw new Error('JSON 格式错误：' + docs[key]); }
    }
    if (view.draft.login && loginChanged(view)) {
      const defaults: ProfileDefaults = Object.create(null);
      for (const [os, entry] of loginValues(view.draft.login)) {
        const values = Object.entries(entry);
        if (!/^[a-z0-9][a-z0-9_-]{0,47}$/.test(os) || Object.prototype.hasOwnProperty.call(defaults, os)
          || !values.length || values.some(([key, value]) => key.endsWith('_user') && !value)) {
          throw new Error('请填写唯一的系统 ID，并至少填写一个登录账号。');
        }
        defaults[os] = entry;
      }
      const original = saved.documents.profiles || {};
      const profiles = result.documents.profiles || {...original};
      if (!equalLoginDefaults(profiles.login_defaults as ProfileDefaults, original.login_defaults as ProfileDefaults)
          && !equalLoginDefaults(profiles.login_defaults as ProfileDefaults, defaults)) {
        throw new Error('按系统的登录配置与高级 JSON 同时修改了同一项，请只保留一处改动。');
      }
      profiles.login_defaults = defaults as JSONObject;
      result.documents.profiles = profiles;
    }
    return result;
  }

  function browserPreferences(): BrowserPreferences {
    return {language:global.localStorage.getItem('decklab-language'),
      deviceOrder:JSON.parse(global.localStorage.getItem('decklab.device-order.v1') || 'null')};
  }

  function validateBrowser(raw: unknown): BrowserPreferences {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)
      || Object.keys(raw).some(key => key !== 'language' && key !== 'deviceOrder')) throw new Error('浏览器偏好格式无效');
    const value = raw as BrowserPreferences;
    if (value.language != null && !['en','zh-CN'].includes(value.language)) throw new Error('语言无效');
    const order = value.deviceOrder;
    if (order != null && (order.version !== 1 || !Array.isArray(order.ids) || order.ids.length > 4096
        || order.ids.some(id => typeof id !== 'string' || id.length > 2048 || !/^(board|port|connection|key):/.test(id)))) {
      throw new Error('设备排序格式无效');
    }
    return value;
  }

  function errorText(error: unknown): string { return error instanceof Error ? error.message : String(error); }

  async function request<T>(path: string, fallback: string, payload?: object): Promise<T> {
    const response = await UI.fetch(path, payload ? {method:'POST',
      headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)} : undefined);
    const result: T & {error?: string} = await response.json();
    if (!response.ok) throw new Error(result.error || fallback);
    return result;
  }

  function settings<T>(target: NodeTarget, payload?: object): Promise<T> {
    return request('/api/settings' + (target === 'backend' ? '?target=backend' : ''), '配置请求失败', payload);
  }

  function preferences<T>(payload?: object): Promise<T> {
    return request('/api/device-preferences', '设备偏好请求失败', payload);
  }

  function descriptions(changes: string[]) {
    return changes.map(name => labels[name] || docs[name.replace(/^document:/, '')] || name);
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
    }).catch(error => message(view, errorText(error), true));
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
    const result = await settings<{changes: string[]}>(view.target, {action:'preview',
      revision:view.snapshot.revision, configuration:config});
    const changes = descriptions(result.changes);
    if (view.pendingBrowser && view.includeBrowser) changes.push('本浏览器的语言与排序');
    message(view, '将保存：' + (changes.join('、') || '没有变化') + '。');
  }

  async function saveSettings(view: View) {
    const pending = view.pendingBrowser, include = view.includeBrowser;
    const config = configuration(view);
    let warning = '';
    const changedHost = Object.keys(config.environment).length || Object.keys(config.documents).length;
    if (changedHost) {
      const result = await settings<{revision: string}>(view.target, {action:'save',
        revision:view.snapshot.revision, configuration:config});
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
        const fresh = await settings<SettingsSnapshot>(view.target);
        if (view !== session) return;
        view.snapshot = fresh;
      } catch (_) { warning += ' 无法重新读取配置，请关闭后重新打开。'; }
    }
    if (view !== session) return;
    fill(view, view.snapshot.configuration);
    message(view, (changedHost ? '配置已保存。' : '') + (pending && include ? '刷新页面后使用导入的浏览器偏好。' : '')
      + warning, !!warning);
  }

  async function activateSettings(view: View) {
    await settings(view.target, {action:'activate', revision:view.snapshot.revision});
    if (view !== session) return;
    view.snapshot.activation = {state:'applying'};
    message(view, view.target === 'backend' ? '后端正在重启。请稍后重新连接设备。'
      : '已请求重启。请稍后刷新，端口或密码修改后需使用新地址与凭证。');
  }

  async function previewPreferences(view: View) {
    if (!view.devicePreferences) return;
    const config: JSONObject = JSON.parse(view.preferenceDraft);
    const result = await preferences<{changes: string[]}>({action:'preview', revision:view.devicePreferences.revision, configuration:config});
    if (view !== session) return;
    view.preferencePreview = JSON.stringify(config);
    view.preferenceStatus = '设备偏好校验通过：' + (result.changes.join('、') || '无变化') + '；保存后即时生效，不执行探测或硬件命令。';
  }

  async function savePreferences(view: View) {
    if (!view.devicePreferences) return;
    const config: JSONObject = JSON.parse(view.preferenceDraft);
    if (JSON.stringify(config) !== view.preferencePreview) throw new Error('设备偏好已变化，请重新预览');
    view.preferencePreview = '';
    await preferences({action:'save', revision:view.devicePreferences.revision, configuration:config});
    const fresh = await preferences<PreferencesSnapshot>();
    if (view !== session) return;
    view.devicePreferences = fresh;
    view.preferenceDraft = documentText(fresh.configuration);
    view.preferenceStatus = '设备偏好已保存并生效。';
  }

  async function download(view: View, includeSecrets: boolean) {
    const includeBrowser = view.includeBrowser, includePreferences = view.includePreferences;
    const result = await settings<{configuration: Configuration}>(view.target, {action:'export', include_secrets:includeSecrets});
    if (view !== session) return;
    const pack: SettingsPack = {format:'decklab-settings', version:1, configuration:result.configuration};
    if (includeBrowser) pack.browser = browserPreferences();
    if (includePreferences) pack.preferences = (await preferences<PreferencesSnapshot>()).configuration;
    if (view !== session) return;
    const url = URL.createObjectURL(new Blob([JSON.stringify(pack) + '\n'], {type:'application/json'}));
    const anchor = document.createElement('a');
    anchor.href = url; anchor.download = includeSecrets ? 'decklab-private-backup.json' : 'decklab-settings.json';
    anchor.click();
    global.setTimeout(() => URL.revokeObjectURL(url), 1000);
    message(view, includeSecrets ? '完整备份含密码和令牌，请私密保存。'
      : '已导出分享配置；密码字段与令牌已隐藏，自定义命令请自行检查。导入时隐藏字段保留目标服务现有值。');
  }

  async function importFile(view: View, file: File) {
    if (!file || file.size > 16 * 1024 * 1024) throw new Error('配置包须小于 16 MiB');
    const pack: SettingsPack = JSON.parse(await file.text());
    if (view !== session) return;
    if (!pack || pack.format !== 'decklab-settings' || pack.version !== 1) throw new Error('不支持的配置包格式');
    const config = pack.configuration;
    const snapshot = view.snapshot;
    if (snapshot.k3_usb_speed_supported !== true) {
      const env = config?.environment || {}, saved = snapshot.configuration.environment;
      if ((env.FLASH_K3_USB_SPEED === 'usb2' && saved.FLASH_K3_USB_SPEED !== 'usb2')
          || (env.FLASH_USB2_PORTS && env.FLASH_USB2_PORTS !== saved.FLASH_USB2_PORTS)) {
        throw new Error('当前刷机工具不支持导入强制 USB 2.0 设置。');
      }
    }
    const proposed = pack.browser == null ? null : validateBrowser(pack.browser);
    const reviewed = await settings<{changes: string[]}>(view.target, {action:'preview',
      revision:snapshot.revision, configuration:config});
    if (view !== session) return;
    let preferenceError = '';
    if (pack.preferences != null) {
      view.preferenceDraft = documentText(pack.preferences); view.preferencePreview = '';
      try {
        if (!view.devicePreferences) throw new Error('采集器尚未就绪，请稍后重新打开配置');
        await preferences({action:'preview', revision:view.devicePreferences.revision, configuration:pack.preferences});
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
    const names = descriptions(reviewed.changes);
    message(view, '已载入配置，尚未保存。' + (names.length ? ' 服务端改动：' + names.join('、') + '。' : '')
      + (preferenceError ? ' 请检查「设备偏好」中的错误。' : pack.preferences != null ? ' 设备偏好需单独保存。' : ''));
  }

  function mayLeave(view: View) {
    return !view.busy && (!hasDraft(view)
      || global.confirm(global.DeckLabI18n.translate('有未保存的修改，确定放弃吗？')));
  }

  function setPage(view: View, id: string) {
    view.page = id;
    draw(view);
    const body = view.dialog.querySelector('.settings-body');
    if (body) body.scrollTop = 0;
    if (id === 'fleet' && view.fleetTarget) {
      view.fleet ||= global.DeckLabFleetSharing.create(view.fleetTarget);
      view.fleet.open();
    }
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
    document.getElementById('settings-tab-' + id)?.focus();
  }

  function FieldControl({view, field}: {view: View; field: Field}) {
    const name = field.name, draft = view.draft.fields.get(name)!;
    const deviceProbe = view.draft.fields.get('PROBE');
    const forceUSB = view.snapshot.k3_usb_speed_supported === true;
    const clearPorts = name === 'FLASH_USB2_PORTS' && !forceUSB;
    const id = 'setting-' + name.toLowerCase().replace(/_/g, '-');
    const label = labels[name] || name;
    const placeholder = draft.masked ? '已设置 · 留空保留' : placeholders[name];
    const edit = (event: Input<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>) => {
      draft.value = event.currentTarget.value;
      delete draft.clear;
      changed(view);
    };
    const common = {id, value:draft.value, placeholder, spellcheck:false, autocomplete:field.secret ? 'new-password' : 'off',
      onInput:edit};
    let control;
    if (field.choices) {
      const choiceLabels = name === 'FLASH_K3_USB_SPEED' ? {auto:'USB 3.0 优先（默认）', usb2:'仅 USB 2.0'} : labelsByChoice;
      const toggle = ['MCP_ENABLED', 'TRUST_LOOPBACK', 'AUTO_CONFIGURE_SSH', 'LOG_RETENTION_KEEP_MARKED'].includes(name);
      const choices = [...new Set(field.choices.map(value => settingChoice(name, value)))];
      control = h('select', {...common, onChange:edit, disabled:name === 'AUTO_CONFIGURE_SSH' && !!deviceProbe && deviceProbe.value !== 'linux'},
        choices.map(value => h('option', {key:value, value, disabled:name === 'FLASH_K3_USB_SPEED' && value === 'usb2' && !forceUSB},
          /^\d+$/.test(value) && !toggle ? value : (choiceLabels as Record<string, string>)[value] || value)));
    } else if (name === 'PROBE_COMMAND') {
      control = h('textarea', {...common, rows:4});
    } else {
      control = h('input', {...common, type:field.secret ? 'password' : 'text', readOnly:clearPorts,
        inputMode:['PORT', 'BACKEND_PORT', 'BAUD', 'LOG_RETENTION_DAYS'].includes(name) ? 'numeric' : undefined});
    }
    const help = name === 'FLASH_K3_USB_SPEED'
      ? (forceUSB ? '下次从 BootROM 加载临时刷机环境时生效。连接不稳定时可选仅 USB 2.0。'
        : '当前刷机工具不支持强制 USB 2.0。请选择自动并保存。')
      : clearPorts ? '当前刷机工具不支持强制 USB 2.0。可清除已保存的端口。' : fieldHelp[name];
    function clear() {
      draft.value = '';
      if (field.secret) { draft.clear = true; draft.masked = false; }
      changed(view);
      if (field.secret) document.getElementById(id)?.focus();
    }
    return h('div', {className:'settings-field' + (name === 'PROBE_COMMAND' ? ' settings-wide' : ''),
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
    ['Buildroot', ['root', '镜像要求密码时，使用控制机的串口默认密码。'],
      ['取决于镜像', '确认 SSH 服务运行后才尝试默认账号。']],
    ['系统未识别', ['控制机默认值', '使用下方的串口账号和密码。'],
      ['控制机默认值', '优先尝试下方的 SSH 账号和密码。']],
  ] as const;

  function LoginEntry({view, row}: {view: View; row: LoginRow}) {
    return h('div', {className:'settings-os-login'},
      h('div', {className:'settings-os-login-title'},
        h('label', null, '系统 ID', h('input', {id:'settings-login-os-' + row.id, 'data-login':'os', list:'settings-login-os-ids',
          value:row.os, readOnly:row.fixed, onInput:event => { row.os = event.currentTarget.value; changed(view); }})),
        h('button', {type:'button', onClick:() => {
          view.draft.login = (view.draft.login || []).filter(item => item !== row); changed(view);
        }}, '移除此系统配置')),
      h('div', {className:'settings-grid'}, logins.map(([user, password, userLabel, passLabel]) =>
        h(Fragment, {key:user},
          h('label', null, userLabel, h('input', {'data-login':user, autocomplete:'off', value:row.values[user],
            onInput:event => { row.values[user] = event.currentTarget.value; changed(view); }})),
          h('div', null,
            h('label', null, passLabel, h('input', {'data-login':password, type:'password', autocomplete:'new-password',
              value:row.values[password], placeholder:row.masked[password] ? '已设置 · 留空保留' : '',
              onInput:event => { row.values[password] = event.currentTarget.value; changed(view); }})),
            h('button', {type:'button', onClick:() => {
              row.values[password] = ''; delete row.masked[password]; changed(view);
            }}, '清空'))))));
  }

  function LoginDefaults({view, controls}: {view: View; controls: import('preact').ComponentChildren}) {
    const entries = view.draft.login;
    return h(Fragment, null,
      h('p', null, '下表是内置登录规则。可在下方覆盖控制机默认值。单块板已保存的 SSH 账号优先。'),
      h('table', {className:'settings-login-defaults'},
        h('thead', null, h('tr', null, ['板端系统','串口登录','SSH 登录'].map(label => h('th', {key:label, scope:'col'}, label)))),
        h('tbody', null, loginDefaultsTable.map(([title, serial, ssh]) => h('tr', {key:title},
          h('th', {scope:'row'}, title), h('td', null, h('strong', null, serial[0]), h('small', null, serial[1])),
          h('td', null, h('strong', null, ssh[0]), h('small', null, ssh[1])))))),
      entries ? h(Fragment, null,
        h('h4', {className:'settings-os-login-heading'}, '按系统配置账号'),
        h('p', null, '选择或填写 /etc/os-release 中的 ID。账号留空时沿用该通道的默认规则。'),
        h('datalist', {id:'settings-login-os-ids'}, ['debian','bianbu','buildroot','ubuntu'].map(value => h('option', {key:value, value}))),
        h('div', null, entries.map(row => h(LoginEntry, {key:row.id, view, row}))),
        h('button', {type:'button', onClick:() => {
          const row = loginRow(++view.nextLoginId, '', {});
          entries.push(row); changed(view);
          document.getElementById('settings-login-os-' + row.id)?.focus();
        }}, '添加系统登录配置')) : null,
      h('details', {className:'settings-login-overrides'}, h('summary', null, '控制机登录默认值'), controls));
  }

  function GroupPart({view, group, part}: {view: View; group: string; part: SettingPart}) {
    const [title, names, collapsed, docsToShow] = part;
    const fields = names.flatMap(name => {
      const field = view.fields.get(name);
      return field ? [field] : [];
    });
    const documents = (docsToShow || []).filter(name => documentAvailable(view.snapshot, name));
    const controls = h('div', {className:'settings-grid'}, fields.map(field => h(FieldControl, {key:field.name, view, field})));
    return h(collapsed ? 'details' : 'section', {className:'settings-group'},
      h(collapsed ? 'summary' : 'h4', null, title),
      group === 'access' && names.includes('TEAM_CATALOGUE_URL') && !remoteBackend && global.DeckLabTitanX
        ? h('button', {type:'button', onClick:() => run(view, () => global.DeckLabTitanX?.open())}, 'TitanX 工位接入') : null,
      fields.some(field => sizeFields.has(field.name)) ? h('p', null, '容量可直接填写为 512 MiB 或 1.5 GiB。') : null,
      title === '组织镜像' ? h('p', null, '浏览地址用于列出镜像，下载地址用于获取文件。两个地址都使用 HTTPS，并以 / 结尾。') : null,
      title === '节点间连接' ? h('p', null, '仅在 Web 与板卡后端分开部署时填写。') : null,
      title === '登录默认值' ? h(LoginDefaults, {view, controls}) : controls,
      documents.length ? h(Fragment, null,
        h('p', null, '内嵌 JSON 优先于文件路径。填写 {} 可清空对应配置。'),
        documents.map(name => h('label', {key:name}, docs[name] + '（JSON）',
          h('textarea', {rows:8, spellcheck:false, value:view.draft.documents[name],
            onInput:(event: Input<HTMLTextAreaElement>) => { view.draft.documents[name] = event.currentTarget.value; changed(view); }})))) : null);
  }

  function HostPage({view, group}: {view: View; group: SettingGroup}) {
    const [id, title] = group;
    return h(Fragment, null,
      h('h3', null, title), h('p', null, headers[id]),
      id === 'flash' ? h('div', {className:'settings-callout'},
        h('div', null, h('strong', null, '工位接线'), h('small', null, '将控制器槽位绑定到开发板，用于复位和进入下载模式。')),
        h('button', {type:'button', onClick:() => run(view, () => global.DeckLabControlSlots.open())}, '管理接线')) : null,
      groupParts(group, view.fields, view.snapshot).map(part => h(GroupPart, {key:part[0], view, group:id, part})));
  }

  function PreferencesPage({view}: {view: View}) {
    const available = !!view.devicePreferences;
    return h(Fragment, null,
      h('h3', null, '设备偏好'),
      h('p', null, '单块板可点击设备名称改名，端口探测在设备菜单中设置。需要批量更新时，可在这里编辑。'),
      h('details', {className:'settings-group'},
        h('summary', null, '设备标签与端口探测覆盖（JSON）'),
        h('p', null, '板卡用序列号定位，端口用串口位置定位。保存后立即生效。端口字段设为 null 可清除该项。'),
        h('label', null, '设备偏好（JSON）', h('textarea', {rows:12, spellcheck:false,
          value:view.preferenceDraft, disabled:!available,
          onInput:(event: Input<HTMLTextAreaElement>) => {
            view.preferenceDraft = event.currentTarget.value; view.preferencePreview = ''; view.preferenceStatus = ''; draw(view);
          }})),
        h('div', {className:'settings-actions'},
          h('button', {type:'button', disabled:!available, onClick:() => whileReady(view, () => previewPreferences(view))}, '预览设备偏好'),
          h('button', {type:'button', disabled:!available || !view.preferencePreview,
            onClick:() => whileReady(view, () => savePreferences(view))}, '保存设备偏好')),
        h('p', {role:'status'}, view.preferenceStatus)),
      h('section', {className:'settings-group'},
        h('h4', null, '本浏览器'), h('p', null, '设备排序与快捷键只影响当前浏览器。'),
        h('button', {type:'button', onClick:() => UI.byId('b-shortcuts').click()}, '设备快捷键')));
  }

  function TransferPage({view}: {view: View}) {
    function promptImport() {
      const input = document.getElementById('settings-import-file') as HTMLInputElement;
      input.value = '';
      input.click();
    }
    return h(Fragment, null,
      h('h3', null, '导入与导出'),
      h('section', {className:'settings-group'},
        h('h4', null, '导入'), h('p', null, '载入后可检查改动，再保存到当前节点。'),
        h('input', {id:'settings-import-file', type:'file', accept:'.json,application/json', hidden:true,
          onChange:(event: Input<HTMLInputElement>) => {
            const file = event.currentTarget.files?.[0];
            if (file) whileReady(view, () => importFile(view, file));
          }}),
        h('button', {type:'button', onClick:promptImport}, '导入配置…')),
      h('section', {className:'settings-group'},
        h('h4', null, '导出'), h('p', null, '分享配置会隐藏密码和令牌。分享前请检查自定义命令。'),
        h('label', {className:'settings-check'},
          h('input', {type:'checkbox', checked:view.includeBrowser,
            onChange:(event: Input<HTMLInputElement>) => { view.includeBrowser = event.currentTarget.checked; changed(view); }}),
          '导入 / 导出包含本浏览器语言与排序'),
        h('label', {className:'settings-check'},
          h('input', {type:'checkbox', checked:view.includePreferences, disabled:!view.devicePreferences,
            onChange:(event: Input<HTMLInputElement>) => { view.includePreferences = event.currentTarget.checked; draw(view); }}),
          '导出包含设备标签与端口探测覆盖'),
        h('button', {type:'button', onClick:() => whileReady(view, () => download(view, false))}, '导出分享配置')),
      h('details', {className:'settings-group'},
        h('summary', null, '私密备份'), h('p', null, '私密备份包含密码和令牌，请仅存放于受保护的位置。'),
        h('button', {type:'button', onClick:() => whileReady(view, () => download(view, true))}, '导出含密钥备份')));
  }

  function SettingsHeader({view}: {view: View}) {
    const scope = view.target === 'backend' ? '板卡后端' : remoteBackend ? 'Web 节点' : '当前控制机';
    return h('header', {className:'settings-header'},
      h('div', null, h('h2', {id:'settings-title'}, '系统配置'), h('small', null, scope + ' · 对所有使用者生效')),
      h('div', {className:'settings-actions'},
        remoteBackend ? h('select', {'aria-label':'配置所属节点', value:view.target, disabled:view.busy,
          onChange:(event: Input<HTMLSelectElement>) => {
            const node = event.currentTarget;
            const next = node.value === 'backend' ? 'backend' : 'web';
            node.value = view.target;
            if (next !== view.target && mayLeave(view)) void openSettings(next);
          }}, h('option', {value:'web'}, 'Web 节点'), h('option', {value:'backend'}, '板卡后端')) : null,
        h('button', {type:'button', onClick:() => { if (mayLeave(view)) view.dialog.close(); }}, '关闭')));
  }

  function SettingsLayout({view}: {view: View}) {
    return h('div', {className:'settings-layout'},
      h('div', {className:'settings-nav', role:'tablist', 'aria-label':'配置分类', onKeyDown:(event: KeyboardEvent) => navKey(view, event)},
        view.titles.map(([id, title]) => h('button', {key:id, type:'button', role:'tab',
          id:'settings-tab-' + id, 'aria-controls':'settings-panel-' + id,
          'aria-selected':view.page === id, tabIndex:view.page === id ? 0 : -1, onClick:() => setPage(view, id)}, title))),
      h('div', {className:'settings-body', inert:view.busy}, view.titles.map(([id]) => {
        const group = view.groups.find(([name]) => name === id);
        const content = group ? h(HostPage, {view, group}) : id === 'devices' ? h(PreferencesPage, {view})
          : id === 'transfer' ? h(TransferPage, {view}) : h('div', {ref: (node: HTMLDivElement | null) => {
            view.fleetTarget = node || undefined;
          }});
        return h('section', {key:id, className:'settings-pane', id:'settings-panel-' + id, role:'tabpanel',
          'aria-labelledby':'settings-tab-' + id, hidden:view.page !== id}, content);
      })));
  }

  function SettingsFooter({view}: {view: View}) {
    const {snapshot, busy} = view;
    const dirty = !!hostDraft(view), pending = snapshot.active_revision !== snapshot.revision;
    const saved = dirty ? '有未保存的配置' : pending
      ? snapshot.restart_available ? '已保存，待重启' : '已保存，请手动重启服务' : '配置已生效';
    return h('footer', {className:'settings-footer', hidden:view.page === 'fleet'},
      h('strong', {className:'settings-save-state', role:'status'}, saved),
      h('p', {className:'settings-status', role:'status', 'data-error':String(view.error)}, view.status),
      h('div', {className:'settings-actions'},
        activationDetails ? h('button', {id:'settings-activation-details', type:'button',
          onClick:() => activationDetails?.(view.target)}, '应用详情') : null,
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
    view.fleet?.dispose();
    render(null, view.dialog);
    view.dialog.remove();
  }

  function createView(target: NodeTarget, snapshot: SettingsSnapshot, devicePreferences: PreferencesSnapshot | null): View {
    const dialog = document.createElement('dialog');
    dialog.className = 'settings-dialog';
    dialog.setAttribute('aria-labelledby', 'settings-title');
    const available = new Map(snapshot.fields.filter(field => {
      if (snapshot.k3_usb_speed_supported === true) return true;
      if (field.name === 'FLASH_K3_USB_SPEED') return snapshot.configuration.environment.FLASH_K3_USB_SPEED === 'usb2';
      if (field.name === 'FLASH_USB2_PORTS') return !!snapshot.configuration.environment.FLASH_USB2_PORTS;
      return true;
    }).map(field => [field.name, field]));
    const titles: View['titles'] = [], visibleGroups: SettingGroup[] = [];
    for (const group of groups) {
      const [id, title] = group;
      if (id === 'advanced') titles.push(['devices', '设备偏好']);
      if (groupParts(group, available, snapshot).length) {
        visibleGroups.push(group);
        titles.push([id, title]);
      }
    }
    if (target === 'web') titles.push(['fleet','资源共享']);
    titles.push(['transfer','导入与导出']);
    const error = ['failed', 'unknown', 'interrupted'].includes(snapshot.activation?.state || '');
    const view: View = {dialog, target, snapshot, fields:available, nextLoginId:0, titles,
      groups:visibleGroups, page:titles[0][0], draft:{fields:new Map(), documents:{}, login:null},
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

  async function openSettings(target: NodeTarget) {
    if (opening || session?.busy) return;
    const previous = session;
    const epoch = ++generation;
    opening = true;
    if (previous) { previous.busy = true; message(previous, '正在读取配置…'); }
    try {
      const [snapshot, devicePreferences] = await Promise.all([settings<SettingsSnapshot>(target),
        preferences<PreferencesSnapshot>().catch(() => null)]);
      if (epoch !== generation) return;
      if (target === 'web') remoteBackend = snapshot.remote_backend === true;
      const view = createView(target, snapshot, devicePreferences);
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
      } else global.alert(errorText(error));
    } finally {
      opening = false;
    }
  }

  const openWorkbenchSettings = () => openSettings('web');
  const trigger = document && UI?.byId('b-settings') as HTMLButtonElement | null;
  trigger?.addEventListener('click', async () => {
    trigger.disabled = true;
    try { await openWorkbenchSettings(); }
    finally { trigger.disabled = false; }
  });
  const registered = {open:openWorkbenchSettings, validateBrowser, setActivationDetails(open: (target: NodeTarget) => void) {
    activationDetails = open;
  }};
  Object.assign(global, {DeckLabSettings:registered});
  return registered;
})(window);
