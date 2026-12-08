import {SettingsRequestError, type BoardPlugin, type createSettingsClient} from './client';

const {Component, h} = window.preact;
type Props = {api: ReturnType<typeof createSettingsClient>; onSetPassword: () => void};
type State = {plugins: BoardPlugin[]; available: boolean; unavailable_reason?: string;
  loading: boolean; error: string; errorCode?: string; starting: string;
  submissionError?: {id: string; message: string}};

const phases = new Map([
  ['preparing', '查询当前版本的插件包…'], ['downloading', '下载并校验插件包…'],
  ['unpacking', '解压插件包…'], ['installing', '安装插件文件…'],
]);

function statusLabel(plugin: BoardPlugin, starting: string, submissionFailed: boolean) {
  if (starting === plugin.id) return '正在提交安装请求…';
  if (plugin.state === 'installing') return phases.get(plugin.phase || '') || '安装中…';
  if (plugin.state === 'installed') return '已安装';
  if (plugin.state === 'failed') return '安装失败';
  return submissionFailed ? '安装未开始' : '未安装';
}

export class DriverPlugins extends Component<Props, State> {
  state: State = {plugins:[], available:false, loading:true, error:'', starting:''};
  private stopped = false;
  private reading?: symbol;
  private timer?: ReturnType<typeof setTimeout>;

  componentDidMount() { void this.refresh(); }

  componentWillUnmount() {
    this.stopped = true;
    clearTimeout(this.timer);
  }

  private async refresh() {
    if (this.reading || this.state.starting || this.stopped) return;
    clearTimeout(this.timer);
    const reading = this.reading = Symbol();
    let follow = this.state.plugins.some(plugin => plugin.state === 'installing');
    try {
      const result = await this.props.api.boardPlugins();
      if (this.stopped || this.reading !== reading) return;
      this.setState({...result, error:'', errorCode:undefined, loading:false});
      follow = result.plugins.some(plugin => plugin.state === 'installing');
    } catch (error) {
      if (!this.stopped && this.reading === reading) this.setState({error:message(error), loading:false,
        errorCode:error instanceof SettingsRequestError ? error.code : undefined});
    } finally {
      if (this.reading === reading) {
        this.reading = undefined;
        if (!this.stopped && follow) this.timer = setTimeout(() => void this.refresh(), 1000);
      }
    }
  }

  private async install(id: string) {
    if (this.state.starting) return;
    clearTimeout(this.timer);
    this.reading = undefined;
    this.setState({starting:id, error:'', errorCode:undefined, submissionError:undefined});
    try {
      const receipt = await this.props.api.installBoardPlugin(id);
      if (!this.stopped) this.setState(({plugins}) => ({
        starting:'', plugins:plugins.map(plugin => plugin.id === id ? receipt : plugin),
      }), () => void this.refresh());
    } catch (error) {
      if (!this.stopped) this.setState({starting:'', submissionError:{id, message:message(error)}},
        () => void this.refresh());
    }
  }

  render() {
    const {available, unavailable_reason, loading, error, errorCode, plugins, starting, submissionError} = this.state;
    const action = errorCode === 'owner-password-required' ?
      h('button', {type:'button', onClick:this.props.onSetPassword}, '设置主访问密码') :
      errorCode === 'owner-sign-in-required' ? h('a', {href:'/manage'}, '管理登录') :
      h('button', {type:'button', onClick:() => void this.refresh()}, '刷新');
    return h('div', {className:'settings-group'},
      h('div', {className:'board-plugin-heading'}, h('h3', null, '板控插件'),
        available && !error && h('button', {type:'button', disabled:!!starting,
          onClick:() => void this.refresh()}, '刷新状态')),
      error && h('div', {role:'alert'}, h('p', null, error), action),
      loading ? h('p', null, '正在读取插件目录…') :
        !available && !error ? h('p', null, unavailable_reason || '请在连接控制器的板卡后端安装插件。') : null,
      available && plugins.map(plugin => {
        const submitted = plugin.state === 'available' && submissionError?.id === plugin.id ? submissionError.message : '';
        const installing = starting === plugin.id || plugin.state === 'installing';
        const state = installing ? 'installing' : submitted ? 'failed' : plugin.state;
        return h('section', {key:plugin.id, className:'board-plugin', 'data-plugin':plugin.id},
          h('div', {className:'board-plugin-heading'}, h('h4', null, plugin.label),
            plugin.built_in && h('span', {className:'board-plugin-status', 'data-state':'installed'}, '内置 · 可用'),
            (!plugin.built_in || installing || state === 'installed') &&
              h('span', {className:'board-plugin-status', 'data-state':state, role:'status'}, statusLabel(plugin, starting, !!submitted)),
            !plugin.built_in && (plugin.state === 'available' || plugin.state === 'failed') && !installing &&
              h('button', {type:'button', disabled:!!starting || !!error, onClick:() => void this.install(plugin.id)},
                plugin.state === 'failed' || submitted ? '重新安装' : '安装')),
          plugin.built_in && h('p', null, 'USB 串口控制器可直接在「工位接线」中绑定槽位。'),
          plugin.built_in && plugin.state !== 'installed' && !installing && h('details', null,
            h('summary', null, '独立板控驱动（可选）'),
            h('button', {type:'button', disabled:!!starting || !!error, onClick:() => void this.install(plugin.id)},
              plugin.state === 'failed' || submitted ? '重新安装独立驱动' : '安装独立驱动'),
            (plugin.error || submitted) && h('p', {role:'alert'}, plugin.error || submitted)),
          plugin.state === 'installed' && plugin.manifest && h('details', null,
            h('summary', null, '接入说明'),
            h('p', null, '在外置板控配置中填写此驱动清单路径，再配置控制器和槽位。'),
            h('label', null, '驱动清单路径', h('input', {type:'text', readOnly:true, value:plugin.manifest}))),
          !plugin.built_in && (plugin.error || submitted) && h('p', {role:'alert'}, plugin.error || submitted));
      }));
  }
}

function message(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}
