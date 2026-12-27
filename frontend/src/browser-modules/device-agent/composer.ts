const {h, Fragment, Component, createRef} = window.preact;

export type DesktopPermission = 'none' | 'observe' | 'interact';
export interface TurnPermissions {
  serial: boolean; terminal: boolean; commands: boolean; desktop: DesktopPermission; cases: boolean; caseTools: boolean;
}
export interface ComposerAccess {
  version: number; target: string | null; port: boolean; identified: boolean; desktop: boolean;
  terminal: boolean; commands: boolean; cases: boolean; caseTools: boolean;
}
interface ComposerProps {
  access: ComposerAccess; unavailable: boolean; disabled: boolean; note: string;
  send(message: string, access: ComposerAccess, permissions: TurnPermissions): boolean;
  submitForm(): void;
}
interface ComposerState {text: string; access: ComposerAccess; permissions: TurnPermissions}

function defaultPermissions({target, identified, desktop, terminal, commands, cases}: ComposerAccess): TurnPermissions {
  return {serial:Boolean(target), terminal, commands:identified && commands, desktop:desktop ? 'interact' : 'none', cases:cases && commands, caseTools:false};
}

export class Composer extends Component<ComposerProps & import('preact').ClassAttributes<Composer>, ComposerState> {
  state: ComposerState = {
    text:'', access:this.props.access, permissions:defaultPermissions(this.props.access),
  };
  private field = createRef<HTMLTextAreaElement>();
  private details = createRef<HTMLDetailsElement>();

  static getDerivedStateFromProps({access}: ComposerProps, state: ComposerState):
      Pick<ComposerState, 'access' | 'permissions'> | null {
    const previous = state.access;
    if (access.version === previous.version && access.target === previous.target
        && access.port === previous.port && access.desktop === previous.desktop && access.terminal === previous.terminal
        && access.identified === previous.identified && access.cases === previous.cases
        && access.commands === previous.commands && access.caseTools === previous.caseTools) return null;
    // A typed draft survives a refresh. Its earlier approval belongs to the
    // observed attachment and must not be replaced with defaults for a new one.
    const permissions = state.text.trim()
      ? {serial:false, terminal:false, commands:false, desktop:'none' as const, cases:false, caseTools:false}
      : defaultPermissions(access);
    return {access, permissions};
  }

  clear() { this.setState({text:'', permissions:defaultPermissions(this.props.access)}); }
  focus() { if (!this.props.disabled) this.field.current?.focus(); }

  submit() {
    const message = this.state.text.trim();
    if (!message || this.props.unavailable || !this.props.send(message, this.state.access, this.state.permissions)) return;
    this.clear();
    if (this.details.current) this.details.current.open = false;
  }

  private setPermission(change: Partial<TurnPermissions>) {
    this.setState(({permissions}) => ({permissions:{...permissions, ...change}}));
  }

  render({access, unavailable, disabled, note}: ComposerProps, {text, permissions}: ComposerState) {
    const cannotSend = unavailable || !text.trim();
    return h(Fragment, null,
      h('label', {className:'sr-only', htmlFor:'device-agent-message'}, '给设备助手发消息'),
      h('textarea', {id:'device-agent-message', maxLength:2000, rows:2, required:true, ref:this.field,
        placeholder:permissions.caseTools ? '描述要验证的功能、执行环境和预期结果' : '询问设备状态或描述要排查的问题', value:text, disabled,
        onInput:(event: import('preact').TargetedEvent<HTMLTextAreaElement>) =>
          this.setState({text:event.currentTarget.value}),
        onKeyDown:(event: import('preact').TargetedKeyboardEvent<HTMLTextAreaElement>) => {
          if (event.key === 'Enter' && !event.shiftKey && !event.isComposing && event.keyCode !== 229 && !cannotSend) {
            event.preventDefault();
            this.props.submitForm();
          }
        }}),
      access.caseTools && h('label', {className:'device-agent-share'},
        h('input', {id:'device-agent-case-tools', type:'checkbox', checked:permissions.caseTools, disabled:unavailable,
          onChange:event => this.setPermission({caseTools:event.currentTarget.checked, serial:false,
            terminal:false, desktop:'none', cases:false, commands:false})}), '本轮使用用例助手'),
      permissions.caseTools && h('p', {className:'log-note'},
        '可读取用例目录和测试状态。保存、试跑和提交 TitanX 前逐项确认。'),
      h('details', {id:'device-agent-permissions', hidden:permissions.caseTools, className:'device-agent-permissions', ref:this.details},
        h('summary', null, '本轮权限'),
        h('label', {className:'device-agent-share', title:access.port ? '向当前接口发送单行命令并追加回车，不核对板号' : '命令输出会发送给模型'},
          h('input', {id:'device-agent-commands', type:'checkbox', checked:permissions.commands, disabled:!access.commands,
            onChange:(event) => this.setPermission({commands:event.currentTarget.checked})}),
          access.port ? '允许本轮向当前接口发送串口命令' : '允许本轮在当前板卡运行命令'),
        h('p', {id:'device-agent-command-upgrade', className:'log-note', hidden:!access.identified || access.commands},
          '执行服务升级后可用板端命令'),
        h('label', {className:'device-agent-share'},
          h('input', {id:'device-agent-serial', type:'checkbox', checked:permissions.serial, disabled:!access.target,
            onChange:(event) => this.setPermission({serial:event.currentTarget.checked})}), '允许本轮将所选设备的串口片段发给模型'),
        h('label', {className:'device-agent-share', hidden:!access.terminal},
          h('input', {id:'device-agent-terminal', type:'checkbox', checked:permissions.terminal, disabled:!access.terminal,
            onChange:(event) => this.setPermission({terminal:event.currentTarget.checked})}), '允许本轮旁观 ADB 和 SSH 终端'),
        h('label', {className:'device-agent-desktop', htmlFor:'device-agent-desktop'}, '图形操作',
          h('select', {id:'device-agent-desktop', value:permissions.desktop, disabled:!access.desktop,
            onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
              this.setPermission({desktop:event.currentTarget.value as DesktopPermission});
            }},
            h('option', {value:'none'}, '不使用桌面'), h('option', {value:'observe'}, '允许向模型共享截图'),
            h('option', {value:'interact'}, '允许截图、点击和按键'))),
        access.identified && !access.desktop && h('p', {className:'log-note'}, '此工位尚未安装桌面组件'),
        access.desktop && access.caseTools && !access.cases && h('p', {className:'log-note'}, '缺少图形用例执行器，请使用完整安装包'),
        h('label', {className:'device-agent-share', hidden:access.identified && !access.cases},
          h('input', {id:'device-agent-cases', type:'checkbox', checked:permissions.cases, disabled:!access.cases,
            onChange:(event) => this.setPermission({cases:event.currentTarget.checked})}), '允许启动用例库中的图形用例')),
      h('div', {className:'device-agent-controls'}, h('span', {id:'device-agent-status', role:'status'}, note),
        h('button', {id:'device-agent-send', className:'pri', type:'submit', disabled:cannotSend}, '发送')));
  }
}
