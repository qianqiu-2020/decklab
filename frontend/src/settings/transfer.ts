namespace deckLabSettingsPack {
  export type Redacted = {$redacted: true};
  export type SettingValue = string | Redacted;
  type JSONValue = string | number | boolean | null | JSONValue[] | JSONObject;
  export interface JSONObject { [name: string]: JSONValue }
  export interface Configuration {
    version: 1;
    environment: Record<string, SettingValue>;
    documents: Record<string, JSONObject>;
  }
  export interface BrowserPreferences {
    language?: string | null;
    deviceOrder?: {version: 1; ids: string[]} | null;
  }
  export interface SettingsPack {
    format: 'decklab-settings';
    version: 1;
    configuration: Configuration;
    browser?: BrowserPreferences | null;
    preferences?: JSONObject;
  }

  export function validateBrowser(raw: unknown): BrowserPreferences {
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

  export async function read(file: File): Promise<SettingsPack> {
    if (!file || file.size > 16 * 1024 * 1024) throw new Error('配置包须小于 16 MiB');
    const pack = JSON.parse(await file.text());
    if (!pack || pack.format !== 'decklab-settings' || pack.version !== 1) throw new Error('不支持的配置包格式');
    return pack;
  }

  export function download(pack: SettingsPack, filename: string) {
    const url = URL.createObjectURL(new Blob([JSON.stringify(pack) + '\n'], {type:'application/json'}));
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = filename;
    anchor.click();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  interface TransferProps {
    includeBrowser: boolean;
    includePreferences: boolean;
    preferencesAvailable: boolean;
    setIncludeBrowser(value: boolean): void;
    setIncludePreferences(value: boolean): void;
    importPack(file: File): void;
    exportPack(includeSecrets: boolean): void;
  }

  export function TransferPage({includeBrowser, includePreferences, preferencesAvailable, setIncludeBrowser,
      setIncludePreferences, importPack, exportPack}: TransferProps) {
    const {h, Fragment, createRef} = window.preact;
    const input = createRef<HTMLInputElement>();
    function promptImport() {
      if (!input.current) return;
      input.current.value = '';
      input.current.click();
    }
    return h(Fragment, null,
      h('h3', null, '导入与导出'),
      h('section', {className:'settings-group'},
        h('h4', null, '导入'), h('p', null, '载入后可检查改动，再保存到当前节点。'),
        h('input', {id:'settings-import-file', ref:input, type:'file', accept:'.json,application/json', hidden:true,
          onChange:event => {
            const file = event.currentTarget.files?.[0];
            if (file) importPack(file);
          }}),
        h('button', {type:'button', onClick:promptImport}, '导入配置…')),
      h('section', {className:'settings-group'},
        h('h4', null, '导出'), h('p', null, '分享配置会隐藏密码和令牌。分享前请检查自定义命令。'),
        h('label', {className:'settings-check'},
          h('input', {type:'checkbox', checked:includeBrowser,
            onChange:event => setIncludeBrowser(event.currentTarget.checked)}),
          '导入 / 导出包含本浏览器语言与排序'),
        h('label', {className:'settings-check'},
          h('input', {type:'checkbox', checked:includePreferences, disabled:!preferencesAvailable,
            onChange:event => setIncludePreferences(event.currentTarget.checked)}),
          '导出包含设备标签与端口探测覆盖'),
        h('button', {type:'button', onClick:() => exportPack(false)}, '导出分享配置')),
      h('details', {className:'settings-group'},
        h('summary', null, '私密备份'), h('p', null, '私密备份包含密码和令牌，请仅存放于受保护的位置。'),
        h('button', {type:'button', onClick:() => exportPack(true)}, '导出含密钥备份')));
  }
}
