namespace DeckLabTerminalTabs {
  const {h, Fragment} = window.preact;

  interface Tab {
    id: string;
    kind: 'serial' | 'log' | 'ssh' | 'adb';
    label: string;
    hint: string;
    active: boolean;
    closeHint?: string;
  }

  interface TabsProps {
    tabs: Tab[];
    closing: boolean;
    closable: number;
    adbEnabled: boolean;
    adbAvailable: boolean;
    sshBusy: boolean;
    sshSaved: boolean;
    open(id: string): void;
    close(id: string): void;
    closeAll(): void;
    connectAdb(): void;
    connectSsh(): void;
    configureSsh(): void;
  }

  export function Tabs({tabs, closing, closable, adbEnabled, adbAvailable, sshBusy, sshSaved,
      open, close, closeAll, connectAdb, connectSsh, configureSsh}: TabsProps) {
    return h(Fragment, null,
      tabs.map(tab => h(Fragment, {key:tab.id},
        h('button', {type:'button', className:tab.active ? 'on' : '', 'data-kind':tab.kind,
          title:tab.hint, onClick:() => open(tab.id)}, tab.label),
        tab.closeHint && h('button', {type:'button', className:'x', title:tab.closeHint, disabled:closing,
          onClick:(event: MouseEvent) => { event.stopPropagation(); close(tab.id); }}, '×'))),
      h('button', {type:'button', disabled:!adbAvailable,
        title:adbEnabled ? '打开独立的 USB ADB 终端' : '请先连接并识别板卡',
        onClick:connectAdb}, tabs.some(tab => tab.kind === 'adb') ? '+ ADB 会话' : 'ADB'),
      h('span', {className:'sp'}, closable > 1 &&
        h('button', {type:'button', className:'session-close-all', disabled:closing,
          title:'关闭当前板卡的可操作终端和归档标签，保留串口和日志', onClick:closeAll}, '关闭全部会话'),
        h('button', {type:'button', disabled:sshBusy, onClick:connectSsh,
          title:'创建独立 SSH 会话；认证失败后可填写账号和密码'}, '+ SSH 会话'),
        h('button', {type:'button', disabled:sshBusy, onClick:configureSsh,
          title:sshSaved ? '修改服务端已保存的 SSH 账号和密码' : '填写 SSH 用户和密码'},
        sshSaved ? 'SSH 设置 · 已保存' : 'SSH 设置')));
  }
}
