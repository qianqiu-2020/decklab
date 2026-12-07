import type {BoardPlugin, createSettingsClient} from './client';

const {Component, h} = window.preact;
type Props = {api: ReturnType<typeof createSettingsClient>};
type State = {plugins: BoardPlugin[]; available: boolean; unavailable_reason?: string;
  loading: boolean; error: string; starting: string};

export class DriverPlugins extends Component<Props, State> {
  state: State = {plugins:[], available:false, loading:true, error:'', starting:''};
  private stopped = false;
  private timer?: ReturnType<typeof setTimeout>;

  componentDidMount() { void this.refresh(); }

  componentWillUnmount() {
    this.stopped = true;
    clearTimeout(this.timer);
  }

  private async refresh() {
    clearTimeout(this.timer);
    try {
      const result = await this.props.api.boardPlugins();
      if (this.stopped) return;
      this.setState({...result, unavailable_reason:result.unavailable_reason, error:'', loading:false});
      if (result.plugins.some(plugin => plugin.state === 'installing')) {
        this.timer = setTimeout(() => void this.refresh(), 1000);
      }
    } catch (error) {
      if (!this.stopped) this.setState({error:String(error instanceof Error ? error.message : error), loading:false});
    }
  }

  private async install(id: string) {
    if (this.state.starting) return;
    this.setState({starting:id, error:''});
    try {
      await this.props.api.installBoardPlugin(id);
      if (!this.stopped) await this.refresh();
    } catch (error) {
      if (!this.stopped) this.setState({error:String(error instanceof Error ? error.message : error)});
    } finally {
      if (!this.stopped) this.setState({starting:''});
    }
  }

  render() {
    const {available, unavailable_reason, loading, error, plugins, starting} = this.state;
    return h('div', {className:'settings-group'},
      h('h3', null, '板控插件'),
      error && h('div', {role:'alert'}, error, h('button', {type:'button', onClick:() => void this.refresh()}, '刷新')),
      loading ? h('p', null, '正在读取插件目录…') :
        !available && !error ? h('p', null, unavailable_reason || '请在连接控制器的板卡后端安装插件。') : null,
      available && h('p', null, '安装后，在硬件控制配置中填入插件清单路径。'),
      available && plugins.map(plugin => h('section', {key:plugin.id, className:'settings-group'},
        h('strong', null, plugin.label),
        plugin.state === 'installed' ?
          h('label', null, '已安装 · 插件清单', h('input', {type:'text', readOnly:true, value:plugin.manifest})) :
          h('button', {type:'button', disabled:!!starting || plugin.state === 'installing',
            onClick:() => void this.install(plugin.id)}, plugin.state === 'installing' ? '安装中…' :
            plugin.state === 'failed' ? '重新安装' : '安装'),
        plugin.error && h('small', {role:'status'}, plugin.error))));
  }
}
